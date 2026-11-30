package duration

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Spec: §13.12 — a Go duration is read as time.ParseDuration reads it,
// except that a sum of terms beyond the range of a time.Duration is refused
// rather than wrapped, as the SDKs refuse it.
func TestParse(t *testing.T) {
	t.Parallel()
	accepted := map[string]time.Duration{
		"0":                      0,
		"-0":                     0,
		"+5s":                    5 * time.Second,
		"1h30m":                  90 * time.Minute,
		".5h1.5m":                31*time.Minute + 30*time.Second,
		"9223372036854775807ns":  1<<63 - 1,
		"-9223372036854775808ns": -1 << 63,
		"-4611686018427387904ns4611686018427387904ns": -1 << 63,
		"2562047h47m16.854775807s":                    1<<63 - 1,
	}
	for in, want := range accepted {
		got, err := Parse(in)
		if err != nil || got != want {
			t.Errorf("Parse(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	refused := []string{
		"",
		"24",
		"1d",
		" 1h",
		"3000000h",
		"9223372036854775808ns",
		"9223372036854775808ns9223372036854775808ns",
		"9223372036854775808ns9223372036854775808ns1h",
		"-9223372036854775808ns9223372036854775808ns",
		"4611686018427387904ns4611686018427387904ns9223372036854775808ns",
		"2562047h47m16.854775808s2562047h47m16.854775808s",
	}
	for _, in := range refused {
		if got, err := Parse(in); err == nil {
			t.Errorf("Parse(%q) = %v, want an error", in, got)
		}
	}
}

// Spec: §13.12 — time.ParseDuration wraps the sum that Parse refuses, so
// the test above pins a difference rather than a value both refuse.
func TestParse_RefusesWhatTimeParseDurationWraps(t *testing.T) {
	t.Parallel()
	const wrapped = "9223372036854775808ns9223372036854775808ns1h"
	if d, err := time.ParseDuration(wrapped); err != nil || d != time.Hour {
		t.Fatalf("time.ParseDuration(%q) = %v, %v; the wrap this package guards against is gone", wrapped, d, err)
	}
}

// Spec: §13.12 — every production reader of a Go duration parses it through
// Parse, so no setting reads a wrapped sum.
func TestParse_IsTheOnlyDurationParser(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "..")
	for _, dir := range []string{"pkg", "cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			if filepath.ToSlash(filepath.Dir(path)) == "../../internal/duration" {
				return nil
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if strings.Contains(string(src), "time.ParseDuration(") {
				t.Errorf("%s calls time.ParseDuration; parse a Go duration with duration.Parse", path)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
