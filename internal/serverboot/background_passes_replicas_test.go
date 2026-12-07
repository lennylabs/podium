package serverboot

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/testpg"
	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// replicaPair is two handles on one store, as two replicas of one deployment
// hold, and the raw database the test reads the claim row from, nil for the
// memory store.
type replicaPair struct {
	stores [2]store.Store
	db     *sql.DB
	table  string
}

// replicaStores returns one memory store shared by both replicas, two SQLite
// handles on one file, and, when PODIUM_POSTGRES_DSN is set, two Postgres
// handles on a database of the test's own, which it drops at the end. A
// dedicated database keeps the fixtures out of the shared one, where another
// package's tests would read them, and keeps the sweep, whose clock runs 40
// days ahead, away from other packages' rows. The cases receive fresh handles
// on each call.
func replicaStores(t *testing.T) map[string]func(t *testing.T) replicaPair {
	return map[string]func(t *testing.T) replicaPair{
		"memory": func(*testing.T) replicaPair {
			mem := store.NewMemory()
			return replicaPair{stores: [2]store.Store{mem, mem}}
		},
		"sqlite": func(t *testing.T) replicaPair {
			path := filepath.Join(t.TempDir(), "podium.db")
			var p replicaPair
			for i := range p.stores {
				s, err := store.OpenSQLite(path)
				if err != nil {
					t.Fatalf("OpenSQLite: %v", err)
				}
				t.Cleanup(func() { _ = s.Close() })
				p.stores[i] = s
			}
			p.db, p.table = openRaw(t, "sqlite3", path), "background_passes"
			return p
		},
		"postgres": func(t *testing.T) replicaPair {
			dsn := testpg.Database(t)
			var p replicaPair
			for i := range p.stores {
				s, err := store.OpenPostgres(dsn)
				if err != nil {
					t.Fatalf("OpenPostgres: %v", err)
				}
				t.Cleanup(func() { _ = s.Close() })
				p.stores[i] = s
			}
			p.db, p.table = openRaw(t, "postgres", dsn), "public.background_passes"
			return p
		},
	}
}

// openRaw opens a raw database handle the test closes at its end.
func openRaw(t *testing.T, driver, dsn string) *sql.DB {
	t.Helper()
	db, err := sql.Open(driver, dsn)
	if err != nil {
		t.Fatalf("open %s: %v", driver, err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// storedHolder reads the holder of the pass's claim row.
func (p replicaPair) storedHolder(t *testing.T, pass string) string {
	t.Helper()
	q := `SELECT holder FROM ` + p.table + ` WHERE pass = $1`
	if p.table == "background_passes" {
		q = `SELECT holder FROM background_passes WHERE pass = ?`
	}
	var holder string
	if err := p.db.QueryRow(q, pass).Scan(&holder); err != nil {
		t.Fatalf("read the claim row: %v", err)
	}
	return holder
}

// expiredUnregisteredLayer registers and unregisters layer gone in tenant t.
func expiredUnregisteredLayer(t *testing.T, st store.Store) {
	t.Helper()
	ctx := context.Background()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "gone", SourceType: "local", LocalPath: "/x/gone"}); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteLayerConfig(ctx, "t", "gone"); err != nil {
		t.Fatal(err)
	}
}

// replicaAttempt is one claim attempt of one replica on the shared timeline.
type replicaAttempt struct {
	at      time.Duration
	replica int
}

// attemptsOf returns the claim attempts of a replica that starts at start and
// stops at end: one at its start and one every tenth of interval after.
func attemptsOf(replica int, start, end, interval time.Duration) []replicaAttempt {
	var out []replicaAttempt
	for at := start; at <= end; at += claimAttemptEvery(interval) {
		out = append(out, replicaAttempt{at: at, replica: replica})
	}
	return out
}

// Spec: §13.1.3, §8.4 — replicas that share a store run one store retention
// sweep per interval between them: each attempts the run claim at its start
// and every tenth of the interval, a sweep starts one interval to 1.1
// intervals after the last, a replica that starts within one interval of the
// last claimed run sweeps nothing at its start, the claim row names the
// replica that claimed the last run, and an expired layer whose vectors
// cannot be deleted records one layer.purge_deferred per claimed run across
// the replicas' audit streams. Before the claim every replica swept at its
// start and at each of its ticks, and each recorded its own deferral.
func TestStoreRetention_ReplicasRunOneSweepPerInterval(t *testing.T) {
	for name, open := range replicaStores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			pair := open(t)
			expiredUnregisteredLayer(t, pair.stores[0])
			const interval = 10 * time.Second
			base := time.Now().UTC().Add(40 * 24 * time.Hour)
			var cur time.Time
			holders := []string{"replica-a", "replica-b", "replica-c"}
			sinks := []*recordingSink{{}, {}, {}}
			replicas := make([]storeRetention, 3)
			claims := make([]sweepClaim, 3)
			for i := range replicas {
				st := pair.stores[i%2]
				replicas[i] = storeRetention{st: st, vecOpenFailed: true, sink: sinks[i], layerWindow: 30 * 24 * time.Hour,
					now: func() time.Time { return cur }}
				claims[i] = sweepClaim{passes: storeClockAt{st, func() time.Time { return cur }}, holder: holders[i], interval: interval}
			}
			// Replicas a and b start together, b's attempts 400ms behind a's;
			// replica c starts at 3.2 intervals, 0.2 intervals after a run.
			end := 35 * time.Second
			timeline := append(attemptsOf(0, 0, end, interval), attemptsOf(1, 400*time.Millisecond, end, interval)...)
			timeline = append(timeline, attemptsOf(2, 32*time.Second, end, interval)...)
			sort.SliceStable(timeline, func(i, j int) bool { return timeline[i].at < timeline[j].at })
			var runs []time.Duration
			lastHolder := ""
			cFirst, cFirstClaimed := true, false
			for _, a := range timeline {
				cur = base.Add(a.at)
				won := claims[a.replica].try(ctx)
				if a.replica == 2 && cFirst {
					cFirst, cFirstClaimed = false, won
				}
				if won {
					runs = append(runs, a.at)
					lastHolder = holders[a.replica]
					replicas[a.replica].runOnce(ctx)
				}
			}
			deferrals := 0
			for _, s := range sinks {
				for _, e := range s.all() {
					if e.Type == audit.EventLayerPurgeDeferred {
						deferrals++
					}
				}
			}
			gapsOK := true
			for i := 1; i < len(runs); i++ {
				gap := runs[i] - runs[i-1]
				gapsOK = gapsOK && gap >= interval && gap <= interval+interval/10
			}
			if len(runs) != 4 || deferrals != len(runs) || !gapsOK || cFirstClaimed {
				t.Fatalf("runs at %v, %d layer.purge_deferred, gaps within one to 1.1 intervals %v, late replica swept at its start %v; want 4 runs, one deferral each, gaps within bounds, and no sweep at the late start",
					runs, deferrals, gapsOK, cFirstClaimed)
			}
			if pair.db != nil {
				if got := pair.storedHolder(t, store.PassStoreRetention); got != lastHolder {
					t.Fatalf("background_passes holder = %q, want %q, the replica that claimed the last run", got, lastHolder)
				}
			}
		})
	}
}

// Spec: §13.1.3, §8.4 — an expired layer whose vectors can be deleted is
// purged by one claimed run, and the other replica's next run finds nothing
// of it to purge and defers nothing.
func TestStoreRetention_ReplicasPurgeExpiredLayerOnce(t *testing.T) {
	for name, open := range replicaStores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			pair := open(t)
			expiredUnregisteredLayer(t, pair.stores[0])
			const interval = 10 * time.Second
			cur := time.Now().UTC().Add(40 * 24 * time.Hour)
			sink := &recordingSink{}
			purged := []int{}
			for i := range 2 {
				st := pair.stores[i]
				r := storeRetention{st: st, vec: vector.NewMemory(8), sink: sink, layerWindow: 30 * 24 * time.Hour,
					now: func() time.Time { return cur }}
				c := sweepClaim{passes: storeClockAt{st, func() time.Time { return cur }}, holder: []string{"a", "b"}[i], interval: interval}
				if !c.try(ctx) {
					t.Fatalf("replica %d: claim refused one interval after the last run", i)
				}
				r.runOnce(ctx)
				left, err := st.ListDeletedLayerConfigs(ctx, "t")
				if err != nil {
					t.Fatal(err)
				}
				purged = append(purged, len(left))
				cur = cur.Add(interval)
			}
			if purged[0] != 0 || purged[1] != 0 || len(sink.all()) != 0 {
				t.Fatalf("unregistered layers left after each run %v, events %d; want the first run to purge the layer and no deferral", purged, len(sink.all()))
			}
		})
	}
}

// storeClockAt is a store whose clock reads now, standing for the store's
// clock in a test that runs on a simulated timeline.
type storeClockAt struct {
	store.BackgroundPasses
	now func() time.Time
}

func (s storeClockAt) ClockNow(context.Context) (time.Time, error) { return s.now(), nil }

// claimFails refuses every run claim, and every read of its clock when
// clockErr is set.
type claimFails struct {
	store.BackgroundPasses
	clockErr bool
}

func (c claimFails) ClockNow(context.Context) (time.Time, error) {
	if c.clockErr {
		return time.Time{}, errors.New("store is unreachable")
	}
	return time.Now(), nil
}

func (claimFails) ClaimPassRun(context.Context, string, string, time.Time, time.Duration) (bool, error) {
	return false, errors.New("store is read-only")
}

// Spec: §13.1.3 — a claim the store cannot write, or whose time the store's
// clock cannot give, runs no sweep, and a claim attempt in a context that has
// ended reports nothing won.
func TestStoreRetention_ClaimErrorRunsNoSweep(t *testing.T) {
	c := sweepClaim{passes: claimFails{}, holder: "a", interval: time.Minute}
	if c.try(context.Background()) {
		t.Error("a claim the store refused to write ran a sweep")
	}
	if (sweepClaim{passes: claimFails{clockErr: true}, holder: "a", interval: time.Minute}).try(context.Background()) {
		t.Error("a claim whose store clock could not be read ran a sweep")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if c.try(ctx) {
		t.Error("a claim in an ended context ran a sweep")
	}
}

// Spec: §13.1.3 — the claim takes its time from the store's clock, so two
// replicas whose own clocks differ by two intervals still start at most one
// sweep per interval between them. With the claim on the replicas' clocks,
// each saw the other's start as more than one interval ahead or behind, and
// both swept at every attempt: about 20 sweeps in 2.5 intervals.
func TestStoreRetention_SkewedReplicaClocksShareOneSweepPerInterval(t *testing.T) {
	for name, open := range replicaStores(t) {
		t.Run(name, func(t *testing.T) {
			pair := open(t)
			expiredUnregisteredLayer(t, pair.stores[0])
			var deferred atomic.Int32
			ctx, cancel := context.WithCancel(context.Background())
			writers := &backgroundWriters{timeout: 5 * time.Second}
			cfg := &Config{storeRetentionInterval: 1, layerRecoveryDays: 30}
			for i, skew := range []time.Duration{0, 2 * time.Second} {
				local := func() time.Time { return time.Now().UTC().Add(40*24*time.Hour + skew) }
				startStoreRetentionScheduler(ctx, cfg, storeRetention{st: pair.stores[i], vecOpenFailed: true, now: local,
					onDeferred: func() { deferred.Add(1) }}, []string{"a", "b"}[i], writers)
			}
			time.Sleep(2500 * time.Millisecond)
			cancel()
			writers.wait()
			if n := deferred.Load(); n < 1 || n > 3 {
				t.Fatalf("sweeps in 2.5 intervals with replica clocks two intervals apart = %d, want 1 to 3", n)
			}
		})
	}
}

// Spec: §13.1.3, §8.4 — the scheduler of each replica claims before it sweeps,
// so two replicas started together on one store sweep at most once per
// interval between them. Before the claim each replica swept at its start
// and at each tick.
func TestStoreRetention_SchedulersShareOneSweepPerInterval(t *testing.T) {
	st := store.NewMemory()
	expiredUnregisteredLayer(t, st)
	var deferred atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	writers := &backgroundWriters{timeout: 5 * time.Second}
	cfg := &Config{storeRetentionInterval: 1, layerRecoveryDays: 30}
	future := func() time.Time { return time.Now().UTC().Add(40 * 24 * time.Hour) }
	for _, holder := range []string{"a", "b"} {
		startStoreRetentionScheduler(ctx, cfg, storeRetention{st: st, vecOpenFailed: true, now: future,
			onDeferred: func() { deferred.Add(1) }}, holder, writers)
	}
	time.Sleep(2500 * time.Millisecond)
	cancel()
	writers.wait()
	// Claims start at least one interval apart, so 2.5 intervals hold at most
	// three runs; the two schedulers without the claim run up to six.
	if n := deferred.Load(); n < 1 || n > 3 {
		t.Fatalf("deferrals in 2.5 intervals = %d, want 1 to 3", n)
	}
}

// Spec: §13.1.3, §4.7 — drain workers on replicas that share a store record one
// vector.outbox_lagging per entry of the outbox into the lagging state: the
// first entry records one event across the replicas, a replica that starts
// while the outbox lags records none, the state returns to not lagging with
// no event when a pass finds both thresholds unmet, and the next entry
// records one more. Before the fix each worker kept the state in its own
// memory and recorded its own event.
func TestVectorOutbox_ReplicasRecordOneLagEventPerEntry(t *testing.T) {
	for name, open := range replicaStores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			now := time.Now().UTC()
			pair := open(t)
			st := pair.stores[0]
			lagFixture(t, st, now)
			events := 0
			worker := func(i int) *vectorDrainWorker {
				s := pair.stores[i%2]
				return &vectorDrainWorker{outbox: s.(store.VectorOutbox), vec: vector.NewMemory(8),
					embedder: downEmbedder{fakeEmbedder{dim: 8}}, interval: time.Second, batch: 50, layers: s,
					lagDepth: 1, lag: s, onLagging: func(int, time.Duration) { events++ }}
			}
			a, b := worker(0), worker(1)
			a.runOnce(ctx, now)
			b.runOnce(ctx, now)
			afterEntry := events
			worker(2).runOnce(ctx, now) // a replica that starts while the outbox lags
			afterStart := events
			// An unregister holds the row, which leaves the depth at zero.
			if err := st.DeleteLayerConfig(ctx, "t", "team"); err != nil {
				t.Fatal(err)
			}
			a.runOnce(ctx, now.Add(24*time.Hour)) // past the failed attempt's backoff
			afterHold := events
			if err := st.RestoreLayerConfig(ctx, "t", "team"); err != nil {
				t.Fatal(err)
			}
			later := now.Add(72 * time.Hour) // past the held row's backoff
			b.runOnce(ctx, later)
			a.runOnce(ctx, later)
			if afterEntry != 1 || afterStart != 1 || afterHold != 1 || events != 2 {
				t.Fatalf("lagging events after the entry %d, after a start %d, after the hold %d, after the second entry %d; want 1, 1, 1, 2",
					afterEntry, afterStart, afterHold, events)
			}
		})
	}
}

// lagFixture stores one version of layer team, in tenant t, with a pending
// outbox row.
func lagFixture(t *testing.T, st store.Store, now time.Time) {
	t.Helper()
	ctx := context.Background()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "team", SourceType: "local", LocalPath: "/x"}); err != nil {
		t.Fatal(err)
	}
	ob := st.(store.VectorOutbox)
	rec := store.ManifestRecord{TenantID: "t", ArtifactID: "team/a", Version: "1.0.0",
		ContentHash: "sha256:x", Type: "agent", Description: "d", Layer: "team"}
	if err := ob.PutManifestWithVectorPending(ctx, rec, store.VectorPending{TenantID: "t", ArtifactID: "team/a",
		Version: "1.0.0", Layer: "team", Text: "embed", EnqueuedAt: now, NextRetryAt: now}, ""); err != nil {
		t.Fatal(err)
	}
}

// lagState is a lagging state whose read and write can fail and that counts
// its writes.
type lagState struct {
	value             bool
	readErr, writeErr error
	writes            int
}

func (l *lagState) DeploymentFlag(context.Context, string) (bool, error) { return l.value, l.readErr }

func (l *lagState) SetDeploymentFlag(_ context.Context, _ string, v bool, _ time.Time) (bool, error) {
	l.writes++
	if l.writeErr != nil {
		return false, l.writeErr
	}
	changed := l.value != v
	l.value = v
	return changed, nil
}

// Spec: §13.1.3 — a replica writes the lagging state only when the state it
// computed differs from the state it read; a replica whose read or write of
// the state fails records no event for that pass, and a store that keeps
// failing, such as a read-only one, logs the failure once until a pass
// records the state again.
func TestVectorOutbox_LagStateWrittenOnlyOnChange(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	st := drainFixture(t, now)
	logs := captureLog(t)
	state := &lagState{}
	events := 0
	w := &vectorDrainWorker{outbox: st, vec: vector.NewMemory(8), embedder: downEmbedder{fakeEmbedder{dim: 8}},
		interval: time.Second, batch: 50, layers: st, lagDepth: 1, lag: state,
		onLagging: func(int, time.Duration) { events++ }}
	w.runOnce(ctx, now)
	w.runOnce(ctx, now)
	unchangedWrites := state.writes
	state.value, state.writeErr = false, errors.New("store is read-only")
	for range 3 {
		w.runOnce(ctx, now)
	}
	state.writeErr, state.readErr = nil, errors.New("store is unreachable")
	w.runOnce(ctx, now)
	failLogs := strings.Count(logs.String(), "record the lagging state")
	state.readErr = nil
	w.runOnce(ctx, now)
	if unchangedWrites != 1 || events != 2 || failLogs != 1 || !strings.Contains(logs.String(), "recorded again") {
		t.Fatalf("writes while unchanged %d, events %d, failure log lines %d, log:\n%s\nwant 1 write, 2 events (one per change that applied), and one failure line before the recovery line",
			unchangedWrites, events, failLogs, logs.String())
	}
}

// Spec: §13.1.3, §13.12 — PODIUM_REPLICA_NAME names the replica in its
// claims: surrounding white space is removed, an empty value counts as
// unset, and a value longer than 128 bytes or holding a control character
// refuses the start with config.invalid naming the variable, as does a value
// that is not valid UTF-8 or holds a Unicode format character.
func TestReplicaName_FromEnv(t *testing.T) {
	env := func(v string) func(string) string {
		return func(k string) string {
			if k == replicaNameEnv {
				return v
			}
			return ""
		}
	}
	set := replicaNameFromEnv(env("  replica-1  "))
	unset := replicaNameFromEnv(env("   "))
	if set.err != nil || set.resolve() != "replica-1" || set.display() != "replica-1" || set.source != replicaNameEnv {
		t.Errorf("set: %+v, resolve %q, display %q; want replica-1 from %s", set, set.resolve(), set.display(), replicaNameEnv)
	}
	host, _ := os.Hostname()
	if unset.err != nil || unset.source != "default" || !strings.Contains(unset.resolve(), "/") ||
		(host != "" && !strings.HasPrefix(unset.resolve(), host+"/")) || unset.display() != "(host name and a generated identifier)" {
		t.Errorf("unset: %+v, resolve %q, display %q; want the host name and a generated identifier", unset, unset.resolve(), unset.display())
	}
	if got := newReplicaID(func() (string, error) { return "", errors.New("no host name") }); !strings.HasPrefix(got, "unknown/") {
		t.Errorf("a host name the system cannot report gave %q, want unknown/<id>", got)
	}
	if a, b := unset.resolve(), unset.resolve(); a == b {
		t.Errorf("two default names are equal (%q); want a generated identifier per call", a)
	}
	for _, bad := range []string{strings.Repeat("r", 129), "replica\x00a", "replica\ta", "replica-\xff", "replica-\u202Ea", "replica\u200Ba"} {
		c := replicaNameFromEnv(env(bad))
		if c.err == nil || !strings.Contains(c.err.Error(), "config.invalid") || !strings.Contains(c.err.Error(), replicaNameEnv) || c.display() != "(invalid)" {
			t.Errorf("value %q: %+v; want config.invalid naming %s and an invalid display", bad, c, replicaNameEnv)
		}
		cfg := &Config{replicaName: c}
		if err := cfg.validate(); err == nil || !strings.Contains(err.Error(), replicaNameEnv) {
			t.Errorf("value %q: validate = %v, want the replica name refusal", bad, err)
		}
		found := false
		for _, err := range cfg.SettingErrors() {
			found = found || err == c.err
		}
		if !found {
			t.Errorf("value %q: SettingErrors does not carry the refusal", bad)
		}
	}
	for _, good := range []string{strings.Repeat("r", 128), "réplica-ä"} {
		if c := replicaNameFromEnv(env(good)); c.err != nil {
			t.Errorf("name %q was refused: %v", good, c.err)
		}
	}
}
