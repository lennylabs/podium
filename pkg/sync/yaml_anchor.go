package sync

import (
	"errors"
	"fmt"
	"slices"

	"gopkg.in/yaml.v3"

	"github.com/lennylabs/podium/internal/yamlsafe"
)

// ErrYAMLAnchor reports a sync.yaml or sync.lock that holds a YAML anchor or
// alias. The error that wraps it names the line and the anchor.
var ErrYAMLAnchor = errors.New("YAML anchors and aliases are not accepted; write each value out in full")

// parseStateYAML parses a sync.yaml or sync.lock body into its document node
// and refuses the body when any node of it carries an anchor or is an alias.
//
// yaml.v3 parses an alias into a node that points at the anchored node,
// without copying it, so the parse and this check are linear in the size of
// the body. Every later step expands aliases: a struct decode copies each
// aliased value, a walk that follows aliases visits it once per alias, and a
// write of the decoded value writes each copy out. A body of a few kilobytes
// with nested aliases therefore cost minutes of CPU and wrote hundreds of
// megabytes, and yaml.v3's alias limit counts nodes rather than bytes, so it
// did not bound the cost. The check runs before any of those steps, so no
// reader of these files follows an alias.
//
// Spec: §7.5.2 (YAML anchors and aliases), §7.5.3
func parseStateYAML(data []byte) (*yaml.Node, error) {
	var doc yaml.Node
	if err := yamlsafe.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	if err := refuseAnchors(&doc); err != nil {
		return nil, err
	}
	if err := refuseLaterAnchors(data); err != nil {
		return nil, err
	}
	return &doc, nil
}

// refuseLaterAnchors refuses an anchor or an alias in a document after the
// first. The readers decode the first document alone, so a later document
// holds nothing they read; the rule still covers it, so a file holds no
// anchor anywhere a reader of the stream could reach. yaml.v3 reads the
// documents in turn and stops at the first that does not parse, and so does
// this check, so a later document that does not parse ends it and does not
// refuse the file. The documents are read one at a time by yaml.v3's own
// scanner, so every line break it reads (LF, CR, NEL, LS, and PS) separates
// documents here as it does there, and the memory the check holds is that of
// one document, whatever the number of documents.
//
// Spec: §7.5.2 (YAML anchors and aliases)
func refuseLaterAnchors(data []byte) error {
	var refused error
	// The walk stops at a document that does not parse, which ends the
	// check without refusing the file, so its error is not returned.
	_ = yamlsafe.EachDocument(data, func(index int, doc *yaml.Node) error {
		if index == 0 {
			return nil
		}
		refused = refuseAnchors(doc)
		return refused
	})
	return refused
}

// decodeStateYAML decodes a sync.yaml or sync.lock body into out after
// parseStateYAML accepts it. An empty body leaves out unchanged, as
// yaml.Unmarshal does.
func decodeStateYAML(data []byte, out any) error {
	doc, err := parseStateYAML(data)
	if err != nil {
		return err
	}
	return decodeDocument(doc, out)
}

// decodeDocument decodes a parsed document node into out. A document with no
// content, which an empty body parses to, leaves out unchanged.
func decodeDocument(doc *yaml.Node, out any) error {
	if doc.Kind == 0 {
		return nil
	}
	return yamlsafe.Decode(doc, out)
}

// refuseAnchors returns an error that wraps ErrYAMLAnchor for the first node,
// in document order, that carries an anchor or is an alias. The walk follows
// Content and never Alias, so it visits each parsed node once, and an alias
// to a node that encloses it, which yaml.v3 parses into a cycle, ends the walk
// at the alias. The walk is iterative, so a deeply nested body cannot exhaust
// the stack. An alias names an anchor that precedes it in the body, so on a
// parsed document the walk meets the anchor first; the alias arm covers a
// node tree that a caller built by hand.
func refuseAnchors(doc *yaml.Node) error {
	stack := []*yaml.Node{doc}
	for len(stack) > 0 {
		n := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if n.Kind == yaml.AliasNode {
			return fmt.Errorf("line %d: alias *%s: %w", n.Line, n.Value, ErrYAMLAnchor)
		}
		if n.Anchor != "" {
			return fmt.Errorf("line %d: anchor &%s: %w", n.Line, n.Anchor, ErrYAMLAnchor)
		}
		for _, c := range slices.Backward(n.Content) {
			stack = append(stack, c)
		}
	}
	return nil
}
