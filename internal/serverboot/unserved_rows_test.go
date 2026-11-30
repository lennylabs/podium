package serverboot

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/store"
)

// TestTombstoneUnservedRows_RunsOnce pins the start pass over rows an
// earlier release left served: the first start tombstones them, logs the
// counts, and records its marker, and a later start reads the marker and runs
// nothing.
//
// Spec: §8.4
func TestTombstoneUnservedRows_RunsOnce(t *testing.T) {
	ctx := context.Background()
	st := newMemoryStoreWithTenant(t)
	if err := st.PutManifest(ctx, store.ManifestRecord{TenantID: "default", ArtifactID: "gone/a", Version: "1.0.0", ContentHash: "h", Layer: "gone"}); err != nil {
		t.Fatal(err)
	}
	var lines []string
	logf := func(f string, a ...any) { lines = append(lines, fmt.Sprintf(f, a...)) }
	now := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	if err := tombstoneUnservedRows(ctx, st, now, logf); err != nil {
		t.Fatal(err)
	}
	applied, err := st.DataMigrationApplied(ctx, store.DataMigrationUnservedManifests)
	if err != nil {
		t.Fatal(err)
	}
	rows, _ := st.ListManifests(ctx, "default")
	if err := tombstoneUnservedRows(ctx, st, now, logf); err != nil {
		t.Fatal(err)
	}
	domainsApplied, err := st.DataMigrationApplied(ctx, store.DataMigrationUnservedDomains)
	if err != nil {
		t.Fatal(err)
	}
	got := fmt.Sprintf("applied=%v/%v served=%d lines=%d", applied, domainsApplied, len(rows), len(lines))
	if got != "applied=true/true served=0 lines=2" || !strings.Contains(lines[0], "0 row(s) of an unregistered layer") ||
		!strings.Contains(lines[0], "1 row(s) of a layer the store does not hold") {
		t.Errorf("unserved-row pass: %s %q", got, lines)
	}
}

// markerFault fails the marker read or the marker write.
type markerFault struct {
	store.Store
	readErr, writeErr error
}

func (s markerFault) DataMigrationApplied(ctx context.Context, name string) (bool, error) {
	if s.readErr != nil {
		return false, s.readErr
	}
	return s.Store.DataMigrationApplied(ctx, name)
}

func (s markerFault) SetDataMigrationApplied(ctx context.Context, name string, applied bool) error {
	if s.writeErr != nil {
		return s.writeErr
	}
	return s.Store.SetDataMigrationApplied(ctx, name, applied)
}

// TestTombstoneUnservedRows_MarkerFailures pins that a marker the start
// cannot read or write fails the start rather than run the pass blind or
// leave it unrecorded.
func TestTombstoneUnservedRows_MarkerFailures(t *testing.T) {
	boom := errors.New("marker store down")
	for name, st := range map[string]store.Store{
		"read":  markerFault{Store: newMemoryStoreWithTenant(t), readErr: boom},
		"write": markerFault{Store: newMemoryStoreWithTenant(t), writeErr: boom},
	} {
		if err := tombstoneUnservedRows(context.Background(), st, time.Now(), func(string, ...any) {}); !errors.Is(err, boom) {
			t.Errorf("%s: %v, want the marker failure", name, err)
		}
	}
}
