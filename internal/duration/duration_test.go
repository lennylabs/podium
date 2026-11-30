package duration

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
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
// Parse, so no setting reads a wrapped sum. The check reads the syntax of
// each file, so an aliased or dot import of time and a method value such as
// f := time.ParseDuration are found as a call is.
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
			lines, err := parseDurationUses(src)
			if err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
			for _, line := range lines {
				t.Errorf("%s:%d uses time.ParseDuration; parse a Go duration with duration.Parse", path, line)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

// Spec: §13.12 — the check above finds each form of a use.
func TestParseDurationUses(t *testing.T) {
	t.Parallel()
	for src, want := range map[string]int{
		"package p\nimport \"time\"\nvar d, _ = time.ParseDuration(\"1s\")\n":      1,
		"package p\nimport tm \"time\"\nvar d, _ = tm.ParseDuration(\"1s\")\n":     1,
		"package p\nimport \"time\"\nvar f = time.ParseDuration\n":                 1,
		"package p\nimport . \"time\"\nvar d, _ = ParseDuration(\"1s\")\n":         1,
		"package p\nimport \"time\"\nvar d = time.Second\n":                        0,
		"package p\nimport other \"example.com/x\"\nvar f = other.ParseDuration\n": 0,
	} {
		lines, err := parseDurationUses([]byte(src))
		if err != nil || len(lines) != want {
			t.Errorf("%q: %v, %v; want %d uses", src, lines, err, want)
		}
	}
}

// parseDurationUses returns the lines of src that name time.ParseDuration,
// through any name the file imports time under.
func parseDurationUses(src []byte) ([]int, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "", src, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	names, dot := map[string]bool{}, false
	for _, imp := range f.Imports {
		if imp.Path.Value != `"time"` {
			continue
		}
		switch {
		case imp.Name == nil:
			names["time"] = true
		case imp.Name.Name == ".":
			dot = true
		default:
			names[imp.Name.Name] = true
		}
	}
	var lines []int
	selected := map[*ast.Ident]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.SelectorExpr:
			selected[x.Sel] = true
			if id, ok := x.X.(*ast.Ident); ok && names[id.Name] && x.Sel.Name == "ParseDuration" {
				lines = append(lines, fset.Position(x.Pos()).Line)
			}
		case *ast.Ident:
			if dot && x.Name == "ParseDuration" && !selected[x] {
				lines = append(lines, fset.Position(x.Pos()).Line)
			}
		}
		return true
	})
	return lines, nil
}
