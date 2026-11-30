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
	"errors"
	"fmt"
	"log"
	"runtime/debug"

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
	defer recoverDecode(&err, func() string { return fmt.Sprintf("unmarshal of %d bytes into %T", len(data), out) })
	return yaml.Unmarshal(data, out)
}

// Decode decodes n into out as n.Decode does. A panic inside the decoder, or
// inside an UnmarshalYAML method it calls, returns an error that wraps
// ErrUnprocessable.
func Decode(n *yaml.Node, out any) (err error) {
	defer recoverDecode(&err, func() string { return fmt.Sprintf("decode of the node at line %d into %T", n.Line, out) })
	return n.Decode(out)
}

// recoverDecode turns a panic of the decode it is deferred in into an error.
// yaml.v3 leaves no state behind a decode, so the caller can go on after it.
//
// The panic can also come from a defect in one of this module's UnmarshalYAML
// methods, such as a nil dereference, whose error alone reads as "invalid
// memory address" in a layer author's rejection reason. The stack is logged
// on the process that decoded, with what the decode was, so an operator or a
// developer can tell the two apart; the returned error carries no stack text,
// because it reaches clients. context is called only on a panic.
func recoverDecode(err *error, context func() string) {
	if r := recover(); r != nil {
		log.Printf("yamlsafe: the YAML decoder panicked in the %s: %v\n%s", context(), r, debug.Stack())
		*err = fmt.Errorf("%w: %v", ErrUnprocessable, r)
	}
}
