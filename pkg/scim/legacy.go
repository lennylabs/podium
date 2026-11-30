package scim

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/lennylabs/podium/pkg/store"
)

// LegacyFile is the directory document that a release before 0.8.0 wrote to
// PODIUM_SCIM_STORE_PATH: every user and group of the registry, with no
// tenant.
//
// Spec: §6.3.1, §13.12
type LegacyFile struct {
	Users  []LegacyUser  `json:"users"`
	Groups []LegacyGroup `json:"groups"`
}

// LegacyUser is one user record of a LegacyFile.
type LegacyUser struct {
	ID         string
	ExternalID string
	UserName   string
	Email      string
	Active     bool
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// LegacyGroup is one group record of a LegacyFile.
type LegacyGroup struct {
	ID          string
	DisplayName string
	MemberIDs   []string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// ReadLegacyFile reads and parses a legacy directory file.
func ReadLegacyFile(path string) (LegacyFile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return LegacyFile{}, fmt.Errorf("scim: read %s: %w", path, err)
	}
	f, err := ParseLegacyFile(data)
	if err != nil {
		return LegacyFile{}, fmt.Errorf("scim: parse %s: %w", path, err)
	}
	return f, nil
}

// ParseLegacyFile parses the bytes of a legacy directory file. An empty file
// is an empty directory.
func ParseLegacyFile(data []byte) (LegacyFile, error) {
	var f LegacyFile
	if len(data) == 0 {
		return f, nil
	}
	err := json.Unmarshal(data, &f)
	return f, err
}

// ErrImportConflict refuses an import whose file conflicts with the tenant's
// directory, or with itself, in a way the merge rule does not resolve. The
// ImportReport's Conflicts name every conflict, and nothing was written.
var ErrImportConflict = errors.New("scim: import conflicts")

// ImportReport describes an import: the counts the summary prints, a line
// for every merge, mapping, and record or member not imported, and every
// conflict that refused the import.
type ImportReport struct {
	CreatedUsers, CreatedGroups                             int
	MergedUsers, MergedGroups                               int
	NotImportedUsers, NotImportedGroups, NotImportedMembers int
	Notes                                                   []string
	Conflicts                                               []string
}

func (r *ImportReport) note(format string, args ...any) {
	r.Notes = append(r.Notes, fmt.Sprintf(format, args...))
}

func (r *ImportReport) conflict(format string, args ...any) {
	r.Conflicts = append(r.Conflicts, fmt.Sprintf(format, args...))
}

// ImportLegacy imports f into tenant's directory, keeping each record's id,
// names, external id, email, active state, members, and times, and never
// dropping a membership without naming it in the report:
//
//   - Users of the file whose userName values fold to one key are one user:
//     the active one is kept over an inactive one, then the later-modified
//     one, then the smaller id, and members naming a dropped user name the
//     kept one.
//   - A record with an empty or control-character name is not imported, and
//     neither is a member that names no imported user.
//   - With merge, a file user whose folded userName a stored user carries is
//     that stored user, and a file group whose displayName a stored group
//     carries adds its members to the stored group. Without merge, a file
//     record whose id, folded userName, or displayName the tenant holds is a
//     conflict. An id that a stored record carries under another name is a
//     conflict either way.
//
// A conflict refuses the import with ErrImportConflict before anything is
// written. A write that fails after the import began removes the records the
// import created and the members it added, and returns the failure.
//
// Spec: §6.3.1
func ImportLegacy(ctx context.Context, db store.SCIMDirectoryStore, tenant string, f LegacyFile, merge bool) (ImportReport, error) {
	var rep ImportReport
	if tenant == "" {
		return rep, errTenantRequired
	}
	p := importPlan{tenant: tenant, merge: merge, rep: &rep}
	if err := p.load(ctx, db); err != nil {
		return rep, err
	}
	p.planUsers(f.Users)
	p.planGroups(f.Groups)
	if len(rep.Conflicts) > 0 {
		return rep, fmt.Errorf("%w: %d conflicts; nothing was imported", ErrImportConflict, len(rep.Conflicts))
	}
	return rep, p.apply(ctx, db)
}

// importPlan is the set of writes an import makes, computed before the first
// write so a conflict refuses the import with nothing written.
type importPlan struct {
	tenant string
	merge  bool
	rep    *ImportReport

	storedUsers  map[string]store.SCIMUser // by id
	storedKeys   map[string]store.SCIMUser // by folded userName
	storedGroups map[string]store.SCIMGroup
	storedNames  map[string]store.SCIMGroup

	// target maps a file user id to the id the user has after the import.
	target map[string]string
	users  []store.SCIMUser
	groups []store.SCIMGroup
	// extend holds the members each stored group gains, by group id.
	extend map[string][]string
}

func (p *importPlan) load(ctx context.Context, db store.SCIMDirectoryStore) error {
	users, err := db.ListSCIMUsers(ctx, p.tenant)
	if err != nil {
		return storeErr(err)
	}
	groups, err := db.ListSCIMGroups(ctx, p.tenant)
	if err != nil {
		return storeErr(err)
	}
	p.storedUsers, p.storedKeys = map[string]store.SCIMUser{}, map[string]store.SCIMUser{}
	for _, u := range users {
		p.storedUsers[u.ID], p.storedKeys[u.UserNameKey] = u, u
	}
	p.storedGroups, p.storedNames = map[string]store.SCIMGroup{}, map[string]store.SCIMGroup{}
	for _, g := range groups {
		p.storedGroups[g.ID], p.storedNames[g.DisplayName] = g, g
	}
	p.target, p.extend = map[string]string{}, map[string][]string{}
	return nil
}

// keptUsers drops the users the import cannot store and folds the users that
// share a userName key into one, returning the kept users in file order and
// the kept id of every file id that has one.
func (p *importPlan) keptUsers(users []LegacyUser) ([]LegacyUser, map[string]string) {
	byKey := map[string]int{}
	var kept []LegacyUser
	for _, u := range users {
		if err := validUser(User{ID: u.ID, UserName: u.UserName, ExternalID: u.ExternalID, Email: u.Email}); err != nil || u.ID == "" {
			p.rep.NotImportedUsers++
			p.rep.note("user %q (userName %q) not imported: it has no id, no userName, or a control character", u.ID, u.UserName)
			continue
		}
		key := NameFold(u.UserName)
		i, seen := byKey[key]
		if !seen {
			byKey[key] = len(kept)
			kept = append(kept, u)
			continue
		}
		winner, loser := kept[i], u
		if preferUser(u, kept[i]) {
			winner, loser = u, kept[i]
		}
		kept[i] = winner
		p.rep.MergedUsers++
		p.rep.note("users %s (%q) and %s (%q) share one userName under case folding; kept %s, and its memberships include %s's", winner.ID, winner.UserName, loser.ID, loser.UserName, winner.ID, loser.ID)
	}
	alias := map[string]string{}
	for _, u := range users {
		if i, ok := byKey[NameFold(u.UserName)]; ok && u.ID != "" {
			alias[u.ID] = kept[i].ID
		}
	}
	return kept, alias
}

// preferUser reports whether a is kept over b: the active one, then the
// later-modified one, then the smaller id.
func preferUser(a, b LegacyUser) bool {
	if a.Active != b.Active {
		return a.Active
	}
	if !a.UpdatedAt.Equal(b.UpdatedAt) {
		return a.UpdatedAt.After(b.UpdatedAt)
	}
	return a.ID < b.ID
}

// planUsers decides, for every kept file user, whether the import creates
// it or maps it onto a stored user, and records the conflicts.
func (p *importPlan) planUsers(users []LegacyUser) {
	kept, alias := p.keptUsers(users)
	ids := map[string]bool{}
	for _, u := range kept {
		key := NameFold(u.UserName)
		if ids[u.ID] {
			p.rep.conflict("user %s: the file holds two users with this id and different userName values", u.ID)
			continue
		}
		ids[u.ID] = true
		stored, idTaken := p.storedUsers[u.ID]
		switch {
		case idTaken && stored.UserNameKey != key:
			p.rep.conflict("user %s (%q): the tenant holds this id for userName %q", u.ID, u.UserName, stored.UserName)
		case !idTaken && p.storedKeys[key].ID == "":
			p.target[u.ID] = u.ID
			p.users = append(p.users, store.SCIMUser{TenantID: p.tenant, ID: u.ID, ExternalID: u.ExternalID, UserName: u.UserName,
				UserNameKey: key, Email: u.Email, Active: u.Active, CreatedAt: u.CreatedAt, UpdatedAt: u.UpdatedAt})
		case !p.merge:
			p.rep.conflict("user %s (%q): the tenant holds user %s with the same userName", u.ID, u.UserName, p.storedKeys[key].ID)
		default:
			stored = p.storedKeys[key]
			p.target[u.ID] = stored.ID
			p.rep.MergedUsers++
			p.rep.note("user %s (%q) is the stored user %s (%q); the stored record is kept", u.ID, u.UserName, stored.ID, stored.UserName)
		}
	}
	for from, to := range alias {
		if from != to {
			if id, ok := p.target[to]; ok {
				p.target[from] = id
			}
		}
	}
}

// planGroups decides, for every file group, whether the import creates it or
// extends a stored group, and maps its members onto the users they name
// after the import.
func (p *importPlan) planGroups(groups []LegacyGroup) {
	names := map[string]string{}
	for _, g := range groups {
		if err := validGroup(Group{ID: g.ID, DisplayName: g.DisplayName}); err != nil || g.ID == "" {
			p.rep.NotImportedGroups++
			p.rep.NotImportedMembers += len(g.MemberIDs)
			p.rep.note("group %q (displayName %q) not imported with its %d members: it has no id, no displayName, or a control character", g.ID, g.DisplayName, len(g.MemberIDs))
			continue
		}
		if other, dup := names[g.DisplayName]; dup {
			p.rep.conflict("group %s: the file holds group %s with the same displayName %q", g.ID, other, g.DisplayName)
			continue
		}
		names[g.DisplayName] = g.ID
		members := p.members(g)
		stored, idTaken := p.storedGroups[g.ID]
		named, nameTaken := p.storedNames[g.DisplayName]
		switch {
		case idTaken && stored.DisplayName != g.DisplayName:
			p.rep.conflict("group %s (%q): the tenant holds this id for displayName %q", g.ID, g.DisplayName, stored.DisplayName)
		case !idTaken && !nameTaken:
			p.groups = append(p.groups, store.SCIMGroup{TenantID: p.tenant, ID: g.ID, DisplayName: g.DisplayName,
				MemberIDs: members, CreatedAt: g.CreatedAt, UpdatedAt: g.UpdatedAt})
		case !p.merge:
			p.rep.conflict("group %s (%q): the tenant holds group %s with the same displayName", g.ID, g.DisplayName, named.ID)
		default:
			added := slices.DeleteFunc(members, func(id string) bool { return slices.Contains(named.MemberIDs, id) })
			p.extend[named.ID] = added
			p.rep.MergedGroups++
			p.rep.note("group %s (%q) is the stored group %s; %d members added", g.ID, g.DisplayName, named.ID, len(added))
		}
	}
}

// members maps g's members onto the ids they have after the import, naming
// each member that names no imported user.
func (p *importPlan) members(g LegacyGroup) []string {
	var out []string
	for _, m := range g.MemberIDs {
		id, ok := p.target[m]
		if !ok {
			p.rep.NotImportedMembers++
			p.rep.note("member %s of group %s (%q) not imported: it names no imported user", m, g.ID, g.DisplayName)
			continue
		}
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// apply makes the planned writes. A failure removes what the import created
// and the members it added before it returns.
func (p *importPlan) apply(ctx context.Context, db store.SCIMDirectoryStore) error {
	var created []store.SCIMUser
	var createdGroups []string
	extended := map[string][]string{}
	fail := func(err error) error {
		return p.rollback(ctx, db, created, createdGroups, extended, err)
	}
	for _, u := range p.users {
		if _, err := db.CreateSCIMUser(ctx, u); err != nil {
			return fail(fmt.Errorf("scim: import user %s: %w", u.ID, err))
		}
		created = append(created, u)
		p.rep.CreatedUsers++
	}
	for _, g := range p.groups {
		if _, err := db.CreateSCIMGroup(ctx, g); err != nil {
			return fail(fmt.Errorf("scim: import group %s: %w", g.ID, err))
		}
		createdGroups = append(createdGroups, g.ID)
		p.rep.CreatedGroups++
	}
	dir := NewDirectory(db)
	for id, add := range p.extend {
		if len(add) == 0 {
			continue
		}
		var added []string
		_, err := dir.PatchGroup(ctx, p.tenant, id, func(g Group) (Group, error) {
			added = slices.DeleteFunc(slices.Clone(add), func(m string) bool { return slices.Contains(g.MemberIDs, m) })
			g.MemberIDs = append(g.MemberIDs, added...)
			return g, nil
		})
		if err != nil {
			return fail(fmt.Errorf("scim: import members into group %s: %w", id, err))
		}
		extended[id] = added
	}
	return nil
}

// rollback undoes an import that failed after it began writing, and returns
// cause together with any step of the undo that failed.
func (p *importPlan) rollback(ctx context.Context, db store.SCIMDirectoryStore, users []store.SCIMUser, groups []string, extended map[string][]string, cause error) error {
	var errs []error
	dir := NewDirectory(db)
	for id, added := range extended {
		_, err := dir.PatchGroup(ctx, p.tenant, id, func(g Group) (Group, error) {
			g.MemberIDs = slices.DeleteFunc(g.MemberIDs, func(m string) bool { return slices.Contains(added, m) })
			return g, nil
		})
		errs = append(errs, err)
	}
	for _, id := range groups {
		errs = append(errs, db.DeleteSCIMGroup(ctx, p.tenant, id))
	}
	for _, u := range users {
		errs = append(errs, db.DeleteSCIMUser(ctx, p.tenant, u.ID))
	}
	p.rep.CreatedUsers, p.rep.CreatedGroups = 0, 0
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("%w; undoing the partial import also failed: %v", cause, err)
	}
	return fmt.Errorf("%w; the records the import wrote were removed", cause)
}
