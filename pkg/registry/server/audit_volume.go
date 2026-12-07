package server

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"

	"github.com/lennylabs/podium/internal/clock"
	"github.com/lennylabs/podium/pkg/store"
)

// AuditVolumeStore is the part of the metadata store the audit-volume meter
// reads and writes: the shared §4.7.8 daily counts.
type AuditVolumeStore interface {
	AddAuditVolume(ctx context.Context, tenantID string, days []store.AuditVolumeDay) error
	AuditVolume(ctx context.Context, tenantID, day string) (int64, error)
}

// AuditVolumeMeter enforces the §4.7.8 per-tenant audit-volume quota against
// the daily counts the metadata store shares across replicas. The audit
// emitters call Record for every event they emit, keyed on the emitting
// request's tenant; Record buffers the event in memory under the UTC day of
// emission, and Flush adds the buffer to the stored counts. An auditable write
// resolves the tenant's limit (EffectiveLimits) and calls Allow, which reads
// the tenant's stored count for the current UTC day and adds the events this
// replica has not stored yet.
//
// Events count whether or not a limit applies, so a tenant whose limit is
// raised from zero is gated on the events it already emitted that day. An
// event with no tenant counts against none and is not buffered.
//
// flushSem is a one-slot semaphore that serializes Flush, and Allow holds it
// too, so no flush is between taking a batch out of pending and either
// committing it or putting it back while Allow reads the stored count and the
// buffer: every event is then in exactly one of the two. It is a channel
// rather than a mutex so that a caller waiting behind a flush whose store
// write hangs gives up when its own context ends. mu guards pending; Record
// takes only mu, so emitters never wait for the store. Lock order is
// flushSem, then mu.
type AuditVolumeMeter struct {
	clk      clock.Clock
	flushSem chan struct{}
	mu       sync.Mutex
	// pending maps a tenant to its unstored events per UTC day.
	pending map[string]map[string]int64
}

// NewAuditVolumeMeter returns a meter that dates events by c.
func NewAuditVolumeMeter(c clock.Clock) *AuditVolumeMeter {
	return &AuditVolumeMeter{clk: c, flushSem: make(chan struct{}, 1), pending: map[string]map[string]int64{}}
}

// acquire takes flushSem, or returns ctx's error when ctx ends first.
func (m *AuditVolumeMeter) acquire(ctx context.Context) error {
	select {
	case m.flushSem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// release gives flushSem back.
func (m *AuditVolumeMeter) release() { <-m.flushSem }

// today is the current UTC day as YYYY-MM-DD.
func (m *AuditVolumeMeter) today() string {
	return m.clk.Now().UTC().Format(store.UsageDayLayout)
}

// Record buffers one audit event against the tenant's count for the current
// UTC day.
//
// Spec: §4.7.8
func (m *AuditVolumeMeter) Record(tenant string) {
	if m == nil || tenant == "" {
		return
	}
	day := m.today()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pending[tenant] == nil {
		m.pending[tenant] = map[string]int64{}
	}
	m.pending[tenant][day]++
}

// Flush adds the buffered events to the stored counts, one transaction per
// tenant, and keeps the events of every tenant whose write fails for the next
// flush. It returns the joined write errors, or ctx's error when ctx ends
// while it waits for a flush already in progress.
//
// Spec: §4.7.8
func (m *AuditVolumeMeter) Flush(ctx context.Context, st AuditVolumeStore) error {
	if m == nil {
		return nil
	}
	if err := m.acquire(ctx); err != nil {
		return fmt.Errorf("audit volume: wait for a flush in progress: %w", err)
	}
	defer m.release()
	m.mu.Lock()
	batch := m.pending
	m.pending = map[string]map[string]int64{}
	m.mu.Unlock()

	tenants := make([]string, 0, len(batch))
	for t := range batch {
		tenants = append(tenants, t)
	}
	sort.Strings(tenants)
	var errs []error
	for _, t := range tenants {
		if err := st.AddAuditVolume(ctx, t, auditVolumeDays(batch[t])); err != nil {
			m.restore(t, batch[t])
			errs = append(errs, fmt.Errorf("audit volume: flush tenant %s: %w", t, err))
		}
	}
	return errors.Join(errs...)
}

// restore puts a tenant's unstored events back into pending.
func (m *AuditVolumeMeter) restore(tenant string, days map[string]int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pending[tenant] == nil {
		m.pending[tenant] = map[string]int64{}
	}
	for d, n := range days {
		m.pending[tenant][d] += n
	}
}

// auditVolumeDays converts one tenant's buffered days to store rows.
func auditVolumeDays(days map[string]int64) []store.AuditVolumeDay {
	out := make([]store.AuditVolumeDay, 0, len(days))
	for d, n := range days {
		out = append(out, store.AuditVolumeDay{Day: d, Events: n})
	}
	return out
}

// Allow reports whether the tenant may perform another auditable write under
// limit, the tenant's resolved daily cap. It is true without a store read for
// a nil meter and for a limit of zero or less (unenforced). Otherwise it is
// true while the tenant's stored count for the current UTC day plus this
// replica's unstored events of that day is below limit. It waits for a flush
// in progress, so the events that flush holds are counted once; when ctx ends
// first, or the store read fails, it returns the error, and the caller
// refuses the write.
//
// Spec: §4.7.8
func (m *AuditVolumeMeter) Allow(ctx context.Context, st AuditVolumeStore, tenant string, limit int64) (bool, error) {
	if m == nil || limit <= 0 {
		return true, nil
	}
	if err := m.acquire(ctx); err != nil {
		return false, fmt.Errorf("audit volume: wait for a flush in progress: %w", err)
	}
	defer m.release()
	day := m.today()
	stored, err := st.AuditVolume(ctx, tenant, day)
	if err != nil {
		return false, fmt.Errorf("audit volume: read tenant %s: %w", tenant, err)
	}
	m.mu.Lock()
	unstored := m.pending[tenant][day]
	m.mu.Unlock()
	return stored+unstored < limit, nil
}
