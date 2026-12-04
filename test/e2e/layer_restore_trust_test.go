package e2e

// End-to-end tests for the mark reset that `podium layer update` carries
// with the trust policy (docs/reference/cli.md, D-cli): the reset flags
// beside the policy flags, and --restore-trust-from with a file that
// `podium layer show` wrote, through the compiled binaries.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// restoredMembers returns the trust policy members and the attested commit
// of a layer object, for a member-by-member comparison.
func restoredMembers(obj map[string]any) string {
	var out []string
	for _, name := range []string{"trust_mode", "trust_requirements", "trust_require_types", "trust_layer_root", "attested_commit"} {
		out = append(out, name+"="+mustJSON(obj[name]))
	}
	return strings.Join(out, "\n")
}

// Spec: §7.3.1 (Layer CLI), §4.7.11 (Mark reset) — `podium layer update
// --reset-attestation-mark --to-commit <sha>` records the commit and clears
// the mark beside a policy flag. The layer object that `podium layer show`
// writes, saved to a file, restores through `podium layer update
// --restore-trust-from` every trust policy member and the attested commit
// after the policy and the record changed, member by member. The command
// refuses --restore-trust-from beside a trust flag with exit 2, and the
// registry refuses --to-commit on a local layer.
func TestLayerUpdate_RestoreTrustFromShownLayer(t *testing.T) {
	t.Parallel()
	srv := startServer(t, "")
	env := brEnv(srv.BaseURL)
	commit := strings.Repeat("c", 40)
	res := runPodium(t, "", env, "layer", "register", "--id", "finance", "--repo", e2eTrustRepo, "--ref", "podium/signed",
		"--trust", "require", "--trust-signer", e2eTrustIssuer+"="+e2eTrustIdentity, "--trust-require-type", "skill")
	cliWantExit(t, res, 0, "register with a trust policy")
	res = runPodium(t, "", env, "layer", "update", "--id", "finance", "--trust", "warn", "--reset-attestation-mark", "--to-commit", strings.ToUpper(commit))
	cliWantExit(t, res, 0, "update with the reset")
	if obj := shownLayer(t, srv.BaseURL, "finance"); obj["attested_commit"] != commit || obj["attestation_mark"] != nil || obj["trust_mode"] != "warn" {
		t.Fatalf("after the reset: %v %v %v", obj["attested_commit"], obj["attestation_mark"], obj["trust_mode"])
	}

	res = runPodium(t, "", env, "layer", "show", "finance")
	cliWantExit(t, res, 0, "layer show")
	saved := writeE2EFile(t, t.TempDir(), "finance.json", []byte(res.Stdout))
	var savedObj map[string]any
	if err := json.Unmarshal([]byte(res.Stdout), &savedObj); err != nil {
		t.Fatal(err)
	}

	res = runPodium(t, "", env, "layer", "update", "--id", "finance", "--trust", "none", "--clear-trust-requirements",
		"--clear-trust-require-types", "--reset-attestation-mark")
	cliWantExit(t, res, 0, "change the policy and clear the commit")
	if restoredMembers(shownLayer(t, srv.BaseURL, "finance")) == restoredMembers(savedObj) {
		t.Fatal("the change left every member as saved")
	}

	res = runPodium(t, "", env, "layer", "update", "--id", "finance", "--restore-trust-from", saved)
	cliWantExit(t, res, 0, "restore from the saved object")
	restored := shownLayer(t, srv.BaseURL, "finance")
	if got, want := restoredMembers(restored), restoredMembers(savedObj); got != want || restored["attestation_mark"] != nil {
		t.Fatalf("restored\n%s\nsaved\n%s", got, want)
	}

	res = runPodium(t, "", env, "layer", "update", "--id", "finance", "--restore-trust-from", saved, "--trust", "warn")
	cliWantExit(t, res, 2, "--restore-trust-from beside a trust flag")
	cliContains(t, res.Stderr, "cannot be combined with --trust", "usage error")
	res = runPodium(t, "", env, "layer", "update", "--id", "finance", "--restore-trust-from", filepath.Join(t.TempDir(), "absent.json"))
	cliWantExit(t, res, 1, "an absent file")

	res = runPodium(t, "", env, "layer", "register", "--id", "notes", "--local", t.TempDir())
	cliWantExit(t, res, 0, "register a local layer")
	res = runPodium(t, "", env, "layer", "update", "--id", "notes", "--reset-attestation-mark", "--to-commit", commit)
	cliWantExit(t, res, 1, "--to-commit on a local layer")
	cliContains(t, res.Stderr, "registry.invalid_argument", "to-commit refusal")
}

// recordingRegistry is a registry stand-in that records the method and the
// path of each request it receives and answers every request with body.
func recordingRegistry(t *testing.T, body string) (*httptest.Server, func() []string) {
	t.Helper()
	// mu guards paths, which the server goroutine appends to.
	var mu sync.Mutex
	var paths []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.Method+" "+r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(ts.Close)
	return ts, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), paths...)
	}
}

// Spec: §7.3.1 (Layer CLI) — `podium layer update --restore-trust-from`
// refuses, with exit status 1 and before any request reaches the registry,
// a file that holds no layer object of the layer --id names: the output of
// `podium layer list`, the object of another layer, a requirements file,
// and an object whose attested_commit is not a lowercase full commit name.
func TestLayerUpdate_RestoreTrustFromRefusesOtherFiles(t *testing.T) {
	t.Parallel()
	ts, requests := recordingRegistry(t, `{}`)
	env := brEnv(ts.URL)
	dir := t.TempDir()
	for name, content := range map[string]string{
		"list.json":         `{"layers": [{"id": "finance", "source_type": "git", "trust_mode": "require"}]}`,
		"other.json":        `{"id": "other", "source_type": "git", "trust_mode": "require"}`,
		"requirements.json": `{"trust_requirements": [{"signers": [{"issuer": "i", "identity": "alice@acme.com"}]}]}`,
		"upper.json":        `{"id": "finance", "source_type": "git", "attested_commit": "` + strings.Repeat("A", 40) + `"}`,
	} {
		res := runPodium(t, "", env, "layer", "update", "--id", "finance", "--restore-trust-from", writeE2EFile(t, dir, name, []byte(content)))
		cliWantExit(t, res, 1, name)
	}
	if got := requests(); len(got) != 0 {
		t.Errorf("refused restores reached the registry: %v", got)
	}
}

// Spec: §7.3.1 (Removed artifacts) — `podium layer reingest` answers a
// reingest response that carries superseded: true with a line on standard
// error naming each cause of supersession, a later ingest cycle, an
// unregister, and a change of the attestation record or trust policy, and
// exits 0.
func TestLayerReingest_SupersededLineNamesEveryCause(t *testing.T) {
	t.Parallel()
	ts, _ := recordingRegistry(t, `{"accepted": 0, "layer": "finance", "lint_failures": 0, "removed": [], "superseded": true}`)
	res := runPodium(t, "", brEnv(ts.URL), "layer", "reingest", "finance")
	cliWantExit(t, res, 0, "superseded reingest")
	cliContains(t, res.Stderr, "superseded: a later ingest cycle of layer finance, an unregister of the layer, a change of its attestation record or trust policy, or a write that changed the layer and cleared the claim stopped this cycle before it finished", "supersession line")
}
