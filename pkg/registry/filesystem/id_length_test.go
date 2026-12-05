package filesystem

import (
	"reflect"
	"testing"

	"github.com/lennylabs/podium/internal/testharness"
	"github.com/lennylabs/podium/pkg/layer"
)

// Spec: §4.2 (Length of canonical IDs), §13.11.3 — the classifier both
// deployment modes share refuses an ID longer than 1024 characters with the
// id_length constraint after the control-character rule, and admits an ID of
// 1024 characters whatever its byte length.
func TestRefusal_IDLength(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		id         string
		constraint string
	}{
		"ascii at the limit":      {testharness.LongID("a", 1024), ""},
		"two-byte at the limit":   {testharness.LongID("é", 1024), ""},
		"ascii over the limit":    {testharness.LongID("a", 1025), layer.IDLengthConstraint},
		"four-byte over":          {testharness.LongID("😀", 1025), layer.IDLengthConstraint},
		"control character first": {"a\n" + testharness.LongID("a", 1025), layer.IDControlCharacterConstraint},
	} {
		rec := ArtifactRecord{ID: c.id}
		constraint, reason, ok := rec.Refusal()
		if constraint != c.constraint || ok != (c.constraint != "") {
			t.Errorf("%s: Refusal = %q, %q, %v; want %q", name, constraint, reason, ok, c.constraint)
		}
		if c.constraint == layer.IDLengthConstraint && reason != layer.IDLengthReason {
			t.Errorf("%s: reason %q, want %q", name, reason, layer.IDLengthReason)
		}
	}
}

// Spec: §4.2 (Length of canonical IDs), §13.11.3 — the walk drops an artifact
// whose canonical ID is longer than 1024 characters with an id_length drop
// before it selects the highest-precedence copy, so a valid lower-precedence
// copy is not shadowed by it, and keeps an ID of exactly 1024 characters.
func TestWalk_IDLengthDropped(t *testing.T) {
	t.Parallel()
	over := testharness.LongID("b", 1025)
	atLimit := testharness.LongID("a", 1024)
	root := t.TempDir()
	testharness.SkipWithoutLongPath(t, root, "l2/"+over)
	testharness.WriteTree(t, root,
		testharness.WriteTreeOption{Path: ".registry-config", Content: "multi_layer: true\nlayer_order:\n  - l1\n  - l2\n"},
		testharness.WriteTreeOption{Path: "l1/" + over + "/ARTIFACT.md", Content: dropFixtureArtifact("low", "")},
		testharness.WriteTreeOption{Path: "l2/" + over + "/ARTIFACT.md", Content: dropFixtureArtifact("high", "")},
		testharness.WriteTreeOption{Path: "l1/" + atLimit + "/ARTIFACT.md", Content: dropFixtureArtifact("limit", "")},
	)
	reg, err := Open(root)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	got, drops, err := walkCollecting(reg, CollisionPolicyDefault, true)
	if err != nil {
		t.Fatalf("Walk: %v", err)
	}
	drop := layer.RemovedFeatureDrop(over, layer.IDLengthConstraint, layer.IDLengthReason)
	if want := []layer.Drop{drop, drop}; !reflect.DeepEqual(drops, want) {
		t.Errorf("OnDrop calls = %+v, want two id_length drops", drops)
	}
	if ids := idsOf(got); !reflect.DeepEqual(ids, []string{atLimit}) {
		t.Errorf("kept %d IDs, want only the 1024-character ID", len(ids))
	}
}
