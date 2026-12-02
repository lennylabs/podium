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

// rekeyKeys renders entries as layer/id@version#hash.
func rekeyKeys(entries []store.VectorRekeyEntry) string {
	var out []string
	for _, e := range entries {
		out = append(out, e.Layer+"/"+e.ArtifactID+"@"+e.Version+"#"+e.ContentHash)
	}
	return "[" + strings.Join(out, " ") + "]"
}

// vectorRekeyWorkList pins the re-key work list of the managed vector
// backends: the vector-keys-1 capture writes one entry per manifest row, the
// reads list it in key order, by limit, and by layer, the drain's last step
// runs in the transaction that removes the entry and keeps it when that step
// fails, a newer write removes an entry, the drain queues a row in the
// outbox, and the purge of removed artifacts removes the entries of the rows
// it removes and keeps the others.
//
// Spec: §4.7 (Vectors written before per-layer keys), §13.4 (Key migrations), §8.4
func vectorRekeyWorkList(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "t")
	for _, r := range []struct{ layer, id string }{{"L", "a"}, {"L", "b"}, {"M", "c"}} {
		rec := manifestRec("t", r.id, "1.0.0", "sha:"+r.id)
		rec.Layer = r.layer
		mustPut(t, s, rec)
	}
	_, err := s.MigrateKeys(ctx, true, store.VectorKeyTarget{})
	must(t, err)
	// The store's tenant was created with its records, as a new store's is;
	// clearing them makes the capture run, as on a store upgraded from 0.7.0.
	for _, name := range []string{"vector-keys-1", "vector-keys-1/t", "vector-keys-1/key"} {
		must(t, s.SetDataMigrationApplied(ctx, name, false))
	}
	_, err = s.MigrateKeys(ctx, true, store.VectorKeyTarget{Managed: true})
	must(t, err)

	var got []string
	note := func(label string, v any) { got = append(got, fmt.Sprintf("%s=%v", label, v)) }
	all, err := s.ListVectorRekey(ctx, 0)
	must(t, err)
	note("captured", rekeyKeys(all))
	two, err := s.ListVectorRekey(ctx, 2)
	must(t, err)
	note("limit 2", len(two))
	layerL, err := s.ListLayerVectorRekey(ctx, "t", "L")
	must(t, err)
	note("layer L", len(layerL))
	pa, err := s.VectorRekeyPending(ctx, "t", "L", "a", "1.0.0")
	must(t, err)
	pm, err := s.VectorRekeyPending(ctx, "t", "M", "a", "1.0.0")
	must(t, err)
	note("pending a under L|M", fmt.Sprint(pa, pm))
	entryA := store.VectorRekeyEntry{TenantID: "t", Layer: "L", ArtifactID: "a", Version: "1.0.0", ContentHash: "sha:a"}
	rowA, err := s.VectorRekeyRowExists(ctx, entryA)
	must(t, err)
	stale := entryA
	stale.ContentHash = "sha:other"
	rowStale, err := s.VectorRekeyRowExists(ctx, stale)
	must(t, err)
	note("row a|other hash", fmt.Sprint(rowA, rowStale))

	refused := errors.New("backend down")
	_, ferr := s.FinishVectorRekey(ctx, entryA, func(bool, bool) error { return refused })
	keptA, err := s.VectorRekeyPending(ctx, "t", "L", "a", "1.0.0")
	must(t, err)
	note("failed finish kept the entry", errors.Is(ferr, refused) && keptA)
	var seen []string
	present, err := s.FinishVectorRekey(ctx, entryA, func(entry, row bool) error {
		seen = append(seen, fmt.Sprint(entry, row))
		return nil
	})
	must(t, err)
	again, err := s.FinishVectorRekey(ctx, entryA, func(entry, row bool) error {
		seen = append(seen, fmt.Sprint(entry, row))
		return nil
	})
	must(t, err)
	note("finish twice", fmt.Sprint(present, again, seen))

	must(t, s.DeleteVectorRekey(ctx, "t", "M", "c", "1.0.0"))
	must(t, s.DeleteVectorRekey(ctx, "t", "M", "c", "1.0.0"))
	if ob, ok := s.(store.VectorOutbox); ok {
		must(t, ob.EnqueueVectorPending(ctx, store.VectorPending{TenantID: "t", Layer: "L", ArtifactID: "b", Version: "1.0.0", Text: "embed b"}))
		queued, err := ob.ListVectorPending(ctx, 10, time.Now().UTC().Add(time.Minute))
		must(t, err)
		var rows []string
		for _, p := range queued {
			rows = append(rows, p.Layer+"/"+p.ArtifactID+":"+p.Text)
		}
		note("queued", rows)
	}

	must(t, s.SoftDeleteArtifacts(ctx, "t", "L", []string{"b"}, time.Now().UTC().Add(-time.Hour), ""))
	due, err := store.SelectExpiredRemovals(ctx, s, "t", time.Now().UTC())
	must(t, err)
	_, err = s.PurgeExpiredArtifactRemovals(ctx, "t", due)
	must(t, err)
	left, err := s.ListVectorRekey(ctx, 0)
	must(t, err)
	note("after the purge", rekeyKeys(left))

	want := "captured=[L/a@1.0.0#sha:a L/b@1.0.0#sha:b M/c@1.0.0#sha:c] limit 2=2 layer L=2 pending a under L|M=true false " +
		"row a|other hash=true false failed finish kept the entry=true finish twice=true false [true true false true] " +
		"queued=[L/b:embed b] after the purge=[]"
	if g := strings.Join(got, " "); g != want {
		t.Errorf("re-key work list:\n%s\nwant:\n%s", g, want)
	}
}
