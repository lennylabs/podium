package materialize

import (
	"strings"

	"github.com/lennylabs/podium/pkg/adapter"
)

// The helpers below keep a named entry of a shared file to one owner. The
// name of an mcp-server entry comes from the artifact's name, or from the
// last segment of its ID, so two IDs can add one entry. The JSON deep merge
// concatenates arrays so that hook fragments accumulate, which would turn
// two servers of one name into one server with both argument lists, and two
// inject blocks that each open [mcp_servers.<name>] make the TOML file
// unparseable. A fragment that adds an entry another ID's Podium-owned
// entry holds therefore replaces that entry whole.

// replaceIndexedEntries removes from dst each Podium-owned entry that the
// x-podium index of dst records under another ID at a path that the index
// of src records, together with that index member, so the deep merge of src
// writes the entry of src alone. An operator's entry is not indexed and is
// never removed; checkJSONOperatorEntries refuses a fragment that names one.
//
// Spec: §6.6.1 (Contested units), §6.7 (Config-merge)
func replaceIndexedEntries(dst, src map[string]any) {
	srcIdx, _ := src[adapter.PodiumIndexKey].(map[string]any)
	dstIdx, _ := dst[adapter.PodiumIndexKey].(map[string]any)
	if len(srcIdx) == 0 || len(dstIdx) == 0 {
		return
	}
	taken := map[string]bool{}
	for _, loc := range srcIdx {
		if p, ok := stringPath(loc); ok {
			taken[strings.Join(p, "\x00")] = true
		}
	}
	for id, loc := range dstIdx {
		p, ok := stringPath(loc)
		if _, own := srcIdx[id]; own || !ok || !taken[strings.Join(p, "\x00")] {
			continue
		}
		path := make([]any, len(p))
		for i, k := range p {
			path[i] = k
		}
		deleteAtPath(dst, path)
		delete(dstIdx, id)
	}
}

// replaceNamedBlocks removes from base each Podium block of another ID that
// defines a table that the inject block f defines, such as
// [mcp_servers.<name>] in .codex/config.toml, so the file defines the table
// once. Every built-in adapter writes one named table per block, so the
// block of the other ID is removed whole.
//
// Spec: §6.6.1 (Contested units), §6.7 (Config-merge)
func replaceNamedBlocks(base []byte, f adapter.File, cs commentStyle) []byte {
	names := map[string]bool{}
	for _, e := range adapter.NamedEntries([]adapter.File{f}) {
		names[strings.Join(e.Name, "\x00")] = true
	}
	if len(names) == 0 {
		return base
	}
	s := string(base)
	drop := map[string]bool{}
	for _, blk := range podiumBlocks(s, cs) {
		if blk.key == f.Key {
			continue
		}
		other := adapter.File{Path: f.Path, Op: adapter.OpInject, Content: []byte(s[blk.begin:blk.end])}
		for _, e := range adapter.NamedEntries([]adapter.File{other}) {
			if names[strings.Join(e.Name, "\x00")] {
				drop[blk.key] = true
			}
		}
	}
	if len(drop) == 0 {
		return base
	}
	return stripPodiumBlocks(base, cs, func(id string) bool { return !drop[id] })
}
