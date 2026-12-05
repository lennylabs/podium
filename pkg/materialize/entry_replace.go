package materialize

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/lennylabs/podium/pkg/adapter"
)

// The helpers below remove from a replaced ID's merge or inject fragment the
// named entries that the greatest ID of its rule takes (§6.6.1). The name
// of an mcp-server entry comes from the artifact's name, or from the last
// segment of its ID, so two IDs can add one entry. Left in the fragment, the
// JSON deep merge would join the two entries into one server with both
// argument lists, because it concatenates arrays so that hook fragments
// accumulate, and two inject blocks that each open [mcp_servers.<name>]
// would make the TOML file unparseable. The removal happens on the run's
// fragments before the write, so the shared write path keeps the §6.6 rule
// that a single-artifact write removes no entry other than its own.

// withoutEntries returns the fragment f without each named entry whose
// unit key is in gone, and keep false when nothing of the fragment is left,
// so a fragment whose named entries are all gone, and which carries nothing
// else, is left out whole. A fragment with no lost entry is returned as it
// is.
//
// Spec: §6.6.1 (Contested units)
func withoutEntries(f adapter.File, gone map[string]bool) (out adapter.File, keep bool) {
	var lost [][]string
	entries := adapter.NamedEntries([]adapter.File{f})
	for _, e := range entries {
		if gone[Unit{Kind: UnitEntry, Path: f.Path, Entry: strings.Join(e.Name, ".")}.key()] {
			lost = append(lost, e.Name)
		}
	}
	if len(lost) == 0 {
		return f, true
	}
	var content []byte
	var empty bool
	if f.Op == adapter.OpMergeJSON {
		content, empty = jsonWithout(f.Content, lost)
	} else {
		content, empty = tomlWithout(f.Content, lost)
	}
	if empty {
		return f, false
	}
	f.Content = content
	return f, true
}

// jsonWithout removes each entry path of lost from a JSON merge fragment,
// with the x-podium index members that name it, and reports whether the
// fragment then carries only empty objects.
func jsonWithout(frag []byte, lost [][]string) ([]byte, bool) {
	var root map[string]any
	if err := json.Unmarshal(frag, &root); err != nil {
		// Unreachable: withoutEntries found a named entry, which only a
		// fragment that decodes names.
		return nil, true
	}
	idx, _ := root[adapter.PodiumIndexKey].(map[string]any)
	for _, name := range lost {
		path := make([]any, len(name))
		for i, k := range name {
			path[i] = k
		}
		deleteAtPath(root, path)
		for id, loc := range idx {
			if p, ok := stringPath(loc); ok && strings.Join(p, "\x00") == strings.Join(name, "\x00") {
				delete(idx, id)
			}
		}
	}
	if idx != nil && len(idx) == 0 {
		delete(root, adapter.PodiumIndexKey)
	}
	b, err := json.Marshal(root)
	if err != nil {
		// Unreachable: a value decoded from JSON encodes again.
		return nil, true
	}
	return b, emptyJSON(root)
}

// emptyJSON reports whether v holds no value other than empty objects.
func emptyJSON(v any) bool {
	m, ok := v.(map[string]any)
	if !ok {
		return false
	}
	for _, sub := range m {
		if !emptyJSON(sub) {
			return false
		}
	}
	return true
}

// tomlWithout removes each [top.name] table of lost from a TOML inject
// block and reports whether the block then defines nothing. The built-in
// adapters write one named table per block, so the block is usually left
// out whole; a block that also defines other content is re-encoded without
// the lost tables.
func tomlWithout(frag []byte, lost [][]string) ([]byte, bool) {
	var doc map[string]any
	if _, err := toml.Decode(string(frag), &doc); err != nil {
		// Unreachable: withoutEntries found a named table, which only a
		// block that decodes names.
		return nil, true
	}
	for _, name := range lost {
		if sub, ok := doc[name[0]].(map[string]any); ok {
			delete(sub, name[1])
			if len(sub) == 0 {
				delete(doc, name[0])
			}
		}
	}
	if len(doc) == 0 {
		return nil, true
	}
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(doc); err != nil {
		// Unreachable: a value decoded from TOML encodes again.
		return nil, true
	}
	return buf.Bytes(), false
}
