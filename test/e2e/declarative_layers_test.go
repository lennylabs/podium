package e2e

// End-to-end coverage for the §4.6 declarative `layers:` registry-config list.
// A registry.yaml that declares a local-source admin layer with a
// visibility block boots a standalone server that ingests the layer and
// exposes it through the §7.3.1 layer-management API.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	layerwebhook "github.com/lennylabs/podium/pkg/layer/webhook"
)

// Spec: §4.6 — a declared local-source layer in registry.yaml is
// ingested at startup (its artifacts are searchable) and is registered so the
// /v1/layers management surface reports it with the declared source and
// visibility.
func TestDeclarativeLayers_LocalLayerBootsAndServes(t *testing.T) {
	t.Parallel()
	home := t.TempDir()

	// The declared local layer's artifact tree.
	layerRoot := writeRegistry(t, map[string]string{
		"finance/ap/pay-invoice/ARTIFACT.md": "---\ntype: agent\nversion: 1.0.0\ndescription: pay vendor invoices\nsensitivity: low\n---\n\nbody\n",
	})

	cfgPath := filepath.Join(home, "registry.yaml")
	cfg := "" +
		"registry:\n" +
		"  layers:\n" +
		"    - id: org-defaults\n" +
		"      source:\n" +
		"        local:\n" +
		"          path: " + layerRoot + "\n" +
		"      visibility:\n" +
		"        public: true\n"
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o644); err != nil {
		t.Fatalf("write registry.yaml: %v", err)
	}

	srv := startServerArgs(t,
		[]string{"HOME=" + home, "PODIUM_CONFIG_FILE=" + cfgPath, "PODIUM_INGEST_OFFLINE=true"},
		"serve", "--standalone")

	// The declared layer's artifact is searchable out of the box.
	var search struct {
		Results []struct {
			ID string `json:"id"`
		} `json:"results"`
	}
	getJSON(t, srv.BaseURL+"/v1/search_artifacts?scope=finance", &search)
	found := false
	for _, r := range search.Results {
		if r.ID == "finance/ap/pay-invoice" {
			found = true
		}
	}
	if !found {
		t.Errorf("declared local layer artifact not searchable: %+v", search.Results)
	}

	// The layer is registered. The list answers the §7.3.1 layer object,
	// whose members are lower snake_case.
	var layers struct {
		Layers []struct {
			ID         string `json:"id"`
			SourceType string `json:"source_type"`
			Public     bool   `json:"public"`
		} `json:"layers"`
	}
	getJSON(t, srv.BaseURL+"/v1/layers", &layers)
	seen := false
	for _, l := range layers.Layers {
		if l.ID != "org-defaults" {
			continue
		}
		seen = true
		if l.SourceType != "local" {
			t.Errorf("SourceType = %q, want local", l.SourceType)
		}
		if !l.Public {
			t.Errorf("Public = false, want true (declared visibility block)")
		}
	}
	if !seen {
		t.Errorf("declared layer org-defaults missing from /v1/layers: %+v", layers.Layers)
	}
}

// declaredGitProviderConfig writes a registry.yaml declaring one git layer
// with the given source.git.git_provider value (omitted when empty) and
// returns its path.
func declaredGitProviderConfig(t *testing.T, dir, id, repoURL, provider string) string {
	t.Helper()
	var keys []string
	if provider != "" {
		keys = append(keys, "git_provider: "+provider)
	}
	return declaredGitConfig(t, dir, id, repoURL, keys...)
}

// declaredGitConfig writes a registry.yaml declaring one public git layer on
// repoURL at ref master, with each of gitKeys written as one more line of its
// source.git block, and returns its path.
func declaredGitConfig(t *testing.T, dir, id, repoURL string, gitKeys ...string) string {
	t.Helper()
	cfg := "" +
		"registry:\n" +
		"  layers:\n" +
		"    - id: " + id + "\n" +
		"      source:\n" +
		"        git:\n" +
		"          repo: " + repoURL + "\n" +
		"          ref: master\n"
	for _, key := range gitKeys {
		cfg += "          " + key + "\n"
	}
	cfg += "" +
		"      visibility:\n" +
		"        public: true\n"
	path := filepath.Join(dir, "registry.yaml")
	if err := os.WriteFile(path, []byte(cfg), 0o644); err != nil {
		t.Fatalf("write registry.yaml: %v", err)
	}
	return path
}

// layerGitProvider reads one layer's git_provider from the §7.3.1 layer
// object the list endpoint answers.
func layerGitProvider(t *testing.T, srv *serverProc, id string) string {
	t.Helper()
	var layers struct {
		Layers []struct {
			ID          string `json:"id"`
			GitProvider string `json:"git_provider"`
		} `json:"layers"`
	}
	getJSON(t, srv.BaseURL+"/v1/layers", &layers)
	for _, l := range layers.Layers {
		if l.ID == id {
			return l.GitProvider
		}
	}
	t.Fatalf("layer %q missing from /v1/layers: %+v", id, layers.Layers)
	return ""
}

// rotateWebhookSecret mints a fresh per-layer HMAC secret through the update
// endpoint and returns the advertised URL and secret. A declared layer carries
// no inbound secret until one is minted, and the boot reconcile erases a secret
// rotated before a restart, so an arm rotates after its final start.
func rotateWebhookSecret(t *testing.T, srv *serverProc, id string) (url, secret string) {
	t.Helper()
	st, body := apiDo(t, http.MethodPut, srv.BaseURL+"/v1/layers/update?id="+id,
		map[string]any{"rotate_webhook_secret": true})
	apiWantStatus(t, st, 200, "rotate webhook secret for "+id, body)
	var out struct {
		WebhookURL    string `json:"webhook_url"`
		WebhookSecret string `json:"webhook_secret"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode update response: %v\nbody: %s", err, body)
	}
	if out.WebhookURL == "" || out.WebhookSecret == "" {
		t.Fatalf("rotation returned no webhook url/secret: %s", body)
	}
	return out.WebhookURL, out.WebhookSecret
}

// deliverAs posts a webhook body signed under the named provider's scheme, in
// the header that provider sends the credential in, and returns the status and
// body without asserting either.
func deliverAs(t *testing.T, url, providerID, body, secret string) (int, string) {
	t.Helper()
	sig, err := layerwebhook.Sign(providerID, []byte(body), secret)
	if err != nil {
		t.Fatalf("sign as %s: %v", providerID, err)
	}
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatalf("build delivery: %v", err)
	}
	if providerID == "gitlab" {
		req.Header.Set("X-Gitlab-Token", sig)
	} else {
		req.Header.Set("X-Hub-Signature-256", sig)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	out := new(bytes.Buffer)
	_, _ = out.ReadFrom(resp.Body)
	return resp.StatusCode, out.String()
}

// Spec: §7.3.1 — a declared layer's source.git.git_provider survives the boot
// reconcile, and the re-seeded value selects the signature scheme the inbound
// delivery is verified under: a GitLab-signed delivery ingests and a
// GitHub-signed one is refused with 401 ingest.webhook_invalid.
func TestDeclarativeLayers_DeclaredGitProviderSurvivesRestart(t *testing.T) {
	t.Parallel()
	repo := newGitJourneyRepo(t)
	repo.commitAgentArtifact(t, "finance/ap/pay-invoice", "1.0.0",
		"pay vendor invoices from the declared git layer", "seed")

	home := t.TempDir()
	cfgPath := declaredGitProviderConfig(t, home, "team-finance", repo.url(), "gitlab")
	env := []string{
		"HOME=" + home,
		"PODIUM_CONFIG_FILE=" + cfgPath,
		"PODIUM_SQLITE_PATH=" + filepath.Join(home, "podium.db"),
		"PODIUM_SIGN=none",
	}

	srv := startServerArgs(t, env, "serve", "--standalone")
	if got := layerGitProvider(t, srv, "team-finance"); got != "gitlab" {
		t.Fatalf("git_provider at first boot = %q, want gitlab", got)
	}
	stopProc(srv.cmd)

	// The second boot re-seeds the declared entry against the same store.
	srv2 := startServerArgs(t, env, "serve", "--standalone")
	if got := layerGitProvider(t, srv2, "team-finance"); got != "gitlab" {
		t.Fatalf("git_provider after restart = %q, want gitlab", got)
	}

	url, secret := rotateWebhookSecret(t, srv2, "team-finance")
	payload := `{"ref":"refs/heads/master"}`
	if st, body := deliverAs(t, url, "gitlab", payload, secret); st != 200 {
		t.Errorf("GitLab-signed delivery: HTTP %d, want 200\nbody: %s\nserver log:\n%s", st, body, srv2.log())
	}
	st, body := deliverAs(t, url, "github", payload, secret)
	if st != 401 {
		t.Errorf("GitHub-signed delivery to a gitlab layer: HTTP %d, want 401\nbody: %s", st, body)
	}
	if !strings.Contains(body, "ingest.webhook_invalid") {
		t.Errorf("refusal body missing ingest.webhook_invalid: %s", body)
	}
}

// declaredCredentialEnv is the server environment the declared-credential
// tests start the binary with. The layer is never cloned, because the tests
// read what the registry reports and logs rather than what a clone sends.
func declaredCredentialEnv(home, cfgPath string, extra ...string) []string {
	return append([]string{
		"HOME=" + home,
		"PODIUM_CONFIG_FILE=" + cfgPath,
		"PODIUM_SQLITE_PATH=" + filepath.Join(home, "podium.db"),
		"PODIUM_SIGN=none",
		"PODIUM_INGEST_OFFLINE=true",
	}, extra...)
}

// declaredCredentialLayer reads the list endpoint and the server log of srv,
// fails the test when either carries one of parts or when the log lacks the
// seed line of id, and returns the layer object of id as the list reports it.
func declaredCredentialLayer(t *testing.T, srv *serverProc, id string, parts ...string) declaredLayerObject {
	t.Helper()
	st, body := getRaw(t, srv.BaseURL+"/v1/layers")
	if st != 200 {
		t.Fatalf("GET /v1/layers = HTTP %d, want 200\nbody: %s", st, body)
	}
	// The seed line is written before the server answers, so its presence
	// shows the absence checks below read a log that covers the boot.
	serverLog := srv.log()
	seeded := "seeded declared git layer " + id + " (repo=https://git.acme.com/acme/finance.git"
	if !strings.Contains(serverLog, seeded) {
		t.Errorf("server log missing %q:\n%s", seeded, serverLog)
	}
	for _, part := range parts {
		if strings.Contains(string(body), part) {
			t.Errorf("list response carries the credential part %q: %s", part, body)
		}
		if strings.Contains(serverLog, part) {
			t.Errorf("server log carries the credential part %q:\n%s", part, serverLog)
		}
	}
	var layers struct {
		Layers []declaredLayerObject `json:"layers"`
	}
	if err := json.Unmarshal(body, &layers); err != nil {
		t.Fatalf("decode list response: %v\nbody: %s", err, body)
	}
	for _, l := range layers.Layers {
		if l.ID == id {
			return l
		}
	}
	t.Fatalf("layer %s missing from /v1/layers: %s", id, body)
	return declaredLayerObject{}
}

// declaredLayerObject is the part of the §7.3.1 layer object the
// declared-credential tests read. RepoCredential is nil when the object omits
// the member.
type declaredLayerObject struct {
	ID             string `json:"id"`
	Repo           string `json:"repo"`
	RepoCredential *bool  `json:"repo_credential"`
}

// urlUserinfoLogLine is the start log line for a declaration that carries a
// credential in the userinfo of source.git.repo rather than in the keys.
const urlUserinfoLogLine = "declared git layer team-finance carries URL userinfo in source.git.repo"

// Spec: §7.3.1 (Declared repository credentials) — a declared git layer whose
// repo carries a credential in its URL userinfo and that sets neither
// credential key is seeded with the full value, the list endpoint of the
// running binary reports the repo with the userinfo removed and the stored
// credential through repo_credential, and the server log names the seeded
// layer, tells the operator to move the credential to the keys, and carries
// neither credential part.
func TestDeclarativeLayers_RepoCredentialNotReported(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	cfgPath := declaredGitProviderConfig(t, home, "team-finance",
		"https://alice-user:s3cr3tpw@git.acme.com/acme/finance.git", "")
	srv := startServerArgs(t, declaredCredentialEnv(home, cfgPath), "serve", "--standalone")

	l := declaredCredentialLayer(t, srv, "team-finance", "alice-user", "s3cr3tpw")
	if !strings.Contains(srv.log(), urlUserinfoLogLine) {
		t.Errorf("server log missing %q:\n%s", urlUserinfoLogLine, srv.log())
	}
	if want := "https://git.acme.com/acme/finance.git"; l.Repo != want {
		t.Errorf("repo = %q, want %q", l.Repo, want)
	}
	if l.RepoCredential == nil || !*l.RepoCredential {
		t.Errorf("repo_credential = %v, want true", l.RepoCredential)
	}
}

// Spec: §7.3.1 (Declared repository credentials) — a declared git layer that
// names its credential in source.git.username and source.git.token, the token
// interpolated from the server environment, is seeded with the credential
// joined into its repo. The list endpoint reports the repo without userinfo and
// the stored credential through repo_credential, and the server log carries
// neither credential part and no line about URL userinfo.
func TestDeclarativeLayers_RepoCredentialKeys(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	cfgPath := declaredGitConfig(t, home, "team-finance", "https://git.acme.com/acme/finance.git",
		"username: alice-user", "token: '${PODIUM_E2E_GIT_TOKEN}'")
	srv := startServerArgs(t, declaredCredentialEnv(home, cfgPath, "PODIUM_E2E_GIT_TOKEN=s3cr3tpw"),
		"serve", "--standalone")

	l := declaredCredentialLayer(t, srv, "team-finance", "alice-user", "s3cr3tpw")
	if strings.Contains(srv.log(), "carries URL userinfo") {
		t.Errorf("server log carries the URL userinfo line for a declaration that uses the keys:\n%s", srv.log())
	}
	if want := "https://git.acme.com/acme/finance.git"; l.Repo != want {
		t.Errorf("repo = %q, want %q", l.Repo, want)
	}
	if l.RepoCredential == nil || !*l.RepoCredential {
		t.Errorf("repo_credential = %v, want true", l.RepoCredential)
	}
}

// Spec: §13.12, §7.3.1 (Declared repository credentials) — interpolation runs
// inside the parsed value, so a declared token whose variable holds YAML
// syntax is stored exactly, in the quoted and the unquoted form: the registry
// starts, a reingest sends the remote the variable's value as the password,
// and no output carries it.
func TestDeclarativeLayers_InterpolatedTokenKeepsYAMLSyntax(t *testing.T) {
	t.Parallel()
	const (
		user  = "alice-user"
		token = `ab'c #d &e *f: g"h`
	)
	for _, form := range []string{"token: '${PODIUM_E2E_GIT_TOKEN}'", "token: ${PODIUM_E2E_GIT_TOKEN}"} {
		t.Run(form, func(t *testing.T) {
			t.Parallel()
			remote := newFailingGitRemote(t)
			home := t.TempDir()
			cfgPath := declaredGitConfig(t, home, "private", remote.URL+"/acme/private.git", "username: "+user, form)
			srv := startServerArgs(t, declaredCredentialEnv(home, cfgPath, "PODIUM_E2E_GIT_TOKEN="+token),
				"serve", "--standalone")
			reingest := runPodium(t, "", nil, "layer", "reingest", "--registry", srv.BaseURL, "private")
			sent := remote.recorded()
			if len(sent) == 0 {
				t.Fatalf("the remote recorded no basic-auth request\nreingest stderr: %s\nserver log:\n%s", reingest.Stderr, srv.log())
			}
			for i, pair := range sent {
				if pair.user != user || pair.password != token {
					t.Errorf("remote request %d carried a credential other than the declared one (user %q, password of %d bytes)",
						i, pair.user, len(pair.password))
				}
			}
			for what, text := range map[string]string{"server log": srv.log(), "reingest output": reingest.Stdout + reingest.Stderr} {
				if strings.Contains(text, token) {
					t.Errorf("%s carries the token", what)
				}
			}
		})
	}
}

// Spec: §7.3.1 (Declared repository credentials) — a declaration that sets a
// credential key aborts startup when source.git.repo carries userinfo of its
// own and when source.git.token is empty, which an unset ${ENV_VAR} yields.
// The error names the layer and the key and carries no credential value.
func TestDeclarativeLayers_RepoCredentialRefusesStart(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		repo    string
		keys    []string
		env     []string
		want    string
		secrets []string
	}{
		{
			name:    "userinfo beside the token key",
			repo:    "https://alice-user:s3cr3tpw@git.acme.com/acme/finance.git",
			keys:    []string{"token: '${PODIUM_E2E_GIT_TOKEN}'"},
			env:     []string{"PODIUM_E2E_GIT_TOKEN=tok-e2e-fixture"},
			want:    "remove the userinfo from source.git.repo",
			secrets: []string{"alice-user", "s3cr3tpw", "tok-e2e-fixture"},
		},
		{
			name:    "token from an empty default",
			repo:    "https://git.acme.com/acme/finance.git",
			keys:    []string{"username: alice-user", "token: '${PODIUM_E2E_UNSET_TOKEN:-}'"},
			want:    "source.git.token",
			secrets: []string{"alice-user"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			cfgPath := declaredGitConfig(t, home, "team-finance", tc.repo, tc.keys...)
			// The boot aborts before the listener binds, so port 0 suffices.
			res := runPodium(t, "", declaredCredentialEnv(home, cfgPath, tc.env...),
				"serve", "--standalone", "--bind", "127.0.0.1:0")
			if res.Exit == 0 {
				t.Fatalf("expected a non-zero exit (refuse to start)\nstdout:\n%s\nstderr:\n%s", res.Stdout, res.Stderr)
			}
			out := res.Stdout + res.Stderr
			for _, want := range []string{"team-finance", tc.want} {
				if !strings.Contains(out, want) {
					t.Errorf("startup error does not carry %q:\n%s", want, out)
				}
			}
			for _, secret := range tc.secrets {
				if strings.Contains(out, secret) {
					t.Errorf("startup output carries the credential fixture %q:\n%s", secret, out)
				}
			}
		})
	}
}

// Spec: §7.3.1 (Declared layers) — the declaration is the setter for a
// declared layer's git provider: an update over HTTP that would change it is
// refused with registry.invalid_argument and changes nothing, and each start
// seeds the declared value, where a declared entry that omits the key seeds
// the empty string that resolves to github.
func TestDeclarativeLayers_HTTPGitProviderRefusedForDeclared(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		declared string
	}{
		{"declared value wins", "gitlab"},
		{"omitted key re-seeds the empty string", ""},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			cfgPath := declaredGitProviderConfig(t, home, "team-finance",
				"git@github.com:acme/finance.git", tc.declared)
			env := []string{
				"HOME=" + home,
				"PODIUM_CONFIG_FILE=" + cfgPath,
				"PODIUM_SQLITE_PATH=" + filepath.Join(home, "podium.db"),
				"PODIUM_SIGN=none",
				"PODIUM_INGEST_OFFLINE=true",
			}

			srv := startServerArgs(t, env, "serve", "--standalone")
			if got := layerGitProvider(t, srv, "team-finance"); got != tc.declared {
				t.Fatalf("git_provider at first boot = %q, want %q", got, tc.declared)
			}
			st, body := apiDo(t, http.MethodPut, srv.BaseURL+"/v1/layers/update?id=team-finance",
				map[string]any{"git_provider": "bitbucket"})
			apiWantStatus(t, st, 400, "set git_provider over HTTP", body)
			if !strings.Contains(string(body), "registry.invalid_argument") || !strings.Contains(string(body), "git_provider") {
				t.Errorf("the refusal does not name registry.invalid_argument and git_provider: %s", body)
			}
			if got := layerGitProvider(t, srv, "team-finance"); got != tc.declared {
				t.Fatalf("git_provider after the refused update = %q, want the declared %q", got, tc.declared)
			}
			stopProc(srv.cmd)

			srv2 := startServerArgs(t, env, "serve", "--standalone")
			if got := layerGitProvider(t, srv2, "team-finance"); got != tc.declared {
				t.Errorf("git_provider after restart = %q, want the declared %q", got, tc.declared)
			}
		})
	}
}

// Spec: §7.3.1 — a declared git_provider the registry has not registered
// aborts startup, with an error naming the layer and the value, before any
// listener binds.
func TestDeclarativeLayers_UnknownGitProviderRefusesStart(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	cfgPath := declaredGitProviderConfig(t, home, "team-finance",
		"git@example.com:acme/finance.git", "acme-forge-that-is-not-registered")
	// The boot aborts before the listener binds, so port 0 suffices.
	res := runPodium(t, "", []string{
		"HOME=" + home,
		"PODIUM_CONFIG_FILE=" + cfgPath,
	}, "serve", "--standalone", "--bind", "127.0.0.1:0")
	if res.Exit == 0 {
		t.Fatalf("expected a non-zero exit (refuse to start)\nstdout:\n%s\nstderr:\n%s", res.Stdout, res.Stderr)
	}
	out := res.Stdout + res.Stderr
	for _, want := range []string{"team-finance", "acme-forge-that-is-not-registered"} {
		if !strings.Contains(out, want) {
			t.Errorf("startup error does not name %q:\n%s", want, out)
		}
	}
}

// Spec: §7.3.1 (Declared layers) — the declaration is the setter for a
// declared layer's visibility and its registration, so an update that would
// change the visibility or the local path, a registration under the ID with
// another visibility, and an unregister are refused with
// registry.invalid_argument and leave the layer as declared, while a
// restatement is admitted. A layer removed from the declaration stays
// registered with its stored record across the next start, which logs a
// warning naming it, and an unregister then removes it and ends the warning.
func TestDeclarativeLayers_VisibilityAndUnregisterRefused(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	layerRoot := writeRegistry(t, map[string]string{
		"finance/ap/pay-invoice/ARTIFACT.md": "---\ntype: agent\nversion: 1.0.0\ndescription: pay vendor invoices\nsensitivity: low\n---\n\nbody\n",
	})
	cfgPath := filepath.Join(home, "registry.yaml")
	declared := "" +
		"registry:\n" +
		"  layers:\n" +
		"    - id: org-defaults\n" +
		"      source:\n" +
		"        local:\n" +
		"          path: " + layerRoot + "\n" +
		"      visibility:\n" +
		"        public: true\n"
	if err := os.WriteFile(cfgPath, []byte(declared), 0o644); err != nil {
		t.Fatalf("write registry.yaml: %v", err)
	}
	env := []string{
		"HOME=" + home,
		"PODIUM_CONFIG_FILE=" + cfgPath,
		"PODIUM_SQLITE_PATH=" + filepath.Join(home, "podium.db"),
		"PODIUM_SIGN=none",
		"PODIUM_INGEST_OFFLINE=true",
	}
	srv := startServerArgs(t, env, "serve", "--standalone")
	var got []string
	call := func(what, method, u string, body any) {
		st, resp := apiDo(t, method, srv.BaseURL+u, body)
		var env struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(resp, &env)
		got = append(got, fmt.Sprintf("%s=%d %s yaml=%v", what, st, env.Code, strings.Contains(env.Message, "registry.yaml")))
	}
	call("narrow", http.MethodPut, "/v1/layers/update?id=org-defaults", map[string]any{"public": false})
	call("restate", http.MethodPut, "/v1/layers/update?id=org-defaults", map[string]any{"public": true})
	call("local_path", http.MethodPut, "/v1/layers/update?id=org-defaults", map[string]any{"local_path": t.TempDir()})
	call("register", http.MethodPost, "/v1/layers", map[string]any{
		"id": "org-defaults", "source_type": "local", "local_path": layerRoot, "groups": []string{"finance"},
	})
	call("unregister", http.MethodDelete, "/v1/layers?id=org-defaults", nil)
	got = append(got, fmt.Sprintf("public=%v local_path-kept=%v", layerIsPublic(t, srv, "org-defaults"), layerLocalPath(t, srv, "org-defaults") == layerRoot))
	stopProc(srv.cmd)

	// The declaration no longer names the layer.
	if err := os.WriteFile(cfgPath, []byte("registry:\n  layers: []\n"), 0o644); err != nil {
		t.Fatalf("write registry.yaml: %v", err)
	}
	srv = startServerArgs(t, env, "serve", "--standalone")
	const warning = "layer org-defaults was declared in registry.yaml and no longer is"
	got = append(got, fmt.Sprintf("undeclared-public=%v warned=%v", layerIsPublic(t, srv, "org-defaults"), strings.Contains(srv.log(), warning)))
	call("undeclared-unregister", http.MethodDelete, "/v1/layers?id=org-defaults", nil)
	stopProc(srv.cmd)
	srv = startServerArgs(t, env, "serve", "--standalone")
	got = append(got, fmt.Sprintf("after-unregister warned=%v", strings.Contains(srv.log(), warning)))
	want := strings.Join([]string{
		"narrow=400 registry.invalid_argument yaml=true",
		"restate=200  yaml=false",
		"local_path=400 registry.invalid_argument yaml=true",
		"register=400 registry.invalid_argument yaml=true",
		"unregister=400 registry.invalid_argument yaml=true",
		"public=true local_path-kept=true",
		"undeclared-public=true warned=true",
		"undeclared-unregister=200  yaml=false",
		"after-unregister warned=false",
	}, "\n")
	if s := strings.Join(got, "\n"); s != want {
		t.Errorf("writes on a declared layer:\n%s\nwant:\n%s", s, want)
	}
}

// layerLocalPath reads one layer's local_path from the layer list.
func layerLocalPath(t *testing.T, srv *serverProc, id string) string {
	t.Helper()
	var layers struct {
		Layers []struct {
			ID        string `json:"id"`
			LocalPath string `json:"local_path"`
		} `json:"layers"`
	}
	getJSON(t, srv.BaseURL+"/v1/layers", &layers)
	for _, l := range layers.Layers {
		if l.ID == id {
			return l.LocalPath
		}
	}
	t.Fatalf("layer %q missing from /v1/layers: %+v", id, layers.Layers)
	return ""
}

// layerIsPublic reads one layer's public axis from the §7.3.1 layer object
// the list endpoint answers.
func layerIsPublic(t *testing.T, srv *serverProc, id string) bool {
	t.Helper()
	var layers struct {
		Layers []struct {
			ID     string `json:"id"`
			Public bool   `json:"public"`
		} `json:"layers"`
	}
	getJSON(t, srv.BaseURL+"/v1/layers", &layers)
	for _, l := range layers.Layers {
		if l.ID == id {
			return l.Public
		}
	}
	t.Fatalf("layer %q missing from /v1/layers: %+v", id, layers.Layers)
	return false
}

// Spec: §7.3.1 (The layer object, Declared layers), §4.7.11 (Startup
// ingest) — the startup ingest of a declared local layer is a completed
// cycle, so the layer object carries last_ingested_at after the first start.
// A restart writes only the declared fields and keeps the record, and a
// restart whose startup ingest the tenant trust floor refuses keeps the
// record of the last completed cycle while the attestation record reports
// ingest.attestation_policy_invalid.
func TestDeclarativeLayers_StartupIngestRecordSurvivesRestart(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	cfgPath := writeTrustRegistryYAML(t, home, "      trust_mode: none\n")
	env := []string{
		"HOME=" + home,
		"PODIUM_CONFIG_FILE=" + cfgPath,
		"PODIUM_SQLITE_PATH=" + filepath.Join(home, "podium.db"),
		"PODIUM_SIGN=none",
		"PODIUM_INGEST_OFFLINE=true",
	}
	ingested := func(srv *serverProc) (string, any) {
		obj := shownLayer(t, srv.BaseURL, "finance")
		at, _ := obj["last_ingested_at"].(string)
		return at, obj["attestation_status"]
	}
	srv := startServerArgs(t, env, "serve", "--standalone")
	first, _ := ingested(srv)
	stopProc(srv.cmd)
	srv = startServerArgs(t, env, "serve", "--standalone")
	second, _ := ingested(srv)
	stopProc(srv.cmd)
	floor := writeE2EFile(t, t.TempDir(), "floor.json", []byte(`{"mode":"warn"}`))
	srv = startServerArgs(t, append(env, "PODIUM_LAYER_TRUST_FLOOR_FILE="+floor), "serve", "--standalone")
	third, status := ingested(srv)
	got := fmt.Sprintf("first=%v second=%v third-kept=%v status=%v", first != "", second != "", third != "" && third == second, status)
	if want := "first=true second=true third-kept=true status=ingest.attestation_policy_invalid"; got != want {
		t.Errorf("last_ingested_at across starts (%q, %q, %q):\n%s\nwant:\n%s", first, second, third, got, want)
	}
}
