// Package yamlsafe decodes YAML through gopkg.in/yaml.v3 and returns an
// error where the decoder would panic.
//
// yaml.v3 recovers only the panics it raises for its own errors and re-panics
// every other one. A document that is valid YAML can still make it panic with
// a runtime error: a mapping or a sequence used as a key in a mapping that
// also holds a merge key (<<) is hashed as a map key inside the merge code,
// and the hash panics. Every decode of YAML in this module goes through this
// package, so such a document fails its decode with an error that the caller
// maps to its own refusal, instead of ending the process. The check in
// yamlsafe_test.go fails when production code calls yaml.Unmarshal,
// yaml.NewDecoder, or Node.Decode directly.
//
// Spec: §4.1 (Unparseable manifests), §7.5.2
package yamlsafe

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log"
	"runtime"
	"runtime/debug"
	"strings"

	"gopkg.in/yaml.v3"
)

// ErrUnprocessable reports a document that made the YAML decoder panic. The
// document does not parse, so the caller refuses it as it refuses any other
// document that does not parse.
var ErrUnprocessable = errors.New("yaml: the decoder cannot process the document")

// Unmarshal decodes data into out as yaml.Unmarshal does. A panic inside the
// decoder, or inside an UnmarshalYAML method it calls, returns an error that
// wraps ErrUnprocessable.
func Unmarshal(data []byte, out any) (err error) {
	defer recoverDecode(&err, decodeSite{what: "unmarshal", bytes: len(data), out: out})
	return yaml.Unmarshal(data, out)
}

// Decode decodes n into out as n.Decode does. A panic inside the decoder, or
// inside an UnmarshalYAML method it calls, returns an error that wraps
// ErrUnprocessable.
func Decode(n *yaml.Node, out any) (err error) {
	site := decodeSite{what: "decode", line: -1, out: out}
	if n != nil {
		site.line = n.Line
	}
	defer recoverDecode(&err, site)
	return n.Decode(out)
}

// Documents decodes the successive documents of the stream in data into outs,
// in order, as successive Decode calls of a yaml.Decoder do. It stops at the
// first error and returns how many documents it decoded before it, with that
// error: io.EOF when the stream holds fewer documents than outs, the
// decoder's own error for a document that does not parse, and an error that
// wraps ErrUnprocessable for a document that made the decoder panic.
func Documents(data []byte, outs ...any) (int, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	for i, out := range outs {
		if err := decodeDocument(dec, i, out); err != nil {
			return i, err
		}
	}
	return len(outs), nil
}

// EachDocument reads the documents of the stream in data in turn, each into
// one yaml.Node that the next document replaces, and calls fn with the index
// and the node of each. It returns nil at the end of the stream, the error of
// the first document that does not parse or that makes the decoder panic
// (wrapping ErrUnprocessable), and the first error of fn, and reads no
// further. A single node is live at a time, so the memory the walk holds is
// bounded by the largest document, whatever the number of documents.
func EachDocument(data []byte, fn func(index int, doc *yaml.Node) error) error {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	for i := 0; ; i++ {
		doc = yaml.Node{}
		if err := decodeDocument(dec, i, &doc); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if err := fn(i, &doc); err != nil {
			return err
		}
	}
}

// decodeDocument decodes the next document of dec into out, the index-th of
// its stream, and recovers a panic of the decoder as Unmarshal does.
func decodeDocument(dec *yaml.Decoder, index int, out any) (err error) {
	defer recoverDecode(&err, decodeSite{what: "document", index: index, out: out})
	return dec.Decode(out)
}

// decodeSite names a decode for the log line of a recovered panic. Its fields
// are read before the decode runs, so formatting it after a panic reads no
// value the panic may have left invalid, such as the line of a nil node.
type decodeSite struct {
	what  string
	bytes int
	line  int
	index int
	out   any
}

// String renders the site for the log line. Formatting ints and the dynamic
// type of out cannot panic.
func (s decodeSite) String() string {
	if s.what == "unmarshal" {
		return fmt.Sprintf("unmarshal of %d bytes into %T", s.bytes, s.out)
	}
	if s.what == "document" {
		return fmt.Sprintf("decode of document %d of a stream into %T", s.index+1, s.out)
	}
	if s.line < 0 {
		return fmt.Sprintf("decode of a nil node into %T", s.out)
	}
	return fmt.Sprintf("decode of the node at line %d into %T", s.line, s.out)
}

// modulePrefix is the import-path prefix of this module's packages.
const modulePrefix = "github.com/lennylabs/podium/"

// recoverDecode turns a panic of the decode it is deferred in into an error.
// An Unmarshal or a Decode leaves no state behind, so the caller can go on
// after it. A yaml.Decoder keeps its parser state after a panic, which is why
// Documents stops at the first error and never reads the stream further.
//
// Every recovered panic is logged in one line that names the decode and the
// panic value, so an operator sees which document failed. A document that
// makes yaml.v3 itself panic needs nothing more, and a layer of many such
// files must not fill the log with stack dumps. A panic that starts in this
// module's code, such as a nil dereference in an UnmarshalYAML method, is a
// defect whose error alone reads as "invalid memory address" in a layer
// author's rejection reason, so its stack follows the line. The returned
// error, which reaches clients, carries no stack text. Nothing in this
// function can panic again while the first panic is being recovered.
func recoverDecode(err *error, site decodeSite) {
	r := recover()
	if r == nil {
		return
	}
	if panicStartsInModule() {
		log.Printf("yamlsafe: the YAML decoder panicked in the %s: %v\n%s", site, r, debug.Stack())
	} else {
		log.Printf("yamlsafe: the YAML decoder panicked in the %s: %v", site, r)
	}
	*err = fmt.Errorf("%w: %v", ErrUnprocessable, r)
}

// panicStartsInModule reports whether the panic being recovered started in
// this module's code. It finds the deepest runtime.gopanic on the stack, which
// is the original panic: yaml.v3 re-panics a runtime error from its own
// deferred handler, which adds a later gopanic above the frames of the
// first. Below it, it skips the frames of the standard library, so a defect
// of ours that panics inside a standard-library call, such as strings.Repeat
// with a negative count or reflect.Value.SetInt on a value that cannot be
// set, is still ours, and decides on the first remaining frame: this module,
// including a command's package main, is ours, and anything else, such as
// yaml.v3, is not.
func panicStartsInModule() bool {
	pcs := make([]uintptr, 128)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	var stack []string
	for {
		f, more := frames.Next()
		stack = append(stack, f.Function)
		if !more {
			break
		}
	}
	origin := -1
	for i, fn := range stack {
		if fn == "runtime.gopanic" {
			origin = i
		}
	}
	if origin < 0 {
		// Unreachable: the only caller runs inside a deferred recover of a
		// panic, so runtime.gopanic is on the stack.
		return false
	}
	for _, fn := range stack[origin+1:] {
		if standardLibrary(fn) {
			continue
		}
		return strings.HasPrefix(fn, modulePrefix) || strings.HasPrefix(fn, "main.")
	}
	// Unreachable: a panic recovered by a deferred call of this package has
	// the frame of Unmarshal, Decode, or decodeDocument below it, which is
	// not in the standard library.
	return false
}

// standardLibrary reports whether the function name fn belongs to a package
// of the standard library, whose import path has no dot in its first
// element, such as runtime, strings, reflect, or encoding/json. A command's
// package main has no dot either and is not the standard library.
func standardLibrary(fn string) bool {
	if strings.HasPrefix(fn, "main.") {
		return false
	}
	first := fn
	if i := strings.IndexByte(first, '/'); i >= 0 {
		first = first[:i]
	} else if i := strings.IndexByte(first, '.'); i >= 0 {
		first = first[:i]
	}
	return !strings.Contains(first, ".")
}
