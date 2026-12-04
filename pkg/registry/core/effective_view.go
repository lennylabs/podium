package core

import (
	"context"

	"github.com/lennylabs/podium/pkg/layer"
)

// EffectiveArtifact is one artifact in the caller's effective view,
// returned by EffectiveView. It carries the coordinates a consumer needs to
// load and materialize each artifact; the manifest body and bundled
// resources come from a follow-up load_artifact call.
type EffectiveArtifact struct {
	ID          string `json:"id"`
	Type        string `json:"type"`
	Version     string `json:"version"`
	Layer       string `json:"layer"`
	ContentHash string `json:"content_hash"`
	Deprecated  bool   `json:"deprecated"`
	// Overrides lists the layers below the serving layer in the caller's
	// resolution order that hold a copy of the ID, highest first, and is
	// absent when no layer is overridden.
	//
	// Spec: §7.5 (server-source sync manifest), §7.2 (Other response members)
	Overrides []string `json:"overrides,omitempty"`
}

// EffectiveView returns every artifact visible to id, one entry per
// canonical ID, sorted by ID: the serving layer's copy at its latest version
// (§4.6 Same-ID copies, §4.7.6), with the layers it overrides. Unlike
// SearchArtifacts it applies no relevance ranking and no top-K cap, so a
// consumer can enumerate the whole effective view in one pass. Visibility
// and §6.3.1 read-scope narrowing are applied exactly as every meta-tool
// does, via resolvedManifests, so a caller never sees an artifact in a layer
// it cannot read.
//
// spec: §2.2 — the registry "composes the caller's effective view from the
// configured layer list per OAuth identity, applies per-layer visibility";
// §7.5 — `podium sync` "reads the user's effective view from the registry."
// This is the server-source enumeration `podium sync` walks.
func (r *Registry) EffectiveView(ctx context.Context, id layer.Identity) ([]EffectiveArtifact, error) {
	res, err := r.resolvedManifests(ctx, id, selection{})
	if err != nil {
		return nil, err
	}
	out := make([]EffectiveArtifact, 0, len(res.ids))
	for _, artifactID := range res.ids {
		serving := res.copies[artifactID][0]
		m := pickLatest(serving.rows)
		out = append(out, EffectiveArtifact{
			ID:          m.ArtifactID,
			Type:        m.Type,
			Version:     m.Version,
			Layer:       m.Layer,
			ContentHash: m.ContentHash,
			Deprecated:  m.Deprecated,
			Overrides:   res.overrides(artifactID, serving.layer),
		})
	}
	return out, nil
}
