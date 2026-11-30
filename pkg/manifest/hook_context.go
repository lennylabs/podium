package manifest

import (
	"fmt"

	"gopkg.in/yaml.v3"
)

// HookContext decodes the frontmatter of an ARTIFACT.md source as a whole
// into the YAML data a MaterializationHook receives as the manifest (§6.6).
// The typed decode of ParseArtifact skips a key that no field defines, so
// frontmatter can parse while this decode fails under such a key: a mapping
// that has a sequence or a mapping as a key, gives a key twice, or merges a
// value that is not a mapping, or aliases that expand beyond the decoder's
// limit. A failure wraps ErrInvalidYAML. Ingest refuses an artifact whose
// frontmatter fails here, and the MCP server fails a load instead of running
// a hook without its manifest.
//
// Spec: §4.1 (Unparseable manifests), §6.6
func HookContext(src []byte) (map[string]any, error) {
	fm, _, err := SplitFrontmatter(src)
	if err != nil {
		return nil, err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(fm, &doc); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidYAML, err)
	}
	// A collection key is refused before the map decode, because yaml.v3
	// panics with an unhashable key in a mapping that also holds a merge
	// key, rather than returning its "invalid map key" error.
	if err := scalarKeys(&doc); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidYAML, err)
	}
	m := map[string]any{}
	if err := yaml.Unmarshal(fm, &m); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidYAML, err)
	}
	return m, nil
}

// scalarKeys returns an error for the first mapping key in the tree of n that
// is a sequence or a mapping, or an alias to one. It walks each node where the
// document defines it and does not follow aliases, so it visits every mapping
// once.
func scalarKeys(n *yaml.Node) error {
	if n.Kind == yaml.MappingNode {
		for i := 0; i < len(n.Content); i += 2 {
			if k := resolveAlias(n.Content[i]); k.Kind == yaml.SequenceNode || k.Kind == yaml.MappingNode {
				return fmt.Errorf("line %d: a mapping key is a sequence or a mapping", n.Content[i].Line)
			}
		}
	}
	for _, c := range n.Content {
		if err := scalarKeys(c); err != nil {
			return err
		}
	}
	return nil
}
