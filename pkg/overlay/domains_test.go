package overlay

import (
	"bytes"
	"context"
	"errors"
	"log"
	"strings"
	"testing"

	"github.com/lennylabs/podium/internal/testharness"
)

// Spec: §4.5.1 / §6.4 — ResolveDomains surfaces the overlay
// DOMAIN.md set keyed by canonical domain path so the consumer that exposes
// load_domain can apply the §4.5.4 client-side merge.
func TestResolveDomains_Populated(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	testharness.WriteTree(t, root,
		testharness.WriteTreeOption{Path: "DOMAIN.md", Content: "---\ndescription: Root\n---\n"},
		testharness.WriteTreeOption{Path: "finance/DOMAIN.md", Content: "---\ndescription: Finance\ndiscovery:\n  keywords:\n    - money\n---\n\nBody\n"},
		testharness.WriteTreeOption{Path: "finance/x/ARTIFACT.md", Content: "---\ntype: agent\nversion: 1.0.0\n---\n\nbody\n"},
	)
	got, err := (Filesystem{Path: root}).ResolveDomains(context.Background())
	if err != nil {
		t.Fatalf("ResolveDomains: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d domains, want 2 (root + finance): %v", len(got), got)
	}
	if got["finance"] == nil || got["finance"].Description != "Finance" {
		t.Errorf("finance domain = %+v, want description Finance", got["finance"])
	}
	if got["finance"].Discovery == nil || len(got["finance"].Discovery.Keywords) != 1 {
		t.Errorf("finance keywords not parsed: %+v", got["finance"])
	}
}

// Spec: §6.4 — empty/unset path returns ErrNoOverlay, like Resolve.
func TestResolveDomains_EmptyPath(t *testing.T) {
	t.Parallel()
	_, err := (Filesystem{}).ResolveDomains(context.Background())
	if !errors.Is(err, ErrNoOverlay) {
		t.Errorf("got %v, want ErrNoOverlay", err)
	}
}

// Spec: §6.4 — an overlay with artifacts but no DOMAIN.md yields an empty map
// (no error), so the merge has nothing to compose.
func TestResolveDomains_NoDomainFiles(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	testharness.WriteTree(t, root,
		testharness.WriteTreeOption{Path: "x/ARTIFACT.md", Content: "---\ntype: agent\nversion: 1.0.0\n---\n\nbody\n"},
	)
	got, err := (Filesystem{Path: root}).ResolveDomains(context.Background())
	if err != nil {
		t.Fatalf("ResolveDomains: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("got %d domains, want 0", len(got))
	}
}

// Spec: §4.5.1 (A DOMAIN.md that does not parse) — the MCP server reads a
// workspace overlay DOMAIN.md that does not parse as one that sets unlisted:
// true, so a folder hidden with unlisted: yes or on, which the strict boolean
// rule does not parse, stays hidden, as does one hidden with true.
func TestResolveDomains_UnparseableOverlayDomainIsUnlisted(t *testing.T) {
	t.Parallel()
	for _, v := range []string{"yes", "on", "\"true\"", "true"} {
		root := t.TempDir()
		testharness.WriteTree(t, root,
			testharness.WriteTreeOption{Path: "private/DOMAIN.md", Content: "---\nunlisted: " + v + "\ndescription: hidden\n---\n"},
			testharness.WriteTreeOption{Path: "private/notes/ARTIFACT.md", Content: "---\ntype: agent\nversion: 1.0.0\n---\n\nbody\n"},
		)
		got, err := (Filesystem{Path: root}).ResolveDomains(context.Background())
		if err != nil {
			t.Fatalf("unlisted: %s: ResolveDomains: %v", v, err)
		}
		if d := got["private"]; d == nil || !d.Unlisted {
			t.Errorf("unlisted: %s: overlay domain private = %+v, want unlisted", v, d)
		}
	}
}

// Spec: §4.5.1 (A DOMAIN.md that does not parse), §4.5.5 — a DOMAIN.md at the
// overlay root that does not parse hides nothing, because the root domain
// takes no DOMAIN.md, so its warning says that the file is ignored and does
// not claim that a folder is hidden. A folder's file still draws the hidden
// warning.
func TestResolveDomains_UnparseableRootDomainWarning(t *testing.T) {
	var buf bytes.Buffer
	prev, flags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(prev); log.SetFlags(flags) })
	root := t.TempDir()
	testharness.WriteTree(t, root,
		testharness.WriteTreeOption{Path: "DOMAIN.md", Content: "Workspace notes.\n"},
		testharness.WriteTreeOption{Path: "private/DOMAIN.md", Content: "Private notes.\n"},
		testharness.WriteTreeOption{Path: "private/notes/ARTIFACT.md", Content: "---\ntype: agent\nversion: 1.0.0\n---\n\nbody\n"},
	)
	if _, err := (Filesystem{Path: root}).ResolveDomains(context.Background()); err != nil {
		t.Fatalf("ResolveDomains: %v", err)
	}
	var rootLine, folderLine string
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		switch {
		case strings.Contains(line, `of ""`) || strings.Contains(line, "root DOMAIN.md"):
			rootLine = line
		case strings.Contains(line, `"private"`):
			folderLine = line
		}
	}
	if rootLine == "" || strings.Contains(rootLine, "hidden") || !strings.Contains(rootLine, "ignored") {
		t.Errorf("root warning = %q, want one that says the file is ignored and names no hidden folder", rootLine)
	}
	if !strings.Contains(folderLine, "hidden") {
		t.Errorf("folder warning = %q, want one that says the folder is hidden", folderLine)
	}
}
