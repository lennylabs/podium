package materialize

import (
	"fmt"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/lennylabs/podium/pkg/adapter"
	"github.com/lennylabs/podium/pkg/spi"
)

// operatorEntryConstraint is the details.constraint value of the §6.7
// refusal of a named entry the operator holds.
const operatorEntryConstraint = "operator_entry"

// operatorEntryError is the §6.9 refusal of an artifact whose named entry the
// operator already holds in a shared configuration file. Merging into that
// entry would run Podium's command with the operator's settings, such as its
// env, and removing the artifact would then remove the operator's entry.
//
// Spec: §6.7 (Config-merge), §6.9
func operatorEntryError(artifactID, file, entry string) error {
	return &spi.Error{
		Code: "materialize.untranslatable",
		Message: fmt.Sprintf("materialize.untranslatable: %s writes the entry %s in %s, which the operator's configuration already holds; "+
			"rename the artifact's name or remove the operator's entry", artifactID, entry, file),
		Details: map[string]any{"constraint": operatorEntryConstraint, "artifact": artifactID, "file": file, "entry": entry},
	}
}

// checkJSONOperatorEntries refuses a merge fragment whose x-podium index
// names an entry that dst holds and that Podium does not own: no index entry
// of dst names its path. dst is the document after the reconciliation strip,
// so it holds the operator's entries, the entries of artifacts the write
// keeps, and the entries of fragments merged earlier in the batch, and only
// the last two are indexed.
//
// Spec: §6.7 (Config-merge)
func checkJSONOperatorEntries(dst, src map[string]any, file string) error {
	srcIdx, _ := src[adapter.PodiumIndexKey].(map[string]any)
	if len(srcIdx) == 0 {
		return nil
	}
	owned := map[string]bool{}
	if dstIdx, ok := dst[adapter.PodiumIndexKey].(map[string]any); ok {
		for _, loc := range dstIdx {
			if p, ok := stringPath(loc); ok {
				owned[strings.Join(p, "\x00")] = true
			}
		}
	}
	ids := make([]string, 0, len(srcIdx))
	for id := range srcIdx {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		p, ok := stringPath(srcIdx[id])
		if !ok || owned[strings.Join(p, "\x00")] || !hasPath(dst, p) {
			continue
		}
		return operatorEntryError(id, file, strings.Join(p, "."))
	}
	return nil
}

// stringPath returns loc as a list of strings, the form of an x-podium index
// value.
func stringPath(loc any) ([]string, bool) {
	raw, ok := loc.([]any)
	if !ok || len(raw) == 0 {
		return nil, false
	}
	out := make([]string, 0, len(raw))
	for _, el := range raw {
		s, ok := el.(string)
		if !ok {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

// hasPath reports whether the object root holds a member at path.
func hasPath(root map[string]any, path []string) bool {
	cur := root
	for i, k := range path {
		v, ok := cur[k]
		if !ok {
			return false
		}
		if i == len(path)-1 {
			return true
		}
		if cur, ok = v.(map[string]any); !ok {
			return false
		}
	}
	return false
}

// checkTOMLOperatorEntries refuses an inject block for a TOML file when a
// table the block defines at the second level, such as [mcp_servers.<name>],
// is a path that the operator's content of base defines a key at or below.
// The operator's content is base without any Podium-managed block. TOML
// rejects a table defined twice, and an operator subtable such as
// [mcp_servers.<name>.env] would otherwise join Podium's table. An array of
// tables, such as [[hooks.<Event>]], is not a named entry and appends. A base
// or a block that does not decode is left to the harness, which cannot read
// the file either way.
//
// Spec: §6.7 (Config-merge)
func checkTOMLOperatorEntries(base []byte, f adapter.File) error {
	cs := commentStyleFor(f.Path)
	var blockDoc map[string]any
	blockMeta, err := toml.Decode(string(f.Content), &blockDoc)
	if err != nil {
		return nil
	}
	var opDoc map[string]any
	opMeta, err := toml.Decode(string(stripPodiumBlocks(base, cs, nil)), &opDoc)
	if err != nil {
		return nil
	}
	for _, k := range blockMeta.Keys() {
		if len(k) != 2 || blockMeta.Type(k...) != "Hash" {
			continue
		}
		for _, ok := range opMeta.Keys() {
			if len(ok) >= 2 && ok[0] == k[0] && ok[1] == k[1] {
				return operatorEntryError(f.Key, f.Path, k.String())
			}
		}
	}
	return nil
}
