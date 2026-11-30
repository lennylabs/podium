package adapter

import (
	"context"
	"encoding/json"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
)

// This file holds the output units that an adapter states beside the files
// of its output (§6.6 Output ownership, §6.7, §9.1). A consumer compares the
// units of distinct IDs before it writes, so an ID under one trust policy
// rule cannot replace or join the output that an ID under another rule holds.
// A file that an adapter writes whole is a unit by itself; the adapter states
// the two kinds of unit that the files alone do not show: the directories it
// writes for one artifact alone, and the named entries it adds to shared
// files.

// Units are the owned directories and the named entries of one output. Both
// are lists of strings, so the contract stays serializable (§9.3).
type Units struct {
	// Dirs are the owned directories: directories the adapter writes for
	// one artifact alone, relative to the destination root, slash-separated,
	// with no trailing slash. A file belongs to the innermost owned
	// directory that contains it.
	Dirs []string
	// Entries are the named entries the output adds to shared files.
	Entries []Entry
}

// Entry is one named entry that an output adds to a shared file: a key path
// that a JSON merge fragment sets, such as mcpServers.<name> in .mcp.json, or
// a named table inside an inject block, such as [mcp_servers.<name>] in
// .codex/config.toml. Name holds the parsed key of each level, so a quoted
// TOML key and a bare one that TOML reads as one key are one name.
type Entry struct {
	Path string
	Name []string
}

// UnitStater is the part of the adapter contract that states the units of
// an output. HarnessAdapter and MarketplaceEmitter both include it.
type UnitStater interface {
	// Units states the owned directories and the named entries of out, the
	// output that Adapt or Component produced for src. It performs no I/O.
	Units(ctx context.Context, src Source, out []File) Units
}

// statedUnits returns the units of out for src: the named entries of its
// shared files, the directories in dirs, and each per-artifact tree of src
// that holds a file of out. The per-artifact trees carry the full ID, so no
// other ID writes them: .podium/resources/<id>/, the bucket of bundled
// resources that have no native home, and .claude/podium/<id>/.
//
// Spec: §6.6 (Output ownership), §6.7
func statedUnits(src Source, out []File, dirs ...string) Units {
	u := Units{Entries: NamedEntries(out)}
	for _, t := range []string{path.Join(".podium", "resources", src.ArtifactID), path.Join(".claude", "podium", src.ArtifactID)} {
		for _, f := range out {
			if f.Op == OpWrite && strings.HasPrefix(f.Path, t+"/") {
				dirs = append(dirs, t)
				break
			}
		}
	}
	for _, d := range dirs {
		if d != "" && !slices.Contains(u.Dirs, d) {
			u.Dirs = append(u.Dirs, d)
		}
	}
	return u
}

// NamedEntries returns the named entries that out adds to shared files: each
// key of a keyed JSON map that a merge fragment records in its x-podium
// index, such as mcpServers.<name>, and each table that an inject block of a
// .toml file opens below a top-level table, such as [mcp_servers.<name>].
// The name of such an entry comes from the artifact's name field rather than
// its ID, so two IDs can add one entry. An array of tables ([[hooks.X]])
// appends, and an entry keyed by the artifact ID (a hook handler tagged
// x-podium-id, an inject block) is the artifact's own, so neither is a named
// entry.
//
// Spec: §6.6 (Output ownership), §6.7
func NamedEntries(out []File) []Entry {
	var entries []Entry
	for _, f := range out {
		switch {
		case f.Op == OpMergeJSON:
			for _, name := range indexedNames(f.Content) {
				entries = append(entries, Entry{Path: f.Path, Name: name})
			}
		case f.Op == OpInject && strings.HasSuffix(f.Path, ".toml"):
			for _, name := range tomlTableNames(f.Content) {
				entries = append(entries, Entry{Path: f.Path, Name: name})
			}
		}
	}
	return entries
}

// indexedNames returns the entry paths that a JSON merge fragment records
// in its PodiumIndexKey object, in sorted order of the artifact IDs.
func indexedNames(frag []byte) [][]string {
	var root map[string]any
	if err := json.Unmarshal(frag, &root); err != nil {
		return nil
	}
	idx, _ := root[PodiumIndexKey].(map[string]any)
	var out [][]string
	for _, id := range slices.Sorted(maps.Keys(idx)) {
		raw, _ := idx[id].([]any)
		name := make([]string, 0, len(raw))
		for _, el := range raw {
			if s, ok := el.(string); ok {
				name = append(name, s)
			}
		}
		if len(name) > 0 && len(name) == len(raw) {
			out = append(out, name)
		}
	}
	return out
}

// tomlTableNames returns the tables that a TOML fragment defines below a
// top-level table, as the parsed key of each level. An array of tables
// appends and is not returned. The adapters encode every key they write
// with tomlKey, so a fragment they produce parses; a fragment that does not
// defines no table that a reader of the file sees, and names nothing.
func tomlTableNames(frag []byte) [][]string {
	var doc map[string]any
	if _, err := toml.Decode(string(frag), &doc); err != nil {
		return nil
	}
	var out [][]string
	for _, top := range slices.Sorted(maps.Keys(doc)) {
		sub, ok := doc[top].(map[string]any)
		if !ok {
			continue
		}
		for _, name := range slices.Sorted(maps.Keys(sub)) {
			if _, ok := sub[name].(map[string]any); ok {
				out = append(out, []string{top, name})
			}
		}
	}
	return out
}

// skillDir returns dir when src is a skill that the adapter writes as a
// skill folder, and "" otherwise.
func skillDir(src Source, dir string) string {
	if frontmatterType(src.ArtifactBytes) == "skill" {
		return dir
	}
	return ""
}

// modelSkillDir returns dir when src is a skill whose invocation lets the
// model load it, which the adapters that fall back to a command file for a
// user-invoked skill write as a skill folder.
func modelSkillDir(src Source, dir string) string {
	if userInvoked(src) {
		return ""
	}
	return skillDir(src, dir)
}

// Units states the skill directory and the per-artifact trees of the
// Claude Code layout.
//
// Spec: §6.6 (Output ownership), §6.7
func (ClaudeCode) Units(_ context.Context, src Source, out []File) Units {
	return statedUnits(src, out, skillDir(src, path.Join(".claude", "skills", lastSegmentClaude(src.ArtifactID))))
}

// Units states nothing: Claude Desktop has no project output.
func (ClaudeDesktop) Units(_ context.Context, src Source, out []File) Units {
	return statedUnits(src, out)
}

// Units states nothing: Claude Cowork has no project output.
func (ClaudeCowork) Units(_ context.Context, src Source, out []File) Units {
	return statedUnits(src, out)
}

// Units states the skill directory and the per-artifact trees of the
// Cursor layout.
//
// Spec: §6.6 (Output ownership), §6.7
func (Cursor) Units(_ context.Context, src Source, out []File) Units {
	return statedUnits(src, out, skillDir(src, path.Join(".cursor", "skills", lastSeg(src.ArtifactID))))
}

// Units states the skill directory, the per-artifact trees, and the named
// tables of the Codex inject block, such as [mcp_servers.<name>].
//
// Spec: §6.6 (Output ownership), §6.7
func (Codex) Units(_ context.Context, src Source, out []File) Units {
	return statedUnits(src, out, skillDir(src, path.Join(".agents", "skills", lastSeg(src.ArtifactID))))
}

// Units states the skill directory of a model-invocable skill and the
// per-artifact trees of the Gemini CLI layout.
//
// Spec: §6.6 (Output ownership), §6.7
func (Gemini) Units(_ context.Context, src Source, out []File) Units {
	return statedUnits(src, out, modelSkillDir(src, path.Join(".gemini", "skills", lastSeg(src.ArtifactID))))
}

// Units states the skill directory of a model-invocable skill and the
// per-artifact trees of the OpenCode layout.
//
// Spec: §6.6 (Output ownership), §6.7
func (OpenCode) Units(_ context.Context, src Source, out []File) Units {
	return statedUnits(src, out, modelSkillDir(src, path.Join(".opencode", "skills", lastSeg(src.ArtifactID))))
}

// Units states the skill directory of the Pi layout.
//
// Spec: §6.6 (Output ownership), §6.7
func (Pi) Units(_ context.Context, src Source, out []File) Units {
	return statedUnits(src, out, skillDir(src, path.Join(".pi", "skills", lastSeg(src.ArtifactID))))
}

// Units states nothing beyond the rule file, which is a file unit.
func (Hermes) Units(_ context.Context, src Source, out []File) Units { return statedUnits(src, out) }

// Units states <id>/, the canonical layout's directory of the artifact.
//
// Spec: §6.6 (Output ownership), §6.7
func (None) Units(_ context.Context, src Source, out []File) Units {
	return statedUnits(src, out, src.ArtifactID)
}

// Units states the skill directory of the plugin, which a rule shares
// because it ships as a skill, and the hook resource tree.
//
// Spec: §7.8 (Output units)
func (ClaudeMarketplace) Units(_ context.Context, src Source, out []File) Units {
	dir := ""
	if t := frontmatterType(src.ArtifactBytes); t == "skill" || t == "rule" {
		dir = path.Join(pluginSubtree(src.Plugin), "skills", lastSeg(src.ArtifactID))
	}
	return statedUnits(src, out, dir)
}

// Units states the skill directory of the plugin and the hook resource tree.
//
// Spec: §7.8 (Output units)
func (CodexMarketplace) Units(_ context.Context, src Source, out []File) Units {
	return statedUnits(src, out, skillDir(src, path.Join(pluginSubtree(src.Plugin), "skills", lastSeg(src.ArtifactID))))
}

// Units states the skill directory of the plugin.
//
// Spec: §7.8 (Output units)
func (CursorMarketplace) Units(_ context.Context, src Source, out []File) Units {
	return statedUnits(src, out, skillDir(src, path.Join(pluginSubtree(src.Plugin), "skills", lastSeg(src.ArtifactID))))
}

// Units states the named entries of gemini-extension.json; the extension
// has no skill directory.
//
// Spec: §7.8 (Output units)
func (GeminiExtension) Units(_ context.Context, src Source, out []File) Units {
	return statedUnits(src, out)
}

// Units states the skill directory of the package.
//
// Spec: §7.8 (Output units)
func (PiPackage) Units(_ context.Context, src Source, out []File) Units {
	return statedUnits(src, out, skillDir(src, path.Join(piSkillsDir, lastSeg(src.ArtifactID))))
}

// Units states the skill directory of the tap.
//
// Spec: §7.8 (Output units)
func (HermesTap) Units(_ context.Context, src Source, out []File) Units {
	return statedUnits(src, out, modelSkillDir(src, path.Join(hermesSkillsDir, lastSeg(src.ArtifactID))))
}
