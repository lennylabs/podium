package serverboot

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/clock"
	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/store"
)

// Spec: §4.7.8, §13.12 — PODIUM_AUDIT_VOLUME_FLUSH_INTERVAL defaults to 10s,
// takes a duration of at least 1s, and refuses anything else with
// config.invalid naming the variable; `podium config show --server` lists it
// with its source.
func TestAuditVolumeConfigFromEnv(t *testing.T) {
	t.Parallel()
	env := func(v string) func(string) string {
		return func(k string) string {
			if k == "PODIUM_AUDIT_VOLUME_FLUSH_INTERVAL" {
				return v
			}
			return ""
		}
	}
	if c := auditVolumeConfigFromEnv(env("")); c.flushInterval != 10*time.Second || c.setting.err != nil {
		t.Errorf("default = %+v", c)
	}
	if c := auditVolumeConfigFromEnv(env(" 2s ")); c.flushInterval != 2*time.Second || c.setting.err != nil {
		t.Errorf("2s = %+v", c)
	}
	for _, bad := range []string{"500ms", "soon", "-1m"} {
		c := auditVolumeConfigFromEnv(env(bad))
		if c.setting.err == nil || !strings.HasPrefix(c.setting.err.Error(), "config.invalid: PODIUM_AUDIT_VOLUME_FLUSH_INTERVAL") {
			t.Errorf("%q: err = %v, want config.invalid naming the variable", bad, c.setting.err)
		}
		cfg := &Config{auditVolume: c}
		if err := cfg.validate(); err == nil || !strings.Contains(err.Error(), "PODIUM_AUDIT_VOLUME_FLUSH_INTERVAL") {
			t.Errorf("%q: validate = %v, want the refusal", bad, err)
		}
	}
	row := func(c auditVolumeConfig) string {
		for _, s := range (&Config{auditVolume: c}).Settings() {
			if s.Name == "audit_volume.flush_interval" {
				return s.Value + " <" + s.Source + ">"
			}
		}
		return "missing"
	}
	for raw, want := range map[string]string{
		"":      "10s <default>",
		"3s":    "3s <PODIUM_AUDIT_VOLUME_FLUSH_INTERVAL>",
		"500ms": "500ms (invalid) <PODIUM_AUDIT_VOLUME_FLUSH_INTERVAL>",
	} {
		if got := row(auditVolumeConfigFromEnv(env(raw))); got != want {
			t.Errorf("settings row for %q = %s, want %s", raw, got, want)
		}
	}
	if got := row(auditVolumeConfig{}); got != "10s <default>" {
		t.Errorf("settings row of a zero config = %s", got)
	}
}

// Spec: §4.7.8 — two replicas share one store: each replica's own events stay
// under the cap, their flushed sum reaches it, so the reingest gate refuses on
// both replicas and on a restarted one (a fresh meter over the same store).
// Before the counts moved into the store, each replica held its own count and
// a restart reset it, so every reingest here was admitted.
func TestReingestGate_SharedAcrossReplicasAndRestart(t *testing.T) {
	t.Parallel()
	st, err := store.OpenSQLite(filepath.Join(t.TempDir(), "podium.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg := &Config{auditVolumePerDay: 5}
	a, b := newTestMeter(), newTestMeter()
	for i := 0; i < 3; i++ {
		a.Record("default")
		b.Record("default")
	}
	gate := func(m *server.AuditVolumeMeter) error {
		runner := buildReingestRunner(st, nil, cfg, nil, nil, nil, nil, nil, m, false, collocatedVectorIngest{})
		_, err := runner(t.Context(), store.LayerConfig{TenantID: "default", SourceType: "nonsense"}, nil)
		return err
	}
	if err := gate(a); errors.Is(err, ingest.ErrAuditVolumeExceeded) {
		t.Fatalf("replica a alone (3 of 5) refused: %v", err)
	}
	if err := a.Flush(t.Context(), st); err != nil {
		t.Fatal(err)
	}
	if err := b.Flush(t.Context(), st); err != nil {
		t.Fatal(err)
	}
	for name, m := range map[string]*server.AuditVolumeMeter{"a": a, "b": b, "restarted": newTestMeter()} {
		if err := gate(m); !errors.Is(err, ingest.ErrAuditVolumeExceeded) {
			t.Errorf("replica %s: err = %v, want quota.audit_volume_exceeded", name, err)
		}
	}
}

// failingVolumeStore fails every read of the shared audit-volume count.
type failingVolumeStore struct {
	store.Store
	err error
}

func (s failingVolumeStore) AuditVolume(context.Context, string, string) (int64, error) {
	return 0, s.err
}

// Spec: §4.7.8 — a failed read of the shared count refuses the reingest
// before the source is read, with the sentinel the layer endpoint answers as
// 503 registry.unavailable.
func TestReingestGate_StoreReadFailureRefuses(t *testing.T) {
	t.Parallel()
	boom := errors.New("store down")
	st := failingVolumeStore{Store: store.NewMemory(), err: boom}
	runner := buildReingestRunner(st, nil, &Config{auditVolumePerDay: 1}, nil, nil, nil, nil, nil, newTestMeter(), false, collocatedVectorIngest{})
	_, err := runner(t.Context(), store.LayerConfig{TenantID: "default", SourceType: "nonsense"}, nil)
	if !errors.Is(err, boom) || !errors.Is(err, ingest.ErrAuditVolumeUnavailable) || errors.Is(err, ingest.ErrAuditVolumeExceeded) {
		t.Fatalf("err = %v, want ErrAuditVolumeUnavailable wrapping the store error", err)
	}
}

// Spec: §4.7.8, §13.12 — startAuditVolume deletes the counts of the days
// before the previous one at startup, flushes the buffer on its interval, and flushes once more at
// shutdown after the loops stopped.
func TestStartAuditVolume_RetentionAndFlush(t *testing.T) {
	t.Parallel()
	st := store.NewMemory()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for _, d := range []string{"2026-05-30", "2026-05-31", "2026-06-01"} {
		if err := st.AddAuditVolume(ctx, "default", []store.AuditVolumeDay{{Day: d, Events: 1}}); err != nil {
			t.Fatal(err)
		}
	}
	now := clock.NewFrozen(meterDay)
	meter := server.NewAuditVolumeMeter(now)
	writers := &backgroundWriters{}
	final := startAuditVolume(ctx, auditVolumeConfig{flushInterval: 10 * time.Millisecond, retentionEvery: time.Hour}, st, meter, now, writers)
	count := func(day string) int64 {
		n, _ := st.AuditVolume(context.Background(), "default", day)
		return n
	}
	if count("2026-05-30") != 0 || count("2026-05-31") != 1 || count("2026-06-01") != 1 {
		t.Fatalf("after the startup deletion: %d, %d, %d; want 0, 1, 1", count("2026-05-30"), count("2026-05-31"), count("2026-06-01"))
	}
	meter.Record("default")
	waitFor(t, func() bool { return count("2026-06-01") == 2 })
	cancel()
	if !writers.wait() {
		t.Fatalf("the audit-volume loops still ran at the shutdown deadline: %v", writers.still())
	}
	meter.Record("default")
	final()
	if n := count("2026-06-01"); n != 3 {
		t.Errorf("count after the final flush = %d, want 3", n)
	}
}

// failingAddStore fails every audit-volume add and deletion.
type failingAddStore struct{ store.Store }

func (failingAddStore) AddAuditVolume(context.Context, string, []store.AuditVolumeDay) error {
	return errors.New("store down")
}

func (failingAddStore) DeleteAuditVolumeBefore(context.Context, string) (int, error) {
	return 0, errors.New("store down")
}

// Spec: §4.7.8 — a failing store leaves the deletion pass and both flushes to
// log their failure; the periodic flush keeps the events buffered.
func TestStartAuditVolume_StoreFailures(t *testing.T) {
	t.Parallel()
	st := failingAddStore{Store: store.NewMemory()}
	ctx, cancel := context.WithCancel(context.Background())
	meter := newTestMeter()
	meter.Record("default")
	writers := &backgroundWriters{}
	final := startAuditVolume(ctx, auditVolumeConfig{}, st, meter, clock.NewFrozen(meterDay), writers)
	cancel()
	if !writers.wait() {
		t.Fatalf("loops still ran: %v", writers.still())
	}
	final()
	if meterAllows(t, meter, "default", 1) {
		t.Error("a failed final flush dropped the buffered event from the meter")
	}
}

// Spec: §4.7.8 — the events a request emits outside the core emitter (the
// HTTP-boundary events and the ingest events of a reingest) count against the
// event's tenant; an event with no tenant, which an unrouted request records,
// counts against none.
func TestAuditVolumeSink_CountsEventTenant(t *testing.T) {
	t.Parallel()
	mem := audit.NewMemory()
	meter := newTestMeter()
	sink := countAuditVolume(mem, meter)
	emit := ingestAuditEmitter(t.Context(), sink, nil, "alice", "acme")
	emit("artifact.published", "x", nil)
	emit("layer.ingested", "team", nil)
	if err := sink.Append(t.Context(), audit.Event{Type: audit.EventAdminGranted, Tenant: "acme"}); err != nil {
		t.Fatal(err)
	}
	if err := sink.Append(t.Context(), audit.Event{Type: audit.EventAdminGranted}); err != nil {
		t.Fatal(err)
	}
	if !meterAllows(t, meter, "acme", 4) || meterAllows(t, meter, "acme", 3) {
		t.Error("want exactly 3 events counted under acme")
	}
	if got := len(mem.Events()); got != 4 {
		t.Errorf("sink holds %d events, want all 4 appended", got)
	}
	if countAuditVolume(nil, meter) != nil {
		t.Error("a nil sink must stay nil")
	}
}

// Spec: §4.7.8 (Shared daily counts) — a retention pass on a replica whose
// clock already reads day D+1 keeps day D's row, which a replica whose clock
// runs behind still counts as its current day, and deletes the rows before D.
func TestAuditVolumeRetention_KeepsThePreviousDay(t *testing.T) {
	t.Parallel()
	st := store.NewMemory()
	for _, d := range []string{"2026-05-31", "2026-06-01"} {
		if err := st.AddAuditVolume(t.Context(), "default", []store.AuditVolumeDay{{Day: d, Events: 7}}); err != nil {
			t.Fatal(err)
		}
	}
	ahead := clock.NewFrozen(time.Date(2026, 6, 2, 0, 0, 5, 0, time.UTC))
	runAuditVolumeRetention(t.Context(), st, ahead)
	behind := server.NewAuditVolumeMeter(clock.NewFrozen(time.Date(2026, 6, 1, 23, 59, 58, 0, time.UTC)))
	if ok, err := behind.Allow(t.Context(), st, "default", 7); ok || err != nil {
		t.Errorf("a replica still on 06-01 after the pass on 06-02: Allow = %v, %v; want refused", ok, err)
	}
	if n, _ := st.AuditVolume(t.Context(), "default", "2026-05-31"); n != 0 {
		t.Errorf("the row of 05-31 survived the pass on 06-02: %d", n)
	}
}

// hangingVolumeStore's AddAuditVolume blocks until its context ends and counts
// its calls, standing in for a store write that stalls.
type hangingVolumeStore struct {
	store.Store
	calls atomic.Int32
}

func (s *hangingVolumeStore) AddAuditVolume(ctx context.Context, _ string, _ []store.AuditVolumeDay) error {
	s.calls.Add(1)
	<-ctx.Done()
	return ctx.Err()
}

// Spec: §4.7.8, §13.12 — each periodic flush runs under the shorter of the
// flush interval and the flush timeout, so a store write that hangs ends with
// its flush, the next flush runs, the events stay buffered, and the reingest
// gate behind it is not held past its own deadline.
func TestStartAuditVolume_PeriodicFlushIsBounded(t *testing.T) {
	t.Parallel()
	st := &hangingVolumeStore{Store: store.NewMemory()}
	ctx, cancel := context.WithCancel(context.Background())
	meter := newTestMeter()
	meter.Record("default")
	writers := &backgroundWriters{}
	final := startAuditVolume(ctx, auditVolumeConfig{flushInterval: 20 * time.Millisecond, retentionEvery: time.Hour}, st, meter, clock.NewFrozen(meterDay), writers)
	waitFor(t, func() bool { return st.calls.Load() >= 3 })
	gctx, gcancel := context.WithTimeout(context.Background(), time.Second)
	defer gcancel()
	if ok, err := meter.Allow(gctx, store.NewMemory(), "default", 1); ok || err != nil {
		t.Errorf("gate behind the bounded flushes: %v, %v; want the buffered event to refuse a cap of 1", ok, err)
	}
	cancel()
	if !writers.wait() {
		t.Fatalf("loops still ran: %v", writers.still())
	}
	// The final flush is not called: against this store it would wait out its
	// own 10-second deadline, which TestStartAuditVolume_StoreFailures covers.
	_ = final
}
