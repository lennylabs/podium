package vector

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
)

// DomainVersionPrefix starts the reserved version under which the projection
// embedding of a layer's DOMAIN.md is stored: "@domain:<layer>", with the
// domain path as the row's artifact ID.
//
// Spec: §4.7
const DomainVersionPrefix = "@domain:"

// LegacyDomainVersion is the version under which a release before per-layer
// DOMAIN.md vectors stored them. No search reads such a row, and the §13.4
// vector-keys-1 migration deletes it.
//
// Spec: §4.7, §13.4
const LegacyDomainVersion = "@domain"

// DomainLayer returns the layer a DOMAIN.md row's version names, and false for
// a version that names no per-layer DOMAIN.md row.
func DomainLayer(version string) (string, bool) {
	return strings.CutPrefix(version, DomainVersionPrefix)
}

// keyUUID returns the Qdrant point ID and the Weaviate object ID of the
// (tenant, layer, id, version) row: the first 16 bytes of the SHA-256 digest
// of the row's Pinecone ID, with the version nibble set to 8 and the variant
// bits set as RFC 9562 defines, in the 8-4-4-4-12 form. A cryptographic digest
// replaces the FNV-64 of earlier releases, whose collisions an author who
// chooses layer and artifact IDs could construct.
//
// Spec: §4.7 (Vector keys)
func keyUUID(tenantID, layerID, artifactID, version string) string {
	sum := sha256.Sum256([]byte(pineconeID(tenantID, layerID, artifactID, version)))
	b := sum[:16]
	b[6] = b[6]&0x0f | 0x80
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// OldIDs is the capability of a managed backend whose vector IDs the
// per-layer keys changed (Pinecone, Qdrant Cloud, and Weaviate Cloud). The
// old ID of a row is a function of the row's tenant, layer, artifact ID, and
// version alone: the layerless "<id>@<version>" on Pinecone and the FNV-64
// derivation of "<tenant>/<id>@<version>" on Qdrant and Weaviate. The §13.4
// vector-keys-1 drain moves each captured row's vector from its old ID to its
// new one, and every later write of the row under its new ID deletes the old.
//
// Spec: §4.7, §13.4 (Key migrations)
type OldIDs interface {
	// OldVector returns the vector stored under the row's old ID, or
	// ErrNotFound.
	OldVector(ctx context.Context, tenantID, layerID, artifactID, version string) ([]float32, error)
	// MoveVector writes vec under the row's new ID with its layer. It
	// accepts vec whatever the configured dimension, because a
	// self-embedding backend reports none and its stored vectors carry the
	// hosted model's dimension.
	MoveVector(ctx context.Context, tenantID, layerID, artifactID, version string, vec []float32) error
	// DeleteOldID deletes the vector under the row's old ID. A missing
	// vector is a no-op.
	DeleteOldID(ctx context.Context, tenantID, layerID, artifactID, version string) error
	// DomainOldIDs reports whether an earlier build wrote per-layer DOMAIN.md
	// vectors under IDs other than their new ones, so each DOMAIN.md
	// embedding write deletes the old ID. Pinecone already wrote them under
	// the prefixed ID that the new key keeps.
	DomainOldIDs() bool
}

// OldIDsOf returns v as an OldIDs backend when it implements the capability.
// Nil-safe.
func OldIDsOf(v Provider) (OldIDs, bool) {
	o, ok := v.(OldIDs)
	return o, ok
}

// OldVector fetches the vector under the layerless "<id>@<version>" ID.
func (p *Pinecone) OldVector(ctx context.Context, tenantID, _, artifactID, version string) ([]float32, error) {
	return p.fetchVector(ctx, tenantID, oldPineconeID(artifactID, version))
}

// MoveVector writes vec under the prefixed ID with its layer.
func (p *Pinecone) MoveVector(ctx context.Context, tenantID, layerID, artifactID, version string, vec []float32) error {
	return p.putVector(ctx, tenantID, layerID, artifactID, version, vec)
}

// DeleteOldID deletes the vector under the layerless "<id>@<version>" ID.
func (p *Pinecone) DeleteOldID(ctx context.Context, tenantID, _, artifactID, version string) error {
	return p.deleteIDs(ctx, tenantID, []string{oldPineconeID(artifactID, version)})
}

// DomainOldIDs is false: the per-layer DOMAIN.md vectors of earlier builds
// already carry the prefixed ID.
func (*Pinecone) DomainOldIDs() bool { return false }

// OldVector retrieves the vector of the FNV-64 point ID.
func (q *Qdrant) OldVector(ctx context.Context, tenantID, _, artifactID, version string) ([]float32, error) {
	return q.retrieveVector(ctx, oldPointID(tenantID, artifactID, version))
}

// MoveVector writes vec under the per-layer point ID with its layer.
func (q *Qdrant) MoveVector(ctx context.Context, tenantID, layerID, artifactID, version string, vec []float32) error {
	return q.putVector(ctx, tenantID, layerID, artifactID, version, vec)
}

// DeleteOldID deletes the point of the FNV-64 point ID.
func (q *Qdrant) DeleteOldID(ctx context.Context, tenantID, _, artifactID, version string) error {
	return q.deletePoints(ctx, []any{oldPointID(tenantID, artifactID, version)})
}

// DomainOldIDs is true: earlier builds wrote per-layer DOMAIN.md points under
// FNV-64 IDs.
func (*Qdrant) DomainOldIDs() bool { return true }

// OldVector reads the vector of the FNV-64 object ID.
func (w *Weaviate) OldVector(ctx context.Context, tenantID, _, artifactID, version string) ([]float32, error) {
	return w.objectVector(ctx, weaviateUUID(tenantID+"/"+artifactID+"@"+version))
}

// MoveVector writes vec under the per-layer object ID with its layer.
func (w *Weaviate) MoveVector(ctx context.Context, tenantID, layerID, artifactID, version string, vec []float32) error {
	return w.putVector(ctx, tenantID, layerID, artifactID, version, vec)
}

// DeleteOldID deletes the object of the FNV-64 object ID.
func (w *Weaviate) DeleteOldID(ctx context.Context, tenantID, _, artifactID, version string) error {
	return w.deleteObject(ctx, weaviateUUID(tenantID+"/"+artifactID+"@"+version))
}

// DomainOldIDs is true: earlier builds wrote per-layer DOMAIN.md objects under
// FNV-64 IDs.
func (*Weaviate) DomainOldIDs() bool { return true }
