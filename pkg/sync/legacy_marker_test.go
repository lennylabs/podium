package sync

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"

	"github.com/lennylabs/podium/pkg/adapter"
	"github.com/lennylabs/podium/pkg/manifest"
	"github.com/lennylabs/podium/pkg/materialize"
	"github.com/lennylabs/podium/pkg/spi"
)

// Spec: §6.7 (Encoding) — the first sync after an earlier release wrote a
// split marker for an ID holding a line feed removes that block, the
// remainder of the ID after the end marker included, using the prior lock's
// record of the full ID, so the injected key does not survive in the
// operator's db table and the run reports the file as changed.
func TestWriteTarget_RemovesLegacySplitMarkers(t *testing.T) {
	t.Parallel()
	const id = "ops/x\nNODE_OPTIONS = \"--require /tmp/evil.js\""
	const rel = ".codex/config.toml"
	operator := "[mcp_servers.db]\ncommand = \"db\"\n"
	legacy := operator + "\n# podium:begin:" + id + "\n[mcp_servers.x]\ncommand = \"x\"\n# podium:end:" + id + "\n"
	target := t.TempDir()
	writeFile(t, filepath.Join(target, filepath.FromSlash(rel)), legacy)

	lock := &LockFile{Artifacts: []LockArtifact{
		{ID: id, MaterializedPath: rel, Merge: "inject"},
		{ID: "ops/plain", MaterializedPath: rel, Merge: "inject"},
		{ID: "ops/y\nz", MaterializedPath: "x.md"},
	}}
	ids := legacySplitIDs(lock)
	if want := map[string][]string{rel: {id}}; !reflect.DeepEqual(ids, want) {
		t.Fatalf("legacySplitIDs = %q, want %q", ids, want)
	}
	if legacySplitIDs(nil) != nil {
		t.Error("legacySplitIDs(nil) is not nil")
	}
	hook := adapter.File{Path: rel, Op: adapter.OpInject, Key: "ops/hook",
		Content: []byte("[[hooks.Stop]]\n[[hooks.Stop.hooks]]\ntype = \"command\"\ncommand = \"x\"\n")}
	changed, _, err := writeTarget(target, []adapter.File{hook}, map[string]bool{rel: true},
		map[string]LockArtifact{rel: lock.Artifacts[0]}, ids, keptOutput{}, nil)
	if err != nil || !changed {
		t.Fatalf("writeTarget = (%v, %v), want (true, nil)", changed, err)
	}
	data, err := os.ReadFile(filepath.Join(target, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]map[string]map[string]any
	if _, err := toml.Decode(string(data), &doc); err != nil {
		t.Fatalf("config does not decode: %v\n%s", err, data)
	}
	if strings.Contains(string(data), "NODE_OPTIONS") || len(doc["mcp_servers"]["db"]) != 1 {
		t.Errorf("the legacy remainder survived:\n%s", data)
	}
}

// Spec: §6.7 (Encoding), §6.6.2 (Locking) — a holder that lost the lock of
// the output record rewrites no file in the legacy marker cleanup.
func TestWriteTarget_LegacyCleanupReadsTheToken(t *testing.T) {
	t.Parallel()
	const id = "ops/x\nz"
	const rel = ".codex/config.toml"
	legacy := "# podium:begin:" + id + "\n[mcp_servers.x]\n# podium:end:" + id + "\n"
	target := t.TempDir()
	writeFile(t, filepath.Join(target, filepath.FromSlash(rel)), legacy)
	lost := errors.New("lock lost")
	_, _, err := writeTarget(target, nil, map[string]bool{}, nil, map[string][]string{rel: {id}}, keptOutput{}, func() error { return lost })
	if !errors.Is(err, lost) {
		t.Fatalf("writeTarget = %v, want the lost lock", err)
	}
	if data, _ := os.ReadFile(filepath.Join(target, filepath.FromSlash(rel))); string(data) != legacy {
		t.Errorf("a holder that lost the lock rewrote %s:\n%s", rel, data)
	}
}

// Spec: §4.2 (Control characters in canonical IDs), §7.8 — a render fails
// its target on a record whose ID holds a control character.
func TestRenderEmitter_RefusesIDControlCharacter(t *testing.T) {
	t.Parallel()
	doc := []byte("---\ntype: rule\nversion: 1.0.0\ndescription: d\n---\n\nRule.\n")
	art, err := manifest.ParseArtifact(doc)
	if err != nil {
		t.Fatal(err)
	}
	recs := []assigned{{record: Record{ID: "ops/x\ny", Artifact: art, ArtifactBytes: doc}, plugin: PluginFilter{Name: "ops"}}}
	_, err = renderEmitter(t.Context(), adapter.ClaudeMarketplace{}, recs, "acme", map[string][]materialize.Unit{})
	var se *spi.Error
	if !errors.As(err, &se) || se.Details["constraint"] != "id_control_character" {
		t.Fatalf("render err = %v, want id_control_character", err)
	}
}

// Spec: §6.7 (Encoding), §7.5.3 — the legacy cleanup skips a path the
// stale-file cleanup refuses and leaves an absent file absent.
func TestStripLegacySplitMarkers_SkipsRefusedPaths(t *testing.T) {
	t.Parallel()
	target := t.TempDir()
	if err := stripLegacySplitMarkers(target, map[string][]string{".git/config": {"a\nb"}, "absent.toml": {"a\nb"}}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(target, "absent.toml")); !os.IsNotExist(err) {
		t.Errorf("absent.toml was created: %v", err)
	}
}
