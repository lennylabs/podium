package serverboot

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// Spec: §8.4 — the sweep purges exactly the rows whose vectors it deleted,
// at sub-second cutoffs too. Before the fix SQLite, which drops trailing
// zeros, and the purge compares it with the cutoff as text. The sweep selects
// the rows whose vectors it deletes with time.Before. When the cutoff's
// fraction is a prefix of a later deleted_at's fraction, the two disagree:
// SQL purges the record, Go keeps its embedding, and nothing deletes it later.
func TestStoreRetention_SubSecondCutoffKeepsRecordAndEmbeddingTogether(t *testing.T) {
	ctx := context.Background()
	st, err := store.OpenSQLite(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	_ = st.CreateTenant(ctx, store.Tenant{ID: "t"})
	vec := vector.NewMemory(8)
	if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "src", SourceType: "local", LocalPath: "/x"}); err != nil {
		t.Fatal(err)
	}
	putDomainWithVector(t, st, vec, "src", "hr")
	cutoff := time.Date(2026, 1, 1, 0, 0, 0, 120000000, time.UTC) // text "...00.12Z"
	deleted := cutoff.Add(time.Nanosecond)                        // text "...00.120000001Z", after the cutoff
	if err := st.SoftDeleteDomains(ctx, "t", "src", []string{"hr"}, deleted, ""); err != nil {
		t.Fatal(err)
	}
	r := storeRetention{st: st, vec: vec, layerWindow: time.Nanosecond, now: func() time.Time { return cutoff.Add(time.Nanosecond) }}
	r.runOnce(ctx)
	recs, _ := st.ListDomainsIncludingDeleted(ctx, "t")
	got := layersOfRows(t, vec)
	_, kept := got["hr@"+core.DomainVectorVersion("src")]
	t.Logf("records after the sweep: %d; embedding kept: %v", len(recs), kept)
	if len(recs) == 0 && kept {
		t.Errorf("the record was purged (its tombstone is after the cutoff) and its embedding was left behind")
	}
}
