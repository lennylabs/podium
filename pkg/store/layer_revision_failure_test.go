package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// revisionWrites runs each write the per-layer revision governs against the
// layer L the store holds as read, and returns the error of each.
func revisionWrites(ctx context.Context, s Store, tenant string, read LayerConfig) map[string]error {
	cfg := LayerConfig{TenantID: tenant, ID: "L", SourceType: "local", LocalPath: "/y"}
	_, regNone := s.RegisterLayerConfig(ctx, cfg, nil, false)
	_, regRead := s.RegisterLayerConfig(ctx, cfg, &read, false)
	_, reorder := s.ReorderLayerConfigs(ctx, tenant, []LayerOrderWrite{{ID: "L", Order: 20, CreatedAt: read.CreatedAt, Revision: read.Revision}})
	declared := read
	declared.Declared = true
	return map[string]error{
		"register-none": regNone,
		"register-read": regRead,
		"reorder":       reorder,
		"declared":      s.PutDeclaredLayerConfig(ctx, declared),
		"keep":          s.PutLayerConfigKeepingVisibility(ctx, read),
	}
}

// failedWrites renders which writes returned a store error rather than a
// condition's refusal.
func failedWrites(errs map[string]error) string {
	var out []string
	for _, k := range []string{"register-none", "register-read", "reorder", "declared", "keep"} {
		err := errs[k]
		refused := errors.Is(err, ErrLayerChanged) || errors.Is(err, ErrNotFound) || errors.Is(err, ErrLayerLive)
		out = append(out, fmt.Sprintf("%s=%v", k, err != nil && !refused))
	}
	return strings.Join(out, " ")
}

// Spec: §7.3.1 (Concurrent writes of a layer) — a register, a reorder, a
// start's write, and a write of a live row that the metadata store fails,
// at the read of the revision or at the transaction itself, return the
// store's error and none of the condition refusals, so the caller answers it
// as a store failure rather than reading the layer again.
func TestLayerRevisionWrites_StoreFailures(t *testing.T) {
	ctx := context.Background()
	tenant := fmt.Sprintf("revfail-%d", time.Now().UnixNano())
	want := "register-none=true register-read=true reorder=true declared=true keep=true"
	type broken struct {
		s     Store
		fault func()
	}
	cases := map[string]func() broken{
		"sqlite": func() broken {
			s, err := OpenSQLite(filepath.Join(t.TempDir(), "podium.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close() })
			return broken{s, func() {
				if _, err := s.db.ExecContext(ctx, `ALTER TABLE layer_configs DROP COLUMN revision`); err != nil {
					t.Fatal(err)
				}
			}}
		},
	}
	if os.Getenv("PODIUM_POSTGRES_DSN") != "" {
		cases["postgres"] = func() broken {
			p, conn := openPostgresOrg(t, tenant)
			return broken{p, func() {
				if _, err := conn.ExecContext(ctx, `ALTER TABLE layer_configs DROP COLUMN revision`); err != nil {
					t.Fatal(err)
				}
			}}
		}
	}
	for name, open := range cases {
		t.Run(name, func(t *testing.T) {
			b := open()
			if name == "sqlite" {
				if err := b.s.CreateTenant(ctx, Tenant{ID: tenant, Name: tenant}); err != nil {
					t.Fatal(err)
				}
			}
			if err := b.s.PutLayerConfig(ctx, LayerConfig{TenantID: tenant, ID: "L", SourceType: "local", LocalPath: "/x"}); err != nil {
				t.Fatal(err)
			}
			read, err := b.s.GetLayerConfig(ctx, tenant, "L")
			if err != nil {
				t.Fatal(err)
			}
			b.fault()
			if got := failedWrites(revisionWrites(ctx, b.s, tenant, read)); got != want {
				t.Errorf("writes over a table without the revision column: %s, want %s", got, want)
			}
		})
	}
}

// Spec: §7.3.1 (Concurrent writes of a layer) — the same writes on a closed
// metadata store return the store's error.
func TestLayerRevisionWrites_ClosedStore(t *testing.T) {
	ctx := context.Background()
	type closer interface {
		Store
		Close() error
	}
	stores := map[string]closer{}
	s, err := OpenSQLite(filepath.Join(t.TempDir(), "podium.db"))
	if err != nil {
		t.Fatal(err)
	}
	stores["sqlite"] = s
	if dsn := os.Getenv("PODIUM_POSTGRES_DSN"); dsn != "" {
		p, err := OpenPostgres(dsn)
		if err != nil {
			t.Skipf("OpenPostgres: %v", err)
		}
		stores["postgres"] = p
	}
	read := LayerConfig{TenantID: "closed", ID: "L", SourceType: "local", LocalPath: "/x"}
	for name, st := range stores {
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
		if got, want := failedWrites(revisionWrites(ctx, st, "closed", read)), "register-none=true register-read=true reorder=true declared=true keep=true"; got != want {
			t.Errorf("%s: writes on a closed store: %s, want %s", name, got, want)
		}
	}
}

// Spec: §7.3.1 (Visibility entries, Declared layers) — the start write of a
// declared layer applies the visibility entry rule as every layer write does,
// so an entry holding a line feed is refused and the row stays as stored.
func TestPutDeclaredLayerConfig_RefusesAnInvalidEntry(t *testing.T) {
	tenant := fmt.Sprintf("declent-%d", time.Now().UnixNano())
	var got []string
	stores := purgeStores(t, tenant)
	for _, name := range []string{"memory", "sqlite", "postgres"} {
		s, ok := stores[name]
		if !ok {
			continue
		}
		ctx := context.Background()
		if err := s.PutLayerConfig(ctx, LayerConfig{TenantID: tenant, ID: "L", SourceType: "local", LocalPath: "/x", Users: []string{"alice"}}); err != nil {
			t.Fatal(err)
		}
		read, err := s.GetLayerConfig(ctx, tenant, "L")
		if err != nil {
			t.Fatal(err)
		}
		bad := read
		bad.Users = []string{"alice\nbob"}
		err = s.PutDeclaredLayerConfig(ctx, bad)
		after, _ := s.GetLayerConfig(ctx, tenant, "L")
		got = append(got, fmt.Sprintf("%s err=%v users=%v", name, err != nil, after.Users))
	}
	for _, line := range got {
		if !strings.HasSuffix(line, "err=true users=[alice]") {
			t.Errorf("declared write of an invalid entry: %v", got)
			break
		}
	}
}
