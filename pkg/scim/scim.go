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
//   - Bearer token auth via PODIUM_SCIM_TOKENS.
//
// Operations not shipped (return SCIM-conformant errors):
//
//   - PATCH operations beyond simple add/remove members and toggle
//     active. Most IdPs use full PUT to be safe.
//   - Bulk endpoint (/Bulk).
//   - Schemas / ServiceProviderConfig discovery beyond the
//     minimum the IdP needs to validate the endpoint.
package scim

import (
	"context"
	"errors"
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
	DeleteUser(ctx context.Context, id string) error

	CreateGroup(ctx context.Context, g Group) (Group, error)
	GetGroup(ctx context.Context, id string) (Group, error)
	ListGroups(ctx context.Context, filter Filter) ([]Group, error)
	ReplaceGroup(ctx context.Context, id string, g Group) (Group, error)
	DeleteGroup(ctx context.Context, id string) error

	// MembersOf returns the SCIM userNames of every user in the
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
	if u.UserName == "" {
		return User{}, errUserNameRequired
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	existing, ok := m.users[id]
	if !ok {
		return User{}, ErrNotFound
	}
	if m.userNameTaken(u.UserName, id) {
		return User{}, ErrConflict
	}
	u.ID = id
	u.CreatedAt = existing.CreatedAt
	u.UpdatedAt = time.Now().UTC()
	m.users[id] = u
	return u, nil
}

// DeleteUser removes the user; missing id is a no-op.
func (m *Memory) DeleteUser(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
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
	if g.DisplayName == "" {
		return Group{}, errDisplayNameRequired
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	existing, ok := m.groups[id]
	if !ok {
		return Group{}, ErrNotFound
	}
	if m.displayNameTaken(g.DisplayName, id) {
		return Group{}, ErrConflict
	}
	g.ID = id
	g.CreatedAt = existing.CreatedAt
	g.UpdatedAt = time.Now().UTC()
	m.groups[id] = g
	return g, nil
}

// DeleteGroup removes the group; missing id is a no-op.
func (m *Memory) DeleteGroup(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.groups, id)
	return nil
}

// MembersOf returns userName values for every user in the named
// group. Used by the §4.6 visibility evaluator to expand
// `groups:` filters.
func (m *Memory) MembersOf(_ context.Context, groupName string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, g := range m.groups {
		if g.DisplayName != groupName {
			continue
		}
		out := make([]string, 0, len(g.MemberIDs))
		for _, mid := range g.MemberIDs {
			if u, ok := m.users[mid]; ok {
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
