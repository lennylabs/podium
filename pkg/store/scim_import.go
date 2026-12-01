package store

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"slices"
	"time"
)

// SCIMImport is one import of a SCIM directory file of an earlier release
// into a tenant's directory. The store applies it in one transaction that
// holds the tenant's import lock, so it applies whole or not at all and
// imports into one tenant run one at a time.
//
// Spec: §6.3.1
type SCIMImport struct {
	TenantID string
	// Marker, when set, is the data-migration marker (§13.4) the import
	// records in its transaction. An import whose marker is already
	// recorded writes nothing and returns ErrSCIMImportDone.
	Marker string
	// OnlyIntoEmpty refuses, with ErrSCIMNotEmpty, an import into a
	// directory that holds any user or group when the transaction begins.
	OnlyIntoEmpty bool
	// HoldMarker, when set, names the data-migration marker of the tenant's
	// fold collision hold (§6.3.1); an import while it is recorded is
	// ErrSCIMHeld and writes nothing.
	HoldMarker string
	// Users and Groups are created with their ids and times. One that
	// conflicts with a stored record refuses the import with
	// ErrSCIMConflict.
	Users  []SCIMUser
	Groups []SCIMGroup
	// AddMembers adds members to stored groups. A member a group already
	// holds is kept once, and a missing group refuses the import with
	// ErrNotFound.
	AddMembers []SCIMMemberAdd
}

// SCIMMemberAdd adds UserIDs to the members of the stored group GroupID.
type SCIMMemberAdd struct {
	GroupID string
	UserIDs []string
}

// Errors of ImportSCIMDirectory.
var (
	// ErrSCIMImportDone reports an import whose marker an earlier import
	// recorded.
	ErrSCIMImportDone = errors.New("store: scim: import already recorded")
	// ErrSCIMNotEmpty reports an import that requires an empty directory
	// into a directory that holds records.
	ErrSCIMNotEmpty = errors.New("store: scim: directory is not empty")
	// ErrSCIMHeld reports an import into a tenant held for a fold collision.
	ErrSCIMHeld = errors.New("store: scim: the tenant is held for a fold collision")
)

// ImportSCIMDirectory implements SCIMDirectoryStore on the memory store. The
// tenant's directory lock is the import lock: it is held from the marker and
// emptiness checks through the last write, and the writes land on copies
// that replace the directory only when every one of them succeeded.
func (m *Memory) ImportSCIMDirectory(_ context.Context, imp SCIMImport) error {
	d := m.scim.dir(imp.TenantID, true)
	d.mu.Lock()
	defer d.mu.Unlock()
	m.mu.Lock()
	done, held := imp.Marker != "" && m.migrations[imp.Marker], imp.HoldMarker != "" && m.migrations[imp.HoldMarker]
	m.mu.Unlock()
	if done {
		return ErrSCIMImportDone
	}
	if held {
		return ErrSCIMHeld
	}
	if imp.OnlyIntoEmpty && len(d.users)+len(d.groups) > 0 {
		return ErrSCIMNotEmpty
	}
	next := &memSCIMDir{users: maps.Clone(d.users), groups: maps.Clone(d.groups)}
	if err := next.apply(imp); err != nil {
		return err
	}
	d.users, d.groups = next.users, next.groups
	if imp.Marker != "" {
		m.mu.Lock()
		m.migrations[imp.Marker] = true
		m.mu.Unlock()
	}
	return nil
}

// apply makes imp's writes on d, whose maps the caller owns.
func (d *memSCIMDir) apply(imp SCIMImport) error {
	now := normalizeMark(time.Now())
	for _, u := range imp.Users {
		if u.UserNameKey == "" {
			return ErrSCIMKeyRequired
		}
		if _, ok := d.users[u.ID]; ok || d.nameTaken(u.UserNameKey, "") {
			return ErrSCIMConflict
		}
		u.CreatedAt, u.UpdatedAt = importMarks(u.CreatedAt, u.UpdatedAt, now)
		u.Version = 1
		d.users[u.ID] = u
	}
	for _, g := range imp.Groups {
		if _, ok := d.groups[g.ID]; ok || d.displayTaken(g.DisplayName, "") {
			return ErrSCIMConflict
		}
		g.CreatedAt, g.UpdatedAt = importMarks(g.CreatedAt, g.UpdatedAt, now)
		g.MemberIDs = dedupeIDs(g.MemberIDs)
		g.Version = 1
		d.groups[g.ID] = g
	}
	for _, add := range imp.AddMembers {
		g, ok := d.groups[add.GroupID]
		if !ok {
			return ErrNotFound
		}
		g.MemberIDs = dedupeIDs(append(slices.Clone(g.MemberIDs), add.UserIDs...))
		g.UpdatedAt = now
		g.Version++
		d.groups[g.ID] = g
	}
	return nil
}

// importMarks returns a record's creation and modification times, taking
// now for a zero creation time and the creation time for a zero
// modification time.
func importMarks(created, updated, now time.Time) (time.Time, time.Time) {
	if created.IsZero() {
		created = now
	}
	if updated.IsZero() {
		updated = created
	}
	return normalizeMark(created), normalizeMark(updated)
}

// RekeySCIMUsers implements SCIMDirectoryStore on the memory store.
func (m *Memory) RekeySCIMUsers(_ context.Context, tenantID string, keys map[string]string) error {
	d := m.scim.dir(tenantID, false)
	if d == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	next := maps.Clone(d.users)
	if err := rekeyMemory(next, keys); err != nil {
		return err
	}
	d.users = next
	return nil
}

// importTenantLock takes the tenant's import lock inside the transaction:
// a transaction-scoped advisory lock on Postgres, keyed like the overlap lock
// by a 64-bit hash of a namespaced string whose parts the unit separator
// joins. A SQLite import runs in a BEGIN IMMEDIATE transaction, which already
// holds the database write lock.
func (d scimSQL) importTenantLock(ctx context.Context, tx sqlExec, tenantID string) error {
	if !d.pg {
		return nil
	}
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "podium.scim_import\x1f"+tenantID)
	return err
}

// migrationsTable is the store-wide data-migration table as an org
// connection names it.
func (d scimSQL) migrationsTable() string {
	if d.pg {
		return "public.data_migrations"
	}
	return "data_migrations"
}

// importDirectory applies imp inside the caller's transaction.
//
// Spec: §6.3.1
func (d scimSQL) importDirectory(ctx context.Context, tx sqlExec, imp SCIMImport) error {
	if err := d.importTenantLock(ctx, tx, imp.TenantID); err != nil {
		return err
	}
	if err := d.importPreconditions(ctx, tx, imp); err != nil {
		return err
	}
	for _, u := range imp.Users {
		if _, err := d.createUser(ctx, tx, u); err != nil {
			return err
		}
	}
	for _, g := range imp.Groups {
		if _, err := d.createGroup(ctx, tx, g); err != nil {
			return err
		}
	}
	for _, add := range imp.AddMembers {
		_, err := d.lockedUpdateGroup(ctx, tx, imp.TenantID, add.GroupID, func(g SCIMGroup) (SCIMGroup, error) {
			g.MemberIDs = append(g.MemberIDs, add.UserIDs...)
			return g, nil
		})
		if err != nil {
			return err
		}
	}
	if imp.Marker == "" {
		return nil
	}
	_, err := tx.ExecContext(ctx, d.q(`INSERT INTO `+d.migrationsTable()+` (name, applied_at) VALUES (?, ?)`), imp.Marker, d.tm(time.Now().UTC()))
	return err
}

// importPreconditions refuses an import whose marker is recorded, or that
// requires an empty directory that holds records.
func (d scimSQL) importPreconditions(ctx context.Context, tx sqlExec, imp SCIMImport) error {
	for _, mark := range []struct {
		name string
		err  error
	}{{imp.Marker, ErrSCIMImportDone}, {imp.HoldMarker, ErrSCIMHeld}} {
		if mark.name == "" {
			continue
		}
		var one int
		err := tx.QueryRowContext(ctx, d.q(`SELECT 1 FROM `+d.migrationsTable()+` WHERE name = ?`), mark.name).Scan(&one)
		if err == nil {
			return mark.err
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	if !imp.OnlyIntoEmpty {
		return nil
	}
	var n int
	err := tx.QueryRowContext(ctx, d.q(`SELECT (SELECT COUNT(*) FROM scim_users WHERE tenant_id = ?) + (SELECT COUNT(*) FROM scim_groups WHERE tenant_id = ?)`),
		imp.TenantID, imp.TenantID).Scan(&n)
	if err != nil {
		return err
	}
	if n > 0 {
		return ErrSCIMNotEmpty
	}
	return nil
}

// rekeyUsers writes the userName keys of keys, by user id, inside the
// caller's transaction, and advances each user's version so a versioned
// write that read the earlier key fails as stale. It first moves every
// changed key to a value no folded name takes, so a permutation of keys
// among users never trips the unique index halfway.
func (d scimSQL) rekeyUsers(ctx context.Context, tx sqlExec, tenantID string, keys map[string]string) error {
	ids := slices.Sorted(maps.Keys(keys))
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, d.q(`UPDATE scim_users SET user_name_fold = ? WHERE tenant_id = ? AND id = ?`), "\x01rekey\x01"+id, tenantID, id); err != nil {
			return err
		}
	}
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, d.q(`UPDATE scim_users SET user_name_fold = ?, version = version + 1 WHERE tenant_id = ? AND id = ?`), keys[id], tenantID, id); err != nil {
			return conflictOr(err)
		}
	}
	return nil
}

// ImportSCIMDirectory implements SCIMDirectoryStore on SQLite, in a BEGIN
// IMMEDIATE transaction.
//
// Spec: §6.3.1
func (s *SQLite) ImportSCIMDirectory(ctx context.Context, imp SCIMImport) error {
	return s.immediateTx(ctx, func(ex sqlExec) error { return sqliteSCIM.importDirectory(ctx, ex, imp) })
}

// RekeySCIMUsers implements SCIMDirectoryStore on SQLite.
func (s *SQLite) RekeySCIMUsers(ctx context.Context, tenantID string, keys map[string]string) error {
	return s.immediateTx(ctx, func(ex sqlExec) error { return sqliteSCIM.rekeyUsers(ctx, ex, tenantID, keys) })
}

// ImportSCIMDirectory implements SCIMDirectoryStore on Postgres, in one
// transaction on the tenant's schema that takes the tenant's advisory lock.
//
// Spec: §6.3.1
func (p *Postgres) ImportSCIMDirectory(ctx context.Context, imp SCIMImport) error {
	_, err := pgSCIMValue(ctx, p, imp.TenantID, true, noValue(func(ex sqlExec) error { return pgSCIM.importDirectory(ctx, ex, imp) }))
	return err
}

// RekeySCIMUsers implements SCIMDirectoryStore on Postgres.
func (p *Postgres) RekeySCIMUsers(ctx context.Context, tenantID string, keys map[string]string) error {
	_, err := pgSCIMValue(ctx, p, tenantID, true, noValue(func(ex sqlExec) error { return pgSCIM.rekeyUsers(ctx, ex, tenantID, keys) }))
	return err
}

// SCIMFoldResolution is one resolution of a fold collision hold (§6.3.1):
// the deletion of a user and, when no collision remains, the tenant's
// recomputed keys and the release of its hold, applied in one transaction.
type SCIMFoldResolution struct {
	TenantID string
	// DeleteUserID is the user to delete. A user already gone is no error.
	DeleteUserID string
	// Release writes Keys and removes HoldMarker in the same transaction.
	Release    bool
	Keys       map[string]string
	HoldMarker string
}

// ResolveSCIMFoldHold implements SCIMDirectoryStore on the memory store.
func (m *Memory) ResolveSCIMFoldHold(_ context.Context, r SCIMFoldResolution) error {
	d := m.scim.dir(r.TenantID, true)
	d.mu.Lock()
	defer d.mu.Unlock()
	users, groups := maps.Clone(d.users), maps.Clone(d.groups)
	delete(users, r.DeleteUserID)
	for gid, g := range groups {
		if slices.Contains(g.MemberIDs, r.DeleteUserID) {
			g.MemberIDs = slices.DeleteFunc(slices.Clone(g.MemberIDs), func(id string) bool { return id == r.DeleteUserID })
			g.Version++
			groups[gid] = g
		}
	}
	if r.Release {
		if err := rekeyMemory(users, r.Keys); err != nil {
			return err
		}
	}
	d.users, d.groups = users, groups
	if r.Release {
		m.mu.Lock()
		delete(m.migrations, r.HoldMarker)
		m.mu.Unlock()
	}
	return nil
}

// rekeyMemory writes keys into users, which the caller owns, advancing the
// version of each user whose key changes, and refuses keys that give two
// users one key.
func rekeyMemory(users map[string]SCIMUser, keys map[string]string) error {
	for id, key := range keys {
		if u, ok := users[id]; ok && u.UserNameKey != key {
			u.UserNameKey = key
			u.Version++
			users[id] = u
		}
	}
	seen := map[string]bool{}
	for _, u := range users {
		if seen[u.UserNameKey] {
			return ErrSCIMConflict
		}
		seen[u.UserNameKey] = true
	}
	return nil
}

// resolveFoldHold applies r inside the caller's transaction.
//
// Spec: §6.3.1
func (d scimSQL) resolveFoldHold(ctx context.Context, tx sqlExec, r SCIMFoldResolution) error {
	if err := d.deleteUser(ctx, tx, r.TenantID, r.DeleteUserID); err != nil {
		return err
	}
	if !r.Release {
		return nil
	}
	if err := d.rekeyUsers(ctx, tx, r.TenantID, r.Keys); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, d.q(`DELETE FROM `+d.migrationsTable()+` WHERE name = ?`), r.HoldMarker)
	return err
}

// ResolveSCIMFoldHold implements SCIMDirectoryStore on SQLite.
//
// Spec: §6.3.1
func (s *SQLite) ResolveSCIMFoldHold(ctx context.Context, r SCIMFoldResolution) error {
	return s.immediateTx(ctx, func(ex sqlExec) error { return sqliteSCIM.resolveFoldHold(ctx, ex, r) })
}

// ResolveSCIMFoldHold implements SCIMDirectoryStore on Postgres.
//
// Spec: §6.3.1
func (p *Postgres) ResolveSCIMFoldHold(ctx context.Context, r SCIMFoldResolution) error {
	_, err := pgSCIMValue(ctx, p, r.TenantID, true, noValue(func(ex sqlExec) error { return pgSCIM.resolveFoldHold(ctx, ex, r) }))
	return err
}
