package core

import (
	"context"
	"errors"
	"fmt"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/store"
)

// ErrForbidden signals an admin-only operation invoked by a
// non-admin caller. Maps to auth.forbidden in §6.10 / §4.7.2.
var ErrForbidden = errors.New("auth.forbidden")

// AdminAuthorize verifies that id has the admin role for the
// registry's tenant before an admin operation proceeds. The §4.7.2
// admin grant table backs the check; in public mode, ErrForbidden
// is returned because public-mode deployments do not authenticate
// callers (so no caller can ever hold the admin role).
func (r *Registry) AdminAuthorize(ctx context.Context, id layer.Identity) error {
	if id.IsPublic || !id.IsAuthenticated || id.Sub == "" {
		return fmt.Errorf("%w: admin operations require an authenticated identity", ErrForbidden)
	}
	ok, err := r.store.IsAdmin(ctx, id.Sub, r.TenantFor(ctx))
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	if !ok {
		// Spec: §7.3.1 — the refusal names no tenant identifier; the caller
		// knows its own subject, and the tenant is the one the request routed to.
		return fmt.Errorf("%w: %s holds no admin grant in this tenant", ErrForbidden, id.Sub)
	}
	return nil
}

// GrantAdmin records an admin grant for userID in the tenant. The
// caller must already be an admin; the HTTP handler enforces this.
func (r *Registry) GrantAdmin(ctx context.Context, userID string) error {
	return r.store.GrantAdmin(ctx, store.AdminGrant{
		UserID: userID, OrgID: r.TenantFor(ctx),
	})
}

// RevokeAdmin removes the (userID, tenant) grant. Idempotent: a
// missing grant is a no-op (the underlying store treats it that
// way too).
func (r *Registry) RevokeAdmin(ctx context.Context, userID string) error {
	return r.store.RevokeAdmin(ctx, userID, r.TenantFor(ctx))
}

// EffectiveLayer is one entry in the result of ShowEffective. It reaches
// the wire under GET /v1/admin/show-effective, so the tags carry the
// §7.2.1 control-plane names.
type EffectiveLayer struct {
	LayerID string `json:"layer_id"`
	Visible bool   `json:"visible"`
	Reason  string `json:"reason"`
}

// ShowEffective returns the layer-by-layer visibility for a target
// identity. Each entry carries a human-readable Reason so the
// operator can see why a given layer is (or is not) in the user's
// view.
func (r *Registry) ShowEffective(ctx context.Context, target layer.Identity) ([]EffectiveLayer, error) {
	// spec: §4.6 / §4.7.2 — resolve the layer list per request so the admin
	// diagnostic reflects runtime-registered layers too.
	resolved := r.resolveLayers(ctx)
	groups := r.groupsFor(ctx)
	out := make([]EffectiveLayer, 0, len(resolved))
	for _, l := range resolved {
		visible := layer.VisibleWith(l, target, groups)
		// A caller the expander admits and the claim-only evaluation refuses was
		// admitted through the §6.3.1 directory rather than on the groups the
		// caller's credential carries. The re-evaluation runs on an admin
		// diagnostic over the tenant's layer list and is not on a read path.
		viaDirectory := visible && groups != nil && !layer.VisibleWith(l, target, nil)
		out = append(out, EffectiveLayer{
			LayerID: l.ID,
			Visible: visible,
			Reason:  visibilityReason(l, target, visible, viaDirectory),
		})
	}
	return out, nil
}

// visibilityReason returns a stable one-liner explaining why l is
// visible to id (or not). Operators grep for these in support
// conversations.
//
// The group arms are reported separately: a caller admitted on membership the
// registry resolved from the §6.3.1 directory was admitted on a different
// record from one admitted on the groups the caller's credential carries, and
// the two read as one answer to an operator who cannot tell them apart.
//
// Spec: §4.6 / §4.7.2 / §6.3.1
func visibilityReason(l layer.Layer, id layer.Identity, visible, viaDirectory bool) string {
	switch {
	case l.Visibility.Public:
		return "layer.public=true"
	case id.IsPublic && !visible:
		return "caller is anonymous; layer requires authentication"
	case l.Visibility.Organization && id.IsAuthenticated && visible:
		return "layer.organization=true and identity is authenticated"
	case viaDirectory:
		return "user matches layer.groups through the SCIM directory"
	case visible:
		return "user matches layer.users or layer.groups"
	default:
		return "user is not in layer.users or layer.groups"
	}
}
