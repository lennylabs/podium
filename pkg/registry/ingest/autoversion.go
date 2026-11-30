package ingest

import (
	"context"
	"fmt"
	"log"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/manifest"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/version"
)

// autoVersionDuplicateConstraint is the details.constraint value of the
// ingest.invalid_artifact rejection of a skill whose registry-assigned version
// would give content a stored row already holds a second version.
//
// Spec: §7.3.1
const autoVersionDuplicateConstraint = "auto_version_duplicate_content"

// autoVersionDuplicateReason is the reason of that rejection. It names no
// version and no layer, because the matching row can belong to another layer
// or be soft-deleted.
//
// Spec: §7.3.1
const autoVersionDuplicateReason = "content matches an earlier stored version of this skill, " +
	"whose version the registry assigns; set metadata.version in SKILL.md or change the content"

// autoVersionAttempts bounds the assignments one ingest call makes for a
// record whose version the registry assigns. Each lost attempt means another
// ingest committed a row for the same artifact between this call's listing
// and its write, so the bound is a guard against a livelock rather than a
// deployment setting, and it is not operator-tunable. An exhausted bound
// reports the §7.3.1 conflict, and a later ingest assigns the version.
const autoVersionAttempts = 3

// listManifestRows reads every manifest row of the tenant, soft-deleted rows
// included, and groups the rows by artifact ID.
//
// Spec: §7.3.1
func listManifestRows(ctx context.Context, st store.Store, tenantID string) (map[string][]store.ManifestRecord, error) {
	all, err := st.ListManifestsIncludingDeleted(ctx, tenantID)
	if err != nil {
		return nil, fmt.Errorf("ingest: list manifests: %w", err)
	}
	byID := map[string][]store.ManifestRecord{}
	for _, m := range all {
		byID[m.ArtifactID] = append(byID[m.ArtifactID], m)
	}
	return byID, nil
}

// retired reports whether a stored row is retired: its type is one the §4.1
// removed-type rule names, or its ARTIFACT.md declares extends:, which the
// §4.6 no-inheritance rule retires. A retired row is served on no read path.
//
// Spec: §4.1, §4.6, §7.3.1
func retired(m store.ManifestRecord) bool { return manifest.RetiredRow(m.Frontmatter, m.Type) }

// crossLayerRows returns the non-deleted, non-retired rows of rowsByID that a
// layer other than layerID and outside exempt contributed, grouped by artifact
// ID. A soft-deleted row and a row the §4.6 no-inheritance rule retires are
// served by no read path, so neither is a §4.6 collision. A row of an exempt
// layer is no collision either: exempt holds the user-defined layers when
// layerID is admin-defined (collisionExempt).
//
// Spec: §4.6
func crossLayerRows(rowsByID map[string][]store.ManifestRecord, layerID string, exempt map[string]bool) map[string][]store.ManifestRecord {
	out := map[string][]store.ManifestRecord{}
	for id, rows := range rowsByID {
		for _, m := range rows {
			if m.Layer != layerID && !exempt[m.Layer] && m.DeletedAt == nil && !retired(m) {
				out[id] = append(out[id], m)
			}
		}
	}
	return out
}

// assignVersion picks the registry-assigned version for a skill that declares
// none, from rows (every stored row of the skill's artifact ID, soft-deleted
// rows included), the ingesting layer, and the incoming content hash:
//
//  1. When the layer's own row, the most recently ingested non-deleted,
//     non-retired row the layer contributed at any version (ordered as `latest` orders
//     candidates), carries hash, its version is reused. That version is always
//     registry-assigned, because a declared version lies in the hashed bytes.
//  2. Otherwise, when the layer serves no version of the artifact and a
//     soft-deleted, non-retired row the layer contributed carries hash, that
//     row's version is reused, and the put restores it. This is the §7.3.1
//     Removed artifacts restore for a skill whose version the registry
//     assigned: its package returned to the source unchanged.
//  3. Otherwise, when a row the layer contributed carries hash, duplicate is
//     true, so no two rows of one artifact ID in one layer hold one content
//     hash under different versions. A row of another layer is no match, so
//     the answer confirms nothing about another layer's bytes (§7.3.1).
//  4. Otherwise the version is 0.0.0-auto.<N> with N one more than the highest
//     N any row carries, or 0 when no row carries the form.
//
// Soft-deleted rows join the duplicate set and the N derivation, because
// restoring their layer (§8.4) serves them again and their keys still block
// an insert. A soft-deleted row supplies the reused version only under step
// 2: PutManifest restores a tombstoned row for the layer that contributed it,
// and with no served version left there is no newer row a revert could be
// mistaken for. While the layer still serves a version, comparing against any
// earlier row of the layer, rather than its latest one, would map a revert
// back to an older row while `latest` serves the newer one.
//
// A row the §4.6 no-inheritance rule retires is treated the same way. It
// joins the duplicate set and the N derivation, because it still occupies its
// (id, version) and its content hash. It never supplies the reused version,
// because no read path serves it: reusing it, or letting it outrank the served
// row as `latest`, would misreport a revert.
//
// assignVersion reads no store and no clock.
//
// Spec: §7.3.1, §4.7.6
func assignVersion(rows []store.ManifestRecord, layerID, hash string) (v string, duplicate bool) {
	var own, removed []version.Candidate
	ownHash := map[string]string{}
	maxN := -1
	for _, r := range rows {
		if r.Layer == layerID && r.DeletedAt == nil && !retired(r) {
			own = append(own, version.Candidate{Version: r.Version, IngestedAt: r.IngestedAt})
			ownHash[r.Version] = r.ContentHash
		}
		if r.Layer == layerID && r.DeletedAt != nil && !retired(r) && r.ContentHash == hash {
			removed = append(removed, version.Candidate{Version: r.Version, IngestedAt: r.IngestedAt})
		}
		if r.Layer == layerID && r.ContentHash == hash {
			duplicate = true
		}
		if n, ok := manifest.IsAutoVersion(r.Version); ok && n > maxN {
			maxN = n
		}
	}
	if latest, err := version.ResolveLatest(own); err == nil && ownHash[latest] == hash {
		return latest, false
	}
	if len(own) == 0 {
		if restored, err := version.ResolveLatest(removed); err == nil {
			return restored, false
		}
	}
	if duplicate {
		return "", true
	}
	return manifest.AutoVersion(maxN + 1), false
}

// autoVersionDuplicateRejection builds the §7.3.1 rejection of a skill whose
// assigned version would duplicate stored content, and logs identifiers only.
//
// Spec: §7.3.1
func autoVersionDuplicateRejection(tenantID, layerID, id string) *RejectedArtifact {
	log.Printf("ingest: tenant=%s layer=%s artifact=%s rejected: %s", tenantID, layerID, id, autoVersionDuplicateConstraint)
	return &RejectedArtifact{
		ArtifactID: id,
		Reason:     autoVersionDuplicateReason,
		Code:       layer.InvalidArtifactCode,
		Details:    map[string]any{"constraint": autoVersionDuplicateConstraint},
	}
}
