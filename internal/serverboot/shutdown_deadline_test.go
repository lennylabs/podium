package serverboot

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// Spec: §13.12 — PODIUM_SHUTDOWN_TIMEOUT is a duration of at least 1s,
// 15s when unset, and a value that does not parse or is shorter refuses the
// start with config.invalid naming the variable. `podium config show
// --server` reports the value with its source, and an invalid value as set,
// marked invalid, with the refusal among the setting errors.
func TestShutdownConfigFromEnv(t *testing.T) {
	env := func(v string) func(string) string {
		return func(k string) string {
			if k == shutdownTimeoutEnv {
				return v
			}
			return ""
		}
	}
	shown := func(c shutdownConfig) Setting {
		for _, s := range (&Config{shutdown: c}).Settings() {
			if s.Name == "shutdown.timeout" {
				return s
			}
		}
		t.Fatal("Settings has no shutdown.timeout")
		return Setting{}
	}
	if c := shutdownConfigFromEnv(env("")); c.err != nil || c.deadline() != 15*time.Second ||
		shown(c) != (Setting{Name: "shutdown.timeout", Value: "15s", Source: "default"}) {
		t.Errorf("unset = %+v, shown %+v; want 15s from the default", c, shown(c))
	}
	if c := shutdownConfigFromEnv(env(" 2m ")); c.err != nil || c.deadline() != 2*time.Minute ||
		shown(c) != (Setting{Name: "shutdown.timeout", Value: "2m0s", Source: shutdownTimeoutEnv}) {
		t.Errorf("2m = %+v, shown %+v; want 2m from the variable", c, shown(c))
	}
	for _, bad := range []string{"500ms", "soon", "-5s"} {
		c := shutdownConfigFromEnv(env(bad))
		if c.err == nil || !strings.Contains(c.err.Error(), "config.invalid: PODIUM_SHUTDOWN_TIMEOUT") {
			t.Errorf("%q: err = %v, want config.invalid naming the variable", bad, c.err)
		}
		cfg := &Config{shutdown: c}
		if err := cfg.validate(); err == nil || !strings.Contains(err.Error(), "PODIUM_SHUTDOWN_TIMEOUT") {
			t.Errorf("%q: validate = %v, want the PODIUM_SHUTDOWN_TIMEOUT refusal", bad, err)
		}
		if got := shown(c).Value; got != bad+" (invalid)" {
			t.Errorf("%q: config show value = %q, want %q", bad, got, bad+" (invalid)")
		}
		found := false
		for _, err := range cfg.SettingErrors() {
			found = found || err == c.err
		}
		if !found {
			t.Errorf("%q: SettingErrors does not carry the refusal", bad)
		}
	}
	if (shutdownConfig{}).deadline() != defaultShutdownTimeout {
		t.Error("a zero configuration does not take the default deadline")
	}
}

// Spec: §13.12 (PODIUM_SHUTDOWN_TIMEOUT) — the shutdown waits for the
// background store writers until the deadline at most, so a backend call that
// ignores its context cannot hold it, and it logs the writers still running
// when it stops waiting.
func TestBackgroundWriters_WaitIsBoundedAndNamesTheRunning(t *testing.T) {
	logs := captureLog(t)
	w := &backgroundWriters{timeout: 50 * time.Millisecond}
	release := make(chan struct{})
	defer close(release)
	w.Go("store retention sweep", func() { <-release })
	w.Go("vector layer repair retry", func() { <-release })
	w.Go("vector layer repair retry", func() { <-release })
	w.Go("vector layer repair", func() {})

	start := time.Now()
	if w.wait() {
		t.Fatal("wait reported every writer returned while three were blocked")
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("wait took %s, want about the 50ms deadline", took)
	}
	want := "shutdown: stopped waiting at the PODIUM_SHUTDOWN_TIMEOUT deadline for background store writers still running: store retention sweep, vector layer repair retry (2)"
	if !strings.Contains(logs.String(), want) {
		t.Errorf("log does not name the running writers:\n%s\nwant %q", logs.String(), want)
	}
}

// Spec: §13.12 (PODIUM_SHUTDOWN_TIMEOUT) — the registry logs the stopped wait
// only when a writer is still running. A writer that returns right at the
// deadline has left the running set before the wait group counts it done;
// the wait holds that state here, and reports every writer returned with no
// "still running" line.
func TestBackgroundWriters_NoStoppedLineWhenNothingIsRunning(t *testing.T) {
	logs := captureLog(t)
	w := &backgroundWriters{timeout: 30 * time.Millisecond}
	// Counted in the wait group, absent from the running set: the moment
	// between a writer's done and the group's Done.
	w.wg.Add(1)
	defer w.wg.Done()
	if !w.wait() {
		t.Error("wait reported a writer still running while none was")
	}
	if strings.Contains(logs.String(), "stopped waiting") {
		t.Errorf("logged a stopped wait with nothing running:\n%s", logs.String())
	}
}

// Spec: §13.12 (PODIUM_SHUTDOWN_TIMEOUT) — writers that return before the
// deadline end the wait at once.
func TestBackgroundWriters_WaitReturnsWhenTheWritersDo(t *testing.T) {
	w := &backgroundWriters{timeout: time.Minute}
	release := make(chan struct{})
	w.Go("store retention sweep", func() { <-release })
	close(release)
	start := time.Now()
	if !w.wait() {
		t.Fatal("wait timed out after every writer returned")
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("wait took %s after the writers returned", took)
	}
	if got := w.still(); len(got) != 0 {
		t.Errorf("still running after the writers returned: %v", got)
	}
}

// deadlineRewrite records the deadline of the context the sweep's rewrite
// runs on, and returns when that context ends.
type deadlineRewrite struct {
	mu       sync.Mutex
	deadline time.Time
	ok       bool
}

func (d *deadlineRewrite) RewriteServedVectors(ctx context.Context, _ string, _ store.RemovedRows) []core.ReembedFailure {
	end, ok := ctx.Deadline()
	d.mu.Lock()
	d.deadline, d.ok = end, ok
	d.mu.Unlock()
	<-ctx.Done()
	return nil
}

// Spec: §8.4, §13.12 (PODIUM_SHUTDOWN_TIMEOUT) — the rewrite that runs after
// a shutdown cancelled the sweep ends at the same absolute deadline as the
// shutdown's wait for the sweep, however late it starts, so the store and the
// vector backend do not close under a rewrite still within its time.
func TestStoreRetention_RewriteAfterCancelEndsAtTheWritersDeadline(t *testing.T) {
	writers := &backgroundWriters{timeout: 300 * time.Millisecond}
	rw := &deadlineRewrite{}
	r := storeRetention{vec: vector.NewMemory(8), rewrite: rw, shutdownDeadline: writers.deadline}
	ctx, cancel := context.WithCancel(context.Background())
	writers.Go("store retention sweep", func() {
		<-ctx.Done()
		// The sweep notices the cancellation after its call in flight.
		time.Sleep(100 * time.Millisecond)
		r.rewriteServedVectors(ctx, "t", store.RemovedRows{Versions: []store.ManifestRecord{{ArtifactID: "a", Version: "1"}}})
	})
	cancel()
	writers.wait()
	rw.mu.Lock()
	defer rw.mu.Unlock()
	if !rw.ok || !rw.deadline.Equal(writers.deadline()) {
		t.Errorf("the rewrite's deadline = %v (set %v), want the writers' deadline %v", rw.deadline, rw.ok, writers.deadline())
	}
}

// Spec: §13.12 (PODIUM_SHUTDOWN_TIMEOUT) — a background writer still running
// when the deadline closes the SQLite store and the sqlite-vec backend under
// it gets the closed handle's error from each later call, with no panic and
// no data race, as any call after a shutdown does.
func TestBackgroundWriters_LateCallsAfterTheCloseFailCleanly(t *testing.T) {
	dir := t.TempDir()
	st, err := store.OpenSQLite(filepath.Join(dir, "podium.db"))
	if err != nil {
		t.Fatal(err)
	}
	vec, err := vector.OpenSQLiteVec(vector.SQLiteVecConfig{Path: filepath.Join(dir, "podium.db"), Dimensions: 8})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	unit := make([]float32, 8)
	unit[0] = 1
	writers := &backgroundWriters{timeout: 50 * time.Millisecond}
	stop := make(chan struct{})
	var lateStoreErr, lateVecErr error
	writers.Go("store retention sweep", func() {
		for {
			select {
			case <-stop:
				// Calls made after the close.
				_, lateStoreErr = st.ListTenants(ctx)
				lateVecErr = vec.Put(ctx, "t", "L", "a", "1", unit)
				return
			default:
				// Calls in flight while the close runs; any outcome is
				// accepted as long as it does not panic or race.
				_, _ = st.ListTenants(ctx)
				_ = vec.Put(ctx, "t", "L", "a", "1", unit)
			}
		}
	})
	if writers.wait() {
		t.Fatal("the looping writer returned before the deadline")
	}
	if err := vec.Close(); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	close(stop)
	writers.wg.Wait()
	if lateStoreErr == nil || !strings.Contains(lateStoreErr.Error(), "database is closed") {
		t.Errorf("store call after the close = %v, want the closed database error", lateStoreErr)
	}
	if lateVecErr == nil || !strings.Contains(lateVecErr.Error(), "database is closed") {
		t.Errorf("vector call after the close = %v, want the closed database error", lateVecErr)
	}
}
