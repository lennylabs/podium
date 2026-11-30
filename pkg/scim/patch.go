package scim

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
)

// patchOpSchema is the RFC 7644 §3.5.2 PatchOp message schema.
const patchOpSchema = "urn:ietf:params:scim:api:messages:2.0:PatchOp"

// patchError is a refusal of a PATCH request that maps to HTTP 400 and the
// RFC 7644 §3.12 scimType it carries.
type patchError struct {
	scimType string
	detail   string
}

func (e *patchError) Error() string { return "scim: patch: " + e.detail }

func errPatch(scimType, format string, args ...any) error {
	return &patchError{scimType: scimType, detail: fmt.Sprintf(format, args...)}
}

// patchRequest is the RFC 7644 §3.5.2 PatchOp body.
type patchRequest struct {
	Schemas    []string         `json:"schemas"`
	Operations []patchOperation `json:"Operations"`
}

// patchOperation is one entry of a PatchOp body. Value stays raw because its
// type depends on the op and the path.
type patchOperation struct {
	Op    string          `json:"op"`
	Path  string          `json:"path"`
	Value json.RawMessage `json:"value"`
}

// memberFilterPath matches the member path filter Okta sends to remove one
// member, `members[value eq "<id>"]`. Attribute names and the operator are
// case-insensitive (RFC 7644 §3.4.2.2, §3.10).
var memberFilterPath = regexp.MustCompile(`(?i)^members\[\s*value\s+eq\s+"([^"]*)"\s*\]$`)

// decodePatch parses a PatchOp body and normalizes each op to lower case.
// A body that does not parse, carries no operation, or names an unknown op is
// refused with invalidSyntax.
//
// Spec: §6.3.1
func decodePatch(r *http.Request) ([]patchOperation, error) {
	var req patchRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		return nil, errPatch("invalidSyntax", "body does not parse: %v", err)
	}
	if len(req.Operations) == 0 {
		return nil, errPatch("invalidSyntax", "no operation")
	}
	for i := range req.Operations {
		op := strings.ToLower(req.Operations[i].Op)
		switch op {
		case "add", "remove", "replace":
		default:
			return nil, errPatch("invalidSyntax", "unknown op %q", req.Operations[i].Op)
		}
		req.Operations[i].Op = op
		req.Operations[i].Path = strings.TrimSpace(req.Operations[i].Path)
	}
	return req.Operations, nil
}

// ----- Groups ------------------------------------------------------------

// applyGroupPatch applies ops in order to g and returns the result. It
// changes nothing it does not return, so a refusal leaves the stored group
// as it was.
//
// Spec: §6.3.1
func applyGroupPatch(g Group, ops []patchOperation) (Group, error) {
	for _, op := range ops {
		var err error
		g, err = applyGroupOp(g, op)
		if err != nil {
			return Group{}, err
		}
	}
	return g, nil
}

func applyGroupOp(g Group, op patchOperation) (Group, error) {
	op.Path = stripSchemaURN(op.Path, groupSchema)
	if op.Path == "" {
		return applyGroupValueObject(g, op)
	}
	if m := memberFilterPath.FindStringSubmatch(op.Path); m != nil {
		if op.Op != "remove" {
			return Group{}, errPatch("invalidPath", "%s is not supported on %q", op.Op, op.Path)
		}
		g.MemberIDs = removeMembers(g.MemberIDs, []string{m[1]})
		return g, nil
	}
	if strings.Contains(op.Path, "[") {
		return Group{}, errPatch("invalidPath", "unsupported filter path %q", op.Path)
	}
	switch strings.ToLower(op.Path) {
	case "members":
		return applyMembersOp(g, op)
	case "displayname":
		if op.Op == "remove" {
			return Group{}, errPatch("invalidValue", "displayName is required")
		}
		name, err := decodeString(op.Value, "displayName")
		if err != nil {
			return Group{}, err
		}
		g.DisplayName = name
	}
	// Any other path names an attribute the directory does not hold.
	return g, nil
}

// applyGroupValueObject applies an operation that carries no path: its value
// is an object of group attributes.
func applyGroupValueObject(g Group, op patchOperation) (Group, error) {
	if op.Op == "remove" {
		return Group{}, errPatch("noTarget", "remove requires a path")
	}
	attrs, err := decodeObject(op.Value)
	if err != nil {
		return Group{}, err
	}
	for name, raw := range attrs {
		switch strings.ToLower(stripSchemaURN(name, groupSchema)) {
		case "displayname":
			if g.DisplayName, err = decodeString(raw, "displayName"); err != nil {
				return Group{}, err
			}
		case "members":
			if g, err = applyMembersOp(g, patchOperation{Op: op.Op, Value: raw}); err != nil {
				return Group{}, err
			}
		}
	}
	return g, nil
}

// applyMembersOp applies an operation on the `members` attribute.
func applyMembersOp(g Group, op patchOperation) (Group, error) {
	if op.Op == "remove" && isAbsent(op.Value) {
		g.MemberIDs = nil
		return g, nil
	}
	ids, err := decodeMemberValues(op.Value)
	if err != nil {
		return Group{}, err
	}
	switch op.Op {
	case "add":
		for _, id := range ids {
			if !slices.Contains(g.MemberIDs, id) {
				g.MemberIDs = append(g.MemberIDs, id)
			}
		}
	case "replace":
		g.MemberIDs = nil
		for _, id := range ids {
			if !slices.Contains(g.MemberIDs, id) {
				g.MemberIDs = append(g.MemberIDs, id)
			}
		}
	case "remove":
		g.MemberIDs = removeMembers(g.MemberIDs, ids)
	}
	return g, nil
}

// decodeMemberValues reads a members value, a list of objects that each name
// a user by `value`. A single object is accepted as a list of one.
func decodeMemberValues(raw json.RawMessage) ([]string, error) {
	var list []scimGroupMember
	if err := json.Unmarshal(raw, &list); err != nil {
		var one scimGroupMember
		if err := json.Unmarshal(raw, &one); err != nil {
			return nil, errPatch("invalidValue", "members value is not a list of members")
		}
		list = []scimGroupMember{one}
	}
	ids := make([]string, 0, len(list))
	for _, m := range list {
		if m.Value == "" {
			return nil, errPatch("invalidValue", "a member carries no value")
		}
		ids = append(ids, m.Value)
	}
	return ids, nil
}

func removeMembers(members, drop []string) []string {
	return slices.DeleteFunc(members, func(id string) bool { return slices.Contains(drop, id) })
}

// ----- Users -------------------------------------------------------------

// applyUserPatch applies ops in order to u and returns the result.
//
// Spec: §6.3.1
func applyUserPatch(u User, ops []patchOperation) (User, error) {
	for _, op := range ops {
		var err error
		if op.Path == "" {
			u, err = applyUserValueObject(u, op)
		} else {
			u, err = applyUserAttr(u, op.Op, op.Path, op.Value)
		}
		if err != nil {
			return User{}, err
		}
	}
	return u, nil
}

func applyUserValueObject(u User, op patchOperation) (User, error) {
	if op.Op == "remove" {
		return User{}, errPatch("noTarget", "remove requires a path")
	}
	attrs, err := decodeObject(op.Value)
	if err != nil {
		return User{}, err
	}
	for name, raw := range attrs {
		if u, err = applyUserAttr(u, op.Op, name, raw); err != nil {
			return User{}, err
		}
	}
	return u, nil
}

// applyUserAttr applies one operation to the user attribute path names. A
// path the directory does not hold, such as name.givenName, changes nothing.
func applyUserAttr(u User, op, path string, raw json.RawMessage) (User, error) {
	attr := strings.ToLower(stripSchemaURN(path, userSchema))
	if strings.HasPrefix(attr, "emails") {
		return applyUserEmail(u, op, attr, raw)
	}
	if strings.Contains(attr, "[") {
		return User{}, errPatch("invalidPath", "unsupported filter path %q", path)
	}
	var err error
	switch attr {
	case "active":
		if op == "remove" {
			u.Active = false
			return u, nil
		}
		u.Active, err = decodeActive(raw)
	case "username":
		if op == "remove" {
			return User{}, errPatch("invalidValue", "userName is required")
		}
		u.UserName, err = decodeString(raw, "userName")
	case "externalid":
		if op == "remove" {
			u.ExternalID = ""
			return u, nil
		}
		u.ExternalID, err = decodeString(raw, "externalId")
	}
	if err != nil {
		return User{}, err
	}
	return u, nil
}

// applyUserEmail applies an operation whose path is `emails`, a filtered
// `emails[...]`, or either with a `.value` suffix. The directory holds one
// email, so every form sets or clears that one.
func applyUserEmail(u User, op, attr string, raw json.RawMessage) (User, error) {
	if op == "remove" {
		u.Email = ""
		return u, nil
	}
	if strings.HasSuffix(attr, ".value") {
		email, err := decodeString(raw, "emails.value")
		if err != nil {
			return User{}, err
		}
		u.Email = email
		return u, nil
	}
	var list []scimUserEmail
	if err := json.Unmarshal(raw, &list); err != nil {
		var one scimUserEmail
		if err := json.Unmarshal(raw, &one); err != nil {
			return User{}, errPatch("invalidValue", "emails value is not a list of emails")
		}
		list = []scimUserEmail{one}
	}
	u.Email = primaryEmail(list)
	return u, nil
}

// ----- value decoding ----------------------------------------------------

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

// isAbsent reports whether an operation carried no value.
func isAbsent(raw json.RawMessage) bool {
	v := strings.TrimSpace(string(raw))
	return v == "" || v == "null"
}

func decodeObject(raw json.RawMessage) (map[string]json.RawMessage, error) {
	var attrs map[string]json.RawMessage
	if err := json.Unmarshal(raw, &attrs); err != nil || attrs == nil {
		return nil, errPatch("invalidValue", "an operation without a path carries an object value")
	}
	return attrs, nil
}

func decodeString(raw json.RawMessage, attr string) (string, error) {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", errPatch("invalidValue", "%s is not a string", attr)
	}
	return s, nil
}

// decodeActive reads `active` as a JSON boolean or as the string "true" or
// "false" in any letter case, which is how Entra ID sends it in a PATCH.
func decodeActive(raw json.RawMessage) (bool, error) {
	var b bool
	if err := json.Unmarshal(raw, &b); err == nil {
		return b, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "true":
			return true, nil
		case "false":
			return false, nil
		}
	}
	return false, errPatch("invalidValue", "active is not a boolean")
}

// writePatchError answers a refused PATCH. A patchError carries its own
// scimType; any other error is a store refusal.
func writePatchError(w http.ResponseWriter, err error) {
	var pe *patchError
	if errors.As(err, &pe) {
		writeSCIMError(w, http.StatusBadRequest, pe.scimType, pe.Error())
		return
	}
	writeStoreError(w, err)
}
