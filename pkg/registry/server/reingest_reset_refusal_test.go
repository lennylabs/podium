package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/clock"
	"github.com/lennylabs/podium/pkg/layer/source"
	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/store"
)

// seededCommit is the attested commit each layer of the harness records
// before a reset reingest, so a test can tell whether the reset was applied.
var seededCommit = strings.Repeat("a", 40)

// slowSource is a local source whose snapshot advances clk by took, as a
// long fetch would.
type slowSource struct {
	source.Local
	clk  *clock.Frozen
	took time.Duration
}

func (s slowSource) Snapshot(ctx context.Context, cfg source.LayerConfig) (*source.Snapshot, error) {
	s.clk.Advance(s.took)
	return s.Local.Snapshot(ctx, cfg)
}

// resetHarness serves the layer endpoint over a memory store whose layers
// each record seededCommit, with a runner that drives the ingest
// orchestrator under the freeze windows and the clock the test names, the
// mark reset the request carries, and the provider the stored source type
// resolves to; a local layer's snapshot advances the clock by took.
func resetHarness(t *testing.T, clk *clock.Frozen, windows []ingest.FreezeWindow, took time.Duration, layers ...store.LayerConfig) (string, *store.Memory) {
	t.Helper()
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	for _, lc := range layers {
		lc.TenantID = "t"
		if err := st.PutLayerConfig(ctx, lc); err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := st.ClaimLayerIngestWithReset(ctx, "t", lc.ID, "seed", seededCommit); err != nil {
			t.Fatal(err)
		}
	}
	runner := func(ctx context.Context, lc store.LayerConfig, _ *server.BreakGlass) (*ingest.Result, error) {
		return ingest.SourceIngestWithOptions(ctx, st, nil, lc, ingest.SourceIngestOptions{
			Clock: clk, FreezeWindows: windows, MarkReset: server.MarkResetFromContext(ctx),
			ProviderFor: func(sourceType string) (source.Provider, error) {
				if sourceType == "local" {
					return slowSource{clk: clk, took: took}, nil
				}
				return source.BuiltinProvider(sourceType, source.Git{})
			},
		})
	}
	ts := httptest.NewServer(server.NewLayerEndpoint(st, "t", server.NewModeTracker()).WithReingestRunner(runner).Handler())
	t.Cleanup(ts.Close)
	return ts.URL, st
}

// postReset posts a reset reingest of id with body and returns the status and
// the error code of the answer.
func postReset(t *testing.T, base, id, body string) (int, string) {
	t.Helper()
	resp, err := http.Post(base+"/v1/layers/reingest?id="+id, "application/json", bytes.NewBufferString(body))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var env struct {
		Code string `json:"code"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&env)
	return resp.StatusCode, env.Code
}

// recordedCommit returns the attested commit the store records for id.
func recordedCommit(t *testing.T, st store.Store, id string) string {
	t.Helper()
	lc, err := st.GetLayerConfig(context.Background(), "t", id)
	if err != nil {
		t.Fatal(err)
	}
	return lc.AttestationRecord.Commit
}

// localLayerDir returns a directory that holds one artifact.
func localLayerDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "team", "pay"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "team", "pay", "ARTIFACT.md"),
		[]byte("---\ntype: agent\nversion: 1.0.0\ndescription: Pay an invoice.\n---\n\nPay.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// Spec: §4.7.11 (Mark reset), §7.3.1 (Errors) — a reset reingest that a
// freeze window blocks applies no reset: one blocked when it starts is
// answered ingest.frozen and leaves the recorded commit, and one whose window
// begins while its snapshot is fetched is decided at its start, so it is not
// answered ingest.frozen after its claim applied the reset.
//
// Matrix: §6.10 (ingest.frozen)
func TestReingest_FreezeBlockedResetAppliesNoReset(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	windows := []ingest.FreezeWindow{{Name: "release", Start: start.Add(30 * time.Minute), End: start.Add(24 * time.Hour), Blocks: []string{"ingest"}}}
	dir := localLayerDir(t)

	clk := clock.NewFrozen(start.Add(time.Hour))
	base, st := resetHarness(t, clk, windows, 0, store.LayerConfig{ID: "frozen", SourceType: "local", LocalPath: dir})
	if status, code := postReset(t, base, "frozen", `{"reset_attestation_mark":true}`); status != http.StatusConflict || code != "ingest.frozen" {
		t.Fatalf("reset reingest inside the window = %d %s, want 409 ingest.frozen", status, code)
	}
	if got := recordedCommit(t, st, "frozen"); got != seededCommit {
		t.Errorf("a frozen reset reingest recorded commit %q, want %q", got, seededCommit)
	}

	clk = clock.NewFrozen(start)
	base, st = resetHarness(t, clk, windows, time.Hour, store.LayerConfig{ID: "slow", SourceType: "local", LocalPath: dir})
	status, code := postReset(t, base, "slow", `{"reset_attestation_mark":true}`)
	if status == http.StatusConflict || code == "ingest.frozen" {
		t.Fatalf("reset reingest whose window began during the snapshot = %d %s after its claim applied the reset", status, code)
	}
	if status != http.StatusOK {
		t.Fatalf("reset reingest that started before the window = %d %s, want 200", status, code)
	}
	if got := recordedCommit(t, st, "slow"); got != "" {
		t.Errorf("a completed reset reingest kept commit %q, want the reset to clear it", got)
	}
}

// Spec: §4.7.11 (Mark reset), §7.3.1 — a reset reingest of a layer whose
// source configuration is invalid, a git layer with no ref, a local layer
// with no path, or a layer of an unknown source type, is answered
// registry.invalid_argument before the claim, so it applies no reset.
//
// Matrix: §6.10 (registry.invalid_argument)
func TestReingest_InvalidSourceConfigAppliesNoReset(t *testing.T) {
	t.Parallel()
	clk := clock.NewFrozen(time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC))
	base, st := resetHarness(t, clk, nil, 0,
		store.LayerConfig{ID: "no-ref", SourceType: "git", Repo: "https://github.com/acme/layer"},
		store.LayerConfig{ID: "no-path", SourceType: "local"},
		store.LayerConfig{ID: "unknown", SourceType: "svn", Repo: "https://svn.acme.com/layer"},
	)
	for id, body := range map[string]string{
		"no-ref":  `{"reset_attestation_mark":true,"to_commit":"` + strings.Repeat("b", 40) + `"}`,
		"no-path": `{"reset_attestation_mark":true}`,
		"unknown": `{"reset_attestation_mark":true}`,
	} {
		if status, code := postReset(t, base, id, body); status != http.StatusBadRequest || code != "registry.invalid_argument" {
			t.Errorf("%s: reset reingest = %d %s, want 400 registry.invalid_argument", id, status, code)
		}
		if got := recordedCommit(t, st, id); got != seededCommit {
			t.Errorf("%s: a refused reset reingest recorded commit %q, want %q", id, got, seededCommit)
		}
	}
}
