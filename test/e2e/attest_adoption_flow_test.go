package e2e

// End-to-end tests for docs/signing-and-attestation/tutorial.md (D-attest-tutorial).
// The tutorial adopts author attestation on one layer: `podium attest
// init`, a registration under warn with the github-actions preset, the
// attestation record that `podium layer show` prints, the switch to
// require, the outcome that `podium artifact show` prints, and a consumer
// policy named in ~/.podium/sync.yaml that `podium verify` applies. The
// GitHub API requests go to the podiumtest stub. The signed layer is a
// local layer that the Sigstore harness signs under the tutorial's signer,
// with the harness standing in for the public-good instance, because a
// hermetic test cannot run the GitHub workflow or reach github.com.

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	sh "github.com/lennylabs/podium/internal/testharness/sigstoreharness"
	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/registry/filesystem"
)

// tutorialBlock returns the body of the first fenced block of the given
// language that follows the tutorial heading that begins with heading.
func tutorialBlock(t *testing.T, heading, lang string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(repoRoot(t), "docs", "signing-and-attestation", "tutorial.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, after, ok := strings.Cut(string(b), "\n"+heading)
	if !ok {
		t.Fatalf("the tutorial has no heading %q", heading)
	}
	_, block, ok := strings.Cut(after, "```"+lang+"\n")
	if !ok {
		t.Fatalf("the section %q has no %s block", heading, lang)
	}
	block, _, _ = strings.Cut(block, "```\n")
	return block
}

// Spec: §7.3.5 (Writing the signing workflow), §7.3.1 (Trust preset),
// §4.7.11 (Layer trust policy) — the tutorial's steps 1, 3, and 5: `podium
// attest init --root skills` prints the output the tutorial shows, the
// preset registration under --trust warn prints the resolved policy the
// tutorial shows and stores mode warn, and `podium layer update --trust
// require` changes the mode and keeps the requirement.
func TestAttestTutorial_InitRegisterAndRequire(t *testing.T) {
	t.Parallel()
	api := newE2EGitHub(t, map[string]string{"/repos/acme/finance-skills": e2eRecord("acme/finance-skills", "main", "public")})

	dir := e2eRepo(t, "https://github.com/acme/finance-skills", "main")
	res := runPodium(t, dir, []string{"GH_TOKEN=", "GITHUB_TOKEN="}, "attest", "init", "--root", "skills", "--test-github-api", api.URL)
	cliWantExit(t, res, 0, "step 1: attest init")
	if res.Stdout != tutorialBlock(t, "## 1. Write the signing workflow", "text") {
		t.Errorf("step 1 output differs from the tutorial:\n%s", res.Stdout)
	}

	srv := startServer(t, "")
	env := append(brEnv(srv.BaseURL), "GH_TOKEN=", "GITHUB_TOKEN=")
	res = runPodium(t, "", env, "layer", "register", "--id", "finance", "--repo", "https://github.com/acme/finance-skills",
		"--root", "skills", "--trust-preset", "github-actions", "--trust", "warn", "--test-github-api", api.URL)
	cliWantExit(t, res, 0, "step 3: register under warn")
	cliContains(t, res.Stderr, tutorialBlock(t, "## 3. Register the layer under `warn`", "text"), "step 3: resolved policy")
	before := shownLayer(t, srv.BaseURL, "finance")
	if before["trust_mode"] != "warn" || before["ref"] != "podium/signed" {
		t.Fatalf("step 3: layer = %v", before)
	}

	res = runPodium(t, "", env, "layer", "update", "--id", "finance", "--trust", "require")
	cliWantExit(t, res, 0, "step 5: switch to require")
	after := shownLayer(t, srv.BaseURL, "finance")
	if after["trust_mode"] != "require" || mustJSON(after["trust_requirements"]) != mustJSON(before["trust_requirements"]) {
		t.Errorf("step 5: layer = %v, requirements before %v", after, before["trust_requirements"])
	}
}

// The signer of the tutorial: the workflow of acme/finance-skills on main,
// with the repository and owner identifiers the GitHub API stub serves.
const (
	tutorialIdentity = "https://github.com/acme/finance-skills/.github/workflows/podium-attest.yml@refs/heads/main"
	tutorialRepoID   = "123456"
	tutorialOwnerID  = "7890"
	tutorialRef      = "refs/heads/main"
)

// signTutorialLayer writes into dir's attestation directory one bundle that
// lists the layer subject and every package of dir, signed under a
// certificate that Fulcio would issue to the tutorial's workflow on the
// public-good instance: a Rekor entry and an SCT the harness root lists.
func signTutorialLayer(t *testing.T, h *sh.Harness, dir string) {
	t.Helper()
	content, err := filesystem.LayerContent(filesystem.Layer{ID: "finance", Path: dir})
	if err != nil {
		t.Fatal(err)
	}
	subjects := []sh.Subject{{Name: ".podium/layer", SHA256: strings.TrimPrefix(attest.LayerDigest(content), "sha256:")}}
	for _, s := range content.Subjects {
		subjects = append(subjects, sh.Subject{Name: s.Name, SHA256: strings.TrimPrefix(s.Digest, "sha256:")})
	}
	leaf := sh.GitHubActionsLeaf(tutorialIdentity, sh.Source{
		Repository: "https://github.com/acme/finance-skills",
		Ref:        tutorialRef,
		ID:         tutorialRepoID,
		Owner:      "https://github.com/acme",
		OwnerID:    tutorialOwnerID,
	})
	bundle := h.DSSEBundle(sh.Statement(t, "https://slsa.dev/provenance/v1", subjects...), sh.WithSCT(), sh.WithRekorV1Entry(), sh.WithLeaf(leaf))
	attDir := filepath.Join(dir, ".podium", "attestations")
	if err := os.MkdirAll(attDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(attDir, attest.BundleFileName(bundle)), bundle, 0o644); err != nil {
		t.Fatal(err)
	}
}

var (
	docDigest = regexp.MustCompile(`sha256:[0-9a-f]*…[0-9a-f]*`)
	docTime   = regexp.MustCompile(`[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:]+Z`)
)

// tutorialLines returns one pattern per line of a tutorial output block,
// anchored to a whole line of the output, so a tutorial line cut short does
// not match. An elided digest matches any full digest, and a time matches
// any RFC 3339 time, because those values differ from run to run; every
// other byte of the line must appear as the tutorial shows it.
func tutorialLines(block string) []*regexp.Regexp {
	var out []*regexp.Regexp
	for _, line := range strings.Split(strings.TrimRight(block, "\n"), "\n") {
		p := regexp.QuoteMeta(strings.TrimSpace(line))
		p = docDigest.ReplaceAllString(p, `sha256:[0-9a-f]{64}`)
		p = docTime.ReplaceAllString(p, `[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:.]+Z`)
		out = append(out, regexp.MustCompile(`(?m)^\s*`+p+`\s*$`))
	}
	return out
}

// matchTutorialBlock fails t unless every line of the tutorial's output
// block under heading appears in out.
func matchTutorialBlock(t *testing.T, heading, out string) {
	t.Helper()
	for _, re := range tutorialLines(tutorialBlock(t, heading, "text")) {
		if !re.MatchString(out) {
			t.Errorf("%s: no line matches %s in:\n%s", heading, re, out)
		}
	}
}

// Spec: §4.7.11 (Attestation record, Attestation outcome, Consumer trust
// policy), §7.6.1, §4.7.9 — the tutorial's steps 4 to 8 on a layer signed
// under the tutorial's signer on the public-good instance: a reingest under
// warn writes the record that step 4 shows, the switch to require keeps
// it, `podium artifact show` prints the outcome and link that step 6
// shows, and `podium verify` under the step 7 policy file, named in
// ~/.podium/sync.yaml by the step 7 block, prints what step 8 shows. A
// policy that names another signer refuses the record.
func TestAttestTutorial_RecordOutcomeAndConsumerPolicy(t *testing.T) {
	t.Parallel()
	h := sh.New(t)
	home := t.TempDir()
	root := writeRegistry(t, map[string]string{"finance/close-books/ARTIFACT.md": agentArtifact("books")})
	signTutorialLayer(t, h, root)
	// The harness stands in for the public-good instance: its root lists
	// a transparency log and a certificate transparency log, as the
	// public-good root does, and both processes read it from the file.
	pgRoot := writeE2EFile(t, home, "public-good.json", h.TrustedRootJSON(sh.WithCTLogKey()))
	srv := startServerArgs(t, []string{"HOME=" + home, "PODIUM_ATTESTATION_TRUSTED_ROOT_FILE=" + pgRoot, "PODIUM_INGEST_OFFLINE=true"}, "serve", "--standalone")
	env := brEnv(srv.BaseURL)
	cliWantExit(t, runPodium(t, "", env, "layer", "register", "--id", "finance", "--local", root, "--trust", "warn",
		"--trust-signer", sh.GitHubActionsIssuer+"="+tutorialIdentity, "--trust-source-repository-id", tutorialRepoID,
		"--trust-source-owner-id", tutorialOwnerID, "--trust-source-repository-ref", tutorialRef), 0, "register under warn")

	cliWantExit(t, runPodium(t, "", env, "layer", "reingest", "finance"), 0, "step 4: reingest")
	res := runPodium(t, "", env, "layer", "show", "finance")
	cliWantExit(t, res, 0, "step 4: layer show")
	matchTutorialBlock(t, "## 4. Check the result of the ingest", res.Stdout)
	cliNotContains(t, res.Stderr, "next step:", "step 4: no next step under ok")

	cliWantExit(t, runPodium(t, "", env, "layer", "update", "--id", "finance", "--trust", "require"), 0, "step 5: require")
	cliWantExit(t, runPodium(t, "", env, "layer", "reingest", "finance"), 0, "step 5: reingest under require")
	res = runPodium(t, "", env, "layer", "show", "finance")
	cliContains(t, res.Stdout, `"trust_mode": "require",`, "step 5: mode")
	cliContains(t, res.Stdout, `"attestation_status": "ok",`, "step 5: status")

	res = runPodium(t, "", env, "artifact", "show", "finance/close-books")
	cliWantExit(t, res, 0, "step 6: artifact show")
	matchTutorialBlock(t, "## 6. Check a served artifact", res.Stderr)

	// Step 7: the tutorial's policy file and sync.yaml, as written.
	policy := tutorialBlock(t, "## 7. Set a consumer policy", "json")
	if _, err := attest.ParsePolicyDocument([]byte(policy)); err != nil {
		t.Fatalf("step 7: the tutorial's policy file does not load: %v", err)
	}
	clientHome := t.TempDir()
	podiumDir := filepath.Join(clientHome, ".podium")
	if err := os.MkdirAll(podiumDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeE2EFile(t, podiumDir, "acme-policy.json", []byte(policy))
	writeE2EFile(t, podiumDir, "sync.yaml", []byte(tutorialBlock(t, "## 7. Set a consumer policy", "yaml")))

	verify := func() cliResult {
		t.Helper()
		return runPodium(t, "", []string{"HOME=" + clientHome, "USERPROFILE=" + clientHome, "PODIUM_REGISTRY=" + srv.BaseURL,
			"PODIUM_ATTESTATION_TRUSTED_ROOT_FILE=" + pgRoot,
			"PODIUM_SIGN_KEY_PATH=" + filepath.Join(home, ".podium", "standalone", "registry-signing.key")}, "verify", "finance/close-books")
	}
	res = verify()
	cliWantExit(t, res, 0, "step 8: podium verify")
	matchTutorialBlock(t, "## 8. Check with `podium verify`", res.Stdout)
	cliContains(t, res.Stderr, "verify ok", "step 8: delivery signature")

	writeE2EFile(t, podiumDir, "acme-policy.json", []byte(strings.Replace(policy, tutorialIdentity, "https://github.com/acme/other/.github/workflows/podium-attest.yml@refs/heads/main", 1)))
	res = verify()
	cliWantExit(t, res, 1, "step 8 under another signer")
	cliContains(t, res.Stdout, "attestation: refused: materialize.attestation_untrusted", "step 8 refusal")
}
