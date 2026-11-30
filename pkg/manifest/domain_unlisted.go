package manifest

import (
	"errors"
	"fmt"
	"sort"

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
// key whose value is not a plain scalar tagged !!bool. YAML 1.2 tags true
// and false, in their lower, title, and upper case forms, as !!bool; yes, no,
// a quoted value, a number, and null carry another tag, and a quoted or block
// scalar that carries an explicit !!bool tag is refused by its style.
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
		// An explicit !!bool tag on a quoted or block scalar decodes as a
		// boolean, but §4.5.1 admits only a plain true or false, so the
		// spelling an author sees and the value the registry reads agree.
		if v.Style&(yaml.DoubleQuotedStyle|yaml.SingleQuotedStyle|yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
			return fmt.Errorf("%w: it holds a quoted or block scalar", ErrDomainUnlistedNotBool)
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

// domainFields are the keys §4.5.1 defines at the top level of a DOMAIN.md
// frontmatter, and discoveryFields the §4.5.5 overrides it admits under
// discovery.
var (
	domainFields    = map[string]bool{"unlisted": true, "description": true, "include": true, "exclude": true, "discovery": true}
	discoveryFields = map[string]bool{
		"max_depth": true, "fold_below_artifacts": true, "fold_passthrough_chains": true, "notable_count": true,
		"target_response_tokens": true, "featured": true, "deprioritize": true, "keywords": true,
	}
)

// DomainUnknownFields returns the frontmatter keys of a DOMAIN.md that §4.5.1
// does not define, sorted, with a key under discovery written as
// discovery.<key>. A misspelled key such as Unlisted parses and sets nothing,
// so the caller warns about it rather than refusing the file. It returns nil
// for a file that does not parse, which the unparseable rule reports instead.
//
// Spec: §4.5.1 (A DOMAIN.md that does not parse)
func DomainUnknownFields(src []byte) []string {
	if _, err := ParseDomain(src); err != nil {
		return nil
	}
	fm, _, err := SplitFrontmatter(src)
	if err != nil {
		return nil
	}
	var doc yaml.Node
	if err := yamlsafe.Unmarshal(fm, &doc); err != nil || doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		return nil
	}
	found := map[string]bool{}
	collectUnknown(resolveAlias(doc.Content[0]), domainFields, "", found)
	out := make([]string, 0, len(found))
	for k := range found {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// collectUnknown adds to found each key of the mapping m, and of every
// mapping m merges, that known does not hold, prefixed with prefix. The
// discovery mapping at the top level is checked against discoveryFields.
func collectUnknown(m *yaml.Node, known map[string]bool, prefix string, found map[string]bool) {
	if m.Kind != yaml.MappingNode {
		return
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		k, v := m.Content[i], resolveAlias(m.Content[i+1])
		if isMergeKey(k) {
			sources := []*yaml.Node{v}
			if v.Kind == yaml.SequenceNode {
				sources = v.Content
			}
			for _, src := range sources {
				collectUnknown(resolveAlias(src), known, prefix, found)
			}
			continue
		}
		key := resolveAlias(k).Value
		if !known[key] {
			found[prefix+key] = true
			continue
		}
		if prefix == "" && key == "discovery" {
			collectUnknown(v, discoveryFields, "discovery.", found)
		}
	}
}
