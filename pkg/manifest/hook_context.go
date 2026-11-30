package manifest

import (
	"fmt"

	"gopkg.in/yaml.v3"
)

// HookContext decodes the frontmatter of an ARTIFACT.md source as a whole
// into YAML data, the decode that the manifest a MaterializationHook receives
// starts from (§6.6). The typed decode of ParseArtifact skips a key that no
// field defines, so frontmatter can parse while this decode fails under such
// a key: a mapping that has a sequence or a mapping as a key, gives a key
// twice, has two keys that decode to one key, such as 0.0 and -0.0, or
// merges a value that is not a mapping, a null top-level key, which the
// decode drops, a tag the decoder cannot apply, an anchor whose value
// contains an alias to itself, or aliases that expand beyond the decoder's
// limit. A null key below the top level is a key of its own and is kept. A failure wraps ErrInvalidYAML. Ingest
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
	// returning its "invalid map key" error, and it drops a null top-level
	// key and lets the later of two keys that decode to one key replace the
	// earlier without an error, so a hook would read a value the document
	// does not show.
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
// ResolveArtifact gives the adapters: ResolvePackage when the package
// resolves, and ParseArtifact of ARTIFACT.md alone otherwise. served is the
// version of the record the consumer serves, which sets version when the
// files declare none, such as a skill whose version the registry assigned.
//
// Spec: §6.6, §4.3.4
func HookManifest(artifactMD, skillMD []byte, served string) (map[string]any, error) {
	m, err := HookContext(artifactMD)
	if err != nil {
		return nil, err
	}
	// ParseArtifact decodes the bytes HookContext decoded, so ResolveArtifact
	// fails only if the two decoders disagree; the frontmatter is then the
	// manifest as decoded.
	if a, err := ResolveArtifact(artifactMD, skillMD); err == nil && a.Type == TypeSkill {
		for key, v := range resolvedSkillFields(a) {
			if v == nil {
				delete(m, key)
				continue
			}
			m[key] = v
		}
	}
	if _, ok := m["version"]; !ok && served != "" {
		m["version"] = served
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

// checkKeys returns an error for the first mapping key in doc that the map
// decode of HookContext would refuse, drop, or let replace another key. Every
// mapping refuses a key that is a sequence or a mapping, or an alias to one,
// and a key whose tag the decoder cannot apply. The keys are then compared as
// the decode produces them. The root mapping, and each mapping a merge key
// of a top-level mapping brings in, decode into the string-keyed top level,
// where a key is the string its scalar decodes to and a null key is dropped,
// so a null key is refused there. A mapping below the top level decodes its
// keys as Go values, where 1 and 1.0 stay apart, 0.0 and -0.0 are one key,
// and a null key is a key of its own, which the decode keeps. A merge key (<<)
// is left to the decoder. It walks each node where the document defines it
// and does not follow aliases, so it visits every mapping once.
func checkKeys(doc *yaml.Node) error {
	root := doc
	if root.Kind == yaml.DocumentNode && len(root.Content) > 0 {
		root = resolveAlias(root.Content[0])
	}
	top := map[*yaml.Node]bool{}
	collectTopLevel(root, top)
	return walkKeys(doc, root, top)
}

// collectTopLevel adds m, when it is a mapping, and every mapping that a merge
// key of m brings in, to top.
func collectTopLevel(m *yaml.Node, top map[*yaml.Node]bool) {
	if m.Kind != yaml.MappingNode || top[m] {
		return
	}
	top[m] = true
	for i := 0; i+1 < len(m.Content); i += 2 {
		if resolveAlias(m.Content[i]).ShortTag() != "!!merge" {
			continue
		}
		v := resolveAlias(m.Content[i+1])
		sources := []*yaml.Node{v}
		if v.Kind == yaml.SequenceNode {
			sources = v.Content
		}
		for _, src := range sources {
			collectTopLevel(resolveAlias(src), top)
		}
	}
}

// walkKeys checks the keys of every mapping in the tree of n.
func walkKeys(n, root *yaml.Node, top map[*yaml.Node]bool) error {
	if n.Kind == yaml.MappingNode {
		if top[n] {
			if err := mappingKeys(n, topLevelKey); err != nil {
				return err
			}
		}
		// A merge source of the root can also be reached below the top
		// level through an alias, so it meets both rules.
		if n != root {
			if err := mappingKeys(n, nestedKey); err != nil {
				return err
			}
		}
	}
	for _, c := range n.Content {
		if err := walkKeys(c, root, top); err != nil {
			return err
		}
	}
	return nil
}

// mappingKeys refuses a collection key in the mapping m and two of its keys
// that key decodes to one value. key returns the decoded key, or an error.
func mappingKeys(m *yaml.Node, key func(*yaml.Node) (any, error)) error {
	seen := map[any]bool{}
	for i := 0; i < len(m.Content); i += 2 {
		line := m.Content[i].Line
		k := resolveAlias(m.Content[i])
		if k.Kind == yaml.SequenceNode || k.Kind == yaml.MappingNode {
			return fmt.Errorf("line %d: a mapping key is a sequence or a mapping", line)
		}
		if k.ShortTag() == "!!merge" {
			continue
		}
		v, err := key(k)
		if err != nil {
			return fmt.Errorf("line %d: %v", line, err)
		}
		if seen[v] {
			return fmt.Errorf("line %d: two keys of one mapping decode to the key %v", line, v)
		}
		seen[v] = true
	}
	return nil
}

// topLevelKey decodes k as a key of the string-keyed top level. A null key is
// an error, because the decode drops it.
func topLevelKey(k *yaml.Node) (any, error) {
	if k.ShortTag() == "!!null" {
		return nil, fmt.Errorf("a top-level key is null")
	}
	var s string
	if err := k.Decode(&s); err != nil {
		return nil, fmt.Errorf("a mapping key does not decode: %v", err)
	}
	return s, nil
}

// nestedKey decodes k as a key of a mapping below the top level, with -0
// read as 0, because a Go map holds the two as one key.
func nestedKey(k *yaml.Node) (any, error) {
	var v any
	if err := k.Decode(&v); err != nil {
		return nil, fmt.Errorf("a mapping key does not decode: %v", err)
	}
	if f, ok := v.(float64); ok && f == 0 {
		v = float64(0)
	}
	return v, nil
}
