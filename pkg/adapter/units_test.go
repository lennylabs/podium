package adapter

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// unitsOf adapts src with a and returns the units a states for the output.
func unitsOf(t *testing.T, a interface {
	Adapt(context.Context, Source) ([]File, error)
	UnitStater
}, src Source) Units {
	t.Helper()
	out, err := a.Adapt(context.Background(), src)
	if err != nil {
		t.Fatal(err)
	}
	return a.Units(context.Background(), src, out)
}

const (
	unitSkillFM   = "---\ntype: skill\nversion: 1.0.0\n---\n"
	unitUserFM    = "---\ntype: skill\nversion: 1.0.0\ninvocation: user\n---\n"
	unitSkillBody = "---\nname: pay\ndescription: d\n---\n\nbody\n"
	unitAgentFM   = "---\ntype: agent\nversion: 1.0.0\ndescription: d\n---\n\nbody\n"
	unitHookFM    = "---\ntype: hook\nversion: 1.0.0\nhook_event: stop\nhook_action: scripts/x.sh\n---\n"
	unitMCPFM     = "---\ntype: mcp-server\nname: db\nversion: 1.0.0\ndescription: d\nserver_identifier: npx:@acme/db\n---\n"
)

// Spec: §6.6 (Output ownership), §6.7 — each built-in adapter states the
// skill directory of a skill, the per-artifact trees that hold a file of
// the output, and the named entries of its shared files, with the table of
// the Codex inject block among them.
func TestAdapterUnits(t *testing.T) {
	t.Parallel()
	skill := Source{ArtifactID: "finance/pay", ArtifactBytes: []byte(unitSkillFM), SkillBytes: []byte(unitSkillBody), Resources: map[string][]byte{"scripts/x.sh": []byte("x")}}
	user := Source{ArtifactID: "finance/pay", ArtifactBytes: []byte(unitUserFM), SkillBytes: []byte(unitSkillBody)}
	agent := Source{ArtifactID: "finance/rev", ArtifactBytes: []byte(unitAgentFM), Resources: map[string][]byte{"a.txt": []byte("a")}}
	hook := Source{ArtifactID: "ops/h", ArtifactBytes: []byte(unitHookFM), Resources: map[string][]byte{"scripts/x.sh": []byte("x")}}
	mcp := Source{ArtifactID: "finance/db", ArtifactBytes: []byte(unitMCPFM)}
	for _, tc := range []struct {
		a       HarnessAdapter
		src     Source
		dirs    []string
		entries []string
	}{
		{ClaudeCode{}, skill, []string{".claude/skills/pay"}, nil},
		{ClaudeCode{}, agent, []string{".claude/podium/finance/rev"}, nil},
		{ClaudeCode{}, hook, []string{".podium/resources/ops/h"}, nil},
		{ClaudeCode{}, mcp, nil, []string{".mcp.json mcpServers.db"}},
		{Cursor{}, skill, []string{".cursor/skills/pay"}, nil},
		{Cursor{}, agent, []string{".podium/resources/finance/rev"}, nil},
		{Cursor{}, mcp, nil, []string{".cursor/mcp.json mcpServers.db"}},
		{Codex{}, skill, []string{".agents/skills/pay"}, nil},
		{Codex{}, mcp, nil, []string{".codex/config.toml mcp_servers.db"}},
		{Codex{}, hook, []string{".podium/resources/ops/h"}, nil},
		{Gemini{}, skill, []string{".gemini/skills/pay"}, nil},
		{Gemini{}, user, nil, nil},
		{Gemini{}, mcp, nil, []string{".gemini/settings.json mcpServers.db"}},
		{OpenCode{}, skill, []string{".opencode/skills/pay"}, nil},
		{OpenCode{}, user, nil, nil},
		{OpenCode{}, mcp, nil, []string{"opencode.json mcp.db"}},
		{Pi{}, skill, []string{".pi/skills/pay"}, nil},
		{Hermes{}, skill, nil, nil},
		{ClaudeDesktop{}, skill, nil, nil},
		{ClaudeCowork{}, skill, nil, nil},
		{None{}, skill, []string{"finance/pay"}, nil},
	} {
		u := unitsOf(t, tc.a, tc.src)
		var entries []string
		for _, e := range u.Entries {
			entries = append(entries, e.Path+" "+strings.Join(e.Name, "."))
		}
		if !reflect.DeepEqual(u.Dirs, tc.dirs) || !slices.Equal(entries, tc.entries) {
			t.Errorf("%s %s: dirs %q entries %q, want %q %q", tc.a.ID(), tc.src.ArtifactID, u.Dirs, entries, tc.dirs, tc.entries)
		}
	}
}

// Spec: §7.8 (Output units) — each marketplace emitter states the skill
// directory under its plugin subtree, or under skills/ in the Pi and
// Hermes formats, the hook resource tree, and the mcpServers entries.
func TestEmitterUnits(t *testing.T) {
	t.Parallel()
	plugin := PluginDescriptor{Name: "pack"}
	skill := Source{ArtifactID: "finance/pay", ArtifactBytes: []byte(unitSkillFM), SkillBytes: []byte(unitSkillBody), Plugin: plugin}
	rule := Source{ArtifactID: "finance/r", ArtifactBytes: []byte("---\ntype: rule\nversion: 1.0.0\n---\n\nbody\n"), Plugin: plugin}
	hook := Source{ArtifactID: "ops/h", ArtifactBytes: []byte(unitHookFM), Resources: map[string][]byte{"scripts/x.sh": []byte("x")}, Plugin: plugin}
	mcp := Source{ArtifactID: "finance/db", ArtifactBytes: []byte(unitMCPFM), Plugin: plugin}
	for _, tc := range []struct {
		e       MarketplaceEmitter
		src     Source
		dirs    []string
		entries []string
	}{
		{ClaudeMarketplace{}, skill, []string{"claude/pack/skills/pay"}, nil},
		{ClaudeMarketplace{}, rule, []string{"claude/pack/skills/r"}, nil},
		{ClaudeMarketplace{}, hook, []string{".podium/resources/ops/h"}, nil},
		{ClaudeMarketplace{}, mcp, nil, []string{"claude/pack/.mcp.json mcpServers.db"}},
		{CodexMarketplace{}, skill, []string{"codex/pack/skills/pay"}, nil},
		{CursorMarketplace{}, skill, []string{"cursor/pack/skills/pay"}, nil},
		{GeminiExtension{}, mcp, nil, []string{"gemini-extension.json mcpServers.db"}},
		{PiPackage{}, skill, []string{"skills/pay"}, nil},
		{HermesTap{}, skill, []string{"skills/pay"}, nil},
	} {
		src := tc.src
		src.Plugin.Prefix = tc.e.ID()
		out, err := tc.e.Component(context.Background(), src)
		if err != nil {
			t.Fatal(err)
		}
		u := tc.e.Units(context.Background(), src, out)
		var entries []string
		for _, e := range u.Entries {
			entries = append(entries, e.Path+" "+strings.Join(e.Name, "."))
		}
		if !reflect.DeepEqual(u.Dirs, tc.dirs) || !slices.Equal(entries, tc.entries) {
			t.Errorf("%s %s: dirs %q entries %q, want %q %q", tc.e.ID(), src.ArtifactID, u.Dirs, entries, tc.dirs, tc.entries)
		}
	}
}

// Spec: §6.6 (Output ownership) — entry names are taken as the format reads
// them: the quoted TOML key "db" is the bare key db, an array of tables and
// a markdown inject name nothing, and a fragment that does not parse or an
// index that is not a list of strings names nothing.
func TestNamedEntries(t *testing.T) {
	t.Parallel()
	got := NamedEntries([]File{
		{Path: ".mcp.json", Op: OpMergeJSON, Content: []byte(`{"mcpServers":{"db":{}},"x-podium":{"a":["mcpServers","db"],"b":["x",1],"c":"y"}}`)},
		{Path: ".codex/config.toml", Op: OpInject, Content: []byte("top = 1\n[mcp_servers.\"db\"]\ncommand = \"x\"\n[[hooks.Stop]]\n")},
		{Path: "bad.toml", Op: OpInject, Content: []byte("[mcp_servers.db\n")},
		{Path: "bad.json", Op: OpMergeJSON, Content: []byte("{")},
		{Path: "AGENTS.md", Op: OpInject, Content: []byte("[not a table]\n")},
		{Path: "a.md"},
	})
	want := []Entry{{Path: ".mcp.json", Name: []string{"mcpServers", "db"}}, {Path: ".codex/config.toml", Name: []string{"mcp_servers", "db"}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("entries = %+v", got)
	}
}
