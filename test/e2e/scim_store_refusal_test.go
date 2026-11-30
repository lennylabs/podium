package e2e

import (
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Spec: §6.3.1, §13.12 — a set PODIUM_SCIM_STORE_PATH that the registry
// cannot read or parse refuses startup with config.scim_store_unavailable and
// names the path, whether or not PODIUM_SCIM_TOKENS mounts the receiver. The
// refusal replaces the former in-memory fallback, which discarded every
// provisioned user at the next restart without telling the operator.
// Matrix: §6.10 (config.scim_store_unavailable)
func TestSCIMStore_UnusablePathRefusesStart(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		path  func(t *testing.T) string
		extra []string
	}{
		{
			name: "unparseable file with receiver mounted",
			path: func(t *testing.T) string {
				p := filepath.Join(t.TempDir(), "scim.json")
				if err := os.WriteFile(p, []byte("{not json"), 0o600); err != nil {
					t.Fatalf("write store: %v", err)
				}
				return p
			},
			extra: []string{"PODIUM_SCIM_TOKENS=tok"},
		},
		{
			name: "existing directory with receiver unmounted",
			path: func(t *testing.T) string {
				return t.TempDir()
			},
			// An empty value overrides an inherited token, which the
			// registry reads the same as an unset variable.
			extra: []string{"PODIUM_SCIM_TOKENS="},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := tc.path(t)
			env := append([]string{"PODIUM_SCIM_STORE_PATH=" + path}, tc.extra...)
			out := gwExpectStartupFailure(t, "config.scim_store_unavailable", env...)
			if !strings.Contains(out, path) {
				t.Errorf("refusal output does not name %s:\n%s", path, out)
			}
		})
	}
}

// scimMultiTenantEnv is the environment of a multi-tenant standalone
// registry under trusted-headers, which needs no identity provider process.
func scimMultiTenantEnv(extra ...string) []string {
	return append([]string{
		"PODIUM_MULTI_TENANT=true",
		"PODIUM_IDENTITY_PROVIDER=trusted-headers",
		"PODIUM_TRUSTED_PROXY_SECRET=scim-e2e-proxy-secret",
	}, extra...)
}

// Spec: §6.3.1, §13.12 — on a multi-tenant registry each PODIUM_SCIM_TOKENS
// entry binds its token to an organization as <org>=<token>. An entry that
// binds none refuses the start with config.invalid_scim_tokens, and the
// refusal does not repeat the token. Before the fix the registry accepted a
// bare token, which then authorized reads and writes of every tenant's
// directory.
// Matrix: §6.10 (config.invalid_scim_tokens)
func TestSCIMTokens_UnboundEntryRefusesMultiTenantStart(t *testing.T) {
	t.Parallel()
	for name, tokens := range map[string]string{
		"bare token":                 "acme=acme-scim-token-0001,unbound-secret-token",
		"base64 bare token":          "dG9rZW4tc2VjcmV0LXg==",
		"short token":                "acme=secret-token",
		"token for two orgs":         "acme=shared-secret-token,globex=shared-secret-token",
		"organization without token": "acme=",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			out := gwExpectStartupFailure(t, "config.invalid_scim_tokens",
				scimMultiTenantEnv("PODIUM_SCIM_TOKENS="+tokens)...)
			if strings.Contains(out, "secret-token") || strings.Contains(out, "dG9rZW4") {
				t.Errorf("refusal output repeats a token:\n%s", out)
			}
		})
	}
}

// Spec: §4.7.1, §6.3.1, §13.12 — a multi-tenant registry resolves a SCIM
// token's organization when a request presents it: a token bound to a
// provisioned org (by name alias) acts on that org's directory, and a token
// bound to an org that names no tenant is refused with 401.
func TestSCIMTokens_MultiTenantTokenActsOnItsTenant(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{"seed/ARTIFACT.md": agentArtifact("seed")})
	srv := startServerArgs(t, scimMultiTenantEnv(
		"HOME="+t.TempDir(),
		"PODIUM_SCIM_TOKENS=default=default-scim-token-0001,acme=acme-scim-token-0001",
	), "serve", "--standalone", "--layer-path", reg)

	user := []byte(`{"userName":"alice@acme.com","active":true}`)
	st, body := oidcSCIMDo(t, http.MethodPost, srv.BaseURL+"/scim/v2/Users", "default-scim-token-0001", "application/scim+json", user)
	if st != http.StatusCreated {
		t.Fatalf("default-org token create = %d %s\nlog:\n%s", st, body, srv.log())
	}
	if st, body := oidcSCIMDo(t, http.MethodGet, srv.BaseURL+"/scim/v2/Users", "acme-scim-token-0001", "", nil); st != http.StatusUnauthorized {
		t.Errorf("token of an unprovisioned org = %d %s, want 401", st, body)
	}
	// The start warns about the organization that names no tenant, and the
	// log never carries a token.
	if log := srv.log(); !strings.Contains(log, `PODIUM_SCIM_TOKENS binds a token to organization "acme"`) || strings.Contains(log, "scim-token-0001") {
		t.Errorf("startup log does not warn about acme, or names a token:\n%s", log)
	}
	if st, body := oidcSCIMDo(t, http.MethodGet, srv.BaseURL+"/scim/v2/Users", "default-scim-token-0001", "", nil); st != http.StatusOK || !strings.Contains(string(body), "alice@acme.com") {
		t.Errorf("default-org list = %d %s, want alice", st, body)
	}
}

// Spec: §6.3.1, §13.12 — a multi-tenant start that finds a SCIM directory
// file of an earlier release moves it to <path>.unimported.<time>, imports
// nothing, and warns; `podium admin scim import --org <org> <file>` then
// imports it into a named tenant's directory in the metadata store, which the
// running registry serves at once. On a multi-tenant registry the command
// needs --all-records-into-this-tenant. A second import without --merge
// finds every record already held, prints each conflict, and fails; with
// --merge it maps the records onto the stored ones, prints each mapping, and
// adds no membership the group already holds.
func TestSCIMStore_LegacyFileMultiTenantImportCommand(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "scim.json")
	if err := os.WriteFile(path, []byte(`{"users":[{"ID":"u-1","UserName":"alice@acme.com","Active":true}],"groups":[{"ID":"g-1","DisplayName":"finance","MemberIDs":["u-1"]}]}`), 0o600); err != nil {
		t.Fatalf("write store: %v", err)
	}
	db := filepath.Join(dir, "data", "podium.db")
	reg := writeRegistry(t, map[string]string{"seed/ARTIFACT.md": agentArtifact("seed")})
	srv := startServerArgs(t, scimMultiTenantEnv(
		"HOME="+t.TempDir(),
		"PODIUM_SQLITE_PATH="+db,
		"PODIUM_SIGN=none",
		"PODIUM_SCIM_STORE_PATH="+path,
		"PODIUM_SCIM_TOKENS=default=default-scim-token-0001",
	), "serve", "--standalone", "--layer-path", reg)
	aside := setAsideFileE2E(t, path, "unimported")
	if log := srv.log(); !strings.Contains(log, aside) || !strings.Contains(log, "podium admin scim import --org") {
		t.Fatalf("start did not warn about the moved file:\n%s", log)
	}
	if st, body := oidcSCIMDo(t, http.MethodGet, srv.BaseURL+"/scim/v2/Users", "default-scim-token-0001", "", nil); st != http.StatusOK || strings.Contains(string(body), "alice") {
		t.Fatalf("users before the import = %d %s, want none", st, body)
	}

	cli := scimMultiTenantEnv("HOME="+t.TempDir(), "PODIUM_SQLITE_PATH="+db, "PODIUM_SIGN=none")
	res := runPodium(t, dir, cli, "admin", "scim", "import", "--org", "default", aside)
	if res.Exit != 1 || !strings.Contains(res.Stderr, "--all-records-into-this-tenant") {
		t.Fatalf("multi-tenant import without the confirmation: exit %d\nstdout: %s\nstderr: %s", res.Exit, res.Stdout, res.Stderr)
	}
	res = runPodium(t, dir, cli,
		"admin", "scim", "import", "--org", "default", "--all-records-into-this-tenant", aside)
	if res.Exit != 0 || !strings.Contains(res.Stdout, "into tenant default") || !strings.Contains(res.Stdout, "created 1 users and 1 groups") {
		t.Fatalf("import: exit %d\nstdout: %s\nstderr: %s", res.Exit, res.Stdout, res.Stderr)
	}
	if st, body := oidcSCIMDo(t, http.MethodGet, srv.BaseURL+"/scim/v2/Users", "default-scim-token-0001", "", nil); st != http.StatusOK || !strings.Contains(string(body), "alice@acme.com") {
		t.Fatalf("users after the import = %d %s, want alice", st, body)
	}
	res = runPodium(t, dir, cli,
		"admin", "scim", "import", "--org", "initech", "--all-records-into-this-tenant", aside)
	if res.Exit != 1 || !strings.Contains(res.Stderr, `"initech"`) {
		t.Fatalf("import into an unknown org: exit %d stderr %s", res.Exit, res.Stderr)
	}
	res = runPodium(t, dir, cli,
		"admin", "scim", "import", "--org", "default", "--all-records-into-this-tenant", aside)
	if res.Exit != 1 || !strings.Contains(res.Stderr, "user u-1") || !strings.Contains(res.Stderr, "group g-1") {
		t.Fatalf("repeat import without --merge: exit %d\nstdout: %s\nstderr: %s", res.Exit, res.Stdout, res.Stderr)
	}
	res = runPodium(t, dir, cli,
		"admin", "scim", "import", "--org", "default", "--all-records-into-this-tenant", "--merge", aside)
	if res.Exit != 0 || !strings.Contains(res.Stdout, "user u-1") || !strings.Contains(res.Stdout, "merged 1 users and 1 groups") || strings.Contains(res.Stdout, "added user") {
		t.Fatalf("repeat import with --merge: exit %d\nstdout: %s\nstderr: %s", res.Exit, res.Stdout, res.Stderr)
	}
}

// setAsideFileE2E returns the one file a start set aside for path as kind,
// whose name carries the start time.
func setAsideFileE2E(t *testing.T, path, kind string) string {
	t.Helper()
	names, err := filepath.Glob(path + "." + kind + ".*")
	if err != nil || len(names) != 1 || !regexp.MustCompile(`\.`+kind+`\.\d{8}T\d{6}Z$`).MatchString(names[0]) {
		t.Fatalf("set-aside files for %s = %v, %v; want one <path>.%s.<time>", path, names, err, kind)
	}
	return names[0]
}

// Spec: §6.3.1, §13.4 — a single-tenant start imports a SCIM directory file
// of an earlier release into the sole tenant once, renames it to
// <path>.imported.<time>, and the imported group then grants its layer.
func TestSCIMStore_LegacyFileSingleTenantImported(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "scim.json")
	if err := os.WriteFile(path, []byte(`{"users":[{"ID":"u-1","UserName":"alice@acme.com","Active":true}],"groups":[{"ID":"g-1","DisplayName":"engineering","MemberIDs":["u-1"]}]}`), 0o600); err != nil {
		t.Fatalf("write store: %v", err)
	}
	priv, pemPath := injKeyPair(t)
	srv, _ := scimvisStartServer(t, t.TempDir(), "engineering", pemPath, "PODIUM_SCIM_STORE_PATH="+path)
	setAsideFileE2E(t, path, "imported")
	if status, body := injGet(t, srv.BaseURL+"/v1/load_artifact?id=engineering/runbook", injSignJWT(t, priv, injClaims("alice@acme.com"))); status != http.StatusOK {
		t.Fatalf("alice through the imported group = %d %s\nlog:\n%s", status, body, srv.log())
	}
}
