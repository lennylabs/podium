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
	"fmt"
	"log"
	"math/rand/v2"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/google/uuid"

	"github.com/lennylabs/podium/pkg/audit"
	"github.com/lennylabs/podium/pkg/store"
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
	// ErrPersist is returned when the metadata store did not commit a
	// write, which then changed nothing; the handler answers 500.
	ErrPersist = errors.New("scim: the directory could not be saved")
	// ErrBusy is returned when concurrent writers invalidated every attempt
	// of a replace or patch; the handler answers 503.
	ErrBusy = errors.New("scim: the resource changed during every attempt of the request")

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

// Match reports whether s passes the filter. A userName comparison uses
// NameFold, which also computes the key of the store's uniqueness index
// (RFC 7643 §4.1.1 caseExact false), so a lookup finds the user a creation
// would collide with.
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
// "İx", whose dotted capital I folds only to itself, and "ix" do not. The
// directory stores this key with each user (store.SCIMUser.UserNameKey), so
// one function serves the filter and the store's unique index.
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

// Directory is the Store the registry serves: every tenant's SCIM directory
// in the registry's metadata store (RegistryStore, §9.1), so every replica
// that shares the metadata store serves the same directories. The metadata
// store enforces per-tenant uniqueness; Directory adds the required
// attributes, id assignment, and the optimistic retry that makes a replace
// or patch atomic across replicas.
//
// Spec: §4.7.1, §6.3.1
type Directory struct {
	db store.SCIMDirectoryStore
	// locks serializes this process's writes to one resource.
	locks resourceLocks
	// newID returns the opaque part of a generated resource id. Tests
	// substitute it to force a collision; NewDirectory installs
	// newRandomID.
	newID func() string
}

// NewDirectory returns the directory over db.
func NewDirectory(db store.SCIMDirectoryStore) *Directory {
	return &Directory{db: db, newID: newRandomID}
}

// NewMemory returns a directory over a fresh in-memory metadata store, for
// tests and tools that need no persistence.
func NewMemory() *Directory {
	return NewDirectory(store.NewMemory())
}

// maxWriteAttempts bounds the reads and reapplications of one replace or
// patch that a concurrent writer keeps invalidating.
//
// Spec: §6.3.1
const maxWriteAttempts = 8

// storeErr maps a metadata-store error onto the errors the handler answers:
// a uniqueness violation is ErrConflict, a missing row ErrNotFound, and any
// other failure ErrPersist, whose response does not describe the store. The
// store's error is logged quoted, so a newline in it cannot forge a line, with
// the request's trace ID when ctx carries one.
//
// Spec: §6.3.1, §6.10 (Internal failures)
func storeErr(ctx context.Context, err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, store.ErrSCIMConflict):
		return ErrConflict
	case errors.Is(err, store.ErrNotFound):
		return ErrNotFound
	case errors.Is(err, store.ErrSCIMStale):
		return err
	}
	log.Printf("scim: metadata store (trace_id=%s): %q", audit.TraceIDFromContext(ctx), err.Error())
	return fmt.Errorf("%w: %v", ErrPersist, err)
}

func userFromRow(r store.SCIMUser) User {
	return User{ID: r.ID, TenantID: r.TenantID, ExternalID: r.ExternalID, UserName: r.UserName,
		Email: r.Email, Active: r.Active, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
}

func groupFromRow(r store.SCIMGroup) Group {
	return Group{ID: r.ID, TenantID: r.TenantID, DisplayName: r.DisplayName,
		MemberIDs: r.MemberIDs, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
}

// CreateUser stores u in tenant's directory and returns the persisted form
// (with ID and TenantID set). An id that a stored user already holds refuses
// the creation, because overwriting it would hand the earlier user's group
// memberships, which name users by id, to the new user.
//
// Spec: §6.3.1
func (m *Directory) CreateUser(ctx context.Context, tenant string, u User) (User, error) {
	if err := validUser(u); err != nil {
		return User{}, err
	}
	if err := m.renamable(ctx, tenant, u.UserName); err != nil {
		return User{}, err
	}
	if tenant == "" {
		return User{}, errTenantRequired
	}
	if u.ID == "" {
		u.ID = "u-" + m.newID()
	}
	row, err := m.db.CreateSCIMUser(ctx, store.SCIMUser{TenantID: tenant, ID: u.ID, ExternalID: u.ExternalID,
		UserName: u.UserName, UserNameKey: NameFold(u.UserName), Email: u.Email, Active: u.Active})
	if err != nil {
		return User{}, storeErr(ctx, err)
	}
	return userFromRow(row), nil
}

// GetUser returns the user of tenant's directory or ErrNotFound. An id of
// another tenant's user is not found.
func (m *Directory) GetUser(ctx context.Context, tenant, id string) (User, error) {
	row, err := m.db.GetSCIMUser(ctx, tenant, id)
	if err != nil {
		return User{}, storeErr(ctx, err)
	}
	return userFromRow(row), nil
}

// ListUsers returns every user of tenant's directory matching filter.
func (m *Directory) ListUsers(ctx context.Context, tenant string, filter Filter) ([]User, error) {
	rows, err := m.db.ListSCIMUsers(ctx, tenant)
	if err != nil {
		return nil, storeErr(ctx, err)
	}
	out := make([]User, 0, len(rows))
	for _, r := range rows {
		if filter.Match("userName", r.UserName) && filter.Match("externalId", r.ExternalID) {
			out = append(out, userFromRow(r))
		}
	}
	return out, nil
}

// ReplaceUser overwrites the stored user with u (id from the path wins). An
// empty userName is refused: the group expansion returns each member's
// userName, so a stored empty one would reach the §4.6 evaluator as an empty
// member name.
//
// Spec: §6.3.1
func (m *Directory) ReplaceUser(ctx context.Context, tenant, id string, u User) (User, error) {
	return m.PatchUser(ctx, tenant, id, func(User) (User, error) { return u, nil })
}

// PatchUser applies apply to the stored user and writes the result only
// while the stored row still holds the version it read. When another writer,
// on this replica or another, changed the row first, it reads the row again
// and reapplies apply, up to maxWriteAttempts, and then returns ErrBusy. An
// error from apply or a refused result stores nothing.
//
// Spec: §6.3.1
func (m *Directory) PatchUser(ctx context.Context, tenant, id string, apply func(User) (User, error)) (User, error) {
	defer m.locks.lock("u\x00" + tenant + "\x00" + id)()
	var applyErr error
	step := func(row store.SCIMUser) (store.SCIMUser, error) {
		next, err := apply(userFromRow(row))
		if err == nil {
			err = validUser(next)
		}
		if err != nil {
			applyErr = err
			return store.SCIMUser{}, err
		}
		// Spec: §6.3.1 — only a changed userName takes a new key and
		// the checks a new name meets; an unchanged one keeps its stored
		// key, which a held tenant's recomputed fold could collide with.
		if next.UserName != row.UserName {
			if err := m.renamable(ctx, tenant, next.UserName); err != nil {
				applyErr = err
				return store.SCIMUser{}, err
			}
			row.UserNameKey = NameFold(next.UserName)
		}
		row.ExternalID, row.UserName, row.Email, row.Active = next.ExternalID, next.UserName, next.Email, next.Active
		return row, nil
	}
	for attempt := range maxWriteAttempts {
		applyErr = nil
		out, err := m.updateUser(ctx, tenant, id, step)
		if applyErr != nil {
			return User{}, applyErr
		}
		if !errors.Is(err, store.ErrSCIMStale) {
			if err != nil {
				return User{}, storeErr(ctx, err)
			}
			return userFromRow(out), nil
		}
		if err := retryPause(ctx, attempt); err != nil {
			return User{}, err
		}
	}
	return User{}, ErrBusy
}

// updateUser reads the user, applies step, and writes the result at the
// version it read: inside one transaction under a row lock on a store that
// offers rowLocker, and as a versioned read and update otherwise.
func (m *Directory) updateUser(ctx context.Context, tenant, id string, step func(store.SCIMUser) (store.SCIMUser, error)) (store.SCIMUser, error) {
	if l, ok := m.db.(rowLocker); ok {
		return l.UpdateSCIMUserLocked(ctx, tenant, id, step)
	}
	row, err := m.db.GetSCIMUser(ctx, tenant, id)
	if err != nil {
		return store.SCIMUser{}, err
	}
	next, err := step(row)
	if err != nil {
		return store.SCIMUser{}, err
	}
	return m.db.UpdateSCIMUser(ctx, next)
}

// DeleteUser removes the user from tenant's directory and from that
// directory's groups; a missing id is a no-op.
func (m *Directory) DeleteUser(ctx context.Context, tenant, id string) error {
	return storeErr(ctx, m.db.DeleteSCIMUser(ctx, tenant, id))
}

// CreateGroup persists g in tenant's directory and returns its committed
// form. An id or a displayName the tenant already holds is ErrConflict.
//
// Spec: §6.3.1
func (m *Directory) CreateGroup(ctx context.Context, tenant string, g Group) (Group, error) {
	if err := validGroup(g); err != nil {
		return Group{}, err
	}
	if tenant == "" {
		return Group{}, errTenantRequired
	}
	if g.ID == "" {
		g.ID = "g-" + m.newID()
	}
	row, err := m.db.CreateSCIMGroup(ctx, store.SCIMGroup{TenantID: tenant, ID: g.ID, DisplayName: g.DisplayName, MemberIDs: g.MemberIDs})
	if err != nil {
		return Group{}, storeErr(ctx, err)
	}
	return groupFromRow(row), nil
}

// GetGroup returns the group of tenant's directory or ErrNotFound.
func (m *Directory) GetGroup(ctx context.Context, tenant, id string) (Group, error) {
	row, err := m.db.GetSCIMGroup(ctx, tenant, id)
	if err != nil {
		return Group{}, storeErr(ctx, err)
	}
	return groupFromRow(row), nil
}

// ListGroups returns every group of tenant's directory matching filter.
func (m *Directory) ListGroups(ctx context.Context, tenant string, filter Filter) ([]Group, error) {
	rows, err := m.db.ListSCIMGroups(ctx, tenant)
	if err != nil {
		return nil, storeErr(ctx, err)
	}
	out := make([]Group, 0, len(rows))
	for _, r := range rows {
		if filter.Match("displayName", r.DisplayName) {
			out = append(out, groupFromRow(r))
		}
	}
	return out, nil
}

// ReplaceGroup overwrites the stored group. An empty displayName is refused,
// and a displayName that another group of the tenant carries is refused with
// ErrConflict, because a layer's `groups:` filter names a group by its
// displayName.
//
// Spec: §6.3.1
func (m *Directory) ReplaceGroup(ctx context.Context, tenant, id string, g Group) (Group, error) {
	return m.PatchGroup(ctx, tenant, id, func(Group) (Group, error) { return g, nil })
}

// PatchGroup applies apply to a copy of the stored group, members included,
// and writes the result under the version rule of PatchUser.
//
// Spec: §6.3.1
func (m *Directory) PatchGroup(ctx context.Context, tenant, id string, apply func(Group) (Group, error)) (Group, error) {
	defer m.locks.lock("g\x00" + tenant + "\x00" + id)()
	var applyErr error
	step := func(row store.SCIMGroup) (store.SCIMGroup, error) {
		next, err := apply(groupFromRow(row))
		if err == nil {
			err = validGroup(next)
		}
		if err != nil {
			applyErr = err
			return store.SCIMGroup{}, err
		}
		row.DisplayName, row.MemberIDs = next.DisplayName, next.MemberIDs
		return row, nil
	}
	for attempt := range maxWriteAttempts {
		applyErr = nil
		out, err := m.updateGroup(ctx, tenant, id, step)
		if applyErr != nil {
			return Group{}, applyErr
		}
		if !errors.Is(err, store.ErrSCIMStale) {
			if err != nil {
				return Group{}, storeErr(ctx, err)
			}
			return groupFromRow(out), nil
		}
		if err := retryPause(ctx, attempt); err != nil {
			return Group{}, err
		}
	}
	return Group{}, ErrBusy
}

// updateGroup is updateUser for a group and its members.
func (m *Directory) updateGroup(ctx context.Context, tenant, id string, step func(store.SCIMGroup) (store.SCIMGroup, error)) (store.SCIMGroup, error) {
	if l, ok := m.db.(rowLocker); ok {
		return l.UpdateSCIMGroupLocked(ctx, tenant, id, step)
	}
	row, err := m.db.GetSCIMGroup(ctx, tenant, id)
	if err != nil {
		return store.SCIMGroup{}, err
	}
	next, err := step(row)
	if err != nil {
		return store.SCIMGroup{}, err
	}
	return m.db.UpdateSCIMGroup(ctx, next)
}

// rowLocker is the in-process capability of a metadata store that reads a
// SCIM resource under a lock inside the write transaction, applies a change
// there, and writes it at the version it read, so writers on different
// replicas wait for each other instead of retrying. The SQLite and Postgres
// stores offer it. It takes a function, so it is not part of the
// wire-serializable SCIMDirectoryStore SPI (§9.3), and the directory falls
// back to the versioned read and update on a store without it.
//
// Spec: §6.3.1
type rowLocker interface {
	UpdateSCIMUserLocked(ctx context.Context, tenantID, id string, apply func(store.SCIMUser) (store.SCIMUser, error)) (store.SCIMUser, error)
	UpdateSCIMGroupLocked(ctx context.Context, tenantID, id string, apply func(store.SCIMGroup) (store.SCIMGroup, error)) (store.SCIMGroup, error)
}

// resourceLocks serializes, inside one process, the replaces and patches of
// one resource, so concurrent requests on one replica queue instead of
// invalidating each other's versioned writes. An entry lives only while a
// writer holds or waits for it.
type resourceLocks struct {
	// mu guards m.
	mu sync.Mutex
	m  map[string]*resourceLock
}

type resourceLock struct {
	mu   sync.Mutex
	refs int
}

// lock takes the lock of key and returns its release.
func (r *resourceLocks) lock(key string) func() {
	r.mu.Lock()
	if r.m == nil {
		r.m = map[string]*resourceLock{}
	}
	l := r.m[key]
	if l == nil {
		l = &resourceLock{}
		r.m[key] = l
	}
	l.refs++
	r.mu.Unlock()
	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		r.mu.Lock()
		if l.refs--; l.refs == 0 {
			delete(r.m, key)
		}
		r.mu.Unlock()
	}
}

// DeleteGroup removes the group from tenant's directory; a missing id is a
// no-op.
func (m *Directory) DeleteGroup(ctx context.Context, tenant, id string) error {
	return storeErr(ctx, m.db.DeleteSCIMGroup(ctx, tenant, id))
}

// MembersOf returns userName values for every active user in the named group
// of tenant's directory, for the §4.6 expansion of a request routed to
// tenant, so a group that another tenant's identity provider pushed grants
// nothing. An identity provider deprovisions a user by setting active to
// false and keeps the record, so an inactive member is skipped.
//
// Spec: §4.7.1, §6.3.1
func (m *Directory) MembersOf(ctx context.Context, tenant, groupName string) ([]string, error) {
	out, err := m.db.SCIMGroupMembers(ctx, tenant, groupName)
	return out, storeErr(ctx, err)
}

// errControlCharacter refuses a stored string that holds a control
// character. It answers 400 invalidValue like the other content refusals.
var errControlCharacter = errors.New("scim: a control character is not allowed")

// errUnassignedCodePoint refuses a userName that holds a code point the
// running Unicode version does not assign: a later version can give it a
// case folding that makes two stored names fold alike.
var errUnassignedCodePoint = fmt.Errorf("scim: a code point that Unicode %s does not assign is not allowed", unicode.Version)

// assigned holds every general category of an assigned code point. Go's
// unicode.C also covers the unassigned category Cn, so the C subcategories
// are listed one by one.
var assigned = []*unicode.RangeTable{unicode.L, unicode.M, unicode.N, unicode.P, unicode.S, unicode.Z, unicode.Cc, unicode.Cf, unicode.Co, unicode.Cs}

// hasUnassigned reports whether s holds a code point the running Unicode
// version does not assign.
func hasUnassigned(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool { return !unicode.In(r, assigned...) }) >= 0
}

// ErrFoldHeld refuses a user creation or a userName change in a tenant
// whose directory a start held because its users' recomputed folded
// userName keys collide. The receiver answers it with HTTP 503.
var ErrFoldHeld = errors.New("config.scim_name_fold_collision: this tenant's SCIM directory holds users whose userName values fold to one key under the running Unicode version, so user creations and userName changes are refused until an operator deletes one of them with `podium admin scim users --org <org> --delete <id>`; the registry log names the users")

// FoldHoldMarker is the data-migration marker (§13.4) that records a fold
// collision hold on tenant's directory.
func FoldHoldMarker(tenant string) string { return "scim-name-fold-held:" + tenant }

// migrationMarkers is the part of the metadata store that reads a
// data-migration marker; every store offers it.
type migrationMarkers interface {
	DataMigrationApplied(ctx context.Context, name string) (bool, error)
}

// writable refuses a write that could add a folded key, a user creation or
// a userName change, to a tenant whose directory is held for a fold
// collision. Every other write, revocations included, and reads and the
// groups: expansion do not consult the hold.
//
// Spec: §6.3.1
func (m *Directory) writable(ctx context.Context, tenant string) error {
	mm, ok := m.db.(migrationMarkers)
	if !ok {
		return nil
	}
	held, err := mm.DataMigrationApplied(ctx, FoldHoldMarker(tenant))
	if err != nil {
		return storeErr(ctx, err)
	}
	if held {
		return ErrFoldHeld
	}
	return nil
}

// validUser refuses a user without a userName, and one whose userName,
// externalId, or email holds a control character (Unicode category Cc,
// U+0000 included). Postgres cannot store U+0000 in text, so without the
// check a request that cannot succeed answered 500 there and was retried
// by the identity provider forever, while the other stores accepted it.
//
// Spec: §6.3.1
func validUser(u User) error {
	if u.UserName == "" {
		return errUserNameRequired
	}
	for _, f := range [][2]string{{"userName", u.UserName}, {"externalId", u.ExternalID}, {"email", u.Email}} {
		if hasControl(f[1]) {
			return fmt.Errorf("%w: %s", errControlCharacter, f[0])
		}
	}
	return nil
}

// validNewUserName refuses a userName that a write creates or changes and
// that holds a code point the running Unicode version does not assign. A
// stored userName is not checked again, so a release with a newer Unicode
// version can still deactivate a user an earlier one stored.
func validNewUserName(name string) error {
	if hasUnassigned(name) {
		return fmt.Errorf("%w: userName", errUnassignedCodePoint)
	}
	return nil
}

// renamable refuses a userName change that a held tenant cannot take, and a
// new userName that fails validNewUserName.
func (m *Directory) renamable(ctx context.Context, tenant, name string) error {
	if err := m.writable(ctx, tenant); err != nil {
		return err
	}
	return validNewUserName(name)
}

// validGroup refuses a group without a displayName or with a control
// character in it.
//
// Spec: §6.3.1
func validGroup(g Group) error {
	if g.DisplayName == "" {
		return errDisplayNameRequired
	}
	if hasControl(g.DisplayName) {
		return fmt.Errorf("%w: displayName", errControlCharacter)
	}
	return nil
}

func hasControl(s string) bool {
	return strings.IndexFunc(s, unicode.IsControl) >= 0
}

// retryPause waits before attempt+1 of a write a concurrent writer
// invalidated: a jittered delay that grows with the attempt, so writers on
// several replicas do not retry in lockstep. It returns early with the
// context's error.
func retryPause(ctx context.Context, attempt int) error {
	d := time.Duration(1+rand.IntN(4*(attempt+1))) * time.Millisecond
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// newRandomID returns a random (version 4) UUID. A clock reading is not
// unique: two creations within one clock tick received the same id, and the
// second overwrote the first.
//
// Spec: §6.3.1
func newRandomID() string {
	return uuid.NewString()
}
