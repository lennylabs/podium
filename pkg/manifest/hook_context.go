package manifest

import (
	"fmt"

	"gopkg.in/yaml.v3"

	"github.com/lennylabs/podium/internal/yamlsafe"
)

// HookContext decodes the frontmatter of an ARTIFACT.md source as a whole
// into YAML data, the decode that the manifest a MaterializationHook receives
// starts from (§6.6). The typed decode of ParseArtifact skips a key that no
// field defines, so frontmatter can parse while this decode fails under such
// a key: a mapping that has a sequence or a mapping as a key, gives a key
// twice, has two keys that decode to one key, such as 0.0 and -0.0, or
// merges a value that is not a mapping, a null key in a mapping that decodes
// with string keys, which the decode drops, a tag the decoder cannot apply,
// an anchor whose value contains an alias to itself, or aliases that expand
// beyond the decoder's limit. A null key of a mapping that decodes with
// other keys is a key of its own and is kept. A failure wraps
// ErrInvalidYAML. Ingest refuses an artifact whose frontmatter fails here.
//
// Spec: §4.1 (Unparseable manifests), §6.6
func HookContext(src []byte) (map[string]any, error) {
	fm, _, err := SplitFrontmatter(src)
	if err != nil {
		return nil, err
	}
	var doc yaml.Node
	if err := yamlsafe.Unmarshal(fm, &doc); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidYAML, err)
	}
	// The keys are checked before the map decode. yaml.v3 panics on a
	// collection key in a mapping that also holds a merge key, rather than
	// returning its "invalid map key" error, and it drops a null top-level
	// key and lets the later of two keys that decode to one key replace the
	// earlier without an error, so a hook would read a value the document
	// does not show.
	if err := checkKeys(&doc); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidYAML, err)
	}
	m := map[string]any{}
	if err := yamlsafe.Unmarshal(fm, &m); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidYAML, err)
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
func HookManifest(artifactMD, skillMD []byte, served string) (
	map[string]any, error,
) {
	m, err := HookContext(artifactMD)
	if err != nil {
		return nil, err
	}
	// ParseArtifact decodes the bytes HookContext decoded, so ResolveArtifact
	// fails only if the two decoders disagree; the frontmatter is then the
	// manifest as decoded.
	a, err := ResolveArtifact(artifactMD, skillMD)
	if err == nil && a.Type == TypeSkill {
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
// decode of HookContext would refuse, drop, or let replace another key of the
// same mapping. It follows the decoder: a mapping decodes into a map with
// string keys when it is the root, or when its own keys are all strings or
// merge keys (yaml.v3's isStringMap), and into a map of Go values otherwise.
// A merge source decodes into the map of the mapping that merges it, so its
// keys take that map's key type wherever it is defined. In a string-keyed map
// a key is the string its scalar decodes to and a null key is dropped, so a
// null key is refused there. In a map of Go values 1 and 1.0 stay apart, 0.0
// and -0.0 are one key, and a null key is a key of its own. Every mapping
// refuses a key that is a sequence or a mapping, or an alias to one, and a
// key whose tag the decoder cannot apply. A key that the mapping itself
// gives replaces a merged one, and an earlier merge source replaces a later
// one, as YAML merge keys define, so those are not refused. The exception is
// a key of the root that decodes to a value other than a string, which the
// decoder lets a merged key replace, so checkMergedOverOwn refuses it. Each
// mapping is checked once per key type, so the walk is linear.
func checkKeys(doc *yaml.Node) error {
	k := keyChecker{checked: map[keyContext]bool{}, visited: map[*yaml.Node]bool{}}
	if doc.Kind == yaml.DocumentNode && len(doc.Content) > 0 {
		root := resolveAlias(doc.Content[0])
		if root.Kind == yaml.MappingNode {
			if err := k.mapping(root, true); err != nil {
				return err
			}
			return checkMergedOverOwn(root)
		}
	}
	return nil
}

// keyContext is a mapping and the key type it decodes with.
type keyContext struct {
	m          *yaml.Node
	stringKeys bool
}

// keyChecker holds the state of one checkKeys walk: the mappings checked
// under each key type and the nodes visited where a value is decoded.
type keyChecker struct {
	checked map[keyContext]bool
	visited map[*yaml.Node]bool
}

// value checks the mappings under n, a node that decodes as a value: a
// mapping value, a sequence item, or an alias to one.
func (k keyChecker) value(n *yaml.Node) error {
	n = resolveAlias(n)
	if k.visited[n] {
		return nil
	}
	k.visited[n] = true
	switch n.Kind {
	case yaml.MappingNode:
		return k.mapping(n, isStringKeyed(n))
	case yaml.SequenceNode:
		for _, c := range n.Content {
			if err := k.value(c); err != nil {
				return err
			}
		}
	}
	return nil
}

// mapping checks the keys of m, decoded with string keys or not, its merge
// sources under the same key type, and the values of both.
func (k keyChecker) mapping(m *yaml.Node, stringKeys bool) error {
	ctx := keyContext{m: m, stringKeys: stringKeys}
	if k.checked[ctx] {
		return nil
	}
	k.checked[ctx] = true
	key := nestedKey
	if stringKeys {
		key = stringKey
	}
	seen := map[any]bool{}
	for i := 0; i+1 < len(m.Content); i += 2 {
		line := m.Content[i].Line
		kn := resolveAlias(m.Content[i])
		if kn.Kind == yaml.SequenceNode || kn.Kind == yaml.MappingNode {
			return fmt.Errorf("line %d: a mapping key is a sequence or a mapping", line)
		}
		if isMergeKey(m.Content[i]) {
			if err := k.merge(m.Content[i+1], stringKeys); err != nil {
				return err
			}
			continue
		}
		v, err := key(kn)
		if err != nil {
			return fmt.Errorf("line %d: %v", line, err)
		}
		if seen[v] {
			return fmt.Errorf("line %d: two keys of one mapping decode to the key %v", line, v)
		}
		seen[v] = true
		if err := k.value(m.Content[i+1]); err != nil {
			return err
		}
	}
	return nil
}

// checkMergedOverOwn refuses a key of the root mapping that decodes to a
// value other than a string, such as the int 1 or the bool true, when a merge
// source of the root also gives it. At the root yaml.v3 records the
// mapping's own keys as the values they decode to and the merged keys as
// strings, so the two never match and the merged value replaces the
// mapping's own, which YAML merge keys define the other way round. A merge
// source and a nested mapping compare their keys as strings and keep their
// own, so only the root is checked. The merged keys are collected once, so
// the walk is linear.
func checkMergedOverOwn(root *yaml.Node) error {
	own := map[string]int{}
	merged := map[string]bool{}
	seen := map[*yaml.Node]bool{}
	for i := 0; i+1 < len(root.Content); i += 2 {
		if isMergeKey(root.Content[i]) {
			mergedStringKeys(root.Content[i+1], merged, seen)
			continue
		}
		kn := resolveAlias(root.Content[i])
		v, err := nestedKey(kn)
		if _, isString := v.(string); err != nil || isString {
			continue
		}
		if s, err := stringKey(kn); err == nil {
			own[s.(string)] = root.Content[i].Line
		}
	}
	for s, line := range own {
		if merged[s] {
			return fmt.Errorf("line %d: the key %s is also given by a merge source, and the decode would keep the merged value", line, s)
		}
	}
	return nil
}

// mergedStringKeys adds to out the string each key decodes to that the merge
// sources in v supply, a mapping or a sequence of mappings, including the
// keys the sources merge in turn. seen holds the sources already walked, so
// each is walked once.
func mergedStringKeys(v *yaml.Node, out map[string]bool, seen map[*yaml.Node]bool) {
	v = resolveAlias(v)
	sources := []*yaml.Node{v}
	if v.Kind == yaml.SequenceNode {
		sources = v.Content
	}
	for _, src := range sources {
		src = resolveAlias(src)
		if src.Kind != yaml.MappingNode || seen[src] {
			continue
		}
		seen[src] = true
		for i := 0; i+1 < len(src.Content); i += 2 {
			if isMergeKey(src.Content[i]) {
				mergedStringKeys(src.Content[i+1], out, seen)
				continue
			}
			if s, err := stringKey(resolveAlias(src.Content[i])); err == nil {
				out[s.(string)] = true
			}
		}
	}
}

// isMergeKey reports whether the key node k is a merge key as yaml.v3's
// isMerge reads it: a scalar << that is not an alias and carries the merge
// tag, which the parser gives a plain << and a << tagged ! or !!merge. An
// alias to a << scalar decodes as the plain key "<<", a quoted "<<" is a
// string, and another scalar tagged !!merge, such as !!merge x, is the plain
// key it spells.
func isMergeKey(k *yaml.Node) bool {
	return k.Kind == yaml.ScalarNode && k.Value == "<<" && k.ShortTag() == "!!merge"
}

// merge checks the merge sources in v, a mapping or a sequence of mappings,
// as part of a map with string keys or not. A value of another kind is left
// to the decoder, which refuses it.
func (k keyChecker) merge(v *yaml.Node, stringKeys bool) error {
	v = resolveAlias(v)
	sources := []*yaml.Node{v}
	if v.Kind == yaml.SequenceNode {
		sources = v.Content
	}
	for _, src := range sources {
		if src = resolveAlias(src); src.Kind == yaml.MappingNode {
			if err := k.mapping(src, stringKeys); err != nil {
				return err
			}
		}
	}
	return nil
}

// isStringKeyed reports whether yaml.v3 decodes the mapping m, as a value,
// into a map with string keys: every key of m is a string or a merge key.
func isStringKeyed(m *yaml.Node) bool {
	for i := 0; i < len(m.Content); i += 2 {
		if t := m.Content[i].ShortTag(); t != "!!str" && t != "!!merge" {
			return false
		}
	}
	return true
}

// stringKey decodes k as a key of a map with string keys. A null key is an
// error, because the decode drops it.
func stringKey(k *yaml.Node) (any, error) {
	if k.ShortTag() == "!!null" {
		return nil, fmt.Errorf("a mapping key that decodes as a string is null")
	}
	var s string
	if err := yamlsafe.Decode(k, &s); err != nil {
		return nil, fmt.Errorf("a mapping key does not decode: %v", err)
	}
	return s, nil
}

// nestedKey decodes k as a key of a map of Go values, with -0 read as 0,
// because a Go map holds the two as one key.
func nestedKey(k *yaml.Node) (any, error) {
	var v any
	if err := yamlsafe.Decode(k, &v); err != nil {
		return nil, fmt.Errorf("a mapping key does not decode: %v", err)
	}
	if f, ok := v.(float64); ok && f == 0 {
		v = float64(0)
	}
	return v, nil
}
