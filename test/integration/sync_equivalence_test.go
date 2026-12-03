package integration

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/lennylabs/podium/internal/testharness"
	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/filesystem"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/sync"
)

// referenceRegistryPath returns the absolute path to the shared reference
// fixture, resolved from this test file's location so it runs from any cwd.
func referenceRegistryPath(t testing.TB) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatalf("runtime.Caller failed")
	}
	root := filepath.Join(filepath.Dir(file), "..", "..")
	return filepath.Join(root, "testdata", "registries", "reference")
}

// Spec: §11 (Filesystem ↔ server equivalence test) / §2.2 (Shared library
// code) — a `podium sync` against a filesystem-source registry and a
// `podium sync` against a server pointed at the same directory produce
// byte-identical materialized output (manifest bodies, bundled resources,
// harness-adapter output) and the same lock-file artifacts list for the same
// target and profile. The server consumer runs in-process through
// server.NewFromFilesystem, the same shared library bootstrap the standalone
// `--layer-path` server uses, so the test owns its lifecycle and never blocks.
//
// Spec: §4.3.4 (SKILL.md field allocation) — every harness adapter that writes
// a skill's SKILL.md derives `compatibility` from runtime_requirements and
// sandbox_profile, and `none` derives nothing. The cursor arm covers an
// adapter that reaches the derivation through skillOut. codex, opencode, and
// pi are absent because the reference fixture carries §6.9 untranslatable
// cells for them, so sync.Run fails before any comparison.
//
// Spec: §7.5.8 — both sources emit the same listing report for the same
// target and budget, and the none adapter emits none.
//
// Spec: §11, §2.2, §4.3.4, §13.11.3 — the fixture's plain skills, the overlay
// that omits version, and the overlay that declares it report the same
// versions and materialize the same bytes under both registry sources. The
// filesystem source reports 0.0.0-auto.0 for the version-less skill, and the
// server assigns it on its first ingest into an empty store.
func TestSyncEquivalence_FilesystemVsServerByteIdentical(t *testing.T) {
	t.Parallel()
	dir := referenceRegistryPath(t)

	// The reference run-variance skill declares runtime_requirements and
	// sandbox_profile, and its authored SKILL.md omits compatibility, so each
	// deriving harness writes this line. Byte equality alone also holds when
	// neither tree carries the line, so the presence check runs first.
	const wantCompat = `compatibility: "Requires Python >=3.10; sandbox: read-only-fs"`
	derivedSkillPath := map[string]string{
		"claude-code": ".claude/skills/run-variance/SKILL.md",
		"cursor":      ".cursor/skills/run-variance/SKILL.md",
	}

	for _, adapterID := range []string{"none", "claude-code", "cursor"} {
		adapterID := adapterID
		t.Run(adapterID, func(t *testing.T) {
			t.Parallel()

			// Filesystem-source sync.
			fsTarget := t.TempDir()
			fsRes, err := sync.Run(sync.Options{
				Delivery:     neverDelivery,
				RegistryPath: dir,
				Target:       fsTarget,
				AdapterID:    adapterID,
			})
			if err != nil {
				t.Fatalf("filesystem sync.Run: %v", err)
			}

			// Server-source sync against the same directory. The standalone
			// bootstrap resolves an anonymous public identity, so visibility
			// is bypassed and both consumers see the same artifact set.
			srv, err := server.NewFromFilesystem(dir)
			if err != nil {
				t.Fatalf("NewFromFilesystem: %v", err)
			}
			ts := httptest.NewServer(srv.Handler())
			t.Cleanup(ts.Close)

			srvTarget := t.TempDir()
			srvRes, err := sync.Run(sync.Options{
				Delivery:     neverDelivery,
				RegistryPath: ts.URL,
				Target:       srvTarget,
				AdapterID:    adapterID,
			})
			if err != nil {
				t.Fatalf("server sync.Run: %v", err)
			}

			// The materialized trees must be byte-identical, excluding the
			// lock file (its target path, timestamps, and source provenance
			// legitimately differ between the two consumers).
			fsTree := materializedTree(t, fsTarget)
			srvTree := materializedTree(t, srvTarget)
			if len(fsTree) == 0 {
				t.Fatalf("filesystem sync materialized nothing")
			}
			if path, ok := derivedSkillPath[adapterID]; ok {
				body, present := fsTree[path]
				if !present {
					t.Fatalf("%s: %s not materialized", adapterID, path)
				}
				if !strings.Contains(body, wantCompat) {
					t.Errorf("%s: %s lacks %q:\n%s", adapterID, path, wantCompat, body)
				}
			}
			assertPlainSkillTree(t, adapterID, dir, fsTree)
			assertTreesEqual(t, fsTree, srvTree)

			// The lock-file artifacts list (id + version) must match.
			if got, want := artifactKeys(srvRes), artifactKeys(fsRes); !equalStringSlices(got, want) {
				t.Errorf("artifacts list mismatch:\n filesystem=%v\n server=    %v", want, got)
			}
			assertPlainSkillLockVersions(t, fsTarget)

			// §11 names the lock-file artifacts: list among the four things the
			// two modes must produce identically, and the id and version alone do
			// not carry it. content_hash is what the §14.11 reproducibility triple
			// is pinned on and was computed from a different input on each side,
			// and the two consumers emitted the list in different orders. The
			// enclosing LockFile is not compared, because its target path,
			// timestamps, and source provenance legitimately differ.
			assertLockArtifactsEqual(t, fsTarget, srvTarget)

			// §7.5.8: the listing report is a function of the resolved set, so
			// both sources report the same listing for one budget. The none
			// adapter computes no listing.
			b := sync.DefaultListingBudget(adapterID)
			b.MaxEntryChars = 20
			fsListing, srvListing := sync.Listing(fsRes, b), sync.Listing(srvRes, b)
			if adapterID == "none" {
				if fsListing != nil || srvListing != nil {
					t.Errorf("none listing = %+v / %+v, want nil for both", fsListing, srvListing)
				}
				return
			}
			if fsListing == nil || fsListing.Entries == 0 {
				t.Fatalf("filesystem listing = %+v, want entries", fsListing)
			}
			if !reflect.DeepEqual(fsListing, srvListing) {
				t.Errorf("listing mismatch:\n filesystem=%+v\n server=    %+v", fsListing, srvListing)
			}
		})
	}
}

// plainSkillVersions maps each plain-skill fixture package of the reference
// registry to the version both registry sources report for it. The first is
// registry-assigned, the second comes from its SKILL.md metadata.version, the
// overlay of plain-skills/overlay-unversioned omits version so its SKILL.md
// metadata.version applies, and the overlay of notes/versioned-child declares
// the version over a SKILL.md that carries none.
var plainSkillVersions = map[string]string{
	"plain-skills/unversioned":         "0.0.0-auto.0",
	"plain-skills/versioned":           "1.0.0",
	"plain-skills/overlay-unversioned": "1.0.0",
	"notes/versioned-child":            "1.0.0",
}

// assertPlainSkillLockVersions asserts that the lock under target records
// every plain-skill fixture ID, and that each of its entries carries the
// expected version. assertLockArtifactsEqual then holds the other mode to the
// same entries, so a server that read the version back out of a served
// ARTIFACT.md that omits it fails there.
func assertPlainSkillLockVersions(t *testing.T, target string) {
	t.Helper()
	lock, err := sync.ReadLock(target)
	if err != nil {
		t.Fatalf("reading the lock: %v", err)
	}
	seen := map[string]bool{}
	for _, a := range lock.Artifacts {
		want, ok := plainSkillVersions[a.ID]
		if !ok {
			continue
		}
		seen[a.ID] = true
		if a.Version != want {
			t.Errorf("lock entry %s (%s): version %q, want %q", a.ID, a.MaterializedPath, a.Version, want)
		}
	}
	for id := range plainSkillVersions {
		if !seen[id] {
			t.Errorf("the lock records no entry for %s", id)
		}
	}
}

// assertPlainSkillTree pins what the plain-skill fixture packages materialize
// to. Byte equality between the modes also holds when both write the same
// wrong tree, so the layout is checked on one side before the comparison.
func assertPlainSkillTree(t *testing.T, adapterID, registry string, tree map[string]string) {
	t.Helper()
	switch adapterID {
	case "none":
		assertNonePlainSkillTree(t, registry, tree)
	case "claude-code":
		for id := range plainSkillVersions {
			path := ".claude/skills/" + id[strings.LastIndex(id, "/")+1:] + "/SKILL.md"
			if _, ok := tree[path]; !ok {
				t.Errorf("claude-code: %s not materialized for %s", path, id)
			}
		}
	}
}

// assertNonePlainSkillTree checks the none layout of the plain-skill fixture.
// Spec: §6.7, §4.3.4 — a skill with no ARTIFACT.md materializes as a plain
// Agent Skills directory, and an authored overlay is written as authored,
// both the overlay that omits version and the overlay that declares it.
func assertNonePlainSkillTree(t *testing.T, registry string, tree map[string]string) {
	t.Helper()
	for _, id := range []string{"plain-skills/unversioned", "plain-skills/versioned"} {
		if _, ok := tree[id+"/SKILL.md"]; !ok {
			t.Errorf("none: %s/SKILL.md not materialized", id)
		}
		if _, ok := tree[id+"/ARTIFACT.md"]; ok {
			t.Errorf("none: %s/ARTIFACT.md materialized for a skill with no ARTIFACT.md", id)
		}
	}

	overlays := map[string]string{
		"plain-skills/overlay-unversioned": filepath.Join("org-defaults", "plain-skills", "overlay-unversioned"),
		"notes/versioned-child":            filepath.Join("personal", "notes", "versioned-child"),
	}
	for id, dir := range overlays {
		authored, err := os.ReadFile(filepath.Join(registry, dir, "ARTIFACT.md"))
		if err != nil {
			t.Fatalf("reading the authored overlay of %s: %v", id, err)
		}
		if got := tree[id+"/ARTIFACT.md"]; got != string(authored) {
			t.Errorf("none: %s/ARTIFACT.md differs from the authored bytes:\n got= %q\n want=%q", id, got, authored)
		}
	}
}

// Spec: §11 (Filesystem ↔ server equivalence test) / §2.2 (Shared library
// code) — two artifacts contending for one §6.7 config-merge target and two
// contending for one inject target compose identically under both registry
// sources. The reference fixture cannot show it, because it carries one
// artifact per merge destination.
//
// Each colliding pair straddles the two layers with canonical IDs that sort
// opposite to layer_order:, which is what makes the arms non-vacuous. Walk
// emits alphabetically by canonical ID within one layer, which is the order
// dedupeLatest produces globally for the server source, so a pair sitting
// inside one layer folds in the same sequence under both sources whether or
// not the materialization set is ordered by §7.5.
func TestSyncEquivalence_SharedMergeTargetsAreByteIdentical(t *testing.T) {
	t.Parallel()
	dir := collidingRegistry(t)

	// The fixture uses only types both harnesses grade ✓ in §6.7.1, so both
	// materialize the whole set.
	for _, adapterID := range []string{"claude-code", "codex"} {
		adapterID := adapterID
		t.Run(adapterID, func(t *testing.T) {
			t.Parallel()

			fsTarget := t.TempDir()
			fsRes, err := sync.Run(sync.Options{
				Delivery:     neverDelivery,
				RegistryPath: dir,
				Target:       fsTarget,
				AdapterID:    adapterID,
			})
			if err != nil {
				t.Fatalf("filesystem sync.Run: %v", err)
			}

			srv, err := server.NewFromFilesystem(dir)
			if err != nil {
				t.Fatalf("NewFromFilesystem: %v", err)
			}
			ts := httptest.NewServer(srv.Handler())
			t.Cleanup(ts.Close)

			srvTarget := t.TempDir()
			if _, err := sync.Run(sync.Options{
				Delivery:     neverDelivery,
				RegistryPath: ts.URL,
				Target:       srvTarget,
				AdapterID:    adapterID,
			}); err != nil {
				t.Fatalf("server sync.Run: %v", err)
			}

			fsTree := materializedTree(t, fsTarget)
			srvTree := materializedTree(t, srvTarget)
			if len(fsTree) == 0 {
				t.Fatalf("filesystem sync materialized nothing")
			}
			assertTreesEqual(t, fsTree, srvTree)
			assertLockArtifactsEqual(t, fsTarget, srvTarget)

			if len(fsRes.Artifacts) != 4 {
				t.Fatalf("expected the four fixture artifacts, got %d", len(fsRes.Artifacts))
			}

			// The shared targets carry the collision, so assert the order
			// inside them directly. Byte equality alone would also hold if
			// neither mode wrote the pair.
			if adapterID == "claude-code" {
				// Both hook fragments carry an array under the same native
				// event key and deepMerge concatenates them, so the collision
				// surfaces as the concatenated array's element order.
				assertClaudeHookOrder(t, fsTree, "a-hooks/audit", "z-hooks/notify")
			} else {
				// Codex splices whole marker-delimited blocks, so the
				// collision surfaces as the block order in each file.
				assertBlockOrder(t, fsTree, "AGENTS.md", "a-rules/policy", "z-rules/style")
				assertBlockOrder(t, fsTree, ".codex/config.toml", "a-hooks/audit", "z-hooks/notify")
			}

			// Spec: §11 (idempotency) — a second sync over the same target
			// reports no change.
			for target, mode := range map[string]string{fsTarget: "filesystem", srvTarget: "server"} {
				registryPath := dir
				if mode == "server" {
					registryPath = ts.URL
				}
				res, err := sync.Run(sync.Options{
					Delivery:     neverDelivery,
					RegistryPath: registryPath,
					Target:       target,
					AdapterID:    adapterID,
				})
				if err != nil {
					t.Fatalf("second %s sync.Run: %v", mode, err)
				}
				if res.Changed {
					t.Errorf("the second %s sync reported the target as changed", mode)
				}
			}
		})
	}
}

// collidingRegistry writes a two-layer registry in which each colliding pair
// straddles the layers and the canonical IDs sort opposite to layer_order:.
// Both layers are public so the server source's anonymous identity sees the
// same set the filesystem source walks.
func collidingRegistry(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	hook := func(description, action string) string {
		return "---\ntype: hook\nversion: 1.0.0\ndescription: " + description +
			"\nsensitivity: low\nhook_event: pre_tool_use\nhook_action: " + action + "\n---\n\n" + description + "\n"
	}
	rule := func(description, globs string) string {
		return "---\ntype: rule\nversion: 1.0.0\ndescription: " + description +
			"\nsensitivity: low\nrule_mode: glob\nrule_globs: \"" + globs + "\"\n---\n\n" + description + "\n"
	}
	testharness.WriteTree(t, dir,
		testharness.WriteTreeOption{
			Path:    ".registry-config",
			Content: "multi_layer: true\nlayer_order:\n  - org-defaults\n  - team-finance\n",
		},
		testharness.WriteTreeOption{Path: "org-defaults/.layer-config", Content: "visibility:\n  public: true\n"},
		testharness.WriteTreeOption{Path: "team-finance/.layer-config", Content: "visibility:\n  public: true\n"},
		testharness.WriteTreeOption{
			Path:    "org-defaults/z-hooks/notify/ARTIFACT.md",
			Content: hook("Notify on every tool call.", "notify-send podium"),
		},
		testharness.WriteTreeOption{
			Path:    "team-finance/a-hooks/audit/ARTIFACT.md",
			Content: hook("Audit every tool call.", "audit-log podium"),
		},
		testharness.WriteTreeOption{
			Path:    "org-defaults/z-rules/style/ARTIFACT.md",
			Content: rule("Apply the org style rules.", "src/**/*.ts"),
		},
		testharness.WriteTreeOption{
			Path:    "team-finance/a-rules/policy/ARTIFACT.md",
			Content: rule("Apply the finance policy rules.", "src/finance/**/*.ts"),
		},
	)
	return dir
}

// Spec: §11, §2.2, §4.6 (Same-ID copies), §13.11.3 — Filesystem ↔ server
// equivalence test with a same-ID pair: a registry whose two layers each hold
// a copy of shared/clash, beside finance/ledger, which one layer holds,
// materializes byte-identically under both registry sources. The filesystem
// source keeps the higher-precedence copy and reports the overridden one
// without dropping anything, the server source stores both copies and serves
// the higher-precedence layer's, and both lock files record that layer. The
// lower layer's copy of shared/legacy declares extends:, so the §4.6
// no-inheritance rule refuses it before the walk chooses among copies, and
// both sources serve the plain higher copy.
func TestSyncEquivalence_SameIDCopiesAreByteIdentical(t *testing.T) {
	t.Parallel()
	dir := crossLayerCollisionRegistry(t)

	for _, adapterID := range []string{"none", "claude-code"} {
		adapterID := adapterID
		t.Run(adapterID, func(t *testing.T) {
			t.Parallel()

			fsTarget := t.TempDir()
			fsRes, err := sync.Run(sync.Options{
				Delivery:     neverDelivery,
				RegistryPath: dir,
				Target:       fsTarget,
				AdapterID:    adapterID,
			})
			if err != nil {
				t.Fatalf("filesystem sync.Run: %v", err)
			}

			srv, err := server.NewFromFilesystem(dir)
			if err != nil {
				t.Fatalf("NewFromFilesystem: %v", err)
			}
			ts := httptest.NewServer(srv.Handler())
			t.Cleanup(ts.Close)

			srvTarget := t.TempDir()
			srvRes, err := sync.Run(sync.Options{
				Delivery:     neverDelivery,
				RegistryPath: ts.URL,
				Target:       srvTarget,
				AdapterID:    adapterID,
			})
			if err != nil {
				t.Fatalf("server sync.Run: %v", err)
			}

			fsTree := materializedTree(t, fsTarget)
			srvTree := materializedTree(t, srvTarget)
			if len(fsTree) == 0 {
				t.Fatalf("filesystem sync materialized nothing")
			}
			assertTreesEqual(t, fsTree, srvTree)
			if got, want := artifactKeys(srvRes), artifactKeys(fsRes); !equalStringSlices(got, want) {
				t.Errorf("artifacts list mismatch:\n filesystem=%v\n server=    %v", want, got)
			}
			assertLockArtifactsEqual(t, fsTarget, srvTarget)

			// Byte equality alone would also hold if both sources served the
			// lower copy, so pin which copy each tree carries.
			assertTreeHolds(t, fsTree, "shared/clash", "from-team clash")
			assertTreeHolds(t, fsTree, "finance/ledger", "finance ledger")
			assertTreeHolds(t, fsTree, "shared/legacy", "from-team legacy")
			for _, body := range fsTree {
				if strings.Contains(body, "from-org clash") {
					t.Errorf("the overridden org-defaults copy of shared/clash was materialized")
				}
				if strings.Contains(body, "from-org legacy") {
					t.Errorf("the refused org-defaults copy of shared/legacy was materialized")
				}
			}
			for _, target := range []string{fsTarget, srvTarget} {
				lock, err := sync.ReadLock(target)
				if err != nil || lock == nil {
					t.Fatalf("ReadLock(%s): %v", target, err)
				}
				for _, a := range lock.Artifacts {
					if a.ID == "shared/clash" && a.Layer != "team-finance" {
						t.Errorf("lock entry of shared/clash records layer %q, want team-finance", a.Layer)
					}
				}
			}

			want := []layer.Drop{
				layer.RemovedFeatureDrop("shared/legacy", layer.ExtendsRemovedConstraint, layer.ExtendsRemovedReason),
			}
			if !reflect.DeepEqual(fsRes.Dropped, want) {
				t.Errorf("filesystem Dropped = %+v, want %+v", fsRes.Dropped, want)
			}
			wantShadows := []filesystem.Shadow{{ArtifactID: "shared/clash", Layer: "team-finance", Overridden: "org-defaults"}}
			if !reflect.DeepEqual(fsRes.Shadowed, wantShadows) {
				t.Errorf("filesystem Shadowed = %+v, want %+v", fsRes.Shadowed, wantShadows)
			}
			if len(srvRes.Dropped) != 0 || len(srvRes.Shadowed) != 0 {
				t.Errorf("server Dropped = %+v Shadowed = %+v, want none", srvRes.Dropped, srvRes.Shadowed)
			}
		})
	}
}

// crossLayerCollisionRegistry writes a two-layer registry in which
// team-finance contributes a copy of shared/clash beside the org-defaults
// copy, and finance/ledger has one copy. The org-defaults copy of
// shared/legacy declares extends:, and team-finance contributes a plain copy
// of the same ID. Both layers are public so the server source's anonymous
// identity sees the same set the filesystem source walks.
func crossLayerCollisionRegistry(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	standInArtifact := func(description, extends string) string {
		fm := "---\ntype: agent\nversion: 1.0.0\ndescription: " + description + "\nsensitivity: low\n"
		if extends != "" {
			fm += "extends: " + extends + "\n"
		}
		return fm + "---\n\n" + description + "\n"
	}
	testharness.WriteTree(t, dir,
		testharness.WriteTreeOption{
			Path:    ".registry-config",
			Content: "multi_layer: true\nlayer_order:\n  - org-defaults\n  - team-finance\n",
		},
		testharness.WriteTreeOption{Path: "org-defaults/.layer-config", Content: "visibility:\n  public: true\n"},
		testharness.WriteTreeOption{Path: "team-finance/.layer-config", Content: "visibility:\n  public: true\n"},
		testharness.WriteTreeOption{Path: "org-defaults/shared/clash/ARTIFACT.md", Content: standInArtifact("from-org clash", "")},
		testharness.WriteTreeOption{Path: "team-finance/shared/clash/ARTIFACT.md", Content: standInArtifact("from-team clash", "")},
		testharness.WriteTreeOption{Path: "team-finance/finance/ledger/ARTIFACT.md", Content: standInArtifact("finance ledger", "")},
		testharness.WriteTreeOption{Path: "org-defaults/shared/legacy/ARTIFACT.md", Content: standInArtifact("from-org legacy", "finance/ledger")},
		testharness.WriteTreeOption{Path: "team-finance/shared/legacy/ARTIFACT.md", Content: standInArtifact("from-team legacy", "")},
	)
	return dir
}

// assertTreeHolds asserts that some materialized file under a path naming the
// artifact's leaf name carries the given text. It reads the adapter-specific
// layout loosely so the same check serves every adapter: none writes the agent
// under <id>/, and claude-code writes it as .claude/agents/<leaf>.md.
func assertTreeHolds(t *testing.T, tree map[string]string, id, text string) {
	t.Helper()
	leaf := id[strings.LastIndex(id, "/")+1:]
	for path, body := range tree {
		if strings.Contains(path, leaf) && strings.Contains(body, text) {
			return
		}
	}
	t.Errorf("no materialized file for %q carries %q", id, text)
}

// assertClaudeHookOrder asserts that the hook entries concatenated into
// .claude/settings.json under the native PreToolUse key appear in the given
// artifact-ID order. Each entry carries its artifact ID under x-podium-id.
func assertClaudeHookOrder(t *testing.T, tree map[string]string, want ...string) {
	t.Helper()
	body, ok := tree[".claude/settings.json"]
	if !ok {
		t.Fatalf(".claude/settings.json was not materialized")
	}
	var settings struct {
		Hooks map[string][]struct {
			ID string `json:"x-podium-id"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal([]byte(body), &settings); err != nil {
		t.Fatalf("parsing .claude/settings.json: %v", err)
	}
	entries := settings.Hooks["PreToolUse"]
	got := make([]string, 0, len(entries))
	for _, e := range entries {
		got = append(got, e.ID)
	}
	if !equalStringSlices(got, want) {
		t.Errorf("PreToolUse hook order:\n got= %v\n want=%v", got, want)
	}
}

// assertBlockOrder asserts that the Podium-managed inject blocks in a
// marker-delimited file appear in the given artifact-ID order.
func assertBlockOrder(t *testing.T, tree map[string]string, path string, want ...string) {
	t.Helper()
	body, ok := tree[path]
	if !ok {
		t.Fatalf("%s was not materialized", path)
	}
	at := make([]int, 0, len(want))
	for _, id := range want {
		i := strings.Index(body, "podium:begin:"+id)
		if i < 0 {
			t.Fatalf("%s carries no block for %q", path, id)
		}
		at = append(at, i)
	}
	for i := 1; i < len(at); i++ {
		if at[i-1] > at[i] {
			t.Errorf("%s block order: %q must precede %q", path, want[i-1], want[i])
		}
	}
}

// Spec: §6.4 — the workspace overlay merges as the highest-precedence
// layer for a server source. The consumer merges it client-side because the
// developer's overlay directory is local to the machine running podium sync; the
// server pointed at the reference fixture cannot see it. The overlay overrides an
// artifact the server also serves, and that override must win in the materialized
// output. The server runs in-process so the test owns its lifecycle.
func TestSyncServerSource_WorkspaceOverlayWins(t *testing.T) {
	t.Parallel()
	dir := referenceRegistryPath(t)

	srv, err := server.NewFromFilesystem(dir)
	if err != nil {
		t.Fatalf("NewFromFilesystem: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	// Stage a workspace overlay overriding notes/journal (served by the
	// reference fixture's personal layer) with a distinct body.
	overlayDir := t.TempDir()
	overlayBody := "---\ntype: agent\nversion: 9.9.9\ndescription: overlay override\nsensitivity: low\n---\n\noverlay wins\n"
	testharness.WriteTree(t, overlayDir, testharness.WriteTreeOption{
		Path:    "notes/journal/ARTIFACT.md",
		Content: overlayBody,
	})

	target := t.TempDir()
	if _, err := sync.Run(sync.Options{
		Delivery:     neverDelivery,
		RegistryPath: ts.URL,
		Target:       target,
		AdapterID:    "none",
		OverlayPath:  overlayDir,
	}); err != nil {
		t.Fatalf("server sync.Run with overlay: %v", err)
	}
	got := testharness.ReadTree(t, target)["notes/journal/ARTIFACT.md"]
	if got != overlayBody {
		t.Errorf("overlay did not override the server artifact:\n got=%q\n want=%q", got, overlayBody)
	}
}

// materializedTree reads the target tree minus the lock file.
func materializedTree(t testing.TB, target string) map[string]string {
	t.Helper()
	full := testharness.ReadTree(t, target)
	out := make(map[string]string, len(full))
	for path, content := range full {
		if strings.HasPrefix(path, ".podium/sync.lock") {
			continue
		}
		out[path] = content
	}
	return out
}

// assertTreesEqual fails with a focused diff when the two trees differ.
func assertTreesEqual(t testing.TB, want, got map[string]string) {
	t.Helper()
	for path, wantContent := range want {
		gotContent, ok := got[path]
		if !ok {
			t.Errorf("server tree missing %q present in filesystem tree", path)
			continue
		}
		if gotContent != wantContent {
			t.Errorf("content mismatch at %q:\n filesystem=%q\n server=    %q", path, wantContent, gotContent)
		}
	}
	for path := range got {
		if _, ok := want[path]; !ok {
			t.Errorf("server tree has extra %q absent from filesystem tree", path)
		}
	}
}

// artifactKeys returns the sorted "id@version" keys for a sync result, the
// in-memory equivalent of the lock-file artifacts list.
func artifactKeys(res *sync.Result) []string {
	out := make([]string, 0, len(res.Artifacts))
	for _, a := range res.Artifacts {
		out = append(out, a.ID+"@"+a.Version)
	}
	sort.Strings(out)
	return out
}

func equalStringSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// assertLockArtifactsEqual compares the artifacts: list each consumer wrote,
// position for position and field for field: the id, the version, the content
// hash, the layer that supplied it, and where it landed. The lists are compared
// as written, because §7.5.3 states the list's order as a property of the lock
// file and §7.5 gives both consumers the same materialization order, so a
// divergence in either the order or the records fails here.
func assertLockArtifactsEqual(t *testing.T, fsTarget, srvTarget string) {
	t.Helper()
	fsLock, err := sync.ReadLock(fsTarget)
	if err != nil {
		t.Fatalf("reading the filesystem lock: %v", err)
	}
	srvLock, err := sync.ReadLock(srvTarget)
	if err != nil {
		t.Fatalf("reading the server lock: %v", err)
	}
	if len(fsLock.Artifacts) == 0 {
		t.Fatalf("the filesystem lock recorded no artifacts")
	}
	if len(fsLock.Artifacts) != len(srvLock.Artifacts) {
		t.Fatalf("lock artifact count: filesystem=%d server=%d", len(fsLock.Artifacts), len(srvLock.Artifacts))
	}
	for i, want := range fsLock.Artifacts {
		got := srvLock.Artifacts[i]
		if !reflect.DeepEqual(got, want) {
			t.Errorf("lock artifact %d differs between the modes:\n filesystem=%+v\n server=    %+v", i, want, got)
		}
	}
}
