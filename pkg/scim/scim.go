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
	"strings"
	"sync"
	"time"
	"unicode"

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
	// ErrPersist is returned when a write could not be saved to the store
	// file. The store has undone the write; the handler answers 500.
	ErrPersist = errors.New("scim: the directory could not be saved")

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

// Match reports whether s passes the filter. A userName comparison ignores
// letter case, as the uniqueness check does (RFC 7643 §4.1.1 caseExact
// false), so a lookup finds the user a creation would collide with.
//
// Spec: §6.3.1
func (f Filter) Match(attr, value string) bool {
	if f.Attribute == "" {
		return true
	}
	if f.Attribute != attr {
		return true // not our attribute
	}
	want := f.Value
	if attr == "userName" {
		value, want = NameFold(value), NameFold(want)
	}
	switch f.Operator {
	case "eq":
		return value == want
	case "sw":
		return strings.HasPrefix(value, want)
	case "co":
		return contains(value, want)
	case "pr":
		return value != ""
	}
	return false
}

// NameFold returns the key that userName uniqueness and the userName list
// filter compare: each rune replaced by the smallest rune of its Unicode
// simple case folding orbit. Two names have one key exactly when
// strings.EqualFold reports them equal, so "ſam" and "sam" share a key while
// "İx", whose dotted capital I folds only to itself, and "ix" do not. One
// function serves both comparisons, so a lookup before a create finds the
// user the create would collide with.
//
// Spec: §6.3.1
func NameFold(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		low := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			if f < low {
				low = f
			}
		}
		b.WriteRune(low)
	}
	return b.String()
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
	// mu guards the dirs map alone: a tenant lookup, and the creation of a
	// tenant's directory on its first write. It is never held across an
	// operation on a directory, each of which takes the directory's own
	// lock, so one tenant's long write does not delay another tenant's
	// group expansion.
	mu sync.RWMutex
	// dirs maps a tenant ID to that tenant's directory.
	dirs map[string]*directory
	// newID returns the opaque part of a generated resource id. Tests
	// substitute it to force a collision; NewMemory installs newRandomID.
	newID func() string
}

// NewMemory returns an empty in-memory SCIM store.
func NewMemory() *Memory {
	return &Memory{dirs: map[string]*directory{}, newID: newRandomID}
}

// lookup returns tenant's directory, or nil when the tenant has none.
func (m *Memory) lookup(tenant string) *directory {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.dirs[tenant]
}

// dirFor returns tenant's directory. With create, a tenant without one gets
// one, and created reports that it did; without create, a missing directory
// is nil. An empty tenant names no directory and is refused, so a caller that
// failed to resolve a tenant cannot write into a shared one.
func (m *Memory) dirFor(tenant string, create bool) (d *directory, created bool, err error) {
	if d = m.lookup(tenant); d != nil || !create {
		return d, false, nil
	}
	if tenant == "" {
		return nil, false, errTenantRequired
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if d = m.dirs[tenant]; d != nil {
		return d, false, nil
	}
	d = newDirectory()
	m.dirs[tenant] = d
	return d, true, nil
}

// drop removes tenant's directory if it is still d. A failed file-store save
// of a tenant's first write uses it to undo the directory's creation.
func (m *Memory) drop(tenant string, d *directory) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.dirs[tenant] == d {
		delete(m.dirs, tenant)
	}
}

// view runs fn on tenant's directory under its read lock, or on an empty
// directory when the tenant has none.
func (m *Memory) view(tenant string, fn func(d *directory)) {
	d := m.lookup(tenant)
	if d == nil {
		fn(newDirectory())
		return
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	fn(d)
}

// update runs fn on tenant's directory under its write lock. With create, a
// tenant without a directory gets one; without it, fn runs on an empty
// scratch directory, so a replace answers ErrNotFound and a delete is a
// no-op.
func (m *Memory) update(tenant string, create bool, fn func(d *directory) error) error {
	d, _, err := m.dirFor(tenant, create)
	if err != nil {
		return err
	}
	if d == nil {
		return fn(newDirectory())
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return fn(d)
}

// CreateUser stores u in tenant's directory and returns the persisted form
// (with ID and TenantID set).
func (m *Memory) CreateUser(_ context.Context, tenant string, u User) (User, error) {
	var out User
	err := m.update(tenant, true, func(d *directory) (err error) {
		out, err = d.createUser(tenant, u, m.newID)
		return err
	})
	return out, err
}

// GetUser returns the user of tenant's directory or ErrNotFound. An id of
// another tenant's user is not found.
func (m *Memory) GetUser(_ context.Context, tenant, id string) (User, error) {
	var u User
	var ok bool
	m.view(tenant, func(d *directory) { u, ok = d.users[id] })
	if !ok {
		return User{}, ErrNotFound
	}
	return u, nil
}

// ListUsers returns every user of tenant's directory matching filter.
func (m *Memory) ListUsers(_ context.Context, tenant string, filter Filter) ([]User, error) {
	var out []User
	m.view(tenant, func(d *directory) { out = d.listUsers(filter) })
	return out, nil
}

// ReplaceUser overwrites the stored user with u (id from the path wins),
// under the rules directory.storeUser enforces.
//
// Spec: §6.3.1
func (m *Memory) ReplaceUser(_ context.Context, tenant, id string, u User) (User, error) {
	var out User
	err := m.update(tenant, false, func(d *directory) (err error) {
		out, err = d.replaceUser(id, u)
		return err
	})
	return out, err
}

// PatchUser applies apply to a copy of the stored user and stores the result
// under the rules ReplaceUser enforces. The read, apply, and write run under
// one hold of the lock, so a concurrent request cannot interleave and lose an
// update, and an error from apply or from those rules stores nothing.
//
// Spec: §6.3.1
func (m *Memory) PatchUser(_ context.Context, tenant, id string, apply func(User) (User, error)) (User, error) {
	var out User
	err := m.update(tenant, false, func(d *directory) (err error) {
		out, err = d.patchUser(id, apply)
		return err
	})
	return out, err
}

// DeleteUser removes the user from tenant's directory and from that
// directory's groups; a missing id is a no-op.
func (m *Memory) DeleteUser(_ context.Context, tenant, id string) error {
	return m.update(tenant, false, func(d *directory) error {
		d.deleteUser(id)
		return nil
	})
}

// CreateGroup persists g in tenant's directory and returns its committed
// form.
func (m *Memory) CreateGroup(_ context.Context, tenant string, g Group) (Group, error) {
	var out Group
	err := m.update(tenant, true, func(d *directory) (err error) {
		out, err = d.createGroup(tenant, g, m.newID)
		return err
	})
	return out, err
}

// GetGroup returns the group of tenant's directory or ErrNotFound.
func (m *Memory) GetGroup(_ context.Context, tenant, id string) (Group, error) {
	var g Group
	var ok bool
	m.view(tenant, func(d *directory) {
		g, ok = d.groups[id]
		g.MemberIDs = slices.Clone(g.MemberIDs)
	})
	if !ok {
		return Group{}, ErrNotFound
	}
	return g, nil
}

// ListGroups returns every group of tenant's directory matching filter.
func (m *Memory) ListGroups(_ context.Context, tenant string, filter Filter) ([]Group, error) {
	var out []Group
	m.view(tenant, func(d *directory) { out = d.listGroups(filter) })
	return out, nil
}

// ReplaceGroup overwrites the stored group under the rules
// directory.storeGroup enforces.
//
// Spec: §6.3.1
func (m *Memory) ReplaceGroup(_ context.Context, tenant, id string, g Group) (Group, error) {
	var out Group
	err := m.update(tenant, false, func(d *directory) (err error) {
		out, err = d.replaceGroup(id, g)
		return err
	})
	return out, err
}

// PatchGroup applies apply to a copy of the stored group and stores the
// result under the rules ReplaceGroup enforces, under one hold of the
// tenant's directory lock.
//
// Spec: §6.3.1
func (m *Memory) PatchGroup(_ context.Context, tenant, id string, apply func(Group) (Group, error)) (Group, error) {
	var out Group
	err := m.update(tenant, false, func(d *directory) (err error) {
		out, err = d.patchGroup(id, apply)
		return err
	})
	return out, err
}

// DeleteGroup removes the group from tenant's directory; a missing id is a
// no-op.
func (m *Memory) DeleteGroup(_ context.Context, tenant, id string) error {
	return m.update(tenant, false, func(d *directory) error {
		delete(d.groups, id)
		return nil
	})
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
	var out []string
	m.view(tenant, func(d *directory) { out = d.membersOf(groupName) })
	return out, nil
}

// newRandomID returns a random (version 4) UUID. A clock reading is not
// unique: two creations within one clock tick received the same id, and the
// second overwrote the first.
//
// Spec: §6.3.1
func newRandomID() string {
	return uuid.NewString()
}
