package storetest

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/store"
)

// sortedPendingKeys returns keys ordered by layer, artifact, and version.
func sortedPendingKeys(keys []store.VectorPendingKey) []store.VectorPendingKey {
	out := append([]store.VectorPendingKey(nil), keys...)
	key := func(k store.VectorPendingKey) string { return k.Layer + "\x00" + k.ArtifactID + "\x00" + k.Version }
	sort.Slice(out, func(i, j int) bool { return key(out[i]) < key(out[j]) })
	return out
}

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
// any other layer, the reads by layer read the named layers alone, and a
// second layer stores its own copy of an artifact version with other bytes,
// which neither copy's reads, writes, or outbox row disturb.
//
// Spec: §13.4 (Key migrations), §4.6 (Same-ID copies), §4.7 (Version
// immutability invariant)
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
	copyRec := manifestRec("t", "a", "1.0.0", "sha:other")
	copyRec.Layer = "M"
	note("put in a second layer", s.PutManifest(ctx, copyRec))
	note("put again in the second layer", s.PutManifest(ctx, copyRec))
	changed := copyRec
	changed.ContentHash = "sha:third"
	note("other bytes in the second layer", errors.Is(s.PutManifest(ctx, changed), store.ErrImmutableViolation))
	first, err := s.GetManifest(ctx, "t", "L", "a", "1.0.0")
	note("first copy", err == nil && first.ContentHash == rec.ContentHash)
	second, err := s.GetManifest(ctx, "t", "M", "a", "1.0.0")
	note("second copy", err == nil && second.ContentHash == "sha:other")
	rows, err := s.ListManifestsInLayers(ctx, "t", []string{"L", "M"}, "a")
	must(t, err)
	note("both copies", rowKeys(rows))
	must(t, s.SoftDeleteArtifacts(ctx, "t", "M", []string{"a"}, time.Now().UTC(), ""))
	_, err = s.GetManifest(ctx, "t", "L", "a", "1.0.0")
	note("first copy after the second's removal", err)
	if ob, ok := s.(store.VectorOutbox); ok {
		now := time.Now().UTC()
		pending := func(layer, hash string) {
			r := manifestRec("t", "q", "1.0.0", hash)
			r.Layer = layer
			must(t, ob.PutManifestWithVectorPending(ctx, r, store.VectorPending{TenantID: "t", ArtifactID: "q", Version: "1.0.0",
				Text: "q", EnqueuedAt: now, NextRetryAt: now}, ""))
		}
		pending("M", "sha:q")
		pending("L", "sha:q2")
		keys, err := ob.ListVectorPendingKeys(ctx, "t")
		must(t, err)
		note("outbox of both copies", sortedPendingKeys(keys))
		must(t, MarkPendingDone(ctx, ob, "t", "L", "q", "1.0.0"))
		keys, err = ob.ListVectorPendingKeys(ctx, "t")
		must(t, err)
		note("outbox after done of another layer", keys)
		must(t, MarkPendingDone(ctx, ob, "t", "M", "q", "1.0.0"))
		keys, err = ob.ListVectorPendingKeys(ctx, "t")
		must(t, err)
		note("outbox after done", len(keys))
	} else {
		note("outbox of both copies", []store.VectorPendingKey{{Layer: "L", ArtifactID: "q", Version: "1.0.0"}, {Layer: "M", ArtifactID: "q", Version: "1.0.0"}})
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
		"put in a second layer=<nil>",
		"put again in the second layer=<nil>",
		"other bytes in the second layer=true",
		"first copy=true",
		"second copy=true",
		"both copies=[L/a@1.0.0 M/a@1.0.0]",
		"first copy after the second's removal=<nil>",
		"outbox of both copies=[{L q 1.0.0} {M q 1.0.0}]",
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
	_, first := s.MigrateKeys(ctx, false, store.VectorKeyTarget{})
	second, secondErr := s.MigrateKeys(ctx, false, store.VectorKeyTarget{})
	must(t, s.SetDataMigrationApplied(ctx, "layer-copies-2", true))
	_, newer := s.MigrateKeys(ctx, true, store.VectorKeyTarget{})
	must(t, s.SetDataMigrationApplied(ctx, "layer-copies-2", false))
	got := fmt.Sprintf("first=%v second=%d %v newer=%v %v", first, len(second.Parts), secondErr,
		errors.Is(newer, store.ErrStoreFromNewerRelease), newer != nil && strings.Contains(newer.Error(), "layer-copies-2"))
	if want := "first=<nil> second=0 <nil> newer=true true"; got != want {
		t.Errorf("key migrations on a new store: %s, want %s", got, want)
	}
}

// keyMigrationsRecordTheFloor pins that a key-migration run refused because
// the store records a key migration this build does not know records no
// rollback floor, and that the first run that commits a part records the
// build's floor, which a later run leaves in place.
//
// Spec: §13.4 (Rollback floors)
func keyMigrationsRecordTheFloor(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "t")
	must(t, s.SetDataMigrationApplied(ctx, "layer-copies-2", true))
	_, newer := s.MigrateKeys(ctx, true, store.VectorKeyTarget{})
	refused, err1 := s.DataMigrationApplied(ctx, store.FloorRecord())
	must(t, s.SetDataMigrationApplied(ctx, "layer-copies-2", false))
	first, firstErr := s.MigrateKeys(ctx, false, store.VectorKeyTarget{})
	recorded, err2 := s.DataMigrationApplied(ctx, store.FloorRecord())
	second, secondErr := s.MigrateKeys(ctx, false, store.VectorKeyTarget{})
	kept, err3 := s.DataMigrationApplied(ctx, store.FloorRecord())
	got := fmt.Sprintf("newer=%v floor=%v first=%v %v floor=%v second=%d %v floor=%v reads=%v %v %v",
		errors.Is(newer, store.ErrStoreFromNewerRelease), refused, len(first.Parts) > 0, firstErr, recorded,
		len(second.Parts), secondErr, kept, err1, err2, err3)
	if want := "newer=true floor=false first=true <nil> floor=true second=0 <nil> floor=true reads=<nil> <nil> <nil>"; got != want {
		t.Errorf("rollback floor of the key migrations: %s, want %s", got, want)
	}
}

// concurrentIdenticalPuts pins that puts of one record that race each other
// are idempotent: each returns nil whichever commits first, and the store
// holds the version once, through PutManifest and through the outbox put.
// A put whose conflict target names only one of the unique indexes over the
// key lets a racing insert of the same key fail with a raw unique violation.
//
// Spec: §4.7 (immutability under concurrent ingest), §13.4 (Key migrations)
func concurrentIdenticalPuts(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "t")
	ob, _ := s.(store.VectorOutbox)
	const rounds, writers = 20, 16
	var failures []string
	var mu sync.Mutex
	for round := range rounds {
		rec := manifestRec("t", fmt.Sprintf("race/%02d", round), "1.0.0", "sha:race")
		rec.Layer = "L"
		var wg sync.WaitGroup
		for w := range writers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				var err error
				if ob != nil && w%2 == 1 {
					now := time.Now().UTC()
					err = ob.PutManifestWithVectorPending(ctx, rec, store.VectorPending{TenantID: "t", ArtifactID: rec.ArtifactID,
						Version: rec.Version, Text: "x", EnqueuedAt: now, NextRetryAt: now}, "")
				} else {
					err = s.PutManifest(ctx, rec)
				}
				if err != nil {
					mu.Lock()
					failures = append(failures, err.Error())
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
	}
	rows, err := s.ListLayerManifests(ctx, "t", "L", false)
	must(t, err)
	if len(failures) != 0 || len(rows) != rounds {
		t.Errorf("concurrent identical puts: %d failures %v, %d rows; want none and %d rows", len(failures), failures, len(rows), rounds)
	}
}
