package layer

import "context"

// DirectoryResolver expands a group against the §6.3.1 SCIM directory of one
// tenant. Each tenant has its own directory (§4.7.1), so a resolver that took
// only the group name would expand every tenant's `groups:` filters against
// one directory, and a group that one tenant's identity provider pushed would
// grant another tenant's layers. A consumer binds it to the tenant a request
// resolves to with For and hands the result to VisibleWith. ctx bounds the
// directory read. A resolver reports a failed read as no members, which
// denies.
//
// Spec: §4.7.1, §6.3.1
type DirectoryResolver func(ctx context.Context, tenant, group string) []string

// For returns the GroupResolver that expands groups against tenant's
// directory, or nil, the claim-only path, when d is nil or the request
// resolved to no tenant. A request routed to no tenant expands no group
// against any directory.
//
// Spec: §6.3.1
func (d DirectoryResolver) For(ctx context.Context, tenant string) GroupResolver {
	if d == nil || tenant == "" {
		return nil
	}
	return func(group string) []string { return d(ctx, tenant, group) }
}
