package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Spec: §4.2 (Artifact IDs in command output, Control characters in canonical
// IDs), §7.3.1 (`podium lint` output) — through the binary, podium lint
// refuses each package whose directory name holds a line feed and names it on
// one standard-error line, with the ID written as a quoted string in which the
// line feed is the escape sequence \n and a backslash is \\. A package whose
// ID begins with a double quote, refused for a manifest that does not parse,
// is quoted too, with its reason, so it cannot read as another ID's quoted
// form. The other package is linted, and the command exits 1 for the
// refusals. A file system that refuses a line feed, a backslash, or a double
// quote in a name, such as NTFS, skips the test.
func TestLint_EscapesTheControlCharacterOfARefusedID(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"ops/good/ARTIFACT.md": agentArtifact("good"),
	})
	for name, manifest := range map[string]string{
		"ops/bad\nname":         agentArtifact("bad"),
		"ops/back\\slash\nname": agentArtifact("bad"),
		`"lit`:                  "---\ntype: [agent\n---\n\nbody\n",
	} {
		bad := filepath.Join(reg, filepath.FromSlash(name))
		if err := os.MkdirAll(bad, 0o755); err != nil {
			t.Skipf("the file system refuses the directory name %q: %v", name, err)
		}
		if err := os.WriteFile(filepath.Join(bad, "ARTIFACT.md"), []byte(manifest), 0o644); err != nil {
			t.Skipf("write below the directory %q: %v", name, err)
		}
	}

	res := runPodium(t, "", []string{"HOME=" + t.TempDir()}, "lint", "--registry", reg)
	cliWantExit(t, res, 1, "lint over a package whose ID holds a line feed")
	var rejected []string
	for _, l := range strings.Split(res.Stderr, "\n") {
		if strings.HasPrefix(l, "rejected: ") {
			rejected = append(rejected, l)
		}
	}
	want := []string{
		`rejected: "\"lit" (ingest.invalid_artifact): "\"lit/ARTIFACT.md: `,
		`rejected: "ops/back\\slash\nname" (ingest.invalid_artifact): `,
		`rejected: "ops/bad\nname" (ingest.invalid_artifact): `,
	}
	if len(rejected) != len(want) {
		t.Fatalf("rejected lines = %q, want %d lines\nstderr:\n%s", rejected, len(want), res.Stderr)
	}
	for i, w := range want {
		if !strings.HasPrefix(rejected[i], w) {
			t.Errorf("rejected line %d = %q, want prefix %q", i, rejected[i], w)
		}
	}
	if strings.Contains(res.Stderr, "ops/bad\n") {
		t.Errorf("stderr holds the raw line feed of the ID:\n%q", res.Stderr)
	}
}

// Spec: §4.2 (Artifact IDs in command output), §7.3.1 (`podium lint` output),
// §13.11.3 — through the binary, an ID that holds the format characters
// U+202E or U+200B, which ingest and a filesystem sync admit, is quoted on
// podium lint's diagnostic lines and on podium sync's artifacts listing, and
// neither command writes the raw character. An ordinary ID prints as itself.
// A file system that refuses either name skips the test.
func TestAcceptedFormatCharacterIDs_AreQuotedOnLintAndSyncLines(t *testing.T) {
	t.Parallel()
	reg := writeRegistry(t, map[string]string{
		"ops/greet/ARTIFACT.md": agentArtifact("greet the user when a session starts"),
	})
	for _, name := range []string{"rlo\u202etxt", "zw\u200bj"} {
		dir := filepath.Join(reg, "ops", name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Skipf("the file system refuses the directory name %q: %v", name, err)
		}
		if err := os.WriteFile(filepath.Join(dir, "ARTIFACT.md"), []byte(agentArtifact("format "+name)), 0o644); err != nil {
			t.Skipf("write below the directory %q: %v", name, err)
		}
	}

	lint := runPodium(t, "", []string{"HOME=" + t.TempDir()}, "lint", "--registry", reg)
	if !strings.Contains(lint.Stdout, `[warning] "ops/rlo\u202etxt": `) || !strings.Contains(lint.Stdout, `[warning] "ops/zw\u200bj": `) {
		t.Errorf("lint diagnostics do not quote the format-character IDs:\n%s", lint.Stdout)
	}
	if strings.ContainsAny(lint.Stdout+lint.Stderr, "\u202e\u200b") {
		t.Errorf("lint wrote a raw format character:\n%q", lint.Stdout+lint.Stderr)
	}

	// The materialization rule refuses the U+202E ID as a requested ID that is
	// not a portable name, so the sync drops it on a quoted rejected: line and
	// exits 1, and lists the U+200B ID and the path written for it quoted.
	tgt := t.TempDir()
	sync := runPodium(t, "", []string{"HOME=" + t.TempDir()}, "sync", "--registry", reg, "--target", tgt, "--harness", "none")
	cliWantExit(t, sync, 1, "sync over format-character IDs")
	for _, want := range []string{`  - "ops/zw\u200bj"  [`, `      "ops/zw\u200bj/ARTIFACT.md"`, "  - ops/greet  ["} {
		if !strings.Contains(sync.Stdout, want) {
			t.Errorf("sync listing missing %q:\n%s", want, sync.Stdout)
		}
	}
	if !strings.Contains(sync.Stderr, `rejected: "ops/rlo\u202etxt" (materialize.request_mismatch): `) {
		t.Errorf("sync does not quote the refused U+202E ID:\n%s", sync.Stderr)
	}
	if strings.ContainsAny(sync.Stdout+sync.Stderr, "\u202e\u200b") {
		t.Errorf("sync wrote a raw format character:\n%q", sync.Stdout+sync.Stderr)
	}
}
