package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Spec: §4.2 (Refused IDs in command output, Control characters in canonical
// IDs), §7.3.1 (`podium lint` output) — through the binary, podium lint
// refuses a package whose directory name holds a line feed and names it on
// one standard-error line, with the ID written as a quoted string in which the
// line feed is the escape sequence \n. The other package is linted, and the
// command exits 1 for the refusal. A file system that refuses a line feed in a
// name, such as NTFS, skips the test.
func TestLint_EscapesTheControlCharacterOfARefusedID(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"ops/good/ARTIFACT.md": agentArtifact("good"),
	})
	bad := filepath.Join(reg, "ops", "bad\nname")
	if err := os.MkdirAll(bad, 0o755); err != nil {
		t.Skipf("the file system refuses a line feed in a directory name: %v", err)
	}
	if err := os.WriteFile(filepath.Join(bad, "ARTIFACT.md"), []byte(agentArtifact("bad")), 0o644); err != nil {
		t.Skipf("write below a directory whose name holds a line feed: %v", err)
	}

	res := runPodium(t, "", []string{"HOME=" + t.TempDir()}, "lint", "--registry", reg)
	cliWantExit(t, res, 1, "lint over a package whose ID holds a line feed")
	var rejected []string
	for _, l := range strings.Split(res.Stderr, "\n") {
		if strings.HasPrefix(l, "rejected: ") {
			rejected = append(rejected, l)
		}
	}
	if len(rejected) != 1 || !strings.HasPrefix(rejected[0], `rejected: "ops/bad\nname" (ingest.invalid_artifact): `) {
		t.Errorf("rejected lines = %q, want one line with the ID quoted and its line feed escaped\nstderr:\n%s", rejected, res.Stderr)
	}
	if strings.Contains(res.Stderr, "ops/bad\n") {
		t.Errorf("stderr holds the raw line feed of the ID:\n%q", res.Stderr)
	}
}
