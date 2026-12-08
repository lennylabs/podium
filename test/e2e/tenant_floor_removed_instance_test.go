package e2e

// End-to-end coverage for a §4.7.11 tenant trust floor that names a Sigstore
// instance the operator later removes from sigstore.instances, on a
// multi-tenant registry through the compiled binary. The floor source, the
// start re-evaluation, and the bootstrap floor read are wired in serverboot,
// which runs only inside the spawned process.

import (
	"net/http"
	"strings"
	"testing"

	sh "github.com/lennylabs/podium/internal/testharness/sigstoreharness"
	"github.com/lennylabs/podium/pkg/registry/core"
)

// rmiFixture is a multi-tenant registry home whose registry.yaml configures
// the github instance, with carol the admin of the default tenant and olivia
// the operator.
type rmiFixture struct {
	home, cfgPath, secret string
}

// newRMIFixture writes the registry home and its registry.yaml.
func newRMIFixture(t *testing.T) *rmiFixture {
	t.Helper()
	h := sh.New(t)
	home := t.TempDir()
	rootFile := writeE2EFile(t, home, "github.json", h.TrustedRootJSON(sh.GitHubStyleRoot()...))
	cfgPath := writeE2EFile(t, home, "registry.yaml", []byte("registry:\n  sigstore:\n    instances:\n      - name: github\n        trusted_root: "+rootFile+"\n"))
	return &rmiFixture{home: home, cfgPath: cfgPath, secret: "rmi-proxy-" + randHex(8)}
}

// env is the environment of a start, with the github instance configured
// when withInstance is set and no registry.yaml otherwise.
func (f *rmiFixture) env(withInstance bool) []string {
	env := []string{
		"HOME=" + f.home,
		"PODIUM_INGEST_OFFLINE=true",
		"PODIUM_IDENTITY_PROVIDER=trusted-headers",
		"PODIUM_MULTI_TENANT=true",
		"PODIUM_PUBLIC_MODE=",
		"PODIUM_TRUSTED_PROXY_SECRET=" + f.secret,
		"PODIUM_BOOTSTRAP_ADMINS=carol@acme.com",
		"PODIUM_OPERATOR_ADMINS=olivia@acme.com",
	}
	if withInstance {
		env = append(env, "PODIUM_CONFIG_FILE="+f.cfgPath)
	}
	return env
}

// as returns the trusted headers of sub in the default organization.
func (f *rmiFixture) as(sub string) http.Header {
	return http.Header{"X-Podium-Proxy-Secret": {f.secret}, "X-Podium-User-Sub": {sub}, "X-Podium-User-Org": {"default"}}
}

// setFloor sets the floor of the default tenant as the operator.
func (f *rmiFixture) setFloor(t *testing.T, srv *serverProc, floor map[string]any) {
	t.Helper()
	st, body := apiDoAs(t, http.MethodPatch, srv.BaseURL+"/v1/admin/tenants/"+core.OrgIDForName("default"), f.as("olivia@acme.com"), floor)
	apiWantStatus(t, st, http.StatusOK, "set the floor", body)
}

// githubFloor is a floor whose one signer entry names the github instance.
func githubFloor() map[string]any {
	return map[string]any{"trust_floor_mode": "warn", "trust_floor_signers": []map[string]any{{
		"issuer": sh.DefaultIssuer, "instance": "github", "source_repository_owner": "https://github.com/acme"}}}
}

// startFails runs a start that must exit before it serves and returns its
// combined output.
func (f *rmiFixture) startFails(t *testing.T, env []string, args ...string) string {
	t.Helper()
	res := runPodium(t, "", env, append([]string{"serve", "--standalone", "--bind", "127.0.0.1:0"}, args...)...)
	out := res.Stdout + res.Stderr
	if res.Exit == 0 {
		t.Fatalf("the start exited 0, want a refusal:\n%s", out)
	}
	return out
}

// Spec: §4.7.11 (Tenant trust floor, Re-evaluation) — a tenant floor that
// names an instance the operator then removes from sigstore.instances is a
// floor the registry cannot read. The start re-evaluates every stored
// layer of every tenant, so a tenant that holds such a floor and a stored
// layer, here one under trust_mode none, stops the start with an error
// that names the tenant and the rule. Adding the instance back starts the
// registry, a floor update repairs the floor, and the registry then starts
// without the instance.
func TestTenantFloor_RemovedInstanceStopsTheStart(t *testing.T) {
	t.Parallel()
	f := newRMIFixture(t)
	srv := startServerArgs(t, f.env(true), "serve", "--standalone")
	scratch := writeRegistry(t, map[string]string{"x/ARTIFACT.md": agentArtifact("x")})
	st, body := apiDoAs(t, http.MethodPost, srv.BaseURL+"/v1/layers", f.as("carol@acme.com"),
		map[string]any{"id": "team", "source_type": "local", "local_path": scratch, "trust_mode": "none"})
	apiWantStatus(t, st, http.StatusCreated, "register team", body)
	f.setFloor(t, srv, githubFloor())
	stopProc(srv.cmd)

	out := f.startFails(t, f.env(false))
	for _, want := range []string{
		"re-evaluate the stored layers of tenant ",
		"read the trust floor of tenant ",
		`cannot be read: signers[0] names the Sigstore instance "github", which this registry does not configure`,
	} {
		cliContains(t, out, want, "start without the instance")
	}

	srv = startServerArgs(t, f.env(true), "serve", "--standalone")
	f.setFloor(t, srv, map[string]any{"trust_floor_mode": "warn", "trust_floor_signers": []map[string]any{{"issuer": sh.DefaultIssuer}}})
	stopProc(srv.cmd)
	startServerArgs(t, f.env(false), "serve", "--standalone")
}

// Spec: §4.7.11 (Tenant trust floor, Trust of bootstrap layers) — the
// bootstrap layers of --layer-path resolve their mode under the floor of
// the default tenant, so a start with --layer-path reads that floor and
// stops when it cannot read it. A start without --layer-path seeds no
// bootstrap layer, so a default tenant that holds such a floor and no layer
// starts, and the start log names the floor it cannot read.
func TestTenantFloor_RemovedInstanceAndTheBootstrapFloorRead(t *testing.T) {
	t.Parallel()
	f := newRMIFixture(t)
	srv := startServerArgs(t, f.env(true), "serve", "--standalone")
	f.setFloor(t, srv, githubFloor())
	stopProc(srv.cmd)

	srv = startServerArgs(t, f.env(false), "serve", "--standalone")
	cliContains(t, srv.log(), "could not read the trust floor of tenant ", "start log without --layer-path")
	stopProc(srv.cmd)

	registry := writeRegistry(t, map[string]string{"x/ARTIFACT.md": agentArtifact("x")})
	out := f.startFails(t, f.env(false), "--layer-path", registry)
	cliContains(t, out, `read the trust floor of tenant `+core.OrgIDForName("default")+`: tenant trust floor of tenant `, "start with --layer-path")
	if strings.Contains(out, "re-evaluate the stored layers") {
		t.Errorf("the start with --layer-path stopped at the re-evaluation, want the bootstrap floor read:\n%s", out)
	}
}
