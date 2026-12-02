package scim

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
)

// Handler is the SCIM HTTP front-end. Mount under /scim/v2/.
//
// Routes:
//
//	GET    /Users[/{id}]
//	POST   /Users
//	PUT    /Users/{id}
//	PATCH  /Users/{id}
//	DELETE /Users/{id}
//	GET    /Groups[/{id}]
//	POST   /Groups
//	PUT    /Groups/{id}
//	PATCH  /Groups/{id}
//	DELETE /Groups/{id}
//
// Auth: a bearer token from Tokens, which also selects the tenant whose
// directory the request acts on (§4.7.1, §6.3.1).
type Handler struct {
	Store Store
	// Tokens maps each accepted bearer token to the organization it acts
	// for. A request that presents no listed token is refused.
	Tokens map[string]string
	// ResolveTenant maps a token's organization to the ID of an active
	// tenant, reporting false when none exists. A multi-tenant registry
	// resolves an org ID or an org-name alias here at request time, so a
	// tenant provisioned after the start is served. Nil means the
	// organization value is the tenant ID, which is how a single-tenant
	// registry binds every token to its sole tenant.
	ResolveTenant func(ctx context.Context, org string) (string, bool)
	// MaxBodyBytes is the largest request body the handler reads. Zero or a
	// negative value means DefaultMaxBodyBytes, so the handler never reads an
	// unbounded body.
	MaxBodyBytes int64
}

// DefaultMaxBodyBytes is the request body limit of a handler whose
// MaxBodyBytes is unset, and the default of PODIUM_SCIM_MAX_BODY_BYTES. A
// limit bounds the work one request can make the receiver do while it holds
// the directory: a PATCH that adds members is linear in its body.
//
// Spec: §6.3.1, §13.12
const DefaultMaxBodyBytes int64 = 1 << 20

// errBodyTooLarge reports a request body over the handler's limit. It is
// answered with 413.
var errBodyTooLarge = errors.New("scim: request body exceeds the receiver's limit")

// errRead is the detail of a read the metadata store failed. It is fixed
// because the store's error can name the database host or a schema.
var errRead = errors.New("scim: the directory could not be read")

// writeReadError answers a failed read of a user, a group, or a list of
// either: a missing resource is 404, and any other failure is 500 with no
// error type and a detail that does not describe the store. The Directory
// has already logged the store's error.
//
// Spec: §6.3.1, §6.10 (Internal failures)
func writeReadError(w http.ResponseWriter, err error) {
	if errors.Is(err, ErrNotFound) {
		writeSCIMError(w, http.StatusNotFound, "", ErrNotFound.Error())
		return
	}
	writeSCIMError(w, http.StatusInternalServerError, "", errRead.Error())
}

// decodeBody decodes the request body into v. A body over the limit
// ServeHTTP installed is reported as errBodyTooLarge.
func decodeBody(r *http.Request, v any) error {
	err := json.NewDecoder(r.Body).Decode(v)
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return errBodyTooLarge
	}
	return err
}

// writeDecodeError answers a create or replace body that could not be read.
func writeDecodeError(w http.ResponseWriter, err error) {
	if errors.Is(err, errBodyTooLarge) {
		writeStoreError(w, err)
		return
	}
	writeSCIMError(w, http.StatusBadRequest, "invalidValue", err.Error())
}

func (h *Handler) maxBody() int64 {
	if h.MaxBodyBytes > 0 {
		return h.MaxBodyBytes
	}
	return DefaultMaxBodyBytes
}

// Core schema URNs of the resources the receiver serves (RFC 7643 §8.7.1).
const (
	userSchema  = "urn:ietf:params:scim:schemas:core:2.0:User"
	groupSchema = "urn:ietf:params:scim:schemas:core:2.0:Group"
)

// scimError serializes the SCIM-conformant error envelope IdPs
// expect (RFC 7644 §3.12).
type scimError struct {
	Schemas  []string `json:"schemas"`
	Detail   string   `json:"detail"`
	Status   string   `json:"status"`
	SCIMType string   `json:"scimType,omitempty"`
}

func writeSCIMError(w http.ResponseWriter, status int, scimType, detail string) {
	w.Header().Set("Content-Type", "application/scim+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(scimError{
		Schemas:  []string{"urn:ietf:params:scim:api:messages:2.0:Error"},
		Detail:   detail,
		Status:   fmt.Sprintf("%d", status),
		SCIMType: scimType,
	})
}

// Handler implements http.Handler.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.authenticate(r)
	if !ok {
		writeSCIMError(w, http.StatusUnauthorized, "", "missing or invalid bearer token")
		return
	}
	// Spec: §6.3.1 — a body over the limit is refused with 413.
	r.Body = http.MaxBytesReader(w, r.Body, h.maxBody())
	path := strings.TrimPrefix(r.URL.Path, "/scim/v2")
	switch {
	case strings.HasPrefix(path, "/Users"):
		h.routeUsers(w, r, tenant, strings.TrimPrefix(path, "/Users"))
	case strings.HasPrefix(path, "/Groups"):
		h.routeGroups(w, r, tenant, strings.TrimPrefix(path, "/Groups"))
	case path == "/ServiceProviderConfig":
		writeSCIMError(w, http.StatusNotImplemented, "", "not implemented")
	default:
		writeSCIMError(w, http.StatusNotFound, "", "no such SCIM endpoint: "+path)
	}
}

// authenticate returns the tenant the request's bearer token is bound to.
// RFC 7644 leaves the auth scheme to the deployment; bearer is the common
// choice. A request without a listed token, and a token whose organization
// resolves to no active tenant, are refused: the directory a request acts on
// comes from its token alone, so a request that cannot name one acts on none.
// The token is compared to every listed token in constant time.
//
// Spec: §4.7.1, §6.3.1
func (h *Handler) authenticate(r *http.Request) (string, bool) {
	auth := r.Header.Get("Authorization")
	tok, found := strings.CutPrefix(auth, "Bearer ")
	if !found || tok == "" {
		return "", false
	}
	org, ok := h.tokenOrg(tok)
	if !ok {
		return "", false
	}
	if h.ResolveTenant == nil {
		return org, org != ""
	}
	tenant, ok := h.ResolveTenant(r.Context(), org)
	if !ok {
		log.Printf("scim: refused a request whose token is bound to organization %q, which names no active tenant", org)
		return "", false
	}
	return tenant, tenant != ""
}

// tokenOrg returns the organization tok is bound to. Every listed token is
// compared, so the time taken does not reveal which listed token shares a
// prefix with tok.
func (h *Handler) tokenOrg(tok string) (string, bool) {
	var org string
	var ok bool
	for listed, o := range h.Tokens {
		if subtle.ConstantTimeCompare([]byte(listed), []byte(tok)) == 1 {
			org, ok = o, true
		}
	}
	return org, ok
}

func (h *Handler) routeUsers(w http.ResponseWriter, r *http.Request, tenant, suffix string) {
	suffix = strings.TrimPrefix(suffix, "/")
	switch {
	case suffix == "" && r.Method == http.MethodGet:
		h.listUsers(w, r, tenant)
	case suffix == "" && r.Method == http.MethodPost:
		h.createUser(w, r, tenant)
	case suffix != "" && r.Method == http.MethodGet:
		h.getUser(w, r, tenant, suffix)
	case suffix != "" && r.Method == http.MethodPut:
		h.replaceUser(w, r, tenant, suffix)
	case suffix != "" && r.Method == http.MethodPatch:
		h.patchUser(w, r, tenant, suffix)
	case suffix != "" && r.Method == http.MethodDelete:
		h.deleteUser(w, r, tenant, suffix)
	default:
		writeSCIMError(w, http.StatusMethodNotAllowed, "", "method not allowed")
	}
}

func (h *Handler) routeGroups(w http.ResponseWriter, r *http.Request, tenant, suffix string) {
	suffix = strings.TrimPrefix(suffix, "/")
	switch {
	case suffix == "" && r.Method == http.MethodGet:
		h.listGroups(w, r, tenant)
	case suffix == "" && r.Method == http.MethodPost:
		h.createGroup(w, r, tenant)
	case suffix != "" && r.Method == http.MethodGet:
		h.getGroup(w, r, tenant, suffix)
	case suffix != "" && r.Method == http.MethodPut:
		h.replaceGroup(w, r, tenant, suffix)
	case suffix != "" && r.Method == http.MethodPatch:
		h.patchGroup(w, r, tenant, suffix)
	case suffix != "" && r.Method == http.MethodDelete:
		h.deleteGroup(w, r, tenant, suffix)
	default:
		writeSCIMError(w, http.StatusMethodNotAllowed, "", "method not allowed")
	}
}

// ----- Users -------------------------------------------------------------

// scimUser is the wire form of a user. Active is a pointer so a body that
// omits it is told apart from one that sends false.
type scimUser struct {
	Schemas    []string        `json:"schemas"`
	ID         string          `json:"id,omitempty"`
	ExternalID string          `json:"externalId,omitempty"`
	UserName   string          `json:"userName"`
	Active     *bool           `json:"active,omitempty"`
	Emails     []scimUserEmail `json:"emails,omitempty"`
}

type scimUserEmail struct {
	Value   string `json:"value"`
	Primary bool   `json:"primary,omitempty"`
}

func userToSCIM(u User) scimUser {
	active := u.Active
	out := scimUser{
		Schemas:    []string{userSchema},
		ID:         u.ID,
		ExternalID: u.ExternalID,
		UserName:   u.UserName,
		Active:     &active,
	}
	if u.Email != "" {
		out.Emails = []scimUserEmail{{Value: u.Email, Primary: true}}
	}
	return out
}

// scimToUser converts a create or replace body. A body that omits `active`
// stores it as true, because the group expansion skips an inactive user and
// RFC 7643 leaves the default to the service provider.
//
// Spec: §6.3.1
func scimToUser(s scimUser) User {
	return User{
		ID: s.ID, ExternalID: s.ExternalID, UserName: s.UserName,
		Active: s.Active == nil || *s.Active,
		Email:  primaryEmail(s.Emails),
	}
}

// primaryEmail returns the email marked primary, or the first one when none
// is marked.
func primaryEmail(emails []scimUserEmail) string {
	out := ""
	for _, e := range emails {
		if e.Primary || out == "" {
			out = e.Value
		}
	}
	return out
}

func (h *Handler) createUser(w http.ResponseWriter, r *http.Request, tenant string) {
	var s scimUser
	if err := decodeBody(r, &s); err != nil {
		writeDecodeError(w, err)
		return
	}
	// Spec: §6.3.1 — the receiver assigns the id (RFC 7643 §3.1), so an id
	// the request body carries is dropped rather than stored.
	u := scimToUser(s)
	u.ID = ""
	created, err := h.Store.CreateUser(r.Context(), tenant, u)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeSCIMResponse(w, http.StatusCreated, userToSCIM(created))
}

func (h *Handler) getUser(w http.ResponseWriter, r *http.Request, tenant, id string) {
	u, err := h.Store.GetUser(r.Context(), tenant, id)
	if err != nil {
		writeReadError(w, err)
		return
	}
	writeSCIMResponse(w, http.StatusOK, userToSCIM(u))
}

func (h *Handler) listUsers(w http.ResponseWriter, r *http.Request, tenant string) {
	filter, err := parseFilter(r.URL.Query().Get("filter"))
	if err != nil {
		writeSCIMError(w, http.StatusBadRequest, "invalidFilter", err.Error())
		return
	}
	users, err := h.Store.ListUsers(r.Context(), tenant, filter)
	if err != nil {
		writeReadError(w, err)
		return
	}
	out := make([]scimUser, len(users))
	for i, u := range users {
		out[i] = userToSCIM(u)
	}
	writeSCIMResponse(w, http.StatusOK, scimList(out))
}

func (h *Handler) replaceUser(w http.ResponseWriter, r *http.Request, tenant, id string) {
	var s scimUser
	if err := decodeBody(r, &s); err != nil {
		writeDecodeError(w, err)
		return
	}
	// Spec: §6.3.1 — a PUT that omits active keeps the stored value, so it
	// never reactivates a user an earlier request deactivated. The replace
	// runs as a patch so the stored value is read and kept under one lock.
	updated, err := h.Store.PatchUser(r.Context(), tenant, id, func(stored User) (User, error) {
		next := scimToUser(s)
		if s.Active == nil {
			next.Active = stored.Active
		}
		return next, nil
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeSCIMResponse(w, http.StatusOK, userToSCIM(updated))
}

// patchUser applies an RFC 7644 §3.5.2 PatchOp body to one user. Every
// operation applies to one copy inside the store's write, so a refused
// request changes nothing.
//
// Spec: §6.3.1
func (h *Handler) patchUser(w http.ResponseWriter, r *http.Request, tenant, id string) {
	ops, err := decodePatch(r)
	if err != nil {
		writePatchError(w, err)
		return
	}
	updated, err := h.Store.PatchUser(r.Context(), tenant, id, func(u User) (User, error) {
		return applyUserPatch(u, ops)
	})
	if err != nil {
		writePatchError(w, err)
		return
	}
	writeSCIMResponse(w, http.StatusOK, userToSCIM(updated))
}

func (h *Handler) deleteUser(w http.ResponseWriter, r *http.Request, tenant, id string) {
	if err := h.Store.DeleteUser(r.Context(), tenant, id); err != nil {
		writeStoreError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ----- Groups ------------------------------------------------------------

type scimGroup struct {
	Schemas     []string          `json:"schemas"`
	ID          string            `json:"id,omitempty"`
	DisplayName string            `json:"displayName"`
	Members     []scimGroupMember `json:"members,omitempty"`
}

type scimGroupMember struct {
	Value string `json:"value"`
	Type  string `json:"type,omitempty"`
}

func groupToSCIM(g Group) scimGroup {
	members := make([]scimGroupMember, 0, len(g.MemberIDs))
	for _, m := range g.MemberIDs {
		members = append(members, scimGroupMember{Value: m, Type: "User"})
	}
	return scimGroup{
		Schemas:     []string{groupSchema},
		ID:          g.ID,
		DisplayName: g.DisplayName,
		Members:     members,
	}
}

func scimToGroup(s scimGroup) Group {
	ids := make([]string, 0, len(s.Members))
	for _, m := range s.Members {
		ids = append(ids, m.Value)
	}
	return Group{ID: s.ID, DisplayName: s.DisplayName, MemberIDs: ids}
}

func (h *Handler) createGroup(w http.ResponseWriter, r *http.Request, tenant string) {
	var s scimGroup
	if err := decodeBody(r, &s); err != nil {
		writeDecodeError(w, err)
		return
	}
	// Spec: §6.3.1 — the receiver assigns the id (RFC 7643 §3.1).
	g := scimToGroup(s)
	g.ID = ""
	created, err := h.Store.CreateGroup(r.Context(), tenant, g)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeSCIMResponse(w, http.StatusCreated, groupToSCIM(created))
}

func (h *Handler) getGroup(w http.ResponseWriter, r *http.Request, tenant, id string) {
	g, err := h.Store.GetGroup(r.Context(), tenant, id)
	if err != nil {
		writeReadError(w, err)
		return
	}
	writeSCIMResponse(w, http.StatusOK, groupToSCIM(g))
}

func (h *Handler) listGroups(w http.ResponseWriter, r *http.Request, tenant string) {
	filter, err := parseFilter(r.URL.Query().Get("filter"))
	if err != nil {
		writeSCIMError(w, http.StatusBadRequest, "invalidFilter", err.Error())
		return
	}
	groups, err := h.Store.ListGroups(r.Context(), tenant, filter)
	if err != nil {
		writeReadError(w, err)
		return
	}
	out := make([]scimGroup, len(groups))
	for i, g := range groups {
		out[i] = groupToSCIM(g)
	}
	writeSCIMResponse(w, http.StatusOK, scimList(out))
}

func (h *Handler) replaceGroup(w http.ResponseWriter, r *http.Request, tenant, id string) {
	var s scimGroup
	if err := decodeBody(r, &s); err != nil {
		writeDecodeError(w, err)
		return
	}
	updated, err := h.Store.ReplaceGroup(r.Context(), tenant, id, scimToGroup(s))
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeSCIMResponse(w, http.StatusOK, groupToSCIM(updated))
}

// patchGroup applies an RFC 7644 §3.5.2 PatchOp body to one group, which is
// how Okta and Entra ID send membership changes.
//
// Spec: §6.3.1
func (h *Handler) patchGroup(w http.ResponseWriter, r *http.Request, tenant, id string) {
	ops, err := decodePatch(r)
	if err != nil {
		writePatchError(w, err)
		return
	}
	updated, err := h.Store.PatchGroup(r.Context(), tenant, id, func(g Group) (Group, error) {
		return applyGroupPatch(g, ops)
	})
	if err != nil {
		writePatchError(w, err)
		return
	}
	writeSCIMResponse(w, http.StatusOK, groupToSCIM(updated))
}

func (h *Handler) deleteGroup(w http.ResponseWriter, r *http.Request, tenant, id string) {
	if err := h.Store.DeleteGroup(r.Context(), tenant, id); err != nil {
		writeStoreError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ----- helpers ----------------------------------------------------------

// parseFilter accepts the SCIM filter subset Podium supports:
// `<attr> <op> "<value>"`. Unsupported operators return
// ErrInvalidFilter; an empty input returns the zero Filter (matches
// everything).
func parseFilter(input string) (Filter, error) {
	if input == "" {
		return Filter{}, nil
	}
	parts := strings.SplitN(input, " ", 3)
	if len(parts) < 2 {
		return Filter{}, fmt.Errorf("%w: %q", ErrInvalidFilter, input)
	}
	attr := parts[0]
	op := strings.ToLower(parts[1])
	value := ""
	if len(parts) == 3 {
		value = strings.Trim(parts[2], `"`)
	}
	switch op {
	case "eq", "sw", "co":
		if value == "" {
			return Filter{}, fmt.Errorf("%w: missing value", ErrInvalidFilter)
		}
	case "pr":
		// presence test; no value
	default:
		return Filter{}, fmt.Errorf("%w: unsupported operator %q", ErrInvalidFilter, op)
	}
	return Filter{Attribute: attr, Operator: op, Value: value}, nil
}

// writeStoreError answers a refused write with the RFC 7644 §3.12 status and
// error type the failure maps to: a missing resource is 404, a uniqueness
// violation is 409 `uniqueness`, a body over the limit is 413, a write the
// metadata store did not commit is 500 with no error type and a detail that
// does not describe the store, a write concurrent writers kept invalidating
// is 503, and any other refusal of the request's content is
// 400 `invalidValue`.
//
// Spec: §6.3.1
func writeStoreError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrPersist):
		writeSCIMError(w, http.StatusInternalServerError, "", ErrPersist.Error())
	case errors.Is(err, ErrFoldHeld):
		// Spec: §6.3.1 — a held tenant's writes wait for the operator.
		writeSCIMError(w, http.StatusServiceUnavailable, "", ErrFoldHeld.Error())
	case errors.Is(err, ErrBusy):
		// Spec: §6.3.1 — the identity provider retries after a second.
		w.Header().Set("Retry-After", "1")
		writeSCIMError(w, http.StatusServiceUnavailable, "", ErrBusy.Error())
	case errors.Is(err, errBodyTooLarge):
		writeSCIMError(w, http.StatusRequestEntityTooLarge, "", errBodyTooLarge.Error())
	case errors.Is(err, ErrNotFound):
		writeSCIMError(w, http.StatusNotFound, "", err.Error())
	case errors.Is(err, ErrConflict):
		writeSCIMError(w, http.StatusConflict, "uniqueness", err.Error())
	default:
		writeSCIMError(w, http.StatusBadRequest, "invalidValue", err.Error())
	}
}

func writeSCIMResponse(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/scim+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// scimList wraps a results slice in the SCIM ListResponse shape.
func scimList[T any](items []T) map[string]any {
	return map[string]any{
		"schemas":      []string{"urn:ietf:params:scim:api:messages:2.0:ListResponse"},
		"totalResults": len(items),
		"itemsPerPage": len(items),
		"startIndex":   1,
		"Resources":    items,
	}
}
