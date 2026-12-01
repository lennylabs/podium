package core

import (
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/store"
)

// Spec: §4.7.6 — a sha256: pin selects the most recently ingested match, and
// on an ingest-time tie the higher version, so the pick does not depend on
// the order the store lists the rows in. A version that does not parse
// orders below one that does.
func TestContentPinMatch_Ties(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 30, 8, 0, 0, 0, time.UTC)
	rows := []store.ManifestRecord{
		{Version: "1.0.0", ContentHash: "h", IngestedAt: at},
		{Version: "2.0.0", ContentHash: "h", IngestedAt: at},
		{Version: "not-a-version", ContentHash: "h", IngestedAt: at},
		{Version: "3.0.0", ContentHash: "other", IngestedAt: at.Add(time.Hour)},
	}
	for _, order := range [][]int{{0, 1, 2, 3}, {3, 2, 1, 0}, {2, 0, 3, 1}} {
		in := make([]store.ManifestRecord, 0, len(order))
		for _, i := range order {
			in = append(in, rows[i])
		}
		got, ok := contentPinMatch(in, "h")
		if !ok || got.Version != "2.0.0" {
			t.Errorf("order %v: match = %+v, %v; want 2.0.0", order, got, ok)
		}
	}
	if _, ok := contentPinMatch(rows, "missing"); ok {
		t.Errorf("a hash no row carries matched")
	}
}
