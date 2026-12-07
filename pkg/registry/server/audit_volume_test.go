package server

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/clock"
	"github.com/lennylabs/podium/pkg/store"
)

// allow calls m.Allow against st and fails the test on a store error.
func allow(t *testing.T, m *AuditVolumeMeter, st AuditVolumeStore, tenant string, limit int64) bool {
	t.Helper()
	ok, err := m.Allow(t.Context(), st, tenant, limit)
	if err != nil {
		t.Fatalf("Allow(%s, %d): %v", tenant, limit, err)
	}
	return ok
}

// noon is a fixed instant in the middle of a UTC day.
var noon = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

// Spec: §4.7.8 — the gate refuses a tenant once its count for the day reaches
// the limit, before and after the events are flushed, and keeps each tenant's
// budget separate.
func TestAuditVolumeMeter_EnforcesDailyLimit(t *testing.T) {
	t.Parallel()
	st := store.NewMemory()
	m := NewAuditVolumeMeter(clock.NewFrozen(noon))
	for i := 0; i < 3; i++ {
		if !allow(t, m, st, "acme", 3) {
			t.Fatalf("Allow returned false at event %d, want true (under budget)", i)
		}
		m.Record("acme")
	}
	if allow(t, m, st, "acme", 3) {
		t.Error("Allow returned true after the daily budget was spent, before the flush")
	}
	if err := m.Flush(t.Context(), st); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if n, _ := st.AuditVolume(t.Context(), "acme", "2026-06-01"); n != 3 || allow(t, m, st, "acme", 3) {
		t.Errorf("after the flush: stored %d, want 3, and the gate must still refuse", n)
	}
	if !allow(t, m, st, "globex", 3) {
		t.Error("globex was gated by acme's budget")
	}
}

// Spec: §4.7.8 — the gate counts the events another replica flushed, so two
// replicas whose own events stay under the cap are refused once their sum
// reaches it, and a restarted replica (a fresh meter) still refuses.
func TestAuditVolumeMeter_SharedAcrossReplicas(t *testing.T) {
	t.Parallel()
	st := store.NewMemory()
	c := clock.NewFrozen(noon)
	a, b := NewAuditVolumeMeter(c), NewAuditVolumeMeter(c)
	for i := 0; i < 3; i++ {
		a.Record("acme")
		b.Record("acme")
	}
	if !allow(t, a, st, "acme", 5) || !allow(t, b, st, "acme", 5) {
		t.Fatal("each replica alone is under the cap before any flush")
	}
	if err := a.Flush(t.Context(), st); err != nil {
		t.Fatalf("Flush a: %v", err)
	}
	if allow(t, b, st, "acme", 5) {
		t.Error("replica b must count a's flushed events with its own")
	}
	if err := b.Flush(t.Context(), st); err != nil {
		t.Fatalf("Flush b: %v", err)
	}
	restarted := NewAuditVolumeMeter(c)
	if allow(t, restarted, st, "acme", 5) {
		t.Error("a restarted replica refilled the spent budget")
	}
}

// Spec: §4.7.8 — the gate reads the current UTC day's row, so the budget is
// spent again only on the next day, and an event emitted before midnight and
// flushed after it counts toward the earlier day.
func TestAuditVolumeMeter_DayAttribution(t *testing.T) {
	t.Parallel()
	st := store.NewMemory()
	c := clock.NewFrozen(time.Date(2026, 6, 1, 23, 59, 0, 0, time.UTC))
	m := NewAuditVolumeMeter(c)
	m.Record("acme")
	m.Record("acme")
	if allow(t, m, st, "acme", 2) {
		t.Fatal("budget not spent on day one")
	}
	c.Set(time.Date(2026, 6, 2, 0, 1, 0, 0, time.UTC))
	if !allow(t, m, st, "acme", 2) {
		t.Error("the budget did not reset at the UTC day boundary")
	}
	if err := m.Flush(t.Context(), st); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	d1, _ := st.AuditVolume(t.Context(), "acme", "2026-06-01")
	d2, _ := st.AuditVolume(t.Context(), "acme", "2026-06-02")
	if d1 != 2 || d2 != 0 {
		t.Errorf("stored counts = %d on 06-01 and %d on 06-02, want 2 and 0", d1, d2)
	}
}

// flakyStore fails AddAuditVolume for the tenants in fail and AuditVolume when
// readErr is set, standing in for a store fault.
type flakyStore struct {
	*store.Memory
	fail    map[string]bool
	readErr error
}

func (s *flakyStore) AddAuditVolume(ctx context.Context, tenant string, days []store.AuditVolumeDay) error {
	if s.fail[tenant] {
		return errors.New("store down")
	}
	return s.Memory.AddAuditVolume(ctx, tenant, days)
}

func (s *flakyStore) AuditVolume(ctx context.Context, tenant, day string) (int64, error) {
	if s.readErr != nil {
		return 0, s.readErr
	}
	return s.Memory.AuditVolume(ctx, tenant, day)
}

// Spec: §4.7.8 — a failed flush keeps the failing tenant's events for the next
// flush and stores the other tenants', and the gate keeps counting the kept
// events in between.
func TestAuditVolumeMeter_FailedFlushKeepsEvents(t *testing.T) {
	t.Parallel()
	st := &flakyStore{Memory: store.NewMemory(), fail: map[string]bool{"acme": true}}
	m := NewAuditVolumeMeter(clock.NewFrozen(noon))
	m.Record("acme")
	m.Record("acme")
	m.Record("globex")
	if err := m.Flush(t.Context(), st); err == nil {
		t.Fatal("Flush returned no error for a failing tenant")
	}
	if allow(t, m, st, "acme", 2) {
		t.Error("the gate lost the events of a failed flush")
	}
	st.fail = nil
	if err := m.Flush(t.Context(), st); err != nil {
		t.Fatalf("second Flush: %v", err)
	}
	acme, _ := st.AuditVolume(t.Context(), "acme", "2026-06-01")
	globex, _ := st.AuditVolume(t.Context(), "globex", "2026-06-01")
	if acme != 2 || globex != 1 {
		t.Errorf("stored acme=%d globex=%d, want 2 and 1 (no event lost or added twice)", acme, globex)
	}
}

// Spec: §4.7.8 — a store read that fails at the gate returns the error, and an
// unenforced limit reads no store.
func TestAuditVolumeMeter_ReadErrorAndUnenforced(t *testing.T) {
	t.Parallel()
	boom := errors.New("read failed")
	st := &flakyStore{Memory: store.NewMemory(), readErr: boom}
	m := NewAuditVolumeMeter(clock.NewFrozen(noon))
	if ok, err := m.Allow(t.Context(), st, "acme", 1); ok || !errors.Is(err, boom) {
		t.Errorf("Allow on a failing read = %v, %v; want false and the store error", ok, err)
	}
	for _, limit := range []int64{0, -1} {
		if ok, err := m.Allow(t.Context(), st, "acme", limit); !ok || err != nil {
			t.Errorf("Allow(limit %d) = %v, %v; want true without a store read", limit, ok, err)
		}
	}
}

// Spec: §4.7.8 — a nil meter records nothing, flushes nothing, and allows
// every write; an event with no tenant counts against none.
func TestAuditVolumeMeter_NilAndNoTenant(t *testing.T) {
	t.Parallel()
	var nilMeter *AuditVolumeMeter
	nilMeter.Record("acme")
	if ok, err := nilMeter.Allow(t.Context(), nil, "acme", 1); !ok || err != nil {
		t.Errorf("nil meter Allow = %v, %v; want true", ok, err)
	}
	if err := nilMeter.Flush(t.Context(), nil); err != nil {
		t.Errorf("nil meter Flush: %v", err)
	}
	st := store.NewMemory()
	m := NewAuditVolumeMeter(clock.NewFrozen(noon))
	m.Record("")
	if err := m.Flush(t.Context(), st); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if n, _ := st.AuditVolume(t.Context(), "", "2026-06-01"); n != 0 {
		t.Errorf("an event with no tenant was stored: %d", n)
	}
}

// Spec: §4.7.8 — Record, Flush, and Allow run concurrently without losing or
// doubling an event (run under -race).
func TestAuditVolumeMeter_ConcurrentRecordFlushAllow(t *testing.T) {
	t.Parallel()
	st := store.NewMemory()
	m := NewAuditVolumeMeter(clock.NewFrozen(noon))
	const writers, each = 8, 200
	var wg sync.WaitGroup
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < each; j++ {
				m.Record("acme")
			}
		}()
	}
	done := make(chan struct{})
	var bg sync.WaitGroup
	bg.Add(1)
	go func() {
		defer bg.Done()
		for {
			select {
			case <-done:
				return
			default:
				_ = m.Flush(context.Background(), st)
				_, _ = m.Allow(context.Background(), st, "acme", 1<<40)
			}
		}
	}()
	wg.Wait()
	close(done)
	bg.Wait()
	if err := m.Flush(t.Context(), st); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if n, _ := st.AuditVolume(t.Context(), "acme", "2026-06-01"); n != writers*each {
		t.Errorf("stored %d events, want %d", n, writers*each)
	}
}

// blockingStore's AddAuditVolume signals entered, then blocks until release
// is closed or its context ends, standing in for a store write that stalls.
type blockingStore struct {
	*store.Memory
	entered chan struct{}
	release chan struct{}
}

func newBlockingStore() *blockingStore {
	return &blockingStore{Memory: store.NewMemory(), entered: make(chan struct{}, 1), release: make(chan struct{})}
}

func (s *blockingStore) AddAuditVolume(ctx context.Context, tenant string, days []store.AuditVolumeDay) error {
	select {
	case s.entered <- struct{}{}:
	default:
	}
	select {
	case <-s.release:
		return s.Memory.AddAuditVolume(ctx, tenant, days)
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Spec: §4.7.8 (The gate) — the gate counts the events of a flush still in
// progress: with the tenant's 3 events taken out of the buffer by a flush
// whose store write has not committed, a gate at a cap of 3 refuses rather
// than reading a stored count and a buffer that both miss them.
func TestAuditVolumeMeter_GateCountsFlushInProgress(t *testing.T) {
	t.Parallel()
	st := newBlockingStore()
	m := NewAuditVolumeMeter(clock.NewFrozen(noon))
	for i := 0; i < 3; i++ {
		m.Record("acme")
	}
	flushed := make(chan error, 1)
	go func() { flushed <- m.Flush(context.Background(), st) }()
	<-st.entered
	allowed := make(chan bool, 1)
	go func() {
		ok, err := m.Allow(context.Background(), st, "acme", 3)
		if err != nil {
			t.Errorf("Allow: %v", err)
		}
		allowed <- ok
	}()
	time.Sleep(50 * time.Millisecond)
	close(st.release)
	if err := <-flushed; err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if <-allowed {
		t.Error("the gate admitted a write at the cap while a flush held the tenant's 3 events")
	}
}

// Spec: §4.7.8 — a gate waiting behind a flush whose store write hangs gives up
// when its request context ends, and returns the context's error, which the
// reingest runner answers as 503 registry.unavailable; the hung flush returns
// once its own context ends.
func TestAuditVolumeMeter_GateHonorsContextBehindHungFlush(t *testing.T) {
	t.Parallel()
	st := newBlockingStore()
	m := NewAuditVolumeMeter(clock.NewFrozen(noon))
	m.Record("acme")
	flushCtx, cancelFlush := context.WithCancel(context.Background())
	flushed := make(chan error, 1)
	go func() { flushed <- m.Flush(flushCtx, st) }()
	<-st.entered
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	ok, err := m.Allow(ctx, st, "acme", 5)
	if ok || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Allow behind a hung flush = %v, %v; want false and the deadline error", ok, err)
	}
	if took := time.Since(start); took > time.Second {
		t.Errorf("Allow returned %v after its 100ms deadline", took)
	}
	waitCtx, cancelWait := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancelWait()
	if err := m.Flush(waitCtx, st); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a second Flush behind the hung one = %v, want the deadline error", err)
	}
	cancelFlush()
	if err := <-flushed; err == nil {
		t.Error("the hung flush returned no error after its context ended")
	}
	if !meterHas(t, m, "acme", 1) {
		t.Error("the hung flush lost its event")
	}
}

// meterHas reports whether m holds exactly n unstored events of tenant today.
func meterHas(t *testing.T, m *AuditVolumeMeter, tenant string, n int64) bool {
	t.Helper()
	empty := store.NewMemory()
	return allow(t, m, empty, tenant, n+1) && !allow(t, m, empty, tenant, n)
}
