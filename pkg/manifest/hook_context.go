package manifest

import (
	"fmt"

	"gopkg.in/yaml.v3"
)

// HookContext decodes the frontmatter of an ARTIFACT.md source as a whole
// into YAML data, the decode that the manifest a MaterializationHook receives
// starts from (§6.6). The typed decode of ParseArtifact skips a key that no
// field defines, so frontmatter can parse while this decode fails under such
// a key: a mapping that has a sequence, a mapping, or a null as a key, gives
// a key twice, holds two keys whose decoded values print alike, such as 1
// and 0x1, or merges a value that is not a mapping, a tag the decoder cannot
// apply, an anchor whose value contains an alias to itself, or aliases that
// expand beyond the decoder's limit. A failure wraps ErrInvalidYAML. Ingest
// refuses an artifact whose frontmatter fails here.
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
	// The keys are checked before the map decode. yaml.v3 panics on a
	// collection key in a mapping that also holds a merge key, rather than
	// returning its "invalid map key" error, and it drops a null key and lets
	// the later of two keys that decode alike replace the earlier without an
	// error, so a hook would read a value the document does not show.
	if err := checkKeys(&doc); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidYAML, err)
	}
	m := map[string]any{}
	if err := yaml.Unmarshal(fm, &m); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidYAML, err)
	}
	return m, nil
}

// HookManifest returns the manifest a MaterializationHook receives for the
// package whose root documents are artifactMD and skillMD (§6.6): the
// frontmatter decoded by HookContext, with each field that §4.3.4 resolves
// for a skill replaced by the value the consumer acts on, which can come from
// SKILL.md metadata or differ from what a merge key in ARTIFACT.md supplies.
// A resolved field with no value is absent. The resolution is the one
// ResolveArtifact gives the adapters, so a hook reads the values the
// materialized output carries.
//
// Spec: §6.6, §4.3.4
func HookManifest(artifactMD, skillMD []byte) (map[string]any, error) {
	m, err := HookContext(artifactMD)
	if err != nil {
		return nil, err
	}
	a, err := ResolveArtifact(artifactMD, skillMD)
	if err != nil || a.Type != TypeSkill {
		// ResolveArtifact parses the bytes HookContext decoded, so the
		// error branch runs only if the two decoders disagree; the
		// frontmatter is then the manifest as decoded.
		return m, nil
	}
	for key, v := range resolvedSkillFields(a) {
		if v == nil {
			delete(m, key)
			continue
		}
		m[key] = v
	}
	return m, nil
}

// resolvedSkillFields returns the version and every metadata-eligible field
// of a resolved skill as YAML data, with nil for a field that has no value.
func resolvedSkillFields(a *Artifact) map[string]any {
	str := func(s string) any {
		if s == "" {
			return nil
		}
		return s
	}
	list := func(l []string) any {
		if len(l) == 0 {
			return nil
		}
		out := make([]any, len(l))
		for i, s := range l {
			out[i] = s
		}
		return out
	}
	fields := map[string]any{
		"version":           str(a.Version),
		"when_to_use":       list(a.WhenToUse),
		"tags":              list(a.Tags),
		"sensitivity":       str(string(a.Sensitivity)),
		"search_visibility": str(string(a.SearchVisibility)),
		"deprecated":        nil,
		"replaced_by":       str(a.ReplacedBy),
		"release_notes":     str(a.ReleaseNotes),
		"invocation":        str(string(a.Invocation)),
	}
	if a.Deprecated {
		fields["deprecated"] = true
	}
	return fields
}

// checkKeys returns an error for the first mapping key in the tree of n that
// the map decode of HookContext would refuse, drop, or merge with another: a
// sequence or a mapping, or an alias to one, a null, a key whose tag the
// decoder cannot apply, and two keys of one mapping whose decoded values
// print alike. A merge key (<<) is left to the decoder. It walks each node
// where the document defines it and does not follow aliases, so it visits
// every mapping once.
func checkKeys(n *yaml.Node) error {
	if n.Kind == yaml.MappingNode {
		seen := map[string]bool{}
		for i := 0; i < len(n.Content); i += 2 {
			line := n.Content[i].Line
			k := resolveAlias(n.Content[i])
			if k.Kind == yaml.SequenceNode || k.Kind == yaml.MappingNode {
				return fmt.Errorf("line %d: a mapping key is a sequence or a mapping", line)
			}
			switch k.ShortTag() {
			case "!!merge":
				continue
			case "!!null":
				return fmt.Errorf("line %d: a mapping key is null", line)
			}
			var v any
			if err := k.Decode(&v); err != nil {
				return fmt.Errorf("line %d: a mapping key does not decode: %v", line, err)
			}
			id := fmt.Sprint(v)
			if seen[id] {
				return fmt.Errorf("line %d: two keys of one mapping decode to %q", line, id)
			}
			seen[id] = true
		}
	}
	for _, c := range n.Content {
		if err := checkKeys(c); err != nil {
			return err
		}
	}
	return nil
}
