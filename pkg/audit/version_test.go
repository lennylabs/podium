package audit

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeChain writes events to a new file under dir, chaining each from the
// hash prev names: -1 for no link, otherwise the index of an earlier event.
// It returns the path and the chained events.
func writeChain(t *testing.T, events []Event, prev []int) (string, []Event) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "audit.log")
	var lines []string
	for i := range events {
		link := ""
		if prev[i] >= 0 {
			link = events[prev[i]].Hash
		}
		if events[i].Timestamp.IsZero() {
			events[i].Timestamp = time.Date(2026, 12, 8, 10, 0, i, 0, time.UTC)
		}
		events[i] = chainEvent(events[i], link)
		line, err := encodeLine(events[i])
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, string(line))
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path, events
}

func readRecords(t *testing.T, path string) []Event {
	t.Helper()
	events, err := readAllEvents(path)
	if err != nil {
		t.Fatal(err)
	}
	return events
}

// The setting takes 2 or no value and refuses every other value, white space
// and 1 included.
//
// Spec: §6.2, §13.12
func TestParseSchemaSetting(t *testing.T) {
	t.Parallel()
	if v, err := ParseSchemaSetting(""); v != 0 || err != nil {
		t.Errorf("empty: %d, %v", v, err)
	}
	if v, err := ParseSchemaSetting("2"); v != SchemaVersion2 || err != nil {
		t.Errorf("2: %d, %v", v, err)
	}
	for _, raw := range []string{"1", " ", "3", "v2", " 2"} {
		if _, err := ParseSchemaSetting(raw); err == nil || !strings.Contains(err.Error(), "config.invalid: PODIUM_AUDIT_SCHEMA") {
			t.Errorf("%q: err = %v, want config.invalid naming the variable", raw, err)
		}
	}
}

// A v2 stream hashes with SHA-384, and its first record links to the v1
// record the file ends with by 64 digits; the file verifies.
//
// Spec: §8.1, §8.6
func TestStream_V2AfterV1Verifies(t *testing.T) {
	t.Parallel()
	path, _ := writeChain(t, []Event{{Type: EventArtifactLoaded, SchemaVersion: SchemaVersion}}, []int{-1})
	s, err := OpenFile(path, OpenOptions{SchemaVersion: SchemaVersion2})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := s.Append(context.Background(), Event{Type: EventDomainLoaded}); err != nil {
			t.Fatal(err)
		}
	}
	records := readRecords(t, path)
	if got := []int{len(records[1].Hash), len(records[1].PrevHash), len(records[2].PrevHash), records[2].SchemaVersion}; got[0] != 96 || got[1] != 64 || got[2] != 96 || got[3] != 2 {
		t.Fatalf("hash digits, link digits, second link digits, version = %v, want 96 64 96 2", got)
	}
	report, err := s.Check(context.Background())
	if err != nil || len(report.Regressions) != 0 {
		t.Fatalf("Check: %v, %v", report, err)
	}
	if s.Version() != SchemaVersion2 {
		t.Errorf("Version = %d, want 2", s.Version())
	}
}

// A v1 stream that opens a file ending with a v2 record writes v2 and reports
// version 2; one that opens a v1 or a legacy file stays v1.
//
// Spec: §8.6 (Audit schema version)
func TestStream_RaisedByItsFile(t *testing.T) {
	t.Parallel()
	path, _ := writeChain(t, []Event{{Type: EventArtifactLoaded, SchemaVersion: SchemaVersion2}}, []int{-1})
	s, err := OpenFile(path, OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if s.Version() != SchemaVersion2 {
		t.Fatalf("Version = %d, want 2 before the first append", s.Version())
	}
	if err := s.Append(context.Background(), Event{Type: EventDomainLoaded}); err != nil {
		t.Fatal(err)
	}
	if r := readRecords(t, path)[1]; r.SchemaVersion != SchemaVersion2 || len(r.Hash) != 96 {
		t.Fatalf("appended record version %d with %d digits, want 2 and 96", r.SchemaVersion, len(r.Hash))
	}
	legacy, _ := writeChain(t, []Event{{Type: EventArtifactLoaded}}, []int{-1})
	s1, err := OpenFile(legacy, OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if s1.Version() != SchemaVersion {
		t.Errorf("legacy file: Version = %d, want 1", s1.Version())
	}
	if (*Stream)(nil).Version() != 0 {
		t.Error("nil stream reports a version")
	}
	n, err := Open(context.Background(), "stdout", OpenOptions{Stdout: &writeRecorder{}, SchemaVersion: SchemaVersion2})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = n.Close(context.Background()) })
	if n.Version() != SchemaVersion2 {
		t.Errorf("stream without a file: Version = %d, want 2", n.Version())
	}
}

// A version above 2 is refused by Open and OpenFile.
//
// Spec: §8.6
func TestOpen_RefusesUnknownVersion(t *testing.T) {
	t.Parallel()
	if _, err := Open(context.Background(), "stdout", OpenOptions{SchemaVersion: 3}); !errors.Is(err, ErrConfig) {
		t.Errorf("Open: %v", err)
	}
	if _, err := OpenFile(filepath.Join(t.TempDir(), "a.log"), OpenOptions{SchemaVersion: 3}); !errors.Is(err, ErrConfig) {
		t.Errorf("OpenFile: %v", err)
	}
}

// A v1 record that chains from a v2 record is a regression: it is reported,
// verification continues past it, the file verifies, and a broken link later
// in the file still decides the result.
//
// Spec: §8.6 (Link lengths and version regressions)
func TestCheckChain_VersionRegression(t *testing.T) {
	t.Parallel()
	path, events := writeChain(t, []Event{
		{Type: EventArtifactLoaded, SchemaVersion: SchemaVersion2},
		{Type: EventArtifactLoaded, SchemaVersion: SchemaVersion},
		{Type: EventArtifactLoaded, SchemaVersion: SchemaVersion},
	}, []int{-1, 0, 1})
	sink, err := NewFileSink(path)
	if err != nil {
		t.Fatal(err)
	}
	report, err := sink.Check(context.Background())
	if err != nil || len(report.Regressions) != 1 || report.Regressions[0] != events[1].Hash {
		t.Fatalf("Check = %v, %v; want one regression naming record 1", report, err)
	}
	if err := sink.Verify(context.Background()); err != nil {
		t.Fatalf("Verify of a file whose only finding is a regression: %v", err)
	}
	// Tamper with the record after the regression: verification reaches it.
	data, _ := os.ReadFile(path)
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	lines[2] = strings.Replace(lines[2], "artifact.loaded", "domain.loaded", 1)
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	report, err = sink.Check(context.Background())
	if !errors.Is(err, ErrChainBroken) || len(report.Regressions) != 1 {
		t.Fatalf("Check after tampering = %v, %v; want the regression and a broken link", report, err)
	}
}

// Each link and version rule decides the result as §8.6 states.
//
// Spec: §8.6 (Link lengths and version regressions)
func TestCheckChain_LinkRules(t *testing.T) {
	t.Parallel()
	v1, v2 := SchemaVersion, SchemaVersion2
	cases := []struct {
		name     string
		versions []int
		prev     []int
		broken   bool
	}{
		{"v1 chain", []int{v1, v1}, []int{-1, 0}, false},
		{"legacy then v1", []int{0, v1}, []int{-1, 0}, false},
		{"v2 after legacy", []int{0, v2}, []int{-1, 0}, false},
		{"v2 chain", []int{v2, v2}, []int{-1, 0}, false},
		{"interleaved writers", []int{v1, v2, v1, v2}, []int{-1, 0, 0, 1}, false},
		{"unknown version", []int{v1, 3}, []int{-1, 0}, true},
	}
	for _, tc := range cases {
		events := make([]Event, len(tc.versions))
		for i, v := range tc.versions {
			events[i] = Event{Type: EventArtifactLoaded, SchemaVersion: v}
		}
		// chainEvent hashes a version above 2 as v2, so the unknown-version
		// record carries a valid hash and the verifier refuses its version.
		path, _ := writeChain(t, events, tc.prev)
		data, _ := os.ReadFile(path)
		_, err := checkChain(data)
		if got := errors.Is(err, ErrChainBroken); got != tc.broken {
			t.Errorf("%s: broken = %v (%v), want %v", tc.name, got, err, tc.broken)
		}
	}
	// A link that names no record, of either length, is broken.
	for _, link := range []string{strings.Repeat("a", 64), strings.Repeat("b", 96), "abc"} {
		e := Event{Type: EventArtifactLoaded, SchemaVersion: v2, Timestamp: time.Unix(1, 0).UTC()}
		e = chainEvent(e, link)
		line, _ := encodeLine(e)
		if _, err := checkChain(line); !errors.Is(err, ErrChainBroken) {
			t.Errorf("dangling %d-digit link: %v", len(link), err)
		}
	}
	if _, err := checkChain([]byte("not json\n")); !errors.Is(err, ErrChainBroken) {
		t.Errorf("unparseable line: %v", err)
	}
}

// Unrecorded leaves out a regression that an audit.version_regressed event
// of the file already names.
//
// Spec: §8.6 (Link lengths and version regressions)
func TestReport_Unrecorded(t *testing.T) {
	t.Parallel()
	path, events := writeChain(t, []Event{
		{Type: EventArtifactLoaded, SchemaVersion: SchemaVersion2},
		{Type: EventArtifactLoaded, SchemaVersion: SchemaVersion},
		{Type: EventArtifactLoaded, SchemaVersion: SchemaVersion2},
		{Type: EventArtifactLoaded, SchemaVersion: SchemaVersion},
	}, []int{-1, 0, -1, 2})
	data, _ := os.ReadFile(path)
	marker := chainEvent(Event{Type: EventAuditVersionRegressed, Target: events[1].Hash, SchemaVersion: SchemaVersion2, Timestamp: time.Unix(9, 0).UTC()}, events[3].Hash)
	line, _ := encodeLine(marker)
	data = append(data, append(line, '\n')...)
	report, err := checkChain(data)
	if err != nil {
		t.Fatal(err)
	}
	if got := report.Unrecorded(); len(report.Regressions) != 2 || len(got) != 1 || got[0] != events[3].Hash {
		t.Fatalf("regressions %v, unrecorded %v; want two and only record 3 unrecorded", report.Regressions, got)
	}
}

// The periodic verification appends one audit.version_regressed event per
// regressing record and no audit.gap_detected event, appends no second
// event on a later pass, and reports every regression to OnRegression.
//
// Spec: §8.6 (Link lengths and version regressions)
func TestVerifyScheduler_RecordsRegressionOnce(t *testing.T) {
	t.Parallel()
	path, events := writeChain(t, []Event{
		{Type: EventArtifactLoaded, SchemaVersion: SchemaVersion2},
		{Type: EventArtifactLoaded, SchemaVersion: SchemaVersion},
	}, []int{-1, 0})
	s, err := OpenFile(path, OpenOptions{SchemaVersion: SchemaVersion2})
	if err != nil {
		t.Fatal(err)
	}
	var reported [][]string
	var gaps int
	sched := &VerifyScheduler{Sink: s, OnRegression: func(h []string) { reported = append(reported, h) }, OnGap: func(error) { gaps++ }}
	sched.verifyOnce(context.Background())
	sched.verifyOnce(context.Background())
	var regressed, gapEvents int
	for _, r := range readRecords(t, path) {
		switch r.Type {
		case EventAuditVersionRegressed:
			regressed++
			if r.Target != events[1].Hash || r.Tenant != "" {
				t.Errorf("event target %q tenant %q", r.Target, r.Tenant)
			}
		case EventAuditGapDetected:
			gapEvents++
		}
	}
	if regressed != 1 || gapEvents != 0 || gaps != 0 || len(reported) != 2 {
		t.Fatalf("regression events %d, gap events %d, OnGap %d, OnRegression calls %d; want 1 0 0 2", regressed, gapEvents, gaps, len(reported))
	}
	// A restarted process reads the event from the file and appends none.
	s2, err := OpenFile(path, OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	(&VerifyScheduler{Sink: s2}).verifyOnce(context.Background())
	if n := len(readRecords(t, path)); n != 3 {
		t.Fatalf("records after a restarted pass = %d, want 3", n)
	}
}

// A file with a regression and a broken link gets both events.
//
// Spec: §8.6
func TestVerifyScheduler_RegressionAndGap(t *testing.T) {
	t.Parallel()
	path, _ := writeChain(t, []Event{
		{Type: EventArtifactLoaded, SchemaVersion: SchemaVersion2},
		{Type: EventArtifactLoaded, SchemaVersion: SchemaVersion},
	}, []int{-1, 0})
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	_, _ = f.WriteString(`{"type":"domain.loaded","timestamp":"2026-12-08T10:00:00Z","schema_version":2,"hash":"x","prev_hash":"y"}` + "\n")
	_ = f.Close()
	s, err := OpenFile(path, OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	(&VerifyScheduler{Sink: s}).verifyOnce(context.Background())
	types := map[EventType]int{}
	for _, r := range readRecords(t, path) {
		types[r.Type]++
	}
	if types[EventAuditVersionRegressed] != 1 || types[EventAuditGapDetected] != 1 {
		t.Fatalf("event counts %v, want one regression and one gap", types)
	}
}

// A rewrite re-chains every kept record and the closing event under the
// higher of the file's highest version and the process's version, and sets
// each record's schema_version to it; a file holding a version above 2
// refuses the rewrite.
//
// Spec: §8.4, §8.5, §8.6 (Audit schema version)
func TestRewrite_Version(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		file    []int
		process int
		want    int
	}{
		{"legacy file, v1 process", []int{0, 0}, SchemaVersion, SchemaVersion},
		{"v1 file, v2 process", []int{SchemaVersion, SchemaVersion}, SchemaVersion2, SchemaVersion2},
		{"mixed file, v1 process", []int{SchemaVersion, SchemaVersion2}, SchemaVersion, SchemaVersion2},
	}
	for _, tc := range cases {
		events := make([]Event, len(tc.file))
		prev := make([]int, len(tc.file))
		for i, v := range tc.file {
			events[i] = Event{Type: EventArtifactLoaded, Caller: "alice@acme.com", SchemaVersion: v}
			prev[i] = i - 1
		}
		path, _ := writeChain(t, events, prev)
		s, err := OpenFile(path, OpenOptions{SchemaVersion: tc.process})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := EraseUser(context.Background(), s, "alice@acme.com", "salt", "carol@acme.com", nil, EraseScope{Unlabeled: true}); err != nil {
			t.Fatalf("%s: EraseUser: %v", tc.name, err)
		}
		records := readRecords(t, path)
		for i, r := range records {
			if r.SchemaVersion != tc.want {
				t.Errorf("%s: record %d version %d, want %d", tc.name, i, r.SchemaVersion, tc.want)
			}
		}
		if err := s.Verify(context.Background()); err != nil {
			t.Errorf("%s: Verify after rewrite: %v", tc.name, err)
		}
		if s.Version() != tc.want && tc.want == SchemaVersion2 {
			t.Errorf("%s: stream version %d after the rewrite, want 2", tc.name, s.Version())
		}
	}
	path := filepath.Join(t.TempDir(), "future.log")
	line, _ := json.Marshal(map[string]any{"type": "artifact.loaded", "timestamp": "2026-12-08T10:00:00Z", "schema_version": 3, "hash": "a"})
	if err := os.WriteFile(path, append(line, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := OpenFile(path, OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := EraseUser(context.Background(), s, "alice@acme.com", "salt", "carol@acme.com", nil, EraseScope{Unlabeled: true}); !errors.Is(err, ErrConfig) {
		t.Errorf("rewrite of a v3 file: %v, want a refusal", err)
	}
}

// The in-memory sink hashes and verifies a v2 event under SHA-384.
//
// Spec: §8.6
func TestMemory_V2Event(t *testing.T) {
	t.Parallel()
	m := NewMemory()
	_ = m.Append(context.Background(), Event{Type: EventArtifactLoaded, SchemaVersion: SchemaVersion2})
	_ = m.Append(context.Background(), Event{Type: EventArtifactLoaded, SchemaVersion: SchemaVersion2})
	if got := m.Events(); len(got[1].Hash) != 96 || len(got[1].PrevHash) != 96 {
		t.Fatalf("memory v2 hash digits %d, link digits %d", len(got[1].Hash), len(got[1].PrevHash))
	}
	if err := m.Verify(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// The tombstone is the 96-digit SHA-384 form.
//
// Spec: §8.5
func TestTombstone_SHA384(t *testing.T) {
	t.Parallel()
	got := Tombstone("alice@acme.com", "salt")
	if !strings.HasPrefix(got, "redacted-") || len(got) != len("redacted-")+96 {
		t.Fatalf("Tombstone = %q, want redacted- and 96 digits", got)
	}
}

// Spec: §8.6 — a check of a file that does not exist finds nothing, a file
// that cannot be read is an error, and a stream with no file destination
// reports nothing.
func TestCheck_MissingUnreadableAndNoFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	missing := &FileSink{path: filepath.Join(dir, "absent.log")}
	if r, err := missing.Check(context.Background()); err != nil || len(r.Regressions) != 0 {
		t.Errorf("missing file: %v, %v", r, err)
	}
	unreadable := &FileSink{path: dir}
	if _, err := unreadable.Check(context.Background()); err == nil || errors.Is(err, ErrChainBroken) {
		t.Errorf("directory: %v, want a read error", err)
	}
	s, err := Open(context.Background(), "stdout", OpenOptions{Stdout: &writeRecorder{}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	if r, err := s.Check(context.Background()); err != nil || len(r.Regressions) != 0 {
		t.Errorf("stream without a file: %v, %v", r, err)
	}
}

// Spec: §8.6 (Audit schema version), §13.12 — a process asks for version 2
// under PODIUM_AUDIT_SCHEMA=2 or the cnsa2 profile, and a value the setting
// refuses is refused under either profile.
func TestProcessSchema(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		raw   string
		cnsa2 bool
		want  int
		err   bool
	}{
		{"", false, 0, false},
		{"", true, SchemaVersion2, false},
		{"2", false, SchemaVersion2, false},
		{"2", true, SchemaVersion2, false},
		{"1", true, 0, true},
	} {
		got, err := ProcessSchema(tc.raw, tc.cnsa2)
		if got != tc.want || (err != nil) != tc.err {
			t.Errorf("ProcessSchema(%q, %v) = %d, %v", tc.raw, tc.cnsa2, got, err)
		}
	}
}
