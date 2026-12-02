package core

import (
	"context"
	"testing"

	"github.com/lennylabs/podium/pkg/store"
)

// Spec: §7.2 (Attestation outcome of a listed artifact), §4.6 (Same-ID
// copies) — each listed entry carries the outcome of the row of the copy it
// names. Two layers hold a row of one ID at one version with different
// outcomes, and a row stored with no layer holds a third, so a lookup keyed
// by the ID and the version alone would give every entry the outcome of
// whichever row it read last. The rows are passed in directly because the
// stores' transitional unique index keeps one version in one layer.
func TestWithOutcomes_ReadsTheCopyTheEntryNames(t *testing.T) {
	t.Parallel()
	rows := []store.ManifestRecord{
		{ArtifactID: "a/x", Version: "1.0.0", Layer: "org", AttestationOutcome: store.OutcomeVerified},
		{ArtifactID: "a/x", Version: "1.0.0", Layer: "team", AttestationOutcome: store.OutcomeFailed,
			AttestationFailure: &store.AttestationFailure{Code: "ingest.attestation_missing", Scope: "artifact"}},
		{ArtifactID: "a/x", Version: "1.0.0", AttestationOutcome: store.OutcomeNotEvaluated},
	}
	want := map[string]string{"org": store.OutcomeVerified, "team": store.OutcomeFailed, "": store.OutcomeNotEvaluated}
	for _, order := range [][]int{{0, 1, 2}, {2, 1, 0}} {
		in := make([]store.ManifestRecord, 0, len(order))
		for _, i := range order {
			in = append(in, rows[i])
		}
		ds := []ArtifactDescriptor{
			{ID: "a/x", Version: "1.0.0", Layer: "org"},
			{ID: "a/x", Version: "1.0.0", Layer: "team"},
			{ID: "a/x", Version: "1.0.0"},
		}
		if err := (&Registry{}).outcomeReader("t").withOutcomes(context.Background(), ds, in); err != nil {
			t.Fatal(err)
		}
		for _, d := range ds {
			got := store.OutcomeNotEvaluated
			if d.AttestationOutcome != nil {
				got = d.AttestationOutcome.Outcome
			}
			if got != want[d.Layer] {
				t.Errorf("rows in order %v: the entry of layer %q carries %s, want %s", order, d.Layer, got, want[d.Layer])
			}
		}
	}
}
