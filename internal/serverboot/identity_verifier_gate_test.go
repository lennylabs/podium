package serverboot

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"slices"
	"strings"
	"testing"
)

// callSites returns, for each name in names, the enclosing function of every
// call to it in the package's non-test source. A name is matched as a plain
// function call (requireOrganization(...)) or as a selector call
// (server.WithIdentityVerifier(...)).
func callSites(t *testing.T, names ...string) map[string][]string {
	t.Helper()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	sites := map[string][]string{}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				var callee string
				switch f := call.Fun.(type) {
				case *ast.Ident:
					callee = f.Name
				case *ast.SelectorExpr:
					callee = f.Sel.Name
				}
				if slices.Contains(names, callee) {
					sites[callee] = append(sites[callee], fn.Name.Name)
				}
				return true
			})
		}
	}
	return sites
}

// Spec: §6.3.3 — run takes every consumer of the caller identity from one
// gate, so every identity provider, the current ones and any added later, is
// wrapped by the expected-organization check on the meta-tool server, the
// layer endpoint, and the admin gate alike. The test reads the package source:
// a provider case that installs its own verifier with
// server.WithIdentityVerifier, wraps it with requireOrganization itself, or
// builds a layer resolver from an ungated verifier adds a call site outside the
// gate and fails it.
func TestIdentityVerifierInstalledThroughOneGate(t *testing.T) {
	sites := callSites(t, "WithIdentityVerifier", "requireOrganization", "gateIdentityVerifier",
		"layerCallerResolver", "layerIdentityResolver")
	want := map[string][]string{
		"WithIdentityVerifier":  {"gateIdentityVerifier"},
		"requireOrganization":   {"gateIdentityVerifier"},
		"gateIdentityVerifier":  {"run"},
		"layerIdentityResolver": {"gateIdentityVerifier"},
		// layerIdentityResolver is the swallowing form of layerCallerResolver
		// and builds on it.
		"layerCallerResolver": {"layerIdentityResolver", "gateIdentityVerifier"},
	}
	for name, w := range want {
		got := slices.Sorted(slices.Values(sites[name]))
		w = slices.Sorted(slices.Values(w))
		if !slices.Equal(got, w) {
			t.Errorf("calls to %s are in %v, want exactly %v", name, got, w)
		}
	}
}
