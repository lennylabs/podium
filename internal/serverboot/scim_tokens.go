package serverboot

import (
	"context"
	"fmt"
	"log"
	"slices"
	"strings"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/scim"
	"github.com/lennylabs/podium/pkg/store"
)

// parseSCIMTokens reads PODIUM_SCIM_TOKENS into the token-to-organization
// map the SCIM handler authenticates with. Each entry is trimmed and a blank
// entry is dropped. On a single-tenant registry an entry is a token, bound to
// soleTenant. On a multi-tenant registry an entry is `<org>=<token>`, split at
// its first `=`, because one directory per tenant needs every token to name
// the tenant it writes (§4.7.1). An entry without an organization, a token
// shorter than minSCIMTokenLen, and a token listed for two organizations
// refuse the start with config.invalid_scim_tokens. The error names the entry
// by position and never repeats a token, which is a credential.
//
// Spec: §4.7.1, §6.3.1, §13.12
func parseSCIMTokens(raw string, multiTenant bool, soleTenant string) (map[string]string, error) {
	tokens := map[string]string{}
	position := 0
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		position++
		if !multiTenant {
			tokens[entry] = soleTenant
			continue
		}
		org, tok, found := strings.Cut(entry, "=")
		org, tok = strings.TrimSpace(org), strings.TrimSpace(tok)
		if !found || org == "" || tok == "" {
			return nil, fmt.Errorf("config.invalid_scim_tokens: PODIUM_SCIM_TOKENS entry %d binds no tenant; on a multi-tenant registry each entry takes the form <org>=<token>, where <org> is an org ID or an org name", position)
		}
		// The floor catches a single-tenant base64 token such as
		// "dG9rZW4xMjM0NQ==", which the split reads as an organization and
		// the token "=". The message names neither half, because both are
		// the operator's token.
		if len(tok) < minSCIMTokenLen {
			return nil, fmt.Errorf("config.invalid_scim_tokens: PODIUM_SCIM_TOKENS entry %d carries a token shorter than %d characters; on a multi-tenant registry each entry takes the form <org>=<token>, and a bare token from a single-tenant configuration needs its organization", position, minSCIMTokenLen)
		}
		if bound, ok := tokens[tok]; ok && bound != org {
			return nil, fmt.Errorf("config.invalid_scim_tokens: PODIUM_SCIM_TOKENS entry %d lists a token that an earlier entry binds to organization %q; give each organization its own token", position, bound)
		}
		tokens[tok] = org
	}
	return tokens, nil
}

// minSCIMTokenLen is the shortest token a multi-tenant PODIUM_SCIM_TOKENS
// entry may carry.
//
// Spec: §6.3.1, §13.12
const minSCIMTokenLen = 16

// buildSCIMHandler returns a SCIM handler when PODIUM_SCIM_TOKENS lists at
// least one token, and nil otherwise; the registry then runs without an IdP
// push interface and the visibility evaluator matches groups via JWT claims
// only. On a multi-tenant registry the handler resolves each token's
// organization to a tenant at request time with resolve, as the per-request
// tenant selection resolves an organization value, so a tenant provisioned
// after the start is served. A start warns for each organization that names
// no active tenant at boot and does not refuse it. maxBody is the request
// body limit PODIUM_SCIM_MAX_BODY_BYTES sets.
//
// Spec: §4.7.1, §6.3.1, §13.12
func buildSCIMHandler(ctx context.Context, st scim.Store, raw string, multiTenant bool, soleTenant string, resolve func(context.Context, string) (store.Tenant, bool), maxBody int64) (*scim.Handler, error) {
	tokens, err := parseSCIMTokens(raw, multiTenant, soleTenant)
	if err != nil {
		return nil, err
	}
	if len(tokens) == 0 {
		return nil, nil
	}
	h := &scim.Handler{Store: st, Tokens: tokens, MaxBodyBytes: maxBody}
	if multiTenant {
		h.ResolveTenant = func(ctx context.Context, org string) (string, bool) {
			t, ok := resolve(ctx, org)
			return t.ID, ok
		}
		warnUnresolvedSCIMOrgs(ctx, tokens, resolve)
	}
	return h, nil
}

// warnUnresolvedSCIMOrgs logs each organization in tokens that names no
// active tenant now. A request with such a token is refused until an
// operator provisions the tenant, so the warning tells the operator which
// entry does nothing yet. It names the organization and never the token.
//
// Spec: §6.3.1, §13.12
func warnUnresolvedSCIMOrgs(ctx context.Context, tokens map[string]string, resolve func(context.Context, string) (store.Tenant, bool)) {
	orgs := make([]string, 0, len(tokens))
	for _, org := range tokens {
		if !slices.Contains(orgs, org) {
			orgs = append(orgs, org)
		}
	}
	slices.Sort(orgs)
	for _, org := range orgs {
		if _, ok := resolve(ctx, org); !ok {
			log.Printf("warning: PODIUM_SCIM_TOKENS binds a token to organization %q, which names no active tenant; the SCIM receiver refuses that token until the tenant is provisioned", org)
		}
	}
}

// scimDirectoryResolver returns the §4.6 group expander over st: the members
// of a group in the directory of the tenant the consumer resolved for the
// request. A failed read yields no members, which denies.
//
// Spec: §4.7.1, §6.3.1
func scimDirectoryResolver(st scim.Store) layer.DirectoryResolver {
	return func(ctx context.Context, tenant, group string) []string {
		members, err := st.MembersOf(ctx, tenant, group)
		if err != nil {
			return nil
		}
		return members
	}
}

// scimLegacyTenant is the tenant a SCIM store record that names no tenant
// loads into: the sole tenant on a single-tenant registry, and none on a
// multi-tenant registry, where scim.LoadFileStore then refuses the record
// because the identity provider that pushed it is unknown.
//
// Spec: §6.3.1, §13.12
func scimLegacyTenant(multiTenant bool, soleTenant string) string {
	if multiTenant {
		return ""
	}
	return soleTenant
}
