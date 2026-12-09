package outbound

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// staticExempt are the directories, relative to the module root, whose code
// may build outbound clients itself: this package, and the test harnesses,
// which drive servers rather than reach a peer.
var staticExempt = []string{
	"pkg/outbound",
	"internal/testharness",
	"internal/testpg",
	"internal/testenv",
}

// forbiddenTypes are the client types that only this package constructs,
// by import path and type name.
var forbiddenTypes = map[string]map[string]bool{
	"net/http":                {"Client": true, "Transport": true},
	"crypto/tls":              {"Config": true},
	"golang.org/x/crypto/ssh": {"ClientConfig": true},
	"net":                     {"Dialer": true},
}

// forbiddenRefs are the package-level clients that only this package uses.
var forbiddenRefs = map[string]map[string]bool{
	"net/http": {"DefaultClient": true, "DefaultTransport": true},
}

// forbiddenCalls are the functions that open an outbound connection outside
// a client this package builds.
var forbiddenCalls = map[string]map[string]bool{
	"net/http":                {"Get": true, "Post": true, "Head": true, "PostForm": true},
	"crypto/tls":              {"Dial": true, "DialWithDialer": true, "Client": true},
	"net":                     {"Dial": true, "DialTimeout": true},
	"golang.org/x/crypto/ssh": {"Dial": true, "NewClientConn": true},
	"net/smtp":                {"SendMail": true, "Dial": true, "NewClient": true},
	"github.com/lib/pq":       {"NewConnector": true},
}

// moduleRoot walks up from the working directory to the directory that
// holds go.mod.
func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod above the working directory")
		}
		dir = parent
	}
}

// Spec: §13.12 (TLS under cnsa2), §11 (Outbound policy tests) — no
// non-test file of the module outside this package and the test harnesses
// constructs an http.Client, an http.Transport, a tls.Config, an
// ssh.ClientConfig, or a net.Dialer, uses http.DefaultClient or
// http.DefaultTransport, or calls a function that opens a connection outside
// a client this package builds, so every outbound connection passes through
// the policy.
func TestStatic_NoOutboundClientOutsideThePolicy(t *testing.T) {
	root := moduleRoot(t)
	var findings []string
	for _, top := range []string{"cmd", "pkg", "internal"} {
		err := filepath.WalkDir(filepath.Join(root, top), func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(root, path)
			rel = filepath.ToSlash(rel)
			if d.IsDir() {
				for _, ex := range staticExempt {
					if rel == ex || strings.HasPrefix(rel, ex+"/") {
						return filepath.SkipDir
					}
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			findings = append(findings, scanFile(t, path, rel)...)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range findings {
		t.Error(f)
	}
}

// scanFile returns the findings of one file.
func scanFile(t *testing.T, path, rel string) []string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse %s: %v", rel, err)
	}
	imports := map[string]string{}
	for _, imp := range f.Imports {
		p, _ := strconv.Unquote(imp.Path.Value)
		name := p[strings.LastIndex(p, "/")+1:]
		if imp.Name != nil {
			name = imp.Name.Name
		}
		imports[name] = p
	}
	resolve := func(e ast.Expr) (string, string, bool) {
		sel, ok := e.(*ast.SelectorExpr)
		if !ok {
			return "", "", false
		}
		x, ok := sel.X.(*ast.Ident)
		if !ok {
			return "", "", false
		}
		p, ok := imports[x.Name]
		return p, sel.Sel.Name, ok
	}
	var out []string
	report := func(n ast.Node, what string) {
		out = append(out, rel+":"+strconv.Itoa(fset.Position(n.Pos()).Line)+": "+what)
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CompositeLit:
			if p, name, ok := resolve(n.Type); ok && forbiddenTypes[p][name] {
				report(n, "constructs "+p+"."+name)
			}
		case *ast.ValueSpec:
			if p, name, ok := resolve(n.Type); ok && forbiddenTypes[p][name] {
				report(n, "declares a "+p+"."+name)
			}
		case *ast.CallExpr:
			if id, ok := n.Fun.(*ast.Ident); ok && id.Name == "new" && len(n.Args) == 1 {
				if p, name, ok := resolve(n.Args[0]); ok && forbiddenTypes[p][name] {
					report(n, "allocates "+p+"."+name)
				}
			}
			p, name, ok := resolve(n.Fun)
			if !ok {
				return true
			}
			if forbiddenCalls[p][name] {
				report(n, "calls "+p+"."+name)
			}
			if p == "database/sql" && name == "Open" && len(n.Args) > 0 {
				if lit, ok := n.Args[0].(*ast.BasicLit); ok && lit.Value == `"postgres"` {
					report(n, `calls database/sql.Open with the postgres driver`)
				}
			}
		case *ast.SelectorExpr:
			if p, name, ok := resolve(n); ok && forbiddenRefs[p][name] {
				report(n, "uses "+p+"."+name)
			}
		}
		return true
	})
	return out
}

// Spec: §11 (Outbound policy tests) — the scanner finds each form it
// forbids, so a pass of the static test means none is present.
func TestScanFile_FindsEachForm(t *testing.T) {
	src := `package x

import (
	"crypto/tls"
	"database/sql"
	nethttp "net/http"
	"net"
	"net/smtp"

	"github.com/lib/pq"
	"golang.org/x/crypto/ssh"
)

var d net.Dialer

func f() {
	_ = &nethttp.Client{}
	_ = nethttp.Transport{}
	_ = &tls.Config{}
	_ = &ssh.ClientConfig{}
	_ = new(nethttp.Client)
	_ = nethttp.DefaultClient
	_ = nethttp.DefaultTransport
	_, _ = nethttp.Get("x")
	_, _ = tls.Dial("tcp", "x", nil)
	_, _ = net.Dial("tcp", "x")
	_ = smtp.SendMail("", nil, "", nil, nil)
	_, _ = pq.NewConnector("x")
	_, _ = sql.Open("postgres", "x")
	_, _ = sql.Open("sqlite3", "x")
}
`
	path := filepath.Join(t.TempDir(), "x.go")
	if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	got := scanFile(t, path, "x.go")
	if len(got) != 14 {
		t.Fatalf("findings = %d, want 14:\n%s", len(got), strings.Join(got, "\n"))
	}
}
