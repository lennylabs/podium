//go:build unix

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Spec: §6.6.2 (Recorded paths and removal) — a release whose recorded file
// is a symbolic link leaves it in place, names it on standard error, and
// exits 1.
func TestOutputReleaseCmd_OutputLeftInPlace(t *testing.T) {
	dest := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dest, ".podium"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dest, ".podium", "outputs.json"),
		[]byte(`{"version":1,"units":[{"kind":"file","path":"a/link","id":"a","reserved":false}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dest, "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/dev/null", filepath.Join(dest, "a", "link")); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := outputReleaseCmd([]string{"a", "--target", dest}, func(string) string { return "" }, &out, &errb); code != 1 || !strings.Contains(errb.String(), "left in place") {
		t.Fatalf("release = %d: %s", code, errb.String())
	}
	if _, err := os.Lstat(filepath.Join(dest, "a", "link")); err != nil {
		t.Fatalf("the link was removed: %v", err)
	}
}
