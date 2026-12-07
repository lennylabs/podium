package ingest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/lint"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
)

// supersededResult is the return of a cycle that stopped at a check: the
// result of a superseded cycle, which removed nothing, or the error.
func supersededResult(superseded bool, err error) (*Result, error) {
	if err != nil {
		return nil, err
	}
	return &Result{Removed: []string{}, Superseded: superseded}, nil
}

// checkClaim is the claim check of a cycle that runs no attestation step: a
// cycle that a later cycle of the layer has already superseded stores
// nothing, because its puts would restore versions the later cycle removed.
// It runs OnFirstWrite once the check passes, because every return after it
// follows a store write or an attempted one.
//
// Spec: §7.3.1 (Removed artifacts)
func checkClaim(ctx context.Context, st store.Store, req Request, now time.Time) (superseded bool, err error) {
	if req.IngestClaim != "" {
		err := st.SoftDeleteArtifacts(ctx, req.TenantID, req.LayerID, nil, now, req.IngestClaim)
		switch {
		case errors.Is(err, store.ErrIngestSuperseded):
			return true, nil
		case err != nil:
			return false, fmt.Errorf("ingest: check the ingest claim: %w", err)
		}
	}
	if req.OnFirstWrite != nil {
		req.OnFirstWrite()
	}
	return false, nil
}

// persistDomains stores every DOMAIN.md record of the snapshot and returns
// the newly-unlisted advisories and, sorted, the paths of the layer's live
// records whose DOMAIN.md the snapshot no longer contains. On a cycle that
// embeds no DOMAIN.md it marks, before it stores a record the layer did not
// serve or whose source changed, the layer's embedding for the path as
// pending deletion (§4.7), so no search ranks by the embedding of earlier
// text while the record is stored and the deletion runs. A DOMAIN.md that is
// newly added, or whose source changed since the previous ingest, emits
// domain.published. Each record is stored only while the layer holds the
// cycle's claim, so a superseded cycle gets store.ErrIngestSuperseded and
// stores no further record.
//
// Spec: §4.5.1, §7.3.1 (Removed artifacts), §8.1, §12
func persistDomains(ctx context.Context, st store.Store, req Request, domainRecs []store.DomainRecord) ([]lint.Diagnostic, []string, error) {
	existing, err := st.ListDomains(ctx, req.TenantID)
	if err != nil {
		// Spec: §7.3.1 (Removed artifacts) — the removal of a DOMAIN.md
		// reads the stored records, so a failed read fails the cycle
		// rather than keeping a record the source no longer holds.
		return nil, nil, fmt.Errorf("ingest: list domains: %w", err)
	}
	prevDomains := map[string]string{}
	for _, d := range existing {
		if d.Layer == req.LayerID {
			prevDomains[d.Path] = string(d.Raw)
		}
	}
	var domainAdvisories []lint.Diagnostic
	markStale := marksDomainEmbeddings(req)
	inSnapshot := make(map[string]bool, len(domainRecs))
	for _, dr := range domainRecs {
		inSnapshot[dr.Path] = true
		prev, seen := prevDomains[dr.Path]
		if markStale && (!seen || prev != string(dr.Raw)) {
			if err := st.SetDomainEmbeddingPending(ctx, dr.TenantID, store.DomainKey{Layer: dr.Layer, Path: dr.Path}, true); err != nil {
				return nil, nil, fmt.Errorf("ingest: mark the DOMAIN.md embedding of %s pending deletion: %w", dr.Path, err)
			}
		}
		// §7.3.2 outbound webhook + §8.1 audit: a DOMAIN.md that was added
		// or whose source changed emits domain.published. Its §7.3.2 record
		// commits with the DOMAIN.md write; the change-event stream and the
		// audit sink fire after it, so receivers and SIEM pipelines see one
		// event per real change.
		changed := !seen || prev != string(dr.Raw)
		var events []pendingEvent
		if changed {
			events = append(events, pendingEvent{
				scope:     core.EventScope{TenantID: dr.TenantID, Layers: []string{dr.Layer}, Path: dr.Path},
				eventType: string(audit.EventDomainPublished),
				data: map[string]any{
					"domain": dr.Path,
					"layer":  dr.Layer,
					"tenant": dr.TenantID,
				},
			})
		}
		if err := st.PutDomain(ctx, dr, req.IngestClaim, webhookEvents(ctx, req.WebhookEvent, events...)...); err != nil {
			return nil, nil, err
		}
		if changed {
			if req.PublishEvent != nil {
				for _, e := range events {
					req.PublishEvent(ctx, e.scope, e.eventType, e.data)
				}
			}
			if req.AuditEmit != nil {
				req.AuditEmit(string(audit.EventDomainPublished), dr.Path,
					map[string]string{"layer": dr.Layer})
			}
		}
		// spec: §12 — "ingest-time lint flags newly-set unlisted: true for
		// review". An unlisted: true DOMAIN.md hides its whole
		// subtree from enumeration (§4.5.3), so a freshly-set value is
		// surfaced as an advisory. A domain that was already unlisted in the
		// prior ingest draws no advisory (the flag is not newly-set), so a
		// steady-state reingest stays quiet.
		if adv := newlyUnlistedAdvisory(dr, prev, seen); adv != nil {
			domainAdvisories = append(domainAdvisories, *adv)
		}
	}
	removed := []string{}
	for p := range prevDomains {
		if !inSnapshot[p] {
			removed = append(removed, p)
		}
	}
	slices.Sort(removed)
	return domainAdvisories, removed, nil
}

// marksDomainEmbeddings reports whether the cycle marks and deletes stale
// DOMAIN.md embeddings: it embeds no DOMAIN.md and can delete an embedding.
func marksDomainEmbeddings(req Request) bool {
	return req.DomainVectorDelete != nil && (req.Embedder == nil || req.DomainVectorPut == nil)
}

// removeDomains soft-deletes the layer's DOMAIN.md records that a completed
// cycle's snapshot no longer contains, while the layer holds the cycle's
// claim, and reports whether a later claim or an unregister superseded the
// cycle.
//
// Spec: §7.3.1 (Removed artifacts), §8.4
func removeDomains(ctx context.Context, st store.Store, req Request, paths []string, now time.Time) (superseded bool, err error) {
	if len(paths) == 0 {
		return false, nil
	}
	switch err := st.SoftDeleteDomains(ctx, req.TenantID, req.LayerID, paths, now, req.IngestClaim); {
	case errors.Is(err, store.ErrIngestSuperseded):
		return true, nil
	case err != nil:
		return false, fmt.Errorf("ingest: soft-delete removed DOMAIN.md records: %w", err)
	}
	return false, nil
}

// drop reports whether the artifact step dropped id, with the rejection the
// cycle reports for it. A nil verdict drops nothing.
//
// Spec: §4.7.11 (Artifact step)
func (v *attestationVerdict) drop(id string) (RejectedArtifact, bool) {
	if v == nil {
		return RejectedArtifact{}, false
	}
	f, ok := v.drops[id]
	if !ok {
		return RejectedArtifact{}, false
	}
	return RejectedArtifact{ArtifactID: id, Reason: f.Message, Code: f.Code, Details: f.Details}, true
}

// withholdsRemoval reports whether the cycle keeps the stored row from the
// §7.3.1 removal: after a failed layer step under warn, a live version of a
// type trust_require_types lists stays, so an unsigned snapshot that omits
// a hook removes no hook. A nil verdict and a passed layer step hold none.
//
// Spec: §4.7.11 (Layer step)
func (v *attestationVerdict) withholdsRemoval(row store.ManifestRecord) bool {
	return v != nil && v.failure != nil && slices.Contains(v.requireTypes, row.Type)
}

// report is the Result member of the verdict of a cycle that ran the
// attestation steps, nil for one that ran none.
func (v *attestationVerdict) report(a *AttestationCycle) *AttestationReport {
	if v == nil || !a.verifies() {
		return nil
	}
	r := &AttestationReport{Mode: a.mode, Status: store.AttestationStatusOK, Outcomes: v.outcomes,
		LayerAttestedTime: v.layerTime, AttestedCommit: v.commit}
	if v.failure != nil {
		r.Status, r.Details = v.failure.Code, v.failure.Details
	}
	return r
}
