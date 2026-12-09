package e2e

// End-to-end tests for docs/deployment/modes/clustered.md (D-clustered).
// The page documents the standard deployment topology: Postgres + object
// storage + OIDC + replicated registry, with layer management, SCIM,
// admin grants, GDPR erasure, runtime key registration, and migration.
//
// Identity model: standalone resolves callers to system:public, which cannot
// tell an admin from a non-admin. The admin grant/revoke/show-effective happy
// paths run instead against the authenticated harness: startAuthServer
// boots `serve --standalone` behind the injected-session-token verifier, seeds a
// bootstrap admin, and mints caller tokens, so the documented CLI commands
// exercise core.AdminAuthorize end to end and a verified non-admin is refused
// with HTTP 403. All error-path tests (missing flag / missing arg) run
// server-free and pass. Layer endpoints are not admin-gated, so their happy
// paths are real tests.
//
// Known gaps:
//   - user-defined layer cap of 3 is not enforced.
//   - live bring-up requires Docker (skipped); the
//     compose file's §13.1.1 structure is asserted in
//     docs_organization_compose_test.go without Docker.
//   - some entries need a registered runtime key and signed JWT
//     (skipped with honest reason).
//   - the page's `kubectl create secret` and `helm install` lines need a
//     cluster; TEST-8's chart render cases and manual scenario S46 cover
//     them, and TestStandardDeploy_SigningKeyFileFromGenerate runs the
//     key-generation and extraction blocks that precede them.
//   - the blocks under the page's Upgrading the chart from v0.4.0 section
//     need a cluster; the render tests in test/chart/migrate_render_test.go
//     pin every refusal a render can check, TestChart_KindUpgradeFromV040
//     (`make test-live-kind`) runs the procedure on kind, and manual
//     scenario S76 walks it by hand. Manual scenario S66 drives the
//     `sign-stored-rows --include-unsigned --dry-run` the migrate Job runs,
//     then the run with the dry run's plan digest, against a standalone
//     registry.
//   - the blocks under the page's GitOps controllers section need a cluster
//     and Argo CD; no test runs them. The render tests in
//     test/chart/migrate_render_test.go pin that the chart reads nothing from
//     the cluster, so a helm template render matches the helm upgrade render
//     those blocks rely on.
//   - the docker-compose upgrade block under the page's Provision
//     dependencies section needs Docker and a v0.4.0 volume; no test runs it.
//     TestE2E_FirstStartRefusesAnUnmigratedStoreWhenTheKeyIsElsewhere and
//     TestE2E_SigningOffRewriteThroughSignStoredRows in boot_rehash_test.go
//     drive the same signing-off refusal and sign-stored-rows run against a
//     standalone registry.
//   - the replica rotation roll under the page's Signing key operations
//     section needs a cluster; manual scenarios S73 and S74 drive the same
//     commands against a standalone registry.

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha512"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/testharness/cmdharness"
	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/sign"
)

// ---- local helpers (prefixed with org) --------------------------------------

// orgLocalReg builds a minimal local-source layer directory.
func orgLocalReg(t *testing.T) string {
	t.Helper()
	return writeRegistry(t, map[string]string{
		"hello/ARTIFACT.md": agentArtifact("hello"),
	})
}

// orgPostJSON posts JSON and returns (status, body).
func orgPostJSON(t *testing.T, url string, body map[string]any) (int, []byte) {
	t.Helper()
	return postJSON(t, url, body)
}

// orgPostRaw posts arbitrary bytes with a custom content-type.
func orgPostRaw(t *testing.T, url, contentType string, body []byte, headers map[string]string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", contentType)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(resp.Body)
	return resp.StatusCode, buf.Bytes()
}

// orgDecodeBody decodes JSON from b into dst; fails on error.
func orgDecodeBody(t *testing.T, b []byte, dst any) {
	t.Helper()
	if err := json.Unmarshal(b, dst); err != nil {
		t.Fatalf("decode body: %v\nbody: %s", err, b)
	}
}

// orgLayerOf returns the nested "layer" object from a register/update
// response. The server answers the §7.3.1 layer object under the §7.2.1
// lower snake_case convention, so callers read keys like "id", "public",
// "groups", "users", and "ref" from the returned map.
func orgLayerOf(t *testing.T, obj map[string]any) map[string]any {
	t.Helper()
	lay, ok := obj["layer"].(map[string]any)
	if !ok {
		t.Fatalf("response missing nested \"layer\" object: %v", obj)
	}
	return lay
}

// orgRSAPublicKeyPEM generates a fresh RSA-2048 public key and writes it to a
// temp file, returning the path.
func orgRSAPublicKeyPEM(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate RSA key: %v", err)
	}
	pub, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatalf("marshal public key: %v", err)
	}
	block := &pem.Block{Type: "PUBLIC KEY", Bytes: pub}
	path := filepath.Join(t.TempDir(), "runtime.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatalf("write pem: %v", err)
	}
	return path
}

// orgRegisterLayer calls `podium layer register --local <dir>` against srv.
func orgRegisterLayer(t *testing.T, srvURL, id, localPath string, extraArgs ...string) cliResult {
	t.Helper()
	args := append([]string{
		"layer", "register",
		"--registry", srvURL,
		"--id", id,
		"--local", localPath,
	}, extraArgs...)
	return runPodium(t, "", nil, args...)
}

// orgMustRegisterLayer calls orgRegisterLayer and fails on non-zero exit.
func orgMustRegisterLayer(t *testing.T, srvURL, id, localPath string, extraArgs ...string) cliResult {
	t.Helper()
	r := orgRegisterLayer(t, srvURL, id, localPath, extraArgs...)
	if r.Exit != 0 {
		t.Fatalf("layer register exit=%d stderr=%s stdout=%s", r.Exit, r.Stderr, r.Stdout)
	}
	return r
}

// auditRecord is the part of one §8.1 audit line, as the file sink writes
// it, that the erase cases assert. Tenant is a pointer so a case can tell an
// absent tenant key from an empty one.
type auditRecord struct {
	Type   string `json:"type"`
	Caller struct {
		Identity string `json:"identity"`
		Email    string `json:"email"`
	} `json:"caller"`
	Target  string            `json:"target"`
	Context map[string]string `json:"context"`
	Tenant  *string           `json:"tenant"`
	Hash    string            `json:"hash"`
}

// names reports whether the record carries id as its caller's identity or
// email, or as a context value, which are the fields a §8.5 erasure redacts.
func (r auditRecord) names(id string) bool {
	if r.Caller.Identity == id || r.Caller.Email == id {
		return true
	}
	for _, v := range r.Context {
		if v == id {
			return true
		}
	}
	return false
}

// tenant returns the record's tenant, or "" when the line carries no key.
func (r auditRecord) tenant() string {
	if r.Tenant == nil {
		return ""
	}
	return *r.Tenant
}

// auditSeed writes events to a new audit log at path through the audit
// package's file sink, so every line carries the hash chain a later
// FileSink.Verify checks.
func auditSeed(t *testing.T, path string, events ...audit.Event) {
	t.Helper()
	sink, err := audit.NewFileSink(path)
	if err != nil {
		t.Fatalf("open audit log %s: %v", path, err)
	}
	for _, ev := range events {
		if err := sink.Append(context.Background(), ev); err != nil {
			t.Fatalf("seed audit event %s: %v", ev.Type, err)
		}
	}
}

// auditReadRecords decodes every line of the audit log at path.
func auditReadRecords(t *testing.T, path string) []auditRecord {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read audit log: %v", err)
	}
	var out []auditRecord
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if line == "" {
			continue
		}
		var rec auditRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("decode audit line %q: %v", line, err)
		}
		out = append(out, rec)
	}
	return out
}

// auditVerifyChain fails the test unless the hash chain of the audit log at
// path verifies under FileSink.Verify (§8.6).
func auditVerifyChain(t *testing.T, path string) {
	t.Helper()
	sink, err := audit.NewFileSink(path)
	if err != nil {
		t.Fatalf("open audit log for verification: %v", err)
	}
	if err := sink.Verify(context.Background()); err != nil {
		t.Errorf("audit chain does not verify after the erase: %v\nlog:\n%s", err, brReadOrEmpty(path))
	}
}

// auditTombstone is the §8.5 redaction value redacted-<sha384(user_id+salt)>.
func auditTombstone(userID, salt string) string {
	h := sha512.Sum384([]byte(userID + salt))
	return "redacted-" + hex.EncodeToString(h[:])
}

// auditFindType returns the first record of type typ, failing the test when
// the log holds none.
func auditFindType(t *testing.T, recs []auditRecord, typ string) auditRecord {
	t.Helper()
	for _, r := range recs {
		if r.Type == typ {
			return r
		}
	}
	t.Fatalf("audit log holds no %s record", typ)
	return auditRecord{}
}

// orgOIDCStub starts an httptest server that serves a minimal OIDC device-code
// endpoint at /device and a token endpoint at /token. It returns the server.
// The device endpoint returns a fixed user_code and verification_uri; the token
// endpoint returns authorization_pending forever (the test just needs the
// initiation output).
func orgOIDCStub(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/device", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{
			"device_code":       "dev-code-abc",
			"user_code":         "ABCD-1234",
			"verification_uri":  "https://auth.example.com/activate",
			"expires_in":        1800,
			"interval":          5
		}`)
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = fmt.Fprintf(w, `{"error":"authorization_pending"}`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// ---- tests ------------------------------------------------------------------

// -- docker-compose stack brings up the full §13.1.1
// evaluation topology. The structural conformance of the compose file (the
// registry, postgres, minio, dex, and bootstrap services and their wiring)
// is asserted without Docker in docs_organization_compose_test.go. The live
// bring-up below needs Docker and a registry image build, so it stays gated.
func TestStandardDeploy_DockerComposeStack(t *testing.T) {
	t.Skip("live bring-up requires Docker and a registry image build; structural conformance is covered by TestOrg_1_ComposeStackServices and siblings")
}

// -- standalone registry serves /healthz and /readyz after `podium serve`.
func TestStandardDeploy_ServeHealthzReadyz(t *testing.T) {
	t.Parallel()
	srv := startServerArgs(t, []string{"HOME=" + t.TempDir(), "PODIUM_PUBLIC_MODE=true"},
		"serve", "--standalone")
	if st := getStatus(t, srv.BaseURL+"/healthz"); st != 200 {
		t.Errorf("GET /healthz = %d, want 200", st)
	}
	if st := getStatus(t, srv.BaseURL+"/readyz"); st != 200 {
		t.Errorf("GET /readyz = %d, want 200", st)
	}
}

// -- `podium admin grant` happy path. A bootstrap admin
// grants the admin role through the documented CLI command and the grant takes
// effect (the promoted user can run an admin-only command); a verified
// non-admin is refused with HTTP 403. The authenticated harness
// supplies the admin identity standalone alone cannot.
func TestStandardDeploy_AdminGrantHappyPath(t *testing.T) {
	t.Parallel()
	srv := startAuthServer(t, authServerSpec{
		BootstrapAdmins: []string{"alice@acme.com"},
		Layers: []authLayer{{
			ID:         "restricted",
			Files:      map[string]string{"finance/ledger/ARTIFACT.md": authAgent("restricted ledger")},
			Visibility: authVisibility{Users: []string{"bob@acme.com"}},
		}},
	})
	adminToken := srv.adminToken("alice@acme.com")
	carolToken := srv.token(authIdentity{Sub: "carol@acme.com", Email: "carol@acme.com"})

	// The admin grants bob through the documented CLI command.
	grant := runPodium(t, "", acliEnv(t, srv, adminToken), "admin", "grant", "bob@acme.com")
	if grant.Exit != 0 {
		t.Fatalf("admin grant bob exit=%d stderr=%s", grant.Exit, grant.Stderr)
	}
	if !strings.Contains(grant.Stdout, "bob@acme.com") {
		t.Errorf("grant response does not name the granted user:\n%s", grant.Stdout)
	}

	// The grant took effect: bob (no bootstrap admin of his own) can now run an
	// admin-only command.
	bobToken := srv.token(authIdentity{Sub: "bob@acme.com", Email: "bob@acme.com"})
	bobShow := runPodium(t, "", acliEnv(t, srv, bobToken), "admin", "show-effective", "carol@acme.com")
	if bobShow.Exit != 0 {
		t.Errorf("granted bob show-effective exit=%d stderr=%s", bobShow.Exit, bobShow.Stderr)
	}

	// A verified non-admin is refused at the gate with HTTP 403.
	deny := runPodium(t, "", acliEnv(t, srv, carolToken), "admin", "grant", "dave@acme.com")
	if deny.Exit == 0 {
		t.Errorf("non-admin grant exit=0, want non-zero\nstdout:%s\nstderr:%s", deny.Stdout, deny.Stderr)
	}
	if !strings.Contains(deny.Stderr, "403") {
		t.Errorf("non-admin grant: stderr missing 403\nstderr: %s", deny.Stderr)
	}
}

// -- `podium admin grant` fails with exit 2 when --registry is missing.
func TestStandardDeploy_AdminGrantMissingRegistry(t *testing.T) {
	t.Parallel()
	res := runPodium(t, "", []string{"PODIUM_REGISTRY="}, "admin", "grant", "alice@acme.com")
	if res.Exit != 2 {
		t.Errorf("exit=%d, want 2 (stderr=%s)", res.Exit, res.Stderr)
	}
	if !strings.Contains(res.Stderr, "--registry is required") {
		t.Errorf("stderr missing '--registry is required':\n%s", res.Stderr)
	}
}

// -- `podium admin grant` fails with exit 2 when no user-id is given.
func TestStandardDeploy_AdminGrantNoUserID(t *testing.T) {
	t.Parallel()
	res := runPodium(t, "", []string{"PODIUM_REGISTRY="}, "admin", "grant")
	if res.Exit != 2 {
		t.Errorf("exit=%d, want 2 (stderr=%s)", res.Exit, res.Stderr)
	}
	if !strings.Contains(res.Stderr, "usage: podium admin grant <user-id>") {
		t.Errorf("stderr missing usage message:\n%s", res.Stderr)
	}
}

// -- `podium layer register` registers a git-source layer with organization-wide visibility.
func TestStandardDeploy_LayerRegisterOrganization(t *testing.T) {
	t.Parallel()
	srv := startServer(t, "")
	res := runPodium(t, "", nil,
		"layer", "register",
		"--registry", srv.BaseURL,
		"--id", "org-defaults",
		"--repo", "git@github.com:acme/podium-org-defaults.git",
		"--ref", "main",
		"--root", "artifacts/",
		"--organization",
	)
	if res.Exit != 0 {
		t.Fatalf("layer register exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	var obj map[string]any
	orgDecodeBody(t, []byte(res.Stdout), &obj)
	if lay := orgLayerOf(t, obj); lay["id"] != "org-defaults" {
		t.Errorf("response layer.id=%v, want org-defaults", lay["id"])
	}
	if v, _ := obj["webhook_url"].(string); v == "" {
		t.Errorf("webhook_url absent or empty in response")
	}
	list := runPodium(t, "", nil, "layer", "list", "--registry", srv.BaseURL)
	if list.Exit != 0 {
		t.Fatalf("layer list exit=%d", list.Exit)
	}
	if !strings.Contains(list.Stdout, "org-defaults") {
		t.Errorf("layer list missing org-defaults:\n%s", list.Stdout)
	}
}

// -- `podium layer register` registers a group-visibility layer.
func TestStandardDeploy_LayerRegisterGroup(t *testing.T) {
	t.Parallel()
	srv := startServer(t, "")
	res := runPodium(t, "", nil,
		"layer", "register",
		"--registry", srv.BaseURL,
		"--id", "team-finance",
		"--repo", "git@github.com:acme/podium-finance.git",
		"--ref", "main",
		"--group", "acme-finance",
		"--group", "acme-finance-leads",
	)
	if res.Exit != 0 {
		t.Fatalf("layer register exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	var obj map[string]any
	orgDecodeBody(t, []byte(res.Stdout), &obj)
	lay := orgLayerOf(t, obj)
	if lay["id"] != "team-finance" {
		t.Errorf("id=%v, want team-finance", lay["id"])
	}
	groups, _ := lay["groups"].([]any)
	found := map[string]bool{}
	for _, g := range groups {
		found[fmt.Sprintf("%v", g)] = true
	}
	for _, want := range []string{"acme-finance", "acme-finance-leads"} {
		if !found[want] {
			t.Errorf("groups missing %q: %v", want, groups)
		}
	}
}

// -- `podium layer register` registers a group-and-user visibility layer.
func TestStandardDeploy_LayerRegisterGroupAndUser(t *testing.T) {
	t.Parallel()
	srv := startServer(t, "")
	res := runPodium(t, "", nil,
		"layer", "register",
		"--registry", srv.BaseURL,
		"--id", "platform-shared",
		"--repo", "git@github.com:acme/podium-platform.git",
		"--ref", "main",
		"--group", "acme-engineering",
		"--user", "security-lead@acme.com",
	)
	if res.Exit != 0 {
		t.Fatalf("layer register exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	var obj map[string]any
	orgDecodeBody(t, []byte(res.Stdout), &obj)
	lay := orgLayerOf(t, obj)
	if lay["id"] != "platform-shared" {
		t.Errorf("id=%v, want platform-shared", lay["id"])
	}
	if _, ok := lay["groups"]; !ok {
		t.Errorf("groups field absent")
	}
	if _, ok := lay["users"]; !ok {
		t.Errorf("users field absent")
	}
}

// -- `podium layer register` registers a public-visibility layer.
func TestStandardDeploy_LayerRegisterPublic(t *testing.T) {
	t.Parallel()
	srv := startServer(t, "")
	res := runPodium(t, "", nil,
		"layer", "register",
		"--registry", srv.BaseURL,
		"--id", "public-marketing",
		"--repo", "git@github.com:acme/podium-public.git",
		"--ref", "main",
		"--public",
	)
	if res.Exit != 0 {
		t.Fatalf("layer register exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	var obj map[string]any
	orgDecodeBody(t, []byte(res.Stdout), &obj)
	lay := orgLayerOf(t, obj)
	if lay["id"] != "public-marketing" {
		t.Errorf("id=%v, want public-marketing", lay["id"])
	}
	if lay["public"] != true {
		t.Errorf("public=%v, want true", lay["public"])
	}
}

// -- `podium layer register` fails when neither --repo nor --local is given.
func TestStandardDeploy_LayerRegisterNoSource(t *testing.T) {
	t.Parallel()
	res := runPodium(t, "", []string{"PODIUM_REGISTRY=http://127.0.0.1:19999"},
		"layer", "register", "--id", "bad-layer")
	if res.Exit != 2 {
		t.Errorf("exit=%d, want 2 (stderr=%s)", res.Exit, res.Stderr)
	}
	if !strings.Contains(res.Stderr, "--repo (with --ref) or --local is required") {
		t.Errorf("stderr missing expected message:\n%s", res.Stderr)
	}
}

// -- `podium layer register` fails when --id is missing.
func TestStandardDeploy_LayerRegisterNoID(t *testing.T) {
	t.Parallel()
	res := runPodium(t, "", []string{"PODIUM_REGISTRY=http://127.0.0.1:19999"},
		"layer", "register",
		"--repo", "git@github.com:acme/test.git", "--ref", "main")
	if res.Exit != 2 {
		t.Errorf("exit=%d, want 2 (stderr=%s)", res.Exit, res.Stderr)
	}
	if !strings.Contains(res.Stderr, "--id is required") {
		t.Errorf("stderr missing '--id is required':\n%s", res.Stderr)
	}
}

// -- `podium layer list` returns registered layers in order.
func TestStandardDeploy_LayerListOrder(t *testing.T) {
	t.Parallel()
	reg := orgLocalReg(t)
	srv := startServer(t, reg)
	// Register two additional layers (server already has the bootstrap layer).
	orgMustRegisterLayer(t, srv.BaseURL, "layer-a", reg)
	orgMustRegisterLayer(t, srv.BaseURL, "layer-b", reg)
	res := runPodium(t, "", nil, "layer", "list", "--registry", srv.BaseURL)
	if res.Exit != 0 {
		t.Fatalf("layer list exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	var env map[string]any
	orgDecodeBody(t, []byte(res.Stdout), &env)
	// layers key expected.
	if _, ok := env["layers"]; !ok {
		t.Errorf("layer list JSON missing 'layers' key: %s", res.Stdout)
	}
	if !strings.Contains(res.Stdout, "layer-a") || !strings.Contains(res.Stdout, "layer-b") {
		t.Errorf("layer list missing registered ids:\n%s", res.Stdout)
	}
}

// -- `podium layer reorder` re-sequences the layer list.
func TestStandardDeploy_LayerReorder(t *testing.T) {
	t.Parallel()
	reg := orgLocalReg(t)
	srv := startServer(t, reg)
	orgMustRegisterLayer(t, srv.BaseURL, "first", reg)
	orgMustRegisterLayer(t, srv.BaseURL, "second", reg)

	res := runPodium(t, "", nil,
		"layer", "reorder",
		"--registry", srv.BaseURL,
		"second", "first",
	)
	if res.Exit != 0 {
		t.Fatalf("layer reorder exit=%d stderr=%s stdout=%s", res.Exit, res.Stderr, res.Stdout)
	}
	list := runPodium(t, "", nil, "layer", "list", "--registry", srv.BaseURL)
	if list.Exit != 0 {
		t.Fatalf("layer list exit=%d", list.Exit)
	}
	idxSecond := strings.Index(list.Stdout, "second")
	idxFirst := strings.Index(list.Stdout, "first")
	if idxSecond < 0 || idxFirst < 0 {
		t.Fatalf("layer list missing expected ids:\n%s", list.Stdout)
	}
	if idxSecond >= idxFirst {
		t.Errorf("reorder not reflected: 'second' should appear before 'first' in list:\n%s", list.Stdout)
	}
}

// -- `podium layer reorder` fails when no IDs are given.
func TestStandardDeploy_LayerReorderNoIDs(t *testing.T) {
	t.Parallel()
	res := runPodium(t, "", []string{"PODIUM_REGISTRY=http://127.0.0.1:19999"},
		"layer", "reorder")
	if res.Exit != 2 {
		t.Errorf("exit=%d, want 2 (stderr=%s)", res.Exit, res.Stderr)
	}
	if !strings.Contains(res.Stderr, "usage: podium layer reorder <id> [<id> ...]") {
		t.Errorf("stderr missing usage message:\n%s", res.Stderr)
	}
}

// -- `podium layer unregister` removes a layer.
func TestStandardDeploy_LayerUnregister(t *testing.T) {
	t.Parallel()
	reg := orgLocalReg(t)
	srv := startServer(t, reg)
	orgMustRegisterLayer(t, srv.BaseURL, "to-remove", reg)

	res := runPodium(t, "", nil,
		"layer", "unregister",
		"--registry", srv.BaseURL,
		"to-remove",
	)
	if res.Exit != 0 {
		t.Fatalf("layer unregister exit=%d stderr=%s", res.Exit, res.Stderr)
	}
	list := runPodium(t, "", nil, "layer", "list", "--registry", srv.BaseURL)
	if strings.Contains(list.Stdout, "to-remove") {
		t.Errorf("layer list still contains removed layer:\n%s", list.Stdout)
	}
}

// -- `podium layer reingest` triggers a fresh ingest for a local-source layer.
func TestStandardDeploy_LayerReingestLocal(t *testing.T) {
	t.Parallel()
	reg := orgLocalReg(t)
	// The registered layer is the registry's only source: booting with
	// --layer-path reg as well would register the same directory twice, and
	// the second layer would hold a copy of every artifact (§4.6 Same-ID
	// copies), which this test does not exercise.
	srv := startServer(t, "")
	orgMustRegisterLayer(t, srv.BaseURL, "local-test", reg)

	res := runPodium(t, "", nil,
		"layer", "reingest",
		"--registry", srv.BaseURL,
		"local-test",
	)
	if res.Exit != 0 {
		t.Fatalf("layer reingest exit=%d stderr=%s stdout=%s", res.Exit, res.Stderr, res.Stdout)
	}
	// §7.3.1: the cycle names each accepted artifact on standard output.
	if !strings.Contains(res.Stdout, "artifact: hello@1.0.0   layer: local-test") {
		t.Errorf("layer reingest stdout missing the accepted artifact line:\n%s", res.Stdout)
	}
}

// -- `podium layer reingest` fails when the layer does not exist.
func TestStandardDeploy_LayerReingestNonexistent(t *testing.T) {
	t.Parallel()
	srv := startServer(t, "")
	res := runPodium(t, "", nil,
		"layer", "reingest",
		"--registry", srv.BaseURL,
		"nonexistent",
	)
	if res.Exit != 1 {
		t.Errorf("exit=%d, want 1 (stderr=%s)", res.Exit, res.Stderr)
	}
	if !strings.Contains(res.Stderr, "reingest failed: HTTP 4") {
		t.Errorf("stderr missing 'reingest failed: HTTP 4':\n%s", res.Stderr)
	}
}

// -- `podium layer update` patches a layer's ref field.
func TestStandardDeploy_LayerUpdateRef(t *testing.T) {
	t.Parallel()
	srv := startServer(t, "")
	// Register a git-source layer.
	r := runPodium(t, "", nil,
		"layer", "register",
		"--registry", srv.BaseURL,
		"--id", "org-defaults",
		"--repo", "git@github.com:acme/podium-org-defaults.git",
		"--ref", "main",
	)
	if r.Exit != 0 {
		t.Fatalf("layer register exit=%d stderr=%s", r.Exit, r.Stderr)
	}

	res := runPodium(t, "", nil,
		"layer", "update",
		"--registry", srv.BaseURL,
		"--id", "org-defaults",
		"--ref", "release-v2",
	)
	if res.Exit != 0 {
		t.Fatalf("layer update exit=%d stderr=%s stdout=%s", res.Exit, res.Stderr, res.Stdout)
	}
	var obj map[string]any
	orgDecodeBody(t, []byte(res.Stdout), &obj)
	if lay := orgLayerOf(t, obj); lay["ref"] != "release-v2" {
		t.Errorf("ref=%v, want release-v2", lay["ref"])
	}
}

// -- `podium layer update` fails when no mutable field is given.
func TestStandardDeploy_LayerUpdateNoField(t *testing.T) {
	t.Parallel()
	res := runPodium(t, "", []string{"PODIUM_REGISTRY=http://127.0.0.1:19999"},
		"layer", "update", "--id", "org-defaults")
	if res.Exit != 2 {
		t.Errorf("exit=%d, want 2 (stderr=%s)", res.Exit, res.Stderr)
	}
	if !strings.Contains(res.Stderr, "at least one mutable field must be provided") {
		t.Errorf("stderr missing expected message:\n%s", res.Stderr)
	}
}

// -- `podium admin show-effective` happy path. A bootstrap
// admin reads the per-layer visibility for a target through the documented CLI
// command; a verified non-admin is refused with HTTP 403.
func TestStandardDeploy_ShowEffectiveHappyPath(t *testing.T) {
	t.Parallel()
	srv := startAuthServer(t, authServerSpec{
		BootstrapAdmins: []string{"alice@acme.com"},
		Layers: []authLayer{{
			ID:         "restricted",
			Files:      map[string]string{"finance/ledger/ARTIFACT.md": authAgent("restricted ledger")},
			Visibility: authVisibility{Users: []string{"bob@acme.com"}},
		}},
	})
	adminToken := srv.adminToken("alice@acme.com")
	carolToken := srv.token(authIdentity{Sub: "carol@acme.com", Email: "carol@acme.com"})

	// The admin's per-target view: the restricted layer is visible to bob
	// (listed in its users) and not to carol.
	show := runPodium(t, "", acliEnv(t, srv, adminToken), "admin", "show-effective", "bob@acme.com")
	if show.Exit != 0 {
		t.Fatalf("admin show-effective bob exit=%d stderr=%s", show.Exit, show.Stderr)
	}
	orgAssertLayerVisible(t, show.Stdout, "restricted", true, "bob is in the restricted layer's user list")

	showCarol := runPodium(t, "", acliEnv(t, srv, adminToken), "admin", "show-effective", "carol@acme.com")
	if showCarol.Exit != 0 {
		t.Fatalf("admin show-effective carol exit=%d stderr=%s", showCarol.Exit, showCarol.Stderr)
	}
	orgAssertLayerVisible(t, showCarol.Stdout, "restricted", false, "carol is not in the restricted layer's user list")

	// A verified non-admin is refused at the gate with HTTP 403.
	deny := runPodium(t, "", acliEnv(t, srv, carolToken), "admin", "show-effective", "bob@acme.com")
	if deny.Exit == 0 {
		t.Errorf("non-admin show-effective exit=0, want non-zero\nstderr:%s", deny.Stderr)
	}
	if !strings.Contains(deny.Stderr, "403") {
		t.Errorf("non-admin show-effective: stderr missing 403\nstderr: %s", deny.Stderr)
	}
}

// -- `podium admin show-effective --group` happy path. The
// repeatable --group flag injects the target's group claims so a group-gated
// layer resolves: the layer is visible when the documented group is supplied
// and hidden when it is not. A non-admin is refused with HTTP 403.
func TestStandardDeploy_ShowEffectiveWithGroups(t *testing.T) {
	t.Parallel()
	srv := startAuthServer(t, authServerSpec{
		BootstrapAdmins: []string{"alice@acme.com"},
		Layers: []authLayer{{
			ID:         "team-finance",
			Files:      map[string]string{"finance/ledger/ARTIFACT.md": authAgent("team finance ledger")},
			Visibility: authVisibility{Groups: []string{"acme-finance"}},
		}},
	})
	adminToken := srv.adminToken("alice@acme.com")
	carolToken := srv.token(authIdentity{Sub: "carol@acme.com", Email: "carol@acme.com"})

	// With the documented group supplied, the group-gated layer is visible to
	// the target. The Go flag parser stops at the first positional, so the
	// repeatable --group flag precedes the user-id, matching how every other
	// flag-bearing admin command is invoked (e.g. admin erase).
	withGroup := runPodium(t, "", acliEnv(t, srv, adminToken),
		"admin", "show-effective", "--group", "acme-finance", "bob@acme.com")
	if withGroup.Exit != 0 {
		t.Fatalf("admin show-effective --group exit=%d stderr=%s", withGroup.Exit, withGroup.Stderr)
	}
	orgAssertLayerVisible(t, withGroup.Stdout, "team-finance", true, "bob carries the acme-finance group claim")

	// Without the group the same layer is hidden, confirming --group feeds the
	// visibility computation.
	noGroup := runPodium(t, "", acliEnv(t, srv, adminToken),
		"admin", "show-effective", "bob@acme.com")
	if noGroup.Exit != 0 {
		t.Fatalf("admin show-effective (no group) exit=%d stderr=%s", noGroup.Exit, noGroup.Stderr)
	}
	orgAssertLayerVisible(t, noGroup.Stdout, "team-finance", false, "no group claim supplied")

	// A verified non-admin is refused at the gate with HTTP 403.
	deny := runPodium(t, "", acliEnv(t, srv, carolToken),
		"admin", "show-effective", "--group", "acme-finance", "bob@acme.com")
	if deny.Exit == 0 {
		t.Errorf("non-admin show-effective --group exit=0, want non-zero\nstderr:%s", deny.Stderr)
	}
	if !strings.Contains(deny.Stderr, "403") {
		t.Errorf("non-admin show-effective --group: stderr missing 403\nstderr: %s", deny.Stderr)
	}
}

// -- `podium admin show-effective` fails when --registry is missing.
func TestStandardDeploy_ShowEffectiveMissingRegistry(t *testing.T) {
	t.Parallel()
	res := runPodium(t, "", []string{"PODIUM_REGISTRY="}, "admin", "show-effective", "alice@acme.com")
	if res.Exit != 2 {
		t.Errorf("exit=%d, want 2 (stderr=%s)", res.Exit, res.Stderr)
	}
	if !strings.Contains(res.Stderr, "--registry is required") {
		t.Errorf("stderr missing '--registry is required':\n%s", res.Stderr)
	}
}

// -- `podium admin revoke` happy path. A bootstrap admin
// revokes a prior grant through the documented CLI command and the revocation
// takes effect (the demoted user is refused afterward); a verified non-admin is
// refused with HTTP 403.
func TestStandardDeploy_RevokeHappyPath(t *testing.T) {
	t.Parallel()
	srv := startAuthServer(t, authServerSpec{
		BootstrapAdmins: []string{"alice@acme.com"},
		Layers: []authLayer{{
			ID:         "restricted",
			Files:      map[string]string{"finance/ledger/ARTIFACT.md": authAgent("restricted ledger")},
			Visibility: authVisibility{Users: []string{"bob@acme.com"}},
		}},
	})
	adminToken := srv.adminToken("alice@acme.com")
	carolToken := srv.token(authIdentity{Sub: "carol@acme.com", Email: "carol@acme.com"})

	// Grant bob first so revoke has a grant to remove, then confirm bob holds
	// the admin role.
	if g := runPodium(t, "", acliEnv(t, srv, adminToken), "admin", "grant", "bob@acme.com"); g.Exit != 0 {
		t.Fatalf("admin grant bob exit=%d stderr=%s", g.Exit, g.Stderr)
	}
	bobToken := srv.token(authIdentity{Sub: "bob@acme.com", Email: "bob@acme.com"})
	if s := runPodium(t, "", acliEnv(t, srv, bobToken), "admin", "show-effective", "carol@acme.com"); s.Exit != 0 {
		t.Fatalf("granted bob show-effective exit=%d stderr=%s", s.Exit, s.Stderr)
	}

	// The admin revokes bob through the documented CLI command. The command
	// prints "revoked" to stderr and exits 0.
	revoke := runPodium(t, "", acliEnv(t, srv, adminToken), "admin", "revoke", "bob@acme.com")
	if revoke.Exit != 0 {
		t.Fatalf("admin revoke bob exit=%d stderr=%s", revoke.Exit, revoke.Stderr)
	}
	if !strings.Contains(revoke.Stderr, "revoked") {
		t.Errorf("revoke confirmation missing from stderr:\n%s", revoke.Stderr)
	}

	// The revocation took effect: bob is no longer an admin and is refused.
	bobAfter := runPodium(t, "", acliEnv(t, srv, bobToken), "admin", "show-effective", "carol@acme.com")
	if bobAfter.Exit == 0 {
		t.Errorf("revoked bob show-effective exit=0, want non-zero\nstderr:%s", bobAfter.Stderr)
	}
	if !strings.Contains(bobAfter.Stderr, "403") {
		t.Errorf("revoked bob: stderr missing 403\nstderr: %s", bobAfter.Stderr)
	}

	// A verified non-admin is refused at the gate with HTTP 403.
	deny := runPodium(t, "", acliEnv(t, srv, carolToken), "admin", "revoke", "dave@acme.com")
	if deny.Exit == 0 {
		t.Errorf("non-admin revoke exit=0, want non-zero\nstderr:%s", deny.Stderr)
	}
	if !strings.Contains(deny.Stderr, "403") {
		t.Errorf("non-admin revoke: stderr missing 403\nstderr: %s", deny.Stderr)
	}
}

// orgAssertLayerVisible decodes a `podium admin show-effective` JSON response
// and asserts the named layer's Visible flag matches want, so the test confirms
// the per-target computation rather than only the exit code. The server
// serializes core.EffectiveLayer under the §7.2.1 names (layer_id, visible,
// reason) in a "layers" array.
func orgAssertLayerVisible(t *testing.T, stdout, layerID string, want bool, why string) {
	t.Helper()
	var eff struct {
		Layers []struct {
			LayerID string `json:"layer_id"`
			Visible bool   `json:"visible"`
		} `json:"layers"`
	}
	if err := json.Unmarshal([]byte(stdout), &eff); err != nil {
		t.Fatalf("decode show-effective: %v\nstdout: %s", err, stdout)
	}
	var saw bool
	for _, l := range eff.Layers {
		if l.LayerID == layerID {
			saw = true
			if l.Visible != want {
				t.Errorf("show-effective layer %q Visible=%v, want %v (%s)", layerID, l.Visible, want, why)
			}
		}
	}
	if !saw {
		t.Fatalf("show-effective response missing layer %q: %s", layerID, stdout)
	}
}

// -- `podium admin revoke` fails when --registry is missing.
func TestStandardDeploy_RevokeMissingRegistry(t *testing.T) {
	t.Parallel()
	res := runPodium(t, "", []string{"PODIUM_REGISTRY="}, "admin", "revoke", "alice@acme.com")
	if res.Exit != 2 {
		t.Errorf("exit=%d, want 2 (stderr=%s)", res.Exit, res.Stderr)
	}
	if !strings.Contains(res.Stderr, "--registry is required") {
		t.Errorf("stderr missing '--registry is required':\n%s", res.Stderr)
	}
}

// -- `podium admin erase` redacts a user's identity from the audit log.
//
// Spec: §8.5 — the offline --audit-path form rewrites the whole file: it
// redacts the user in every record whatever its tenant, and its user.erased
// record carries no tenant. The registry is not running, so the rewrite
// races no live append.
func TestStandardDeploy_AdminErase(t *testing.T) {
	t.Parallel()
	const user, salt = "alice@acme.com", "tenant-salt"
	auditPath := filepath.Join(t.TempDir(), "audit.log")
	now := time.Now().UTC()
	auditSeed(t, auditPath,
		audit.Event{Type: audit.EventArtifactLoaded, Timestamp: now, Caller: user, Target: "finance/a", Tenant: core.OrgIDForName("acme")},
		audit.Event{Type: audit.EventArtifactLoaded, Timestamp: now, Caller: user, Target: "finance/b", Tenant: core.OrgIDForName("globex")},
		audit.Event{Type: audit.EventArtifactLoaded, Timestamp: now, Caller: user, Target: "finance/legacy"},
	)

	res := runPodium(t, "", nil,
		"admin", "erase",
		"--audit-path", auditPath,
		"--salt", salt,
		"--operator", "carol@acme.com",
		user,
	)
	if res.Exit != 0 {
		t.Fatalf("admin erase exit=%d stderr=%s stdout=%s", res.Exit, res.Stderr, res.Stdout)
	}
	if !strings.Contains(res.Stdout, "erased alice@acme.com in") {
		t.Errorf("stdout missing 'erased alice@acme.com in': %s", res.Stdout)
	}
	if !strings.Contains(res.Stdout, "audit events; tombstone written") {
		t.Errorf("stdout missing 'audit events; tombstone written': %s", res.Stdout)
	}

	tombstone := auditTombstone(user, salt)
	recs := auditReadRecords(t, auditPath)
	redacted := 0
	for _, r := range recs {
		if r.names(user) {
			t.Errorf("%s record (tenant %q) still names %s after the offline erase", r.Type, r.tenant(), user)
		}
		if r.Type == string(audit.EventArtifactLoaded) && r.Caller.Identity == tombstone {
			redacted++
		}
	}
	if redacted != 3 {
		t.Errorf("tombstoned artifact.loaded records = %d, want all 3 seeded ones\nlog:\n%s", redacted, brReadOrEmpty(auditPath))
	}
	if erased := auditFindType(t, recs, string(audit.EventUserErased)); erased.Tenant != nil {
		t.Errorf("offline user.erased carries tenant %q, want no tenant key", *erased.Tenant)
	}
	auditVerifyChain(t, auditPath)
}

// Spec: §8.5 — the default `podium admin erase` form drives the
// registry's /v1/admin/erase endpoint, which purges the user's owned layers
// and redacts the registry audit stream. Exercises the route end-to-end
// against a live standalone server.
// Spec: §8.1 — on a single-tenant registry a request event records the
// bound tenant, and user.erased records the tenant the erase acted in. The
// two come from different serverboot wiring (the core's bound tenant and the
// layer endpoint's tenant ID), and only the binary wires both, so this case
// pins that they agree; a mismatch would leave every labeled record outside
// the erase scope.
func TestStandardDeploy_AdminEraseRegistry(t *testing.T) {
	t.Parallel()
	srv, auditPath := brStartAuditServer(t, t.TempDir())
	getJSON(t, srv.BaseURL+"/v1/search_artifacts?query=ledger", nil)
	if !brPollContains(auditPath, "artifacts.searched", 5*time.Second) {
		t.Fatalf("audit log missing artifacts.searched:\n%s", brReadOrEmpty(auditPath))
	}

	res := runPodium(t, "", []string{"PODIUM_REGISTRY=" + srv.BaseURL},
		"admin", "erase", "--salt", "tenant-salt", "alice@acme.com")
	if res.Exit != 0 {
		t.Fatalf("admin erase --registry exit=%d stderr=%s stdout=%s", res.Exit, res.Stderr, res.Stdout)
	}
	if !strings.Contains(res.Stdout, "\"erased\"") {
		t.Errorf("stdout missing erased field: %s", res.Stdout)
	}
	// The registry-sourced user.erased event lands on the registry audit
	// stream (the same file the server writes).
	if !brPollContains(auditPath, "user.erased", 3*time.Second) {
		t.Fatalf("registry audit stream missing user.erased:\n%s", brReadOrEmpty(auditPath))
	}

	recs := auditReadRecords(t, auditPath)
	searched := auditFindType(t, recs, string(audit.EventArtifactsSearched)).tenant()
	if searched == "" {
		t.Errorf("artifacts.searched carries no tenant on a single-tenant registry\nlog:\n%s", brReadOrEmpty(auditPath))
	}
	if erased := auditFindType(t, recs, string(audit.EventUserErased)).tenant(); erased != searched {
		t.Errorf("user.erased tenant = %q, want the request-event tenant %q", erased, searched)
	}
}

// -- `podium admin erase` fails when no user-id is given.
func TestStandardDeploy_AdminEraseNoUserID(t *testing.T) {
	t.Parallel()
	res := runPodium(t, "", nil, "admin", "erase")
	if res.Exit != 2 {
		t.Errorf("exit=%d, want 2 (stderr=%s)", res.Exit, res.Stderr)
	}
	if !strings.Contains(res.Stderr, "usage: podium admin erase <user-id>") {
		t.Errorf("stderr missing usage message:\n%s", res.Stderr)
	}
}

// -- `podium admin erase` fails with a non-existent audit-path.
func TestStandardDeploy_AdminEraseBadAuditPath(t *testing.T) {
	t.Parallel()
	// NewFileSink creates missing parent directories, so a merely-absent path
	// is tolerated (erase exits 0 with zero events). To surface the documented
	// "open audit log:" diagnostic, point --audit-path under a regular file:
	// creating a directory there fails with ENOTDIR.
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatalf("write blocker file: %v", err)
	}
	badPath := filepath.Join(blocker, "audit.log")
	res := runPodium(t, "", nil,
		"admin", "erase",
		"--audit-path", badPath,
		"--salt", "tenant-salt",
		"--operator", "carol@acme.com",
		"alice@acme.com",
	)
	if res.Exit != 1 {
		t.Errorf("exit=%d, want 1 (stderr=%s)", res.Exit, res.Stderr)
	}
	if !strings.Contains(res.Stderr, "open audit log:") {
		t.Errorf("stderr missing 'open audit log:':\n%s", res.Stderr)
	}
}

// -- `podium lint` validates a layer's manifests as a required CI check.
func TestStandardDeploy_LintValid(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"skills/hello-world/ARTIFACT.md": greetSkillArtifact,
		"skills/hello-world/SKILL.md":    skillBody("hello-world"),
	})
	res := runPodium(t, "", nil, "lint", "--registry", reg)
	if res.Exit != 0 {
		t.Fatalf("lint exit=%d stdout=%s", res.Exit, res.Stdout)
	}
	if !strings.Contains(res.Stdout, "lint: no issues.") {
		t.Errorf("stdout missing 'lint: no issues.':\n%s", res.Stdout)
	}
}

// -- `podium lint` exits 1 and reports errors for invalid manifests.
func TestStandardDeploy_LintInvalid(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"skills/broken/ARTIFACT.md": "", // empty file — missing required frontmatter
	})
	res := runPodium(t, "", nil, "lint", "--registry", reg)
	if res.Exit != 1 {
		t.Errorf("exit=%d, want 1 (stdout=%s)", res.Exit, res.Stdout)
	}
}

// -- `podium login` emits verification URL and user code to stderr.
func TestStandardDeploy_LoginDeviceCode(t *testing.T) {
	t.Parallel()
	stub := orgOIDCStub(t)

	// Run podium login with a short context; it will print Visit:/User code: then
	// poll forever. We cancel after 5s and check stderr.
	bin := cmdharness.Bin(t, "podium")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	srvURL := "http://127.0.0.1:19990" // fake registry URL; login doesn't verify it exists
	cmd := exec.CommandContext(ctx, bin,
		"login",
		"--registry", srvURL,
		"--issuer", stub.URL+"/device",
		"--client-id", "podium-cli",
	)
	// An empty working directory keeps §7.5.2 workspace discovery from
	// climbing out of the checkout into the real ~/.podium.
	cmd.Dir = cmdharness.IsolatedHome(t)
	cmd.Env = isolatedEnv(t, "PODIUM_NO_AUTOSTANDALONE=1", "HOME="+t.TempDir(), "PODIUM_REGISTRY=")
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	_ = cmd.Run() // expected to fail (context deadline or poll error)

	combined := out.String()
	if !strings.Contains(combined, "Visit:") {
		t.Errorf("login stderr missing 'Visit:':\n%s", combined)
	}
	if !strings.Contains(combined, "User code:") {
		t.Errorf("login stderr missing 'User code:':\n%s", combined)
	}
}

// -- `podium login` fails with exit 2 when --registry is missing.
func TestStandardDeploy_LoginMissingRegistry(t *testing.T) {
	t.Parallel()
	res := runPodium(t, "", []string{"PODIUM_REGISTRY="}, "login", "--issuer", "http://example.com/device")
	if res.Exit != 2 {
		t.Errorf("exit=%d, want 2 (stderr=%s)", res.Exit, res.Stderr)
	}
	if !strings.Contains(res.Stderr, "no registry configured") {
		t.Errorf("stderr missing '--registry is required':\n%s", res.Stderr)
	}
}

// -- `podium login` fails with exit 2 when --issuer is missing.
func TestStandardDeploy_LoginMissingIssuer(t *testing.T) {
	t.Parallel()
	res := runPodium(t, "", []string{"PODIUM_OAUTH_AUTHORIZATION_ENDPOINT=", "PODIUM_REGISTRY="},
		"login", "--registry", "http://127.0.0.1:19990")
	if res.Exit != 2 {
		t.Errorf("exit=%d, want 2 (stderr=%s)", res.Exit, res.Stderr)
	}
	if !strings.Contains(res.Stderr, "--issuer") {
		t.Errorf("stderr missing expected message:\n%s", res.Stderr)
	}
}

// -- MCP server initializes successfully; PODIUM_VERIFY_SIGNATURES defaults to
// always (§6.2), so an unsigned artifact is refused with
// materialize.signature_missing. The registry starts unsigned because it signs
// at ingest by default, and the bridge is given a verification key so it
// starts under the default policy.
func TestStandardDeploy_MCPVerifySignaturesDefault(t *testing.T) {
	t.Parallel()
	reg := orgLocalReg(t)
	srv := startServerUnsigned(t, reg)
	env := []string{
		"PODIUM_REGISTRY=" + srv.BaseURL,
		"PODIUM_CACHE_DIR=" + t.TempDir(),
		verifyKeyEnv(t),
	}
	res := mcpExec(t, env, rpcReq{ID: 1, Method: "initialize", Params: map[string]any{
		"protocolVersion": "2024-11-05",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "test", "version": "1"},
	}}, toolCall(2, "load_artifact", map[string]any{"id": "hello"}))
	result := rpcResult(t, res.Stdout, 1)
	if result["serverInfo"] == nil {
		t.Errorf("initialize response missing serverInfo: %v", result)
	}
	if errStr, _ := rpcResult(t, res.Stdout, 2)["error"].(string); !strings.HasPrefix(errStr, "materialize.signature_missing") {
		t.Errorf("unsigned load under the default policy = %q, want materialize.signature_missing", errStr)
	}
}

// -- the MCP bridge reads PODIUM_SESSION_TOKEN and the
// registry verifies it end-to-end: a meta-tool call carrying a JWT signed by
// the registered runtime key returns the artifact.
func TestStandardDeploy_MCPSessionToken(t *testing.T) {
	t.Parallel()
	priv, pem := injKeyPair(t)
	reg := writeRegistry(t, map[string]string{
		"finance/run/ARTIFACT.md": "---\ntype: agent\nversion: 1.0.0\ndescription: Run variance analysis for month-end close across vendor payments.\n---\n\nbody\n",
	})
	srv := injServer(t, reg, priv, pem)
	token := injSignJWT(t, priv, injClaims("alice"))

	env := []string{
		"PODIUM_REGISTRY=" + srv.BaseURL,
		"PODIUM_IDENTITY_PROVIDER=injected-session-token",
		"PODIUM_SESSION_TOKEN=" + token,
		"PODIUM_CACHE_DIR=" + t.TempDir(),
		"PODIUM_VERIFY_SIGNATURES=never",
	}
	res := mcpExec(t, env, toolCall(1, "search_artifacts", map[string]any{"query": "variance"}))
	body := mustJSON(rpcResult(t, res.Stdout, 1))
	if !strings.Contains(body, "finance/run") {
		t.Errorf("MCP search via injected token did not return the artifact (token rejected?): %s\nstderr: %s", body, res.Stderr)
	}

	// Negative control: an unverifiable token is rejected by the registry, so
	// the artifact is not returned.
	envBad := []string{
		"PODIUM_REGISTRY=" + srv.BaseURL,
		"PODIUM_IDENTITY_PROVIDER=injected-session-token",
		"PODIUM_SESSION_TOKEN=not-a-valid-jwt",
		"PODIUM_CACHE_DIR=" + t.TempDir(),
		"PODIUM_VERIFY_SIGNATURES=never",
	}
	resBad := mcpExec(t, envBad, toolCall(1, "search_artifacts", map[string]any{"query": "variance"}))
	if strings.Contains(mustJSON(rpcEnvelope(t, resBad.Stdout, 1)), "finance/run") {
		t.Errorf("unverifiable token still returned the artifact")
	}
}

// -- the MCP bridge reads PODIUM_SESSION_TOKEN_FILE
// (preferred over the env var) and the registry verifies it.
func TestStandardDeploy_MCPSessionTokenFile(t *testing.T) {
	t.Parallel()
	priv, pem := injKeyPair(t)
	reg := writeRegistry(t, map[string]string{
		"finance/run/ARTIFACT.md": "---\ntype: agent\nversion: 1.0.0\ndescription: Run variance analysis for month-end close across vendor payments.\n---\n\nbody\n",
	})
	srv := injServer(t, reg, priv, pem)
	token := injSignJWT(t, priv, injClaims("alice"))
	tokFile := filepath.Join(t.TempDir(), "session.jwt")
	if err := os.WriteFile(tokFile, []byte(token+"\n"), 0o600); err != nil {
		t.Fatalf("write token file: %v", err)
	}

	env := []string{
		"PODIUM_REGISTRY=" + srv.BaseURL,
		"PODIUM_IDENTITY_PROVIDER=injected-session-token",
		"PODIUM_SESSION_TOKEN_FILE=" + tokFile,
		"PODIUM_CACHE_DIR=" + t.TempDir(),
		"PODIUM_VERIFY_SIGNATURES=never",
	}
	res := mcpExec(t, env, toolCall(1, "search_artifacts", map[string]any{"query": "variance"}))
	body := mustJSON(rpcResult(t, res.Stdout, 1))
	if !strings.Contains(body, "finance/run") {
		t.Errorf("MCP search via session-token file did not return the artifact: %s\nstderr: %s", body, res.Stderr)
	}
}

// -- `podium admin migrate-to-standard` with --dry-run reports plan and exits 0.
func TestStandardDeploy_MigrateToStandardDryRun(t *testing.T) {
	t.Parallel()
	// Populate a source SQLite by running a standalone server with PODIUM_SQLITE_PATH set,
	// registering a layer, then stopping it.
	srcDB := filepath.Join(t.TempDir(), "source.db")
	reg := orgLocalReg(t)

	srv := startServerArgs(t, []string{
		"HOME=" + t.TempDir(),
		"PODIUM_SQLITE_PATH=" + srcDB,
		"PODIUM_SIGN=none",
	}, "serve", "--standalone", "--layer-path", reg)
	// Register a layer to populate the DB.
	orgMustRegisterLayer(t, srv.BaseURL, "migrate-test-layer", reg)
	// Stop the server.
	stopProc(srv.cmd)
	time.Sleep(300 * time.Millisecond)

	// --dry-run should not connect to Postgres; exit 0.
	res := runPodium(t, "", nil,
		"admin", "migrate-to-standard",
		"--source-sqlite", srcDB,
		"--target-postgres-dsn", "postgres://podium:podium@127.0.0.1:5432/podium",
		"--dry-run",
	)
	if res.Exit != 0 {
		t.Fatalf("migrate-to-standard --dry-run exit=%d stderr=%s stdout=%s", res.Exit, res.Stderr, res.Stdout)
	}
	if !strings.Contains(res.Stdout, "source plan:") {
		t.Errorf("stdout missing 'source plan:':\n%s", res.Stdout)
	}
	if !strings.Contains(res.Stdout, "dry-run; nothing migrated") {
		t.Errorf("stdout missing dry-run notice:\n%s", res.Stdout)
	}
}

// -- `podium admin migrate-to-standard` requires --source-sqlite.
func TestStandardDeploy_MigrateRequiresSourceSQLite(t *testing.T) {
	t.Parallel()
	res := runPodium(t, "", []string{"HOME=" + t.TempDir()},
		"admin", "migrate-to-standard",
		"--target-postgres-dsn", "postgres://x/y",
	)
	if res.Exit != 2 {
		t.Errorf("exit=%d, want 2 (stderr=%s)", res.Exit, res.Stderr)
	}
	if !strings.Contains(res.Stderr, "--source-sqlite is required") {
		t.Errorf("stderr missing '--source-sqlite is required':\n%s", res.Stderr)
	}
}

// -- `podium admin migrate-to-standard` requires --target-postgres-dsn when target-store is postgres.
func TestStandardDeploy_MigrateRequiresPostgresDSN(t *testing.T) {
	t.Parallel()
	// Create a placeholder source db file.
	srcDB := filepath.Join(t.TempDir(), "test.db")
	if err := os.WriteFile(srcDB, []byte{}, 0o644); err != nil {
		t.Fatalf("create placeholder db: %v", err)
	}
	res := runPodium(t, "", nil,
		"admin", "migrate-to-standard",
		"--source-sqlite", srcDB,
	)
	if res.Exit != 2 {
		t.Errorf("exit=%d, want 2 (stderr=%s)", res.Exit, res.Stderr)
	}
	if !strings.Contains(res.Stderr, "--target-postgres-dsn is required when --target-store=postgres") {
		t.Errorf("stderr missing expected message:\n%s", res.Stderr)
	}
}

// -- `podium admin migrate-to-standard` migrates metadata to a SQLite target.
func TestStandardDeploy_MigrateToSQLite(t *testing.T) {
	t.Parallel()
	srcDB := filepath.Join(t.TempDir(), "source.db")
	reg := orgLocalReg(t)

	// Populate source by running a server.
	srv := startServerArgs(t, []string{
		"HOME=" + t.TempDir(),
		"PODIUM_SQLITE_PATH=" + srcDB,
		"PODIUM_SIGN=none",
	}, "serve", "--standalone", "--layer-path", reg)
	orgMustRegisterLayer(t, srv.BaseURL, "migrate-layer", reg)
	stopProc(srv.cmd)
	time.Sleep(300 * time.Millisecond)

	dstDir := t.TempDir()
	dstDB := filepath.Join(dstDir, "dst.db")
	dstObjects := filepath.Join(dstDir, "objects")

	res := runPodium(t, "", nil,
		"admin", "migrate-to-standard",
		"--source-sqlite", srcDB,
		"--target-store", "sqlite",
		"--target-sqlite", dstDB,
		"--target-objects-type", "filesystem",
		"--target-objects", dstObjects,
	)
	if res.Exit != 0 {
		t.Fatalf("migrate exit=%d stderr=%s stdout=%s", res.Exit, res.Stderr, res.Stdout)
	}
	if !strings.Contains(res.Stdout, "metadata migration complete") {
		t.Errorf("stdout missing 'metadata migration complete':\n%s", res.Stdout)
	}
	if _, err := os.Stat(dstDB); err != nil {
		t.Errorf("destination db missing: %v", err)
	}
}

// -- `podium admin migrate-to-standard` copies audit log when paths are supplied.
func TestStandardDeploy_MigrateAuditLog(t *testing.T) {
	t.Parallel()
	srcDB := filepath.Join(t.TempDir(), "source.db")
	reg := orgLocalReg(t)

	// Populate source SQLite.
	srv := startServerArgs(t, []string{
		"HOME=" + t.TempDir(),
		"PODIUM_SQLITE_PATH=" + srcDB,
		"PODIUM_SIGN=none",
	}, "serve", "--standalone", "--layer-path", reg)
	stopProc(srv.cmd)
	time.Sleep(300 * time.Millisecond)

	// Write a source audit log.
	srcAudit := filepath.Join(t.TempDir(), "audit-src.log")
	if err := os.WriteFile(srcAudit, []byte(`{"event":"test"}`+"\n"), 0o644); err != nil {
		t.Fatalf("write audit log: %v", err)
	}

	dstDir := t.TempDir()
	dstDB := filepath.Join(dstDir, "dst.db")
	dstAudit := filepath.Join(dstDir, "audit-dst.log")

	res := runPodium(t, "", nil,
		"admin", "migrate-to-standard",
		"--source-sqlite", srcDB,
		"--source-audit-log", srcAudit,
		"--target-store", "sqlite",
		"--target-sqlite", dstDB,
		"--target-audit-log", dstAudit,
	)
	if res.Exit != 0 {
		t.Fatalf("migrate exit=%d stderr=%s stdout=%s", res.Exit, res.Stderr, res.Stdout)
	}
	if !strings.Contains(res.Stdout, "audit log copied") {
		t.Errorf("stdout missing 'audit log copied':\n%s", res.Stdout)
	}
	if _, err := os.Stat(dstAudit); err != nil {
		t.Errorf("destination audit log missing: %v", err)
	}
}

// -- `podium admin reembed` triggers vector re-embedding and returns JSON.
func TestStandardDeploy_AdminReembed(t *testing.T) {
	t.Parallel()
	reg := orgLocalReg(t)
	srv := startServer(t, reg)

	res := runPodium(t, "", nil,
		"admin", "reembed",
		"--registry", srv.BaseURL,
	)
	// reembed requires a configured vector backend + embedder. A plain
	// standalone server has neither, so the request reaches the server and
	// returns the structured "vector search not configured" error. This
	// documents the operational requirement that reembed needs vectors wired.
	if res.Exit == 0 {
		return // a backend was configured in the environment; success is fine
	}
	if !strings.Contains(res.Stderr, "vector search not configured") {
		t.Errorf("admin reembed exit=%d; want exit 0 or a 'vector search not configured' error\nstderr=%s", res.Exit, res.Stderr)
	}
}

// -- `podium admin reembed --only-missing` posts to /v1/admin/reembed?only_missing=true.
func TestStandardDeploy_AdminReembedOnlyMissing(t *testing.T) {
	t.Parallel()
	reg := orgLocalReg(t)
	srv := startServer(t, reg)

	res := runPodium(t, "", nil,
		"admin", "reembed",
		"--registry", srv.BaseURL,
		"--only-missing",
	)
	// As elsewhere, reembed needs a vector backend; without one
	// the --only-missing request returns the structured not-configured error.
	if res.Exit == 0 {
		return
	}
	if !strings.Contains(res.Stderr, "vector search not configured") {
		t.Errorf("admin reembed --only-missing exit=%d; want exit 0 or 'vector search not configured'\nstderr=%s", res.Exit, res.Stderr)
	}
}

// -- `podium admin reembed --artifact` requires --version.
func TestStandardDeploy_AdminReembedArtifactNoVersion(t *testing.T) {
	t.Parallel()
	res := runPodium(t, "", []string{"PODIUM_REGISTRY=http://127.0.0.1:19999"},
		"admin", "reembed", "--artifact", "my-skill")
	if res.Exit != 2 {
		t.Errorf("exit=%d, want 2 (stderr=%s)", res.Exit, res.Stderr)
	}
	if !strings.Contains(res.Stderr, "--version is required with --artifact") {
		t.Errorf("stderr missing expected message:\n%s", res.Stderr)
	}
}

// -- `podium admin runtime register --keys-file` writes the trusted runtime
// signing key set the registry reads at startup (§6.3.2). The command writes
// a local file and reaches no registry.
func TestStandardDeploy_RuntimeRegister(t *testing.T) {
	t.Parallel()
	pemPath := orgRSAPublicKeyPEM(t)
	keysFile := filepath.Join(t.TempDir(), "runtimes.json")

	res := runPodium(t, "", nil,
		"admin", "runtime", "register",
		"--keys-file", keysFile,
		"--issuer", "https://bedrock.amazonaws.com",
		"--algorithm", "RS256",
		"--public-key-file", pemPath,
	)
	if res.Exit != 0 {
		t.Fatalf("runtime register exit=%d stderr=%s stdout=%s", res.Exit, res.Stderr, res.Stdout)
	}
	body, err := os.ReadFile(keysFile)
	if err != nil {
		t.Fatalf("read keys file: %v", err)
	}
	var records []struct {
		Issuer       string `json:"issuer"`
		Algorithm    string `json:"algorithm"`
		PublicKeyPEM string `json:"public_key_pem"`
	}
	orgDecodeBody(t, body, &records)
	if len(records) != 1 {
		t.Fatalf("records = %d, want 1:\n%s", len(records), body)
	}
	if records[0].Issuer != "https://bedrock.amazonaws.com" {
		t.Errorf("issuer = %q", records[0].Issuer)
	}
	if records[0].Algorithm != "RS256" {
		t.Errorf("algorithm = %q", records[0].Algorithm)
	}
	if !strings.Contains(records[0].PublicKeyPEM, "BEGIN PUBLIC KEY") {
		t.Errorf("public_key_pem = %q", records[0].PublicKeyPEM)
	}
}

// -- `podium admin runtime register` fails when required flags are missing,
// and the message names --keys-file rather than a registry URL (§13.12).
func TestStandardDeploy_RuntimeRegisterMissingFlags(t *testing.T) {
	t.Parallel()
	res := runPodium(t, "", []string{"PODIUM_REGISTRY=http://127.0.0.1:19999"},
		"admin", "runtime", "register", "--issuer", "x")
	if res.Exit != 2 {
		t.Errorf("exit=%d, want 2 (stderr=%s)", res.Exit, res.Stderr)
	}
	if !strings.Contains(res.Stderr, "--keys-file, --issuer, --algorithm, and --public-key-file are required") {
		t.Errorf("stderr missing expected message:\n%s", res.Stderr)
	}
	if strings.Contains(res.Stderr, "--registry") {
		t.Errorf("stderr still names --registry:\n%s", res.Stderr)
	}
}

// -- `/v1/admin/grants` POST is admin-gated; non-admin caller receives 403.
func TestStandardDeploy_AdminGrantsEndpoint403(t *testing.T) {
	t.Parallel()
	srv := startServer(t, "")

	st, body := orgPostJSON(t, srv.BaseURL+"/v1/admin/grants", map[string]any{
		"user_id": "alice@acme.com",
	})
	if st != 403 {
		t.Errorf("POST /v1/admin/grants = %d, want 403 (body=%s)", st, body)
	}
	var resp map[string]any
	orgDecodeBody(t, body, &resp)
	if code, _ := resp["code"].(string); code != "auth.forbidden" {
		t.Errorf("response code=%q, want auth.forbidden (body=%s)", code, body)
	}
}

// -- `/v1/layers` POST registers a layer and returns webhook_url.
func TestStandardDeploy_LayersPostWebhookURL(t *testing.T) {
	t.Parallel()
	srv := startServer(t, "")

	st, body := orgPostJSON(t, srv.BaseURL+"/v1/layers", map[string]any{
		"id":           "org-defaults",
		"source_type":  "git",
		"repo":         "git@github.com:acme/podium-org-defaults.git",
		"ref":          "main",
		"root":         "artifacts/",
		"organization": true,
	})
	if st != 200 && st != 201 {
		t.Fatalf("POST /v1/layers = %d, want 200 or 201 (body=%s)", st, body)
	}
	var resp map[string]any
	orgDecodeBody(t, body, &resp)

	// The layer is nested under "layer" and carries the §7.3.1 member
	// names, which are lower snake_case.
	layer := orgLayerOf(t, resp)
	if layer["id"] != "org-defaults" {
		t.Errorf("layer id=%v, want org-defaults", layer["id"])
	}
	// webhook_url and webhook_secret may be at top level or in layer.
	webhookURL, _ := resp["webhook_url"].(string)
	if webhookURL == "" {
		webhookURL, _ = layer["webhook_url"].(string)
	}
	if webhookURL == "" {
		t.Errorf("webhook_url absent or empty in response: %s", body)
	}
	webhookSecret, _ := resp["webhook_secret"].(string)
	if webhookSecret == "" {
		webhookSecret, _ = layer["webhook_secret"].(string)
	}
	if webhookSecret == "" {
		t.Errorf("webhook_secret absent or empty in response: %s", body)
	}
}

// -- `/v1/layers` GET returns the ordered layer list.
func TestStandardDeploy_LayersGetList(t *testing.T) {
	t.Parallel()
	srv := startServer(t, "")

	// Register two layers via CLI.
	r := runPodium(t, "", nil,
		"layer", "register",
		"--registry", srv.BaseURL,
		"--id", "layer-x",
		"--repo", "git@github.com:acme/x.git",
		"--ref", "main",
	)
	if r.Exit != 0 {
		t.Fatalf("layer register exit=%d", r.Exit)
	}

	st, body := getRaw(t, srv.BaseURL+"/v1/layers")
	if st != 200 {
		t.Errorf("GET /v1/layers = %d, want 200 (body=%s)", st, body)
	}
	if !strings.Contains(string(body), "layer-x") {
		t.Errorf("/v1/layers body missing layer-x: %s", body)
	}
}

// -- `/v1/layers/reorder` re-sequences layers and is reflected by subsequent GET.
func TestStandardDeploy_LayersReorder(t *testing.T) {
	t.Parallel()
	srv := startServer(t, "")

	// Register two layers.
	for _, id := range []string{"alpha", "beta"} {
		r := runPodium(t, "", nil,
			"layer", "register",
			"--registry", srv.BaseURL,
			"--id", id,
			"--repo", "git@github.com:acme/"+id+".git",
			"--ref", "main",
		)
		if r.Exit != 0 {
			t.Fatalf("layer register %s exit=%d", id, r.Exit)
		}
	}

	// Reorder: beta first.
	st, body := orgPostJSON(t, srv.BaseURL+"/v1/layers/reorder", map[string]any{
		"order": []string{"beta", "alpha"},
	})
	if st != 200 {
		t.Fatalf("POST /v1/layers/reorder = %d (body=%s)", st, body)
	}

	// Verify order.
	_, listBody := getRaw(t, srv.BaseURL+"/v1/layers")
	idxBeta := strings.Index(string(listBody), "beta")
	idxAlpha := strings.Index(string(listBody), "alpha")
	if idxBeta < 0 || idxAlpha < 0 {
		t.Fatalf("/v1/layers missing expected ids: %s", listBody)
	}
	if idxBeta >= idxAlpha {
		t.Errorf("reorder not reflected: beta should appear before alpha:\n%s", listBody)
	}
}

// -- `/v1/admin/reembed` POST returns HTTP 200.
func TestStandardDeploy_AdminReembedEndpoint(t *testing.T) {
	t.Parallel()
	srv := startServer(t, "")
	st, body := orgPostJSON(t, srv.BaseURL+"/v1/admin/reembed", map[string]any{})
	// Spec: §4.7 — a standalone boot configures no identity provider, so it
	// authenticates no caller, the admin gate is skipped, and the endpoint is
	// reachable. It still requires a configured vector backend. A plain
	// standalone server has none, so the POST returns 404
	// registry.reembed_unavailable with retryable false (§6.10). When a
	// backend is wired the endpoint returns 200; accept either.
	if st == 200 {
		var obj map[string]any
		orgDecodeBody(t, body, &obj)
		return
	}
	var env map[string]any
	orgDecodeBody(t, body, &env)
	if st != 404 || env["code"] != "registry.reembed_unavailable" || env["retryable"] != false {
		t.Errorf("POST /v1/admin/reembed = %d (body=%s); want 200, or 404 registry.reembed_unavailable with retryable false", st, body)
	}
}

// -- `/v1/quota` GET returns tenant quota limits and usage.
func TestStandardDeploy_QuotaEndpoint(t *testing.T) {
	t.Parallel()
	srv := startServer(t, "")
	st, body := getRaw(t, srv.BaseURL+"/v1/quota")
	if st == 404 {
		t.Skip("quota not provisioned for default tenant — GET /v1/quota returned 404")
	}
	if st != 200 {
		t.Fatalf("GET /v1/quota = %d, want 200 (body=%s)", st, body)
	}
	var obj map[string]any
	orgDecodeBody(t, body, &obj)
	for _, key := range []string{"tenant_id", "limits", "usage"} {
		if _, ok := obj[key]; !ok {
			t.Errorf("/v1/quota response missing key %q: %s", key, body)
		}
	}
	usage, _ := obj["usage"].(map[string]any)
	if _, ok := usage["storage_bytes"]; !ok {
		t.Errorf("/v1/quota usage missing storage_bytes: %s", body)
	}
}

// -- `/scim/v2/Users` POST creates a user when SCIM is configured.
func TestStandardDeploy_SCIMCreateUser(t *testing.T) {
	t.Parallel()
	srv := startServerArgs(t, []string{
		"HOME=" + t.TempDir(),
		"PODIUM_SCIM_TOKENS=scim-token",
	}, "serve", "--standalone")

	scimBody := []byte(`{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],"userName":"alice@acme.com","active":true}`)
	st, body := orgPostRaw(t, srv.BaseURL+"/scim/v2/Users", "application/scim+json", scimBody, map[string]string{
		"Authorization": "Bearer scim-token",
	})
	if st != 201 {
		t.Errorf("POST /scim/v2/Users = %d, want 201 (body=%s)", st, body)
	}
	if !strings.Contains(string(body), "alice@acme.com") {
		t.Errorf("SCIM response missing userName: %s", body)
	}
}

// -- `/scim/v2/Users` POST is rejected without a valid bearer token.
func TestStandardDeploy_SCIMUnauthorized(t *testing.T) {
	t.Parallel()
	srv := startServerArgs(t, []string{
		"HOME=" + t.TempDir(),
		"PODIUM_SCIM_TOKENS=scim-token",
	}, "serve", "--standalone")

	scimBody := []byte(`{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],"userName":"bob@acme.com","active":true}`)
	st, _ := orgPostRaw(t, srv.BaseURL+"/scim/v2/Users", "application/scim+json", scimBody, map[string]string{
		"Authorization": "Bearer wrong-token",
	})
	if st != 401 && st != 403 {
		t.Errorf("POST /scim/v2/Users with wrong token = %d, want 401 or 403", st)
	}
}

// -- `/healthz` returns HTTP 200 when the registry is ready.
func TestStandardDeploy_Healthz(t *testing.T) {
	t.Parallel()
	srv := startServer(t, "")
	st, body := getRaw(t, srv.BaseURL+"/healthz")
	if st != 200 {
		t.Errorf("GET /healthz = %d, want 200 (body=%s)", st, body)
	}
	var obj map[string]any
	orgDecodeBody(t, body, &obj)
	// §13.9: /healthz reports the mode; liveness is the 200 status and
	// there is no readiness boolean.
	if obj["mode"] == nil {
		t.Errorf("/healthz body missing mode: %s", body)
	}
	if _, present := obj["ready"]; present {
		t.Errorf("/healthz carries undocumented `ready` field: %s", body)
	}
}

// -- `/readyz` returns HTTP 200 when the registry is ready.
func TestStandardDeploy_Readyz(t *testing.T) {
	t.Parallel()
	srv := startServer(t, "")
	st := getStatus(t, srv.BaseURL+"/readyz")
	if st != 200 {
		t.Errorf("GET /readyz = %d, want 200", st)
	}
}

// -- `GET /v1/admin/show-effective` returns 403 for non-admin caller.
func TestStandardDeploy_ShowEffectiveEndpoint403(t *testing.T) {
	t.Parallel()
	srv := startServer(t, "")
	st, body := getRaw(t, srv.BaseURL+"/v1/admin/show-effective?user_id=alice@acme.com")
	if st != 403 {
		t.Errorf("GET /v1/admin/show-effective = %d, want 403 (body=%s)", st, body)
	}
	var resp map[string]any
	orgDecodeBody(t, body, &resp)
	if code, _ := resp["code"].(string); code != "auth.forbidden" {
		t.Errorf("response code=%q, want auth.forbidden (body=%s)", code, body)
	}
}

// -- `podium layer watch` polls reingest on an interval until interrupted.
func TestStandardDeploy_LayerWatchPolls(t *testing.T) {
	t.Parallel()
	reg := orgLocalReg(t)
	srv := startServer(t, reg)
	orgMustRegisterLayer(t, srv.BaseURL, "local-test", reg)

	// Start watch in background via exec.CommandContext.
	bin := cmdharness.Bin(t, "podium")
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	logFile := filepath.Join(t.TempDir(), "watch.log")
	lf, err := os.Create(logFile)
	if err != nil {
		t.Fatalf("create log file: %v", err)
	}
	defer func() { _ = lf.Close() }()

	cmd := exec.CommandContext(ctx, bin,
		"layer", "watch",
		"--registry", srv.BaseURL,
		"--id", "local-test",
		"--interval", "1s",
	)
	// An empty working directory keeps §7.5.2 workspace discovery from
	// climbing out of the checkout into the real ~/.podium.
	cmd.Dir = cmdharness.IsolatedHome(t)
	cmd.Env = isolatedEnv(t, "PODIUM_NO_AUTOSTANDALONE=1")
	cmd.Stdout = lf
	cmd.Stderr = lf
	if err := cmd.Start(); err != nil {
		t.Fatalf("start watch: %v", err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() })

	// Wait up to 6s for at least one reingest line.
	deadline := time.Now().Add(6 * time.Second)
	var logContents string
	for time.Now().Before(deadline) {
		time.Sleep(500 * time.Millisecond)
		if b, err := os.ReadFile(logFile); err == nil {
			logContents = string(b)
			if strings.Contains(logContents, "[reingest local-test]") {
				break
			}
		}
	}
	// Send SIGINT.
	_ = cmd.Process.Signal(os.Interrupt)
	_, _ = cmd.Process.Wait()

	if !strings.Contains(logContents, "[reingest local-test]") {
		t.Errorf("layer watch did not produce '[reingest local-test]' within 6s\nlog:\n%s", logContents)
	}
}

// -- `podium layer watch` fails with exit 2 when no layer id is given.
func TestStandardDeploy_LayerWatchMissingID(t *testing.T) {
	t.Parallel()
	res := runPodium(t, "", []string{"PODIUM_REGISTRY=http://127.0.0.1:19999"},
		"layer", "watch", "--interval", "1s")
	if res.Exit != 2 {
		t.Errorf("exit=%d, want 2 (stderr=%s)", res.Exit, res.Stderr)
	}
	if !strings.Contains(res.Stderr, "--registry and a layer id are required") {
		t.Errorf("stderr missing expected message:\n%s", res.Stderr)
	}
}

// -- user-defined layer cap of 3 is enforced per identity.
// spec: §7.3.1 / §1.4 — "Default cap: 3 user-defined
// layers per identity"; exceeding it returns a quota.* error.
func TestStandardDeploy_UserDefinedLayerCap(t *testing.T) {
	t.Parallel()
	srv := startServer(t, "")

	reg := func(id string) (int, []byte) {
		return orgPostJSON(t, srv.BaseURL+"/v1/layers", map[string]any{
			"id": id, "source_type": "local", "local_path": t.TempDir(),
			"user_defined": true, "owner": "alice@acme.com",
		})
	}
	// The first three personal layers register cleanly.
	for _, id := range []string{"alice-a", "alice-b", "alice-c"} {
		if st, body := reg(id); st != 201 {
			t.Fatalf("register %s = %d, want 201 (body=%s)", id, st, body)
		}
	}
	// The fourth exceeds the cap and is rejected with quota.layer_count_exceeded.
	st, body := reg("alice-d")
	if st != 429 {
		t.Fatalf("register 4th = %d, want 429 (body=%s)", st, body)
	}
	var env map[string]any
	orgDecodeBody(t, body, &env)
	if env["code"] != "quota.layer_count_exceeded" {
		t.Errorf("4th register code=%v, want quota.layer_count_exceeded", env["code"])
	}

	// The list holds exactly the three accepted layers for the identity.
	_, listBody := getRaw(t, srv.BaseURL+"/v1/layers")
	var list struct {
		Layers []map[string]any `json:"layers"`
	}
	orgDecodeBody(t, listBody, &list)
	owned := 0
	for _, l := range list.Layers {
		ud, _ := l["user_defined"].(bool)
		if ud && l["owner"] == "alice@acme.com" {
			owned++
		}
	}
	if owned != 3 {
		t.Errorf("alice owns %d user-defined layers, want 3 (rejected layer must not persist):\n%s", owned, listBody)
	}
}

// -- `podium quota` CLI prints tenant quotas via /v1/quota.
func TestStandardDeploy_QuotaCLI(t *testing.T) {
	t.Parallel()
	srv := startServer(t, "")

	// Check if the server supports /v1/quota first.
	st, _ := getRaw(t, srv.BaseURL+"/v1/quota")
	if st == 404 {
		t.Skip("quota not provisioned for default tenant — GET /v1/quota returned 404; skipping CLI test")
	}

	res := runPodium(t, "", nil, "quota", "--registry", srv.BaseURL)
	if res.Exit != 0 {
		t.Fatalf("podium quota exit=%d stderr=%s stdout=%s", res.Exit, res.Stderr, res.Stdout)
	}
}

// -- `podium admin` with no subcommand prints help and exits 2.
func TestStandardDeploy_AdminNoSubcommand(t *testing.T) {
	t.Parallel()
	res := runPodium(t, "", nil, "admin")
	if res.Exit != 2 {
		t.Errorf("exit=%d, want 2 (stderr=%s stdout=%s)", res.Exit, res.Stderr, res.Stdout)
	}
	combined := res.Stdout + res.Stderr
	for _, sub := range []string{"grant", "revoke", "erase", "reembed", "runtime"} {
		if !strings.Contains(combined, sub) {
			t.Errorf("admin help missing subcommand %q:\n%s", sub, combined)
		}
	}
}

// Spec: §4.7.9, §13.12 — the key-generation procedure docs/deployment/modes/clustered.md
// publishes for the chart's signing Secret. The page's commands run verbatim
// on a test HOME that already holds an unsigned standalone store.
// `podium admin signing-key generate` writes a 0600 key file the key-file
// reader accepts into the scratch directory alone, so the test HOME's store
// stays byte-for-byte as it was and gains no file. The key set generate prints
// equals the page's extraction output, which is the value a bridge's
// PODIUM_SIGNATURE_VERIFY_KEY takes, and a registry reading the key from a
// read-only directory (the chart's Secret mount) signs what it serves, so the
// bridge loads under the always default.
func TestStandardDeploy_SigningKeyFileFromGenerate(t *testing.T) {
	t.Parallel()
	keygen := docBashBlock(t, "docs/deployment/modes/clustered.md", "signing-key generate")
	extract := docBashBlock(t, "docs/deployment/modes/clustered.md", "awk '/^public:/")

	// A pre-existing unsigned standalone store in the operator's home.
	home := t.TempDir()
	unsigned := startServerArgs(t, []string{"HOME=" + home, "PODIUM_SIGN=none"},
		"serve", "--standalone", "--layer-path", orgLocalReg(t))
	stopProc(unsigned.cmd)
	before := snapshotTree(t, home)

	// The page's blocks run in one shell and print four lines: generate's key
	// set and key_id lines, the extracted key, and the scratch directory
	// mktemp chose, which BSD mktemp places outside TMPDIR.
	binDir := filepath.Dir(cmdharness.Bin(t, "podium"))
	res := runDocBlock(t, []string{
		"HOME=" + home,
		"PATH=" + binDir + string(os.PathListSeparator) + os.Getenv("PATH"),
	}, keygen+extract+`printf '%s\n' "$KEY_DIR"`+"\n")
	lines := strings.Split(strings.TrimSpace(res.Stdout), "\n")
	if res.Exit != 0 || len(lines) != 4 {
		t.Fatalf("documented key generation exit=%d\nstdout=%s\nstderr=%s", res.Exit, res.Stdout, res.Stderr)
	}
	keyDir := strings.TrimSpace(lines[3])
	t.Cleanup(func() { _ = os.RemoveAll(keyDir) })
	if after := snapshotTree(t, home); after != before {
		t.Errorf("the key-generation start changed the operator's home:\nbefore:\n%s\nafter:\n%s", before, after)
	}

	keyFile := filepath.Join(keyDir, "registry-signing.key")
	info, err := os.Stat(keyFile)
	if err != nil {
		t.Fatalf("stat key file: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("key file mode = %v, want 0600", info.Mode().Perm())
	}
	kf, err := sign.ReadKeyFile(keyFile)
	if err != nil {
		t.Fatalf("ReadKeyFile: %v", err)
	}
	pub := kf.Public
	if kf.Private == nil || !pub.Equal(kf.Private.Public()) {
		t.Fatal("the key file's public and private lines are not one keypair")
	}
	verifyKey := strings.TrimSpace(lines[2])
	if got, err := sign.PublicKeyFromBase64(verifyKey); err != nil || !got.Equal(pub) {
		t.Fatalf("extraction output %q is not the key file's public key (err=%v)", verifyKey, err)
	}
	if keySet := strings.TrimSpace(lines[0]); keySet != verifyKey {
		t.Errorf("generate printed key set %q, want the extracted key %q", keySet, verifyKey)
	}
	if idLine := strings.TrimSpace(lines[1]); !strings.HasPrefix(idLine, "key_id=") || !strings.HasSuffix(idLine, "role=signing") {
		t.Errorf("generate's second line = %q, want key_id=<hex> role=signing", idLine)
	}

	// The chart mounts the Secret read-only; the registry reads the key and
	// writes nothing beside it.
	mount := t.TempDir()
	mounted := filepath.Join(mount, "registry-signing.key")
	if err := os.WriteFile(mounted, []byte(readFile(t, keyFile)), 0o600); err != nil {
		t.Fatalf("stage mounted key: %v", err)
	}
	if err := os.Chmod(mount, 0o500); err != nil {
		t.Fatalf("make mount read-only: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(mount, 0o700) })
	srv := startServerArgs(t, []string{"HOME=" + t.TempDir(), "PODIUM_SIGN_KEY_PATH=" + mounted},
		"serve", "--standalone", "--layer-path", orgLocalReg(t))

	var served struct {
		DeliverySignature string `json:"delivery_signature"`
	}
	getJSON(t, srv.BaseURL+"/v1/load_artifact?id=hello", &served)
	if served.DeliverySignature == "" {
		t.Fatalf("registry on the mounted key served no delivery signature\nlog:\n%s", srv.log())
	}
	load := mcpExec(t, []string{
		"PODIUM_REGISTRY=" + srv.BaseURL,
		"PODIUM_CACHE_DIR=" + t.TempDir(),
		"PODIUM_SIGNATURE_VERIFY_KEY=" + verifyKey,
	}, toolCall(1, "load_artifact", map[string]any{"id": "hello"}))
	if errStr, _ := rpcResult(t, load.Stdout, 1)["error"].(string); errStr != "" {
		t.Fatalf("bridge with the extracted key refused the load: %s\nstderr=%s", errStr, load.Stderr)
	}
}
