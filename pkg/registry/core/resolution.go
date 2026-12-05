package core

import (
	"context"
	"fmt"
	"sort"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/store"
)

// layerCopy is one layer's copy of an artifact ID in a caller's view: the
// servable rows of the ID that the layer holds, narrowed by the read scope.
type layerCopy struct {
	layer string
	rows  []store.ManifestRecord
}

// resolution is the caller's resolved view of a selection. copies holds, for
// each selected ID the view holds, the copies of the ID in the caller's
// resolution order, highest first, so copies[id][0] is the copy of the
// serving layer and the rest are the copies of the overridden layers. ids
// lists the IDs in ascending order.
type resolution struct {
	ids    []string
	copies map[string][]layerCopy
}

// rows returns the servable rows of every selected ID's serving layer, in
// ascending order of ID. This is the set every caller-facing read that names
// no layer resolves over: a row of an overridden copy is in none of it.
func (res resolution) rows() []store.ManifestRecord {
	n := 0
	for _, id := range res.ids {
		n += len(res.copies[id][0].rows)
	}
	out := make([]store.ManifestRecord, 0, n)
	for _, id := range res.ids {
		out = append(out, res.copies[id][0].rows...)
	}
	return out
}

// copyIn returns the rows of the copy that layerID holds of artifactID in the
// view, and whether the view holds such a copy.
func (res resolution) copyIn(artifactID, layerID string) ([]store.ManifestRecord, bool) {
	for _, c := range res.copies[artifactID] {
		if c.layer == layerID {
			return c.rows, true
		}
	}
	return nil, false
}

// overrides returns the layers below layerID in the caller's resolution order
// that hold a copy of artifactID, highest first: the §7.2 overrides member of
// a load that layerID serves. It is nil when no such layer exists. The empty
// layer, which holds the rows an earlier release stored with no layer, has no
// ID to name, so it is never listed: a member names an absent layer the way
// the layer member of a load served from that layer is absent.
//
// Spec: §4.6 (Same-ID copies), §7.2 (Other response members)
func (res resolution) overrides(artifactID, layerID string) []string {
	var out []string
	below := false
	for _, c := range res.copies[artifactID] {
		if below && c.layer != "" {
			out = append(out, c.layer)
		}
		if c.layer == layerID {
			below = true
		}
	}
	return out
}

// selection names what resolvedManifests resolves: one artifact ID, or every
// ID when artifactID is empty, in the caller's view or, under asAdmin, in the
// §4.7.2 admin diagnostic override's view of every layer. target is the
// audit target of the override.
type selection struct {
	artifactID string
	asAdmin    bool
	target     string
}

// resolvedManifests is the one producer of servable rows for every
// caller-facing read that names no layer: load_artifact at every pin, the
// bulk load, search_artifacts, load_domain and its counts, the catalog, the
// effective view and the sync manifest, the reverse-dependency index and its
// ranking signal, the usage, overlap, and coverage reports, the scope
// preview, and the visible-scope quota read. For each selected ID it groups
// the caller's servable rows by layer and orders the copies by the caller's
// resolution order, so the first copy is the serving layer's.
//
// The §4.7.2 override is authorized and audited before any row is read. A
// read scope narrows the rows before resolution, so it never moves the
// serving layer to another layer's copy of an ID it allows.
//
// Spec: §4.6 (Resolution order, Same-ID copies), §4.7.2, §6.3.1
func (r *Registry) resolvedManifests(ctx context.Context, id layer.Identity, sel selection) (resolution, error) {
	var (
		rows   []store.ManifestRecord
		layers []layer.Layer
	)
	if sel.asAdmin {
		if err := r.authorizeVisibilityOverride(ctx, id, sel.target); err != nil {
			return resolution{}, err
		}
		var err error
		if rows, err = r.overrideRows(ctx, id); err != nil {
			return resolution{}, err
		}
		layers = r.resolveLayers(ctx)
	} else {
		var err error
		if rows, layers, err = r.callerRows(ctx, id, sel.artifactID); err != nil {
			return resolution{}, err
		}
	}
	return resolve(rows, resolutionRanks(layers, id), sel.artifactID), nil
}

// callerRows returns the caller's servable rows, narrowed by its read scope,
// and the layers of its view. For one artifactID in a view that filters by
// layer it reads only that ID's rows of the caller's visible layers, through
// the per-layer key ranges, so the cost of a load does not grow with the rows
// of the tenant's other IDs or of the layers the caller cannot see (§13.4 Key
// migrations). Every other selection, and a view that bypasses layer
// filtering, which admits the rows of a layer the list does not name, reads
// the caller's whole view.
//
// Spec: §4.6 (Resolution order, Visibility), §6.3.1
func (r *Registry) callerRows(ctx context.Context, id layer.Identity, artifactID string) ([]store.ManifestRecord, []layer.Layer, error) {
	if artifactID != "" && !id.IsPublic {
		resolved := r.resolveLayers(ctx)
		if !r.unfiltered(resolved) {
			layers := layer.EffectiveLayersWith(resolved, id, r.groupsFor(ctx))
			ids := make([]string, len(layers))
			for i, l := range layers {
				ids[i] = l.ID
			}
			rows, err := r.store.ListManifestsInLayers(ctx, r.TenantFor(ctx), ids, artifactID)
			if err != nil {
				return nil, nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
			}
			return applyReadScope(r.servableRows(ctx, rows), layer.ParseScopes(id.Scopes)), layers, nil
		}
	}
	v, err := r.callerView(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	return v.rows, v.layers, nil
}

// overrideRows returns the rows a read under the §4.7.2 admin diagnostic
// override reads: every servable row of the tenant, of every layer, narrowed
// by the caller's read scope. The caller has already authorized the override.
//
// Spec: §4.7.2, §6.3.1
func (r *Registry) overrideRows(ctx context.Context, id layer.Identity) ([]store.ManifestRecord, error) {
	all, err := r.store.ListManifests(ctx, r.TenantFor(ctx))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	return applyReadScope(r.servableRows(ctx, all), layer.ParseScopes(id.Scopes)), nil
}

// visibleManifests returns the rows of every ID's serving layer in the
// caller's view: resolvedManifests over every ID.
func (r *Registry) visibleManifests(ctx context.Context, id layer.Identity) ([]store.ManifestRecord, error) {
	res, err := r.resolvedManifests(ctx, id, selection{})
	if err != nil {
		return nil, err
	}
	return res.rows(), nil
}

// resolve groups rows, which hold only the caller's servable rows, by ID and
// then by layer, keeps the IDs of artifactID alone when it is not empty, and
// orders each ID's copies by rank.
func resolve(rows []store.ManifestRecord, rank func(layerID string) layerRank, artifactID string) resolution {
	byID := map[string]map[string][]store.ManifestRecord{}
	for _, m := range rows {
		if artifactID != "" && m.ArtifactID != artifactID {
			continue
		}
		byLayer := byID[m.ArtifactID]
		if byLayer == nil {
			byLayer = map[string][]store.ManifestRecord{}
			byID[m.ArtifactID] = byLayer
		}
		byLayer[m.Layer] = append(byLayer[m.Layer], m)
	}
	res := resolution{ids: make([]string, 0, len(byID)), copies: make(map[string][]layerCopy, len(byID))}
	for artifact, byLayer := range byID {
		copies := make([]layerCopy, 0, len(byLayer))
		for l, rs := range byLayer {
			copies = append(copies, layerCopy{layer: l, rows: rs})
		}
		sort.Slice(copies, func(i, j int) bool { return rank(copies[i].layer).higher(rank(copies[j].layer)) })
		res.ids = append(res.ids, artifact)
		res.copies[artifact] = copies
	}
	sort.Strings(res.ids)
	return res
}

// lowestFirst returns the IDs of layers, the layers of the caller's view, in
// the caller's resolution order read from its lowest entry up: the order in
// which the reports that list the view's layers name them. For a caller who
// owns its user-defined layers and sees no other user's, this is the
// composition order of §4.6, admin-defined layers first.
//
// Spec: §4.6 (Resolution order), §3.5, §7.3.5, §8.7
func lowestFirst(layers []layer.Layer, id layer.Identity) []string {
	rank := resolutionRanks(layers, id)
	out := make([]string, len(layers))
	for i, l := range layers {
		out[i] = l.ID
	}
	sort.SliceStable(out, func(i, j int) bool { return rank(out[j]).higher(rank(out[i])) })
	return out
}

// Resolution groups of §4.6, highest first: the user-defined layers the caller
// owns, the admin-defined layers, every other user-defined layer, a layer the
// view holds rows of but the layer list does not name, and the empty layer.
const (
	groupOwned = iota
	groupAdmin
	groupOther
	groupUnlisted
	groupEmpty
)

// layerRank is a layer's place in a caller's resolution order: its group,
// then its precedence within the group, then its ID.
type layerRank struct {
	group      int
	precedence int
	id         string
}

// higher reports whether a ranks above b. Within a group the higher stored
// order ranks higher, and two layers of one order rank by ID compared byte by
// byte, the greater ID higher, so the order is total.
func (a layerRank) higher(b layerRank) bool {
	if a.group != b.group {
		return a.group < b.group
	}
	if a.precedence != b.precedence {
		return a.precedence > b.precedence
	}
	return a.id > b.id
}

// resolutionRanks returns the rank of each layer in the caller's §4.6
// resolution order over layers, the layers of the caller's view. A caller owns
// a user-defined layer when it has a verified subject equal to the layer's
// stored owner. A §4.6 bypass resolves every caller as anonymous-public, so
// under a bypass no caller owns a layer and every user-defined layer ranks
// below the admin-defined layers; the same holds for every user-defined layer
// of another user under the §4.7.2 override.
//
// A row whose layer the list does not name ranks below every listed layer.
// Only a bypass view and the override admit such rows: a registry whose store
// keeps no layer rows, and a row an earlier release stored with no layer,
// which is the empty layer and ranks last.
//
// Spec: §4.6 (Resolution order, Layers the caller does not own)
func resolutionRanks(layers []layer.Layer, id layer.Identity) func(layerID string) layerRank {
	subject := ""
	if id.IsAuthenticated && !id.IsPublic {
		subject = id.Sub
	}
	ranks := make(map[string]layerRank, len(layers))
	for _, l := range layers {
		g := groupAdmin
		if l.UserDefined {
			g = groupOther
			if subject != "" && l.Owner == subject {
				g = groupOwned
			}
		}
		ranks[l.ID] = layerRank{group: g, precedence: l.Precedence, id: l.ID}
	}
	return func(layerID string) layerRank {
		if rk, ok := ranks[layerID]; ok {
			return rk
		}
		if layerID == "" {
			return layerRank{group: groupEmpty}
		}
		return layerRank{group: groupUnlisted, id: layerID}
	}
}
