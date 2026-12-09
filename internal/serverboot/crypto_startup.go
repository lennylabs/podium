package serverboot

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/lib/pq"

	"github.com/lennylabs/podium/pkg/cryptoprofile"
	"github.com/lennylabs/podium/pkg/identity"
	"github.com/lennylabs/podium/pkg/layer/source"
	"github.com/lennylabs/podium/pkg/sign"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/tracing"
)

// refuseCryptoProfile makes the §13.12 startup evaluation of the cnsa2
// profile against the registry's own configuration and refuses the start
// with one config.crypto_profile_violation that lists every violation. It
// runs in preflightStart, before the listener binds and before anything is
// written. It reads the key files without generating one: a missing key
// file is generated later as an ML-DSA-87 key, which the profile admits, so
// the outcome is the one the evaluation after generation would reach. A key
// file that does not read is left to its loader, which refuses it with its
// own code.
//
// Spec: §13.12 (Cryptography profile, Evaluation)
func refuseCryptoProfile(cfg *Config, runtimeKeys []identity.RuntimeKey, fileDest bool) error {
	if !cfg.cryptoProfile.CNSA2() {
		return nil
	}
	return cryptoStartupViolations(cfg, runtimeKeys, fileDest).Err()
}

// cryptoStartupViolations collects the startup violations of the registry's
// configuration: its signing, verify:, and anchor keys, its runtime keys,
// the signers of its configured trust policies, the SSH sources of its
// declared layers, its Postgres connections, and its client certificates.
//
// Spec: §13.12 (Evaluation)
func cryptoStartupViolations(cfg *Config, runtimeKeys []identity.RuntimeKey, fileDest bool) cryptoprofile.Violations {
	s := cfg.cryptoProfile
	var v cryptoprofile.Violations
	signingKeyViolations(cfg, s, fileDest, &v)
	runtimeKeyViolations(s, runtimeKeys, &v)
	trustPolicyViolations(cfg, s, &v)
	declaredSourceViolations(cfg, s, &v)
	for _, conn := range postgresConnections(cfg) {
		postgresViolations(s, conn, &v)
	}
	if path := envValue("PODIUM_AUDIT_TLS_CERT_FILE"); path != "" {
		clientCertViolation(s, cryptoprofile.AuditExport, "PODIUM_AUDIT_TLS_CERT_FILE", path, &v)
	}
	if name, path := otlpClientCertificate(); path != "" {
		clientCertViolation(s, cryptoprofile.Tracing, name, path, &v)
	}
	return v
}

// signingKeyClass is the class of a registry-managed key algorithm: an
// ML-DSA-87 key meets CNSA 2.0, and an Ed25519 key meets neither suite.
func signingKeyClass(alg sign.Algorithm) cryptoprofile.Class {
	if alg == sign.AlgorithmMLDSA87 {
		return cryptoprofile.ClassCNSA2
	}
	return cryptoprofile.ClassOther
}

// signingKeyViolations checks the registry signing key and its verify: keys
// while signing is on, and the anchor key while anchoring runs.
//
// Spec: §13.12 (Signing, Evaluation)
func signingKeyViolations(cfg *Config, s cryptoprofile.Settings, fileDest bool, v *cryptoprofile.Violations) {
	if registrySigningEnabled(cfg.signMode) {
		if path, err := registrySigningKeyPath(envValue("PODIUM_SIGN_KEY_PATH")); err == nil {
			if kf, ok := readExistingKeyFile(path); ok {
				alg := kf.Private.Algorithm()
				v.Check(s, signingKeyClass(alg), cryptoprofile.Violation{Surface: cryptoprofile.Signing, Setting: "PODIUM_SIGN_KEY_PATH (" + path + ")", Detail: "holds an " + algorithmName(alg) + " signing key"})
				for _, k := range kf.Verify {
					v.Check(s, signingKeyClass(k.Algorithm()), cryptoprofile.Violation{Surface: cryptoprofile.Signing, Setting: "PODIUM_SIGN_KEY_PATH (" + path + ")", Detail: "holds an " + algorithmName(k.Algorithm()) + " verify: key " + k.KeyID()})
				}
			}
		}
	}
	if cfg.auditAnchorInterval <= 0 || !fileDest {
		return
	}
	if path, err := auditKeyPath(cfg.auditSigningKeyPath); err == nil {
		if kf, ok := readExistingKeyFile(path); ok {
			alg := kf.Private.Algorithm()
			v.Check(s, signingKeyClass(alg), cryptoprofile.Violation{Surface: cryptoprofile.Signing, Setting: "PODIUM_AUDIT_SIGNING_KEY_PATH (" + path + ")", Detail: "holds an " + algorithmName(alg) + " anchor key"})
		}
	}
}

// readExistingKeyFile reads a key file that exists and parses, and reports
// false for a missing or unreadable one.
func readExistingKeyFile(path string) (sign.KeyFile, bool) {
	kf, err := sign.ReadKeyFile(path)
	if err != nil {
		return sign.KeyFile{}, false
	}
	return kf, true
}

// algorithmName names a registry-managed key algorithm in a message.
func algorithmName(alg sign.Algorithm) string {
	switch alg {
	case sign.AlgorithmMLDSA87:
		return "ML-DSA-87"
	case sign.AlgorithmEd25519:
		return "Ed25519"
	}
	return "unknown-algorithm"
}

// identityKeyClass maps the §6.3.3 classification of a JWS key to the
// profile's class.
func identityKeyClass(c identity.KeyClass) cryptoprofile.Class {
	switch c {
	case identity.KeyClassCNSA2:
		return cryptoprofile.ClassCNSA2
	case identity.KeyClassCNSA1:
		return cryptoprofile.ClassCNSA1
	}
	return cryptoprofile.ClassOther
}

// runtimeKeyViolations checks each §6.3.2 runtime record: an ML-DSA-87
// record is admitted, an ES384, RS384, or RS512 record over RSA of at least
// 3072 bits needs identity:cnsa1, and every other record a bare identity
// entry.
//
// Spec: §6.3.2 (Runtime key algorithms), §13.12 (Evaluation)
func runtimeKeyViolations(s cryptoprofile.Settings, keys []identity.RuntimeKey, v *cryptoprofile.Violations) {
	for _, rk := range keys {
		c := identityKeyClass(identity.ClassifyJWSKey(rk.Algorithm, rk.Key))
		v.Check(s, c, cryptoprofile.Violation{Surface: cryptoprofile.Identity, Setting: "PODIUM_RUNTIME_KEYS_PATH", Detail: fmt.Sprintf("holds the %s record of issuer %q", rk.Algorithm, rk.Issuer)})
	}
}

// attestationSignerClass classifies a §4.7.11 trust policy signer: a
// key-based signer by its key's algorithm, and a certificate signer, whose
// bundles are signed under ECDSA P-256 certificates, as neither suite. A
// public key that does not parse is left to the policy rules, which refuse
// it, and reads as neither suite here. It also names the signer.
//
// Spec: §4.7.11 (Cryptography profile)
func attestationSignerClass(sig store.TrustSigner) (cryptoprofile.Class, string) {
	if sig.PublicKey == "" {
		return cryptoprofile.ClassOther, fmt.Sprintf("the certificate signer %q of issuer %q", sig.Identity, sig.Issuer)
	}
	key, err := sign.ParseAttestationPublicKey(sig.PublicKey)
	if err != nil {
		return cryptoprofile.ClassOther, "a key-based signer whose key does not parse"
	}
	desc := fmt.Sprintf("the %s key-based signer %s", key.Algorithm(), key.ID())
	switch key.CNSAClass() {
	case sign.CNSA20:
		return cryptoprofile.ClassCNSA2, desc
	case sign.CNSA10:
		return cryptoprofile.ClassCNSA1, desc
	}
	return cryptoprofile.ClassOther, desc
}

// trustPolicyViolations checks the signers that the registry's own policy
// sources name: the trust floor, the trust requirements file, and the
// declared layers' policies. Stored layer policies are evaluated at use.
//
// Spec: §4.7.11 (Cryptography profile), §13.12 (Evaluation)
func trustPolicyViolations(cfg *Config, s cryptoprofile.Settings, v *cryptoprofile.Violations) {
	for _, floorSigner := range cfg.trustFloor.floor.Signers {
		v.Check(s, cryptoprofile.ClassOther, cryptoprofile.Violation{Surface: cryptoprofile.Attestation, Setting: "the trust floor (" + cfg.trustFloor.source + ")", Detail: fmt.Sprintf("names a certificate signer of issuer %q", floorSigner.Issuer)})
	}
	for _, req := range cfg.bootstrapReqs.reqs {
		for _, sig := range req.Signers {
			c, desc := attestationSignerClass(sig)
			v.Check(s, c, cryptoprofile.Violation{Surface: cryptoprofile.Attestation, Setting: layerTrustRequirementsFileEnv, Detail: "names " + desc})
		}
	}
	for _, entry := range cfg.declaredLayers {
		sourceType, repo := declaredRepo(entry)
		policy, err := declaredTrustPolicy(entry, sourceType, repo, cfg.trustInstanceKnown)
		if err != nil {
			continue
		}
		for _, req := range policy.TrustRequirements {
			for _, sig := range req.Signers {
				c, desc := attestationSignerClass(sig)
				v.Check(s, c, cryptoprofile.Violation{Surface: cryptoprofile.Attestation, Setting: "the declared layer " + entry.ID, Detail: "names " + desc})
			}
		}
	}
}

// declaredSourceViolations checks the sources of the declared layers: a Git
// fetch over SSH needs a bare git-transport entry, because no SSH
// implementation offers an ML-KEM-1024 key exchange.
//
// Spec: §13.12 (Git over SSH)
func declaredSourceViolations(cfg *Config, s cryptoprofile.Settings, v *cryptoprofile.Violations) {
	for _, entry := range cfg.declaredLayers {
		if entry.Source.Git == nil || !source.UsesSSH(entry.Source.Git.Repo) {
			continue
		}
		v.Check(s, cryptoprofile.ClassOther, cryptoprofile.Violation{Surface: cryptoprofile.GitTransport, Setting: "the declared layer " + entry.ID, Detail: "fetches its Git source over SSH"})
	}
}

// postgresConnection is one Postgres connection of the registry and the
// setting that names it.
type postgresConnection struct {
	setting string
	dsn     string
}

// postgresConnections lists the Postgres connections the configuration
// opens: the metadata store and the pgvector backend.
func postgresConnections(cfg *Config) []postgresConnection {
	var out []postgresConnection
	if cfg.storeType == "postgres" && cfg.postgresDSN != "" {
		out = append(out, postgresConnection{"PODIUM_POSTGRES_DSN", cfg.postgresDSN})
	}
	if cfg.vectorBackend == "pgvector" && cfg.pgvectorDSN != "" {
		out = append(out, postgresConnection{"PODIUM_PGVECTOR_DSN", cfg.pgvectorDSN})
	}
	return out
}

// resolvedPostgres is the TLS-relevant part of a Postgres connection as
// lib/pq resolves it from the DSN, the PG* environment, and the service
// file.
type resolvedPostgres struct {
	mode       pq.SSLMode
	sni        bool
	clientCert string
	inline     bool
}

// resolvePostgres resolves a connection's TLS settings. ok is false when the
// driver cannot resolve the DSN, which the store open then refuses. An
// empty sslmode behaves as require in lib/pq. The client certificate is the
// configured one or, as lib/pq reads it, ~/.postgresql/postgresql.crt when
// that file exists.
func resolvePostgres(dsn string) (resolvedPostgres, bool) {
	pc, err := pq.NewConfig(dsn)
	if err != nil {
		return resolvedPostgres{}, false
	}
	r := resolvedPostgres{mode: pc.SSLMode, sni: pc.SSLSNI, clientCert: pc.SSLCert, inline: pc.SSLInline}
	if r.mode == "" {
		r.mode = pq.SSLModeRequire
	}
	if r.clientCert == "" && !r.inline {
		if home, err := os.UserHomeDir(); err == nil {
			def := filepath.Join(home, ".postgresql", "postgresql.crt")
			if _, err := os.Stat(def); err == nil {
				r.clientCert = def
			}
		}
	}
	return r, true
}

// postgresViolations checks one Postgres connection: prefer and allow can
// fall back to a connection without TLS, a verifying mode without SNI
// carries no host name to check, and a client certificate needs an
// admitted key.
//
// Spec: §13.12 (Postgres under cnsa2, Client certificates)
func postgresViolations(s cryptoprofile.Settings, conn postgresConnection, v *cryptoprofile.Violations) {
	r, ok := resolvePostgres(conn.dsn)
	if !ok || r.mode == pq.SSLModeDisable {
		return
	}
	switch r.mode {
	case pq.SSLModePrefer, pq.SSLModeAllow:
		v.Check(s, cryptoprofile.ClassOther, cryptoprofile.Violation{Surface: cryptoprofile.Postgres, Setting: conn.setting, Detail: fmt.Sprintf("uses sslmode=%s, which can fall back to a connection without TLS", r.mode)})
	case pq.SSLModeVerifyCA, pq.SSLModeVerifyFull:
		if !r.sni {
			v.Check(s, cryptoprofile.ClassOther, cryptoprofile.Violation{Surface: cryptoprofile.Postgres, Setting: conn.setting, Detail: fmt.Sprintf("uses sslmode=%s with sslsni=0, which carries no host name to check", r.mode)})
		}
	}
	if r.clientCert == "" {
		return
	}
	data := []byte(r.clientCert)
	if !r.inline {
		b, err := os.ReadFile(r.clientCert)
		if err != nil {
			return
		}
		data = b
	}
	certViolation(s, cryptoprofile.Postgres, conn.setting+" client certificate", data, v)
}

// clientCertViolation checks the client certificate in the file at path.
// A file that cannot be read is left to the setting's own check.
//
// Spec: §13.12 (Client certificates)
func clientCertViolation(s cryptoprofile.Settings, surface cryptoprofile.Surface, setting, path string, v *cryptoprofile.Violations) {
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	certViolation(s, surface, setting, data, v)
}

// certViolation checks the key of the first certificate in PEM data.
func certViolation(s cryptoprofile.Settings, surface cryptoprofile.Surface, setting string, data []byte, v *cryptoprofile.Violations) {
	pub, err := cryptoprofile.CertificatePublicKey(data)
	if err != nil {
		return
	}
	v.Check(s, cryptoprofile.PublicKeyClass(pub), cryptoprofile.Violation{Surface: surface, Setting: setting, Detail: "holds a client certificate with an " + cryptoprofile.DescribePublicKey(pub) + " key"})
}

// otlpClientCertificate returns the variable and the path of the OTLP trace
// exporter's client certificate while trace export uses OTLP, the
// traces-specific variable first.
func otlpClientCertificate() (name, path string) {
	if !tracing.UsesOTLP() {
		return "", ""
	}
	for _, n := range []string{"OTEL_EXPORTER_OTLP_TRACES_CLIENT_CERTIFICATE", "OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE"} {
		if p := os.Getenv(n); p != "" {
			return n, p
		}
	}
	return "", ""
}
