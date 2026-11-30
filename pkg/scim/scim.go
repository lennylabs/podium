// Package scim implements the §6.3.1 SCIM 2.0 receiver. The
// registry exposes /scim/v2/Users and /scim/v2/Groups so an OIDC
// IdP (Okta, Entra ID, Workspace, Auth0, Keycloak) can push user
// and group memberships into the registry. The visibility
// evaluator queries scim_memberships when a layer config references
// a group that exists in the SCIM table.
//
// SCIM scope shipped here:
//
//   - Users: id, externalId, userName, emails, active.
//   - Groups: id, displayName, members.
//   - Filter expressions: eq, sw, co on userName / displayName.
//   - PATCH (RFC 7644 §3.5.2) on Users and Groups, with the member
//     path filter Okta and Entra ID send.
//   - Bearer token auth via PODIUM_SCIM_TOKENS.
//
// Operations not shipped (return SCIM-conformant errors):
//
//   - Bulk endpoint (/Bulk).
//   - Schemas / ServiceProviderConfig discovery beyond the
//     minimum the IdP needs to validate the endpoint.
package scim

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
)

// Errors returned by Store implementations.
var (
	// ErrNotFound is returned when a SCIM resource is missing.
	ErrNotFound = errors.New("scim: not found")
	// ErrConflict is returned when uniqueness is violated (e.g.,
	// two Users with the same userName).
	ErrConflict = errors.New("scim: conflict")
	// ErrInvalidFilter signals an unsupported SCIM filter; maps
	// to SCIM error code "invalidFilter".
	ErrInvalidFilter = errors.New("scim: invalid filter")

	// errUserNameRequired and errDisplayNameRequired refuse a resource
	// without the attribute RFC 7643 requires. Creation and replacement
	// return the same error, so the handler answers both with the same
	// invalidValue response.
	errUserNameRequired    = errors.New("scim: userName is required")
	errDisplayNameRequired = errors.New("scim: displayName is required")

	// errTenantRequired refuses a write that names no tenant. Every
	// directory belongs to one tenant (§4.7.1), so a write without one has
	// no directory to land in.
	errTenantRequired = errors.New("scim: tenant is required")
)

// User is the §6.3.1 user resource. The fields mirror the SCIM 2.0
// core schema but only carry what the visibility evaluator needs.
type User struct {
	ID string
	// TenantID is the tenant whose directory holds the user. The store sets
	// it; a value a caller passes is ignored.
	TenantID   string
	ExternalID string
	UserName   string
	Email      string
	Active     bool
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// Group is the §6.3.1 group resource.
type Group struct {
	ID string
	// TenantID is the tenant whose directory holds the group. The store sets
	// it; a value a caller passes is ignored.
	TenantID    string
	DisplayName string
	MemberIDs   []string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// Store holds one SCIM directory per tenant (§4.7.1). Every method takes the
// tenant whose directory it reads or writes, and no method reaches another
// tenant's users or groups: an id of another tenant's resource is
// ErrNotFound, and uniqueness of userName and displayName is per tenant.
//
// Spec: §4.7.1, §6.3.1
type Store interface {
	CreateUser(ctx context.Context, tenant string, u User) (User, error)
	GetUser(ctx context.Context, tenant, id string) (User, error)
	ListUsers(ctx context.Context, tenant string, filter Filter) ([]User, error)
	ReplaceUser(ctx context.Context, tenant, id string, u User) (User, error)
	// PatchUser applies apply to the stored user and stores the result
	// atomically under the ReplaceUser rules; an error stores nothing.
	PatchUser(ctx context.Context, tenant, id string, apply func(User) (User, error)) (User, error)
	DeleteUser(ctx context.Context, tenant, id string) error

	CreateGroup(ctx context.Context, tenant string, g Group) (Group, error)
	GetGroup(ctx context.Context, tenant, id string) (Group, error)
	ListGroups(ctx context.Context, tenant string, filter Filter) ([]Group, error)
	ReplaceGroup(ctx context.Context, tenant, id string, g Group) (Group, error)
	// PatchGroup applies apply to the stored group and stores the result
	// atomically under the ReplaceGroup rules; an error stores nothing.
	PatchGroup(ctx context.Context, tenant, id string, apply func(Group) (Group, error)) (Group, error)
	DeleteGroup(ctx context.Context, tenant, id string) error

	// MembersOf returns the SCIM userNames of every active user in the
	// named group of tenant's directory. Used by the visibility evaluator
	// to expand `groups:` filters in layer config.
	MembersOf(ctx context.Context, tenant, groupName string) ([]string, error)
}

// Filter is the parsed §6.3.1 SCIM filter expression. Empty
// matches everything.
type Filter struct {
	Attribute string // userName | displayName | active | externalId
	Operator  string // eq | sw | co | pr
	Value     string
}

// Match reports whether s passes the filter.
func (f Filter) Match(attr, value string) bool {
	if f.Attribute == "" {
		return true
	}
	if f.Attribute != attr {
		return true // not our attribute
	}
	switch f.Operator {
	case "eq":
		return value == f.Value
	case "sw":
		return len(value) >= len(f.Value) && value[:len(f.Value)] == f.Value
	case "co":
		return contains(value, f.Value)
	case "pr":
		return value != ""
	}
	return false
}

func contains(haystack, needle string) bool {
	if needle == "" {
		return true
	}
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return true
		}
	}
	return false
}

// Memory is an in-memory Store holding one directory per tenant. Used by
// tests and standalone deployments that don't need SCIM persistence across
// restarts.
//
// Spec: §4.7.1, §6.3.1
type Memory struct {
	// mu guards dirs and every directory in it. Every uniqueness check and the
	// write it admits run under one hold, so two concurrent creations cannot
	// both pass the check.
	mu sync.Mutex
	// dirs maps a tenant ID to that tenant's directory. A tenant appears on
	// its first write.
	dirs map[string]*directory
	// newID returns the opaque part of a generated resource id. Tests
	// substitute it to force a collision; NewMemory installs newRandomID.
	newID func() string
}

// directory is one tenant's users and groups, keyed by id. Its methods run
// with Memory.mu held.
type directory struct {
	users  map[string]User
	groups map[string]Group
}

// NewMemory returns an empty in-memory SCIM store.
func NewMemory() *Memory {
	return &Memory{dirs: map[string]*directory{}, newID: newRandomID}
}

// read returns tenant's directory for a read, or an empty one when the tenant
// has no directory yet. The caller holds m.mu.
func (m *Memory) read(tenant string) *directory {
	if d, ok := m.dirs[tenant]; ok {
		return d
	}
	return &directory{}
}

// write returns tenant's directory for a write, creating it on the first
// write. An empty tenant names no directory and is refused, so a caller that
// failed to resolve a tenant cannot write into a shared one. The caller holds
// m.mu.
func (m *Memory) write(tenant string) (*directory, error) {
	if tenant == "" {
		return nil, errTenantRequired
	}
	d, ok := m.dirs[tenant]
	if !ok {
		d = &directory{users: map[string]User{}, groups: map[string]Group{}}
		m.dirs[tenant] = d
	}
	return d, nil
}

// CreateUser stores u in tenant's directory and returns the persisted form
// (with ID and TenantID set).
func (m *Memory) CreateUser(_ context.Context, tenant string, u User) (User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if u.UserName == "" {
		return User{}, errUserNameRequired
	}
	d, err := m.write(tenant)
	if err != nil {
		return User{}, err
	}
	if d.userNameTaken(u.UserName, "") {
		return User{}, ErrConflict
	}
	if u.ID == "" {
		u.ID = "u-" + m.newID()
	}
	// Spec: §6.3.1 — an id that already names a stored user refuses the
	// creation. Overwriting it would hand the earlier user's group
	// memberships, which name users by id, to the new user.
	if _, taken := d.users[u.ID]; taken {
		return User{}, ErrConflict
	}
	now := time.Now().UTC()
	u.TenantID = tenant
	u.CreatedAt = now
	u.UpdatedAt = now
	d.users[u.ID] = u
	return u, nil
}

// userNameTaken reports whether a stored user other than the one whose id is
// except carries userName.
func (d *directory) userNameTaken(userName, except string) bool {
	for id, existing := range d.users {
		if id != except && existing.UserName == userName {
			return true
		}
	}
	return false
}

// displayNameTaken reports whether a stored group other than the one whose id
// is except carries displayName.
func (d *directory) displayNameTaken(displayName, except string) bool {
	for id, existing := range d.groups {
		if id != except && existing.DisplayName == displayName {
			return true
		}
	}
	return false
}

// GetUser returns the user of tenant's directory or ErrNotFound. An id of
// another tenant's user is not found.
func (m *Memory) GetUser(_ context.Context, tenant, id string) (User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.read(tenant).users[id]
	if !ok {
		return User{}, ErrNotFound
	}
	return u, nil
}

// ListUsers returns every user of tenant's directory matching filter.
func (m *Memory) ListUsers(_ context.Context, tenant string, filter Filter) ([]User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d := m.read(tenant)
	out := make([]User, 0, len(d.users))
	for _, u := range d.users {
		if !filter.Match("userName", u.UserName) {
			continue
		}
		if !filter.Match("externalId", u.ExternalID) {
			continue
		}
		out = append(out, u)
	}
	return out, nil
}

// ReplaceUser overwrites the stored user with u (id from the path
// wins). An empty userName is refused as CreateUser refuses it: the group
// expansion returns each member's userName, so a stored empty one would reach
// the §4.6 evaluator as an empty member name. A userName that another user of
// the tenant carries is refused with ErrConflict, because two users sharing
// one userName would turn a group grant to either into a grant to both.
//
// Spec: §6.3.1
func (m *Memory) ReplaceUser(_ context.Context, tenant, id string, u User) (User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d := m.read(tenant)
	existing, ok := d.users[id]
	if !ok {
		return User{}, ErrNotFound
	}
	return d.storeUser(existing, u)
}

// PatchUser applies apply to a copy of the stored user and stores the result
// under the rules ReplaceUser enforces. The read, apply, and write run under
// one hold of the lock, so a concurrent request cannot interleave and lose an
// update, and an error from apply or from those rules stores nothing.
//
// Spec: §6.3.1
func (m *Memory) PatchUser(_ context.Context, tenant, id string, apply func(User) (User, error)) (User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d := m.read(tenant)
	existing, ok := d.users[id]
	if !ok {
		return User{}, ErrNotFound
	}
	next, err := apply(existing)
	if err != nil {
		return User{}, err
	}
	return d.storeUser(existing, next)
}

// storeUser writes u over existing after the required-attribute and
// uniqueness checks. The id, tenant, and creation time come from existing.
func (d *directory) storeUser(existing, u User) (User, error) {
	if u.UserName == "" {
		return User{}, errUserNameRequired
	}
	if d.userNameTaken(u.UserName, existing.ID) {
		return User{}, ErrConflict
	}
	u.ID = existing.ID
	u.TenantID = existing.TenantID
	u.CreatedAt = existing.CreatedAt
	u.UpdatedAt = time.Now().UTC()
	d.users[u.ID] = u
	return u, nil
}

// DeleteUser removes the user from tenant's directory and from that
// directory's groups; a missing id is a no-op.
func (m *Memory) DeleteUser(_ context.Context, tenant, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, ok := m.dirs[tenant]
	if !ok {
		return nil
	}
	delete(d.users, id)
	for gid, g := range d.groups {
		g.MemberIDs = slices.DeleteFunc(slices.Clone(g.MemberIDs), func(mid string) bool { return mid == id })
		d.groups[gid] = g
	}
	return nil
}

// CreateGroup persists g in tenant's directory and returns its committed
// form.
func (m *Memory) CreateGroup(_ context.Context, tenant string, g Group) (Group, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if g.DisplayName == "" {
		return Group{}, errDisplayNameRequired
	}
	d, err := m.write(tenant)
	if err != nil {
		return Group{}, err
	}
	if d.displayNameTaken(g.DisplayName, "") {
		return Group{}, ErrConflict
	}
	if g.ID == "" {
		g.ID = "g-" + m.newID()
	}
	// Spec: §6.3.1 — an id that already names a stored group refuses the
	// creation rather than replacing that group's membership.
	if _, taken := d.groups[g.ID]; taken {
		return Group{}, ErrConflict
	}
	now := time.Now().UTC()
	g.TenantID = tenant
	g.CreatedAt = now
	g.UpdatedAt = now
	d.groups[g.ID] = g
	return g, nil
}

// GetGroup returns the group of tenant's directory or ErrNotFound.
func (m *Memory) GetGroup(_ context.Context, tenant, id string) (Group, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	g, ok := m.read(tenant).groups[id]
	if !ok {
		return Group{}, ErrNotFound
	}
	g.MemberIDs = slices.Clone(g.MemberIDs)
	return g, nil
}

// ListGroups returns every group of tenant's directory matching filter.
func (m *Memory) ListGroups(_ context.Context, tenant string, filter Filter) ([]Group, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d := m.read(tenant)
	out := make([]Group, 0, len(d.groups))
	for _, g := range d.groups {
		if !filter.Match("displayName", g.DisplayName) {
			continue
		}
		g.MemberIDs = slices.Clone(g.MemberIDs)
		out = append(out, g)
	}
	return out, nil
}

// ReplaceGroup overwrites the stored group. An empty displayName is refused
// as CreateGroup refuses it, and a displayName that another group of the
// tenant carries is refused with ErrConflict, because a layer's `groups:`
// filter names a group by its displayName.
//
// Spec: §6.3.1
func (m *Memory) ReplaceGroup(_ context.Context, tenant, id string, g Group) (Group, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d := m.read(tenant)
	existing, ok := d.groups[id]
	if !ok {
		return Group{}, ErrNotFound
	}
	return d.storeGroup(existing, g)
}

// PatchGroup applies apply to a copy of the stored group and stores the
// result under the rules ReplaceGroup enforces, under one hold of the lock.
// apply receives its own copy of the member list, so an error it returns
// leaves the stored group unchanged.
//
// Spec: §6.3.1
func (m *Memory) PatchGroup(_ context.Context, tenant, id string, apply func(Group) (Group, error)) (Group, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d := m.read(tenant)
	existing, ok := d.groups[id]
	if !ok {
		return Group{}, ErrNotFound
	}
	draft := existing
	draft.MemberIDs = slices.Clone(existing.MemberIDs)
	next, err := apply(draft)
	if err != nil {
		return Group{}, err
	}
	return d.storeGroup(existing, next)
}

// storeGroup writes g over existing after the required-attribute and
// uniqueness checks.
func (d *directory) storeGroup(existing, g Group) (Group, error) {
	if g.DisplayName == "" {
		return Group{}, errDisplayNameRequired
	}
	if d.displayNameTaken(g.DisplayName, existing.ID) {
		return Group{}, ErrConflict
	}
	g.ID = existing.ID
	g.TenantID = existing.TenantID
	g.CreatedAt = existing.CreatedAt
	g.UpdatedAt = time.Now().UTC()
	d.groups[g.ID] = g
	return g, nil
}

// DeleteGroup removes the group from tenant's directory; a missing id is a
// no-op.
func (m *Memory) DeleteGroup(_ context.Context, tenant, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if d, ok := m.dirs[tenant]; ok {
		delete(d.groups, id)
	}
	return nil
}

// MembersOf returns userName values for every active user in the named group
// of tenant's directory. Used by the §4.6 visibility evaluator to expand
// `groups:` filters for a request routed to tenant, so a group that another
// tenant's identity provider pushed grants nothing. An identity provider
// deprovisions a user by setting active to false and keeps the record, so an
// inactive member is skipped: returning it would keep every group grant of a
// user the IdP has switched off.
//
// Spec: §4.7.1, §6.3.1
func (m *Memory) MembersOf(_ context.Context, tenant, groupName string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d := m.read(tenant)
	for _, g := range d.groups {
		if g.DisplayName != groupName {
			continue
		}
		out := make([]string, 0, len(g.MemberIDs))
		for _, mid := range g.MemberIDs {
			if u, ok := d.users[mid]; ok && u.Active {
				out = append(out, u.UserName)
			}
		}
		return out, nil
	}
	return nil, nil
}

// newRandomID returns a random (version 4) UUID. A clock reading is not
// unique: two creations within one clock tick received the same id, and the
// second overwrote the first.
//
// Spec: §6.3.1
func newRandomID() string {
	return uuid.NewString()
}
