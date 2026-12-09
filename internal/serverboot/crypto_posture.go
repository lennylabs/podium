package serverboot

import (
	"context"
	"fmt"
	"log"
	"net/url"
	"os"
	"strings"

	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/cryptoprofile"
	"github.com/lennylabs/podium/pkg/identity"
	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/layer/layerid"
	"github.com/lennylabs/podium/pkg/layer/source"
	"github.com/lennylabs/podium/pkg/sign"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/tracing"
)

// postureInputs is what the registry's posture table reads beyond its
// configuration: the keys it loaded, its audit chain, and its stored layers.
type postureInputs struct {
	signingOn   bool
	signKey     sign.RegistryManagedKey
	anchoringOn bool
	anchorKey   sign.RegistryManagedKey
	// auditVersion is the §8.6 schema version the registry stream writes.
	auditVersion int
	runtimeKeys  []identity.RuntimeKey
	stored       storedLayerScan
}

// storedLayerScan summarizes the stored layers for the posture table and the
// cnsa2 start log.
type storedLayerScan struct {
	// signers are the signers of the stored policies whose resolved mode is
	// above none, described, with their class.
	signers []classifiedSigner
	// gitHTTPS, gitSSH, and gitPlain count the git sources by transport.
	gitHTTPS, gitSSH, gitPlain int
	// refused are the start log lines that name a stored layer the cnsa2
	// profile refuses at use.
	refused []string
}

// classifiedSigner is a trust policy signer with its class and description.
type classifiedSigner struct {
	class cryptoprofile.Class
	desc  string
	p256  bool
}

// classifySigner classifies one trust policy signer for the posture.
func classifySigner(sig store.TrustSigner) classifiedSigner {
	c, desc := attestationSignerClass(sig)
	p256 := false
	if sig.PublicKey != "" {
		if key, err := sign.ParseAttestationPublicKey(sig.PublicKey); err == nil {
			p256 = key.Algorithm() == sign.AttestationKeyP256
		}
	}
	return classifiedSigner{class: c, desc: desc, p256: p256}
}

// scanStoredLayers reads every stored layer of the tenants once. Under cnsa2
// it records a start log line for each layer whose stored policy names a
// signer the profile refuses while its resolved mode is above none, and for
// each git source over SSH without a bare git-transport entry. A failed
// read is logged and the start proceeds, because the scan refuses nothing.
//
// Spec: §13.12 (Evaluation, Posture)
func scanStoredLayers(ctx context.Context, st store.Store, tenants []string, floors layer.TrustFloors, def string, s cryptoprofile.Settings) storedLayerScan {
	var scan storedLayerScan
	for _, tenant := range tenants {
		floorMode := ""
		if floors != nil {
			if floor, err := floors.Floor(ctx, tenant); err == nil {
				floorMode = floor.Mode
			}
		}
		layers, err := st.ListLayerConfigs(ctx, tenant)
		if err != nil {
			log.Printf("warning: posture: could not list the layers of tenant %s: %v", tenant, err)
			continue
		}
		for _, l := range layers {
			if layerid.Valid(l.ID) {
				scan.addLayer(l, tenant, layer.ResolveTrustMode(l.TrustMode, floorMode, def), s)
			}
		}
	}
	return scan
}

// addLayer adds one stored layer to the scan.
func (scan *storedLayerScan) addLayer(l store.LayerConfig, tenant, mode string, s cryptoprofile.Settings) {
	if l.SourceType == "git" {
		switch {
		case source.UsesSSH(l.Repo):
			scan.gitSSH++
			if s.CNSA2() && !s.Admits(cryptoprofile.GitTransport, cryptoprofile.ClassOther) {
				scan.refused = append(scan.refused, fmt.Sprintf("layer %s (tenant %s) fetches its Git source over SSH, which needs a bare git-transport entry; its fetches are refused", l.ID, tenant))
			}
		case strings.HasPrefix(strings.ToLower(l.Repo), "https://"):
			scan.gitHTTPS++
		default:
			scan.gitPlain++
		}
	}
	if mode == layer.TrustModeNone {
		return
	}
	for _, req := range l.TrustRequirements {
		for _, sig := range req.Signers {
			cs := classifySigner(sig)
			scan.signers = append(scan.signers, cs)
			if s.CNSA2() && !s.Admits(cryptoprofile.Attestation, cs.class) {
				scan.refused = append(scan.refused, fmt.Sprintf("layer %s (tenant %s) names %s, which the profile refuses; its ingest cycles are refused with ingest.attestation_policy_invalid (crypto_profile)", l.ID, tenant, cs.desc))
			}
		}
	}
}

// logPosture logs the §13.12 posture table of the registry at start under
// both profiles, and under cnsa2 the stored layers it refuses at use.
//
// Spec: §13.12 (Posture, Evaluation)
func logPosture(cfg *Config, in postureInputs) {
	for _, line := range in.stored.refused {
		log.Printf("cnsa2: %s", line)
	}
	for _, line := range registryPosture(cfg, in).Lines() {
		log.Print(line)
	}
}

// registryPosture builds the registry's posture table.
func registryPosture(cfg *Config, in postureInputs) cryptoprofile.Table {
	p := postureBuilder{s: cfg.cryptoProfile, strict: cfg.cryptoProfile.WithoutExceptions()}
	p.startupViolations(cfg, in)
	p.signingRow(in)
	p.contentPinRow()
	p.identityRows(cfg, in.runtimeKeys)
	p.objectStoreRows(cfg)
	p.postgresRows(cfg)
	p.gitRows(cfg, in.stored)
	p.attestationRows(cfg, in.stored)
	p.connectionRows(cfg)
	p.auditChainRow(in)
	p.rows = append(p.rows, cryptoprofile.Row{Name: "inbound", State: p.outside(), Setting: p.defaultText("outside Podium; a front end terminates inbound TLS")})
	return cryptoprofile.Table{Settings: p.s, Rows: p.rows}
}

// postureBuilder accumulates the rows of a posture table.
type postureBuilder struct {
	s      cryptoprofile.Settings
	strict cryptoprofile.Settings
	// violated are the surfaces with a startup violation once every entry
	// is removed, which an entry on them covers.
	violated map[cryptoprofile.Surface]bool
	rows     []cryptoprofile.Row
}

// startupViolations records the surfaces the startup checks find a
// violation on without any entry, for the mark of an entry that covers
// none.
func (p *postureBuilder) startupViolations(cfg *Config, in postureInputs) {
	p.violated = map[cryptoprofile.Surface]bool{}
	if !p.s.CNSA2() {
		return
	}
	strictCfg := *cfg
	strictCfg.cryptoProfile = p.strict
	for _, surface := range cryptoStartupViolations(&strictCfg, in.runtimeKeys, in.anchoringOn).Surfaces() {
		p.violated[surface] = true
	}
}

// startupDecided are the surfaces the startup checks evaluate.
var startupDecided = map[cryptoprofile.Surface]bool{
	cryptoprofile.Signing: true, cryptoprofile.Identity: true, cryptoprofile.Postgres: true,
	cryptoprofile.GitTransport: true, cryptoprofile.Attestation: true,
	cryptoprofile.AuditExport: true, cryptoprofile.Tracing: true,
}

// add appends a row of a surface, marking an entry whose startup checks
// found no violation.
func (p *postureBuilder) add(surface cryptoprofile.Surface, name string, state cryptoprofile.State, setting string, warnings []string) {
	row := cryptoprofile.Row{Name: name, State: state, Setting: setting, Warnings: warnings}
	if p.s.CNSA2() && p.s.Level(surface) != cryptoprofile.NoEntry && startupDecided[surface] && !p.violated[surface] {
		row.NoStartupViolation = true
	}
	p.rows = append(p.rows, row)
}

// byProtocol appends the row of a primitive a peer's protocol fixes.
func (p *postureBuilder) byProtocol(name, primitive string) {
	state := cryptoprofile.State("")
	setting := primitive + " (fixed by the peer's protocol)"
	if p.s.CNSA2() {
		state, setting = cryptoprofile.StateByProtocol, primitive
	}
	p.rows = append(p.rows, cryptoprofile.Row{Name: name, State: state, Setting: setting})
}

// outside is the state of a path Podium does not see.
func (p *postureBuilder) outside() cryptoprofile.State {
	if p.s.CNSA2() {
		return cryptoprofile.StateOutside
	}
	return ""
}

// defaultText returns text under default and "" under cnsa2, where the
// state carries the information.
func (p *postureBuilder) defaultText(text string) string {
	if p.s.CNSA2() {
		return ""
	}
	return text
}

// connRow appends the row of a TLS surface whose configuration uses TLS or
// not: under cnsa2 the state follows the entry, and under default the row
// names the TLS the Go clients offer.
func (p *postureBuilder) connRow(surface cryptoprofile.Surface, detail string, usesTLS bool, warnings []string) {
	switch {
	case p.s.CNSA2() && usesTLS:
		p.add(surface, string(surface), p.s.ConnectionState(surface), detail, warnings)
	case p.s.CNSA2():
		p.add(surface, string(surface), cryptoprofile.StateNoCrypto, detail, warnings)
	case usesTLS:
		p.add(surface, string(surface), "", detail+"; TLS with the Go defaults, SecP384r1MLKEM1024 offered", warnings)
	default:
		p.add(surface, string(surface), "", detail+"; no TLS", warnings)
	}
}

// signingRow reports the registry signing key and its verify: keys, and
// warns about an Ed25519 signing key, naming its key_id and the rotation.
//
// Spec: §13.12 (Signing, Posture)
func (p *postureBuilder) signingRow(in postureInputs) {
	if !in.signingOn {
		p.add(cryptoprofile.Signing, "signing", p.noCrypto(), "signing off (PODIUM_SIGN=none)", nil)
		return
	}
	alg := in.signKey.SigningAlgorithm()
	class := signingKeyClass(alg)
	parts := []string{fmt.Sprintf("signing key %s %s", algorithmName(alg), in.signKey.CurrentKeyID())}
	for _, k := range in.signKey.Trusted {
		parts = append(parts, fmt.Sprintf("verify: key %s %s", algorithmName(k.Algorithm()), k.KeyID()))
		if signingKeyClass(k.Algorithm()) < class {
			class = signingKeyClass(k.Algorithm())
		}
	}
	var warnings []string
	if alg == sign.AlgorithmEd25519 {
		warnings = append(warnings, fmt.Sprintf("registry signing key %s is an Ed25519 key; rotate it to ML-DSA-87 with `podium admin signing-key rotate --algorithm ml-dsa-87` by the rotation procedure in the delivery-keys documentation, after every consumer runs a release that implements delivery record version 4", in.signKey.CurrentKeyID()))
	}
	p.add(cryptoprofile.Signing, "signing", p.s.KeyState(cryptoprofile.Signing, class), strings.Join(parts, "; "), warnings)
}

// noCrypto is the state of a surface that uses no cryptography.
func (p *postureBuilder) noCrypto() cryptoprofile.State {
	if p.s.CNSA2() {
		return cryptoprofile.StateNoCrypto
	}
	return ""
}

// contentPinRow reports which content pins the registry answers.
//
// Spec: §13.12 (Surfaces, content-pin)
func (p *postureBuilder) contentPinRow() {
	if p.s.CNSA2() && p.s.Level(cryptoprofile.ContentPin) == cryptoprofile.NoEntry {
		p.add(cryptoprofile.ContentPin, "content-pin", cryptoprofile.StateCNSA2, "sha384: content pins; sha256: content pins refused", nil)
		return
	}
	p.add(cryptoprofile.ContentPin, "content-pin", p.s.ConnectionState(cryptoprofile.ContentPin), "sha256: and sha384: content pins", nil)
}

// identityRows reports the identity provider and the runtime keys, warns
// about an ES256 or EdDSA runtime key, and reports PKCE where the browser
// flow runs.
//
// Spec: §6.3.2, §13.12 (Posture)
func (p *postureBuilder) identityRows(cfg *Config, keys []identity.RuntimeKey) {
	usesTLS := cfg.identityProvider == "oidc-jwt" || cfg.webUIAuth
	if !usesTLS && len(keys) == 0 {
		return
	}
	parts := []string{"provider " + displayOr(cfg.identityProvider, "none")}
	state := cryptoprofile.State("")
	if usesTLS {
		state = p.s.ConnectionState(cryptoprofile.Identity)
	}
	var warnings []string
	for _, rk := range keys {
		parts = append(parts, fmt.Sprintf("runtime key %s (issuer %s)", rk.Algorithm, rk.Issuer))
		state = cryptoprofile.Weaker(state, p.s.KeyState(cryptoprofile.Identity, identityKeyClass(identity.ClassifyJWSKey(rk.Algorithm, rk.Key))))
		if rk.Algorithm == "ES256" || rk.Algorithm == "EdDSA" {
			warnings = append(warnings, fmt.Sprintf("runtime key of issuer %s is %s, a 256-bit elliptic curve; register an ES384, RS256 (RSA of at least 2048 bits), or ML-DSA-87 key", rk.Issuer, rk.Algorithm))
		}
	}
	setting := strings.Join(parts, "; ")
	if !p.s.CNSA2() && usesTLS {
		setting += "; TLS with the Go defaults, SecP384r1MLKEM1024 offered"
	}
	p.add(cryptoprofile.Identity, "identity", state, setting, warnings)
	if cfg.webUIAuth {
		p.byProtocol("identity (PKCE)", "PKCE S256")
	}
}

// displayOr returns v, or alt when v is empty.
func displayOr(v, alt string) string {
	if v == "" {
		return alt
	}
	return v
}

// objectStoreRows reports the S3 object store and its SigV4 signing.
func (p *postureBuilder) objectStoreRows(cfg *Config) {
	if cfg.objectStore != "s3" {
		return
	}
	endpoint := displayOr(cfg.s3Endpoint, "AWS S3")
	p.connRow(cryptoprofile.ObjectStore, "endpoint "+urlHost(endpoint), !strings.HasPrefix(strings.ToLower(cfg.s3Endpoint), "http://"), nil)
	p.byProtocol("objectstore (SigV4)", "SigV4 request signing (HMAC-SHA256)")
}

// urlHost names the host of a URL for a posture row, dropping any userinfo
// and path, or returns the value when it is no URL.
func urlHost(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return raw
	}
	return u.Scheme + "://" + u.Host
}

// postgresRows reports each Postgres connection by its resolved sslmode,
// warns about a client certificate on a 256-bit curve, and reports password
// authentication.
//
// Spec: §13.12 (Postgres under cnsa2, Posture)
func (p *postureBuilder) postgresRows(cfg *Config) {
	conns := postgresConnections(cfg)
	for _, conn := range conns {
		r, ok := resolvePostgres(conn.dsn)
		if !ok {
			continue
		}
		detail := fmt.Sprintf("%s sslmode=%s", conn.setting, r.mode)
		warnings := certWarnings(r.clientCert, r.inline, conn.setting+" client certificate")
		p.connRow(cryptoprofile.Postgres, detail, r.mode != "disable", warnings)
	}
	if len(conns) > 0 {
		p.byProtocol("postgres (password authentication)", "password authentication as the server selects it")
	}
}

// certWarnings returns the posture warning of a client certificate whose
// key is on a 256-bit elliptic curve.
func certWarnings(certPath string, inline bool, setting string) []string {
	if certPath == "" {
		return nil
	}
	data := []byte(certPath)
	if !inline {
		b, err := os.ReadFile(certPath)
		if err != nil {
			return nil
		}
		data = b
	}
	pub, err := cryptoprofile.CertificatePublicKey(data)
	if err != nil || !cryptoprofile.Curve256(pub) {
		return nil
	}
	return []string{fmt.Sprintf("%s holds an %s key, a 256-bit elliptic curve", setting, cryptoprofile.DescribePublicKey(pub))}
}

// gitRows reports the Git sources of the stored layers and the hashes Git
// and the forges fix.
//
// Spec: §13.12 (Git over SSH, Hashes fixed by a protocol)
func (p *postureBuilder) gitRows(cfg *Config, scan storedLayerScan) {
	total := scan.gitHTTPS + scan.gitSSH + scan.gitPlain
	if total == 0 {
		return
	}
	detail := fmt.Sprintf("%d HTTPS, %d SSH, and %d other Git sources", scan.gitHTTPS, scan.gitSSH, scan.gitPlain)
	switch {
	case !p.s.CNSA2():
		p.add(cryptoprofile.GitTransport, "git-transport", "", detail+"; HTTPS with the Go defaults, SSH with the golang.org/x/crypto/ssh defaults", nil)
	case scan.gitHTTPS+scan.gitSSH == 0:
		p.add(cryptoprofile.GitTransport, "git-transport", cryptoprofile.StateNoCrypto, detail, nil)
	case scan.gitSSH > 0:
		p.add(cryptoprofile.GitTransport, "git-transport", p.s.KeyState(cryptoprofile.GitTransport, cryptoprofile.ClassOther), detail, nil)
	default:
		p.add(cryptoprofile.GitTransport, "git-transport", p.s.ConnectionState(cryptoprofile.GitTransport), detail, nil)
	}
	p.byProtocol("git-transport (object IDs)", "Git SHA-1 object IDs")
	p.byProtocol("layer webhook receiver", "inbound forge webhook HMAC-SHA256")
}

// attestationRows reports the signers of every trust policy the registry
// loads, warns about each ECDSA P-256 key-based signer, and reports the
// Sigstore endpoints a certificate signer reaches.
//
// Spec: §4.7.11 (Cryptography profile), §13.12 (Posture)
func (p *postureBuilder) attestationRows(cfg *Config, scan storedLayerScan) {
	signers := append([]classifiedSigner(nil), scan.signers...)
	for _, floorSigner := range cfg.trustFloor.floor.Signers {
		signers = append(signers, classifiedSigner{class: cryptoprofile.ClassOther, desc: "a trust floor certificate signer of issuer " + floorSigner.Issuer})
	}
	for _, req := range cfg.bootstrapReqs.reqs {
		for _, sig := range req.Signers {
			signers = append(signers, classifySigner(sig))
		}
	}
	if len(signers) == 0 {
		return
	}
	class := cryptoprofile.ClassCNSA2
	certificate := false
	seen := map[string]bool{}
	var warnings []string
	for _, cs := range signers {
		if cs.class < class {
			class = cs.class
		}
		certificate = certificate || strings.Contains(cs.desc, "certificate signer")
		if cs.p256 && !seen[cs.desc] {
			seen[cs.desc] = true
			warnings = append(warnings, cs.desc+" holds an ECDSA P-256 key, a 256-bit elliptic curve; register a P-384 or ML-DSA-87 key")
		}
	}
	p.add(cryptoprofile.Attestation, "attestation", p.s.KeyState(cryptoprofile.Attestation, class), fmt.Sprintf("%d configured signers", len(signers)), warnings)
	if certificate {
		pinned := cfg.attestation.rootFile != ""
		detail := "public-good trusted root refresh"
		if pinned {
			detail = "trusted root pinned by " + attestationRootFileEnv + "; no refresh"
		}
		p.connRow(cryptoprofile.Sigstore, detail, !pinned, nil)
	}
}

// connectionRows reports the outbound surfaces that the configuration
// alone describes: webhooks, notification email, audit export, tracing, the
// embedding provider, the vector backend, and the URL probes.
//
// Spec: §13.12 (Surfaces, Posture)
func (p *postureBuilder) connectionRows(cfg *Config) {
	p.webhookRow()
	if np := envValue("PODIUM_NOTIFICATION_PROVIDER"); np == "email" || np == "multi" {
		p.connRow(cryptoprofile.SMTP, "STARTTLS "+string(cfg.notificationSMTPTLS), true, nil)
	}
	p.auditExportRow(cfg)
	if tracing.UsesOTLP() {
		_, cert := otlpClientCertificate()
		endpoint := tracing.OTLPEndpoint()
		p.connRow(cryptoprofile.Tracing, "OTLP "+urlHost(displayOr(endpoint, "default endpoint")), !strings.HasPrefix(strings.ToLower(endpoint), "http://"), certWarnings(cert, false, "the OTLP client certificate"))
	}
	if detail, usesTLS, ok := embeddingEndpoint(cfg); ok {
		p.connRow(cryptoprofile.Embedding, detail, usesTLS, nil)
	}
	if detail, usesTLS, ok := vectorEndpoint(cfg); ok {
		p.connRow(cryptoprofile.Vector, detail, usesTLS, nil)
	}
	if isTrue(envValue("PODIUM_INGEST_OFFLINE")) {
		p.add(cryptoprofile.URLProbes, "url-probes", p.noCrypto(), "off (PODIUM_INGEST_OFFLINE=true)", nil)
	} else {
		p.connRow(cryptoprofile.URLProbes, "HEAD probes of the URLs that authors write", true, nil)
	}
}

// webhookRow reports outbound webhooks and which signature headers they
// carry.
//
// Spec: §7.3.2, §13.12 (Surfaces, webhooks)
func (p *postureBuilder) webhookRow() {
	headers := "X-Podium-Signature (HMAC-SHA256) and X-Podium-Signature-384 (HMAC-SHA-384)"
	if p.s.CNSA2() && p.s.Level(cryptoprofile.Webhooks) != cryptoprofile.BareEntry {
		headers = "X-Podium-Signature-384 (HMAC-SHA-384) alone"
	}
	p.connRow(cryptoprofile.Webhooks, "receivers registered at run time; "+headers, true, nil)
}

// auditExportRow reports the HTTP and OTLP audit destinations and warns
// about a client certificate on a 256-bit curve.
func (p *postureBuilder) auditExportRow(cfg *Config) {
	var tls, plain int
	for _, dest := range splitCSVTrim(cfg.auditLogPath) {
		switch {
		case strings.HasPrefix(dest, "https://"), strings.HasPrefix(dest, "otlp+https://"):
			tls++
		case strings.HasPrefix(dest, "http://"), strings.HasPrefix(dest, "otlp+http://"):
			plain++
		}
	}
	if tls+plain == 0 {
		return
	}
	warnings := certWarnings(envValue("PODIUM_AUDIT_TLS_CERT_FILE"), false, "PODIUM_AUDIT_TLS_CERT_FILE")
	p.connRow(cryptoprofile.AuditExport, fmt.Sprintf("%d TLS and %d plain HTTP or OTLP destinations", tls, plain), tls > 0, warnings)
}

// embeddingEndpoint describes the embedding provider's endpoint.
func embeddingEndpoint(cfg *Config) (detail string, usesTLS, ok bool) {
	switch cfg.embeddingProvider {
	case "openai":
		base := displayOr(cfg.openaiBaseURL, "https://api.openai.com/v1")
		return "openai " + urlHost(base), !strings.HasPrefix(strings.ToLower(base), "http://"), true
	case "voyage", "cohere":
		return cfg.embeddingProvider, true, true
	case "ollama":
		return "ollama " + urlHost(cfg.ollamaURL), strings.HasPrefix(strings.ToLower(cfg.ollamaURL), "https://"), true
	}
	return "", false, false
}

// vectorEndpoint describes an external vector backend's endpoint.
func vectorEndpoint(cfg *Config) (detail string, usesTLS, ok bool) {
	switch cfg.vectorBackend {
	case "pinecone":
		return "pinecone", true, true
	case "weaviate-cloud":
		return "weaviate-cloud " + urlHost(cfg.weaviateURL), !strings.HasPrefix(strings.ToLower(cfg.weaviateURL), "http://"), true
	case "qdrant-cloud":
		return "qdrant-cloud " + urlHost(cfg.qdrantURL), !strings.HasPrefix(strings.ToLower(cfg.qdrantURL), "http://"), true
	}
	return "", false, false
}

// auditChainRow reports the audit chain's schema version and its anchor,
// warns while the registry chain is v1, and warns about an Ed25519 anchor
// key.
//
// Spec: §8.6, §13.12 (Posture)
func (p *postureBuilder) auditChainRow(in postureInputs) {
	links := "audit-event.v2, SHA-384 links"
	chainClass := cryptoprofile.ClassCNSA2
	var warnings []string
	if in.auditVersion < audit.SchemaVersion2 {
		links = "audit-event.v1, SHA-256 links"
		chainClass = cryptoprofile.ClassOther
		warnings = append(warnings, "the audit chain is audit-event.v1; set PODIUM_AUDIT_SCHEMA=2 after telling the audit receivers")
	}
	if !in.anchoringOn {
		state := cryptoprofile.State("")
		if p.s.CNSA2() {
			state = cryptoprofile.StateUnanchored
		}
		p.rows = append(p.rows, cryptoprofile.Row{Name: "audit chain", State: state, Setting: links + "; no anchor signer", Warnings: warnings})
		return
	}
	alg := in.anchorKey.SigningAlgorithm()
	class := signingKeyClass(alg)
	if chainClass < class {
		class = chainClass
	}
	if alg == sign.AlgorithmEd25519 {
		warnings = append(warnings, fmt.Sprintf("the audit anchor key %s is an Ed25519 key; replace it with `podium admin signing-key generate --algorithm ml-dsa-87` at a new path", in.anchorKey.CurrentKeyID()))
	}
	setting := fmt.Sprintf("%s; anchored by the %s key %s", links, algorithmName(alg), in.anchorKey.CurrentKeyID())
	p.rows = append(p.rows, cryptoprofile.Row{Name: "audit chain", State: p.s.KeyState(cryptoprofile.Signing, class), Setting: setting, Warnings: warnings})
}
