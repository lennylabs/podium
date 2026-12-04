package store

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/lennylabs/podium/pkg/vector"
)

// Spec: §13.4 (Key migrations), §4.7 (Vectors written before per-layer
// keys) — the backfill plan keeps a held vector, gives a layerless one its
// manifest row's layer, keeps a layerless vector whose row records no layer,
// keeps and labels a per-layer DOMAIN.md vector whose record exists, and
// deletes a vector no row holds, a layerless vector that two layers' rows
// hold, a DOMAIN.md vector at "@domain", one whose record is gone, and one
// labelled with another layer than its version names.
func TestPlanTenantVectors(t *testing.T) {
	rows := []vector.RowKey{
		{Layer: "L", ArtifactID: "held", Version: "1"},
		{Layer: "M", ArtifactID: "held", Version: "1"},
		{ArtifactID: "bare", Version: "1"},
		{ArtifactID: "nolayer", Version: "1"},
		{ArtifactID: "ghost", Version: "1"},
		{ArtifactID: "copied", Version: "1"},
		{ArtifactID: "d", Version: vector.LegacyDomainVersion},
		{ArtifactID: "d", Version: vector.DomainVersionPrefix + "L"},
		{Layer: "L", ArtifactID: "d", Version: vector.DomainVersionPrefix + "L"},
		{Layer: "M", ArtifactID: "e", Version: vector.DomainVersionPrefix + "L"},
		{ArtifactID: "gone", Version: vector.DomainVersionPrefix + "L"},
	}
	manifests := []vector.RowKey{
		{Layer: "L", ArtifactID: "held", Version: "1"},
		{Layer: "L", ArtifactID: "bare", Version: "1"},
		{ArtifactID: "nolayer", Version: "1"},
		{Layer: "L", ArtifactID: "copied", Version: "1"},
		{Layer: "M", ArtifactID: "copied", Version: "1"},
	}
	domains := map[[2]string]bool{{"L", "d"}: true, {"L", "e"}: true}
	plan := planTenantVectors("t", rows, manifests, domains)
	got := fmt.Sprintf("assign=%v drop=%v changes=%v none=%v", plan.assign, plan.drop, plan.changes(),
		planTenantVectors("t", nil, nil, nil).changes())
	want := "assign=[{{ bare 1} L} {{ d @domain:L} L}] " +
		"drop=[{M held 1} { ghost 1} { copied 1} { d @domain} {M e @domain:L} { gone @domain:L}] " +
		"changes=[vector layers (2 assigned, 6 deleted)] none=[]"
	if got != want {
		t.Errorf("plan:\n%s\nwant:\n%s", got, want)
	}
}

// Spec: §13.4 (Key migrations) — the memory store's capture writes the
// entries of every tenant, and its work list reads in tenant, layer,
// artifact, and version order.
func TestVectorRekey_MemoryOrder(t *testing.T) {
	ctx := context.Background()
	s := NewMemory()
	for _, r := range []struct{ tenant, layer, id, version string }{
		{"u", "L", "a", "1"}, {"t", "M", "z", "1"}, {"t", "L", "b", "1"}, {"t", "L", "a", "2"}, {"t", "L", "c", "1"}, {"t", "L", "a", "1"},
	} {
		if err := s.PutManifest(ctx, ManifestRecord{TenantID: r.tenant, Layer: r.layer, ArtifactID: r.id, Version: r.version,
			ContentHash: "h", Type: "agent"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.MigrateKeys(ctx, true, VectorKeyTarget{}); err != nil {
		t.Fatal(err)
	}
	entries, err := s.ListVectorRekey(ctx, nil, 0)
	var keys []string
	for _, e := range entries {
		keys = append(keys, e.TenantID+"/"+e.Layer+"/"+e.ArtifactID+"@"+e.Version)
	}
	if want := "[t/L/a@1 t/L/a@2 t/L/b@1 t/L/c@1 t/M/z@1 u/L/a@1] <nil>"; fmt.Sprint(keys, " ", err) != want {
		t.Errorf("entries = %v %v, want %s", keys, err, want)
	}
}

// Spec: §13.4 (Key migrations) — with sqlite-vec in a file other than the
// SQLite store's, the part commits in the vector file and then writes its
// record in the store, and a later run writes nothing.
func TestVectorKeys_SQLiteWithAVectorFileOfItsOwn(t *testing.T) {
	ctx := context.Background()
	s, err := OpenSQLite(loadSQLiteDump(t, "sqlite-0.7.0.sql"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	const tenant = "c9339ace-3628-5d75-9fce-9131b6e93305"
	v := sqliteOldVectors(t, filepath.Join(t.TempDir(), "vectors.db"), vkSeeds(tenant))
	report, err := s.MigrateKeys(ctx, true, VectorKeyTarget{Tables: []VectorTable{{Migrator: v}}})
	again, againErr := s.MigrateKeys(ctx, true, VectorKeyTarget{Tables: []VectorTable{{Migrator: v}}})
	got := fmt.Sprintf("parts=%d %v rows=%s key=%v records=%v again=%d %v", len(report.Parts), err,
		vkRows(t, v.DB(), "vec_index"), vkKeyChanges(t, v), sqliteRecords(t, s), len(again.Parts), againErr)
	want := fmt.Sprintf("parts=3 <nil> rows=%s key=[] records=[layer-copies-1 layer-keys-1 vector-keys-1] again=0 <nil>",
		vkWant(t, s.db, `?`, "manifests", tenant))
	if got != want {
		t.Errorf("separate vector file:\n%s\nwant:\n%s", got, want)
	}
}
