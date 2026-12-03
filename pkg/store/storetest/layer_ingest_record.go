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

// layerWritesKeepIngestRecord covers the ingest record of a layer row across
// the layer writes. The start write of a declared layer, PutDeclaredLayerConfig,
// writes the declared fields and the declared marker over the live row and
// keeps its created_at, last_ingested_ref, and last_ingested_at; it writes
// nothing over an absent or soft-deleted row. A write built from a row read
// before the start returns ErrLayerChanged and writes nothing, so it puts back
// none of the fields the start wrote. The writes built from a fresh read keep
// the record a cycle stored. The registration write, PutLayerConfig, writes
// the record it carries.
//
// Spec: §7.3.1 (Declared layers, The layer object, Removed artifacts, Writes on an unregistered layer, Concurrent writes of a layer)
func layerWritesKeepIngestRecord(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "t")
	created := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	must(t, s.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "L", SourceType: "git",
		Repo: "https://example.invalid/a.git", Ref: "main", Order: 10, CreatedAt: created}))
	stale, err := s.GetLayerConfig(ctx, "t", "L")
	must(t, err)
	at := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	ref := strings.Repeat("a", 40)
	_, _, err = s.ClaimLayerIngest(ctx, "t", "L", "c1")
	must(t, err)
	must(t, s.RecordLayerIngest(ctx, "t", "L", "c1", ref, &at))

	var got []string
	note := func(op string, err error) {
		lc, gerr := s.GetLayerConfig(ctx, "t", "L")
		got = append(got, fmt.Sprintf("%s err=%v changed=%v notfound=%v live=%v ref=%s ord=%d public=%v declared=%v created=%v ingested_ref=%v ingested_at=%v",
			op, err != nil, errors.Is(err, store.ErrLayerChanged), errors.Is(err, store.ErrNotFound), gerr == nil, lc.Ref, lc.Order, lc.Public, lc.Declared,
			lc.CreatedAt.Equal(created), lc.LastIngestedRef == ref, lc.LastIngestedAt != nil && lc.LastIngestedAt.Equal(at)))
	}
	fresh := func() store.LayerConfig {
		lc, err := s.GetLayerConfig(ctx, "t", "L")
		must(t, err)
		lc.LastIngestedRef, lc.LastIngestedAt = "", nil
		return lc
	}
	declared := store.LayerConfig{TenantID: "t", ID: "L", SourceType: "git", Repo: "https://example.invalid/a.git",
		Ref: "release", Order: 10, Public: true, Declared: true, CreatedAt: created.Add(time.Hour), Revision: stale.Revision}
	note("declared", s.PutDeclaredLayerConfig(ctx, declared))
	stale.Order = 20
	note("stale-keep", s.PutLayerConfigKeepingVisibility(ctx, stale))
	note("stale-if", s.PutLayerConfigIf(ctx, stale, fresh().VisibilityState()))
	note("stale-if-trust", s.PutLayerConfigIfTrust(ctx, stale, nil, nil))
	note("stale-declared", s.PutDeclaredLayerConfig(ctx, declared))
	keep := fresh()
	keep.Order = 20
	note("keep", s.PutLayerConfigKeepingVisibility(ctx, keep))
	cond := fresh()
	state := cond.VisibilityState()
	cond.Public = false
	note("if", s.PutLayerConfigIf(ctx, cond, state))
	note("if-trust", s.PutLayerConfigIfTrust(ctx, fresh(), nil, nil))
	note("absent", s.PutDeclaredLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "none", SourceType: "local", LocalPath: "/n"}))
	_, gerr := s.GetLayerConfig(ctx, "t", "none")
	got = append(got, fmt.Sprintf("absent stored=%v", gerr == nil))
	reg := store.LayerConfig{TenantID: "t", ID: "L", SourceType: "git", Repo: "https://example.invalid/a.git", Ref: "main", Order: 10, CreatedAt: created}
	note("register", s.PutLayerConfig(ctx, reg))
	must(t, s.DeleteLayerConfig(ctx, "t", "L"))
	err = s.PutDeclaredLayerConfig(ctx, declared)
	_, gerr = s.GetLayerConfig(ctx, "t", "L")
	got = append(got, fmt.Sprintf("soft-deleted notfound=%v live=%v", errors.Is(err, store.ErrNotFound), gerr == nil))
	rec := ` created=true ingested_ref=true ingested_at=true`
	want := strings.Join([]string{
		`declared err=false changed=false notfound=false live=true ref=release ord=10 public=true declared=true` + rec,
		`stale-keep err=true changed=true notfound=false live=true ref=release ord=10 public=true declared=true` + rec,
		`stale-if err=true changed=true notfound=false live=true ref=release ord=10 public=true declared=true` + rec,
		`stale-if-trust err=true changed=true notfound=false live=true ref=release ord=10 public=true declared=true` + rec,
		`stale-declared err=true changed=true notfound=false live=true ref=release ord=10 public=true declared=true` + rec,
		`keep err=false changed=false notfound=false live=true ref=release ord=20 public=true declared=true` + rec,
		`if err=false changed=false notfound=false live=true ref=release ord=20 public=false declared=true` + rec,
		`if-trust err=false changed=false notfound=false live=true ref=release ord=20 public=false declared=true` + rec,
		`absent err=true changed=false notfound=true live=true ref=release ord=20 public=false declared=true` + rec,
		"absent stored=false",
		`register err=false changed=false notfound=false live=true ref=main ord=10 public=false declared=false created=true ingested_ref=false ingested_at=false`,
		"soft-deleted notfound=true live=false",
	}, "\n")
	if strings.Join(got, "\n") != want {
		t.Errorf("ingest record across the layer writes:\n%s\nwant:\n%s", strings.Join(got, "\n"), want)
	}
}
