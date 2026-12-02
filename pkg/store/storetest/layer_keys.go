package storetest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/store"
)

// rowKeys renders rows as layer/id@version.
func rowKeys(rows []store.ManifestRecord) string {
	var out []string
	for _, r := range rows {
		out = append(out, r.Layer+"/"+r.ArtifactID+"@"+r.Version)
	}
	return "[" + strings.Join(out, " ") + "]"
}

// layerAddressedRows pins the per-layer key of a manifest row: the reads and
// the writes that address one version name its layer and miss the row under
// any other layer, the reads by layer read the named layers alone, and the
// transitional unique index refuses one artifact version in a second layer
// with store.ErrVersionHeldByOtherLayer, which is an immutability violation.
//
// Spec: §13.4 (Key migrations)
func layerAddressedRows(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "t")
	put := func(layer, id, version string) store.ManifestRecord {
		r := manifestRec("t", id, version, "sha:"+layer+id+version)
		r.Layer = layer
		mustPut(t, s, r)
		return r
	}
	put("L", "a", "1.0.0")
	put("L", "b", "1.0.0")
	put("M", "c", "1.0.0")
	put("L", "gone", "1.0.0")
	must(t, s.SoftDeleteArtifacts(ctx, "t", "L", []string{"gone"}, time.Now().UTC(), ""))

	var got []string
	note := func(label string, v any) { got = append(got, fmt.Sprintf("%s=%v", label, v)) }
	_, err := s.GetManifest(ctx, "t", "M", "a", "1.0.0")
	note("get other layer", errors.Is(err, store.ErrNotFound))
	rec, err := s.GetManifest(ctx, "t", "L", "a", "1.0.0")
	note("get own layer", err == nil && rec.Layer == "L")
	note("rehash other layer", errors.Is(s.RehashManifest(ctx, "t", "M", "a", "1.0.0", rec.ContentHash, "", "sha:x", ""), store.ErrNotFound))
	note("digest other layer", errors.Is(s.SetPackageDigest(ctx, "t", "M", "a", "1.0.0", rec.ContentHash, "sha256:d"), store.ErrNotFound))
	live, err := s.ListLayerManifests(ctx, "t", "L", false)
	must(t, err)
	all, err := s.ListLayerManifests(ctx, "t", "L", true)
	must(t, err)
	note("layer L live", rowKeys(live))
	note("layer L all", rowKeys(all))
	for _, sel := range []struct {
		layers []string
		id     string
	}{{[]string{"L"}, "a"}, {[]string{"L", "M"}, ""}, {[]string{"M"}, "a"}, {nil, ""}} {
		rows, err := s.ListManifestsInLayers(ctx, "t", sel.layers, sel.id)
		must(t, err)
		note(fmt.Sprintf("in %v %q", sel.layers, sel.id), rowKeys(rows))
	}
	clash := manifestRec("t", "a", "1.0.0", "sha:other")
	clash.Layer = "M"
	err = s.PutManifest(ctx, clash)
	note("put in a second layer", errors.Is(err, store.ErrVersionHeldByOtherLayer) && errors.Is(err, store.ErrImmutableViolation))
	if ob, ok := s.(store.VectorOutbox); ok {
		now := time.Now().UTC()
		r := manifestRec("t", "q", "1.0.0", "sha:q")
		r.Layer = "M"
		must(t, ob.PutManifestWithVectorPending(ctx, r, store.VectorPending{TenantID: "t", ArtifactID: "q", Version: "1.0.0",
			Text: "q", EnqueuedAt: now, NextRetryAt: now}, ""))
		must(t, ob.MarkVectorPendingDone(ctx, "t", "L", "q", "1.0.0"))
		keys, err := ob.ListVectorPendingKeys(ctx, "t")
		must(t, err)
		note("outbox after done of another layer", keys)
		must(t, ob.MarkVectorPendingDone(ctx, "t", "M", "q", "1.0.0"))
		keys, err = ob.ListVectorPendingKeys(ctx, "t")
		must(t, err)
		note("outbox after done", len(keys))
	} else {
		note("outbox after done of another layer", []store.VectorPendingKey{{Layer: "M", ArtifactID: "q", Version: "1.0.0"}})
		note("outbox after done", 0)
	}
	want := []string{
		"get other layer=true",
		"get own layer=true",
		"rehash other layer=true",
		"digest other layer=true",
		"layer L live=[L/a@1.0.0 L/b@1.0.0]",
		"layer L all=[L/a@1.0.0 L/b@1.0.0 L/gone@1.0.0]",
		`in [L] "a"=[L/a@1.0.0]`,
		`in [L M] ""=[L/a@1.0.0 L/b@1.0.0 M/c@1.0.0]`,
		`in [M] "a"=[]`,
		`in [] ""=[]`,
		"put in a second layer=true",
		"outbox after done of another layer=[{M q 1.0.0}]",
		"outbox after done=0",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("layer-addressed rows:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// keyMigrationsOnANewStore pins that a store the schema setup created needs
// no change, so a run that may not change the store succeeds and a second
// run writes nothing more, and that a store recording a key migration this
// build does not know is refused with config.store_from_newer_release.
//
// Spec: §13.4 (Key migrations), §6.10
func keyMigrationsOnANewStore(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "t")
	_, first := s.MigrateKeys(ctx, false)
	second, secondErr := s.MigrateKeys(ctx, false)
	must(t, s.SetDataMigrationApplied(ctx, "layer-copies-1", true))
	_, newer := s.MigrateKeys(ctx, true)
	must(t, s.SetDataMigrationApplied(ctx, "layer-copies-1", false))
	got := fmt.Sprintf("first=%v second=%d %v newer=%v %v", first, len(second.Parts), secondErr,
		errors.Is(newer, store.ErrStoreFromNewerRelease), newer != nil && strings.Contains(newer.Error(), "layer-copies-1"))
	if want := "first=<nil> second=0 <nil> newer=true true"; got != want {
		t.Errorf("key migrations on a new store: %s, want %s", got, want)
	}
}
