package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Spec: §6.6.2 (Release) — podium output release releases a recorded ID and
// exits 0, exits 1 for an ID the record does not list, and exits 2 for a
// usage error, an invalid PODIUM_LOCK_STALE_AFTER, and an unreadable record.
func TestOutputReleaseCmd(t *testing.T) {
	dest := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dest, ".podium"), 0o755); err != nil {
		t.Fatal(err)
	}
	rec := filepath.Join(dest, ".podium", "outputs.json")
	if err := os.WriteFile(rec, []byte(`{"version":1,"units":[{"kind":"file","path":"a/x","id":"a","reserved":true},{"kind":"file","path":".git/x","id":"a","reserved":false}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	env := func(string) string { return "" }
	run := func(getenv func(string) string, args ...string) (int, string) {
		var out, errb bytes.Buffer
		code := outputReleaseCmd(args, getenv, &out, &errb)
		return code, out.String() + errb.String()
	}
	if code, msg := run(env, "a", "--target", dest); code != 0 || !strings.Contains(msg, "released a") || !strings.Contains(msg, "recorded_path") {
		t.Fatalf("release = %d %s", code, msg)
	}
	if code, _ := run(env, "--target", dest, "a"); code != 1 {
		t.Fatalf("not listed = %d", code)
	}
	for _, args := range [][]string{{}, {"a"}, {"--target", dest}, {"a", "--target", dest, "b"}, {"a", "--nope"}} {
		if code, _ := run(env, args...); code != 2 {
			t.Errorf("%v = %d", args, code)
		}
	}
	if code, msg := run(func(string) string { return "1s" }, "a", "--target", dest); code != 2 || !strings.Contains(msg, "config.invalid") {
		t.Fatalf("stale after = %d %s", code, msg)
	}
	if err := os.WriteFile(rec, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _ := run(env, "a", "--target", dest); code != 2 {
		t.Fatalf("unreadable = %d", code)
	}
	if code := outputCmd(nil); code != 2 {
		t.Fatalf("no subcommand = %d", code)
	}
}
