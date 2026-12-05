package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/lint"
	"github.com/lennylabs/podium/pkg/registry/filesystem"
	"github.com/lennylabs/podium/pkg/sync"
)

// rloID and zwID are IDs ingest admits: §4.2 refuses only C0, DEL, C1,
// U+2028, and U+2029 in an ID, so an ID with the Cf characters U+202E (RLO)
// or U+200B (zero width space) is stored and printed on accepted-artifact
// lines.
const (
	rloID = "ops/rlo\u202etxt.exe"
	zwID  = "ops/zw\u200bj"
)

const (
	rloQuoted = `"ops/rlo\u202etxt.exe"`
	zwQuoted  = `"ops/zw\u200bj"`
)

// assertNoRawFormat fails when out holds a raw U+202E or U+200B.
func assertNoRawFormat(t *testing.T, out string) {
	t.Helper()
	if strings.ContainsAny(out, "\u202e\u200b") {
		t.Errorf("output holds a raw format character:\n%q", out)
	}
}

// Spec: §4.2 (Artifact IDs in command output), §7.3.1 (`podium lint` output) —
// a lint diagnostic line quotes an ID and a message that need it, and prints
// an ordinary diagnostic as before.
func TestDiagnosticLine_QuotesIDAndMessage(t *testing.T) {
	for _, tc := range []struct {
		d    lint.Diagnostic
		want string
	}{
		{lint.Diagnostic{ArtifactID: rloID, Severity: lint.SeverityWarning, Code: "lint.non_portable_name", Message: "the segment \"rlo\u202etxt.exe\" is not portable"},
			"[warning] " + rloQuoted + `: "the segment \"rlo\u202etxt.exe\" is not portable" (lint.non_portable_name)`},
		{lint.Diagnostic{ArtifactID: "ops/greet", Severity: lint.SeverityWarning, Code: "lint.colliding_descriptions", Message: "description overlaps " + zwID + " (100%)"},
			"[warning] ops/greet: " + `"description overlaps ops/zw\u200bj (100%)"` + " (lint.colliding_descriptions)"},
		{lint.Diagnostic{Severity: lint.SeverityInfo, Code: "lint.x", Message: "names " + zwID},
			`[info] "names ops/zw\u200bj" (lint.x)`},
		{lint.Diagnostic{ArtifactID: "ops/greet", Severity: lint.SeverityError, Code: "lint.y", Message: "plain"},
			"[error] ops/greet: plain (lint.y)"},
	} {
		if got := diagnosticLine(tc.d); got != tc.want {
			t.Errorf("diagnosticLine = %q, want %q", got, tc.want)
		}
	}
}

// Spec: §4.2 (Artifact IDs in command output), §7.3.1 — podium layer reingest
// quotes an accepted ID on its artifact: line, the ID and the message of an
// advisory, and the ID of a conflict.
func TestWriteIngestReport_QuotesAcceptedIDs(t *testing.T) {
	body := `{"layer":"team","accepted":2,"idempotent":0,
		"artifacts":[{"id":"ops/rlo\u202etxt.exe","version":"1.0.0"},{"id":"ops/greet","version":"1.0.0"}],
		"advisories":[{"artifact_id":"ops/greet","severity":"warning","code":"lint.colliding_descriptions","message":"description overlaps ops/zw\u200bj (100%)"}],
		"conflicts":[{"artifact_id":"ops/zw\u200bj","version":"1.0.0","code":"ingest.immutable_violation"}]}`
	var stdout, stderr strings.Builder
	if _, ok := writeIngestReport(&stdout, &stderr, "team", []byte(body)); !ok {
		t.Fatal("writeIngestReport did not read the report")
	}
	for _, want := range []string{
		"artifact: " + rloQuoted + "@1.0.0   layer: team\n",
		"artifact: ops/greet@1.0.0   layer: team\n",
		"advisory: ops/greet [warning] " + `"description overlaps ops/zw\u200bj (100%)"` + " (lint.colliding_descriptions)\n",
	} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("stdout does not contain %q:\n%q", want, stdout.String())
		}
	}
	if want := "conflict: " + zwQuoted + "@1.0.0 rejected (ingest.immutable_violation); bump the version\n"; !strings.Contains(stderr.String(), want) {
		t.Errorf("stderr does not contain %q:\n%q", want, stderr.String())
	}
	assertNoRawFormat(t, stdout.String()+stderr.String())
}

// Spec: §4.2 (Artifact IDs in command output), §7.5, §13.11.3 — podium sync
// quotes an ID on its artifacts listing, the marketplace listing, the
// overridden: line, the served-from line, and the listing-budget warning.
func TestSyncLines_QuoteIDs(t *testing.T) {
	out := captureStdout(t, func() {
		printHuman(&sync.Result{Adapter: "none", Target: "/tmp/t", Artifacts: []sync.ArtifactResult{
			{ID: zwID, Layer: "team", Files: []string{zwID + "/ARTIFACT.md"}}, {ID: "ops/greet", Layer: "team", Files: []string{"ops/greet/ARTIFACT.md"}},
		}}, false)
		printMarketplaceHuman(&sync.RunResult{Render: &sync.RenderResult{ChangedArtifacts: []string{rloID}}}, false)
	})
	for _, want := range []string{"  - " + zwQuoted + "  [team]\n", "      \"ops/zw\\u200bj/ARTIFACT.md\"\n", "  - ops/greet  [team]\n      ops/greet/ARTIFACT.md\n", "  - " + rloQuoted + "\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout does not contain %q:\n%q", want, out)
		}
	}
	var w bytes.Buffer
	reportShadowed(&w, []filesystem.Shadow{{ArtifactID: rloID, Layer: "team", Overridden: "org"}})
	reportLayerChanges(&w, []sync.LayerChange{{ID: zwID, Layer: "team", Previous: "org"}})
	reportListing(&w, &sync.ListingReport{Harness: "claude-code", MaxEntryChars: 10, Oversized: []sync.OversizedEntry{{ID: rloID, Chars: 99}}})
	got := w.String()
	for _, want := range []string{
		"overridden: " + rloQuoted + ` in layer "org"; the copy of layer "team" is kept` + "\n",
		zwQuoted + ": served from team (was org)\n",
		"listing: " + rloQuoted + " description is 99 characters",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("output does not contain %q:\n%q", want, got)
		}
	}
	assertNoRawFormat(t, out+got)
}

// Spec: §4.2 (Artifact IDs in command output), §7.5.5 — the podium sync
// override checklist, its toggle confirmation, and its toggles summary quote
// an ID that needs it, and the domain heading derived from it.
func TestOverrideLines_QuoteIDs(t *testing.T) {
	view := []sync.EffectiveArtifact{{ID: "zw\u200bdom/a", Type: "agent", Layer: "team"}, {ID: "ops/greet", Type: "agent", Layer: "team"}}
	var out bytes.Buffer
	runOverrideTUI(strings.NewReader("1\nquit\n"), &out, view, false)
	got := out.String()
	for _, want := range []string{`"zw\u200bdom"/`, `"zw\u200bdom/a"`, `toggled 1: "zw\u200bdom/a"`, "ops/greet"} {
		if !strings.Contains(got, want) {
			t.Errorf("checklist output does not contain %q:\n%q", want, got)
		}
	}
	if got := formatToggles([]sync.LockToggle{{ID: zwID}, {ID: "ops/greet"}}); got != zwQuoted+", ops/greet" {
		t.Errorf("formatToggles = %q", got)
	}
	assertNoRawFormat(t, got)
}

// Spec: §4.2 (Artifact IDs in command output), §7.3.1 (Catalog advisories),
// §4.6 (Same-ID copies) — runLint prints the advisories of an overridden copy
// and the lint.shadowed_artifact warning through the same quoting as every
// other diagnostic, so an ID with U+200B held in two layers is quoted on each
// of those lines and no raw U+200B reaches the output.
func TestRunLint_QuotesOverriddenCopyDiagnostics(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		".registry-config":               "multi_layer: true\nlayer_order:\n  - org\n  - team\n",
		"org/ops/zw\u200bj/ARTIFACT.md":  "---\ntype: agent\nversion: 1.0.0\ndescription: close books\n---\n\nOrg.\n",
		"team/ops/zw\u200bj/ARTIFACT.md": "---\ntype: agent\nversion: 1.0.0\ndescription: close books\n---\n\nTeam.\n",
	}
	for rel, body := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Skipf("the file system refuses %q: %v", rel, err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Skipf("write %q: %v", rel, err)
		}
	}
	var stdout, stderr bytes.Buffer
	runLint(context.Background(), &stdout, &stderr, root, true, false, lint.SeverityError)
	out := stdout.String()
	for _, want := range []string{
		"[warning] " + zwQuoted + ": description is thin",
		"[warning] " + zwQuoted + `: overridden copy in layer "org": description is thin`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout does not contain %q:\n%s", want, out)
		}
	}
	if !strings.Contains(out, "lint.shadowed_artifact") {
		t.Errorf("stdout carries no lint.shadowed_artifact line:\n%s", out)
	}
	assertNoRawFormat(t, out+stderr.String())
}
