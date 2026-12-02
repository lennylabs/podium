package store

import (
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/lennylabs/podium/pkg/spi"
)

// ErrInvalidOverlapRecord is returned by ReplaceOverlapRecords when the
// computation entry names no artifact, or a record is not owned by the
// computed copy or names a copy of the computed artifact's own ID as its
// peer, which a correct computation never produces.
var ErrInvalidOverlapRecord = &spi.Error{Code: "registry.invalid_argument", Message: "store: invalid overlap record"}

// ErrOverlapSuperseded is returned by ReplaceOverlapRecords when the stored
// computation entry of the copy is for another version and was computed
// after the given one. The call changes nothing. It is never reported to a
// client: the registry treats it as a computation that stored nothing.
var ErrOverlapSuperseded = errors.New("store: a later computation of another version is stored")

// supersededBy reports whether the stored entry prev of comp's copy
// supersedes comp: it is for another version and was computed after comp.
// The registry stamps a computation before it confirms its version is still
// served, so a computation of a newer version that stored after that
// confirmation carries the later time. The same version is never superseded,
// so two computations of one version both store, one after the other.
//
// Spec: §7.3.1
func supersededBy(prev, comp OverlapComputation) bool {
	return prev.Version != comp.Version && prev.ComputedAt.After(comp.ComputedAt)
}

// OverlapCopy names one copy of an artifact ID: the layer whose rows hold it
// and the ID. The §7.3.1 overlap records and computation entries are kept
// per copy.
//
// Spec: §7.3.1, §4.6 (Same-ID copies)
type OverlapCopy struct {
	Layer      string
	ArtifactID string
}

// OverlapRecord is one §7.3.1 semantic overlap record: the cosine similarity
// of the owner's embedding projection at OwnerVersion and the peer's at
// PeerVersion, under one embedding model, at the time it was computed. The
// check works per copy (§4.6 Same-ID copies): the owner is the copy, one
// layer's rows of an artifact ID, whose computation stored the record, and a
// record is keyed by the owner's layer and ID and the peer's layer and ID, so
// computing one copy never replaces a record that its peer or another copy of
// its own ID owns.
//
// Spec: §7.3.1
type OverlapRecord struct {
	TenantID string
	// OwnerLayer and PeerLayer are the layers whose rows hold the owner's and
	// the peer's version. The record is stored under them with the owner and
	// the peer (§13.4 Key migrations).
	OwnerLayer   string
	Owner        string
	OwnerVersion string
	PeerLayer    string
	Peer         string
	PeerVersion  string
	Similarity   float64
	// ModelID is the embedding model identifier the similarity was computed
	// under. A read reports the record only while it is the configured model.
	ModelID    string
	ComputedAt time.Time
}

// OwnerCopy returns the copy that owns r.
func (r OverlapRecord) OwnerCopy() OverlapCopy {
	return OverlapCopy{Layer: r.OwnerLayer, ArtifactID: r.Owner}
}

// PeerCopy returns the copy r names as its peer.
func (r OverlapRecord) PeerCopy() OverlapCopy {
	return OverlapCopy{Layer: r.PeerLayer, ArtifactID: r.Peer}
}

// OverlapComputation is the §7.3.1 computation entry of one copy: the
// version and the model of its last successful computation. The sweep reads
// it to tell a current copy whose computation found no peer, and so owns no
// record, from one that was never computed.
//
// Spec: §7.3.1
type OverlapComputation struct {
	TenantID string
	// Layer is the layer whose row holds the computed version. The entry is
	// keyed by it with the artifact, so each copy keeps its own entry.
	Layer      string
	ArtifactID string
	Version    string
	ModelID    string
	ComputedAt time.Time
}

// Copy returns the copy that c computed.
func (c OverlapComputation) Copy() OverlapCopy {
	return OverlapCopy{Layer: c.Layer, ArtifactID: c.ArtifactID}
}

// overlapKey is the key one stored record is kept under: the owner's copy and
// the peer's copy.
type overlapKey struct {
	owner, peer OverlapCopy
}

// key returns the key r is stored under.
func (r OverlapRecord) key() overlapKey {
	return overlapKey{owner: r.OwnerCopy(), peer: r.PeerCopy()}
}

// normalizeOverlapComputation validates one computation's entry and records
// and returns them in canonical form: TenantID set to tenantID, times in UTC,
// and one record per peer copy, the last given winning, ordered by peer. A
// record must be owned by the computed copy and name a peer of another ID,
// because a computation never names a copy of its own ID (§7.3.1). Every
// backend applies it, so the backends store the same rows.
func normalizeOverlapComputation(tenantID string, comp OverlapComputation, recs []OverlapRecord) (OverlapComputation, []OverlapRecord, error) {
	if comp.ArtifactID == "" {
		return comp, nil, fmt.Errorf("%w: a computation entry names no artifact", ErrInvalidOverlapRecord)
	}
	comp.TenantID = tenantID
	comp.ComputedAt = comp.ComputedAt.UTC()
	byPeer := map[OverlapCopy]OverlapRecord{}
	for _, r := range recs {
		if r.OwnerCopy() != comp.Copy() || r.Peer == "" || r.Peer == r.Owner {
			return comp, nil, fmt.Errorf("%w: owner %s of layer %q and peer %s from a computation of %s of layer %q",
				ErrInvalidOverlapRecord, r.Owner, r.OwnerLayer, r.Peer, comp.ArtifactID, comp.Layer)
		}
		r.TenantID = tenantID
		r.ComputedAt = r.ComputedAt.UTC()
		byPeer[r.PeerCopy()] = r
	}
	out := make([]OverlapRecord, 0, len(byPeer))
	for _, r := range byPeer {
		out = append(out, r)
	}
	sortOverlapRecords(out)
	return comp, out, nil
}

// sortOverlapRecords orders records by owner, then peer, then the owner's
// layer and the peer's layer, the order ListOverlapRecords returns on every
// backend.
func sortOverlapRecords(recs []OverlapRecord) {
	sort.Slice(recs, func(i, j int) bool {
		a, b := recs[i], recs[j]
		switch {
		case a.Owner != b.Owner:
			return a.Owner < b.Owner
		case a.Peer != b.Peer:
			return a.Peer < b.Peer
		case a.OwnerLayer != b.OwnerLayer:
			return a.OwnerLayer < b.OwnerLayer
		}
		return a.PeerLayer < b.PeerLayer
	})
}

// sortOverlapComputations orders entries by artifact and then layer, the
// order ListOverlapComputations returns on every backend.
func sortOverlapComputations(entries []OverlapComputation) {
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].ArtifactID != entries[j].ArtifactID {
			return entries[i].ArtifactID < entries[j].ArtifactID
		}
		return entries[i].Layer < entries[j].Layer
	})
}
