package core_test

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector/vectortest"
)

// rekeyCopiesStores returns a fresh memory store, a fresh SQLite store, and,
// when PODIUM_POSTGRES_DSN is set, a Postgres store on a database of its own.
func rekeyCopiesStores(t *testing.T) map[string]func(t *testing.T) store.Store {
	out := map[string]func(t *testing.T) store.Store{
		"memory": func(t *testing.T) store.Store { return store.NewMemory() },
		"sqlite": func(t *testing.T) store.Store {
			s, err := store.OpenSQLite(filepath.Join(t.TempDir(), "podium.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close() })
			return s
		},
	}
	base := os.Getenv("PODIUM_POSTGRES_DSN")
	if base == "" {
		return out
	}
	out["postgres"] = func(t *testing.T) store.Store {
		admin, err := sql.Open("postgres", base)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = admin.Close() }()
		name := fmt.Sprintf("podium_core_rekey_%d", time.Now().UnixNano())
		if _, err := admin.Exec("CREATE DATABASE " + name); err != nil {
			t.Skipf("create a database: %v", err)
		}
		t.Cleanup(func() {
			if a, err := sql.Open("postgres", base); err == nil {
				_, _ = a.Exec("DROP DATABASE IF EXISTS " + name + " WITH (FORCE)")
				_ = a.Close()
			}
		})
		slash := strings.LastIndex(base, "/")
		rest := ""
		if q := strings.Index(base[slash:], "?"); q >= 0 {
			rest = base[slash+q:]
		}
		p, err := store.OpenPostgres(base[:slash+1] + name + rest)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = p.Close() })
		return p
	}
	return out
}

// Spec: §13.4 (Key migrations), §4.7 (Vectors written before per-layer keys),
// §4.6 (Same-ID copies) — layer-copies-1 runs on a store whose re-key work
// list still holds entries, without waiting for the drain. A second layer then
// stores its copy of x@1.0.0, whose old ID the vector of layer L's copy
// occupies, and writes its own vector under its per-layer ID. The drain moves
// each entry's own point: L's entry moves the old vector to L's per-layer ID,
// M's copy, which has no entry, keeps the vector it wrote, and the old ID is
// gone.
func TestDrainVectorRekey_MovesEachEntrysOwnPointAfterCopies(t *testing.T) {
	for name, open := range rekeyCopiesStores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			st := open(t)
			if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
				t.Fatal(err)
			}
			for _, row := range [][2]string{{"L", "x"}, {"M", "z"}} {
				if err := st.PutManifest(ctx, store.ManifestRecord{TenantID: "t", Layer: row[0], ArtifactID: row[1], Version: "1.0.0",
					ContentHash: "sha256:" + row[0] + row[1], Type: "agent", Description: row[1]}); err != nil {
					t.Fatal(err)
				}
			}
			// A store that a build before vector-keys-1 migrated records
			// layer-keys-1 alone, so the run captures the rows' entries. A
			// Postgres tenant schema created on a new store records every
			// part at its creation, so the case clears those records.
			if name == "postgres" {
				for _, record := range []string{"vector-keys-1/t", "vector-keys-1/key", "layer-copies-1/t", "layer-copies-1/public"} {
					if err := st.SetDataMigrationApplied(ctx, record, false); err != nil {
						t.Fatal(err)
					}
				}
			}
			vec := vectortest.NewManaged(rekeyDim)
			vec.PutOld("t", "x", "1.0.0", basis(rekeyDim, 0))
			vec.PutOld("t", "z", "1.0.0", basis(rekeyDim, 1))
			report, err := st.MigrateKeys(ctx, true, store.VectorKeyTarget{})
			if err != nil {
				t.Fatal(err)
			}
			copies, err := st.DataMigrationApplied(ctx, store.KeyMigrationLayerCopies)
			if err != nil {
				t.Fatal(err)
			}
			entries, err := st.ListVectorRekey(ctx, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			recorded := copies
			for _, p := range report.Parts {
				recorded = recorded || strings.HasPrefix(p.Record, store.KeyMigrationLayerCopies)
			}
			if !recorded || len(entries) != 2 {
				t.Fatalf("parts=%v copies recorded=%v entries=%d, want layer-copies-1 recorded beside two pending entries", report.Parts, recorded, len(entries))
			}

			if err := st.PutManifest(ctx, store.ManifestRecord{TenantID: "t", Layer: "M", ArtifactID: "x", Version: "1.0.0",
				ContentHash: "sha256:Mx", Type: "agent", Description: "x"}); err != nil {
				t.Fatalf("store M's copy of x@1.0.0: %v", err)
			}
			if err := vec.Put(ctx, "t", "M", "x", "1.0.0", basis(rekeyDim, 2)); err != nil {
				t.Fatal(err)
			}
			reg := core.New(st, "t", pubLayer).WithVectorSearch(vec, scriptedEmbedder{dim: rekeyDim})
			res, err := reg.DrainVectorRekey(ctx, 0, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			point := func(layerID, id string) string {
				v, _, err := vec.StoredVector(ctx, "t", layerID, id, "1.0.0")
				if err != nil {
					return "none"
				}
				return fmt.Sprint(v)
			}
			left, _ := st.ListVectorRekey(ctx, nil, 0)
			got := fmt.Sprintf("%+v L/x=%s M/x=%s M/z=%s old x=%v z=%v entries=%d", res, point("L", "x"), point("M", "x"), point("M", "z"),
				vec.HasOld("t", "x", "1.0.0"), vec.HasOld("t", "z", "1.0.0"), len(left))
			want := fmt.Sprintf("{Moved:2 Queued:0 Dropped:0 Failed:0} L/x=%v M/x=%v M/z=%v old x=false z=false entries=0",
				basis(rekeyDim, 0), basis(rekeyDim, 2), basis(rekeyDim, 1))
			if got != want {
				t.Errorf("drain after copies:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}
