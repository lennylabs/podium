package materialize

import (
	"encoding/json"
	"reflect"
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
// is. whole reports a TOML block left out although it keeps content,
// because the lost tables could not be cut from its text (tomlWithout).
//
// Spec: §6.6.1 (Contested units)
func withoutEntries(f adapter.File, gone map[string]bool) (out adapter.File, keep, whole bool) {
	var lost [][]string
	entries := adapter.NamedEntries([]adapter.File{f})
	for _, e := range entries {
		if gone[Unit{Kind: UnitEntry, Path: f.Path, Entry: strings.Join(e.Name, ".")}.key()] {
			lost = append(lost, e.Name)
		}
	}
	if len(lost) == 0 {
		return f, true, false
	}
	var content []byte
	var empty bool
	if f.Op == adapter.OpMergeJSON {
		content, empty = jsonWithout(f.Content, lost)
	} else {
		content, empty, whole = tomlWithout(f.Content, lost)
	}
	if empty || whole {
		return f, false, whole
	}
	f.Content = content
	return f, true, false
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
// out whole. A block that also defines other content loses the text of each
// lost table, from its header, or the header of a table below it, through
// the line before the next table header, apart from the comment lines just
// above a kept header, so the rest of the block keeps its headers, its
// comments, and its order. Re-encoding the block instead would
// write the parent table [top] explicitly, which a file that already
// declares [top] then declares twice. A cut whose result does not decode to
// the block without the lost tables, such as one that a table header inside
// a multi-line string misled, or one of a table that an inline table or a
// dotted key defines, leaves out the whole block and reports whole, so the
// caller drops the block's kept entries from the units and warns.
func tomlWithout(frag []byte, lost [][]string) (content []byte, empty, whole bool) {
	var want map[string]any
	if _, err := toml.Decode(string(frag), &want); err != nil {
		// Unreachable: withoutEntries found a named table, which only a
		// block that decodes names.
		return nil, true, false
	}
	for _, name := range lost {
		if sub, ok := want[name[0]].(map[string]any); ok {
			delete(sub, name[1])
			if len(sub) == 0 {
				delete(want, name[0])
			}
		}
	}
	if len(want) == 0 {
		return nil, true, false
	}
	var out strings.Builder
	cutting := false
	// pending holds the comment and blank lines that end a lost table: they
	// go with the next table, so a comment above a kept header stays.
	var pending strings.Builder
	for _, line := range strings.SplitAfter(string(frag), "\n") {
		if key, ok := tableHeader(line); ok {
			cutting = isLostTable(key, lost)
			if !cutting {
				out.WriteString(pending.String())
			}
			pending.Reset()
		}
		switch {
		case !cutting:
			out.WriteString(line)
		case commentOrBlank(line):
			pending.WriteString(line)
		default:
			pending.Reset()
		}
	}
	var got map[string]any
	if _, err := toml.Decode(out.String(), &got); err != nil || !reflect.DeepEqual(got, want) {
		return nil, false, true
	}
	return []byte(out.String()), false, false
}

// tableHeader returns the key of line when line is a table header, [a.b]
// or [[a.b]], as TOML parses it, comments and quoting included.
func tableHeader(line string) ([]string, bool) {
	if !strings.HasPrefix(strings.TrimSpace(line), "[") {
		return nil, false
	}
	md, err := toml.Decode(line, new(map[string]any))
	if err != nil {
		return nil, false
	}
	var key []string
	for _, k := range md.Keys() {
		if len(k) > len(key) {
			key = k
		}
	}
	return key, len(key) > 0
}

// commentOrBlank reports whether line holds only a TOML comment or white
// space.
func commentOrBlank(line string) bool {
	t := strings.TrimSpace(line)
	return t == "" || strings.HasPrefix(t, "#")
}

// isLostTable reports whether the table key is a lost [top.name] table or
// a table below one.
func isLostTable(key []string, lost [][]string) bool {
	for _, name := range lost {
		if len(key) >= 2 && key[0] == name[0] && key[1] == name[1] {
			return true
		}
	}
	return false
}

// BlockEntries returns the named tables that the Podium block of id defines
// in the inject file doc at rel, such as [mcp_servers.<name>] in
// .codex/config.toml, and none when the file holds no block of id.
//
// Spec: §6.6.1 (Output units), §13.11.3
func BlockEntries(doc []byte, rel, id string) []adapter.Entry {
	s := string(doc)
	for _, blk := range podiumBlocks(s, commentStyleFor(rel)) {
		if blk.key == id {
			return adapter.NamedEntries([]adapter.File{{Path: rel, Op: adapter.OpInject, Content: []byte(s[blk.begin:blk.end])}})
		}
	}
	return nil
}
