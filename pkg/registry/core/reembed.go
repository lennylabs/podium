package core

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"time"

	domainpkg "github.com/lennylabs/podium/pkg/domain"
	"github.com/lennylabs/podium/pkg/lint"
	"github.com/lennylabs/podium/pkg/manifest"
	"github.com/lennylabs/podium/pkg/registry/projection"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// ErrReembedUnavailable reports a re-embed the registry cannot run because no
// vector search is configured: no vector backend, or one with neither an
// embedding provider nor self-embedding. The condition lasts until the
// operator changes the configuration, so the endpoint answers it with
// registry.reembed_unavailable rather than a retryable code.
//
// Spec: §4.7, §6.10
var ErrReembedUnavailable = errors.New("reembed: vector search not configured")

// ReembedResult reports what `Reembed` did across the tenant. Used
// by the admin CLI for human-readable output and by callers that
// re-embed in response to a configured-provider change. It is the body
// of the bulk arm of POST /v1/admin/reembed, so the tags carry the
// §7.2.1 control-plane names.
type ReembedResult struct {
	Total     int              `json:"total"`
	Succeeded int              `json:"succeeded"`
	Failed    []ReembedFailure `json:"failed"`
}

// ReembedFailure names an artifact whose embedding call failed.
type ReembedFailure struct {
	ArtifactID string `json:"artifact_id"`
	Version    string `json:"version"`
	Reason     string `json:"reason"`
}

// ReembedOptions selects which artifacts a Reembed pass covers. The
// zero value re-embeds every visible manifest in the tenant, matching
// the full pass that a flagless `podium admin reembed` runs (§4.7).
type ReembedOptions struct {
	// OnlyIfMissing skips artifacts that already have a stored vector,
	// for partial backfills after a transient embedding outage. spec:
	// §4.7 "podium admin reembed --only-missing".
	OnlyIfMissing bool
	// Since, when non-zero, restricts the pass to artifacts ingested at
	// or after this instant. Operators use it to re-embed only recently
	// ingested artifacts after a model change. spec: §4.7 "podium admin
	// reembed --since <timestamp>".
	Since time.Time
}

// Reembed re-runs the §4.7 embedding generation for every visible
// manifest in the tenant. The vector store's per-row UPSERT keeps
// each artifact's vector atomically replaced; in-flight searches
// see either the prior embedding or the new one, never half-state.
//
// Use cases:
//   - Switching `EmbeddingProvider` (different model / dimension).
//   - Backfilling artifacts whose original ingest failed to embed.
//   - Operator-initiated dimension upgrade on `podium admin reembed`.
//
// opts.OnlyIfMissing skips artifacts that already have a vector in the
// store; useful for partial backfills after transient outages. The zero
// value re-embeds everything, useful after a provider switch where the
// old vectors are stale-dimension. opts.Since restricts the pass to
// artifacts ingested at or after the given instant.
func (r *Registry) Reembed(ctx context.Context, opts ReembedOptions) (*ReembedResult, error) {
	if !r.vectorSearchActive() {
		return nil, ErrReembedUnavailable
	}
	manifests, err := r.store.ListManifests(ctx, r.TenantFor(ctx))
	if err != nil {
		return nil, fmt.Errorf("reembed: list manifests: %w", err)
	}
	// §4.7 "Domain embeddings": domains are re-embedded on a full pass
	// alongside artifacts. Fetched up front so the --only-missing probe
	// can size its top-K to cover stored domain vectors too.
	domainRecs, err := r.store.ListDomains(ctx, r.TenantFor(ctx))
	if err != nil {
		return nil, fmt.Errorf("reembed: list domains: %w", err)
	}
	// Spec: §4.6 (Stored layers whose ID breaks the rule) — a layer whose ID
	// breaks the rule serves nothing, so a pass embeds none of its rows.
	manifests = servableManifests(manifests)
	domainRecs = servableDomains(domainRecs)
	// spec: §4.7 `--since <timestamp>` — drop artifacts ingested before
	// the cutoff so a post-model-change pass only re-embeds recent work.
	if !opts.Since.IsZero() {
		kept := manifests[:0:0]
		for _, m := range manifests {
			if !m.IngestedAt.Before(opts.Since) {
				kept = append(kept, m)
			}
		}
		manifests = kept
	}

	// spec: §4.7 `--only-missing` — build the set of (id, version)
	// tuples that already have a vector in one exhaustive query rather
	// than a per-artifact top-K probe. The store keys at most one vector
	// per manifest record (one row per (id, version)), so a query with
	// topK == len(manifests) returns every stored vector for the tenant;
	// the prior fixed topK=100 probe falsely reported existing vectors
	// missing once a tenant held more than 100 artifacts. The
	// top-K also covers stored domain vectors so they cannot displace an
	// artifact vector out of the probe result; domain rows are skipped.
	// The probe builds a query vector from the local embedder's dimension. A
	// self-embedding backend has no local embedder, so the optimization is
	// skipped and every artifact is re-embedded (the upsert is idempotent).
	present := map[vector.RowKey]bool{}
	if opts.OnlyIfMissing && len(manifests) > 0 && r.embedder != nil {
		probe := make([]float32, r.embedder.Dimensions())
		probe[0] = 1
		matches, _ := r.vector.Query(ctx, r.TenantFor(ctx), probe, len(manifests)+len(domainRecs), vector.AnyLayer())
		for _, m := range matches {
			// Spec: §4.7 — a row that records no layer matches no search, so
			// --only-missing treats it as missing and writes it again.
			if IsDomainVectorVersion(m.Version) || m.Layer == "" {
				continue
			}
			// Spec: §4.7 (Vector keys) — a row's vector is keyed by its
			// layer, so a vector of another layer leaves the row missing.
			present[vector.RowKey{Layer: m.Layer, ArtifactID: m.ArtifactID, Version: m.Version}] = true
		}
	}

	// §4.7 model versioning: the model the rows are being (re-)tagged with, used
	// for the stale-row purge and the progress events. Empty for a
	// self-embedding backend (it carries no local model id).
	modelID := ""
	if r.embedder != nil {
		modelID = r.embedder.Model()
	}

	res := &ReembedResult{Total: len(manifests)}
	var reembedded []vector.RowKey
	// §4.7 "emits embedding.reembed_in_progress events for progress monitoring":
	// announce the pass, then emit periodic progress so an operator can watch a
	// long re-embed advance.
	r.emitReembedProgress(ctx, 0, res.Total, modelID)
	for i, m := range manifests {
		if opts.OnlyIfMissing && present[vector.RowKey{Layer: m.Layer, ArtifactID: m.ArtifactID, Version: m.Version}] {
			continue
		}
		if err := r.embedAndUpsert(ctx, m); err != nil {
			res.Failed = append(res.Failed, ReembedFailure{
				ArtifactID: m.ArtifactID,
				Version:    m.Version,
				Reason:     err.Error(),
			})
			continue
		}
		res.Succeeded++
		reembedded = append(reembedded, vector.RowKey{Layer: m.Layer, ArtifactID: m.ArtifactID, Version: m.Version})
		if (i+1)%50 == 0 {
			r.emitReembedProgress(ctx, i+1, res.Total, modelID)
		}
	}

	// §4.7 "Domain embeddings": re-embed every DOMAIN.md projection so
	// search_domains has a current semantic index. Domains carry no ingest
	// timestamp, so a --since pass (which targets recently-ingested
	// artifacts) leaves them untouched; a full pass re-embeds them all (the
	// upsert is idempotent).
	if opts.Since.IsZero() {
		r.reembedDomainRecords(ctx, domainRecs, res)
	}

	// §4.7 "Once re-embedding completes, stale-dimension rows are purged." A
	// full pass (every visible artifact re-tagged with the current model) drops
	// the previous model's rows on a model-versioned backend. A partial pass
	// (--only-missing or --since) leaves them, since it did not re-tag the whole
	// catalogue. A full pass with any failure leaves them too: the purge would
	// delete the previous row of each artifact whose new embedding failed,
	// leaving it with no vector, and a later full pass without a failure
	// purges them (§4.7).
	if modelID != "" && !opts.OnlyIfMissing && opts.Since.IsZero() && len(res.Failed) == 0 {
		if mv, ok := vector.ModelVersionedOf(r.vector); ok {
			if purged, err := mv.PurgeModelExcept(ctx, r.TenantFor(ctx), modelID); err == nil && purged > 0 {
				r.emit(ctx, AuditEvent{
					Type:    "embedding.reembed_purged",
					Caller:  "system",
					Target:  r.TenantFor(ctx),
					Context: map[string]string{"purged": strconv.Itoa(purged), "model": modelID},
				})
			}
		}
	}
	r.emitReembedProgress(ctx, res.Succeeded, res.Total, modelID)
	// Spec: §7.3.1 — a full pass computes the overlap records of every
	// artifact it re-embedded, so records of a replaced model are recomputed
	// as soon as the new vectors exist. A failed computation is logged and
	// left to the sweep; it does not fail the re-embed.
	if !opts.OnlyIfMissing && opts.Since.IsZero() && r.overlap.semantic.Enabled {
		if _, err := r.ComputeOverlap(ctx, reembedded); err != nil {
			log.Printf("%s: after re-embed: %v", lint.SemanticOverlapCode, err)
		}
	}
	return res, nil
}

// emitReembedProgress fires an embedding.reembed_in_progress audit event with
// the done/total counts and the target model so operators can monitor a long
// re-embed (§4.7). A nil audit emitter makes it a no-op.
func (r *Registry) emitReembedProgress(ctx context.Context, done, total int, modelID string) {
	r.emit(ctx, AuditEvent{
		Type:   "embedding.reembed_in_progress",
		Caller: "system",
		Target: r.TenantFor(ctx),
		Context: map[string]string{
			"done":  strconv.Itoa(done),
			"total": strconv.Itoa(total),
			"model": modelID,
		},
	})
}

// ReembedOne re-embeds a single (artifact_id, version). Used by the
// `podium admin reembed --artifact <id>` path. The request names no layer, so
// it re-embeds the live row of the version in every layer that holds a copy
// of it, each under its own per-layer key (§4.6 Same-ID copies, §4.7 Vector
// keys). It stops at the first copy whose embedding fails.
func (r *Registry) ReembedOne(ctx context.Context, artifactID, version string) error {
	if !r.vectorSearchActive() {
		return ErrReembedUnavailable
	}
	rows, err := r.store.ListManifests(ctx, r.TenantFor(ctx))
	if err != nil {
		return fmt.Errorf("reembed: get manifest: %w", err)
	}
	found := false
	for _, m := range rows {
		if m.ArtifactID != artifactID || m.Version != version {
			continue
		}
		found = true
		if err := r.embedAndUpsert(ctx, m); err != nil {
			return err
		}
	}
	if !found {
		return fmt.Errorf("reembed: get manifest: %w", store.ErrNotFound)
	}
	return nil
}

// RewriteServedVectors writes again, in tenantID, the vector of each version
// in rows and the domain embedding of each DOMAIN.md record in rows that the
// store serves in the layer the row names, and skips the others. The §8.4
// removals sweep calls it after its purge with the rows it selected: the
// sweep deleted every selected row's vector first, and an ingest can have
// stored a selected row again, with its vector, before that deletion, so the
// purge kept the row without the vector. It returns each row it could not
// write; such a version is served without a vector until a re-embed, as
// after an ingest whose embedding failed. With no vector search configured it
// writes nothing.
//
// Spec: §8.4
func (r *Registry) RewriteServedVectors(ctx context.Context, tenantID string, rows store.RemovedRows) []ReembedFailure {
	if !r.vectorSearchActive() {
		return nil
	}
	var failed []ReembedFailure
	for _, v := range rows.Versions {
		if !servableLayer(v.Layer) {
			continue
		}
		m, err := r.store.GetManifest(ctx, tenantID, v.Layer, v.ArtifactID, v.Version)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err == nil {
			err = r.embedAndUpsert(ctx, m)
		}
		if err != nil {
			failed = append(failed, ReembedFailure{ArtifactID: v.ArtifactID, Version: v.Version, Reason: err.Error()})
		}
	}
	if len(rows.Domains) == 0 {
		return failed
	}
	recs, err := r.store.ListDomains(ctx, tenantID)
	if err != nil {
		for _, d := range rows.Domains {
			failed = append(failed, ReembedFailure{ArtifactID: d.Path, Version: DomainVectorVersion(d.Layer), Reason: err.Error()})
		}
		return failed
	}
	selected := make(map[store.DomainKey]bool, len(rows.Domains))
	for _, d := range rows.Domains {
		selected[store.DomainKey{Layer: d.Layer, Path: d.Path}] = true
	}
	var served []store.DomainRecord
	for _, dr := range servableDomains(recs) {
		if selected[store.DomainKey{Layer: dr.Layer, Path: dr.Path}] {
			served = append(served, dr)
		}
	}
	res := &ReembedResult{}
	r.reembedDomainRecords(ctx, served, res)
	return append(failed, res.Failed...)
}

// embedAndUpsert takes the §4.7 embedding text projection and upserts the row, routing
// through upsertVector so a self-embedding backend (§13.12)
// receives raw text. Mirrors ingest's embedAndStore but operates on a
// manifest fetched from the store rather than one mid-ingest.
func (r *Registry) embedAndUpsert(ctx context.Context, mr store.ManifestRecord) error {
	return r.upsertVector(ctx, mr.TenantID, mr.Layer, mr.ArtifactID, mr.Version, projection.Artifact(r.withProjectionFields(mr)))
}

// embedAndUpsertDomain composes the §4.7 domain projection from a
// DOMAIN.md record and upserts it under the record's layer's reserved
// version (DomainVectorVersion), so each layer's DOMAIN.md at a path keeps
// its own row and search_domains can rank over the rows the caller may see.
// A DOMAIN.md with malformed frontmatter (the linter reports it at ingest)
// or no projectable text, and one whose embedding or write fails, has the
// layer's row for the path deleted instead, so the path never ranks by text
// the file no longer holds.
//
// Spec: §4.7
func (r *Registry) embedAndUpsertDomain(ctx context.Context, dr store.DomainRecord) error {
	text := ""
	if d, err := manifest.ParseDomain(dr.Raw); err == nil {
		text = domainpkg.EmbeddingProjection(d)
	}
	var cause error
	if text != "" {
		if cause = r.upsertVector(ctx, dr.TenantID, dr.Layer, dr.Path, DomainVectorVersion(dr.Layer), text); cause == nil {
			return nil
		}
	}
	if err := r.vector.Delete(ctx, dr.TenantID, dr.Layer, dr.Path, DomainVectorVersion(dr.Layer)); err != nil {
		return errors.Join(cause, fmt.Errorf("vector delete: %w", err))
	}
	return cause
}
