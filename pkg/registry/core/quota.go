package core

import (
	"context"
	"errors"
	"fmt"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/store"
)

// Quota usage scopes the §4.7.8 quota read reports in usage.scope.
const (
	// QuotaScopeTenant marks a usage figure that counts the whole tenant.
	QuotaScopeTenant = "tenant"
	// QuotaScopeVisible marks a usage figure that counts only the caller's
	// own visible view.
	QuotaScopeVisible = "visible"
)

// QuotaInfo carries the §4.7.8 quota envelope for one tenant: both
// the operator-configured limits and the current measured usage.
type QuotaInfo struct {
	TenantID string
	Limits   store.Quota
	// StorageBytes is the measured storage usage over Scope. For the tenant
	// scope it is the sum of frontmatter+body bytes across every manifest in
	// the tenant and the bytes of every stored attestation bundle (§4.7.11).
	// For the visible scope it is the sum over the manifests the caller can
	// read, with no bundle. v1 derives this from the manifest list on every
	// call; for large catalogs the operator should switch to an incremental
	// counter maintained on PutManifest.
	StorageBytes int64
	// Scope is QuotaScopeTenant or QuotaScopeVisible.
	Scope string
}

// Quota returns the quota envelope for the registry's tenant. tenantWide
// selects the tenant's usage, which only a tenant admin may read; otherwise the
// usage counts the manifests visible to id, because a tenant-wide figure moves
// when content lands in a layer id cannot see and would disclose its size and
// timing.
//
// Read-only and cheap for catalogs up to a few thousand artifacts;
// for larger catalogs, this should be replaced with an incremental
// counter (deferred until the bottleneck materializes).
//
// Spec: §4.7.8
func (r *Registry) Quota(ctx context.Context, id layer.Identity, tenantWide bool) (*QuotaInfo, error) {
	t, err := r.store.GetTenant(ctx, r.TenantFor(ctx))
	if errors.Is(err, store.ErrTenantNotFound) {
		return nil, fmt.Errorf("%w: quota: %v", ErrNotFound, err)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: quota: read the tenant: %v", ErrUnavailable, err)
	}
	out := &QuotaInfo{TenantID: t.ID, Limits: t.Quota}
	if !tenantWide {
		visible, err := r.visibleManifests(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("quota: list visible manifests: %w", err)
		}
		out.Scope = QuotaScopeVisible
		out.StorageBytes = manifestBytes(visible)
		return out, nil
	}
	manifests, err := r.store.ListManifests(ctx, r.TenantFor(ctx))
	if err != nil {
		return nil, fmt.Errorf("%w: quota: list manifests: %v", ErrUnavailable, err)
	}
	out.Scope = QuotaScopeTenant
	out.StorageBytes = manifestBytes(manifests)
	// Spec: §4.7.8, §4.7.11 (Attestation storage) — stored bundle bytes
	// count toward the tenant's storage usage.
	bundles, err := r.store.ListAttestations(ctx, r.TenantFor(ctx))
	if err != nil {
		return nil, fmt.Errorf("%w: quota: list attestations: %v", ErrUnavailable, err)
	}
	for _, b := range bundles {
		out.StorageBytes += int64(len(b.Bundle))
	}
	return out, nil
}

// manifestBytes sums the frontmatter and body bytes of ms.
func manifestBytes(ms []store.ManifestRecord) int64 {
	var n int64
	for _, m := range ms {
		n += int64(len(m.Frontmatter)) + int64(len(m.Body))
	}
	return n
}
