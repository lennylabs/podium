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
)

// User is the §6.3.1 user resource. The fields mirror the SCIM 2.0
// core schema but only carry what the visibility evaluator needs.
type User struct {
	ID         string
	ExternalID string
	UserName   string
	Email      string
	Active     bool
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// Group is the §6.3.1 group resource.
type Group struct {
	ID          string
	DisplayName string
	MemberIDs   []string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// Store is the SPI implementations satisfy.
type Store interface {
	CreateUser(ctx context.Context, u User) (User, error)
	GetUser(ctx context.Context, id string) (User, error)
	ListUsers(ctx context.Context, filter Filter) ([]User, error)
	ReplaceUser(ctx context.Context, id string, u User) (User, error)
	// PatchUser applies apply to the stored user and stores the result
	// atomically under the ReplaceUser rules; an error stores nothing.
	PatchUser(ctx context.Context, id string, apply func(User) (User, error)) (User, error)
	DeleteUser(ctx context.Context, id string) error

	CreateGroup(ctx context.Context, g Group) (Group, error)
	GetGroup(ctx context.Context, id string) (Group, error)
	ListGroups(ctx context.Context, filter Filter) ([]Group, error)
	ReplaceGroup(ctx context.Context, id string, g Group) (Group, error)
	// PatchGroup applies apply to the stored group and stores the result
	// atomically under the ReplaceGroup rules; an error stores nothing.
	PatchGroup(ctx context.Context, id string, apply func(Group) (Group, error)) (Group, error)
	DeleteGroup(ctx context.Context, id string) error

	// MembersOf returns the SCIM userNames of every active user in the
	// named group. Used by the visibility evaluator to expand
	// `groups:` filters in layer config.
	MembersOf(ctx context.Context, groupName string) ([]string, error)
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

// Memory is an in-memory Store. Used by tests and standalone
// deployments that don't need SCIM persistence across restarts.
type Memory struct {
	// mu guards users and groups. Every uniqueness check and the write it
	// admits run under one hold, so two concurrent creations cannot both
	// pass the check.
	mu     sync.Mutex
	users  map[string]User
	groups map[string]Group
	// newID returns the opaque part of a generated resource id. Tests
	// substitute it to force a collision; NewMemory installs newRandomID.
	newID func() string
}

// NewMemory returns an empty in-memory SCIM store.
func NewMemory() *Memory {
	return &Memory{users: map[string]User{}, groups: map[string]Group{}, newID: newRandomID}
}

// CreateUser stores u and returns the persisted form (with ID set).
func (m *Memory) CreateUser(_ context.Context, u User) (User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.createUserLocked(u)
}

// createUserLocked is CreateUser for a caller that holds m.mu.
func (m *Memory) createUserLocked(u User) (User, error) {
	if u.UserName == "" {
		return User{}, errUserNameRequired
	}
	if m.userNameTaken(u.UserName, "") {
		return User{}, ErrConflict
	}
	if u.ID == "" {
		u.ID = "u-" + m.newID()
	}
	// Spec: §6.3.1 — an id that already names a stored user refuses the
	// creation. Overwriting it would hand the earlier user's group
	// memberships, which name users by id, to the new user.
	if _, taken := m.users[u.ID]; taken {
		return User{}, ErrConflict
	}
	now := time.Now().UTC()
	u.CreatedAt = now
	u.UpdatedAt = now
	m.users[u.ID] = u
	return u, nil
}

// userNameTaken reports whether a stored user other than the one whose id is
// except carries userName, compared without regard to letter case: RFC 7643
// §4.1.1 declares userName with caseExact false, so Alice@acme.com and
// alice@acme.com name one user. The caller holds m.mu.
//
// Spec: §6.3.1
func (m *Memory) userNameTaken(userName, except string) bool {
	for id, existing := range m.users {
		if id != except && NameFold(existing.UserName) == NameFold(userName) {
			return true
		}
	}
	return false
}

// displayNameTaken reports whether a stored group other than the one whose id
// is except carries displayName. The caller holds m.mu.
func (m *Memory) displayNameTaken(displayName, except string) bool {
	for id, existing := range m.groups {
		if id != except && existing.DisplayName == displayName {
			return true
		}
	}
	return false
}

// GetUser returns the user or ErrNotFound.
func (m *Memory) GetUser(_ context.Context, id string) (User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.users[id]
	if !ok {
		return User{}, ErrNotFound
	}
	return u, nil
}

// ListUsers returns every user matching filter.
func (m *Memory) ListUsers(_ context.Context, filter Filter) ([]User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]User, 0, len(m.users))
	for _, u := range m.users {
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
// the §4.6 evaluator as an empty member name. A userName that another user
// carries is refused with ErrConflict, because two users sharing one userName
// would turn a group grant to either into a grant to both.
//
// Spec: §6.3.1
func (m *Memory) ReplaceUser(_ context.Context, id string, u User) (User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.replaceUserLocked(id, u)
}

// replaceUserLocked is ReplaceUser for a caller that holds m.mu.
func (m *Memory) replaceUserLocked(id string, u User) (User, error) {
	existing, ok := m.users[id]
	if !ok {
		return User{}, ErrNotFound
	}
	return m.storeUserLocked(existing, u)
}

// PatchUser applies apply to a copy of the stored user and stores the result
// under the rules ReplaceUser enforces. The read, apply, and write run under
// one hold of the lock, so a concurrent request cannot interleave and lose an
// update, and an error from apply or from those rules stores nothing.
//
// Spec: §6.3.1
func (m *Memory) PatchUser(_ context.Context, id string, apply func(User) (User, error)) (User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.patchUserLocked(id, apply)
}

// patchUserLocked is PatchUser for a caller that holds m.mu.
func (m *Memory) patchUserLocked(id string, apply func(User) (User, error)) (User, error) {
	existing, ok := m.users[id]
	if !ok {
		return User{}, ErrNotFound
	}
	next, err := apply(existing)
	if err != nil {
		return User{}, err
	}
	return m.storeUserLocked(existing, next)
}

// storeUserLocked writes u over existing after the required-attribute and
// uniqueness checks. The id and creation time come from existing. The caller
// holds m.mu.
func (m *Memory) storeUserLocked(existing, u User) (User, error) {
	if u.UserName == "" {
		return User{}, errUserNameRequired
	}
	if m.userNameTaken(u.UserName, existing.ID) {
		return User{}, ErrConflict
	}
	u.ID = existing.ID
	u.CreatedAt = existing.CreatedAt
	u.UpdatedAt = time.Now().UTC()
	m.users[u.ID] = u
	return u, nil
}

// DeleteUser removes the user; missing id is a no-op.
func (m *Memory) DeleteUser(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.deleteUserLocked(id)
}

// deleteUserLocked is DeleteUser for a caller that holds m.mu.
func (m *Memory) deleteUserLocked(id string) error {
	delete(m.users, id)
	for gid, g := range m.groups {
		filtered := g.MemberIDs[:0:0]
		for _, mid := range g.MemberIDs {
			if mid != id {
				filtered = append(filtered, mid)
			}
		}
		g.MemberIDs = filtered
		m.groups[gid] = g
	}
	return nil
}

// CreateGroup persists g and returns its committed form.
func (m *Memory) CreateGroup(_ context.Context, g Group) (Group, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.createGroupLocked(g)
}

// createGroupLocked is CreateGroup for a caller that holds m.mu.
func (m *Memory) createGroupLocked(g Group) (Group, error) {
	if g.DisplayName == "" {
		return Group{}, errDisplayNameRequired
	}
	if m.displayNameTaken(g.DisplayName, "") {
		return Group{}, ErrConflict
	}
	if g.ID == "" {
		g.ID = "g-" + m.newID()
	}
	// Spec: §6.3.1 — an id that already names a stored group refuses the
	// creation rather than replacing that group's membership.
	if _, taken := m.groups[g.ID]; taken {
		return Group{}, ErrConflict
	}
	now := time.Now().UTC()
	g.CreatedAt = now
	g.UpdatedAt = now
	m.groups[g.ID] = g
	return g, nil
}

// GetGroup returns the group or ErrNotFound.
func (m *Memory) GetGroup(_ context.Context, id string) (Group, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	g, ok := m.groups[id]
	if !ok {
		return Group{}, ErrNotFound
	}
	g.MemberIDs = slices.Clone(g.MemberIDs)
	return g, nil
}

// ListGroups returns every group matching filter.
func (m *Memory) ListGroups(_ context.Context, filter Filter) ([]Group, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Group, 0, len(m.groups))
	for _, g := range m.groups {
		if !filter.Match("displayName", g.DisplayName) {
			continue
		}
		out = append(out, g)
	}
	return out, nil
}

// ReplaceGroup overwrites the stored group. An empty displayName is refused
// as CreateGroup refuses it, and a displayName that another group carries is
// refused with ErrConflict, because a layer's `groups:` filter names a group
// by its displayName.
//
// Spec: §6.3.1
func (m *Memory) ReplaceGroup(_ context.Context, id string, g Group) (Group, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.replaceGroupLocked(id, g)
}

// replaceGroupLocked is ReplaceGroup for a caller that holds m.mu.
func (m *Memory) replaceGroupLocked(id string, g Group) (Group, error) {
	existing, ok := m.groups[id]
	if !ok {
		return Group{}, ErrNotFound
	}
	return m.storeGroupLocked(existing, g)
}

// PatchGroup applies apply to a copy of the stored group and stores the
// result under the rules ReplaceGroup enforces, under one hold of the lock.
// apply receives its own copy of the member list, so an error it returns
// leaves the stored group unchanged.
//
// Spec: §6.3.1
func (m *Memory) PatchGroup(_ context.Context, id string, apply func(Group) (Group, error)) (Group, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.patchGroupLocked(id, apply)
}

// patchGroupLocked is PatchGroup for a caller that holds m.mu.
func (m *Memory) patchGroupLocked(id string, apply func(Group) (Group, error)) (Group, error) {
	existing, ok := m.groups[id]
	if !ok {
		return Group{}, ErrNotFound
	}
	draft := existing
	draft.MemberIDs = slices.Clone(existing.MemberIDs)
	next, err := apply(draft)
	if err != nil {
		return Group{}, err
	}
	return m.storeGroupLocked(existing, next)
}

// storeGroupLocked writes g over existing after the required-attribute and
// uniqueness checks. The caller holds m.mu.
func (m *Memory) storeGroupLocked(existing, g Group) (Group, error) {
	if g.DisplayName == "" {
		return Group{}, errDisplayNameRequired
	}
	if m.displayNameTaken(g.DisplayName, existing.ID) {
		return Group{}, ErrConflict
	}
	g.ID = existing.ID
	g.CreatedAt = existing.CreatedAt
	g.UpdatedAt = time.Now().UTC()
	m.groups[g.ID] = g
	return g, nil
}

// DeleteGroup removes the group; missing id is a no-op.
func (m *Memory) DeleteGroup(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.deleteGroupLocked(id)
}

// deleteGroupLocked is DeleteGroup for a caller that holds m.mu.
func (m *Memory) deleteGroupLocked(id string) error {
	delete(m.groups, id)
	return nil
}

// MembersOf returns userName values for every active user in the named
// group. Used by the §4.6 visibility evaluator to expand `groups:` filters.
// An identity provider deprovisions a user by setting active to false and
// keeps the record, so an inactive member is skipped: returning it would keep
// every group grant of a user the IdP has switched off.
//
// Spec: §6.3.1
func (m *Memory) MembersOf(_ context.Context, groupName string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, g := range m.groups {
		if g.DisplayName != groupName {
			continue
		}
		out := make([]string, 0, len(g.MemberIDs))
		for _, mid := range g.MemberIDs {
			if u, ok := m.users[mid]; ok && u.Active {
				out = append(out, u.UserName)
			}
		}
		return out, nil
	}
	return nil, nil
}

// memorySnapshot is a copy of a Memory's users and groups that a failed
// file-store save restores.
type memorySnapshot struct {
	users  map[string]User
	groups map[string]Group
}

// snapshotLocked copies the directory. The caller holds m.mu.
func (m *Memory) snapshotLocked() memorySnapshot {
	snap := memorySnapshot{users: make(map[string]User, len(m.users)), groups: make(map[string]Group, len(m.groups))}
	for id, u := range m.users {
		snap.users[id] = u
	}
	for id, g := range m.groups {
		g.MemberIDs = slices.Clone(g.MemberIDs)
		snap.groups[id] = g
	}
	return snap
}

// restoreLocked puts back a snapshot. The caller holds m.mu.
func (m *Memory) restoreLocked(snap memorySnapshot) {
	m.users, m.groups = snap.users, snap.groups
}

// newRandomID returns a random (version 4) UUID. A clock reading is not
// unique: two creations within one clock tick received the same id, and the
// second overwrote the first.
//
// Spec: §6.3.1
func newRandomID() string {
	return uuid.NewString()
}
