package serverboot

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/lint"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/store"
)

// TestTombstoneUnservedRows_EveryRun pins the pass over rows an earlier
// release left served: a run tombstones them and logs the counts of each kind
// it changed, and a second run over the same rows changes and logs nothing.
//
// Spec: §8.4
func TestTombstoneUnservedRows_EveryRun(t *testing.T) {
	ctx := context.Background()
	st := newMemoryStoreWithTenant(t)
	doc := "---\ntype: agent\nversion: 1.0.0\ndescription: Routes the plan.\ndelegates_to:\n  - x/y\n---\n\nRoutes.\n"
	if err := st.PutManifest(ctx, store.ManifestRecord{TenantID: "default", ArtifactID: "gone/a", Version: "1.0.0", ContentHash: "h", Type: "agent", Layer: "gone", Frontmatter: []byte(doc)}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutDependency(ctx, "default", store.DependencyEdge{From: "gone/a", To: "x/y", Kind: "delegates_to"}, ""); err != nil {
		t.Fatal(err)
	}
	var lines []string
	logf := func(f string, a ...any) { lines = append(lines, fmt.Sprintf(f, a...)) }
	now := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	if err := tombstoneUnservedRows(ctx, st, now, logf); err != nil {
		t.Fatal(err)
	}
	rows, _ := st.ListManifests(ctx, "default")
	edges, _ := st.DependentsOf(ctx, "default", "x/y")
	if err := tombstoneUnservedRows(ctx, st, now, logf); err != nil {
		t.Fatal(err)
	}
	got := fmt.Sprintf("served=%d edges=%d lines=%d", len(rows), len(edges), len(lines))
	if got != "served=0 edges=0 lines=3" ||
		lines[0] != "unserved dependencies: tenant default: deleted 1 edge(s) that named no layer and recorded 1 edge(s) from the stored versions" ||
		!strings.Contains(lines[1], "unserved manifests: soft-deleted 0 row(s) of an unregistered layer") ||
		!strings.Contains(lines[1], "1 row(s) of a layer the store does not hold") ||
		!strings.Contains(lines[2], "unserved dependencies: soft-deleted 0 row(s) of an unregistered layer with the layer's unregister time and 1 row(s)") {
		t.Errorf("unserved-row pass: %s %q", got, lines)
	}
}

// TestUnservedRows_SweepHandlesRowsAfterTheFirstPass is the reviewer's
// rolling-upgrade case: after a start ran the pass, a replica of an earlier
// release stores a live version on a layer whose row its own purge removed.
// The next store retention sweep soft-deletes it, so a public caller is not
// served it.
//
// Spec: §8.4
func TestUnservedRows_SweepHandlesRowsAfterTheFirstPass(t *testing.T) {
	ctx := context.Background()
	st := newMemoryStoreWithTenant(t)
	logf := func(string, ...any) {}
	if err := tombstoneUnservedRows(ctx, st, time.Now(), logf); err != nil {
		t.Fatal(err)
	}
	// A live layer, so the registry is not in unfiltered mode.
	if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "default", ID: "kept", SourceType: "local", Organization: true}); err != nil {
		t.Fatal(err)
	}
	// What a 0.7.0 replica leaves: a live row whose layer row its purge removed.
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "gone", "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "gone", "a", "SKILL.md"), []byte("---\nname: a\nversion: 1.0.0\ndescription: Alice's plan for the quarter.\n---\n\nALICE-SECRET\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ingest.Ingest(ctx, st, ingest.Request{TenantID: "default", LayerID: "gone", Files: os.DirFS(dir), Linter: &lint.Linter{}}); err != nil {
		t.Fatal(err)
	}
	runStoreRetentionOnce(ctx, st, 0, 30*24*time.Hour)
	reg, err := core.New(st, "default", nil).WithLayerRows(ctx, "default")
	if err != nil {
		t.Fatal(err)
	}
	if _, lerr := reg.LoadArtifact(ctx, layer.Identity{IsPublic: true}, "gone/a", core.LoadArtifactOptions{}); lerr == nil {
		t.Errorf("public caller loads gone/a after a sweep that followed the first pass")
	}
}

// TestUnservedRows_SweepHandlesDomainRecordsAfterTheFirstPass is the
// reviewer's DOMAIN.md case: after a start ran the pass, a replica of an
// earlier release stores a DOMAIN.md record on a layer the store does not
// hold. The next pass soft-deletes it, so a public load_domain is not
// served its text.
//
// Spec: §8.4
func TestUnservedRows_SweepHandlesDomainRecordsAfterTheFirstPass(t *testing.T) {
	ctx := context.Background()
	st := newMemoryStoreWithTenant(t)
	var lines []string
	logf := func(f string, a ...any) { lines = append(lines, fmt.Sprintf(f, a...)) }
	if err := tombstoneUnservedRows(ctx, st, time.Now(), logf); err != nil {
		t.Fatal(err)
	}
	if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "default", ID: "kept", SourceType: "local", Organization: true}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutDomain(ctx, store.DomainRecord{TenantID: "default", Layer: "gone", Path: "plans", Raw: []byte("---\ndescription: ALICE-DOMAIN-SECRET\n---\n")}, ""); err != nil {
		t.Fatal(err)
	}
	// The pass each store retention sweep runs.
	if err := tombstoneUnservedRows(ctx, st, time.Now(), logf); err != nil {
		t.Fatal(err)
	}
	reg, err := core.New(st, "default", nil).WithLayerRows(ctx, "default")
	if err != nil {
		t.Fatal(err)
	}
	res, err := reg.LoadDomain(ctx, layer.Identity{IsPublic: true}, "plans", core.LoadDomainOptions{})
	if err == nil || len(lines) != 1 || !strings.HasPrefix(lines[0], "unserved domains: soft-deleted 0 row(s) of an unregistered layer with the layer's unregister time and 1 row(s)") {
		t.Errorf("public load_domain(plans) after the second pass = %q, %v; log %q", res.Description, err, lines)
	}
}

// passFault fails the unserved-row pass.
type passFault struct {
	store.Store
	err error
}

func (s passFault) TombstoneUnservedRows(context.Context, store.UnservedRows, time.Time) (store.UnservedCount, error) {
	return store.UnservedCount{}, s.err
}

// TestTombstoneUnservedRows_PassFailure pins that a pass the store fails
// fails the start.
func TestTombstoneUnservedRows_PassFailure(t *testing.T) {
	boom := errors.New("store down")
	err := tombstoneUnservedRows(context.Background(), passFault{Store: newMemoryStoreWithTenant(t), err: boom}, time.Now(), func(string, ...any) {})
	if !errors.Is(err, boom) {
		t.Errorf("failed pass: err=%v, want the store failure", err)
	}
}

// TestStartUnservedPass_FailureDoesNotStopTheStart pins that a pass the
// store fails at a start is logged as a warning and returns, so the start
// goes on and the next sweep retries it.
//
// Spec: §8.4
func TestStartUnservedPass_FailureDoesNotStopTheStart(t *testing.T) {
	var lines []string
	startUnservedPass(context.Background(), passFault{Store: newMemoryStoreWithTenant(t), err: errors.New("relation \"layer_configs\" does not exist")}, time.Now(),
		func(f string, a ...any) { lines = append(lines, fmt.Sprintf(f, a...)) })
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "warning: unserved manifests: relation \"layer_configs\" does not exist") ||
		!strings.HasSuffix(lines[0], "; the next store retention sweep retries it") {
		t.Errorf("start pass failure logged %q", lines)
	}
}
