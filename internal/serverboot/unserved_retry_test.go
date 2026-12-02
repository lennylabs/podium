package serverboot

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/clock"
	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/lint"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/store"
)

// flakyPass fails the manifest pass until failures run out.
type flakyPass struct {
	store.Store
	mu       sync.Mutex
	failures int
}

func (s *flakyPass) TombstoneUnservedRows(ctx context.Context, rows store.UnservedRows, at time.Time) (store.UnservedCount, error) {
	s.mu.Lock()
	fail := rows == store.UnservedManifestRows && s.failures > 0
	if fail {
		s.failures--
	}
	s.mu.Unlock()
	if fail {
		return store.UnservedCount{}, errors.New("connection reset")
	}
	return s.Store.TombstoneUnservedRows(ctx, rows, at)
}

// retryHarness records a run of the start's retry schedule on a frozen clock
// that each sleep advances, with no jitter.
type retryHarness struct {
	mu     sync.Mutex
	clk    *clock.Frozen
	sleeps []time.Duration
	lines  []string
	done   chan struct{}
	// release holds the background retry's sleeps until the test has read
	// what the start did before it served.
	release chan struct{}
}

func newRetryHarness() *retryHarness {
	release := make(chan struct{})
	close(release)
	return &retryHarness{clk: clock.NewFrozen(time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)), done: make(chan struct{}, 1), release: release}
}

func (h *retryHarness) schedule() unservedRetry {
	r := defaultUnservedRetry
	r.clock = h.clk
	r.jitter = func(d time.Duration) time.Duration { return d }
	r.sleep = func(ctx context.Context, d time.Duration) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if d == r.every {
			<-h.release
		}
		h.mu.Lock()
		h.sleeps = append(h.sleeps, d)
		h.mu.Unlock()
		h.clk.Advance(d)
		return nil
	}
	return r
}

func (h *retryHarness) logf(f string, a ...any) {
	line := fmt.Sprintf(f, a...)
	h.mu.Lock()
	h.lines = append(h.lines, line)
	h.mu.Unlock()
	if strings.HasPrefix(line, "unserved-row pass succeeded after the start") {
		h.done <- struct{}{}
	}
}

// storeWithOrphan is a store holding gone/a live on the absent layer gone,
// the state an earlier release leaves, beside a live layer kept.
func storeWithOrphan(t *testing.T) store.Store {
	t.Helper()
	ctx := context.Background()
	st := newMemoryStoreWithTenant(t)
	if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "default", ID: "kept", SourceType: "local", Organization: true}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "gone", "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "gone", "a", "SKILL.md"), []byte("---\nname: a\nversion: 1.0.0\ndescription: Alice's plan for the quarter.\n---\n\nbody\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ingest.Ingest(ctx, st, ingest.Request{TenantID: "default", LayerID: "gone", Files: os.DirFS(dir), Linter: &lint.Linter{}}); err != nil {
		t.Fatal(err)
	}
	return st
}

// publicLoads reports whether a public caller loads gone/a.
func publicLoads(t *testing.T, st store.Store) bool {
	t.Helper()
	reg, err := core.New(st, "default", nil).WithLayerRows(context.Background(), "default")
	if err != nil {
		t.Fatal(err)
	}
	_, err = reg.LoadArtifact(context.Background(), layer.Identity{IsPublic: true}, "gone/a", core.LoadArtifactOptions{})
	return err == nil
}

// TestUnservedRetry_RecoversBeforeServing is the reviewer's case with a pass
// that fails twice and then succeeds: the start retries after one and then
// two seconds, and when it returns, which is when it serves, a public caller
// no longer loads the row an earlier release left.
//
// Spec: §8.4
func TestUnservedRetry_RecoversBeforeServing(t *testing.T) {
	h := newRetryHarness()
	st := &flakyPass{Store: storeWithOrphan(t), failures: 2}
	h.schedule().run(context.Background(), st, h.logf, &backgroundWriters{})
	got := fmt.Sprintf("sleeps=%v warnings=%d loads=%v", h.sleeps, countPrefix(h.lines, "warning: unserved manifests: connection reset; retrying"), publicLoads(t, st))
	if got != "sleeps=[1s 2s] warnings=2 loads=false" {
		t.Errorf("start retry: %s %q", got, h.lines)
	}
}

// TestUnservedRetry_ServesAfterTheBudgetAndRetriesEveryMinute pins a pass
// that keeps failing: the start backs off 1, 2, 4, 8, 16, then 30 seconds
// until five minutes are spent, logs the error that the rows stay served,
// returns so the start serves, and retries every minute in the background
// until a pass succeeds.
//
// Spec: §8.4
func TestUnservedRetry_ServesAfterTheBudgetAndRetriesEveryMinute(t *testing.T) {
	h := newRetryHarness()
	h.release = make(chan struct{})
	st := &flakyPass{Store: storeWithOrphan(t), failures: 15}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	writers := &backgroundWriters{}
	h.schedule().run(ctx, st, h.logf, writers)
	// Spec: §13.12 — the background retry runs as a background writer.
	if got := writers.still(); !slices.Equal(got, []string{"unserved-row retry"}) {
		t.Errorf("background writers running at serve = %v, want the unserved-row retry", got)
	}
	h.mu.Lock()
	atServe := fmt.Sprintf("sleeps=%v error=%v", h.sleeps, countPrefix(h.lines, "error: unserved manifests: connection reset; rows an earlier release left may stay served") == 1)
	h.mu.Unlock()
	loadsAtServe := publicLoads(t, st)
	close(h.release)
	select {
	case <-h.done:
	case <-time.After(10 * time.Second):
		t.Fatal("the background retry did not succeed")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	got := fmt.Sprintf("%s loads-at-serve=%v background-sleeps=%v loads-after=%v",
		atServe, loadsAtServe, h.sleeps[len(h.sleeps)-2:], publicLoads(t, st))
	want := "sleeps=[1s 2s 4s 8s 16s 30s 30s 30s 30s 30s 30s 30s 30s] error=true loads-at-serve=true background-sleeps=[1m0s 1m0s] loads-after=false"
	if got != want {
		t.Errorf("start retry past the budget:\n got %s\nwant %s\nlog %q", got, want, h.lines)
	}
}

// TestUnservedRetry_StopsWithTheContext pins that a start the process stops
// while it backs off returns without logging the error, and that a background
// retry ends with the context.
//
// Spec: §8.4
func TestUnservedRetry_StopsWithTheContext(t *testing.T) {
	h := newRetryHarness()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	h.schedule().run(ctx, &flakyPass{Store: newMemoryStoreWithTenant(t), failures: 100}, h.logf, &backgroundWriters{})
	r := h.schedule()
	r.retryEvery(ctx, newMemoryStoreWithTenant(t), h.logf)
	if countPrefix(h.lines, "error:") != 0 || len(h.sleeps) != 0 {
		t.Errorf("cancelled start: sleeps=%v log=%q", h.sleeps, h.lines)
	}
}

// TestUnservedRetry_SleepAndJitter pins the default sleep, which returns at
// the deadline or with the context, and the jitter, which stays in (0, d].
//
// Spec: §8.4
func TestUnservedRetry_SleepAndJitter(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := sleepContext(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Errorf("sleep with a cancelled context = %v", err)
	}
	if err := sleepContext(context.Background(), time.Millisecond); err != nil {
		t.Errorf("short sleep = %v", err)
	}
	for range 100 {
		if d := fullJitter(time.Second); d <= 0 || d > time.Second {
			t.Fatalf("jitter = %s, want (0, 1s]", d)
		}
	}
	if fullJitter(0) != 0 {
		t.Errorf("jitter of zero is not zero")
	}
}

func countPrefix(lines []string, prefix string) int {
	n := 0
	for _, l := range lines {
		if strings.HasPrefix(l, prefix) {
			n++
		}
	}
	return n
}
