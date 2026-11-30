package identity

import (
	"fmt"
	"sort"
	"strings"
)

// IdpGroupMapping is the §6.3.1 adapter that rewrites the OIDC group
// claims carried in a token into the group names a layer's `groups:`
// filter declares. It exists for IdPs without SCIM: where SCIM pushes a
// (user_id → groups) directory registry-side, the group-mapping adapter
// instead reads the token's group claim and maps each value through a
// registry-side table (for example translating an Okta group OID like
// "00g1a2b3c4d5" to the friendly name "finance").
//
// Mapping is configured registry-side and applied to the verified
// identity before visibility evaluation. A group claim value that has no
// table entry passes through unchanged, so a deployment whose IdP already
// emits the layer group names keeps working without configuration (the
// direct pass-through matching the registry has always done). A strict
// mapping (WithStrict) drops such a value instead.
type IdpGroupMapping struct {
	table map[string]string
	// strict drops a claim value with no table entry rather than passing
	// it through.
	strict bool
}

// NewIdpGroupMapping returns a mapping backed by table (token group value
// → layer group name). A nil or empty table yields a mapping that passes
// every group through unchanged.
func NewIdpGroupMapping(table map[string]string) *IdpGroupMapping {
	t := make(map[string]string, len(table))
	for k, v := range table {
		if k == "" || v == "" {
			continue
		}
		t[k] = v
	}
	return &IdpGroupMapping{table: t}
}

// ParseIdpGroupMapping parses a "k=v,k2=v2" specification (the
// PODIUM_IDP_GROUP_MAPPING env-var form) into a mapping. Whitespace
// around keys and values is trimmed. An empty spec yields an empty
// (pass-through) mapping. A malformed entry (no "=") is an error so a
// misconfiguration surfaces at startup rather than silently dropping a
// mapping.
func ParseIdpGroupMapping(spec string) (*IdpGroupMapping, error) {
	table := map[string]string{}
	for _, entry := range strings.Split(spec, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		k, v, ok := strings.Cut(entry, "=")
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if !ok || k == "" || v == "" {
			return nil, fmt.Errorf("idp group mapping: malformed entry %q (want claim=group)", entry)
		}
		table[k] = v
	}
	return NewIdpGroupMapping(table), nil
}

// WithStrict returns a copy of m whose Map drops every claim value that has
// no table entry. A strict copy of a nil or empty mapping maps every value to
// nothing, and Empty reports false for it so a verifier applies it rather
// than passing the raw values through. A pass-through value is matched against `groups:` filters
// as written, so an IdP that lets a user or an application name its own
// group value can emit a value equal to a mapped group name; strict mode
// makes the table the only source of group names.
//
// Spec: §6.3.1, §13.12
func (m *IdpGroupMapping) WithStrict(strict bool) *IdpGroupMapping {
	out := &IdpGroupMapping{strict: strict}
	if m != nil {
		out.table = m.table
	}
	return out
}

// Strict reports whether Map drops claim values that have no table entry.
func (m *IdpGroupMapping) Strict() bool { return m != nil && m.strict }

// Empty reports whether the mapping has no entries and is not strict, in
// which case Map is the identity transform. A strict mapping with no entries
// is not empty: its Map drops every value, which fails closed.
func (m *IdpGroupMapping) Empty() bool { return m == nil || (len(m.table) == 0 && !m.strict) }

// Len returns the number of configured (claim → group) entries.
func (m *IdpGroupMapping) Len() int {
	if m == nil {
		return 0
	}
	return len(m.table)
}

// Map rewrites raw token group values through the table. Each value that
// has a table entry becomes the mapped layer group name; a value with no
// entry passes through unchanged, or is dropped when the mapping is strict.
// The result is deduplicated and ordered
// deterministically so visibility evaluation and audit records are stable.
func (m *IdpGroupMapping) Map(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	seen := map[string]bool{}
	for _, g := range raw {
		name := g
		if m != nil {
			mapped, ok := m.table[g]
			switch {
			case ok:
				name = mapped
			case m.strict:
				continue
			}
		}
		if name == "" {
			continue
		}
		seen[name] = true
	}
	if len(seen) == 0 {
		return nil
	}
	out := make([]string, 0, len(seen))
	for name := range seen {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}
