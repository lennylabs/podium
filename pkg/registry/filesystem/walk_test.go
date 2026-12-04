package filesystem

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/lennylabs/podium/internal/testharness"
	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/manifest"
	"github.com/lennylabs/podium/pkg/version"
)

const skillArtifact = `---
type: skill
version: 1.0.0
---

`

const skillBody = `---
name: %s
description: %s
---

Body for %s.
`

const agentArtifact = `---
type: agent
version: 1.0.0
description: %s
---

Body for %s.
`

// Spec: §4.2 Registry Layout — Walk discovers every ARTIFACT.md under each
// layer and emits records keyed by canonical artifact ID (the path under
// the layer root).
func TestWalk_FindsAllArtifactsInLayer(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	testharness.WriteTree(t, root,
		testharness.WriteTreeOption{
			Path:    "greetings/hello-world/ARTIFACT.md",
			Content: skillArtifact,
		},
		testharness.WriteTreeOption{
			Path:    "greetings/hello-world/SKILL.md",
			Content: stringf(skillBody, "hello-world", "Say hi", "hello-world"),
		},
		testharness.WriteTreeOption{
			Path:    "greetings/good-morning/ARTIFACT.md",
			Content: skillArtifact,
		},
		testharness.WriteTreeOption{
			Path:    "greetings/good-morning/SKILL.md",
			Content: stringf(skillBody, "good-morning", "Morning hi", "good-morning"),
		},
		testharness.WriteTreeOption{
			Path:    "company-glossary/ARTIFACT.md",
			Content: stringf(agentArtifact, "Glossary", "glossary"),
		},
	)
	reg, err := Open(root)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	got, err := reg.Walk(WalkOptions{})
	if err != nil {
		t.Fatalf("Walk: %v", err)
	}
	wantIDs := []string{
		"company-glossary",
		"greetings/good-morning",
		"greetings/hello-world",
	}
	if len(got) != len(wantIDs) {
		t.Fatalf("got %d artifacts, want %d (%v)", len(got), len(wantIDs), idsOf(got))
	}
	for i, want := range wantIDs {
		if got[i].ID != want {
			t.Errorf("Walk[%d].ID = %q, want %q", i, got[i].ID, want)
		}
	}
}

// Spec: §4.3.4 SKILL.md compliance — type: skill artifact missing SKILL.md
// fails Walk with a structured error message.
func TestWalk_SkillMissingSkillMDFails(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	testharness.WriteTree(t, root,
		testharness.WriteTreeOption{
			Path:    "greetings/hello/ARTIFACT.md",
			Content: skillArtifact,
		},
	)
	reg, err := Open(root)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	_, err = reg.Walk(WalkOptions{})
	if err == nil {
		t.Fatalf("expected error for missing SKILL.md")
	}
	if !strings.Contains(err.Error(), "missing SKILL.md") {
		t.Errorf("error %q missing 'missing SKILL.md'", err)
	}
}

// Spec: §4.4 Bundled Resources — files alongside ARTIFACT.md (and
// SKILL.md for skills) are captured as bundled resources.
func TestWalk_CapturesBundledResources(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	testharness.WriteTree(t, root,
		testharness.WriteTreeOption{
			Path:    "finance/run-variance/ARTIFACT.md",
			Content: skillArtifact,
		},
		testharness.WriteTreeOption{
			Path:    "finance/run-variance/SKILL.md",
			Content: stringf(skillBody, "run-variance", "variance", "run-variance"),
		},
		testharness.WriteTreeOption{
			Path:    "finance/run-variance/scripts/variance.py",
			Content: "print('variance')\n",
		},
		testharness.WriteTreeOption{
			Path:    "finance/run-variance/references/explained.md",
			Content: "# explained\n",
		},
	)
	reg, err := Open(root)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	got, err := reg.Walk(WalkOptions{})
	if err != nil {
		t.Fatalf("Walk: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d artifacts, want 1", len(got))
	}
	rec := got[0]
	if string(rec.Resources["scripts/variance.py"]) != "print('variance')\n" {
		t.Errorf("scripts/variance.py = %q", rec.Resources["scripts/variance.py"])
	}
	if string(rec.Resources["references/explained.md"]) != "# explained\n" {
		t.Errorf("references/explained.md missing")
	}
}

// Spec: §4.6 (Same-ID copies), §13.11.3 — two layers that contribute one
// canonical ID hold two copies of it, and the default walk keeps the copy of
// the higher-precedence layer without failing, with OnShadow unset as well.
func TestWalk_CopiesKeepTheHigherLayer(t *testing.T) {
	t.Parallel()
	reg := openDropFixture(t, []string{"team-shared", "personal"}, map[string]string{
		"team-shared/x": dropFixtureArtifact("shared", ""),
		"personal/x":    dropFixtureArtifact("personal", ""),
	})
	got, err := reg.Walk(WalkOptions{})
	if err != nil {
		t.Fatalf("Walk: %v", err)
	}
	if len(got) != 1 || got[0].Layer.ID != "personal" || got[0].Artifact.Description != "personal" {
		t.Fatalf("got %v, want only the personal copy of x", idsOf(got))
	}
}

// Spec: §7.5.1 (Layer-qualified includes), §13.11.3 (Same-ID copies) —
// Choose selects which copy of an ID the walk returns: it receives the
// layers that hold a copy after the refusals, highest precedence first, and
// the walk returns the named layer's copy, the highest copy for "", and
// stops on an error. The overridden-copy report of a chosen ID names the
// returned copy as the kept one.
func TestWalk_ChooseSelectsACopy(t *testing.T) {
	t.Parallel()
	reg := openDropFixture(t, []string{"team-shared", "personal"}, map[string]string{
		"team-shared/x": dropFixtureArtifact("shared", ""),
		"personal/x":    dropFixtureArtifact("personal", ""),
		"team-shared/y": dropFixtureArtifact("only", ""),
	})
	var offered [][]string
	var shadows []Shadow
	got, err := reg.Walk(WalkOptions{
		OnShadow: func(s Shadow) { shadows = append(shadows, s) },
		Choose: func(id string, layers []string) (string, error) {
			offered = append(offered, layers)
			if id == "x" {
				return "team-shared", nil
			}
			return "", nil
		},
	})
	if err != nil {
		t.Fatalf("Walk: %v", err)
	}
	byID := map[string]ArtifactRecord{}
	for _, r := range got {
		byID[r.ID] = r
	}
	if byID["x"].Layer.ID != "team-shared" || byID["x"].Artifact.Description != "shared" || byID["y"].Layer.ID != "team-shared" {
		t.Fatalf("got %v, want team-shared's copy of x and y", idsOf(got))
	}
	if want := [][]string{{"personal", "team-shared"}, {"team-shared"}}; !reflect.DeepEqual(offered, want) {
		t.Errorf("Choose offered %v, want %v", offered, want)
	}
	if want := []Shadow{{ArtifactID: "x", Layer: "team-shared", Overridden: "personal"}}; !reflect.DeepEqual(shadows, want) {
		t.Errorf("shadows = %+v, want %+v", shadows, want)
	}
	boom := errors.New("boom")
	if _, err := reg.Walk(WalkOptions{Choose: func(string, []string) (string, error) { return "", boom }}); !errors.Is(err, boom) {
		t.Errorf("Walk with a failing Choose = %v, want boom", err)
	}
}

// Spec: §13.11.3 (Same-ID copies) — with three layers holding x, choosing
// the lowest copy reports each other copy once as overridden by it, and the
// report of an ID whose copy was not chosen stays as the composition made it.
func TestWalk_ChooseRewritesOnlyTheChosenReports(t *testing.T) {
	t.Parallel()
	reg := openDropFixture(t, []string{"low", "mid", "high"}, map[string]string{
		"low/x":  dropFixtureArtifact("low", ""),
		"mid/x":  dropFixtureArtifact("mid", ""),
		"high/x": dropFixtureArtifact("high", ""),
		"low/y":  dropFixtureArtifact("low y", ""),
		"high/y": dropFixtureArtifact("high y", ""),
	})
	var shadows []Shadow
	got, err := reg.Walk(WalkOptions{
		OnShadow: func(s Shadow) { shadows = append(shadows, s) },
		Choose: func(id string, _ []string) (string, error) {
			if id == "x" {
				return "low", nil
			}
			return "", nil
		},
	})
	if err != nil {
		t.Fatalf("Walk: %v", err)
	}
	for _, r := range got {
		if r.ID == "x" && r.Layer.ID != "low" {
			t.Errorf("x from %s, want low", r.Layer.ID)
		}
	}
	want := []Shadow{
		{ArtifactID: "x", Layer: "low", Overridden: "mid"},
		{ArtifactID: "x", Layer: "low", Overridden: "high"},
		{ArtifactID: "y", Layer: "high", Overridden: "low"},
	}
	if !reflect.DeepEqual(shadows, want) {
		t.Errorf("shadows = %+v, want %+v", shadows, want)
	}
}

// Spec: §4.6 — a higher-precedence copy of x that declares extends: x is
// refused with extends_removed before the walk chooses among the copies of
// x, so it overrides nothing: the lower copy is kept and no overridden copy is
// reported.
func TestWalk_RefusedCopyOverridesNothing(t *testing.T) {
	t.Parallel()
	reg := openDropFixture(t, []string{"team-shared", "personal"}, map[string]string{
		"team-shared/x": dropFixtureArtifact("shared", ""),
		"personal/x":    dropFixtureArtifact("personal", "x"),
	})
	var drops []layer.Drop
	var shadows []Shadow
	got, err := reg.Walk(WalkOptions{
		OnDrop:   func(d layer.Drop) { drops = append(drops, d) },
		OnShadow: func(s Shadow) { shadows = append(shadows, s) },
	})
	if err != nil {
		t.Fatalf("Walk: %v", err)
	}
	if want := []layer.Drop{layer.RemovedFeatureDrop("x", layer.ExtendsRemovedConstraint, layer.ExtendsRemovedReason)}; !reflect.DeepEqual(drops, want) {
		t.Errorf("OnDrop calls = %+v, want %+v", drops, want)
	}
	if len(shadows) != 0 {
		t.Errorf("OnShadow calls = %+v, want none", shadows)
	}
	if len(got) != 1 || got[0].Layer.ID != "team-shared" || got[0].Artifact.Description != "shared" {
		t.Fatalf("got %v, want only the team-shared copy of x", idsOf(got))
	}
}

// CollisionPolicyHighestWins keeps the highest-precedence record for each ID.
// The workspace overlay's walk of its own
// directory (pkg/overlay) uses it; §6.4 defines no multi-layer overlay, so
// this pins the policy rather than a spec rule.
func TestWalk_HighestWinsKeepsTopLayer(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	testharness.WriteTree(t, root,
		testharness.WriteTreeOption{
			Path: ".registry-config",
			Content: `multi_layer: true
layer_order:
  - team-shared
  - personal
`,
		},
		testharness.WriteTreeOption{
			Path:    "team-shared/x/ARTIFACT.md",
			Content: stringf(agentArtifact, "shared", "shared"),
		},
		testharness.WriteTreeOption{
			Path:    "personal/x/ARTIFACT.md",
			Content: stringf(agentArtifact, "personal", "personal"),
		},
	)
	reg, err := Open(root)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	got, err := reg.Walk(WalkOptions{CollisionPolicy: CollisionPolicyHighestWins})
	if err != nil {
		t.Fatalf("Walk: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d artifacts, want 1", len(got))
	}
	if got[0].Layer.ID != "personal" {
		t.Errorf("Layer.ID = %q, want personal (highest precedence)", got[0].Layer.ID)
	}
}

// dropFixtureArtifact is an agent artifact whose description names the
// contributing layer, with an optional extends: line, so a test can tell
// which layer's copy survived and whether the §4.6 no-inheritance rule
// refused it.
func dropFixtureArtifact(desc, extends string) string {
	var b strings.Builder
	b.WriteString("---\ntype: agent\nversion: 1.0.0\ndescription: " + desc + "\n")
	if extends != "" {
		b.WriteString("extends: " + extends + "\n")
	}
	b.WriteString("---\n\nBody.\n")
	return b.String()
}

// openDropFixture writes a multi-layer registry whose layer_order is layers
// and whose files map "<layer>/<id>" to ARTIFACT.md content, and opens it.
func openDropFixture(t *testing.T, layers []string, files map[string]string) *Registry {
	t.Helper()
	paths := make(map[string]string, len(files))
	for path, content := range files {
		paths[path+"/ARTIFACT.md"] = content
	}
	return openLayeredTree(t, layers, paths)
}

// Spec: §4.6 (Same-ID copies), §13.11.3 — the default walk keeps, for each
// canonical ID, the copy of the highest-precedence layer that holds it,
// reports each overridden copy through OnShadow, naming the kept layer and
// the overridden one, after every OnDrop call, and leaves every other
// artifact in place. With three layers, each overridden copy names the layer
// the walk finally keeps. The workspace overlay's policy reports none.
func TestWalk_ShadowsReportOverriddenCopies(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		layers      []string
		files       map[string]string
		policy      CollisionPolicy
		wantDesc    string
		wantLayer   string
		wantShadows []Shadow
	}{
		{
			name:        "two layers keep the higher copy",
			layers:      []string{"l1", "l2"},
			files:       map[string]string{"l1/x": dropFixtureArtifact("from-l1", ""), "l2/x": dropFixtureArtifact("from-l2", "")},
			wantDesc:    "from-l2",
			wantLayer:   "l2",
			wantShadows: []Shadow{{ArtifactID: "x", Layer: "l2", Overridden: "l1"}},
		},
		{
			name:   "three layers override both lower copies",
			layers: []string{"l1", "l2", "l3"},
			files: map[string]string{
				"l1/x": dropFixtureArtifact("from-l1", ""),
				"l2/x": dropFixtureArtifact("from-l2", ""),
				"l3/x": dropFixtureArtifact("from-l3", ""),
			},
			wantDesc:    "from-l3",
			wantLayer:   "l3",
			wantShadows: []Shadow{{ArtifactID: "x", Layer: "l3", Overridden: "l1"}, {ArtifactID: "x", Layer: "l3", Overridden: "l2"}},
		},
		{
			name:      "the overlay policy reports no shadow",
			layers:    []string{"l1", "l2"},
			files:     map[string]string{"l1/x": dropFixtureArtifact("from-l1", ""), "l2/x": dropFixtureArtifact("from-l2", "")},
			policy:    CollisionPolicyHighestWins,
			wantDesc:  "from-l2",
			wantLayer: "l2",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			files := map[string]string{"l1/other": dropFixtureArtifact("other", "")}
			for k, v := range tc.files {
				files[k] = v
			}
			reg := openDropFixture(t, tc.layers, files)
			var events []string
			got, err := reg.Walk(WalkOptions{
				CollisionPolicy: tc.policy,
				OnDrop:          func(d layer.Drop) { events = append(events, "drop "+d.ArtifactID) },
				OnShadow:        func(s Shadow) { events = append(events, "shadow "+s.Overridden) },
			})
			if err != nil {
				t.Fatalf("Walk: %v", err)
			}
			var wantEvents []string
			for _, s := range tc.wantShadows {
				wantEvents = append(wantEvents, "shadow "+s.Overridden)
			}
			if !reflect.DeepEqual(events, wantEvents) {
				t.Errorf("callbacks = %v, want %v", events, wantEvents)
			}
			var shadows []Shadow
			if _, err := reg.Walk(WalkOptions{CollisionPolicy: tc.policy, OnShadow: func(s Shadow) { shadows = append(shadows, s) }}); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(shadows, tc.wantShadows) {
				t.Errorf("OnShadow calls = %+v, want %+v", shadows, tc.wantShadows)
			}
			byID := map[string]ArtifactRecord{}
			for _, rec := range got {
				byID[rec.ID] = rec
			}
			if len(got) != 2 {
				t.Fatalf("got %v, want x and other", idsOf(got))
			}
			if _, ok := byID["other"]; !ok {
				t.Errorf("other artifact missing from %v", idsOf(got))
			}
			x := byID["x"]
			if x.Layer.ID != tc.wantLayer || x.Artifact.Description != tc.wantDesc {
				t.Errorf("x kept from layer %q (%q), want %q (%q)", x.Layer.ID, x.Artifact.Description, tc.wantLayer, tc.wantDesc)
			}
		})
	}
}

// extendsRefusalCase is one TestWalk_ExtendsRefusal row. files maps a path
// under the registry root to its content, want maps each kept canonical ID to
// the layer its record came from, and wantErr lists the substrings a walk
// error must contain (empty when the walk succeeds).
type extendsRefusalCase struct {
	name      string
	policy    CollisionPolicy
	collect   bool
	layers    []string
	files     map[string]string
	want      map[string]string
	wantDrops []layer.Drop
	wantErr   []string
}

// extendsSkillMD is a SKILL.md that carries a top-level extends: key, which
// is an ordinary non-Podium SKILL.md key (§4.3.4).
const extendsSkillMD = "---\nname: s\ndescription: Skill.\nextends: other/skill\n---\n\nBody.\n"

// extendsRefusalCases builds the TestWalk_ExtendsRefusal rows. The refusing
// walk is CollisionPolicyDefault, with a collecting OnDrop for
// filesystem-source sync and podium lint and without one.
func extendsRefusalCases() []extendsRefusalCase {
	declaring := dropFixtureArtifact("declares extends", "core/base")
	plain := dropFixtureArtifact("plain", "")
	cases := []extendsRefusalCase{
		{
			name:      "collecting walk reports extends_removed",
			policy:    CollisionPolicyDefault,
			collect:   true,
			layers:    []string{"l1"},
			files:     map[string]string{"l1/x/ARTIFACT.md": declaring, "l1/other/ARTIFACT.md": plain},
			want:      map[string]string{"other": "l1"},
			wantDrops: []layer.Drop{layer.RemovedFeatureDrop("x", layer.ExtendsRemovedConstraint, layer.ExtendsRemovedReason)},
		},
		{
			name:    "default policy without OnDrop fails naming the id and layer",
			policy:  CollisionPolicyDefault,
			layers:  []string{"l1"},
			files:   map[string]string{"l1/x/ARTIFACT.md": declaring, "l1/other/ARTIFACT.md": plain},
			wantErr: []string{layer.InvalidArtifactCode, `"x"`, `"l1"`, layer.ExtendsRemovedReason},
		},
		{
			name:    "refusals in two layers in layer then id order, and the higher copy is kept",
			policy:  CollisionPolicyDefault,
			collect: true,
			layers:  []string{"l1", "l2"},
			files: map[string]string{
				"l1/z/ARTIFACT.md": declaring,
				"l2/b/ARTIFACT.md": declaring,
				"l2/a/ARTIFACT.md": declaring,
				"l1/c/ARTIFACT.md": plain,
				"l2/c/ARTIFACT.md": plain,
			},
			want: map[string]string{"c": "l2"},
			wantDrops: []layer.Drop{
				layer.RemovedFeatureDrop("z", layer.ExtendsRemovedConstraint, layer.ExtendsRemovedReason),
				layer.RemovedFeatureDrop("a", layer.ExtendsRemovedConstraint, layer.ExtendsRemovedReason),
				layer.RemovedFeatureDrop("b", layer.ExtendsRemovedConstraint, layer.ExtendsRemovedReason),
			},
		},
	}
	for _, collecting := range []bool{true, false} {
		policy := CollisionPolicyDefault
		name := map[bool]string{true: "collecting", false: "default"}[collecting]
		cases = append(cases,
			extendsRefusalCase{
				name:      name + " policy refuses the lower copy and keeps the plain higher copy",
				policy:    policy,
				collect:   true,
				layers:    []string{"l1", "l2"},
				files:     map[string]string{"l1/x/ARTIFACT.md": declaring, "l2/x/ARTIFACT.md": plain},
				want:      map[string]string{"x": "l2"},
				wantDrops: []layer.Drop{layer.RemovedFeatureDrop("x", layer.ExtendsRemovedConstraint, layer.ExtendsRemovedReason)},
			},
			extendsRefusalCase{
				name:    name + " policy keeps a SKILL.md extends key with no ARTIFACT.md",
				policy:  policy,
				collect: collecting,
				layers:  []string{"l1"},
				files:   map[string]string{"l1/s/SKILL.md": extendsSkillMD},
				want:    map[string]string{"s": "l1"},
			},
			extendsRefusalCase{
				name:    name + " policy keeps a SKILL.md extends key under an ARTIFACT.md overlay",
				policy:  policy,
				collect: collecting,
				layers:  []string{"l1"},
				files:   map[string]string{"l1/s/SKILL.md": extendsSkillMD, "l1/s/ARTIFACT.md": skillArtifact},
				want:    map[string]string{"s": "l1"},
			},
		)
	}
	return cases
}

// Spec: §4.6, §6.4, §13.11.3 — the no-inheritance rule refuses an
// ARTIFACT.md that declares extends: before the walk chooses among the copies
// of an ID. Under CollisionPolicyDefault with OnDrop set, OnDrop receives an
// extends_removed drop for each refusal, in layer order and then canonical-ID
// order, and the remaining records are walked. With OnDrop nil the walk fails
// naming the ID, the layer, and ingest.invalid_artifact. Refusing first keeps
// the plain higher copy of an ID whose lower copy declares extends:.
//
// Spec: §4.3.4, §4.6 — an extends key in a skill's SKILL.md is not a Podium
// field, so a skill that carries one is kept with or without an ARTIFACT.md.
func TestWalk_ExtendsRefusal(t *testing.T) {
	t.Parallel()
	for _, tc := range extendsRefusalCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reg := openLayeredTree(t, tc.layers, tc.files)
			got, drops, err := walkCollecting(reg, tc.policy, tc.collect)
			if len(tc.wantErr) > 0 {
				if err == nil {
					t.Fatalf("Walk err = nil, want an error containing %q", tc.wantErr)
				}
				for _, sub := range tc.wantErr {
					if !strings.Contains(err.Error(), sub) {
						t.Errorf("Walk err = %q, want it to contain %q", err, sub)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("Walk: %v", err)
			}
			if !reflect.DeepEqual(drops, tc.wantDrops) {
				t.Errorf("OnDrop calls = %+v, want %+v", drops, tc.wantDrops)
			}
			kept := map[string]string{}
			for _, rec := range got {
				kept[rec.ID] = rec.Layer.ID
			}
			if !reflect.DeepEqual(kept, tc.want) {
				t.Errorf("kept records (id -> layer) = %v, want %v", kept, tc.want)
			}
		})
	}
}

// Spec: §4.1, §4.6, §13.11.3 — the walk drops an ARTIFACT.md whose type §4.1
// removed with a type_removed drop, and one that also declares extends: with
// an extends_removed drop, because the classifier checks extends: first. With
// OnDrop nil the walk fails with the removed-type reason, and under
// CollisionPolicyHighestWins the workspace overlay keeps the record.
func TestWalk_RemovedTypeDropped(t *testing.T) {
	t.Parallel()
	command := "---\ntype: command\nversion: 1.0.0\ndescription: Command.\n---\n\nBody.\n"
	contextDoc := "---\ntype: context\nversion: 1.0.0\ndescription: Reference.\n---\n\nBody.\n"
	both := "---\ntype: context\nversion: 1.0.0\ndescription: Both.\nextends: core/base\n---\n\nBody.\n"
	files := map[string]string{
		"l1/c/ARTIFACT.md":    command,
		"l1/g/ARTIFACT.md":    contextDoc,
		"l1/e/ARTIFACT.md":    both,
		"l1/keep/ARTIFACT.md": dropFixtureArtifact("plain", ""),
	}
	reg := openLayeredTree(t, []string{"l1"}, files)
	got, drops, err := walkCollecting(reg, CollisionPolicyDefault, true)
	if err != nil {
		t.Fatalf("Walk: %v", err)
	}
	want := []layer.Drop{
		layer.RemovedFeatureDrop("c", layer.TypeRemovedConstraint, layer.TypeRemovedReason("command")),
		layer.RemovedFeatureDrop("e", layer.ExtendsRemovedConstraint, layer.ExtendsRemovedReason),
		layer.RemovedFeatureDrop("g", layer.TypeRemovedConstraint, layer.TypeRemovedReason("context")),
	}
	if !reflect.DeepEqual(drops, want) {
		t.Errorf("OnDrop calls = %+v, want %+v", drops, want)
	}
	if len(got) != 1 || got[0].ID != "keep" {
		t.Errorf("kept = %v, want only keep", idsOf(got))
	}

	single := openLayeredTree(t, []string{"l1"}, map[string]string{"l1/c/ARTIFACT.md": command})
	if _, _, err := walkCollecting(single, CollisionPolicyDefault, false); err == nil ||
		!strings.Contains(err.Error(), layer.TypeRemovedReason("command")) ||
		!strings.Contains(err.Error(), layer.InvalidArtifactCode) {
		t.Errorf("Walk without OnDrop err = %v, want the removed-type reason", err)
	}

	overlay, drops, err := walkCollecting(reg, CollisionPolicyHighestWins, true)
	if err != nil || len(drops) != 0 || len(overlay) != 4 {
		t.Errorf("HighestWins: kept %v, drops %+v, err %v; want all four records and no drop", idsOf(overlay), drops, err)
	}
}

// Spec: §4.1 — a record with no parsed ARTIFACT.md reports the empty type, so
// the removed-type classifier admits it.
func TestArtifactRecord_Type(t *testing.T) {
	t.Parallel()
	if got := (&ArtifactRecord{}).Type(); got != "" {
		t.Errorf("Type() of a record with no artifact = %q, want empty", got)
	}
	rec := &ArtifactRecord{Artifact: &manifest.Artifact{Type: manifest.TypeAgent}}
	if got := rec.Type(); got != manifest.TypeAgent {
		t.Errorf("Type() = %q, want agent", got)
	}
}

// Spec: §6.4 — the workspace overlay walks under CollisionPolicyHighestWins,
// which applies no ingest rule, so an ARTIFACT.md that declares extends: is
// kept as authored whether or not OnDrop is set, and OnDrop receives nothing.
func TestWalk_HighestWinsKeepsExtendsAsAuthored(t *testing.T) {
	t.Parallel()
	authored := dropFixtureArtifact("overlay", "core/base")
	for _, collect := range []bool{false, true} {
		reg := openLayeredTree(t, []string{"l1"}, map[string]string{"l1/x/ARTIFACT.md": authored})
		got, drops, err := walkCollecting(reg, CollisionPolicyHighestWins, collect)
		if err != nil {
			t.Fatalf("collect=%v: Walk: %v", collect, err)
		}
		if len(drops) != 0 {
			t.Errorf("collect=%v: OnDrop calls = %+v, want none", collect, drops)
		}
		x := recordByID(t, got, "x")
		if string(x.ArtifactBytes) != authored {
			t.Errorf("collect=%v: ArtifactBytes = %q, want the authored bytes %q", collect, x.ArtifactBytes, authored)
		}
	}
}

// openLayeredTree writes a multi-layer registry whose layer_order is layers
// and whose files map a path under the root to its content, and opens it.
func openLayeredTree(t *testing.T, layers []string, files map[string]string) *Registry {
	t.Helper()
	opts := []testharness.WriteTreeOption{{
		Path:    ".registry-config",
		Content: "multi_layer: true\nlayer_order:\n  - " + strings.Join(layers, "\n  - ") + "\n",
	}}
	for path, content := range files {
		opts = append(opts, testharness.WriteTreeOption{Path: path, Content: content})
	}
	_, reg := openTree(t, opts...)
	return reg
}

// walkCollecting walks reg under policy. When collect is set, it passes an
// OnDrop that records each drop and returns them; otherwise OnDrop is nil.
func walkCollecting(reg *Registry, policy CollisionPolicy, collect bool) ([]ArtifactRecord, []layer.Drop, error) {
	var drops []layer.Drop
	opts := WalkOptions{CollisionPolicy: policy}
	if collect {
		opts.OnDrop = func(d layer.Drop) { drops = append(drops, d) }
	}
	got, err := reg.Walk(opts)
	return got, drops, err
}

// Spec: §13.11 — single-layer mode walks the layer rooted at the registry
// path, not at any subdirectory.
func TestWalk_SingleLayerArtifactIDsAreRelativeToRoot(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	testharness.WriteTree(t, root,
		testharness.WriteTreeOption{
			Path:    "company-glossary/ARTIFACT.md",
			Content: stringf(agentArtifact, "Glossary", "glossary"),
		},
	)
	reg, err := Open(root)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	got, err := reg.Walk(WalkOptions{})
	if err != nil {
		t.Fatalf("Walk: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d artifacts, want 1", len(got))
	}
	if got[0].ID != "company-glossary" {
		t.Errorf("ID = %q, want company-glossary", got[0].ID)
	}
}

// Spec: §4.2 — ValidateCanonicalID enforces the shared canonical-ID
// invariants: a non-empty directory path with no "@" in any segment. Domain
// directories such as "_shared" are allowed (the spec's own layout uses one).
func TestValidateCanonicalID(t *testing.T) {
	t.Parallel()
	ok := []string{
		"finance",
		"finance/ap/pay-invoice",
		"_shared/payment-helpers/routing-validator",
		"engineering/platform/code-change-pr",
	}
	for _, id := range ok {
		if err := ValidateCanonicalID(id); err != nil {
			t.Errorf("ValidateCanonicalID(%q) = %v, want nil", id, err)
		}
	}
	bad := map[string]string{
		"":              "subdirectory",
		"pay@v2":        "@",
		"finance/p@y/x": "@",
		"a//b":          "empty path segment",
	}
	for id, want := range bad {
		err := ValidateCanonicalID(id)
		if err == nil {
			t.Errorf("ValidateCanonicalID(%q) = nil, want error containing %q", id, want)
			continue
		}
		if !strings.Contains(err.Error(), want) {
			t.Errorf("ValidateCanonicalID(%q) = %v, want substring %q", id, err, want)
		}
	}
}

// Spec: §4.2 — a root-level ARTIFACT.md has no directory path under the layer
// root, so Walk rejects it (an empty canonical ID is unaddressable).
func TestWalk_RootLevelArtifactRejected(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	testharness.WriteTree(t, root,
		testharness.WriteTreeOption{
			Path:    "ARTIFACT.md",
			Content: stringf(agentArtifact, "Root", "root"),
		},
	)
	reg, err := Open(root)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, err = reg.Walk(WalkOptions{}); err == nil {
		t.Fatalf("expected error for root-level ARTIFACT.md")
	} else if !strings.Contains(err.Error(), "subdirectory") {
		t.Errorf("error %q missing 'subdirectory'", err)
	}
}

// Spec: §4.2 — "@" is reserved as the reference version/hash delimiter, so a
// directory name containing "@" is an invalid canonical-ID segment.
func TestWalk_AtSegmentRejected(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	testharness.WriteTree(t, root,
		testharness.WriteTreeOption{
			Path:    "finance/pay@v2/ARTIFACT.md",
			Content: stringf(agentArtifact, "Pay", "pay"),
		},
	)
	reg, err := Open(root)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, err = reg.Walk(WalkOptions{}); err == nil {
		t.Fatalf("expected error for '@' in a canonical-ID segment")
	} else if !strings.Contains(err.Error(), "@") {
		t.Errorf("error %q missing '@'", err)
	}
}

// Spec: §4.2, §7.5.3 — a canonical-ID segment that names .git or .podium
// under the aliasing rule is refused, because a consumer writes the ID as a
// path and a filesystem resolves GIT~1 or a .git that carries a code point
// HFS+ ignores to the real .git. Package discovery already skips a
// dot-prefixed directory; these names do not begin with a dot.
func TestValidateCanonicalID_RefusesReservedNameAliases(t *testing.T) {
	t.Parallel()
	for _, id := range []string{
		"GIT~1/hooks",
		"finance/git~1",
		"\u200c.git/config",
		"finance/\u200c.GIT",
		"PODIUM~1/sync",
		"\ufeff.podium/overlay",
		"PO1A2B~1/x",
	} {
		err := ValidateCanonicalID(id)
		if err == nil || !strings.Contains(err.Error(), "names .git or .podium") {
			t.Errorf("ValidateCanonicalID(%q) = %v, want the .git or .podium refusal", id, err)
		}
	}
	for _, id := range []string{"GIT~2/hooks", "git/hooks", "finance/github-actions", "podium/x"} {
		if err := ValidateCanonicalID(id); err != nil {
			t.Errorf("ValidateCanonicalID(%q) = %v, want nil", id, err)
		}
	}
}

// Spec: §4.4 — the filesystem walk leaves a directory or file named exactly
// .git below a package root out of the bundled set, so a skill directory
// that is a Git clone bundles its working files alone. A name that only
// resolves to .git stays in the set for lint to refuse.
func TestWalk_DotGitLeftOutOfBundledSet(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	testharness.WriteTree(t, root,
		testharness.WriteTreeOption{Path: "team/pdf/ARTIFACT.md", Content: stringf(agentArtifact, "Pdf", "pdf")},
		testharness.WriteTreeOption{Path: "team/pdf/scripts/run.sh", Content: "echo hi\n"},
		testharness.WriteTreeOption{Path: "team/pdf/.git/config", Content: "[core]\n"},
		testharness.WriteTreeOption{Path: "team/pdf/.git/objects/ab/cdef", Content: "x"},
		testharness.WriteTreeOption{Path: "team/pdf/vendor/lib/.git", Content: "gitdir: x\n"},
		testharness.WriteTreeOption{Path: "team/pdf/GIT~1/config", Content: "[core]\n"},
	)
	reg, err := Open(root)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	recs, err := reg.Walk(WalkOptions{})
	if err != nil || len(recs) != 1 {
		t.Fatalf("Walk = (%d records, %v), want one", len(recs), err)
	}
	var got []string
	for p := range recs[0].Resources {
		got = append(got, p)
	}
	sort.Strings(got)
	if strings.Join(got, ",") != "GIT~1/config,scripts/run.sh" {
		t.Errorf("resources = %v, want GIT~1/config and scripts/run.sh", got)
	}
}

// Spec: §4.2, §7.5.3 — the walk refuses a package whose directory name
// aliases .git, so a filesystem-source sync or an overlay never materializes
// it into a workspace.
func TestWalk_AliasedDotGitSegmentRejected(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	testharness.WriteTree(t, root,
		testharness.WriteTreeOption{
			Path:    "GIT~1/hooks/ARTIFACT.md",
			Content: stringf(agentArtifact, "Hooks", "hooks"),
		},
	)
	reg, err := Open(root)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, err = reg.Walk(WalkOptions{}); err == nil || !strings.Contains(err.Error(), `"GIT~1"`) {
		t.Fatalf("Walk = %v, want the refusal naming the GIT~1 segment", err)
	}
}

// Spec: §4.2/§4.4 — a nested artifact package is its own leaf. Its files,
// including its own ARTIFACT.md, are not captured as the parent's bundled
// resources; the nested artifact is discovered as a separate record.
func TestWalk_NestedArtifactNotCapturedAsResource(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	testharness.WriteTree(t, root,
		testharness.WriteTreeOption{
			Path:    "outer/ARTIFACT.md",
			Content: stringf(agentArtifact, "Outer", "outer"),
		},
		testharness.WriteTreeOption{
			Path:    "outer/notes.md",
			Content: "outer notes\n",
		},
		testharness.WriteTreeOption{
			Path:    "outer/inner/ARTIFACT.md",
			Content: stringf(agentArtifact, "Inner", "inner"),
		},
		testharness.WriteTreeOption{
			Path:    "outer/inner/data.txt",
			Content: "inner data\n",
		},
	)
	reg, err := Open(root)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	got, err := reg.Walk(WalkOptions{})
	if err != nil {
		t.Fatalf("Walk: %v", err)
	}
	byID := map[string]ArtifactRecord{}
	for _, r := range got {
		byID[r.ID] = r
	}
	outer, ok := byID["outer"]
	if !ok {
		t.Fatalf("missing outer record (got %v)", idsOf(got))
	}
	if _, ok := byID["outer/inner"]; !ok {
		t.Fatalf("missing nested outer/inner record (got %v)", idsOf(got))
	}
	if _, ok := outer.Resources["notes.md"]; !ok {
		t.Errorf("outer missing its own resource notes.md: %v", resourceKeys(outer.Resources))
	}
	for k := range outer.Resources {
		if strings.HasPrefix(k, "inner/") {
			t.Errorf("outer captured nested-artifact file %q as a resource", k)
		}
	}
	if _, ok := byID["outer/inner"].Resources["data.txt"]; !ok {
		t.Errorf("nested artifact missing its resource data.txt: %v", resourceKeys(byID["outer/inner"].Resources))
	}
}

// Helpers used by these tests only.

func resourceKeys(m map[string][]byte) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func idsOf(records []ArtifactRecord) []string {
	out := make([]string, len(records))
	for i, r := range records {
		out[i] = r.ID
	}
	return out
}

// stringf is a tiny fmt.Sprintf without importing fmt at the test level
// (kept stylistic; not load-bearing).
func stringf(format string, args ...string) string {
	return formatStrings(format, args...)
}

func formatStrings(format string, args ...string) string {
	out := format
	i := 0
	for {
		idx := indexPercent(out, "%s")
		if idx < 0 || i >= len(args) {
			break
		}
		out = out[:idx] + args[i] + out[idx+2:]
		i++
	}
	return out
}

func indexPercent(s, target string) int {
	for i := 0; i+len(target) <= len(s); i++ {
		if s[i:i+len(target)] == target {
			return i
		}
	}
	return -1
}

// TestWalk_ResourceSetIsEveryFileUnderThePackageRoot covers
// spec: §4.4, §4.7.6 — the bundled-resource set is every file under the
// package root, dot-prefixed names included, other than the package root's
// ARTIFACT.md, the package root's SKILL.md for a skill, and the files of a
// nested package that discovery finds. A directory below a dot-prefixed
// directory is never discovered, so its files, an ARTIFACT.md included, stay
// in the set. The complete key set is asserted, rather than the absence
// of one prefix, so a hidden-name skip or a base-name SKILL.md skip added to
// packageFiles fails here instead of silently moving every stored hash.
func TestWalk_ResourceSetIsEveryFileUnderThePackageRoot(t *testing.T) {
	t.Parallel()
	const crlfNotes = "line one\r\nline two\r\n"
	const hiddenNote = "hidden note body\n"
	const toolingConfig = "{\"tool\":\"config\"}\n"
	const referencesSkill = "reference skill body\n"
	root := t.TempDir()
	testharness.WriteTree(t, root,
		testharness.WriteTreeOption{Path: "outer/ARTIFACT.md", Content: skillArtifact},
		testharness.WriteTreeOption{
			Path:    "outer/SKILL.md",
			Content: stringf(skillBody, "outer", "Outer skill", "outer"),
		},
		testharness.WriteTreeOption{Path: "outer/notes.md", Content: crlfNotes},
		testharness.WriteTreeOption{Path: "outer/.hidden-note", Content: hiddenNote},
		testharness.WriteTreeOption{Path: "outer/.tooling/config.json", Content: toolingConfig},
		testharness.WriteTreeOption{Path: "outer/references/SKILL.md", Content: referencesSkill},
		testharness.WriteTreeOption{
			Path:    "outer/inner/ARTIFACT.md",
			Content: stringf(agentArtifact, "Inner", "inner"),
		},
		testharness.WriteTreeOption{Path: "outer/inner/data.txt", Content: "inner data\n"},
		testharness.WriteTreeOption{
			Path:    "outer/.nested/ARTIFACT.md",
			Content: stringf(agentArtifact, "Nested", "nested"),
		},
		testharness.WriteTreeOption{Path: "outer/.nested/note.txt", Content: "nested note\n"},
	)
	reg, err := Open(root)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	got, err := reg.Walk(WalkOptions{})
	if err != nil {
		t.Fatalf("Walk: %v", err)
	}
	byID := map[string]ArtifactRecord{}
	for _, r := range got {
		byID[r.ID] = r
	}
	outer, ok := byID["outer"]
	if !ok {
		t.Fatalf("missing outer record (got %v)", idsOf(got))
	}
	want := map[string]string{
		"notes.md":             crlfNotes,
		".hidden-note":         hiddenNote,
		".tooling/config.json": toolingConfig,
		"references/SKILL.md":  referencesSkill,
		".nested/ARTIFACT.md":  stringf(agentArtifact, "Nested", "nested"),
		".nested/note.txt":     "nested note\n",
	}
	if len(outer.Resources) != len(want) {
		t.Fatalf("outer resource keys = %v, want %v", resourceKeys(outer.Resources), resourceKeys(toBytes(want)))
	}
	for k, v := range want {
		body, ok := outer.Resources[k]
		if !ok {
			t.Errorf("outer missing resource %q (got %v)", k, resourceKeys(outer.Resources))
			continue
		}
		if string(body) != v {
			t.Errorf("outer resource %q = %q, want %q", k, body, v)
		}
	}
	if string(outer.SkillBytes) != stringf(skillBody, "outer", "Outer skill", "outer") {
		t.Errorf("outer SkillBytes = %q, want the package root's SKILL.md", outer.SkillBytes)
	}
	inner, ok := byID["outer/inner"]
	if !ok {
		t.Fatalf("missing nested outer/inner record (got %v)", idsOf(got))
	}
	if len(inner.Resources) != 1 || string(inner.Resources["data.txt"]) != "inner data\n" {
		t.Errorf("outer/inner resources = %v, want exactly data.txt", resourceKeys(inner.Resources))
	}
	if _, ok := byID["outer/.nested"]; ok {
		t.Errorf("a dot-prefixed directory was discovered as an artifact (got %v)", idsOf(got))
	}
}

func toBytes(m map[string]string) map[string][]byte {
	out := make(map[string][]byte, len(m))
	for k, v := range m {
		out[k] = []byte(v)
	}
	return out
}

// plainSkill is a SKILL.md with no ARTIFACT.md beside it. metadataVersion,
// when set, is written as metadata.version.
func plainSkill(name, desc, metadataVersion string) string {
	var b strings.Builder
	b.WriteString("---\nname: " + name + "\ndescription: " + desc + "\n")
	if metadataVersion != "" {
		b.WriteString("metadata:\n  version: \"" + metadataVersion + "\"\n")
	}
	b.WriteString("---\n\nBody for " + name + ".\n")
	return b.String()
}

// openTree writes files under a fresh registry root and opens it.
func openTree(t *testing.T, files ...testharness.WriteTreeOption) (string, *Registry) {
	t.Helper()
	root := t.TempDir()
	testharness.WriteTree(t, root, files...)
	reg, err := Open(root)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return root, reg
}

// recordByID returns the record with canonical ID id, failing the test when
// the walk returned none.
func recordByID(t *testing.T, recs []ArtifactRecord, id string) ArtifactRecord {
	t.Helper()
	for _, r := range recs {
		if r.ID == id {
			return r
		}
	}
	t.Fatalf("walk returned no record %q among %d records", id, len(recs))
	return ArtifactRecord{}
}

// synthesizedDoc returns the §4.3.4 synthesized ARTIFACT.md for v.
func synthesizedDoc(t *testing.T, v string) []byte {
	t.Helper()
	doc, err := manifest.SynthesizedSkillDocument(v)
	if err != nil {
		t.Fatalf("SynthesizedSkillDocument(%q): %v", v, err)
	}
	return doc
}

// Spec: §13.11.3, §4.3.4, §4.6 — a filesystem source reports 0.0.0-auto.0
// for a skill with no ARTIFACT.md and no usable version, keeps
// VersionAssigned, takes the description from SKILL.md, and places the
// synthesized ARTIFACT.md in ArtifactBytes while
// AuthoredBytes stays nil. A versioned plain skill is synthesized at its
// metadata.version.
func TestWalk_PlainSkillAssignsAutoVersionAndSynthesizes(t *testing.T) {
	t.Parallel()
	_, reg := openTree(t,
		testharness.WriteTreeOption{Path: "ops/plain/SKILL.md", Content: plainSkill("plain", "Plain skill.", "")},
		testharness.WriteTreeOption{Path: "ops/versioned/SKILL.md", Content: plainSkill("versioned", "Versioned skill.", "1.2.3")},
	)
	recs, err := reg.Walk(WalkOptions{})
	if err != nil {
		t.Fatalf("Walk: %v", err)
	}
	cases := []struct {
		id, version, desc string
		assigned          bool
	}{
		{"ops/plain", manifest.AutoVersion(0), "Plain skill.", true},
		{"ops/versioned", "1.2.3", "Versioned skill.", false},
	}
	for _, c := range cases {
		rec := recordByID(t, recs, c.id)
		if rec.Artifact.Version != c.version || rec.VersionAssigned != c.assigned {
			t.Errorf("%s: version %q assigned %v, want %q %v",
				c.id, rec.Artifact.Version, rec.VersionAssigned, c.version, c.assigned)
		}
		if rec.Artifact.Description != c.desc {
			t.Errorf("%s: description %q, want %q", c.id, rec.Artifact.Description, c.desc)
		}
		if rec.AuthoredBytes != nil {
			t.Errorf("%s: AuthoredBytes = %q, want nil", c.id, rec.AuthoredBytes)
		}
		if want := synthesizedDoc(t, c.version); string(rec.ArtifactBytes) != string(want) {
			t.Errorf("%s: ArtifactBytes = %q, want %q", c.id, rec.ArtifactBytes, want)
		}
	}
}

// Spec: §13.11.3, §4.3.4 — a skill with both files whose ARTIFACT.md and
// SKILL.md declare no usable version reports 0.0.0-auto.0 and keeps its
// authored ARTIFACT.md bytes and description.
func TestWalk_BothFilesSkillWithoutVersionGetsAutoVersion(t *testing.T) {
	t.Parallel()
	authored := "---\ntype: skill\ndescription: Overlay description.\n---\n"
	_, reg := openTree(t,
		testharness.WriteTreeOption{Path: "ops/both/ARTIFACT.md", Content: authored},
		testharness.WriteTreeOption{Path: "ops/both/SKILL.md", Content: plainSkill("both", "Skill description.", "1.0")},
	)
	recs, err := reg.Walk(WalkOptions{})
	if err != nil {
		t.Fatalf("Walk: %v", err)
	}
	rec := recordByID(t, recs, "ops/both")
	if rec.Artifact.Version != manifest.AutoVersion(0) || !rec.VersionAssigned {
		t.Errorf("version %q assigned %v, want %q true", rec.Artifact.Version, rec.VersionAssigned, manifest.AutoVersion(0))
	}
	if string(rec.ArtifactBytes) != authored || string(rec.AuthoredBytes) != authored {
		t.Errorf("ArtifactBytes %q AuthoredBytes %q, want the authored bytes %q", rec.ArtifactBytes, rec.AuthoredBytes, authored)
	}
	if rec.Artifact.Description != "Overlay description." {
		t.Errorf("description %q, want the ARTIFACT.md description", rec.Artifact.Description)
	}
}

// Spec: §13.11.3, §7.3.1 — the filesystem source keeps no history, so a
// version-less plain skill walked, changed, and reverted reports
// 0.0.0-auto.0 with the content hash of each walk's bytes and no error. The
// §7.3.1 duplicate-content refusal never applies to it.
func TestWalk_PlainSkillChangeAndRevertKeepsAutoVersion(t *testing.T) {
	t.Parallel()
	first := plainSkill("plain", "First.", "")
	root, reg := openTree(t, testharness.WriteTreeOption{Path: "ops/plain/SKILL.md", Content: first})
	skillPath := filepath.Join(root, "ops", "plain", "SKILL.md")
	for i, content := range []string{first, plainSkill("plain", "Second.", ""), first} {
		if err := os.WriteFile(skillPath, []byte(content), 0o644); err != nil {
			t.Fatalf("write SKILL.md: %v", err)
		}
		recs, err := reg.Walk(WalkOptions{})
		if err != nil {
			t.Fatalf("walk %d: %v", i, err)
		}
		rec := recordByID(t, recs, "ops/plain")
		if rec.Artifact.Version != manifest.AutoVersion(0) {
			t.Errorf("walk %d: version %q, want %q", i, rec.Artifact.Version, manifest.AutoVersion(0))
		}
		want := version.CanonicalContentHash(nil, []byte(content), nil)
		if got := version.CanonicalContentHash(rec.AuthoredBytes, rec.SkillBytes, rec.Resources); got != want {
			t.Errorf("walk %d: content hash %s, want %s", i, got, want)
		}
	}
}

// Spec: §13.11.3, §4.3.4 — a skill record whose version is neither
// major.minor.patch nor the reserved form cannot be synthesized, and the
// helper names the record. The loader never produces one, so the error marks
// a broken invariant.
func TestSynthesizeSkillDocuments_RefusesUnsynthesizableVersion(t *testing.T) {
	t.Parallel()
	recs := []ArtifactRecord{
		{ID: "ops/ctx", Artifact: &manifest.Artifact{Type: manifest.TypeAgent, Version: "x"}},
		{ID: "ops/bad", Artifact: &manifest.Artifact{Type: manifest.TypeSkill, Version: "1.0"}},
	}
	err := synthesizeSkillDocuments(recs)
	if err == nil || !strings.Contains(err.Error(), "filesystem: synthesize ARTIFACT.md for ops/bad") {
		t.Fatalf("err = %v, want the ops/bad synthesis error", err)
	}
	if !errors.Is(err, manifest.ErrInvalidVersion) {
		t.Errorf("err = %v, want it to wrap manifest.ErrInvalidVersion", err)
	}
	if recs[0].ArtifactBytes != nil {
		t.Errorf("non-skill record ArtifactBytes = %q, want nil", recs[0].ArtifactBytes)
	}
}

// metadataFieldsSkill is a plain SKILL.md that carries every metadata-eligible
// Podium field of §4.3.4 in its documented encoding.
const metadataFieldsSkill = `---
name: close
description: Month-end close.
metadata:
  version: "1.2.3"
  when_to_use: |
    After month-end close
    When reconciling a variance
  tags: "finance, close"
  sensitivity: medium
  search_visibility: direct-only
  deprecated: "true"
  replaced_by: finance/close-v2
  release_notes: Moved to v2.
---

Body.
`

// Spec: §4.3.4 — the walk resolves every metadata-eligible field of a plain
// skill from SKILL.md metadata into rec.Artifact, while ArtifactBytes stays
// the synthesized document that states only type and version.
func TestWalk_PlainSkillResolvesMetadataFields(t *testing.T) {
	t.Parallel()
	_, reg := openTree(t, testharness.WriteTreeOption{Path: "finance/close/SKILL.md", Content: metadataFieldsSkill})
	recs, err := reg.Walk(WalkOptions{})
	if err != nil {
		t.Fatalf("Walk: %v", err)
	}
	rec := recordByID(t, recs, "finance/close")
	a := rec.Artifact
	if !reflect.DeepEqual(a.WhenToUse, []string{"After month-end close", "When reconciling a variance"}) {
		t.Errorf("WhenToUse = %q", a.WhenToUse)
	}
	if !reflect.DeepEqual(a.Tags, []string{"finance", "close"}) {
		t.Errorf("Tags = %q", a.Tags)
	}
	if a.Sensitivity != manifest.SensitivityMedium || a.SearchVisibility != manifest.SearchVisibilityDirectOnly {
		t.Errorf("Sensitivity %q SearchVisibility %q, want medium direct-only", a.Sensitivity, a.SearchVisibility)
	}
	if !a.Deprecated || a.ReplacedBy != "finance/close-v2" || a.ReleaseNotes != "Moved to v2." {
		t.Errorf("Deprecated %v ReplacedBy %q ReleaseNotes %q", a.Deprecated, a.ReplacedBy, a.ReleaseNotes)
	}
	if a.Version != "1.2.3" || rec.VersionAssigned {
		t.Errorf("version %q assigned %v, want 1.2.3 false", a.Version, rec.VersionAssigned)
	}
	if want := synthesizedDoc(t, "1.2.3"); string(rec.ArtifactBytes) != string(want) {
		t.Errorf("ArtifactBytes = %q, want the synthesized document %q", rec.ArtifactBytes, want)
	}
	if rec.AuthoredBytes != nil {
		t.Errorf("AuthoredBytes = %q, want nil", rec.AuthoredBytes)
	}
}

// Spec: §4.3.4 — precedence is by key presence: a both-files skill whose
// ARTIFACT.md states tags keeps them over metadata.tags, an explicit
// deprecated: false keeps the skill current over metadata.deprecated, and a
// key ARTIFACT.md does not state is filled from metadata.
func TestWalk_StatedArtifactKeyWins(t *testing.T) {
	t.Parallel()
	authored := "---\ntype: skill\nversion: 1.0.0\ntags: [ops]\ndeprecated: false\n---\n"
	_, reg := openTree(t,
		testharness.WriteTreeOption{Path: "finance/close/ARTIFACT.md", Content: authored},
		testharness.WriteTreeOption{Path: "finance/close/SKILL.md", Content: metadataFieldsSkill},
	)
	recs, err := reg.Walk(WalkOptions{})
	if err != nil {
		t.Fatalf("Walk: %v", err)
	}
	rec := recordByID(t, recs, "finance/close")
	if !reflect.DeepEqual(rec.Artifact.Tags, []string{"ops"}) {
		t.Errorf("Tags = %q, want the ARTIFACT.md tags [ops]", rec.Artifact.Tags)
	}
	if rec.Artifact.Deprecated {
		t.Error("Deprecated = true, want the stated ARTIFACT.md false")
	}
	if rec.Artifact.Sensitivity != manifest.SensitivityMedium {
		t.Errorf("Sensitivity = %q, want the metadata value medium for an unstated key", rec.Artifact.Sensitivity)
	}
	if rec.Artifact.Version != "1.0.0" {
		t.Errorf("Version = %q, want the ARTIFACT.md version 1.0.0", rec.Artifact.Version)
	}
	if string(rec.AuthoredBytes) != authored {
		t.Errorf("AuthoredBytes = %q, want the authored ARTIFACT.md", rec.AuthoredBytes)
	}
}
