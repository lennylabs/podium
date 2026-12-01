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

// selectorText renders a selector expression such as gate.caller, and ""
// for any other expression.
func selectorText(e ast.Expr) string {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	x, ok := sel.X.(*ast.Ident)
	if !ok {
		return ""
	}
	return x.Name + "." + sel.Sel.Name
}

// runBody returns the body of the package's run function.
func runBody(t *testing.T) *ast.BlockStmt {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "serverboot.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range f.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == "run" && fn.Recv == nil {
			return fn.Body
		}
	}
	t.Fatal("serverboot.go declares no run function")
	return nil
}

// Spec: §6.3.3, §7.3.1, §4.7.2 — run wires the layer endpoint and the admin
// gate from the gate's own readings: the layer endpoint's WithIdentityResolver
// receives gate.caller, the admin gate's resolver is gate.identity, and gate is
// the result of gateIdentityVerifier. The test reads run's source, so passing
// any other function, such as a resolver built from the ungated verifier,
// fails it.
func TestRunWiresLayerEndpointFromGate(t *testing.T) {
	body := runBody(t)
	var resolverArgs, adminResolvers, gateSources []string
	ast.Inspect(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			if sel, ok := n.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "WithIdentityResolver" {
				arg := "<not a selector>"
				if len(n.Args) == 1 && selectorText(n.Args[0]) != "" {
					arg = selectorText(n.Args[0])
				}
				resolverArgs = append(resolverArgs, arg)
			}
		case *ast.AssignStmt:
			for i, lhs := range n.Lhs {
				id, ok := lhs.(*ast.Ident)
				if !ok || i >= len(n.Rhs) {
					continue
				}
				switch id.Name {
				case "layerIdentity":
					adminResolvers = append(adminResolvers, selectorText(n.Rhs[i]))
				case "gate":
					src := "<other>"
					if call, ok := n.Rhs[i].(*ast.CallExpr); ok {
						if fn, ok := call.Fun.(*ast.Ident); ok {
							src = fn.Name
						}
					}
					gateSources = append(gateSources, src)
				}
			}
		}
		return true
	})
	if !slices.Equal(resolverArgs, []string{"gate.caller"}) {
		t.Errorf("run passes %v to WithIdentityResolver, want exactly [gate.caller]", resolverArgs)
	}
	if !slices.Equal(adminResolvers, []string{"gate.identity"}) {
		t.Errorf("run assigns layerIdentity from %v, want exactly [gate.identity]", adminResolvers)
	}
	if !slices.Equal(gateSources, []string{"gateIdentityVerifier"}) {
		t.Errorf("run assigns gate from %v, want exactly [gateIdentityVerifier]", gateSources)
	}
}
