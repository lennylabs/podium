package server

import (
	"context"
	"fmt"

	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/sign"
	"github.com/lennylabs/podium/pkg/version"
)

// WithDeliverySigner installs the registry-managed key that signs every served
// §4.7.10 delivery hash. handleLoadArtifact and loadOneForBatch read the one
// instance this sets, so the single-load and the batch paths cannot serve
// differently-attested records. A nil signer serves each delivery hash with an
// empty delivery signature.
func WithDeliverySigner(p sign.Provider) Option {
	return func(s *Server) { s.deliverySigner = p }
}

// deliveryRecordOf builds the §4.7.10 delivery record of an admitted load
// result in the record version the registry serves, 3 or 4. Every value is
// the one the response serves before the manifest-body channel moves the
// document out of line, and each resource contributes the content hash its
// ref carries rather than its body. The record also frames the serving
// layer, the content digest, and each resource content digest, which
// admission computed from the bytes it read, so composing the record reads
// nothing from object storage beyond the admission check.
//
// Spec: §4.7.10.
func deliveryRecordOf(res *core.LoadArtifactResult, recordVersion int) version.DeliveryRecord {
	rec := version.DeliveryRecord{
		RecordVersion:    recordVersion,
		ID:               res.ID,
		Layer:            res.Layer,
		Version:          res.Version,
		Type:             res.Type,
		ContentHash:      res.ContentHash,
		Sensitivity:      res.Sensitivity,
		ArtifactRevision: res.ArtifactRevision,
		Frontmatter:      string(res.Frontmatter),
		ManifestBody:     res.ManifestBody,
		SkillRaw:         string(res.SkillRaw),
		Resources:        make(map[string]string, len(res.Resources)),
	}
	rec.ContentDigest = res.ContentDigest
	rec.ResourceDigests = make(map[string]string, len(res.Resources))
	for _, ref := range res.Resources {
		rec.Resources[ref.Path] = ref.ContentHash
		rec.ResourceDigests[ref.Path] = res.ResourceDigests[ref.Path]
	}
	return rec
}

// servedRecordVersion returns the record version this registry serves to
// every request: version 4 when the delivery signer is an ML-DSA-87 key,
// whose signature only a version 4 envelope carries, and version 3 otherwise,
// a registry without a delivery signer included.
//
// Spec: §4.7.10 (Record version negotiation), §7.2 (Delivery record version)
func (s *Server) servedRecordVersion() int {
	return version.ServedRecordVersion(s.signsWithMLDSA87())
}

// signsWithMLDSA87 reports whether the delivery signer is an ML-DSA-87 key.
// Only a provider that reports its signing algorithm can be one; a nil signer
// and any other provider sign no version 4 envelope.
func (s *Server) signsWithMLDSA87() bool {
	k, ok := s.deliverySigner.(interface{ SigningAlgorithm() sign.Algorithm })
	return ok && k.SigningAlgorithm() == sign.AlgorithmMLDSA87
}

// attestDelivery returns the delivery hash of res in the record version the
// request selected and, under a configured signer, its signature. It runs only
// over a result core.LoadArtifact admitted, so the registry countersigns only
// rows §13.4 stored-row admission passed.
//
// Spec: §4.7.10.
func (s *Server) attestDelivery(ctx context.Context, res *core.LoadArtifactResult, recordVersion int) (hash, signature string, err error) {
	hash = version.DeliveryHash(deliveryRecordOf(res, recordVersion))
	if s.deliverySigner == nil {
		return hash, "", nil
	}
	signature, err = s.deliverySigner.Sign(ctx, hash)
	if err != nil {
		return "", "", fmt.Errorf("sign delivery hash for %s: %w", res.ID, err)
	}
	return hash, signature, nil
}
