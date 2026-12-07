package storetest

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/lennylabs/podium/pkg/store"
)

// auditVolumeSummary renders the tenants' counts on the days in one comparable
// string, so a case asserts the whole stored state at once.
func auditVolumeSummary(t *testing.T, s store.Store, tenants, days []string) string {
	t.Helper()
	out := ""
	for _, tn := range tenants {
		for _, d := range days {
			n, err := s.AuditVolume(context.Background(), tn, d)
			must(t, err)
			out += fmt.Sprintf("%s|%s=%d ", tn, d, n)
		}
	}
	return out
}

// Spec: §4.7.8 — adding audit volume adds to the tenant's row of each day, in
// one call or in two (two replicas flushing), a day absent from every add reads
// 0, each tenant has its own rows, and the deletion removes every tenant's
// rows of earlier days and reports the number it removed.
func auditVolumeAddReadDelete(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "a")
	mustCreateTenant(t, s, "b")
	must(t, s.AddAuditVolume(ctx, "a", []store.AuditVolumeDay{
		{Day: "2026-11-02", Events: 3}, {Day: "2026-11-02", Events: 2}, {Day: "2026-11-01", Events: 1}, {Day: "2026-11-03", Events: 0},
	}))
	must(t, s.AddAuditVolume(ctx, "a", []store.AuditVolumeDay{{Day: "2026-11-02", Events: 4}}))
	must(t, s.AddAuditVolume(ctx, "b", []store.AuditVolumeDay{{Day: "2026-11-02", Events: 7}}))
	must(t, s.AddAuditVolume(ctx, "b", nil))
	tenants, days := []string{"a", "b"}, []string{"2026-11-01", "2026-11-02", "2026-11-03"}
	before := auditVolumeSummary(t, s, tenants, days)
	n, err := s.DeleteAuditVolumeBefore(ctx, "2026-11-02")
	must(t, err)
	got := fmt.Sprintf("%s/ removed %d / %s", before, n, auditVolumeSummary(t, s, tenants, days))
	want := "a|2026-11-01=1 a|2026-11-02=9 a|2026-11-03=0 b|2026-11-01=0 b|2026-11-02=7 b|2026-11-03=0 " +
		"/ removed 1 / a|2026-11-01=0 a|2026-11-02=9 a|2026-11-03=0 b|2026-11-01=0 b|2026-11-02=7 b|2026-11-03=0 "
	if got != want {
		t.Errorf("audit volume:\n got %s\nwant %s", got, want)
	}
}

// Spec: §4.7.8 — a day that is not a YYYY-MM-DD date and a negative count are
// refused with ErrInvalidAuditVolume, and the refused call stores nothing.
func auditVolumeInvalid(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "a")
	errDay := s.AddAuditVolume(ctx, "a", []store.AuditVolumeDay{{Day: "2026-11-02", Events: 1}, {Day: "11/02/2026", Events: 1}})
	errNeg := s.AddAuditVolume(ctx, "a", []store.AuditVolumeDay{{Day: "2026-11-02", Events: -1}})
	n, err := s.AuditVolume(ctx, "a", "2026-11-02")
	must(t, err)
	if !errors.Is(errDay, store.ErrInvalidAuditVolume) || !errors.Is(errNeg, store.ErrInvalidAuditVolume) || n != 0 {
		t.Errorf("bad day: %v; negative: %v; stored %d; want ErrInvalidAuditVolume twice and 0", errDay, errNeg, n)
	}
}

// Spec: §4.7.8 — concurrent adds from many replicas all land: adding is
// commutative and no add is lost.
func auditVolumeConcurrentAdd(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "a")
	const workers = 8
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- s.AddAuditVolume(ctx, "a", []store.AuditVolumeDay{{Day: "2026-11-02", Events: 5}})
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		must(t, err)
	}
	n, err := s.AuditVolume(ctx, "a", "2026-11-02")
	must(t, err)
	if n != workers*5 {
		t.Errorf("stored %d after %d concurrent adds of 5, want %d", n, workers, workers*5)
	}
}
