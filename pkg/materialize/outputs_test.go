package materialize

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/adapter"
)

func writeRecordFile(t *testing.T, dest, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dest, ".podium"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dest, filepath.FromSlash(OutputRecordPath)), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Spec: §6.6.2 (Output record, Unreadable record, Valid units) — an absent
// record is nil, a record that does not parse or has another version is
// unreadable, and each unit whose path breaks the recorded-path rule, is
// not portable, or is reserved in folded form is left out and returned.
func TestReadOutputRecord(t *testing.T) {
	t.Parallel()
	if rec, _, err := ReadOutputRecord(t.TempDir()); rec != nil || err != nil {
		t.Fatalf("absent = %v, %v", rec, err)
	}
	for _, body := range []string{"{", `{"version":2,"units":[]}`, `{"version":1,"units":[],"x":1}`} {
		dest := t.TempDir()
		writeRecordFile(t, dest, body)
		if _, _, err := ReadOutputRecord(dest); !errors.Is(err, ErrRecordUnreadable) {
			t.Errorf("%q = %v", body, err)
		}
	}
	bad := []string{"../x", "/abs", "a/../../x", `a\b`, ".git/HEAD", ".podium/sync.lock", "GIT~1/index", "\u200c.git/HEAD", ".POD\u200cIUM/sync.lock", "con/x"}
	var units []string
	for _, p := range bad {
		units = append(units, `{"kind":"file","path":"`+strings.ReplaceAll(p, `\`, `\\`)+`","id":"a","reserved":false}`)
	}
	units = append(units, `{"kind":"file","path":"ok/x","id":"a","reserved":true}`, `{"kind":"link","path":"k","id":"a","reserved":false}`,
		`{"kind":"file","path":"n","id":"","reserved":false}`, `{"kind":"entry","path":".mcp.json","id":"a","reserved":false}`)
	dest := t.TempDir()
	writeRecordFile(t, dest, `{"version":1,"units":[`+strings.Join(units, ",")+`]}`)
	rec, invalid, err := ReadOutputRecord(dest)
	if err != nil || len(rec.Units) != 1 || rec.Units[0].Path != "ok/x" || !rec.Units[0].Reserved || len(invalid) != len(bad)+3 {
		t.Fatalf("record = %+v, invalid %d, %v", rec, len(invalid), err)
	}
}

// Spec: §6.6.2 (Reservation, Release) — written units replace an ID's units
// and take equal units of other IDs, a dropped ID leaves the record, and a
// reserved ID's units stay reserved; the record round-trips.
func TestOutputRecord_ApplyAndWrite(t *testing.T) {
	t.Parallel()
	rec := &OutputRecord{Units: []Unit{fileUnit("a", "x/1"), fileUnit("b", "y/1"), dirUnit("c", "z"), {Kind: UnitFile, Path: "w/1", ID: "d", Reserved: true}}}
	rec.Apply(RecordUpdate{Written: map[string][]Unit{"a": {fileUnit("", "x/2")}, "e": {fileUnit("e", "W/1")}}, Dropped: []string{"b"}, Reserved: []string{"c"}})
	got := map[string]Unit{}
	for _, u := range rec.Units {
		got[u.ID+" "+u.Path] = u
	}
	if len(rec.Units) != 3 || !got["c z"].Reserved || got["a x/2"].ID != "a" || got["e W/1"].Reserved {
		t.Fatalf("record = %+v", rec.Units)
	}
	if ids := rec.IDs(); strings.Join(ids, ",") != "a,c,e" || len(rec.UnitsOf("c")) != 1 || (*OutputRecord)(nil).UnitsOf("a") != nil {
		t.Fatalf("ids = %v", ids)
	}
	dest := t.TempDir()
	if err := WriteOutputRecord(dest, rec); err != nil {
		t.Fatal(err)
	}
	back, invalid, err := ReadOutputRecord(dest)
	if err != nil || len(invalid) != 0 || len(back.Units) != 3 {
		t.Fatalf("round trip = %+v, %v, %v", back, invalid, err)
	}
	if err := WriteOutputRecord(dest, &OutputRecord{}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dest, filepath.FromSlash(OutputRecordPath))); !strings.Contains(string(b), `"units": []`) {
		t.Fatalf("empty record = %s", b)
	}
}

// Spec: §6.6.2 (Recorded paths and removal) — a removal deletes the
// recorded regular files, removes the named entries and inject blocks of
// the ID from shared files, prunes only empty directories, keeps a file the
// record does not list with its directory, and deletes nothing through a
// symbolic link or outside the destination.
func TestRemoveUnits(t *testing.T) {
	t.Parallel()
	dest := t.TempDir()
	write := func(rel, body string) {
		t.Helper()
		p := filepath.Join(dest, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("skills/pay/SKILL.md", "x")
	write("skills/pay/scripts/run.sh", "x")
	write("docs/a/ARTIFACT.md", "x")
	write("docs/a/user-notes.md", "mine")
	if err := Write(dest, []adapter.File{
		{Path: ".mcp.json", Op: adapter.OpMergeJSON, Content: []byte(`{"mcpServers":{"db":{"command":"x"}},"x-podium":{"ops/x":["mcpServers","db"]}}`)},
		{Path: ".codex/config.toml", Op: adapter.OpInject, Key: "ops/x", Content: []byte("[mcp_servers.db]\ncommand = \"x\"\n")},
	}); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	write2 := filepath.Join(outside, "victim")
	if err := os.WriteFile(write2, []byte("v"), 0o644); err != nil {
		t.Fatal(err)
	}
	linked := runtime.GOOS != "windows" && os.Symlink(outside, filepath.Join(dest, "out")) == nil
	units := []Unit{
		dirUnit("ops/x", "skills/pay"), fileUnit("ops/x", "skills/pay/SKILL.md"), fileUnit("ops/x", "skills/pay/scripts/run.sh"),
		dirUnit("ops/x", "docs/a"), fileUnit("ops/x", "docs/a/ARTIFACT.md"),
		{Kind: UnitEntry, Path: ".mcp.json", Entry: "mcpServers.db", ID: "ops/x"},
		{Kind: UnitEntry, Path: ".codex/config.toml", Entry: "mcp_servers.db", ID: "ops/x"},
	}
	if linked {
		units = append(units, fileUnit("ops/x", "out/victim"))
	}
	failed, err := RemoveUnits(dest, units, func() error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dest, "skills")); !os.IsNotExist(err) {
		t.Errorf("skills/ not pruned: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(dest, "docs/a/user-notes.md")); string(b) != "mine" {
		t.Error("an unlisted file was removed")
	}
	if b, _ := os.ReadFile(filepath.Join(dest, ".mcp.json")); strings.Contains(string(b), "db") {
		t.Errorf(".mcp.json = %s", b)
	}
	if b, _ := os.ReadFile(filepath.Join(dest, ".codex/config.toml")); strings.Contains(string(b), "mcp_servers") {
		t.Errorf("config.toml = %s", b)
	}
	if b, _ := os.ReadFile(write2); string(b) != "v" {
		t.Error("a file outside the destination was removed")
	}
	if linked && len(failed) != 1 {
		t.Errorf("failed = %v", failed)
	}
	stop := errors.New("lost")
	if _, err := RemoveUnits(dest, units, func() error { return stop }); !errors.Is(err, stop) {
		t.Errorf("check = %v", err)
	}
}

// Spec: §6.6.2 (Release, Recorded paths and removal) — a release whose lock
// cannot be taken fails and removes nothing; a removal of a unit that is a
// symbolic link, or of a file in a directory the consumer cannot write, is
// reported and leaves the output in place; and WriteChecked writes nothing
// further once its check fails.
func TestReleaseAndRemoval_Failures(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("symbolic links and directory modes")
	}
	dest := t.TempDir()
	writeRecordFile(t, dest, `{"version":1,"units":[{"kind":"file","path":"a/link","id":"a","reserved":false}]}`)
	if err := os.Symlink(filepath.Join(dest, "target"), filepath.Join(dest, ".podium", "outputs.json.lock")); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := ReleaseOutput(context.Background(), dest, "a", 0); !errors.Is(err, ErrLockNotRegular) {
		t.Fatalf("release under a linked lock = %v", err)
	}
	if err := os.Remove(filepath.Join(dest, ".podium", "outputs.json.lock")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dest, "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dest, "a", "real"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real", filepath.Join(dest, "a", "link")); err != nil {
		t.Fatal(err)
	}
	failed, _, found, err := ReleaseOutput(context.Background(), dest, "a", 0)
	if err != nil || !found || len(failed) != 1 {
		t.Fatalf("release of a linked unit = %v, %v, %v", failed, found, err)
	}
	if os.Getuid() != 0 {
		ro := filepath.Join(dest, "ro")
		if err := os.MkdirAll(ro, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(ro, "f"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(ro, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(ro, 0o755) })
		if failed, err := RemoveUnits(dest, []Unit{fileUnit("b", "ro/f")}, nil); err != nil || len(failed) != 1 {
			t.Fatalf("a file in a read-only directory = %v, %v", failed, err)
		}
	}
	stop := errors.New("lost")
	err = WriteChecked(t.TempDir(), []adapter.File{{Path: "x", Content: []byte("x")}}, nil, func() error { return stop })
	if !errors.Is(err, stop) {
		t.Fatalf("WriteChecked = %v", err)
	}
}
