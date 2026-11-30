package manifest

import (
	"errors"
	"fmt"

	"gopkg.in/yaml.v3"

	"github.com/lennylabs/podium/internal/yamlsafe"
)

// ErrDomainUnlistedNotBool reports a DOMAIN.md whose unlisted key holds a
// value other than a YAML boolean, such as the quoted string "true", the
// number 1, or an empty value. The decoder converts some of those to a Go
// bool and refuses others, so without the check an author's intent to hide a
// subtree could decode as false and list it.
//
// Spec: §4.5.1 (A DOMAIN.md that does not parse)
var ErrDomainUnlistedNotBool = errors.New("manifest: DOMAIN.md unlisted is not a boolean")

// checkDomainUnlisted returns ErrDomainUnlistedNotBool when the frontmatter's
// root mapping, or a mapping it merges through a << key, carries an unlisted
// key whose value is not a scalar tagged !!bool. YAML 1.2 tags true and
// false, in their lower, title, and upper case forms, as !!bool; yes, no, a
// quoted value, a number, and null carry another tag.
//
// Spec: §4.5.1 (A DOMAIN.md that does not parse)
func checkDomainUnlisted(frontmatter []byte) error {
	var doc yaml.Node
	if err := yamlsafe.Unmarshal(frontmatter, &doc); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidYAML, err)
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		return nil
	}
	return unlistedIsBool(resolveAlias(doc.Content[0]))
}

// unlistedIsBool checks the unlisted key of the mapping m and of every
// mapping m merges. A node that is not a mapping is left to the decoder,
// which refuses it.
func unlistedIsBool(m *yaml.Node) error {
	if m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		k, v := m.Content[i], resolveAlias(m.Content[i+1])
		if isMergeKey(k) {
			sources := []*yaml.Node{v}
			if v.Kind == yaml.SequenceNode {
				sources = v.Content
			}
			for _, src := range sources {
				if err := unlistedIsBool(resolveAlias(src)); err != nil {
					return err
				}
			}
			continue
		}
		key := resolveAlias(k)
		if key.Kind != yaml.ScalarNode || key.ShortTag() != "!!str" || key.Value != "unlisted" {
			continue
		}
		if v.Kind != yaml.ScalarNode || v.ShortTag() != "!!bool" {
			return fmt.Errorf("%w: it holds a value tagged %s", ErrDomainUnlistedNotBool, nodeTag(v))
		}
	}
	return nil
}

// nodeTag names the kind of n for the error message: its short tag for a
// scalar, and the collection kind otherwise.
func nodeTag(n *yaml.Node) string {
	switch n.Kind {
	case yaml.MappingNode:
		return "!!map"
	case yaml.SequenceNode:
		return "!!seq"
	}
	return n.ShortTag()
}
