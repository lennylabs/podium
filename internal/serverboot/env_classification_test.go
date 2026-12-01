package serverboot

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// envNameLiteral matches a string literal that is exactly a PODIUM_* name.
var envNameLiteral = regexp.MustCompile(`^PODIUM_[A-Z0-9_]+$`)

// registryEnvSources are the packages whose code reads the registry's
// environment: the boot sequence and the registry-side packages it wires.
var registryEnvSources = []string{
	".",
	"../../pkg/tracing",
	"../../pkg/audit",
	"../../pkg/identity",
	"../../pkg/scim",
	"../../pkg/registry/server",
}

// Spec: §13.12 — every PODIUM_* variable the registry names is classified:
// in the security class, under the number rule, or exempt with a reason.
// The scan reads the source rather than the lists, so a variable added to
// the code and to no list fails here.
func TestEnvClassification_EveryVariable(t *testing.T) {
	classified := map[string]bool{"PODIUM_WEBHOOK_RETRY_BACKOFF": true}
	for _, name := range securityEnvs {
		classified[name] = true
	}
	for _, e := range intEnvs {
		classified[e.name] = true
	}
	for _, name := range durationEnvs {
		classified[name] = true
	}
	for name, reason := range exemptEnvs {
		if strings.TrimSpace(reason) == "" {
			t.Errorf("%s is exempt with no reason", name)
		}
		classified[name] = true
	}
	found := map[string]string{}
	fset := token.NewFileSet()
	for _, dir := range registryEnvSources {
		paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range paths {
			if strings.HasSuffix(path, "_test.go") {
				continue
			}
			src, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			file, err := parser.ParseFile(fset, path, src, 0)
			if err != nil {
				t.Fatal(err)
			}
			ast.Inspect(file, func(n ast.Node) bool {
				lit, ok := n.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return true
				}
				if v, err := strconv.Unquote(lit.Value); err == nil && envNameLiteral.MatchString(v) {
					found[v] = fset.Position(lit.Pos()).String()
				}
				return true
			})
		}
	}
	if len(found) < 50 {
		t.Fatalf("the scan found %d variables; it reads the wrong directories", len(found))
	}
	for name, at := range found {
		if !classified[name] {
			t.Errorf("%s (%s) is neither in the security class, under the number rule, nor exempt", name, at)
		}
	}
	for _, name := range securityEnvs {
		if _, exempt := exemptEnvs[name]; exempt {
			t.Errorf("%s is both in the security class and exempt", name)
		}
	}
}
