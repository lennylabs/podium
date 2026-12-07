package store

import (
	"fmt"
	"sort"
	"time"

	"github.com/lennylabs/podium/pkg/spi"
)

// ErrInvalidAuditVolume is returned by AddAuditVolume when a day is not a
// YYYY-MM-DD date or an event count is negative.
var ErrInvalidAuditVolume = &spi.Error{Code: "registry.invalid_argument", Message: "store: invalid audit volume count"}

// AuditVolumeDay is one day's §4.7.8 audit-event count for one tenant, as
// AddAuditVolume adds it to the tenant's stored row of that day.
type AuditVolumeDay struct {
	// Day is the UTC date as YYYY-MM-DD (UsageDayLayout).
	Day string
	// Events is the number of audit events to add.
	Events int64
}

// normalizeAuditVolume validates days, merges the entries that name one day,
// drops a day whose events are zero, and orders the result by day. Every
// backend applies it, so the backends store the same rows, and two replicas
// that flush the same days at once take the row locks in the same order.
//
// Spec: §4.7.8
func normalizeAuditVolume(days []AuditVolumeDay) ([]AuditVolumeDay, error) {
	merged := map[string]int64{}
	for _, d := range days {
		if _, err := time.Parse(UsageDayLayout, d.Day); err != nil {
			return nil, fmt.Errorf("%w: day %q is not a YYYY-MM-DD date", ErrInvalidAuditVolume, d.Day)
		}
		if d.Events < 0 {
			return nil, fmt.Errorf("%w: day %s carries a negative count", ErrInvalidAuditVolume, d.Day)
		}
		if d.Events > 0 {
			merged[d.Day] += d.Events
		}
	}
	out := make([]AuditVolumeDay, 0, len(merged))
	for day, n := range merged {
		out = append(out, AuditVolumeDay{Day: day, Events: n})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Day < out[j].Day })
	return out, nil
}
