package core

import (
	"context"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/store"
)

// CoverageCounts counts artifacts by the attestation outcome the registry
// serves for their latest version. Verified, Failed, and NotEvaluated sum to
// Artifacts.
//
// Spec: §7.3.5 (Attestation coverage)
type CoverageCounts struct {
	Artifacts    int `json:"artifacts"`
	Verified     int `json:"verified"`
	Failed       int `json:"failed"`
	NotEvaluated int `json:"not_evaluated"`
}

// add counts one artifact with the outcome named outcome.
func (c *CoverageCounts) add(outcome string) {
	c.Artifacts++
	switch outcome {
	case store.OutcomeVerified:
		c.Verified++
	case store.OutcomeFailed:
		c.Failed++
	default:
		c.NotEvaluated++
	}
}

// CoverageTotals is the totals member of the coverage report: the counts over
// every counted artifact and the counts of each type.
type CoverageTotals struct {
	CoverageCounts
	ByType map[string]CoverageCounts `json:"by_type"`
}

// add counts one artifact of type typ with the outcome named outcome.
func (t *CoverageTotals) add(typ, outcome string) {
	t.CoverageCounts.add(outcome)
	c := t.ByType[typ]
	c.add(outcome)
	t.ByType[typ] = c
}

// FailedArtifact names one artifact of a layer whose latest version the
// registry serves as failed, with the failure it serves.
type FailedArtifact struct {
	ID      string                    `json:"id"`
	Type    string                    `json:"type"`
	Version string                    `json:"version"`
	Failure *store.AttestationFailure `json:"failure,omitempty"`
}

// LayerCoverage is one entry of the coverage report's layers member.
type LayerCoverage struct {
	Layer string `json:"layer"`
	CoverageTotals
	FailedArtifacts []FailedArtifact `json:"failed_artifacts"`
}

// AttestationCoverage is the GET /v1/attestation_coverage report.
//
// Spec: §7.3.5 (Attestation coverage)
type AttestationCoverage struct {
	Totals CoverageTotals  `json:"totals"`
	Layers []LayerCoverage `json:"layers"`
}

// AttestationCoverage counts the artifacts the caller can see, each once as
// the copy of its serving layer at that copy's latest version, by the outcome
// the registry serves for that version, for the catalog, for each layer of
// the caller's effective view, and for each type. It reads only the caller's
// resolved view under its read scopes, so a layer the caller cannot see
// contributes nothing and is not listed, and an overridden copy counts
// nowhere. An artifact whose serving layer the report lists no entry for,
// which is the empty layer of rows an earlier release stored with no layer,
// counts in the totals alone. The §5 bridge filter does not apply.
//
// Spec: §7.3.5 (Attestation coverage), §4.6, §6.3.1, §4.7.11 (Served outcome)
func (r *Registry) AttestationCoverage(ctx context.Context, id layer.Identity) (*AttestationCoverage, error) {
	visible, err := r.visibleManifests(ctx, id)
	if err != nil {
		return nil, err
	}
	served := dedupeLatest(visible)
	layers := r.usageLayers(ctx, id, served)
	report := &AttestationCoverage{
		Totals: CoverageTotals{ByType: map[string]CoverageCounts{}},
		Layers: make([]LayerCoverage, len(layers)),
	}
	byLayer := make(map[string]*LayerCoverage, len(layers))
	for i, l := range layers {
		report.Layers[i] = LayerCoverage{
			Layer:           l,
			CoverageTotals:  CoverageTotals{ByType: map[string]CoverageCounts{}},
			FailedArtifacts: []FailedArtifact{},
		}
		byLayer[l] = &report.Layers[i]
	}
	outcomes := r.outcomeReader(r.TenantFor(ctx))
	// dedupeLatest lists the artifacts in ascending order of ID, so each
	// layer's failed_artifacts is in that order as well.
	for _, m := range served {
		so, err := outcomes.served(ctx, m)
		if err != nil {
			return nil, err
		}
		name := store.OutcomeNotEvaluated
		if so != nil {
			name = so.Outcome
		}
		report.Totals.add(m.Type, name)
		// Spec: §7.3.5 (Attestation coverage) — an ID whose serving layer
		// is the empty layer counts in the totals and in no layer entry.
		lc, listed := byLayer[m.Layer]
		if !listed {
			continue
		}
		lc.add(m.Type, name)
		if name == store.OutcomeFailed {
			lc.FailedArtifacts = append(lc.FailedArtifacts, FailedArtifact{ID: m.ArtifactID, Type: m.Type, Version: m.Version, Failure: so.Failure})
		}
	}
	return report, nil
}
