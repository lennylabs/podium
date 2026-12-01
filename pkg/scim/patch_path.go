package scim

import (
	"encoding/json"
	"regexp"
	"strings"
)

// attrPath is a PATCH path split at its attribute: Attr is the attribute name
// in lower case, and Rest is the filter and sub-attribute that follow it,
// such as `[type eq "work"].value`, or empty.
type attrPath struct {
	Attr string
	Rest string
}

// memberValueFilter matches the member filter Okta sends to remove one
// member, `[value eq "<id>"]`, after the `members` attribute. Attribute
// names and the operator are case-insensitive (RFC 7644 §3.4.2.2, §3.10).
var memberValueFilter = regexp.MustCompile(`(?i)^\[\s*value\s+eq\s+"([^"]*)"\s*\]$`)

// parsePath splits path, after any core schema URN prefix, at the first `[`
// or `.`. A path whose brackets do not pair, that carries more than one
// filter, that has text after its filter other than a `.sub` attribute, or
// whose attribute name is empty is malformed and refused with invalidPath.
//
// Spec: §6.3.1
func parsePath(path, schema string) (attrPath, error) {
	p := stripSchemaURN(path, schema)
	// A path still qualified by a URN names an attribute of an extension
	// schema, such as the enterprise user's department, which the directory
	// does not hold. The URN itself carries dots ("2.0"), so it is not split.
	if len(p) >= 4 && strings.EqualFold(p[:4], "urn:") {
		return attrPath{Attr: strings.ToLower(p)}, nil
	}
	i := strings.IndexAny(p, "[.]")
	if i < 0 {
		return attrPath{Attr: strings.ToLower(p)}, nil
	}
	attr, rest := p[:i], p[i:]
	if attr == "" || !wellFormedRest(rest) {
		return attrPath{}, errPatch("invalidPath", "malformed path %q", path)
	}
	return attrPath{Attr: strings.ToLower(attr), Rest: rest}, nil
}

// heldUserAttrs and heldGroupAttrs are the attributes, after path parsing,
// that the directory stores for a user and for a group.
var (
	heldUserAttrs  = map[string]bool{"username": true, "externalid": true, "emails": true, "active": true}
	heldGroupAttrs = map[string]bool{"displayname": true, "members": true}
)

// wellFormedRest reports whether rest, the part of a path after its attribute
// name, is `.sub`, `[filter]`, or `[filter].sub`, with one pair of brackets
// and a non-empty filter and sub-attribute.
func wellFormedRest(rest string) bool {
	if strings.HasPrefix(rest, ".") {
		return len(rest) > 1 && !strings.ContainsAny(rest, "[]")
	}
	if !strings.HasPrefix(rest, "[") {
		return false
	}
	end := strings.Index(rest, "]")
	if end < 2 || strings.Contains(rest[1:end], "[") {
		return false
	}
	after := rest[end+1:]
	if after == "" {
		return true
	}
	return strings.HasPrefix(after, ".") && len(after) > 1 && !strings.ContainsAny(after, "[]")
}

// valueObjectAttrs decodes the value object of an operation without a path
// and refuses one whose keys name an attribute of held more than once, such
// as `active` and `ACTIVE`, `userName` and its schema-qualified form, or
// `emails` and `emails[type eq "work"].value`: Go iterates a map in random
// order, so the result of such a request would be undefined. Keys of
// attributes the directory does not hold change nothing in any order, so
// `name.givenName` with `name.familyName` is not compared.
//
// Spec: §6.3.1
func valueObjectAttrs(raw json.RawMessage, schema string, held map[string]bool) (map[string]json.RawMessage, error) {
	var attrs map[string]json.RawMessage
	if err := json.Unmarshal(raw, &attrs); err != nil || attrs == nil {
		return nil, errPatch("invalidValue", "an operation without a path carries an object value")
	}
	seen := make(map[string]string, len(attrs))
	for key := range attrs {
		// The attribute a key names comes from the same parsing a path
		// gets, so `emails` and `emails[type eq "work"].value` are one
		// attribute.
		p, err := parsePath(strings.TrimSpace(key), schema)
		if err != nil {
			return nil, err
		}
		norm := p.Attr
		if !held[norm] {
			continue
		}
		if other, dup := seen[norm]; dup {
			return nil, errPatch("invalidSyntax", "value object names one attribute twice: %q and %q", other, key)
		}
		seen[norm] = key
	}
	return attrs, nil
}

// stripSchemaURN removes the core schema URN prefix an attribute path may
// carry (RFC 7644 §3.10), such as
// `urn:ietf:params:scim:schemas:core:2.0:User:userName`, so the fully
// qualified form reaches the same attribute as the short one. An extension
// schema's attributes keep their prefix and match no attribute the directory
// holds.
func stripSchemaURN(path, schema string) string {
	prefix := schema + ":"
	if len(path) > len(prefix) && strings.EqualFold(path[:len(prefix)], prefix) {
		return path[len(prefix):]
	}
	return path
}
