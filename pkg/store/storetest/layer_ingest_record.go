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
// nothing over an absent or soft-deleted row. The writes built from a row
// read earlier keep the record a cycle stored after that read. The
// registration write, PutLayerConfig, writes the record it carries.
//
// Spec: §7.3.1 (Declared layers, The layer object, Removed artifacts, Writes on an unregistered layer)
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
		got = append(got, fmt.Sprintf("%s err=%v notfound=%v live=%v ref=%s public=%v declared=%v created=%v ingested_ref=%q ingested_at=%v",
			op, err != nil, errors.Is(err, store.ErrNotFound), gerr == nil, lc.Ref, lc.Public, lc.Declared,
			lc.CreatedAt.Equal(created), lc.LastIngestedRef, lc.LastIngestedAt != nil && lc.LastIngestedAt.Equal(at)))
	}
	declared := store.LayerConfig{TenantID: "t", ID: "L", SourceType: "git", Repo: "https://example.invalid/a.git",
		Ref: "release", Order: 10, Public: true, Declared: true, CreatedAt: created.Add(time.Hour)}
	note("declared", s.PutDeclaredLayerConfig(ctx, declared))
	state := stale.VisibilityState()
	stale.Order = 20
	note("keep", s.PutLayerConfigKeepingVisibility(ctx, stale))
	cur, err := s.GetLayerConfig(ctx, "t", "L")
	must(t, err)
	note("if", s.PutLayerConfigIf(ctx, stale, cur.VisibilityState()))
	note("if-trust", s.PutLayerConfigIfTrust(ctx, stale, nil, nil))
	note("if-trust-vis", s.PutLayerConfigIfTrust(ctx, stale, nil, &state))
	note("absent", s.PutDeclaredLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "none", SourceType: "local", LocalPath: "/n"}))
	_, gerr := s.GetLayerConfig(ctx, "t", "none")
	got = append(got, fmt.Sprintf("absent stored=%v", gerr == nil))
	reg := store.LayerConfig{TenantID: "t", ID: "L", SourceType: "git", Repo: "https://example.invalid/a.git", Ref: "main", Order: 10, CreatedAt: created}
	note("register", s.PutLayerConfig(ctx, reg))
	must(t, s.DeleteLayerConfig(ctx, "t", "L"))
	err = s.PutDeclaredLayerConfig(ctx, declared)
	_, gerr = s.GetLayerConfig(ctx, "t", "L")
	got = append(got, fmt.Sprintf("soft-deleted notfound=%v live=%v", errors.Is(err, store.ErrNotFound), gerr == nil))
	want := strings.Join([]string{
		`declared err=false notfound=false live=true ref=release public=true declared=true created=true ingested_ref="` + ref + `" ingested_at=true`,
		`keep err=false notfound=false live=true ref=main public=true declared=true created=true ingested_ref="` + ref + `" ingested_at=true`,
		`if err=false notfound=false live=true ref=main public=false declared=true created=true ingested_ref="` + ref + `" ingested_at=true`,
		`if-trust err=false notfound=false live=true ref=main public=false declared=true created=true ingested_ref="` + ref + `" ingested_at=true`,
		`if-trust-vis err=false notfound=false live=true ref=main public=false declared=true created=true ingested_ref="` + ref + `" ingested_at=true`,
		`absent err=true notfound=true live=true ref=main public=false declared=true created=true ingested_ref="` + ref + `" ingested_at=true`,
		"absent stored=false",
		`register err=false notfound=false live=true ref=main public=false declared=false created=true ingested_ref="" ingested_at=false`,
		"soft-deleted notfound=true live=false",
	}, "\n")
	if strings.Join(got, "\n") != want {
		t.Errorf("ingest record across the layer writes:\n%s\nwant:\n%s", strings.Join(got, "\n"), want)
	}
}
