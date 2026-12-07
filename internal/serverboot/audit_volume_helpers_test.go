package serverboot

import (
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/clock"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/store"
)

// meterDay is the instant the test meters date their events at.
var meterDay = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

// newTestMeter returns an audit-volume meter on a clock frozen at meterDay.
func newTestMeter() *server.AuditVolumeMeter {
	return server.NewAuditVolumeMeter(clock.NewFrozen(meterDay))
}

// meterAllows reports whether the meter's unflushed events for tenant are
// below limit, by asking the gate against an empty store. It leaves the
// meter's buffer in place, so a test can ask again.
func meterAllows(t *testing.T, meter *server.AuditVolumeMeter, tenant string, limit int64) bool {
	t.Helper()
	ok, err := meter.Allow(t.Context(), store.NewMemory(), tenant, limit)
	if err != nil {
		t.Fatalf("Allow(%s, %d): %v", tenant, limit, err)
	}
	return ok
}
