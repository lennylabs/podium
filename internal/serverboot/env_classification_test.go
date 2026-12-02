package serverboot

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// envNameLiteral matches a string literal that is exactly a PODIUM_* name.
var envNameLiteral = regexp.MustCompile(`^PODIUM_[A-Z0-9_]+$`)

// registryEnvFiles lists the non-test Go files of every package of this
// module that the podium-server binary links, as `go list -deps` reports
// them, and the `podium serve` command files of cmd/podium, which set the
// server's variables from their flags. The rest of cmd/podium is client
// code, whose variables the registry process does not read.
func registryEnvFiles(t *testing.T) []string {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	modOut, err := exec.Command("go", "list", "-m").Output()
	if err != nil {
		t.Fatalf("go list -m: %v", err)
	}
	module := strings.TrimSpace(string(modOut))
	cmd := exec.Command("go", "list", "-deps", "-f", "{{.ImportPath}}|{{.Dir}}|{{join .GoFiles \",\"}}", "./cmd/podium-server")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list -deps: %v", err)
	}
	var files []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		parts := strings.SplitN(line, "|", 3)
		if len(parts) != 3 || (parts[0] != module && !strings.HasPrefix(parts[0], module+"/")) {
			continue
		}
		for _, f := range strings.Split(parts[2], ",") {
			if f != "" {
				files = append(files, filepath.Join(parts[1], f))
			}
		}
	}
	serve, err := filepath.Glob(filepath.Join(root, "cmd", "podium", "serve*.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range serve {
		if !strings.HasSuffix(f, "_test.go") {
			files = append(files, f)
		}
	}
	return files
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
	for _, path := range registryEnvFiles(t) {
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
