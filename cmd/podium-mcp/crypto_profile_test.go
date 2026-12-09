package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	sh "github.com/lennylabs/podium/internal/testharness/sigstoreharness"
	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/cryptoprofile"
	"github.com/lennylabs/podium/pkg/outbound"
	"github.com/lennylabs/podium/pkg/sign"
)

// mldsaVerifyKey returns a fresh base64 ML-DSA-87 public key.
func mldsaVerifyKey(t *testing.T) string {
	t.Helper()
	seed, err := sign.GenerateKey(sign.AlgorithmMLDSA87)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(seed.Public())
}

// Spec: §6.2, §13.12 (Cryptography profile) — the MCP server refuses a
// profile value the settings do not admit, the empty value included, with
// config.invalid.
func TestLoadConfig_CryptoProfileValues(t *testing.T) {
	for _, tc := range []struct{ profile, exceptions, want string }{
		{"", "", "PODIUM_CRYPTO_PROFILE"},
		{" ", "", "PODIUM_CRYPTO_PROFILE"},
		{"CNSA2", "", "PODIUM_CRYPTO_PROFILE"},
		{"default", "registry-clent", "PODIUM_CRYPTO_EXCEPTIONS"},
		{"default", "content-pin:cnsa1", "PODIUM_CRYPTO_EXCEPTIONS"},
	} {
		hermetic(t)
		t.Setenv("PODIUM_REGISTRY", "http://127.0.0.1:8080")
		t.Setenv("PODIUM_CRYPTO_PROFILE", tc.profile)
		t.Setenv("PODIUM_CRYPTO_EXCEPTIONS", tc.exceptions)
		_, err := loadConfig(testPaths(t))
		if err == nil || !strings.HasPrefix(err.Error(), "config.invalid:") || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("profile %q exceptions %q: loadConfig = %v, want config.invalid naming %s", tc.profile, tc.exceptions, err, tc.want)
		}
	}
}

// Spec: §4.7.9, §6.2, §13.12 (Evaluation) — under cnsa2 a policy above
// never refuses an Ed25519 key in the verification key set unless signing
// is excepted, and never checks no key.
// Matrix: §6.10 (config.crypto_profile_violation)
func TestLoadConfig_CNSA2RefusesAnEd25519VerifyKey(t *testing.T) {
	hermetic(t)
	t.Setenv("PODIUM_REGISTRY", "https://registry.acme.com")
	t.Setenv("PODIUM_CRYPTO_PROFILE", "cnsa2")
	t.Setenv("PODIUM_CRYPTO_EXCEPTIONS", "")
	t.Setenv("PODIUM_VERIFY_SIGNATURES", "always")
	t.Setenv("PODIUM_SIGNATURE_VERIFY_KEY", mldsaVerifyKey(t)+","+testVerifyKey(t))
	_, err := loadConfig(testPaths(t))
	if !errors.Is(err, cryptoprofile.ErrViolation) || !strings.HasPrefix(err.Error(), "config.crypto_profile_violation:") || !strings.Contains(err.Error(), "signing: the verification key set holds the Ed25519 key") || !strings.Contains(err.Error(), "(entry: signing)") {
		t.Fatalf("loadConfig = %v, want config.crypto_profile_violation naming the Ed25519 key", err)
	}
	t.Setenv("PODIUM_CRYPTO_EXCEPTIONS", "signing")
	if _, err := loadConfig(testPaths(t)); err != nil {
		t.Fatalf("with signing excepted: %v", err)
	}
	t.Setenv("PODIUM_CRYPTO_EXCEPTIONS", "")
	t.Setenv("PODIUM_VERIFY_SIGNATURES", "never")
	if _, err := loadConfig(testPaths(t)); err != nil {
		t.Fatalf("under never: %v", err)
	}
	t.Setenv("PODIUM_VERIFY_SIGNATURES", "always")
	t.Setenv("PODIUM_SIGNATURE_VERIFY_KEY", mldsaVerifyKey(t))
	cfg, err := loadConfig(testPaths(t))
	if err != nil || !cfg.cryptoProfile.CNSA2() {
		t.Fatalf("an ML-DSA-87 key set: %v", err)
	}
}

// writeP256Cert writes a self-signed ECDSA P-256 certificate and returns its
// path.
func writeP256Cert(t *testing.T) string {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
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

// Spec: §13.12 (Client certificates) — the local stream's client
// certificate is checked while PODIUM_AUDIT_SINK is set.
func TestMCPCryptoViolations_AuditClientCertificate(t *testing.T) {
	t.Setenv("PODIUM_AUDIT_TLS_CERT_FILE", writeP256Cert(t))
	s, _ := cryptoprofile.Parse("cnsa2", true, "")
	c := &config{cryptoProfile: s, auditSinkSet: true}
	err := mcpCryptoViolations(c).Err()
	if err == nil || !strings.Contains(err.Error(), "audit-export: PODIUM_AUDIT_TLS_CERT_FILE holds a client certificate with an ECDSA P-256 key") {
		t.Fatalf("violations = %v", err)
	}
	c.auditSinkSet = false
	if err := mcpCryptoViolations(c).Err(); err != nil {
		t.Fatalf("a certificate without a local stream was checked: %v", err)
	}
}

// Spec: §6.2 (Posture), §13.12 (Posture) — the MCP server warns about a
// key set that holds an Ed25519 key beside an ML-DSA-87 key under every
// profile, reports its states under cnsa2, and reports no audit chain
// warning.
func TestMCPPosture(t *testing.T) {
	ml, _ := sign.GenerateKey(sign.AlgorithmMLDSA87)
	ed, _ := sign.GenerateKey(sign.AlgorithmEd25519)
	def, _ := cryptoprofile.Parse("", false, "")
	c := &config{
		cryptoProfile:     def,
		registry:          "https://registry.acme.com/podium",
		verifyPolicy:      sign.PolicyAlways,
		verifier:          sign.RegistryManagedKey{Trusted: []sign.PublicKey{ml.Public(), ed.Public()}},
		identityProvider:  "oauth-device-code",
		oauthAuthEndpoint: "https://idp.acme.com/device",
		auditSinkSet:      true,
		auditSink:         "otlp+https://otel.acme.com,http://logs.acme.com",
	}
	got := strings.Join(mcpPosture(c, nil).Lines(), "\n")
	for _, want := range []string{
		"posture: cryptography profile default, exceptions none",
		"posture: registry-client: registry https://registry.acme.com; TLS with the Go defaults, SecP384r1MLKEM1024 offered",
		"posture: identity: device flow at https://idp.acme.com; TLS",
		"posture: audit-export: 1 TLS and 1 plain HTTP or OTLP destinations",
		"posture: WARNING: signing: the verification key set holds an Ed25519 key beside an ML-DSA-87 key",
		"posture: audit chain: no local audit stream",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("posture lacks %q:\n%s", want, got)
		}
	}
	s, _ := cryptoprofile.Parse("cnsa2", true, "registry-client,signing")
	c.cryptoProfile = s
	c.registry = "http://127.0.0.1:8080"
	c.verifier = sign.RegistryManagedKey{Trusted: []sign.PublicKey{ml.Public()}}
	got = strings.Join(mcpPosture(c, nil).Lines(), "\n")
	for _, want := range []string{
		"posture: registry-client: no cryptography, registry http://127.0.0.1:8080",
		"posture: objectstore: cnsa2, presigned fetches of large resources",
		"posture: signing: cnsa2, verification key set ML-DSA-87 " + ml.Public().KeyID() + " (the entry covers no startup violation)",
		"posture: content-pin: cnsa2, sha384: content pins; sha256: content pins refused",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("cnsa2 posture lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "WARNING") {
		t.Errorf("an ML-DSA-87 key set drew a warning:\n%s", got)
	}
	c.verifyPolicy = sign.PolicyNever
	if got := strings.Join(mcpPosture(c, nil).Lines(), "\n"); !strings.Contains(got, "posture: signing: no cryptography, verification policy never") {
		t.Errorf("a never policy:\n%s", got)
	}
}

// Spec: §6.2 (Posture), §8.6 — the local audit chain row reports the
// stream's version, unanchored under cnsa2 and without a warning.
func TestMCPPosture_AuditChainRow(t *testing.T) {
	for _, version := range []int{audit.SchemaVersion, audit.SchemaVersion2} {
		stream, err := audit.Open(context.Background(), filepath.Join(t.TempDir(), "audit.log"), audit.OpenOptions{SchemaVersion: version, Local: true, Service: "podium-mcp"})
		if err != nil {
			t.Fatal(err)
		}
		def, _ := cryptoprofile.Parse("", false, "")
		row := auditChainRow(def, stream)
		want := map[int]string{audit.SchemaVersion: "audit-event.v1, SHA-256 links", audit.SchemaVersion2: "audit-event.v2, SHA-384 links"}[version]
		if !strings.HasPrefix(row.Setting, want) || row.State != "" || len(row.Warnings) != 0 {
			t.Errorf("version %d row = %+v", version, row)
		}
		s, _ := cryptoprofile.Parse("cnsa2", true, "")
		if auditChainRow(s, stream).State != cryptoprofile.StateUnanchored {
			t.Errorf("version %d under cnsa2 is not unanchored", version)
		}
		stream.Shutdown()
	}
	if got := connectionRow(cryptoprofile.Settings{}, cryptoprofile.RegistryClient, "registry http://a", false); got.Setting != "registry http://a; no TLS" {
		t.Errorf("plain row = %+v", got)
	}
	if originOf("::bad") != "::bad" || keyAlgorithmName("") != "unknown-algorithm" {
		t.Error("the fallbacks of originOf and keyAlgorithmName")
	}
}

// Spec: §6.10 (materialize.crypto_profile_violation), §13.12 (Evaluation)
// — a registry connection the cnsa2 profile refuses is reported with the
// code and details.surface, under offline-first too, and through the
// resource mirror.
// Matrix: §6.10 (materialize.crypto_profile_violation)
func TestCryptoRefusal_RegistryConnection(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("{}")) }))
	t.Cleanup(srv.Close)
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	s, _ := cryptoprofile.Parse("cnsa2", true, "")
	p := outbound.New(s)
	server := &mcpServer{
		cfg:  &config{registry: srv.URL, cacheMode: "offline-first"},
		http: p.ConsumerClient(srv.URL, outbound.WithTransport(p.TransportWith(cryptoprofile.RegistryClient, outbound.TLSMaterial{RootCAs: roots}))),
	}
	_, err := server.fetchJSON("/v1/search", nil)
	if _, ok := outbound.AsRefusal(err); !ok {
		t.Fatalf("fetchJSON = %v, want a refusal", err)
	}
	for name, res := range map[string]any{"cache miss": server.unreachableCacheMiss(err), "resource": resourceFetchFailure(err)} {
		m, _ := res.(map[string]any)
		details, _ := m["details"].(map[string]any)
		if m["code"] != "materialize.crypto_profile_violation" || details["surface"] != "registry-client" || m["retryable"] != false {
			t.Errorf("%s result = %v", name, res)
		}
	}
	if cryptoRefusalResult(errors.New("dial tcp: refused")) != nil {
		t.Error("an unrelated error read as a refusal")
	}
	if (&mcpServer{}).httpClient() == nil || (&mcpServer{cfg: &config{registry: srv.URL}}).httpClient() == nil {
		t.Error("httpClient fallback")
	}
}

// profileOf parses a cnsa2 profile with exception entries.
func profileOf(t *testing.T, entries string) cryptoprofile.Settings {
	t.Helper()
	s, err := cryptoprofile.Parse("cnsa2", true, entries)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// wantSurfaceRefusal asserts a load result is the materialize.crypto_profile_violation
// envelope with surface.
func wantSurfaceRefusal(t *testing.T, name string, res any, surface string) {
	t.Helper()
	m, _ := res.(map[string]any)
	details, _ := m["details"].(map[string]any)
	if m["code"] != cryptoprofile.CodeMaterializeViolation || details["surface"] != surface {
		t.Errorf("%s: result = %v, want crypto_profile_violation (%s)", name, res, surface)
	}
}

// Spec: §4.7.9, §6.6, §13.12 (Evaluation) — under cnsa2 a podium-mcp whose
// policy verifies refuses a version 3 record with
// materialize.crypto_profile_violation and the surface signing, and serves
// it with the signing entry.
func TestLoadArtifact_CNSA2RefusesVersion3(t *testing.T) {
	t.Parallel()
	ed, err := sign.GenerateKey(sign.AlgorithmEd25519)
	if err != nil {
		t.Fatal(err)
	}
	rec := v3Cached()
	rec.DeliverySignature, err = sign.RegistryManagedKey{PrivateKey: ed}.Sign(context.Background(), rec.DeliveryHash)
	if err != nil {
		t.Fatal(err)
	}
	body := servedJSON(t, rec, nil)
	verifier := sign.RegistryManagedKey{Trusted: []sign.PublicKey{ed.Public()}, Context: sign.ContextDelivery}
	for _, tc := range []struct {
		entries string
		refused bool
	}{{"", true}, {"signing", false}} {
		s := newTestServer(t, &config{registry: rawRegistry(t, body), harness: "none", materializeRoot: t.TempDir(),
			verifyPolicy: sign.PolicyAlways, verifier: verifier, cryptoProfile: profileOf(t, tc.entries)})
		res := s.loadArtifact(map[string]any{"id": "team/x"})
		if tc.refused {
			wantSurfaceRefusal(t, "version 3 under cnsa2", res, "signing")
			continue
		}
		if m, _ := res.(map[string]any); m["code"] != nil {
			t.Errorf("signing entry: result = %v", res)
		}
	}
}

// Spec: §4.7.6, §13.12 (Evaluation) — under cnsa2 podium-mcp refuses a
// load_artifact call whose version is a sha256: content pin before it sends a
// request, and sends a sha384: pin.
func TestLoadArtifact_CNSA2RefusesASHA256Pin(t *testing.T) {
	t.Parallel()
	var requests atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		http.NotFound(w, nil)
	}))
	t.Cleanup(srv.Close)
	s := newTestServer(t, &config{registry: srv.URL, harness: "none", materializeRoot: t.TempDir(), verifyPolicy: sign.PolicyNever, cryptoProfile: profileOf(t, "")})
	res := s.loadArtifact(map[string]any{"id": "team/x", "version": "sha256:" + strings.Repeat("a", 64)})
	wantSurfaceRefusal(t, "sha256 pin", res, "content-pin")
	if requests.Load() != 0 {
		t.Fatalf("the refused pin sent %d requests", requests.Load())
	}
	_ = s.loadArtifact(map[string]any{"id": "team/x", "version": "sha384:" + strings.Repeat("b", 96)})
	if requests.Load() == 0 {
		t.Fatal("the sha384 pin sent no request")
	}
}

// keyPolicy returns a consumer policy whose one rule names a P-256 key-based
// signer and an ML-DSA-87 key-based signer.
func keyPolicy(t *testing.T) *attest.Policy {
	t.Helper()
	pem := func(pub any) string {
		b, _ := json.Marshal(sh.PublicKeyPEM(t, pub))
		return string(b)
	}
	doc := `{"version":1,"rules":[{"ids":["finance/**"],"mode":"require","requirements":[{"signers":[` +
		`{"public_key":` + pem(sh.NewSigningKey(t).Public()) + `},` +
		`{"public_key":` + pem(sh.NewMLDSASigningKey(t, mldsa.MLDSA87()).Public()) + `}]}]}]}`
	p := filepath.Join(t.TempDir(), "policy.json")
	if err := os.WriteFile(p, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := attest.LoadPolicyFile(p, sign.AttestationInstance{}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	pol, err := attest.NewPolicy(attest.Source{Class: attest.UserSource, Name: "test", Files: []*attest.PolicyFile{f}})
	if err != nil {
		t.Fatal(err)
	}
	return pol
}

// Spec: §4.7.11 (Cryptography profile), §6.2 (Posture), §13.12 (Evaluation,
// Posture) — under cnsa2 a P-256 signer of the consumer's policy file is a
// startup violation that a bare attestation entry admits, and the posture
// table carries an attestation row at the state of the weakest signer with
// one warning for the P-256 key; a policy without signers has no row.
func TestMCPCryptoViolations_PolicySigners(t *testing.T) {
	t.Parallel()
	pol := keyPolicy(t)
	c := &config{cryptoProfile: profileOf(t, ""), verifyPolicy: sign.PolicyNever, attestation: &consumerAttestation{policy: pol}}
	v := mcpCryptoViolations(c)
	if len(v) != 1 || v[0].Surface != cryptoprofile.Attestation || !strings.Contains(v[0].Detail, "ECDSA P-256") {
		t.Fatalf("violations = %+v", v)
	}
	c.cryptoProfile = profileOf(t, "attestation")
	if v := mcpCryptoViolations(c); len(v) != 0 {
		t.Fatalf("bare entry violations = %+v", v)
	}
	row, ok := attestationRow(c.cryptoProfile, pol)
	if !ok || row.State != cryptoprofile.StateExcepted || len(row.Warnings) != 1 || !strings.Contains(row.Warnings[0], "ECDSA P-256") || row.Setting != "2 policy signers" || row.NoStartupViolation {
		t.Fatalf("row = %+v", row)
	}
	var found bool
	for _, line := range mcpPosture(c, nil).Lines() {
		found = found || strings.Contains(line, "2 policy signers")
	}
	if !found {
		t.Error("the posture table lacks the attestation row")
	}
	if _, ok := attestationRow(c.cryptoProfile, nil); ok {
		t.Error("a policy without signers has a row")
	}
	if !cacheMiss(&cryptoprofile.UseError{Surface: cryptoprofile.Signing}) {
		t.Error("a cached record the profile refuses is no cache miss")
	}
}

// Spec: §6.2, §8.6 (Audit schema version), §13.12 — the local stream asks
// for version 2 under the cnsa2 profile.
func TestLocalAuditSchema_CNSA2(t *testing.T) {
	hermetic(t)
	t.Setenv(audit.SchemaEnv, "")
	if v, err := localAuditSchema(profileOf(t, "")); err != nil || v != audit.SchemaVersion2 {
		t.Errorf("cnsa2: %d, %v", v, err)
	}
	if v, err := localAuditSchema(cryptoprofile.Settings{}); err != nil || v != 0 {
		t.Errorf("default: %d, %v", v, err)
	}
}
