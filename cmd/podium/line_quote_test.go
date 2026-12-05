package main

import (
	"strconv"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/layer"
)

// Spec: §4.2 (Artifact IDs in command output) — a string that holds a
// character of the categories Cc, Cf, Zl, or Zp, holds a byte that is not
// valid UTF-8, or begins with a double quote is written as a Go double-quoted
// string literal, and every other string, including one with a backslash, an
// inner quote, or printable non-ASCII text, is written as itself.
func TestQuoteForLine(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"ops/hello", "ops/hello"},
		{`ops/"q"\b`, `ops/"q"\b`},
		{`ops/back\slash`, `ops/back\slash`},
		{"ops/caf\u00e9", "ops/caf\u00e9"},
		{"ops/\u6587\u6863/\u30ac\u30a4\u30c9", "ops/\u6587\u6863/\u30ac\u30a4\u30c9"},
		{"ops/bad\nname", `"ops/bad\nname"`},
		{"ops/\x1b[31mred", `"ops/\x1b[31mred"`},
		{"a\a\b\t\v\f\r\x00\x7f", `"a\a\b\t\v\f\r\x00\x7f"`},
		{"c1\u0085\u009b", `"c1\u0085\u009b"`},
		{"sep\u2028\u2029", `"sep\u2028\u2029"`},
		// An invalid byte quotes the string and is written as \xHH, a lone
		// 0x9b (8-bit CSI) included.
		{"ops/\x9b31mred", `"ops/\x9b31mred"`},
		{"ops/\xff", `"ops/\xff"`},
		// A Cf bidirectional control quotes the string.
		{"ops/abc\u202edef", `"ops/abc\u202edef"`},
		{"ops/back\\n\nname", `"ops/back\\n\nname"`},
		{"say \"hi\"\t", `"say \"hi\"\t"`},
		// A string that begins with a quote is quoted although it holds no
		// control character, so it cannot read as another ID's quoted form.
		{`"ops/bad\nname"`, `"\"ops/bad\\nname\""`},
		// Inside the quotes a non-ASCII space is not printable and is escaped.
		{"ops/a\u00a0b\n", `"ops/a\u00a0b\n"`},
	} {
		if got := quoteForLine(tc.in); got != tc.want {
			t.Errorf("quoteForLine(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if got := quoteForLine(tc.in); strings.HasPrefix(got, `"`) {
			if back, err := strconv.Unquote(got); err != nil || back != tc.in {
				t.Errorf("Unquote(%q) = %q, %v; want %q", got, back, err, tc.in)
			}
		}
	}
	if quoteForLine("ops/bad\nname") == quoteForLine(`"ops/bad\nname"`) {
		t.Error("an ID with a line feed and an ID that is literally its quoted form print the same text")
	}
}

// Spec: §4.2 (Artifact IDs in command output), §13.11.3 — the rejected line
// that podium lint and podium sync print quotes an ID and a reason that need
// it, keeps the kept-output note outside the quoted reason, and leaves a line
// whose ID and reason need no quoting byte-identical, a backslash included.
func TestReportDropped_QuotesIDsAndReasons(t *testing.T) {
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

// Spec: §4.2 (Artifact IDs in command output), §7.3.1 — podium layer reingest
// quotes a rejected ID, the ID and the reason of an embedding failure, and the
// ID of a removed artifact, each of which a row an earlier release stored can
// hold with a control character.
func TestWriteIngestReport_QuotesIDs(t *testing.T) {
	body := `{"layer":"ops","accepted":1,"idempotent":0,
		"artifacts":[{"id":"ops/fine","version":"1.0.0"}],
		"removed":["ops/bad\nname\u001b[31m","ops/gone"],
		"rejected":[{"artifact_id":"ops/bad\nname","code":"ingest.invalid_artifact","reason":"canonical ID holds a control character"}],
		"embedding_failures":[{"artifact_id":"ops/old\u001b[0m","version":"1.0.0","reason":"provider said \u001b[31mno"}]}`
	var stdout, stderr strings.Builder
	if _, ok := writeIngestReport(&stdout, &stderr, "ops", []byte(body)); !ok {
		t.Fatalf("writeIngestReport did not read the report; stdout %q", stdout.String())
	}
	for _, want := range []string{
		`removed: "ops/bad\nname\x1b[31m"` + "\n",
		"removed: ops/gone\n",
	} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("stdout does not contain %q:\n%q", want, stdout.String())
		}
	}
	for _, want := range []string{
		`rejected: "ops/bad\nname" (ingest.invalid_artifact): canonical ID holds a control character` + "\n",
		`embedding failure: "ops/old\x1b[0m"@1.0.0: "provider said \x1b[31mno"` + "\n",
	} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("stderr does not contain %q:\n%q", want, stderr.String())
		}
	}
	if strings.ContainsRune(stdout.String()+stderr.String(), '\x1b') {
		t.Errorf("output holds a raw ESC:\n%q\n%q", stdout.String(), stderr.String())
	}
}

// Spec: §4.2 (Artifact IDs in command output), §7.3.1 (Removed artifacts) —
// the removed IDs of a refused cycle's details are quoted the same way.
func TestWriteRefusedRemovals_QuotesIDs(t *testing.T) {
	body := `{"code":"ingest.lint_failed","details":{"removed":["ops/bad\nname\u001b[31m","ops/gone"]}}`
	var out strings.Builder
	writeRefusedRemovals(&out, []byte(body))
	want := `removed: "ops/bad\nname\x1b[31m"` + "\nremoved: ops/gone\n"
	if out.String() != want {
		t.Errorf("output = %q, want %q", out.String(), want)
	}
}

// Spec: §4.2 (Artifact IDs in command output) — podium search lists a result
// whose ID needs quoting as a quoted string and every other result as itself,
// a CJK ID included.
func TestPrintSearchHuman_QuotesIDs(t *testing.T) {
	body := `{"total_matched":3,"results":[
		{"id":"ops/bad\nname\u001b[31m","type":"agent"},
		{"id":"ops/\u6587\u6863","type":"skill","description":"docs"},
		{"id":"ops/abc\u202edef","type":"agent"}]}`
	var out strings.Builder
	printSearchHuman(&out, []byte(body))
	want := "Showing 3 of 3 results\n\n" +
		`  "ops/bad\nname\x1b[31m"  [agent]` + "\n" +
		"  ops/\u6587\u6863  [skill]\n      docs\n" +
		`  "ops/abc\u202edef"  [agent]` + "\n"
	if out.String() != want {
		t.Errorf("output =\n%q\nwant\n%q", out.String(), want)
	}
}

// Spec: §7.6.1 — a search body that does not decode prints as received, so
// no output is lost.
func TestPrintSearchHuman_UndecodableBody(t *testing.T) {
	var out strings.Builder
	printSearchHuman(&out, []byte("not json"))
	if out.String() != "not json\n" {
		t.Errorf("output = %q, want the body as received", out.String())
	}
}
