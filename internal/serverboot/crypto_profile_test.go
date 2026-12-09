package serverboot

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"log"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/cryptoprofile"
	"github.com/lennylabs/podium/pkg/identity"
	"github.com/lennylabs/podium/pkg/sign"
	"github.com/lennylabs/podium/pkg/store"
)

// cryptoSettings parses the profile and the exceptions or fails the test.
func cryptoSettings(t *testing.T, profile, exceptions string) cryptoprofile.Settings {
	t.Helper()
	s, err := cryptoprofile.Parse(profile, profile != "", exceptions)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// edKeyFile writes a key file whose signing key is Ed25519, with one
// Ed25519 verify: line, and returns its path.
func edKeyFile(t *testing.T) string {
	t.Helper()
	priv, err := sign.GenerateKey(sign.AlgorithmEd25519)
	if err != nil {
		t.Fatal(err)
	}
	old, err := sign.GenerateKey(sign.AlgorithmEd25519)
	if err != nil {
		t.Fatal(err)
	}
	b64 := base64.StdEncoding.EncodeToString
	return writeKeyText(t, "private: "+b64(priv)+"\npublic: "+b64(priv.Public())+"\nverify: "+b64(old.Public())+"\n")
}

// mldsaKeyFile writes a key file whose signing key is ML-DSA-87 and returns
// its path.
func mldsaKeyFile(t *testing.T) string {
	t.Helper()
	seed, err := sign.GenerateKey(sign.AlgorithmMLDSA87)
	if err != nil {
		t.Fatal(err)
	}
	b64 := base64.StdEncoding.EncodeToString
	return writeKeyText(t, "private: "+b64(seed)+"\npublic: "+b64(seed.Public())+"\n")
}

// clientCertFile writes a self-signed certificate on curve and returns the
// path of its PEM file.
func clientCertFile(t *testing.T, curve elliptic.Curve) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(curve, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "alice"}, NotBefore: time.Now(), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "client.crt")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// violatingConfig is a registry configuration with one violation on each
// startup-decided surface but identity, whose runtime keys the caller
// passes.
func violatingConfig(t *testing.T, s cryptoprofile.Settings) *Config {
	t.Helper()
	t.Setenv("PODIUM_SIGN_KEY_PATH", edKeyFile(t))
	t.Setenv("PODIUM_AUDIT_TLS_CERT_FILE", clientCertFile(t, elliptic.P256()))
	t.Setenv("PGSERVICEFILE", filepath.Join(t.TempDir(), "absent"))
	anchor := filepath.Join(t.TempDir(), "audit.key")
	if err := os.Rename(edKeyFile(t), anchor); err != nil {
		t.Fatal(err)
	}
	cfg := &Config{
		cryptoProfile:       s,
		signMode:            "registry-key",
		auditAnchorInterval: 60,
		auditSigningKeyPath: anchor,
		storeType:           "postgres",
		postgresDSN:         "postgres://alice@db.acme.com/podium?sslmode=prefer",
		declaredLayers: []yamlLayerEntry{{
			ID:     "acme-ssh",
			Source: yamlLayerSource{Git: &yamlGitSource{Repo: "git@github.com:acme/skills.git"}},
		}},
	}
	cfg.trustFloor.floor.Signers = []store.TrustFloorSigner{{Issuer: "https://token.actions.githubusercontent.com"}}
	cfg.trustFloor.source = "PODIUM_LAYER_TRUST_FLOOR_FILE"
	return cfg
}

// rsaRuntimeKey is a runtime record of alg over an RSA key of bits.
func rsaRuntimeKey(t *testing.T, alg string, bits int) identity.RuntimeKey {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, bits)
	if err != nil {
		t.Fatal(err)
	}
	return identity.RuntimeKey{Issuer: "runtime-" + strings.ToLower(alg), Algorithm: alg, Key: &k.PublicKey}
}

// Spec: §13.12 (Cryptography profile, Values the registry refuses)
func TestValidate_CryptoProfileSettings(t *testing.T) {
	cases := []struct {
		name, profile, exceptions, want string
		set                             bool
	}{
		{"empty profile", "", "", "PODIUM_CRYPTO_PROFILE", true},
		{"white-space profile", "  ", "", "PODIUM_CRYPTO_PROFILE", true},
		{"unknown profile", "CNSA2", "", "PODIUM_CRYPTO_PROFILE", true},
		{"unknown surface", "cnsa2", "identiy", "PODIUM_CRYPTO_EXCEPTIONS", true},
		{"cnsa1 on signing", "default", "signing:cnsa1", "PODIUM_CRYPTO_EXCEPTIONS", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PODIUM_CRYPTO_PROFILE", tc.profile)
			t.Setenv("PODIUM_CRYPTO_EXCEPTIONS", tc.exceptions)
			cfg := LoadConfig()
			err := cfg.validate()
			if err == nil || !strings.Contains(err.Error(), "config.invalid") || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("validate = %v, want config.invalid naming %s", err, tc.want)
			}
			found := false
			for _, e := range cfg.SettingErrors() {
				found = found || strings.Contains(e.Error(), tc.want)
			}
			if !found {
				t.Errorf("SettingErrors does not report %s", tc.want)
			}
		})
	}
	t.Run("cnsa2 with entries", func(t *testing.T) {
		t.Setenv("PODIUM_CRYPTO_PROFILE", "cnsa2")
		t.Setenv("PODIUM_CRYPTO_EXCEPTIONS", " identity:cnsa1, objectstore ")
		cfg := LoadConfig()
		if cfg.cryptoProfileErr != nil || !cfg.cryptoProfile.CNSA2() || cfg.cryptoProfile.Level(cryptoprofile.Identity) != cryptoprofile.CNSA1Entry {
			t.Fatalf("profile = %s, %v", cfg.cryptoProfile.Describe(), cfg.cryptoProfileErr)
		}
	})
}

// Spec: §13.12 (Evaluation) — one refusal names every violation the
// configuration shows, each with its surface and the entry that admits it.
func TestRefuseCryptoProfile_ListsEveryViolation(t *testing.T) {
	cfg := violatingConfig(t, cryptoSettings(t, "cnsa2", ""))
	keys := []identity.RuntimeKey{rsaRuntimeKey(t, "RS256", 2048)}
	err := refuseCryptoProfile(cfg, keys, true)
	if !errors.Is(err, cryptoprofile.ErrViolation) {
		t.Fatalf("refuseCryptoProfile = %v, want config.crypto_profile_violation", err)
	}
	msg := err.Error()
	for _, want := range []string{
		"config.crypto_profile_violation",
		"signing: PODIUM_SIGN_KEY_PATH",
		"holds an Ed25519 signing key (entry: signing)",
		"holds an Ed25519 verify: key",
		"holds an Ed25519 anchor key (entry: signing)",
		`identity: PODIUM_RUNTIME_KEYS_PATH holds the RS256 record of issuer "runtime-rs256" (entry: identity)`,
		"postgres: PODIUM_POSTGRES_DSN uses sslmode=prefer",
		"git-transport: the declared layer acme-ssh fetches its Git source over SSH (entry: git-transport)",
		"attestation: the trust floor (PODIUM_LAYER_TRUST_FLOOR_FILE) names a certificate signer",
		"audit-export: PODIUM_AUDIT_TLS_CERT_FILE holds a client certificate with an ECDSA P-256 key (entry: audit-export)",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("refusal lacks %q:\n%s", want, msg)
		}
	}
	// Each entry admits its violation.
	cfg.cryptoProfile = cryptoSettings(t, "cnsa2", "signing,identity,postgres,git-transport,attestation,audit-export")
	if err := refuseCryptoProfile(cfg, keys, true); err != nil {
		t.Fatalf("with every entry: %v", err)
	}
	// Under default nothing is refused.
	cfg.cryptoProfile = cryptoSettings(t, "", "")
	if err := refuseCryptoProfile(cfg, keys, true); err != nil {
		t.Fatalf("default refused: %v", err)
	}
}

// Spec: §6.3.2, §13.12 (Exception levels) — identity:cnsa1 admits ES384
// and RS384 over RSA of 3072 bits and refuses RS256.
func TestRefuseCryptoProfile_IdentityLevels(t *testing.T) {
	es, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	s := cryptoSettings(t, "cnsa2", "identity:cnsa1")
	cfg := &Config{cryptoProfile: s, signMode: "none"}
	admitted := []identity.RuntimeKey{{Issuer: "es", Algorithm: "ES384", Key: &es.PublicKey}, rsaRuntimeKey(t, "RS384", 3072)}
	if err := refuseCryptoProfile(cfg, admitted, false); err != nil {
		t.Fatalf("identity:cnsa1 refused %v", err)
	}
	err := refuseCryptoProfile(cfg, []identity.RuntimeKey{rsaRuntimeKey(t, "RS256", 3072)}, false)
	if err == nil || !strings.Contains(err.Error(), "RS256 record") || !strings.Contains(err.Error(), "(entry: identity)") {
		t.Fatalf("RS256 under identity:cnsa1: %v", err)
	}
}

// Spec: §13.12 (Postgres under cnsa2, Client certificates)
func TestPostgresViolations(t *testing.T) {
	t.Setenv("PGSERVICEFILE", filepath.Join(t.TempDir(), "absent"))
	s := cryptoSettings(t, "cnsa2", "postgres:cnsa1")
	p384 := clientCertFile(t, elliptic.P384())
	cases := []struct {
		dsn     string
		refused bool
	}{
		{"postgres://alice@db.acme.com/p?sslmode=disable", false},
		{"postgres://alice@db.acme.com/p?sslmode=require", false},
		{"postgres://alice@db.acme.com/p", false},
		{"postgres://alice@db.acme.com/p?sslmode=allow", true},
		{"postgres://alice@db.acme.com/p?sslmode=prefer", true},
		{"postgres://alice@db.acme.com/p?sslmode=verify-full&sslsni=0", true},
		{"postgres://alice@db.acme.com/p?sslmode=verify-ca&sslsni=0", true},
		{"postgres://alice@db.acme.com/p?sslmode=verify-full&sslcert=" + p384 + "&sslkey=" + p384, false},
		{"postgres://alice@db.acme.com/p?sslmode=require&sslcert=" + clientCertFile(t, elliptic.P256()) + "&sslkey=x", true},
		{"::not a dsn", false},
	}
	for _, tc := range cases {
		var v cryptoprofile.Violations
		postgresViolations(s, postgresConnection{"PODIUM_PGVECTOR_DSN", tc.dsn}, &v)
		if got := len(v) > 0; got != tc.refused {
			t.Errorf("%s: violations %v, want refused=%v", tc.dsn, v, tc.refused)
		}
	}
	cfg := &Config{storeType: "postgres", postgresDSN: "postgres://a@b/c", vectorBackend: "pgvector", pgvectorDSN: "postgres://a@d/e"}
	if conns := postgresConnections(cfg); len(conns) != 2 || conns[1].setting != "PODIUM_PGVECTOR_DSN" {
		t.Fatalf("postgresConnections = %+v", conns)
	}
}

// Spec: §4.7.11 (Cryptography profile) — a key-based signer is classified by
// its key, and a certificate signer reads as neither suite.
func TestAttestationSignerClass(t *testing.T) {
	cases := []struct {
		sig  store.TrustSigner
		want cryptoprofile.Class
	}{
		{store.TrustSigner{Issuer: "https://issuer.acme.com", Identity: "alice@acme.com"}, cryptoprofile.ClassOther},
		{store.TrustSigner{PublicKey: testPublicKeyPEM(t, elliptic.P256())}, cryptoprofile.ClassOther},
		{store.TrustSigner{PublicKey: testPublicKeyPEM(t, elliptic.P384())}, cryptoprofile.ClassCNSA1},
		{store.TrustSigner{PublicKey: "not a key"}, cryptoprofile.ClassOther},
	}
	for _, tc := range cases {
		if got, _ := attestationSignerClass(tc.sig); got != tc.want {
			t.Errorf("attestationSignerClass(%+v) = %v, want %v", tc.sig.Issuer+tc.sig.PublicKey[:min(10, len(tc.sig.PublicKey))], got, tc.want)
		}
	}
	s := cryptoSettings(t, "cnsa2", "attestation:cnsa1")
	cfg := &Config{cryptoProfile: s, signMode: "none"}
	cfg.bootstrapReqs.reqs = []store.TrustRequirement{{Signers: []store.TrustSigner{{PublicKey: testPublicKeyPEM(t, elliptic.P384())}}}}
	if err := refuseCryptoProfile(cfg, nil, false); err != nil {
		t.Fatalf("attestation:cnsa1 refused a P-384 signer: %v", err)
	}
	cfg.bootstrapReqs.reqs[0].Signers = append(cfg.bootstrapReqs.reqs[0].Signers, store.TrustSigner{PublicKey: testPublicKeyPEM(t, elliptic.P256())})
	if err := refuseCryptoProfile(cfg, nil, false); err == nil || !strings.Contains(err.Error(), layerTrustRequirementsFileEnv) {
		t.Fatalf("a P-256 signer under attestation:cnsa1: %v", err)
	}
}

// Spec: §13.12 (Client certificates) — the OTLP client certificate is read
// while traces export over OTLP.
func TestOTLPClientCertificateViolation(t *testing.T) {
	cert := clientCertFile(t, elliptic.P256())
	t.Setenv("PODIUM_TRACING", "otlp")
	t.Setenv("OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE", cert)
	cfg := &Config{cryptoProfile: cryptoSettings(t, "cnsa2", ""), signMode: "none"}
	err := refuseCryptoProfile(cfg, nil, false)
	if err == nil || !strings.Contains(err.Error(), "tracing: OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE") {
		t.Fatalf("OTLP client certificate: %v", err)
	}
	t.Setenv("PODIUM_TRACING", "off")
	if err := refuseCryptoProfile(cfg, nil, false); err != nil {
		t.Fatalf("a certificate of tracing that is off was checked: %v", err)
	}
}

// Spec: §13.12 (Posture) — the table under default reports algorithms and
// warns about each 256-bit curve and a v1 audit chain, refusing nothing.
func TestRegistryPosture_Default(t *testing.T) {
	t.Setenv("PODIUM_AUDIT_TLS_CERT_FILE", clientCertFile(t, elliptic.P256()))
	ed, _ := sign.GenerateKey(sign.AlgorithmEd25519)
	anchor, _ := sign.GenerateKey(sign.AlgorithmEd25519)
	edPub, _, _ := ed25519.GenerateKey(rand.Reader)
	cfg := &Config{cryptoProfile: cryptoSettings(t, "", ""), identityProvider: "oidc-jwt", objectStore: "s3", auditLogPath: "https://siem.acme.com/ingest"}
	cfg.bootstrapReqs.reqs = []store.TrustRequirement{{Signers: []store.TrustSigner{{PublicKey: testPublicKeyPEM(t, elliptic.P256())}}}}
	in := postureInputs{
		signingOn:    true,
		signKey:      sign.RegistryManagedKey{PrivateKey: ed},
		anchoringOn:  true,
		anchorKey:    sign.RegistryManagedKey{PrivateKey: anchor},
		auditVersion: audit.SchemaVersion,
		runtimeKeys:  []identity.RuntimeKey{{Issuer: "runtime-a", Algorithm: "EdDSA", Key: edPub}},
	}
	got := strings.Join(registryPosture(cfg, in).Lines(), "\n")
	for _, want := range []string{
		"posture: cryptography profile default, exceptions none",
		"posture: signing: signing key Ed25519 " + ed.Public().KeyID(),
		"posture: objectstore: endpoint AWS S3; TLS with the Go defaults, SecP384r1MLKEM1024 offered",
		"posture: objectstore (SigV4): SigV4 request signing (HMAC-SHA256) (fixed by the peer's protocol)",
		"posture: audit chain: audit-event.v1, SHA-256 links; anchored by the Ed25519 key",
		"posture: WARNING: signing: registry signing key " + ed.Public().KeyID() + " is an Ed25519 key",
		"posture: WARNING: identity: runtime key of issuer runtime-a is EdDSA",
		"posture: WARNING: attestation: the ECDSA P-256 key-based signer",
		"posture: WARNING: audit-export: PODIUM_AUDIT_TLS_CERT_FILE holds an ECDSA P-256 key",
		"posture: WARNING: audit chain: the audit chain is audit-event.v1",
		"posture: WARNING: audit chain: the audit anchor key " + anchor.Public().KeyID() + " is an Ed25519 key",
		"posture: inbound: outside Podium; a front end terminates inbound TLS",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("posture lacks %q:\n%s", want, got)
		}
	}
}

// Spec: §13.12 (Posture) — under cnsa2 each row holds a state, an entry
// whose startup checks found no violation is marked, and a v2 audit chain
// without an anchor is unanchored.
func TestRegistryPosture_CNSA2States(t *testing.T) {
	t.Setenv("PODIUM_SIGN_KEY_PATH", mldsaKeyFile(t))
	t.Setenv("PODIUM_INGEST_OFFLINE", "true")
	seed, _ := sign.GenerateKey(sign.AlgorithmMLDSA87)
	cfg := &Config{
		cryptoProfile:     cryptoSettings(t, "cnsa2", "signing,webhooks:cnsa1,embedding"),
		signMode:          "registry-key",
		embeddingProvider: "ollama",
		ollamaURL:         "http://localhost:11434",
		vectorBackend:     "qdrant-cloud",
		qdrantURL:         "https://q.acme.com",
	}
	in := postureInputs{signingOn: true, signKey: sign.RegistryManagedKey{PrivateKey: seed}, auditVersion: audit.SchemaVersion2}
	got := strings.Join(registryPosture(cfg, in).Lines(), "\n")
	for _, want := range []string{
		"posture: signing: cnsa2, signing key ML-DSA-87 " + seed.Public().KeyID() + " (the entry covers no startup violation)",
		"posture: content-pin: cnsa2, sha384: content pins; sha256: content pins refused",
		"posture: webhooks: excepted:cnsa1, receivers registered at run time; X-Podium-Signature-384 (HMAC-SHA-384) alone",
		"posture: embedding: no cryptography, ollama http://localhost:11434",
		"posture: vector: cnsa2, qdrant-cloud https://q.acme.com",
		"posture: url-probes: no cryptography, off (PODIUM_INGEST_OFFLINE=true)",
		"posture: audit chain: unanchored, audit-event.v2, SHA-384 links; no anchor signer",
		"posture: inbound: outside Podium",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("posture lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "WARNING") {
		t.Errorf("an ML-DSA-87 registry with a v2 chain drew a warning:\n%s", got)
	}
	// An entry that covers a startup violation carries no mark.
	t.Setenv("PODIUM_SIGN_KEY_PATH", edKeyFile(t))
	ed, _ := sign.GenerateKey(sign.AlgorithmEd25519)
	in.signKey = sign.RegistryManagedKey{PrivateKey: ed}
	got = strings.Join(registryPosture(cfg, in).Lines(), "\n")
	if !strings.Contains(got, "posture: signing: excepted, signing key Ed25519") || strings.Contains(got, "signing key Ed25519 "+ed.Public().KeyID()+" (the entry") {
		t.Errorf("an Ed25519 key under a signing entry:\n%s", got)
	}
}

// Spec: §13.12 (Evaluation, Posture) — the stored layers a cnsa2 registry
// refuses at use are named, a layer whose resolved mode is none is not, and
// the Git rows count the transports.
func TestScanStoredLayers(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	p256 := store.TrustSigner{PublicKey: testPublicKeyPEM(t, elliptic.P256())}
	for _, l := range []store.LayerConfig{
		{TenantID: "t", ID: "acme-ssh", SourceType: "git", Repo: "git@github.com:acme/x.git"},
		{TenantID: "t", ID: "acme-https", SourceType: "git", Repo: "https://github.com/acme/y.git", TrustMode: "require", TrustRequirements: []store.TrustRequirement{{Signers: []store.TrustSigner{p256}, CoversLayer: true}}},
		{TenantID: "t", ID: "acme-none", SourceType: "git", Repo: "git://git.acme.com/z.git", TrustMode: "none", TrustRequirements: []store.TrustRequirement{{Signers: []store.TrustSigner{p256}, CoversLayer: true}}},
	} {
		if err := st.PutLayerConfig(ctx, l); err != nil {
			t.Fatal(err)
		}
	}
	scan := scanStoredLayers(ctx, st, []string{"t"}, nil, "", cryptoSettings(t, "cnsa2", ""))
	if scan.gitSSH != 1 || scan.gitHTTPS != 1 || scan.gitPlain != 1 || len(scan.signers) != 1 {
		t.Fatalf("scan = %+v", scan)
	}
	refused := strings.Join(scan.refused, "\n")
	if !strings.Contains(refused, "layer acme-ssh (tenant t) fetches its Git source over SSH") || !strings.Contains(refused, "layer acme-https (tenant t) names the ECDSA P-256 key-based signer") || strings.Contains(refused, "acme-none") {
		t.Fatalf("refused lines:\n%s", refused)
	}
	cfg := &Config{cryptoProfile: cryptoSettings(t, "cnsa2", "git-transport")}
	got := strings.Join(registryPosture(cfg, postureInputs{stored: scan, auditVersion: audit.SchemaVersion2}).Lines(), "\n")
	for _, want := range []string{
		"posture: git-transport: excepted, 1 HTTPS, 1 SSH, and 1 other Git sources",
		"posture: git-transport (object IDs): by protocol, Git SHA-1 object IDs",
		"posture: layer webhook receiver: by protocol, inbound forge webhook HMAC-SHA256",
		"posture: attestation: excepted, 1 configured signers",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("posture lacks %q:\n%s", want, got)
		}
	}
	if def := scanStoredLayers(ctx, st, []string{"t"}, nil, "", cryptoSettings(t, "", "")); len(def.refused) != 0 {
		t.Fatalf("default named a refused layer: %v", def.refused)
	}
}

// declaredEntry decodes one registry.yaml layer entry.
func declaredEntry(t *testing.T, doc string) yamlLayerEntry {
	t.Helper()
	var e yamlLayerEntry
	if err := yaml.Unmarshal([]byte(doc), &e); err != nil {
		t.Fatal(err)
	}
	return e
}

// Spec: §4.7.11 (Cryptography profile), §13.12 (Evaluation, Git over SSH) —
// a declared layer's key-based signer and its HTTPS source are evaluated
// at startup: a P-256 signer needs a bare attestation entry and an HTTPS
// source needs none.
func TestRefuseCryptoProfile_DeclaredLayers(t *testing.T) {
	pub := testPublicKeyPEM(t, elliptic.P256())
	entry := declaredEntry(t, "id: acme-team\nsource:\n  git:\n    repo: https://github.com/acme/team.git\ntrust_mode: require\ntrust_requirements:\n  - covers_layer: true\n    signers:\n      - public_key: "+yamlBlockScalar(pub, 10))
	cfg := &Config{cryptoProfile: cryptoSettings(t, "cnsa2", ""), signMode: "none", declaredLayers: []yamlLayerEntry{entry}}
	err := refuseCryptoProfile(cfg, nil, false)
	if err == nil || !strings.Contains(err.Error(), "attestation: the declared layer acme-team names the ECDSA P-256 key-based signer") || strings.Contains(err.Error(), "git-transport") {
		t.Fatalf("declared layer: %v", err)
	}
	cfg.cryptoProfile = cryptoSettings(t, "cnsa2", "attestation")
	if err := refuseCryptoProfile(cfg, nil, false); err != nil {
		t.Fatalf("with attestation excepted: %v", err)
	}
	// A declared layer whose policy breaks a rule is left to the policy
	// check, which refuses it before this evaluation.
	bad := declaredEntry(t, "id: acme-bad\nsource:\n  git:\n    repo: https://github.com/acme/bad.git\ntrust_mod: require\n")
	cfg.declaredLayers = []yamlLayerEntry{bad}
	cfg.cryptoProfile = cryptoSettings(t, "cnsa2", "")
	if err := refuseCryptoProfile(cfg, nil, false); err != nil {
		t.Fatalf("a policy that breaks a rule: %v", err)
	}
}

// Spec: §13.12 (Posture) — the rows of every outbound surface the
// configuration describes, under default and under cnsa2.
func TestRegistryPosture_ConnectionRows(t *testing.T) {
	t.Setenv("PGSERVICEFILE", filepath.Join(t.TempDir(), "absent"))
	t.Setenv("PODIUM_NOTIFICATION_PROVIDER", "email")
	t.Setenv("PODIUM_TRACING", "otlp")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "http://otel.acme.com:4318")
	t.Setenv("OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE", clientCertFile(t, elliptic.P256()))
	t.Setenv("PODIUM_INGEST_OFFLINE", "")
	cfg := &Config{
		cryptoProfile:     cryptoSettings(t, "", ""),
		storeType:         "postgres",
		postgresDSN:       "postgres://alice@db.acme.com/podium?sslmode=disable",
		vectorBackend:     "pgvector",
		pgvectorDSN:       "postgres://alice@vec.acme.com/podium?sslmode=require&sslcert=" + clientCertFile(t, elliptic.P256()) + "&sslkey=x",
		embeddingProvider: "openai",
		webUIAuth:         true,
		auditLogPath:      "http://siem.acme.com/ingest",
	}
	cfg.notificationSMTPTLS = "required"
	cfg.trustFloor.floor.Signers = []store.TrustFloorSigner{{Issuer: "https://token.actions.githubusercontent.com"}}
	cfg.attestation.rootFile = "/etc/podium/root.json"
	scan := storedLayerScan{gitPlain: 1, gitHTTPS: 1}
	got := strings.Join(registryPosture(cfg, postureInputs{stored: scan, auditVersion: audit.SchemaVersion2}).Lines(), "\n")
	for _, want := range []string{
		"posture: postgres: PODIUM_POSTGRES_DSN sslmode=disable; no TLS",
		"posture: postgres: PODIUM_PGVECTOR_DSN sslmode=require; TLS with the Go defaults",
		"posture: postgres (password authentication): password authentication as the server selects it (fixed by the peer's protocol)",
		"posture: WARNING: postgres: PODIUM_PGVECTOR_DSN client certificate holds an ECDSA P-256 key",
		"posture: identity: provider none; TLS with the Go defaults",
		"posture: identity (PKCE): PKCE S256",
		"posture: git-transport: 1 HTTPS, 0 SSH, and 1 other Git sources; HTTPS with the Go defaults",
		"posture: attestation: 1 configured signers",
		"posture: sigstore: trusted root pinned by PODIUM_ATTESTATION_TRUSTED_ROOT_FILE; no refresh; no TLS",
		"posture: smtp: STARTTLS required; TLS with the Go defaults",
		"posture: audit-export: 0 TLS and 1 plain HTTP or OTLP destinations; no TLS",
		"posture: tracing: OTLP http://otel.acme.com:4318; no TLS",
		"posture: WARNING: tracing: the OTLP client certificate holds an ECDSA P-256 key",
		"posture: embedding: openai https://api.openai.com; TLS with the Go defaults",
		"posture: url-probes: HEAD probes of the URLs that authors write; TLS",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("posture lacks %q:\n%s", want, got)
		}
	}
	cfg.cryptoProfile = cryptoSettings(t, "cnsa2", "postgres,attestation")
	cfg.attestation.rootFile = ""
	cfg.embeddingProvider, cfg.vectorBackend, cfg.weaviateURL = "voyage", "weaviate-cloud", "https://w.acme.com"
	got = strings.Join(registryPosture(cfg, postureInputs{stored: storedLayerScan{gitPlain: 1}, auditVersion: audit.SchemaVersion2}).Lines(), "\n")
	for _, want := range []string{
		"posture: postgres: no cryptography, PODIUM_POSTGRES_DSN sslmode=disable",
		"posture: postgres (password authentication): by protocol",
		"posture: git-transport: no cryptography, 0 HTTPS, 0 SSH, and 1 other Git sources",
		"posture: attestation: excepted, 1 configured signers (the entry covers no startup violation)",
		"posture: sigstore: cnsa2, public-good trusted root refresh",
		"posture: embedding: cnsa2, voyage",
		"posture: vector: cnsa2, weaviate-cloud https://w.acme.com",
	} {
		if strings.Contains(want, "(the entry covers no startup violation)") {
			// The floor names a certificate signer, which is a startup
			// violation the entry covers, so the row carries no mark.
			want = strings.TrimSuffix(want, " (the entry covers no startup violation)")
			if !strings.Contains(got, want) || strings.Contains(got, want+" (the entry") {
				t.Errorf("attestation row: want %q without the mark:\n%s", want, got)
			}
			continue
		}
		if !strings.Contains(got, want) {
			t.Errorf("posture lacks %q:\n%s", want, got)
		}
	}
	cfg.vectorBackend, cfg.embeddingProvider = "pinecone", "cohere"
	if got := strings.Join(registryPosture(cfg, postureInputs{auditVersion: audit.SchemaVersion2}).Lines(), "\n"); !strings.Contains(got, "posture: vector: cnsa2, pinecone") || !strings.Contains(got, "posture: embedding: cnsa2, cohere") {
		t.Errorf("pinecone and cohere:\n%s", got)
	}
}

// Spec: §13.12 (Evaluation, Client certificates) — an ML-DSA-87 runtime key
// needs no entry, a certificate file that cannot be read or parsed is left
// to its own setting's check, and the start log names each stored layer the
// profile refuses at use.
func TestCryptoStartup_EdgeCases(t *testing.T) {
	ml, err := mldsa.GenerateKey(mldsa.MLDSA87())
	if err != nil {
		t.Fatal(err)
	}
	s := cryptoSettings(t, "cnsa2", "")
	var v cryptoprofile.Violations
	runtimeKeyViolations(s, []identity.RuntimeKey{{Issuer: "ml", Algorithm: identity.AlgMLDSA87, Key: ml.PublicKey()}}, &v)
	garbage := filepath.Join(t.TempDir(), "garbage.pem")
	if err := os.WriteFile(garbage, []byte("not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	clientCertViolation(s, cryptoprofile.AuditExport, "PODIUM_AUDIT_TLS_CERT_FILE", filepath.Join(t.TempDir(), "absent.pem"), &v)
	clientCertViolation(s, cryptoprofile.AuditExport, "PODIUM_AUDIT_TLS_CERT_FILE", garbage, &v)
	if len(v) != 0 {
		t.Fatalf("violations = %+v", v)
	}
	if certWarnings(filepath.Join(t.TempDir(), "absent.pem"), false, "x") != nil || certWarnings(garbage, false, "x") != nil || certWarnings("", false, "x") != nil {
		t.Fatal("an unreadable certificate drew a warning")
	}
	if algorithmName("") != "unknown-algorithm" {
		t.Fatal("algorithmName fallback")
	}
	t.Setenv("PODIUM_TRACING", "otlp")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_CLIENT_CERTIFICATE", "")
	t.Setenv("OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE", "")
	if name, path := otlpClientCertificate(); name != "" || path != "" {
		t.Fatalf("otlpClientCertificate = %q %q", name, path)
	}
	var buf strings.Builder
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	logPosture(&Config{cryptoProfile: s}, postureInputs{stored: storedLayerScan{refused: []string{"layer acme-ssh (tenant t) fetches its Git source over SSH"}}, auditVersion: audit.SchemaVersion2})
	if got := buf.String(); !strings.Contains(got, "cnsa2: layer acme-ssh (tenant t) fetches its Git source over SSH") || !strings.Contains(got, "posture: cryptography profile cnsa2") {
		t.Fatalf("start log:\n%s", got)
	}
}
