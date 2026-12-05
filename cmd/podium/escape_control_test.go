package main

import (
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/layer"
)

// Spec: §4.2 (Refused IDs in command output) — a string that holds a
// character of the §4.2 control-character set is written as a quoted string
// with each such character escaped and each backslash and double quote
// escaped, so it reads back to one string. Every other string, including one
// with a quote, a backslash, a non-ASCII letter, or a byte that is not valid
// UTF-8, is written as itself.
func TestEscapeIDControl(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"ops/hello", "ops/hello"},
		{`ops/"q"\b`, `ops/"q"\b`},
		{"ops/caf\u00e9", "ops/caf\u00e9"},
		{"ops/\xff", "ops/\xff"},
		{"ops/bad\nname", `"ops/bad\nname"`},
		{"ops/\x1b[31mred", `"ops/\x1b[31mred"`},
		{"a\a\b\t\v\f\r\x00\x7f", `"a\a\b\t\v\f\r\x00\x7f"`},
		{"c1\u0085\u009b", `"c1\u0085\u009b"`},
		{"sep\u2028\u2029", `"sep\u2028\u2029"`},
		{"mix\n\xff\"", "\"mix\\n\xff\\\"\""},
		{`ops/back\slash`, `ops/back\slash`},
		{"ops/back\\n\nname", `"ops/back\\n\nname"`},
		{"say \"hi\"\t", `"say \"hi\"\t"`},
	} {
		if got := escapeIDControl(tc.in); got != tc.want {
			t.Errorf("escapeIDControl(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// Spec: §4.2 (Refused IDs in command output), §13.11.3 — the rejected line
// that podium lint and podium sync print escapes a control character in the
// ID and in the reason, escapes a backslash inside a quoted ID, keeps the
// kept-output note outside the quoted reason, and leaves a line whose ID and
// reason hold no control character byte-identical, a backslash included.
func TestReportDropped_EscapesControlCharacters(t *testing.T) {
	drops := []layer.Drop{
		{ArtifactID: "ops/bad\nname", Code: layer.InvalidArtifactCode, Reason: "canonical ID holds a control character"},
		{ArtifactID: "ops/esc\x1b[2J", Code: layer.InvalidArtifactCode, Reason: "ops/esc\x1b[2J/SKILL.md: bad", PreviousOutputKept: true},
		{ArtifactID: "ops/back\\slash\nname", Code: layer.InvalidArtifactCode, Reason: "canonical ID holds a control character"},
		{ArtifactID: `ops/back\slash`, Code: layer.InvalidArtifactCode, Reason: `ops/back\slash/SKILL.md: bad`},
		{ArtifactID: "ops/fine", Code: layer.InvalidArtifactCode, Reason: "broken"},
	}
	var buf strings.Builder
	reportDropped(&buf, drops, false)
	want := `rejected: "ops/bad\nname" (ingest.invalid_artifact): canonical ID holds a control character` + "\n" +
		`rejected: "ops/esc\x1b[2J" (ingest.invalid_artifact): "ops/esc\x1b[2J/SKILL.md: bad"; the previous sync output was kept` + "\n" +
		`rejected: "ops/back\\slash\nname" (ingest.invalid_artifact): canonical ID holds a control character` + "\n" +
		`rejected: ops/back\slash (ingest.invalid_artifact): ops/back\slash/SKILL.md: bad` + "\n" +
		"rejected: ops/fine (ingest.invalid_artifact): broken\n"
	if got := buf.String(); got != want {
		t.Errorf("output =\n%q\nwant\n%q", got, want)
	}
}

// Spec: §4.2 (Refused IDs in command output), §7.3.1 — podium layer reingest
// escapes a control character in a rejected ID and in the ID and the reason
// of an embedding failure, which a row an earlier release stored can hold.
func TestWriteIngestReport_EscapesControlCharacters(t *testing.T) {
	body := `{"layer":"ops","accepted":1,"idempotent":0,
		"artifacts":[{"id":"ops/fine","version":"1.0.0"}],
		"rejected":[{"artifact_id":"ops/bad\nname","code":"ingest.invalid_artifact","reason":"canonical ID holds a control character"}],
		"embedding_failures":[{"artifact_id":"ops/old\u001b[0m","version":"1.0.0","reason":"provider said \u001b[31mno"}]}`
	var stdout, stderr strings.Builder
	if _, ok := writeIngestReport(&stdout, &stderr, "ops", []byte(body)); !ok {
		t.Fatalf("writeIngestReport did not read the report; stdout %q", stdout.String())
	}
	got := stderr.String()
	for _, want := range []string{
		`rejected: "ops/bad\nname" (ingest.invalid_artifact): canonical ID holds a control character` + "\n",
		`embedding failure: "ops/old\x1b[0m"@1.0.0: "provider said \x1b[31mno"` + "\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("stderr does not contain %q:\n%q", want, got)
		}
	}
	if strings.ContainsRune(got, '\x1b') {
		t.Errorf("stderr holds a raw ESC:\n%q", got)
	}
}
