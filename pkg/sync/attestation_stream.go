package sync

import (
	"bytes"
	"errors"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// This file holds the checks that keep the Go readers of a sync.yaml in
// agreement: ReadAttestationBlock walks the yaml.Node of the file, and
// podium-mcp decodes the file into SyncConfig and reads the block from
// Defaults (ReadConfigFile, Defaults.AttestationBlock). A file that the two
// would read apart, or that yaml.v3 reads otherwise than the file reads, is
// refused by both through ReadAttestationBlock and CheckRepeatedKeys, and
// the SDKs refuse it as well (§7.6.3).

// byteOrderMarks are the marks of the encodings yaml.v3 reads, each of
// which it strips once at the start of a stream.
var byteOrderMarks = []string{"\xef\xbb\xbf", "\xff\xfe", "\xfe\xff"}

// errDocumentStart is the parser error of yaml.v3 for content that follows
// a document with no "---" before it (parserc.go,
// yaml_parser_parse_document_start). yaml.v3 exports no error type for it,
// so checkStream matches the text, which a yaml.v3 upgrade could change; the
// vectors document-root-then-text, document-root-then-key, and
// document-after-end-marker fail if the match stops refusing them.
const errDocumentStart = "did not find expected <document start>"

// checkStream refuses a sync.yaml stream that yaml.v3 reads otherwise than
// the file reads:
//
//   - a stream that begins with a second byte order mark. yaml.v3 strips the
//     first mark, skips a second one as though it began a line, and then
//     misreads the columns after it: a later top-level key loses its first
//     character, so a file of two marks, "x: 1", and a defaults key reads no
//     defaults and drops the block that the file holds rather than
//     refusing it.
//   - a first document that more content follows with no "---" before it,
//     such as "{}\ndefaults: ...". yaml.Unmarshal reads the first document
//     alone, so the defaults would be dropped; the next document of such a
//     stream does not parse.
//
// Spec: §7.5.2 (defaults.attestation), §7.6.3
func checkStream(data []byte) error {
	for _, m := range byteOrderMarks {
		if bytes.HasPrefix(data, []byte(m+m)) {
			return errors.New("the file begins with a second byte order mark")
		}
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var first, next yaml.Node
	if err := dec.Decode(&first); err != nil {
		// The caller's own parse of the file reports it.
		return nil
	}
	if err := dec.Decode(&next); err != nil && strings.Contains(err.Error(), errDocumentStart) {
		return errors.New("content follows the first document with no document start marker (---)")
	}
	return nil
}

// keyForm refuses a mapping key, in any mapping of the document, that the
// node walk and the struct decode read as two names: an alias, which the
// walk reads as the anchor name and the decode as the value it names
// ("x: &k defaults\n*k : ..."), and a scalar tagged !!binary, which the
// walk reads as written and the decode as its base64 decoding. seen guards
// against alias cycles.
//
// Spec: §7.5.2 (defaults.attestation), §7.6.3
func keyForm(n *yaml.Node, seen map[*yaml.Node]bool) error {
	if n == nil || seen[n] {
		return nil
	}
	seen[n] = true
	if n.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := n.Content[i]
			if k.Kind == yaml.AliasNode {
				return fmt.Errorf("key *%s is an alias", k.Value)
			}
			if k.Kind == yaml.ScalarNode && k.Tag == "!!binary" {
				return fmt.Errorf("key %q is tagged !!binary", k.Value)
			}
		}
	}
	for _, c := range n.Content {
		if err := keyForm(c, seen); err != nil {
			return err
		}
	}
	return keyForm(n.Alias, seen)
}
