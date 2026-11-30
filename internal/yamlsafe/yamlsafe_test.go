package yamlsafe

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// mergeWithMappingKey is valid YAML that makes yaml.v3 panic with a runtime
// error: the mapping {a: b} is a key of a mapping that also holds a merge
// key, and the merge code hashes every key of that mapping.
const mergeWithMappingKey = "x: &s {a: 1}\ndefaults:\n  <<: *s\n  ? {a: b}\n"

// target is a struct the documents decode into, so the merge runs in the
// decoder's struct path, where yaml.v3 does not refuse the key first.
type target struct {
	Defaults struct {
		A int `yaml:"a"`
	} `yaml:"defaults"`
}

// Spec: §4.1 (Unparseable manifests), §7.5.2 — a document that makes the
// decoder panic fails Unmarshal and Decode with ErrUnprocessable, and a
// document the decoder refuses on its own keeps its own error.
func TestUnmarshalAndDecode_PanicIsAnError(t *testing.T) {
	t.Parallel()
	var out target
	err := Unmarshal([]byte(mergeWithMappingKey), &out)
	if !errors.Is(err, ErrUnprocessable) || !strings.Contains(err.Error(), "unhashable") {
		t.Fatalf("Unmarshal = %v, want ErrUnprocessable naming the runtime error", err)
	}

	var n yaml.Node
	if err := Unmarshal([]byte(mergeWithMappingKey), &n); err != nil {
		t.Fatalf("Unmarshal into a node = %v, want nil: a node holds the keys without hashing them", err)
	}
	if err := Decode(&n, &out); !errors.Is(err, ErrUnprocessable) {
		t.Fatalf("Decode = %v, want ErrUnprocessable", err)
	}

	err = Unmarshal([]byte("a: [unclosed\n"), &out)
	if err == nil || errors.Is(err, ErrUnprocessable) {
		t.Fatalf("Unmarshal of invalid YAML = %v, want the decoder's own error", err)
	}
	if err := Unmarshal([]byte("defaults: {a: 2}\n"), &out); err != nil || out.Defaults.A != 2 {
		t.Fatalf("Unmarshal = %v, %+v, want defaults.a 2", err, out)
	}
}

// panicking is a type whose UnmarshalYAML decodes its node through Decode,
// as the UnmarshalYAML methods of this module do.
type panicking struct{ inner target }

func (p *panicking) UnmarshalYAML(n *yaml.Node) error { return Decode(n, &p.inner) }

// Spec: §4.1 (Unparseable manifests) — a panic inside an UnmarshalYAML
// method, here a nested Decode, reaches the caller of the outer Unmarshal as
// ErrUnprocessable.
func TestUnmarshal_PanicInsideAnUnmarshaler(t *testing.T) {
	t.Parallel()
	var out struct {
		Field panicking `yaml:"field"`
	}
	doc := "field:\n  x: &s {a: 1}\n  defaults:\n    <<: *s\n    ? {a: b}\n"
	if err := Unmarshal([]byte(doc), &out); !errors.Is(err, ErrUnprocessable) {
		t.Fatalf("Unmarshal = %v, want ErrUnprocessable", err)
	}
}

// nilDeref is a type whose UnmarshalYAML dereferences a nil pointer, as a
// defect in one of this module's methods would.
type nilDeref struct{}

func (*nilDeref) UnmarshalYAML(*yaml.Node) error {
	var p *target
	p.Defaults.A = 1
	return nil
}

// stdlibPanic is a type whose UnmarshalYAML panics inside a standard-library
// call, as a defect of ours can: f is that call.
type stdlibPanic struct{ f func() }

func (p *stdlibPanic) UnmarshalYAML(*yaml.Node) error {
	p.f()
	return nil
}

// Spec: §4.1 (Unparseable manifests) — a defect of ours that panics inside a
// standard-library call, strings.Repeat with a negative count or
// reflect.Value.SetInt on a value that cannot be set, is logged with its
// stack, as a panic in our own frame is. The test captures the standard
// logger, so it does not run in parallel.
func TestRecoveredPanicInTheStandardLibraryIsOurs(t *testing.T) {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	for name, f := range map[string]func(){
		"strings.Repeat":       func() { _ = strings.Repeat("x", -1) },
		"reflect.Value.SetInt": func() { reflect.ValueOf(1).SetInt(2) },
	} {
		buf.Reset()
		out := stdlibPanic{f: f}
		if err := Unmarshal([]byte("a: 1\n"), &out); !errors.Is(err, ErrUnprocessable) {
			t.Fatalf("%s: Unmarshal = %v, want ErrUnprocessable", name, err)
		}
		if !strings.Contains(buf.String(), "goroutine ") || !strings.Contains(buf.String(), "yamlsafe_test.go:") {
			t.Errorf("%s: log carries no stack:\n%s", name, buf.String())
		}
	}
	if standardLibrary("main.run") || !standardLibrary("encoding/json.Unmarshal") || standardLibrary("gopkg.in/yaml%2ev3.(*decoder).merge") {
		t.Error("standardLibrary misclassifies main, encoding/json, or yaml.v3")
	}
}

// holder holds a nilDeref field, so the log names a type of this package.
type holder struct {
	Field nilDeref `yaml:"field"`
}

// Spec: §4.1 (Unparseable manifests) — every recovered panic is logged in one
// line that names the decode and the panic value. A panic that starts in this
// module's code, a defect in an UnmarshalYAML method, adds its stack; a
// document that makes yaml.v3 panic logs the line alone, so a layer of many
// such files does not fill the log. The returned error, which reaches
// clients, carries no stack. The test captures the standard logger, so it
// does not run in parallel.
func TestRecoveredPanicIsLoggedWithItsStack(t *testing.T) {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	doc := "field: {a: 1}\n"
	err := Unmarshal([]byte(doc), &holder{})
	if !errors.Is(err, ErrUnprocessable) || !strings.Contains(err.Error(), "invalid memory address") {
		t.Fatalf("Unmarshal = %v, want ErrUnprocessable naming the nil dereference", err)
	}
	if strings.Contains(err.Error(), "goroutine") || strings.Contains(err.Error(), ".go:") {
		t.Errorf("the returned error carries stack text: %v", err)
	}
	logged := buf.String()
	for _, want := range []string{
		fmt.Sprintf("yamlsafe: the YAML decoder panicked in the unmarshal of %d bytes into *yamlsafe.holder", len(doc)),
		"invalid memory address",
		"goroutine ",
		"yamlsafe_test.go:",
	} {
		if !strings.Contains(logged, want) {
			t.Errorf("log does not contain %q:\n%s", want, logged)
		}
	}
	if n := strings.Count(logged, "yamlsafe: the YAML decoder panicked"); n != 1 {
		t.Errorf("the panic was logged %d times, want once", n)
	}

	buf.Reset()
	if err := Unmarshal([]byte(mergeWithMappingKey), &target{}); !errors.Is(err, ErrUnprocessable) {
		t.Fatalf("Unmarshal = %v, want ErrUnprocessable", err)
	}
	want := fmt.Sprintf("yamlsafe: the YAML decoder panicked in the unmarshal of %d bytes into *yamlsafe.target: runtime error: hash of unhashable type", len(mergeWithMappingKey))
	if !strings.Contains(buf.String(), want) {
		t.Errorf("log does not contain %q:\n%s", want, buf.String())
	}
	if n := strings.Count(buf.String(), "\n"); n != 1 || strings.Contains(buf.String(), "goroutine ") {
		t.Errorf("a panic inside yaml.v3 logged %d lines, want the one line without a stack:\n%s", n, buf.String())
	}

	buf.Reset()
	var m map[string]any
	if err := Decode(nil, &m); !errors.Is(err, ErrUnprocessable) {
		t.Fatalf("Decode of a nil node = %v, want ErrUnprocessable", err)
	}
	if want := "yamlsafe: the YAML decoder panicked in the decode of a nil node into *map[string]interface {}"; !strings.Contains(buf.String(), want) {
		t.Errorf("log does not contain %q:\n%s", want, buf.String())
	}

	buf.Reset()
	if _, err := Documents([]byte("{}\n---\n"+mergeWithMappingKey), &target{}, &target{}); !errors.Is(err, ErrUnprocessable) {
		t.Fatalf("Documents = %v, want ErrUnprocessable", err)
	}
	if want := "yamlsafe: the YAML decoder panicked in the decode of document 2 of a stream into *yamlsafe.target"; !strings.Contains(buf.String(), want) {
		t.Errorf("log does not contain %q:\n%s", want, buf.String())
	}
}

// Spec: §4.1 (Unparseable manifests), §7.5.2 — the alias and depth limits of
// yaml.v3 refuse an expanding alias document and a deeply nested document
// with an error of their own rather than a panic, so these documents need
// no recovery. The test fails if a yaml.v3 upgrade drops the limits.
func TestUnmarshal_DecoderLimitsAreErrors(t *testing.T) {
	t.Parallel()
	var laughs strings.Builder
	laughs.WriteString("a0: &a0 [x, x, x, x, x, x, x, x, x]\n")
	for i := 1; i < 9; i++ {
		prev := "*a" + strconv.Itoa(i-1)
		laughs.WriteString("a" + strconv.Itoa(i) + ": &a" + strconv.Itoa(i) + " [" +
			strings.Repeat(prev+", ", 8) + prev + "]\n")
	}
	deep := strings.Repeat("[", 20000) + strings.Repeat("]", 20000)
	for name, doc := range map[string]string{"aliases": laughs.String(), "depth": deep} {
		var out any
		err := Unmarshal([]byte(doc), &out)
		if err == nil || errors.Is(err, ErrUnprocessable) {
			t.Errorf("%s: Unmarshal = %v, want the decoder's own limit error", name, err)
		}
	}
}

// yamlLibraries are the import paths of the Go YAML decoders. Only
// gopkg.in/yaml.v3 is wrapped by this package; production code imports no
// other.
var yamlLibraries = map[string]bool{
	"gopkg.in/yaml.v2":         true,
	"gopkg.in/yaml.v3":         true,
	"go.yaml.in/yaml/v2":       true,
	"go.yaml.in/yaml/v3":       true,
	"go.yaml.in/yaml/v4":       true,
	"sigs.k8s.io/yaml":         true,
	"github.com/ghodss/yaml":   true,
	"github.com/goccy/go-yaml": true,
	"github.com/invopop/yaml":  true,
}

// sourceFile is one parsed production file.
type sourceFile struct {
	path string
	file *ast.File
}

// Spec: §4.1 (Unparseable manifests), §7.5.2 — every production decode of
// YAML goes through this package, so no reader of a manifest or a
// configuration file can be ended by a decoder panic. The check fails on a
// call of yaml.Unmarshal or yaml.NewDecoder, on an import of another YAML
// library, and on a Decode call in a package that imports yaml.v3 whose
// receiver is not a package name or a NewDecoder of another package, such as
// json.NewDecoder(r).Decode.
func TestYAMLDecodesGoThroughThisPackage(t *testing.T) {
	t.Parallel()
	pkgs := parseProductionFiles(t, filepath.Join("..", ".."), []string{"pkg", "cmd", "internal"})
	yamlFiles := 0
	for dir, files := range pkgs {
		usesYAML := false
		for _, f := range files {
			if checkImports(t, f) {
				usesYAML = true
				yamlFiles++
			}
		}
		if !usesYAML {
			continue
		}
		for _, f := range files {
			checkDecodeCalls(t, dir, f)
		}
	}
	if yamlFiles == 0 {
		t.Fatal("no production file imports gopkg.in/yaml.v3; the scan read the wrong tree")
	}
}

// parseProductionFiles parses the non-test Go files under each of dirs below
// root, keyed by package directory. This package's own files are left out.
func parseProductionFiles(t *testing.T, root string, dirs []string) map[string][]sourceFile {
	t.Helper()
	fset := token.NewFileSet()
	self, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	pkgs := map[string][]sourceFile{}
	for _, d := range dirs {
		err := filepath.WalkDir(filepath.Join(root, d), func(path string, e fs.DirEntry, err error) error {
			if err != nil || e.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			if abs, _ := filepath.Abs(filepath.Dir(path)); abs == self {
				return nil
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			f, err := parser.ParseFile(fset, path, src, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			pkgs[filepath.Dir(path)] = append(pkgs[filepath.Dir(path)], sourceFile{path: path, file: f})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return pkgs
}

// checkImports reports a YAML library other than yaml.v3 and a selector of
// yaml.Unmarshal or yaml.NewDecoder, and returns whether f imports yaml.v3.
func checkImports(t *testing.T, f sourceFile) bool {
	t.Helper()
	name := ""
	for _, imp := range f.file.Imports {
		p, _ := strconv.Unquote(imp.Path.Value)
		if !isYAMLLibrary(p) {
			continue
		}
		if p != "gopkg.in/yaml.v3" {
			t.Errorf("%s imports %s; decode YAML with internal/yamlsafe, which wraps gopkg.in/yaml.v3", f.path, p)
			continue
		}
		name = "yaml"
		if imp.Name != nil {
			name = imp.Name.Name
		}
	}
	if name == "" {
		return false
	}
	ast.Inspect(f.file, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if id, ok := sel.X.(*ast.Ident); ok && id.Name == name && (sel.Sel.Name == "Unmarshal" || sel.Sel.Name == "NewDecoder") {
			t.Errorf("%s uses %s.%s; decode with yamlsafe.Unmarshal, or yamlsafe.Documents for a stream", f.path, name, sel.Sel.Name)
		}
		return true
	})
	return true
}

// isYAMLLibrary reports whether path is a Go YAML library or a package of one.
func isYAMLLibrary(path string) bool {
	for lib := range yamlLibraries {
		if path == lib || strings.HasPrefix(path, lib+"/") {
			return true
		}
	}
	return false
}

// checkDecodeCalls reports each Decode selector of f whose receiver can be a
// yaml.Node or a yaml.Decoder.
func checkDecodeCalls(t *testing.T, dir string, f sourceFile) {
	t.Helper()
	imported := map[string]bool{}
	for _, imp := range f.file.Imports {
		p, _ := strconv.Unquote(imp.Path.Value)
		if isYAMLLibrary(p) {
			continue
		}
		name := p[strings.LastIndex(p, "/")+1:]
		if imp.Name != nil {
			name = imp.Name.Name
		}
		imported[name] = true
	}
	ast.Inspect(f.file, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Decode" {
			return true
		}
		if id, ok := sel.X.(*ast.Ident); ok && imported[id.Name] {
			return true
		}
		if call, ok := sel.X.(*ast.CallExpr); ok {
			if fn, ok := call.Fun.(*ast.SelectorExpr); ok && fn.Sel.Name == "NewDecoder" {
				if id, ok := fn.X.(*ast.Ident); ok && imported[id.Name] {
					return true
				}
			}
		}
		t.Errorf("%s calls Decode in package %s, which imports gopkg.in/yaml.v3; decode a yaml.Node with yamlsafe.Decode", f.path, dir)
		return true
	})
}

// Spec: §7.5.2 (defaults.attestation) — Documents decodes the documents of a
// stream in order, reports how many decoded, and returns ErrUnprocessable for
// a document that makes the decoder panic, io.EOF past the last document, and
// the decoder's own error for a document that does not parse.
func TestDocuments_DecodesTheStreamInOrder(t *testing.T) {
	t.Parallel()
	var a, b target
	n, err := Documents([]byte("defaults: {a: 1}\n---\ndefaults: {a: 2}\n"), &a, &b)
	if n != 2 || err != nil || a.Defaults.A != 1 || b.Defaults.A != 2 {
		t.Fatalf("Documents = %d, %v, %+v, %+v, want both documents", n, err, a, b)
	}

	n, err = Documents([]byte("defaults: {a: 1}\n"), &a, &b)
	if n != 1 || !errors.Is(err, io.EOF) {
		t.Fatalf("Documents of one document = %d, %v, want 1, io.EOF", n, err)
	}

	n, err = Documents([]byte("defaults: {a: 1}\n---\n"+mergeWithMappingKey), &a, &b)
	if n != 1 || !errors.Is(err, ErrUnprocessable) {
		t.Fatalf("Documents with a panicking second document = %d, %v, want 1, ErrUnprocessable", n, err)
	}

	n, err = Documents([]byte("a: [unclosed\n"), &a)
	if n != 0 || err == nil || errors.Is(err, ErrUnprocessable) {
		t.Fatalf("Documents of invalid YAML = %d, %v, want 0 and the decoder's own error", n, err)
	}
}

// Spec: §7.5.2 (YAML anchors and aliases) — EachDocument hands each document
// of the stream to fn in order, splitting documents on every line break
// yaml.v3 reads, and stops with nil at the end of the stream, with the
// decoder's error at a document that does not parse, and with fn's error.
func TestEachDocument_WalksTheStream(t *testing.T) {
	t.Parallel()
	keys := func(data string) ([]string, error) {
		var got []string
		err := EachDocument([]byte(data), func(i int, doc *yaml.Node) error {
			key := ""
			if len(doc.Content) > 0 && len(doc.Content[0].Content) > 0 {
				key = doc.Content[0].Content[0].Value
			}
			got = append(got, strconv.Itoa(i)+":"+key)
			return nil
		})
		return got, err
	}
	for _, br := range []string{"\n", "\r", "\r\n", "\u0085", " ", " "} {
		got, err := keys("a: 1" + br + "---" + br + "b: 2" + br)
		if err != nil || strings.Join(got, ",") != "0:a,1:b" {
			t.Errorf("break %q: %v, %v; want both documents", br, got, err)
		}
	}
	if got, err := keys(""); err != nil || len(got) != 0 {
		t.Errorf("an empty stream: %v, %v", got, err)
	}
	got, err := keys("a: 1\n---\nb: [\n---\nc: 3\n")
	if err == nil || strings.Join(got, ",") != "0:a" {
		t.Errorf("a document that does not parse: %v, %v; want the first document and the decoder's error", got, err)
	}
	stop := errors.New("stop")
	calls := 0
	err = EachDocument([]byte("a: 1\n---\nb: 2\n---\nc: 3\n"), func(i int, _ *yaml.Node) error {
		calls++
		if i == 1 {
			return stop
		}
		return nil
	})
	if !errors.Is(err, stop) || calls != 2 {
		t.Errorf("fn's error: %v after %d calls; want stop after 2", err, calls)
	}
}

// Spec: §7.5.2 (YAML anchors and aliases) — EachDocument holds one document at
// a time: when fn sees the last of 200,000 documents, the live heap holds no
// table of the earlier ones. A table of one yaml.Node per document, as a
// count of document markers sized it before, holds tens of megabytes here.
//
// The test reads the process heap, so it does not run in parallel.
func TestEachDocument_HoldsOneDocument(t *testing.T) {
	const docs = 200_000
	data := []byte(strings.Repeat("---\nk: [a, b, c]\n", docs))
	var base, last runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&base)
	err := EachDocument(data, func(i int, _ *yaml.Node) error {
		if i == docs-1 {
			runtime.GC()
			runtime.ReadMemStats(&last)
		}
		return nil
	})
	if err != nil || last.HeapAlloc == 0 {
		t.Fatalf("EachDocument = %v; the last document was not reached", err)
	}
	if grew := int64(last.HeapAlloc) - int64(base.HeapAlloc); grew > 8<<20 {
		t.Errorf("the live heap grew by %d bytes over %d documents; want one document held at a time", grew, docs)
	}
}
