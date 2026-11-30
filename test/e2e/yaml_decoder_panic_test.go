package e2e

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/testharness/cmdharness"
	"github.com/lennylabs/podium/internal/yamlsafe"
	"github.com/lennylabs/podium/pkg/layer"
)

// decoderPanicSkill is a SKILL.md whose frontmatter is valid YAML and makes
// yaml.v3 panic: the sequence [k] is a key of the root mapping, which also
// holds a merge key, and the merge code hashes every key of that mapping.
const decoderPanicSkill = "---\nname: bad\ndescription: d\n<<: {license: x}\n? [k]\n: v\n---\n\nbad body.\n"

// decoderPanicSyncYAML is the same construct in a sync.yaml, with an inline
// merge source because a sync.yaml holds no anchor.
const decoderPanicSyncYAML = "defaults:\n  <<: {a: 1}\n  ? {a: b}\n"

// goCrash matches the first line of the report the Go runtime writes when a
// panic or a fatal error ends the process.
var goCrash = regexp.MustCompile(`(?m)^(panic: |fatal error: )`)

// wantNoPanic fails when output carries a panic or a fatal error that ended
// the process, when it lacks the one-line log of the recovered decoder panic,
// and when that log carries a stack: the documents here make yaml.v3 itself
// panic, so the line alone is logged.
func wantNoPanic(t *testing.T, output, what string) {
	t.Helper()
	if goCrash.MatchString(output) {
		t.Fatalf("%s crashed:\n%s", what, output)
	}
	if !strings.Contains(output, "yamlsafe: the YAML decoder panicked in the ") {
		t.Errorf("%s did not log the recovered panic:\n%s", what, output)
	}
	if strings.Contains(output, "goroutine ") {
		t.Errorf("%s logged a stack for a panic inside yaml.v3:\n%s", what, output)
	}
}

// A standalone server whose startup ingest reads a layer that holds a skill
// whose frontmatter makes the YAML decoder panic boots, refuses that skill
// alone, and serves the rest. A reingest answers 200 and reports the
// refusal with ingest.invalid_artifact and the manifest_unparseable
// constraint, and the server still answers afterwards.
//
// Spec: §4.1 (Unparseable manifests), §7.3.1
func TestStandaloneServer_DecoderPanicManifestRefused(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"ops/base/ARTIFACT.md": smallteamLowArtifact("quarterly base runbook"),
		"ops/bad/SKILL.md":     decoderPanicSkill,
	})
	srv := startServer(t, reg)
	if st := getStatus(t, srv.BaseURL+"/v1/load_artifact?id=ops/base"); st != 200 {
		t.Errorf("load ops/base = HTTP %d, want 200", st)
	}
	if st := getStatus(t, srv.BaseURL+"/v1/load_artifact?id=ops/bad"); st != 404 {
		t.Errorf("load the refused ops/bad = HTTP %d, want 404", st)
	}
	st, body := postJSON(t, srv.BaseURL+"/v1/layers/reingest?id="+smallteamLayerID(t, srv.BaseURL), nil)
	if st != 200 {
		t.Fatalf("POST /v1/layers/reingest = HTTP %d %s, want 200", st, body)
	}
	var resp struct {
		Rejected []struct {
			ArtifactID string         `json:"artifact_id"`
			Code       string         `json:"code"`
			Reason     string         `json:"reason"`
			Details    map[string]any `json:"details"`
		} `json:"rejected"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decode reingest response %s: %v", body, err)
	}
	if len(resp.Rejected) != 1 || resp.Rejected[0].ArtifactID != "ops/bad" ||
		resp.Rejected[0].Code != layer.InvalidArtifactCode || len(resp.Rejected[0].Details) != 1 ||
		resp.Rejected[0].Details["constraint"] != layer.ManifestUnparseableConstraint ||
		!strings.Contains(resp.Rejected[0].Reason, yamlsafe.ErrUnprocessable.Error()) {
		t.Errorf("rejected = %+v, want ops/bad alone, refused with manifest_unparseable for the decoder failure", resp.Rejected)
	}
	if st := getStatus(t, srv.BaseURL+"/healthz"); st != 200 {
		t.Errorf("healthz after the reingest = HTTP %d, want 200", st)
	}
	wantNoPanic(t, srv.log(), "the server")
}

// podium lint and a filesystem-source podium sync refuse a skill whose
// frontmatter makes the YAML decoder panic, name it on standard error with
// ingest.invalid_artifact, keep working on the other skills, and exit 1.
//
// Spec: §4.1 (Unparseable manifests), §7.3.1, §13.11.3
func TestCLI_DecoderPanicManifestRefused(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"tools/bad/SKILL.md":  decoderPanicSkill,
		"tools/good/SKILL.md": skillBody("good"),
	})
	bad := unparseableRejected(t, "tools/bad", decoderPanicSkill)

	lint := runPodium(t, "", []string{"HOME=" + t.TempDir()}, "lint", "--registry", reg)
	wantNoPanic(t, lint.Stderr, "podium lint")
	cliWantExit(t, lint, 1, "lint over a SKILL.md the decoder cannot process")
	assertRejectedLines(t, lint.Stderr, bad)

	target := t.TempDir()
	sync := runPodium(t, "", nil, "sync", "--registry", reg, "--target", target, "--harness", "claude-code")
	wantNoPanic(t, sync.Stderr, "podium sync")
	cliWantExit(t, sync, 1, "sync over a SKILL.md the decoder cannot process")
	assertRejectedLines(t, sync.Stderr, bad)
	mustExist(t, filepath.Join(target, ".claude", "skills", "good", "SKILL.md"))
	mustNotExist(t, filepath.Join(target, ".claude", "skills", "bad"))
}

// podium sync in a workspace whose committed .podium/sync.yaml makes the YAML
// decoder panic refuses the file as a file that does not parse: it names the
// file and the decoder failure under config.attestation_policy_unavailable,
// exits 2, and writes nothing.
//
// Spec: §7.5.2 (defaults.attestation)
func TestSync_DecoderPanicSyncYAMLIsAConfigError(t *testing.T) {
	t.Parallel()
	ws := t.TempDir()
	writeSync(t, ws, decoderPanicSyncYAML)
	res := runPodium(t, ws, nil, "sync", "--harness", "none")
	wantNoPanic(t, res.Stderr, "podium sync")
	cliWantExit(t, res, 2, "sync over a sync.yaml the decoder cannot process")
	cliContains(t, res.Stderr, "error: config.attestation_policy_unavailable: ", "the refusal code")
	cliContains(t, res.Stderr, "sync.yaml", "the file name")
	cliContains(t, res.Stderr, yamlsafe.ErrUnprocessable.Error(), "the decoder failure")
	mustNotExist(t, filepath.Join(ws, ".podium", "sync.lock"))
}

// podium-mcp refuses to start with config.attestation_policy_unavailable for
// a user sync.yaml, and for a workspace sync.yaml in its working directory,
// that makes the YAML decoder panic. Both refusals exit 2, which is also the
// exit status of a Go panic, so the test reads standard error for the code
// and for the absence of a panic.
//
// Spec: §7.5.2, §4.7.11 (User sources of the MCP server)
// Matrix: §6.10 (config.attestation_policy_unavailable)
func TestMCP_DecoderPanicSyncYAMLRefusesTheStart(t *testing.T) {
	t.Parallel()
	bin := cmdharness.Bin(t, "podium-mcp")
	env := []string{"PODIUM_REGISTRY=http://127.0.0.1:1", "PODIUM_VERIFY_SIGNATURES=never", "PODIUM_CACHE_DIR=" + t.TempDir()}

	user := t.TempDir()
	writeSync(t, user, decoderPanicSyncYAML)
	res := runBin(t, bin, t.TempDir(), env, nil, 45*time.Second,
		"--test-account-home", user, "--test-machine-config-dir", filepath.Join(user, "none"))
	wantNoPanic(t, res.Stderr, "podium-mcp over a user sync.yaml")
	cliWantExit(t, res, 2, "podium-mcp over a user sync.yaml the decoder cannot process")
	cliContains(t, res.Stderr, "config.attestation_policy_unavailable", "the refusal code")

	home := t.TempDir()
	ws := t.TempDir()
	writeSync(t, ws, decoderPanicSyncYAML)
	res = runBin(t, bin, ws, env, nil, 45*time.Second,
		"--test-account-home", home, "--test-machine-config-dir", filepath.Join(home, "none"))
	wantNoPanic(t, res.Stderr, "podium-mcp over a workspace sync.yaml")
	cliWantExit(t, res, 2, "podium-mcp over a workspace sync.yaml the decoder cannot process")
	cliContains(t, res.Stderr, "config.attestation_policy_unavailable", "the refusal code")
}
