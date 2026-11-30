package scim

import (
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
)

// directory is one tenant's users and groups, keyed by id. Its methods take
// no lock: the caller holds mu, for reading or for writing as the method
// requires. Each tenant's directory has its own lock, so a write to one
// tenant never delays a read or a write of another (§4.7.1).
type directory struct {
	// mu guards users, groups, and every record in them. Every uniqueness
	// check and the write it admits run under one write hold, so two
	// concurrent creations cannot both pass the check.
	mu     sync.RWMutex
	users  map[string]User
	groups map[string]Group
}

func newDirectory() *directory {
	return &directory{users: map[string]User{}, groups: map[string]Group{}}
}

// records is a copy of a directory's users and groups.
type records struct {
	users  map[string]User
	groups map[string]Group
}

// snapshot copies the directory's records, member lists included, so a
// failed file-store save can put them back. The caller holds d.mu.
func (d *directory) snapshot() records {
	r := records{users: maps.Clone(d.users), groups: make(map[string]Group, len(d.groups))}
	for id, g := range d.groups {
		g.MemberIDs = slices.Clone(g.MemberIDs)
		r.groups[id] = g
	}
	return r
}

// restore puts back records a snapshot took. The caller holds d.mu for
// writing.
func (d *directory) restore(r records) {
	d.users, d.groups = r.users, r.groups
}

// userNameTaken reports whether a stored user other than the one whose id is
// except carries userName, compared without regard to letter case: RFC 7643
// §4.1.1 declares userName with caseExact false, so Alice@acme.com and
// alice@acme.com name one user.
//
// Spec: §6.3.1
func (d *directory) userNameTaken(userName, except string) bool {
	for id, existing := range d.users {
		if id != except && strings.EqualFold(existing.UserName, userName) {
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

// createUser stores u under tenant with an id from newID when u carries none.
func (d *directory) createUser(tenant string, u User, newID func() string) (User, error) {
	if u.UserName == "" {
		return User{}, errUserNameRequired
	}
	if d.userNameTaken(u.UserName, "") {
		return User{}, ErrConflict
	}
	if u.ID == "" {
		u.ID = "u-" + newID()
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

func (d *directory) listUsers(filter Filter) []User {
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
	return out
}

func (d *directory) replaceUser(id string, u User) (User, error) {
	existing, ok := d.users[id]
	if !ok {
		return User{}, ErrNotFound
	}
	return d.storeUser(existing, u)
}

func (d *directory) patchUser(id string, apply func(User) (User, error)) (User, error) {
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
// uniqueness checks. An empty userName is refused because the group
// expansion returns each member's userName, so a stored empty one would reach
// the §4.6 evaluator as an empty member name. The id, tenant, and creation
// time come from existing.
//
// Spec: §6.3.1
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

// deleteUser removes the user and its memberships.
func (d *directory) deleteUser(id string) {
	delete(d.users, id)
	for gid, g := range d.groups {
		g.MemberIDs = slices.DeleteFunc(slices.Clone(g.MemberIDs), func(mid string) bool { return mid == id })
		d.groups[gid] = g
	}
}

// createGroup stores g under tenant with an id from newID when g carries
// none.
func (d *directory) createGroup(tenant string, g Group, newID func() string) (Group, error) {
	if g.DisplayName == "" {
		return Group{}, errDisplayNameRequired
	}
	if d.displayNameTaken(g.DisplayName, "") {
		return Group{}, ErrConflict
	}
	if g.ID == "" {
		g.ID = "g-" + newID()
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

func (d *directory) listGroups(filter Filter) []Group {
	out := make([]Group, 0, len(d.groups))
	for _, g := range d.groups {
		if !filter.Match("displayName", g.DisplayName) {
			continue
		}
		g.MemberIDs = slices.Clone(g.MemberIDs)
		out = append(out, g)
	}
	return out
}

func (d *directory) replaceGroup(id string, g Group) (Group, error) {
	existing, ok := d.groups[id]
	if !ok {
		return Group{}, ErrNotFound
	}
	return d.storeGroup(existing, g)
}

// patchGroup hands apply its own copy of the member list, so an error it
// returns leaves the stored group unchanged.
func (d *directory) patchGroup(id string, apply func(Group) (Group, error)) (Group, error) {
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
// uniqueness checks. A displayName that another group carries is refused,
// because a layer's `groups:` filter names a group by its displayName.
//
// Spec: §6.3.1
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

// membersOf returns the userName of every active member of the named group.
func (d *directory) membersOf(groupName string) []string {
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
		return out
	}
	return nil
}
