package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/hook"
	"github.com/lennylabs/podium/pkg/manifest"
	"github.com/lennylabs/podium/pkg/registry/filesystem"
	"github.com/lennylabs/podium/pkg/sign"
	"github.com/lennylabs/podium/pkg/version"
)

// undecodableFrontmatter parses for the typed fields of ARTIFACT.md, which
// skip the key x, and does not decode as the YAML data a hook receives,
// because x holds a mapping whose key is a sequence.
const undecodableFrontmatter = "---\ntype: agent\nversion: 1.0.0\nx: {? [k]: v}\n---\nbody"

// countHook counts its calls and passes each file through.
type countHook struct{ calls *int }

func (countHook) ID() string { return "count" }
func (h countHook) Apply(_ context.Context, _ map[string]any, f hook.File) (hook.Result, error) {
	*h.calls++
	return hook.Result{File: f}, nil
}

// wantHookManifestRefusal fails unless out is the materialize.hook_failed
// refusal of a manifest that does not decode, no hook ran, and nothing was
// written under dest.
func wantHookManifestRefusal(t *testing.T, out any, calls int, dest string) {
	t.Helper()
	m, _ := out.(map[string]any)
	msg, _ := m["error"].(string)
	if code, _ := m["code"].(string); code != "materialize.hook_failed" || !strings.Contains(msg, "the manifest does not decode for the hooks") {
		t.Fatalf("result = %v, want materialize.hook_failed for the manifest", out)
	}
	if calls != 0 {
		t.Errorf("a hook ran %d times without its manifest", calls)
	}
	entries, err := os.ReadDir(dest)
	if err != nil || len(entries) != 0 {
		t.Errorf("destination after the refusal = %v, %v, want empty", entries, err)
	}
}

// Spec: §6.6 — with hooks configured, a load whose ARTIFACT.md frontmatter
// does not decode as the hook manifest fails with materialize.hook_failed
// before any hook runs and writes nothing, on the registry-served path and on
// the workspace overlay, to which no ingest rule applies (§6.4). With no hook
// configured the same load materializes, because nothing reads the manifest.
// Matrix: §6.10 (materialize.hook_failed)
func TestDeliver_HookManifestThatDoesNotDecode(t *testing.T) {
	t.Parallel()
	t.Run("registry-served", func(t *testing.T) {
		t.Parallel()
		dest := t.TempDir()
		s := newTestServer(t, &config{harness: "none", materializeRoot: dest, verifyPolicy: sign.PolicyNever})
		calls := 0
		s.hooks = []hook.Hook{countHook{calls: &calls}}
		out := s.deliverLoadArtifact(fixtureResp("team/x", undecodableFrontmatter), deliverOpts{harness: "none", destination: dest})
		wantHookManifestRefusal(t, out, calls, dest)
	})
	t.Run("overlay", func(t *testing.T) {
		t.Parallel()
		dest := t.TempDir()
		s := newTestServer(t, &config{harness: "none", materializeRoot: dest, verifyPolicy: sign.PolicyNever})
		calls := 0
		s.hooks = []hook.Hook{countHook{calls: &calls}}
		rec := &filesystem.ArtifactRecord{
			ID:            "personal/draft",
			ArtifactBytes: []byte(undecodableFrontmatter),
			AuthoredBytes: []byte(undecodableFrontmatter),
			Artifact:      &manifest.Artifact{Type: manifest.TypeAgent, Version: "1.0.0", Body: "body"},
		}
		wantHookManifestRefusal(t, s.loadArtifactFromOverlay(rec, map[string]any{}), calls, dest)
	})
	t.Run("no hooks", func(t *testing.T) {
		t.Parallel()
		dest := t.TempDir()
		s := newTestServer(t, &config{harness: "none", materializeRoot: dest, verifyPolicy: sign.PolicyNever})
		out := s.deliverLoadArtifact(fixtureResp("team/x", undecodableFrontmatter), deliverOpts{harness: "none", destination: dest})
		if m, _ := out.(map[string]any); m["code"] != nil {
			t.Fatalf("result = %v, want the load to materialize", out)
		}
		if _, err := os.Stat(filepath.Join(dest, "team/x", "ARTIFACT.md")); err != nil {
			t.Errorf("ARTIFACT.md not written: %v", err)
		}
	})
}

// skillWithMetadataSensitivity is a SKILL.md whose metadata resolves the
// skill's sensitivity to high.
const skillWithMetadataSensitivity = "---\nname: s\ndescription: d\nmetadata:\n  sensitivity: high\n---\n\nbody\n"

// Spec: §6.6, §4.3.4 — a hook receives the skill's resolved fields: an
// ARTIFACT.md whose merge key supplies sensitivity low beside a SKILL.md
// whose metadata resolves it to high hands the hook high, on the
// registry-served path and on the workspace overlay.
func TestDeliver_HookReceivesTheResolvedSkillFields(t *testing.T) {
	t.Parallel()
	fm := "---\ntype: skill\nversion: 1.0.0\n<<: {sensitivity: low}\n---\n"
	t.Run("registry-served", func(t *testing.T) {
		t.Parallel()
		dest := t.TempDir()
		s := newTestServer(t, &config{harness: "none", materializeRoot: dest, verifyPolicy: sign.PolicyNever})
		var seen map[string]any
		s.hooks = []hook.Hook{ctxHook{seen: &seen}}
		resp := sealDelivery(loadArtifactResponse{
			ID: "team/s", Type: "skill", Version: "1.0.0", Frontmatter: fm, SkillRaw: skillWithMetadataSensitivity,
			ContentHash: "sha256:" + version.CanonicalContentHash([]byte(fm), []byte(skillWithMetadataSensitivity), nil),
		})
		if m, _ := s.deliverLoadArtifact(resp, deliverOpts{harness: "none", destination: dest}).(map[string]any); m["code"] != nil {
			t.Fatalf("result = %v", m)
		}
		if seen["sensitivity"] != "high" || seen["type"] != "skill" {
			t.Errorf("hook manifest = %v, want sensitivity high", seen)
		}
	})
	t.Run("overlay", func(t *testing.T) {
		t.Parallel()
		dest := t.TempDir()
		s := newTestServer(t, &config{harness: "none", materializeRoot: dest, verifyPolicy: sign.PolicyNever})
		var seen map[string]any
		s.hooks = []hook.Hook{ctxHook{seen: &seen}}
		rec := &filesystem.ArtifactRecord{
			ID:            "personal/s",
			ArtifactBytes: []byte(fm),
			AuthoredBytes: []byte(fm),
			SkillBytes:    []byte(skillWithMetadataSensitivity),
			Artifact:      &manifest.Artifact{Type: manifest.TypeSkill, Version: "1.0.0", Sensitivity: manifest.SensitivityHigh},
		}
		if m, _ := s.loadArtifactFromOverlay(rec, map[string]any{}).(map[string]any); m["code"] != nil {
			t.Fatalf("result = %v", m)
		}
		if seen["sensitivity"] != "high" {
			t.Errorf("hook manifest = %v, want sensitivity high", seen)
		}
	})
}

// skillResp seals a registry-served skill response.
func skillResp(id, ver, fm, skillRaw, body string) loadArtifactResponse {
	skill := skillRaw
	if skill == "" {
		skill = fm + body
	}
	return sealDelivery(loadArtifactResponse{
		ID: id, Type: "skill", Version: ver, Frontmatter: fm, SkillRaw: skillRaw, ManifestBody: body,
		ContentHash: "sha256:" + version.CanonicalContentHash([]byte(fm), []byte(skill), nil),
	})
}

// Spec: §6.6, §4.3.4 — the hook resolves the bytes the adapter resolves: with
// no skill_raw, the adapter's SKILL.md is the frontmatter and the manifest
// body, so a metadata value in that document reaches the hook. A skill whose
// version the registry assigned, which its files do not declare, hands the
// hook the served version.
func TestDeliver_HookManifestMatchesTheAdapterSource(t *testing.T) {
	t.Parallel()
	t.Run("no skill_raw", func(t *testing.T) {
		t.Parallel()
		dest := t.TempDir()
		s := newTestServer(t, &config{harness: "none", materializeRoot: dest, verifyPolicy: sign.PolicyNever})
		var seen map[string]any
		s.hooks = []hook.Hook{ctxHook{seen: &seen}}
		fm := "---\nname: s\ndescription: d\ntype: skill\nversion: 1.0.0\nmetadata:\n  tags: a, b\n---\n"
		resp := skillResp("team/s", "1.0.0", fm, "", "\nbody\n")
		if m, _ := s.deliverLoadArtifact(resp, deliverOpts{harness: "none", destination: dest}).(map[string]any); m["code"] != nil {
			t.Fatalf("result = %v", m)
		}
		if tags, _ := seen["tags"].([]any); len(tags) != 2 || tags[0] != "a" {
			t.Errorf("hook manifest = %v, want the metadata tags", seen)
		}
	})
	t.Run("registry-assigned version", func(t *testing.T) {
		t.Parallel()
		dest := t.TempDir()
		s := newTestServer(t, &config{harness: "none", materializeRoot: dest, verifyPolicy: sign.PolicyNever})
		var seen map[string]any
		s.hooks = []hook.Hook{ctxHook{seen: &seen}}
		resp := skillResp("team/s", "0.0.0-auto.2", "---\ntype: skill\n---\n", skillWithMetadataSensitivity, "")
		if m, _ := s.deliverLoadArtifact(resp, deliverOpts{harness: "none", destination: dest}).(map[string]any); m["code"] != nil {
			t.Fatalf("result = %v", m)
		}
		if seen["version"] != "0.0.0-auto.2" {
			t.Errorf("hook manifest = %v, want the served version", seen)
		}
	})
}

// Spec: §6.6 — an overlay record with no parsed artifact serves no version,
// so the hook manifest takes none from it.
func TestOverlayVersion(t *testing.T) {
	t.Parallel()
	if v := overlayVersion(&filesystem.ArtifactRecord{}); v != "" {
		t.Errorf("overlayVersion of a record with no artifact = %q, want empty", v)
	}
	if v := overlayVersion(&filesystem.ArtifactRecord{Artifact: &manifest.Artifact{Version: "1.2.0"}}); v != "1.2.0" {
		t.Errorf("overlayVersion = %q, want 1.2.0", v)
	}
}
