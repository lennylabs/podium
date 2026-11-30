package e2e

// End-to-end tests for docs/signing-and-attestation/tutorial.md (D-attest-tutorial).
// The tutorial adopts author attestation on one layer: `podium attest
// init`, a registration under warn with the github-actions preset, the
// attestation record that `podium layer show` prints, the switch to
// require, the outcome that `podium artifact show` prints, and a consumer
// policy named in ~/.podium/sync.yaml that `podium verify` applies. The
// GitHub API requests go to the podiumtest stub, and the signed layer is a
// local layer signed by the Sigstore harness, because a hermetic test cannot
// run the GitHub workflow or reach github.com.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sh "github.com/lennylabs/podium/internal/testharness/sigstoreharness"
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

// Spec: §4.7.11 (Attestation record, Attestation outcome, Consumer trust
// policy), §7.6.1, §4.7.9 — the tutorial's steps 4, 6, 7, and 8 on a signed
// layer: a reingest under warn records the status ok that `podium layer
// show` prints, the switch to require keeps it, `podium artifact show`
// prints the verified outcome and link, and `podium verify` under a policy
// file named in ~/.podium/sync.yaml checks the bundle on the workstation.
// A policy that names another signer refuses the record.
func TestAttestTutorial_RecordOutcomeAndConsumerPolicy(t *testing.T) {
	t.Parallel()
	h := sh.New(t)
	home := t.TempDir()
	root := writeRegistry(t, map[string]string{"finance/close-books/ARTIFACT.md": agentArtifact("books")})
	signE2ELayer(t, h, root, time.Minute)
	rootFile := writeE2EFile(t, home, "github.json", h.TrustedRootJSON(sh.GitHubStyleRoot()...))
	cfgPath := writeE2EFile(t, home, "registry.yaml", []byte("registry:\n  sigstore:\n    instances:\n      - name: github\n        trusted_root: "+rootFile+"\n"))
	srv := startServerArgs(t, []string{"HOME=" + home, "PODIUM_CONFIG_FILE=" + cfgPath, "PODIUM_INGEST_OFFLINE=true"}, "serve", "--standalone")
	env := brEnv(srv.BaseURL)
	cliWantExit(t, runPodium(t, "", env, "layer", "register", "--id", "finance", "--local", root, "--trust", "warn",
		"--trust-signer", sh.DefaultIssuer+"="+sh.DefaultSAN, "--trust-instance", "github"), 0, "register under warn")

	cliWantExit(t, runPodium(t, "", env, "layer", "reingest", "finance"), 0, "step 4: reingest")
	res := runPodium(t, "", env, "layer", "show", "finance")
	cliWantExit(t, res, 0, "step 4: layer show")
	cliContains(t, res.Stdout, `"trust_mode": "warn",`, "step 4: mode")
	cliContains(t, res.Stdout, `"attestation_status": "ok",`, "step 4: status")
	cliNotContains(t, res.Stderr, "next step:", "step 4: no next step under ok")

	cliWantExit(t, runPodium(t, "", env, "layer", "update", "--id", "finance", "--trust", "require"), 0, "step 5: require")
	cliWantExit(t, runPodium(t, "", env, "layer", "reingest", "finance"), 0, "step 5: reingest under require")
	res = runPodium(t, "", env, "layer", "show", "finance")
	cliContains(t, res.Stdout, `"trust_mode": "require",`, "step 5: mode")
	cliContains(t, res.Stdout, `"attestation_status": "ok",`, "step 5: status")

	res = runPodium(t, "", env, "artifact", "show", "finance/close-books")
	cliWantExit(t, res, 0, "step 6: artifact show")
	cliContains(t, res.Stderr, `attestation_outcome: "verified" evaluated_at=`, "step 6: outcome")
	cliContains(t, res.Stderr, `"verified" predicate_type="https://slsa.dev/provenance/v1" instance="github" issuer="`+sh.DefaultIssuer+`" identity="`+sh.DefaultSAN+`" attested_at=`, "step 6: link")

	// Step 7: the policy file in ~/.podium, named by a relative policy_file
	// in ~/.podium/sync.yaml. The harness signs on its own github-style
	// instance, so the file lists that instance with the harness's root.
	clientHome := t.TempDir()
	podiumDir := filepath.Join(clientHome, ".podium")
	if err := os.MkdirAll(podiumDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeE2EFile(t, podiumDir, "github.json", h.TrustedRootJSON(sh.GitHubStyleRoot()...))
	policy := func(identity string) {
		writeE2EFile(t, podiumDir, "acme-policy.json", []byte(`{"version":1,"instances":[{"name":"github","trusted_root_file":"github.json","transparency_log":"none"}],`+
			`"rules":[{"ids":["finance/**"],"mode":"require","requirements":[{"signers":[{"issuer":"`+sh.DefaultIssuer+`","identity":"`+identity+`","instance":"github"}]}]}]}`))
	}
	policy(sh.DefaultSAN)
	writeE2EFile(t, podiumDir, "sync.yaml", []byte(tutorialBlock(t, "## 7. Set a consumer policy", "yaml")))

	verify := func() cliResult {
		t.Helper()
		return runPodium(t, "", []string{"HOME=" + clientHome, "USERPROFILE=" + clientHome, "PODIUM_REGISTRY=" + srv.BaseURL,
			"PODIUM_SIGN_KEY_PATH=" + filepath.Join(home, ".podium", "standalone", "registry-signing.key")}, "verify", "finance/close-books")
	}
	res = verify()
	cliWantExit(t, res, 0, "step 8: podium verify")
	for _, line := range []string{"request binding: ok\n", "attestation: mode require\n", "attestation: ok\n", "package_digest: sha256:",
		`requirement 1: bundle sha256:`, `signer instance="github" issuer="` + sh.DefaultIssuer + `" identity="` + sh.DefaultSAN + `" attested_time=`} {
		cliContains(t, res.Stdout, line, "step 8: "+strings.TrimSpace(line))
	}
	cliContains(t, res.Stderr, "verify ok", "step 8: delivery signature")

	policy("bob@acme.com")
	res = verify()
	cliWantExit(t, res, 1, "step 8 under another signer")
	cliContains(t, res.Stdout, "attestation: refused: materialize.attestation_untrusted", "step 8 refusal")
}
