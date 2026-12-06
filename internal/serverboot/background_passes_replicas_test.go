package serverboot

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// replicaStores opens two handles on one store, as two replicas of one
// deployment hold: one memory store shared by both, two SQLite handles on one
// file, and, when PODIUM_POSTGRES_DSN is set, two Postgres handles on its
// database.
func replicaStores(t *testing.T) map[string][2]store.Store {
	t.Helper()
	out := map[string][2]store.Store{}
	mem := store.NewMemory()
	out["memory"] = [2]store.Store{mem, mem}
	path := filepath.Join(t.TempDir(), "podium.db")
	var lite [2]store.Store
	for i := range lite {
		s, err := store.OpenSQLite(path)
		if err != nil {
			t.Fatalf("OpenSQLite: %v", err)
		}
		t.Cleanup(func() { _ = s.Close() })
		lite[i] = s
	}
	out["sqlite"] = lite
	if dsn := os.Getenv("PODIUM_POSTGRES_DSN"); dsn != "" {
		var pg [2]store.Store
		for i := range pg {
			s, err := store.OpenPostgres(dsn)
			if err != nil {
				t.Fatalf("OpenPostgres: %v", err)
			}
			t.Cleanup(func() { _ = s.Close() })
			pg[i] = s
		}
		out["postgres"] = pg
	}
	return out
}

// renamedPasses runs every claim and flag write under a name of its own run,
// because the claims and flags of a Postgres store live in public and outlast
// the test.
type renamedPasses struct {
	store.BackgroundPasses
	suffix string
}

func (r renamedPasses) ClaimPassRun(ctx context.Context, pass, holder string, now time.Time, iv time.Duration) (bool, error) {
	return r.BackgroundPasses.ClaimPassRun(ctx, pass+r.suffix, holder, now, iv)
}

func (r renamedPasses) SetDeploymentFlag(ctx context.Context, name string, value bool, now time.Time) (bool, error) {
	return r.BackgroundPasses.SetDeploymentFlag(ctx, name+r.suffix, value, now)
}

func runSuffix() string {
	var b [6]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never returns an error
	return "_" + hex.EncodeToString(b[:])
}

// expiredUnregisteredLayer registers and unregisters layer gone in a tenant of
// its own, and returns the tenant.
func expiredUnregisteredLayer(t *testing.T, st store.Store) string {
	t.Helper()
	ctx := context.Background()
	tenant := "t" + runSuffix()
	if err := st.CreateTenant(ctx, store.Tenant{ID: tenant}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: tenant, ID: "gone", SourceType: "local", LocalPath: "/x/gone"}); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteLayerConfig(ctx, tenant, "gone"); err != nil {
		t.Fatal(err)
	}
	return tenant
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
// last claimed run sweeps nothing at its start, and an expired layer whose
// vectors cannot be deleted records one layer.purge_deferred per claimed run
// across the replicas' audit streams. Before the claim every replica swept at
// its start and at each of its ticks, and each recorded its own deferral.
func TestStoreRetention_ReplicasRunOneSweepPerInterval(t *testing.T) {
	for name, pair := range replicaStores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			tenant := expiredUnregisteredLayer(t, pair[0])
			const interval = 10 * time.Second
			base := time.Now().UTC().Add(40 * 24 * time.Hour)
			var cur time.Time
			suffix := runSuffix()
			sinks := []*recordingSink{{}, {}, {}}
			replicas := make([]storeRetention, 3)
			claims := make([]sweepClaim, 3)
			for i := range replicas {
				st := pair[i%2]
				replicas[i] = storeRetention{st: st, vecOpenFailed: true, sink: sinks[i], layerWindow: 30 * 24 * time.Hour,
					now: func() time.Time { return cur }}
				claims[i] = sweepClaim{passes: renamedPasses{st, suffix}, holder: []string{"a", "b", "c"}[i], interval: interval,
					now: func() time.Time { return cur }}
			}
			// Replicas a and b start together, b's attempts 400ms behind a's;
			// replica c starts at 3.2 intervals, 0.2 intervals after a run.
			end := 35 * time.Second
			timeline := append(attemptsOf(0, 0, end, interval), attemptsOf(1, 400*time.Millisecond, end, interval)...)
			timeline = append(timeline, attemptsOf(2, 32*time.Second, end, interval)...)
			sort.SliceStable(timeline, func(i, j int) bool { return timeline[i].at < timeline[j].at })
			var runs []time.Duration
			cFirst := true
			cFirstClaimed := false
			for _, a := range timeline {
				cur = base.Add(a.at)
				won := claims[a.replica].try(ctx)
				if a.replica == 2 && cFirst {
					cFirst, cFirstClaimed = false, won
				}
				if won {
					runs = append(runs, a.at)
					replicas[a.replica].runOnce(ctx)
				}
			}
			deferrals := 0
			for _, s := range sinks {
				for _, e := range s.all() {
					// A shared Postgres database can hold other runs' tenants.
					if e.Type == audit.EventLayerPurgeDeferred && e.Tenant == tenant {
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
		})
	}
}

// claimFails refuses every run claim.
type claimFails struct{ store.BackgroundPasses }

func (claimFails) ClaimPassRun(context.Context, string, string, time.Time, time.Duration) (bool, error) {
	return false, errors.New("store is read-only")
}

// Spec: §13.1.3 — a claim the store cannot write runs no sweep, and a claim
// attempt in a context that has ended reports nothing won.
func TestStoreRetention_ClaimErrorRunsNoSweep(t *testing.T) {
	c := sweepClaim{passes: claimFails{}, holder: "a", interval: time.Minute, now: time.Now}
	if c.try(context.Background()) {
		t.Error("a claim the store refused to write ran a sweep")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if c.try(ctx) {
		t.Error("a claim in an ended context ran a sweep")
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
	for name, pair := range replicaStores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			now := time.Now().UTC()
			st := pair[0]
			tenant := lagFixture(t, st, now)
			suffix := runSuffix()
			events := 0
			worker := func(i int) *vectorDrainWorker {
				return &vectorDrainWorker{outbox: pair[i%2].(store.VectorOutbox), vec: vector.NewMemory(8),
					embedder: downEmbedder{fakeEmbedder{dim: 8}}, interval: time.Second, batch: 50, layers: pair[i%2],
					lagDepth: 1, lag: renamedPasses{pair[i%2], suffix},
					onLagging: func(int, time.Duration) { events++ }}
			}
			a, b := worker(0), worker(1)
			a.runOnce(ctx, now)
			b.runOnce(ctx, now)
			afterEntry := events
			worker(2).runOnce(ctx, now) // a replica that starts while the outbox lags
			afterStart := events
			// An unregister holds the row, which leaves the depth at zero.
			if err := st.DeleteLayerConfig(ctx, tenant, "team"); err != nil {
				t.Fatal(err)
			}
			a.runOnce(ctx, now.Add(24*time.Hour)) // past the failed attempt's backoff
			afterHold := events
			if err := st.RestoreLayerConfig(ctx, tenant, "team"); err != nil {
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

// lagFixture stores one version of layer team, in a tenant of its own, with a
// pending outbox row, and returns the tenant.
func lagFixture(t *testing.T, st store.Store, now time.Time) string {
	t.Helper()
	ctx := context.Background()
	tenant := "t" + runSuffix()
	if err := st.CreateTenant(ctx, store.Tenant{ID: tenant}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: tenant, ID: "team", SourceType: "local", LocalPath: "/x"}); err != nil {
		t.Fatal(err)
	}
	ob := st.(store.VectorOutbox)
	rec := store.ManifestRecord{TenantID: tenant, ArtifactID: "team/a", Version: "1.0.0",
		ContentHash: "sha256:x", Type: "agent", Description: "d", Layer: "team"}
	if err := ob.PutManifestWithVectorPending(ctx, rec, store.VectorPending{TenantID: tenant, ArtifactID: "team/a",
		Version: "1.0.0", Layer: "team", Text: "embed", EnqueuedAt: now, NextRetryAt: now}, ""); err != nil {
		t.Fatal(err)
	}
	return tenant
}

// flagFails refuses every flag write.
type flagFails struct{}

func (flagFails) SetDeploymentFlag(context.Context, string, bool, time.Time) (bool, error) {
	return false, errors.New("store is read-only")
}

// Spec: §13.1.3 — a replica whose write of the lagging state fails records no
// event for that pass.
func TestVectorOutbox_LagStateWriteFailureRecordsNoEvent(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	st := drainFixture(t, now)
	events := 0
	w := &vectorDrainWorker{outbox: st, vec: vector.NewMemory(8), embedder: downEmbedder{fakeEmbedder{dim: 8}},
		interval: time.Second, batch: 50, layers: st, lagDepth: 1, lag: flagFails{},
		onLagging: func(int, time.Duration) { events++ }}
	w.runOnce(ctx, now)
	if events != 0 {
		t.Fatalf("a failed write of the lagging state recorded %d event(s), want 0", events)
	}
}
