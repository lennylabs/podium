package lint_test

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/lint"
	"github.com/lennylabs/podium/pkg/registry/filesystem"
)

// unparseableDiags lints the registry at dir with ctx and returns the paths
// the lint.domain_unparseable warnings name, sorted.
func unparseableDiags(t *testing.T, ctx context.Context, dir string) []string {
	t.Helper()
	reg, err := filesystem.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	records, err := reg.Walk(filesystem.WalkOptions{})
	if err != nil {
		t.Fatalf("Walk: %v", err)
	}
	var out []string
	for _, d := range (&lint.Linter{}).Lint(ctx, reg, records) {
		if d.Code == lint.DomainUnparseableCode {
			if d.Severity != lint.SeverityWarning || !strings.Contains(d.Message, "unlisted: true") {
				t.Errorf("diagnostic = %+v, want a warning that says the folder is read as unlisted", d)
			}
			out = append(out, d.ArtifactID)
		}
	}
	sort.Strings(out)
	return out
}

// Spec: §4.5.1 (A DOMAIN.md that does not parse), §7.3.1 (podium lint output)
// — `podium lint` warns on each DOMAIN.md that ingest would store and that
// does not parse, through a layer root that is a symbolic link as well. A
// DOMAIN.md at the layer root and one under a dot-prefixed directory draw no
// warning, and a cancelled lint walks no layer.
func TestRuleDomainUnparseable(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{
		"DOMAIN.md":              "---\nunlisted: \"true\"\n---\n",
		"bad/DOMAIN.md":          "---\nunlisted: \"true\"\n---\n",
		"bad/deep/DOMAIN.md":     "no frontmatter\n",
		"good/DOMAIN.md":         "---\nunlisted: true\n---\n",
		".drafts/x/DOMAIN.md":    "---\nunlisted: 1\n---\n",
		"good/a/ARTIFACT.md":     liveArtifact,
		"bad/deep/b/ARTIFACT.md": liveArtifact,
	})
	want := "bad,bad/deep"
	if got := strings.Join(unparseableDiags(t, context.Background(), dir), ","); got != want {
		t.Errorf("warned paths = %q, want %q", got, want)
	}
	link := filepath.Join(t.TempDir(), "layer")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	if got := strings.Join(unparseableDiags(t, context.Background(), link), ","); got != want {
		t.Errorf("through a symbolic link: warned paths = %q, want %q", got, want)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := unparseableDiags(t, ctx, dir); len(got) != 0 {
		t.Errorf("cancelled lint warned %v, want nothing", got)
	}
	if d, bad := lint.DomainUnparseable("x", []byte("---\nunlisted: false\n---\n")); bad {
		t.Errorf("a DOMAIN.md that parses drew %+v", d)
	}
}

// Spec: §4.5.1 (A DOMAIN.md that does not parse), §7.3.1 (podium lint output)
// — `podium lint` warns on each DOMAIN.md that parses and carries a key the
// section does not define, such as a misspelled Unlisted, naming the key. A
// file that only uses defined keys, and one that does not parse, draw no
// such warning.
func TestRuleDomainUnknownFields(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{
		"typo/DOMAIN.md":     "---\nUnlisted: true\n---\n",
		"deep/DOMAIN.md":     "---\ndiscovery:\n  maxdepth: 2\n---\n",
		"good/DOMAIN.md":     "---\nunlisted: true\ndescription: d\n---\n",
		"bad/DOMAIN.md":      "---\nunlisted: \"true\"\nUnlisted: true\n---\n",
		"good/a/ARTIFACT.md": liveArtifact,
	})
	reg, err := filesystem.Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	records, err := reg.Walk(filesystem.WalkOptions{})
	if err != nil {
		t.Fatalf("Walk: %v", err)
	}
	var got []string
	for _, d := range (&lint.Linter{}).Lint(context.Background(), reg, records) {
		if d.Code == "lint.domain_unknown_field" && d.Severity == lint.SeverityWarning {
			got = append(got, d.ArtifactID+": "+d.Message)
		}
	}
	sort.Strings(got)
	if len(got) != 2 || !strings.HasPrefix(got[0], "deep: ") || !strings.Contains(got[0], "discovery.maxdepth") ||
		!strings.HasPrefix(got[1], "typo: ") || !strings.Contains(got[1], "Unlisted") {
		t.Errorf("unknown-field warnings = %q, want one for deep naming discovery.maxdepth and one for typo naming Unlisted", got)
	}
}
