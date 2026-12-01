package layer

import "strings"

// Scope is one parsed fine-grained OAuth scope grant (§6.3.1). The wire
// form is "podium:<action>:<resource>[@<version>]", e.g.
// "podium:read:finance/*" or "podium:load:finance/ap/pay-invoice@1.x".
// A trailing "/*" on the resource makes the grant cover a subtree;
// otherwise it names one artifact or domain path exactly. The optional
// "@version" pin applies to load grants and is matched per ScopeMatchesVersion.
type Scope struct {
	Action  string // "read", "load", or "write"
	Path    string // resource path with any trailing "/*" stripped
	Version string // version pin without the leading "@", "" when absent
	Subtree bool   // true when the wire form ended in "/*"
}

// ScopeSet is the parsed set of a caller's "podium:*" scopes. Construct
// one with ParseScopes. The zero value narrows nothing.
type ScopeSet struct {
	scopes []Scope
	// active is set when any raw scope is in the "podium:" namespace,
	// whether or not it parsed into a grant in scopes.
	active bool
}

// scopePrefix opens every scope in the Podium namespace.
const scopePrefix = "podium:"

// ParseScopes parses the "podium:*" entries from raw scope strings (other
// scopes such as "openid" or "profile" are ignored). The returned set is
// used to intersect a caller's grants with layer visibility.
//
// A "podium:" scope that does not parse still activates narrowing and grants
// nothing, so a token whose only Podium scopes are malformed reaches no
// artifact. Dropping such a scope silently would leave the set inactive and
// hand the token the caller's whole visible surface, which is the widest
// reading of a credential its issuer meant to narrow. The namespace prefix is
// compared ignoring letter case for the same reason.
//
// Spec: §6.3.1
func ParseScopes(raw []string) ScopeSet {
	var set ScopeSet
	for _, s := range raw {
		if !inScopeNamespace(s) {
			continue
		}
		set.active = true
		if sc, ok := parseScope(s); ok {
			set.scopes = append(set.scopes, sc)
		}
	}
	return set
}

// inScopeNamespace reports whether s begins with the "podium:" prefix in any
// letter case.
func inScopeNamespace(s string) bool {
	return hasPrefixFold(s, scopePrefix)
}

// hasPrefixFold reports whether s begins with prefix, ignoring letter case.
func hasPrefixFold(s, prefix string) bool {
	return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
}

// layerQualifierPrefix opens a layer qualifier, a form the version part of a
// scope may not take.
const layerQualifierPrefix = "layer:"

// validScopeVersion reports whether ver, the text after the first "@" of a
// scope's resource, is a version pin a grant can carry.
//
// An empty pin would match every version, which widens the grant its issuer
// meant to pin. A pin that begins with "layer:" in any letter case reads as a
// layer qualifier, which scopes do not have. AllowsRead ignores the pin, so
// accepting such a scope would grant its resource in every layer the caller
// can see to a token its issuer meant to confine to one layer. A pin that
// holds a second "@" is ambiguous with the reference form
// "<id>@layer:<layer-ref>@<pin>", whose pin follows a second "@". Every
// other non-empty pin keeps its meaning, including the "1" and "*" forms
// ScopeMatchesVersion accepts.
//
// Spec: §6.3.1
func validScopeVersion(ver string) bool {
	return ver != "" && !hasPrefixFold(ver, layerQualifierPrefix) && !strings.Contains(ver, "@")
}

// parseScope parses a single "podium:<action>:<resource>[@version]" string.
// It returns ok=false for any scope outside the "podium:" namespace, with an
// unknown action, or whose resource or version pin does not parse. A version
// part that is a layer qualifier does not parse (see validScopeVersion).
//
// Spec: §6.3.1
func parseScope(s string) (Scope, bool) {
	if !strings.HasPrefix(s, scopePrefix) {
		return Scope{}, false
	}
	rest := s[len(scopePrefix):]
	action, resource, ok := strings.Cut(rest, ":")
	if !ok {
		return Scope{}, false
	}
	switch action {
	case "read", "load", "write":
	default:
		return Scope{}, false
	}
	path, ver, pinned := strings.Cut(resource, "@")
	if pinned && !validScopeVersion(ver) {
		return Scope{}, false
	}
	sc := Scope{Action: action, Version: ver}
	switch {
	case path == "*":
		// "podium:read:*" names the whole catalog.
		sc.Subtree = true
	case strings.HasSuffix(path, "/*"):
		// An empty prefix ("/*") would also name the whole catalog, under
		// a spelling the grammar does not give that meaning.
		sc.Path = strings.TrimSuffix(path, "/*")
		sc.Subtree = true
		if sc.Path == "" {
			return Scope{}, false
		}
	case path == "":
		return Scope{}, false
	default:
		sc.Path = path
	}
	return sc, true
}

// Active reports whether the caller presented any "podium:*" scope, parsed
// or not. When false, no narrowing applies and the caller keeps full layer
// visibility.
func (set ScopeSet) Active() bool { return set.active }

// AllowsRead reports whether the caller's scopes permit discovering
// artifactID. A read or a load grant both make a resource discoverable
// (you can see what you may load). When the set is inactive every
// resource is allowed.
func (set ScopeSet) AllowsRead(artifactID string) bool {
	if !set.Active() {
		return true
	}
	for _, sc := range set.scopes {
		if sc.Action != "read" && sc.Action != "load" {
			continue
		}
		if sc.matchesPath(artifactID) {
			return true
		}
	}
	return false
}

// ReadGrants returns the read and load grants of the set, the grants
// AllowsRead consults, so a caller can apply the same narrowing where it
// cannot call AllowsRead per artifact, such as in a store query. Active
// reports whether the narrowing applies: an active set with no read or load
// grant allows no artifact.
func (set ScopeSet) ReadGrants() []Scope {
	var out []Scope
	for _, sc := range set.scopes {
		if sc.Action == "read" || sc.Action == "load" {
			out = append(out, sc)
		}
	}
	return out
}

// AllowsLoad reports whether the caller's scopes permit loading artifactID
// at version. Only a load grant authorizes a load, and a grant carrying an
// "@version" pin must also match the resolved version. When the set is
// inactive every load is allowed.
func (set ScopeSet) AllowsLoad(artifactID, version string) bool {
	if !set.Active() {
		return true
	}
	for _, sc := range set.scopes {
		if sc.Action != "load" {
			continue
		}
		if !sc.matchesPath(artifactID) {
			continue
		}
		if sc.Version != "" && !ScopeMatchesVersion(sc.Version, version) {
			continue
		}
		return true
	}
	return false
}

// matchesPath reports whether sc covers the resource path id. A subtree
// grant matches the path itself and anything beneath it; a non-subtree
// grant matches the exact path.
func (sc Scope) matchesPath(id string) bool {
	if sc.Subtree {
		if sc.Path == "" {
			return true
		}
		if id == sc.Path {
			return true
		}
		return strings.HasPrefix(id, sc.Path+"/")
	}
	return id == sc.Path
}

// ScopeMatchesVersion reports whether a scope version pin matches a
// concrete version. The pin's dot-separated segments are compared
// left-to-right; an "x" or "*" segment in the pin matches any value in
// that position (so "1.x" matches "1.4.2" and "1.2.x" matches "1.2.9").
// A pin with fewer segments than the version matches when every pin
// segment matches its counterpart (so "1" matches "1.4.2"). A pin with
// more segments than the version does not match.
func ScopeMatchesVersion(pin, version string) bool {
	if pin == "" || pin == "x" || pin == "*" {
		return true
	}
	pinParts := strings.Split(pin, ".")
	verParts := strings.Split(version, ".")
	if len(pinParts) > len(verParts) {
		return false
	}
	for i, p := range pinParts {
		if p == "x" || p == "*" {
			continue
		}
		if p != verParts[i] {
			return false
		}
	}
	return true
}
