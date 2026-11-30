package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/lib/pq"
	"github.com/mattn/go-sqlite3"
)

// scimTableStmts create the §6.3.1 SCIM directory tables. bool and ts are
// the backend's boolean and timestamp types. Every row carries its tenant,
// and the unique indexes of scimIndexStmts enforce the per-tenant uniqueness
// of a userName key and of a displayName.
//
// Spec: §4.7.1, §6.3.1
func scimTableStmts(boolType, ts string) []string {
	return []string{
		`CREATE TABLE IF NOT EXISTS scim_users (
			tenant_id TEXT NOT NULL,
			id TEXT NOT NULL,
			user_name TEXT NOT NULL,
			user_name_fold TEXT NOT NULL,
			external_id TEXT NOT NULL DEFAULT '',
			email TEXT NOT NULL DEFAULT '',
			active ` + boolType + ` NOT NULL,
			version BIGINT NOT NULL,
			created_at ` + ts + ` NOT NULL,
			updated_at ` + ts + ` NOT NULL,
			PRIMARY KEY (tenant_id, id)
		)`,
		`CREATE TABLE IF NOT EXISTS scim_groups (
			tenant_id TEXT NOT NULL,
			id TEXT NOT NULL,
			display_name TEXT NOT NULL,
			version BIGINT NOT NULL,
			created_at ` + ts + ` NOT NULL,
			updated_at ` + ts + ` NOT NULL,
			PRIMARY KEY (tenant_id, id)
		)`,
		`CREATE TABLE IF NOT EXISTS scim_group_members (
			tenant_id TEXT NOT NULL,
			group_id TEXT NOT NULL,
			user_id TEXT NOT NULL,
			ord BIGINT NOT NULL,
			PRIMARY KEY (tenant_id, group_id, user_id)
		)`,
	}
}

// scimIndexStmts create the uniqueness and lookup indexes of the SCIM tables.
var scimIndexStmts = []string{
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_scim_users_name ON scim_users(tenant_id, user_name_fold)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_scim_groups_name ON scim_groups(tenant_id, display_name)`,
	`CREATE INDEX IF NOT EXISTS idx_scim_members_user ON scim_group_members(tenant_id, user_id)`,
}

// scimSQL is the dialect of the SCIM statements: attSQL's placeholders and
// time arguments.
type scimSQL struct{ attSQL }

var (
	sqliteSCIM = scimSQL{attSQL{}}
	pgSCIM     = scimSQL{attSQL{pg: true}}
)

// isUniqueViolation reports whether err is a unique or primary-key
// violation on either backend.
func isUniqueViolation(err error) bool {
	var pqErr *pq.Error
	if errors.As(err, &pqErr) {
		return pqErr.Code == "23505"
	}
	var liteErr sqlite3.Error
	if errors.As(err, &liteErr) {
		return liteErr.ExtendedCode == sqlite3.ErrConstraintUnique || liteErr.ExtendedCode == sqlite3.ErrConstraintPrimaryKey
	}
	return false
}

// conflictOr maps a unique violation to ErrSCIMConflict.
func conflictOr(err error) error {
	if isUniqueViolation(err) {
		return ErrSCIMConflict
	}
	return err
}

const scimUserCols = `tenant_id, id, external_id, user_name, user_name_fold, email, active, version, created_at, updated_at`

func scanSCIMUser(sc rowScanner) (SCIMUser, error) {
	var u SCIMUser
	var created, updated timeCol
	if err := sc.Scan(&u.TenantID, &u.ID, &u.ExternalID, &u.UserName, &u.UserNameKey, &u.Email, &u.Active, &u.Version, &created, &updated); err != nil {
		return SCIMUser{}, err
	}
	u.CreatedAt, u.UpdatedAt = created.t, updated.t
	return u, nil
}

func (d scimSQL) createUser(ctx context.Context, ex sqlExec, u SCIMUser) (SCIMUser, error) {
	if u.UserNameKey == "" {
		return SCIMUser{}, ErrSCIMKeyRequired
	}
	now := time.Now().UTC()
	if u.CreatedAt.IsZero() {
		u.CreatedAt = now
	}
	if u.UpdatedAt.IsZero() {
		u.UpdatedAt = u.CreatedAt
	}
	u.Version = 1
	_, err := ex.ExecContext(ctx, d.q(`INSERT INTO scim_users
		(tenant_id, id, user_name, user_name_fold, external_id, email, active, version, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
		u.TenantID, u.ID, u.UserName, u.UserNameKey, u.ExternalID, u.Email, u.Active, u.Version,
		d.tm(u.CreatedAt), d.tm(u.UpdatedAt))
	if err != nil {
		return SCIMUser{}, conflictOr(err)
	}
	u.CreatedAt, u.UpdatedAt = normalizeMark(u.CreatedAt), normalizeMark(u.UpdatedAt)
	return u, nil
}

func (d scimSQL) getUser(ctx context.Context, ex sqlExec, tenantID, id string) (SCIMUser, error) {
	u, err := scanSCIMUser(ex.QueryRowContext(ctx, d.q(`SELECT `+scimUserCols+` FROM scim_users WHERE tenant_id = ? AND id = ?`), tenantID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return SCIMUser{}, ErrNotFound
	}
	return u, err
}

func (d scimSQL) listUsers(ctx context.Context, ex sqlExec, tenantID string) ([]SCIMUser, error) {
	rows, err := ex.QueryContext(ctx, d.q(`SELECT `+scimUserCols+` FROM scim_users WHERE tenant_id = ? ORDER BY id`), tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []SCIMUser
	for rows.Next() {
		u, err := scanSCIMUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// staleOrMissing tells a version mismatch from a missing row after an
// update matched no row.
func (d scimSQL) staleOrMissing(ctx context.Context, ex sqlExec, table, tenantID, id string) error {
	var one int
	err := ex.QueryRowContext(ctx, d.q(`SELECT 1 FROM `+table+` WHERE tenant_id = ? AND id = ?`), tenantID, id).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	return ErrSCIMStale
}

func (d scimSQL) updateUser(ctx context.Context, ex sqlExec, u SCIMUser) (SCIMUser, error) {
	if u.UserNameKey == "" {
		return SCIMUser{}, ErrSCIMKeyRequired
	}
	now := time.Now().UTC()
	res, err := ex.ExecContext(ctx, d.q(`UPDATE scim_users SET
			user_name = ?, user_name_fold = ?, external_id = ?, email = ?, active = ?,
			version = version + 1, updated_at = ?
		WHERE tenant_id = ? AND id = ? AND version = ?`),
		u.UserName, u.UserNameKey, u.ExternalID, u.Email, u.Active, d.tm(now),
		u.TenantID, u.ID, u.Version)
	if err != nil {
		return SCIMUser{}, conflictOr(err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return SCIMUser{}, err
	} else if n == 0 {
		return SCIMUser{}, d.staleOrMissing(ctx, ex, "scim_users", u.TenantID, u.ID)
	}
	return d.getUser(ctx, ex, u.TenantID, u.ID)
}

// deleteUser removes the user and its memberships, and advances the version
// of every group that held it.
func (d scimSQL) deleteUser(ctx context.Context, ex sqlExec, tenantID, id string) error {
	if _, err := ex.ExecContext(ctx, d.q(`UPDATE scim_groups SET version = version + 1
		WHERE tenant_id = ? AND id IN (SELECT group_id FROM scim_group_members WHERE tenant_id = ? AND user_id = ?)`),
		tenantID, tenantID, id); err != nil {
		return err
	}
	if _, err := ex.ExecContext(ctx, d.q(`DELETE FROM scim_group_members WHERE tenant_id = ? AND user_id = ?`), tenantID, id); err != nil {
		return err
	}
	_, err := ex.ExecContext(ctx, d.q(`DELETE FROM scim_users WHERE tenant_id = ? AND id = ?`), tenantID, id)
	return err
}

const scimGroupCols = `tenant_id, id, display_name, version, created_at, updated_at`

func scanSCIMGroup(sc rowScanner) (SCIMGroup, error) {
	var g SCIMGroup
	var created, updated timeCol
	if err := sc.Scan(&g.TenantID, &g.ID, &g.DisplayName, &g.Version, &created, &updated); err != nil {
		return SCIMGroup{}, err
	}
	g.CreatedAt, g.UpdatedAt = created.t, updated.t
	return g, nil
}

// writeMembers replaces the group's member rows with ids, in order. The
// caller runs it in the transaction that writes the group row.
func (d scimSQL) writeMembers(ctx context.Context, ex sqlExec, tenantID, groupID string, ids []string) error {
	if _, err := ex.ExecContext(ctx, d.q(`DELETE FROM scim_group_members WHERE tenant_id = ? AND group_id = ?`), tenantID, groupID); err != nil {
		return err
	}
	const batch = 200
	for start := 0; start < len(ids); start += batch {
		end := min(start+batch, len(ids))
		var b strings.Builder
		b.WriteString(`INSERT INTO scim_group_members (tenant_id, group_id, user_id, ord) VALUES `)
		args := make([]any, 0, 4*(end-start))
		for i := start; i < end; i++ {
			if i > start {
				b.WriteString(", ")
			}
			b.WriteString("(?, ?, ?, ?)")
			args = append(args, tenantID, groupID, ids[i], i)
		}
		if _, err := ex.ExecContext(ctx, d.q(b.String()), args...); err != nil {
			return err
		}
	}
	return nil
}

func (d scimSQL) members(ctx context.Context, ex sqlExec, tenantID, groupID string) ([]string, error) {
	rows, err := ex.QueryContext(ctx, d.q(`SELECT user_id FROM scim_group_members WHERE tenant_id = ? AND group_id = ? ORDER BY ord`), tenantID, groupID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func (d scimSQL) createGroup(ctx context.Context, tx sqlExec, g SCIMGroup) (SCIMGroup, error) {
	now := time.Now().UTC()
	if g.CreatedAt.IsZero() {
		g.CreatedAt = now
	}
	if g.UpdatedAt.IsZero() {
		g.UpdatedAt = g.CreatedAt
	}
	g.Version = 1
	if _, err := tx.ExecContext(ctx, d.q(`INSERT INTO scim_groups (tenant_id, id, display_name, version, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?)`), g.TenantID, g.ID, g.DisplayName, g.Version, d.tm(g.CreatedAt), d.tm(g.UpdatedAt)); err != nil {
		return SCIMGroup{}, conflictOr(err)
	}
	g.MemberIDs = dedupeIDs(g.MemberIDs)
	if err := d.writeMembers(ctx, tx, g.TenantID, g.ID, g.MemberIDs); err != nil {
		return SCIMGroup{}, err
	}
	g.CreatedAt, g.UpdatedAt = normalizeMark(g.CreatedAt), normalizeMark(g.UpdatedAt)
	return g, nil
}

func (d scimSQL) getGroup(ctx context.Context, ex sqlExec, tenantID, id string) (SCIMGroup, error) {
	g, err := scanSCIMGroup(ex.QueryRowContext(ctx, d.q(`SELECT `+scimGroupCols+` FROM scim_groups WHERE tenant_id = ? AND id = ?`), tenantID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return SCIMGroup{}, ErrNotFound
	}
	if err != nil {
		return SCIMGroup{}, err
	}
	g.MemberIDs, err = d.members(ctx, ex, tenantID, id)
	return g, err
}

func (d scimSQL) listGroups(ctx context.Context, ex sqlExec, tenantID string) ([]SCIMGroup, error) {
	rows, err := ex.QueryContext(ctx, d.q(`SELECT `+scimGroupCols+` FROM scim_groups WHERE tenant_id = ? ORDER BY id`), tenantID)
	if err != nil {
		return nil, err
	}
	var out []SCIMGroup
	for rows.Next() {
		g, err := scanSCIMGroup(rows)
		if err != nil {
			_ = rows.Close()
			return nil, err
		}
		out = append(out, g)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	for i := range out {
		if out[i].MemberIDs, err = d.members(ctx, ex, tenantID, out[i].ID); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (d scimSQL) updateGroup(ctx context.Context, tx sqlExec, g SCIMGroup) (SCIMGroup, error) {
	res, err := tx.ExecContext(ctx, d.q(`UPDATE scim_groups SET display_name = ?, version = version + 1, updated_at = ?
		WHERE tenant_id = ? AND id = ? AND version = ?`),
		g.DisplayName, d.tm(time.Now().UTC()), g.TenantID, g.ID, g.Version)
	if err != nil {
		return SCIMGroup{}, conflictOr(err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return SCIMGroup{}, err
	} else if n == 0 {
		return SCIMGroup{}, d.staleOrMissing(ctx, tx, "scim_groups", g.TenantID, g.ID)
	}
	if err := d.writeMembers(ctx, tx, g.TenantID, g.ID, dedupeIDs(g.MemberIDs)); err != nil {
		return SCIMGroup{}, err
	}
	return d.getGroup(ctx, tx, g.TenantID, g.ID)
}

func (d scimSQL) deleteGroup(ctx context.Context, tx sqlExec, tenantID, id string) error {
	if _, err := tx.ExecContext(ctx, d.q(`DELETE FROM scim_group_members WHERE tenant_id = ? AND group_id = ?`), tenantID, id); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, d.q(`DELETE FROM scim_groups WHERE tenant_id = ? AND id = ?`), tenantID, id)
	return err
}

func (d scimSQL) groupMembers(ctx context.Context, ex sqlExec, tenantID, displayName string) ([]string, error) {
	var groupID string
	err := ex.QueryRowContext(ctx, d.q(`SELECT id FROM scim_groups WHERE tenant_id = ? AND display_name = ?`), tenantID, displayName).Scan(&groupID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rows, err := ex.QueryContext(ctx, d.q(`SELECT u.user_name FROM scim_group_members m
		JOIN scim_users u ON u.tenant_id = m.tenant_id AND u.id = m.user_id
		WHERE m.tenant_id = ? AND m.group_id = ? AND u.active = ?
		ORDER BY m.ord`), tenantID, groupID, true)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []string{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

// dedupeIDs drops repeated ids, keeping the first of each.
func dedupeIDs(ids []string) []string {
	seen := make(map[string]struct{}, len(ids))
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

// inTx runs fn in a transaction on begin's connection and commits it.
func inTx(ctx context.Context, begin func(context.Context, *sql.TxOptions) (*sql.Tx, error), fn func(tx *sql.Tx) error) error {
	tx, err := begin(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// txValue runs fn in a transaction on begin's connection, commits it, and
// returns fn's value.
func txValue[T any](ctx context.Context, begin func(context.Context, *sql.TxOptions) (*sql.Tx, error), fn func(ex sqlExec) (T, error)) (out T, err error) {
	err = inTx(ctx, begin, func(tx *sql.Tx) (err error) {
		out, err = fn(tx)
		return err
	})
	return out, err
}

// pgSCIMValue runs fn on a connection pinned to the tenant's org schema, in
// a transaction when write is set, and returns fn's value.
func pgSCIMValue[T any](ctx context.Context, p *Postgres, tenantID string, write bool, fn func(ex sqlExec) (T, error)) (out T, err error) {
	err = p.pgSCIMDo(ctx, tenantID, func(c *sql.Conn) (err error) {
		if write {
			out, err = txValue(ctx, c.BeginTx, fn)
		} else {
			out, err = fn(c)
		}
		return err
	})
	return out, err
}

// noValue adapts a write that returns only an error to txValue and
// pgSCIMValue.
func noValue(fn func(ex sqlExec) error) func(ex sqlExec) (struct{}, error) {
	return func(ex sqlExec) (struct{}, error) { return struct{}{}, fn(ex) }
}

// ----- SQLite ------------------------------------------------------------

// CreateSCIMUser implements SCIMDirectoryStore.
func (s *SQLite) CreateSCIMUser(ctx context.Context, u SCIMUser) (SCIMUser, error) {
	return sqliteSCIM.createUser(ctx, s.db, u)
}

// GetSCIMUser implements SCIMDirectoryStore.
func (s *SQLite) GetSCIMUser(ctx context.Context, tenantID, id string) (SCIMUser, error) {
	return sqliteSCIM.getUser(ctx, s.db, tenantID, id)
}

// ListSCIMUsers implements SCIMDirectoryStore.
func (s *SQLite) ListSCIMUsers(ctx context.Context, tenantID string) ([]SCIMUser, error) {
	return sqliteSCIM.listUsers(ctx, s.db, tenantID)
}

// UpdateSCIMUser implements SCIMDirectoryStore.
func (s *SQLite) UpdateSCIMUser(ctx context.Context, u SCIMUser) (SCIMUser, error) {
	return txValue(ctx, s.db.BeginTx, func(ex sqlExec) (SCIMUser, error) { return sqliteSCIM.updateUser(ctx, ex, u) })
}

// DeleteSCIMUser implements SCIMDirectoryStore.
func (s *SQLite) DeleteSCIMUser(ctx context.Context, tenantID, id string) error {
	_, err := txValue(ctx, s.db.BeginTx, noValue(func(ex sqlExec) error { return sqliteSCIM.deleteUser(ctx, ex, tenantID, id) }))
	return err
}

// CreateSCIMGroup implements SCIMDirectoryStore.
func (s *SQLite) CreateSCIMGroup(ctx context.Context, g SCIMGroup) (SCIMGroup, error) {
	return txValue(ctx, s.db.BeginTx, func(ex sqlExec) (SCIMGroup, error) { return sqliteSCIM.createGroup(ctx, ex, g) })
}

// GetSCIMGroup implements SCIMDirectoryStore.
func (s *SQLite) GetSCIMGroup(ctx context.Context, tenantID, id string) (SCIMGroup, error) {
	return sqliteSCIM.getGroup(ctx, s.db, tenantID, id)
}

// ListSCIMGroups implements SCIMDirectoryStore.
func (s *SQLite) ListSCIMGroups(ctx context.Context, tenantID string) ([]SCIMGroup, error) {
	return sqliteSCIM.listGroups(ctx, s.db, tenantID)
}

// UpdateSCIMGroup implements SCIMDirectoryStore.
func (s *SQLite) UpdateSCIMGroup(ctx context.Context, g SCIMGroup) (SCIMGroup, error) {
	return txValue(ctx, s.db.BeginTx, func(ex sqlExec) (SCIMGroup, error) { return sqliteSCIM.updateGroup(ctx, ex, g) })
}

// DeleteSCIMGroup implements SCIMDirectoryStore.
func (s *SQLite) DeleteSCIMGroup(ctx context.Context, tenantID, id string) error {
	_, err := txValue(ctx, s.db.BeginTx, noValue(func(ex sqlExec) error { return sqliteSCIM.deleteGroup(ctx, ex, tenantID, id) }))
	return err
}

// SCIMGroupMembers implements SCIMDirectoryStore.
func (s *SQLite) SCIMGroupMembers(ctx context.Context, tenantID, displayName string) ([]string, error) {
	return sqliteSCIM.groupMembers(ctx, s.db, tenantID, displayName)
}

// ----- Postgres ----------------------------------------------------------

// pgSCIMDo runs fn on a connection pinned to the tenant's org schema, so
// every SCIM row of a tenant lives in its own schema (§4.7.1).
func (p *Postgres) pgSCIMDo(ctx context.Context, tenantID string, fn func(conn *sql.Conn) error) error {
	conn, release, err := p.orgTolerant(ctx, tenantID)
	if err != nil {
		return err
	}
	defer release()
	return fn(conn)
}

// isProvisioningRace reports whether err is what Postgres answers to a
// CREATE ... IF NOT EXISTS that raced another session creating the same
// object: a unique violation on the system catalog (23505), or a duplicate
// schema (42P06), table (42P07), or other object (42710).
func isProvisioningRace(err error) bool {
	var pqErr *pq.Error
	if !errors.As(err, &pqErr) {
		return false
	}
	switch pqErr.Code {
	case "23505", "42P06", "42P07", "42710":
		return true
	}
	return false
}

// orgTolerant is org for the SCIM directory, retried when another process
// provisions the tenant's schema at the same moment: CREATE SCHEMA and CREATE
// TABLE IF NOT EXISTS from two sessions can both pass the existence check and
// one then fails on the system catalog. The retry
// finds the schema the other process created. Replicas that start together on
// a database without the tenant's schema reach this through the SCIM start
// steps.
//
// Remove this retry, and call org directly, once Group L's #307 merges: #307
// provisions the org schema in one transaction under a session lock, so the
// race cannot occur, and keeping the retry would hide a regression of that
// fix. #307 carries its own race test.
//
// Spec: §4.7.1, §6.3.1
func (p *Postgres) orgTolerant(ctx context.Context, tenantID string) (*sql.Conn, func(), error) {
	const attempts = 5
	for attempt := 1; ; attempt++ {
		conn, release, err := p.org(ctx, tenantID)
		if err == nil || !isProvisioningRace(err) || attempt == attempts {
			return conn, release, err
		}
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-time.After(time.Duration(attempt*10) * time.Millisecond):
		}
	}
}

// CreateSCIMUser implements SCIMDirectoryStore.
func (p *Postgres) CreateSCIMUser(ctx context.Context, u SCIMUser) (SCIMUser, error) {
	return pgSCIMValue(ctx, p, u.TenantID, false, func(ex sqlExec) (SCIMUser, error) { return pgSCIM.createUser(ctx, ex, u) })
}

// GetSCIMUser implements SCIMDirectoryStore.
func (p *Postgres) GetSCIMUser(ctx context.Context, tenantID, id string) (SCIMUser, error) {
	return pgSCIMValue(ctx, p, tenantID, false, func(ex sqlExec) (SCIMUser, error) { return pgSCIM.getUser(ctx, ex, tenantID, id) })
}

// ListSCIMUsers implements SCIMDirectoryStore.
func (p *Postgres) ListSCIMUsers(ctx context.Context, tenantID string) ([]SCIMUser, error) {
	return pgSCIMValue(ctx, p, tenantID, false, func(ex sqlExec) ([]SCIMUser, error) { return pgSCIM.listUsers(ctx, ex, tenantID) })
}

// UpdateSCIMUser implements SCIMDirectoryStore.
func (p *Postgres) UpdateSCIMUser(ctx context.Context, u SCIMUser) (SCIMUser, error) {
	return pgSCIMValue(ctx, p, u.TenantID, true, func(ex sqlExec) (SCIMUser, error) { return pgSCIM.updateUser(ctx, ex, u) })
}

// DeleteSCIMUser implements SCIMDirectoryStore.
func (p *Postgres) DeleteSCIMUser(ctx context.Context, tenantID, id string) error {
	_, err := pgSCIMValue(ctx, p, tenantID, true, noValue(func(ex sqlExec) error { return pgSCIM.deleteUser(ctx, ex, tenantID, id) }))
	return err
}

// CreateSCIMGroup implements SCIMDirectoryStore.
func (p *Postgres) CreateSCIMGroup(ctx context.Context, g SCIMGroup) (SCIMGroup, error) {
	return pgSCIMValue(ctx, p, g.TenantID, true, func(ex sqlExec) (SCIMGroup, error) { return pgSCIM.createGroup(ctx, ex, g) })
}

// GetSCIMGroup implements SCIMDirectoryStore.
func (p *Postgres) GetSCIMGroup(ctx context.Context, tenantID, id string) (SCIMGroup, error) {
	return pgSCIMValue(ctx, p, tenantID, false, func(ex sqlExec) (SCIMGroup, error) { return pgSCIM.getGroup(ctx, ex, tenantID, id) })
}

// ListSCIMGroups implements SCIMDirectoryStore.
func (p *Postgres) ListSCIMGroups(ctx context.Context, tenantID string) ([]SCIMGroup, error) {
	return pgSCIMValue(ctx, p, tenantID, false, func(ex sqlExec) ([]SCIMGroup, error) { return pgSCIM.listGroups(ctx, ex, tenantID) })
}

// UpdateSCIMGroup implements SCIMDirectoryStore.
func (p *Postgres) UpdateSCIMGroup(ctx context.Context, g SCIMGroup) (SCIMGroup, error) {
	return pgSCIMValue(ctx, p, g.TenantID, true, func(ex sqlExec) (SCIMGroup, error) { return pgSCIM.updateGroup(ctx, ex, g) })
}

// DeleteSCIMGroup implements SCIMDirectoryStore.
func (p *Postgres) DeleteSCIMGroup(ctx context.Context, tenantID, id string) error {
	_, err := pgSCIMValue(ctx, p, tenantID, true, noValue(func(ex sqlExec) error { return pgSCIM.deleteGroup(ctx, ex, tenantID, id) }))
	return err
}

// SCIMGroupMembers implements SCIMDirectoryStore.
func (p *Postgres) SCIMGroupMembers(ctx context.Context, tenantID, displayName string) ([]string, error) {
	return pgSCIMValue(ctx, p, tenantID, false, func(ex sqlExec) ([]string, error) { return pgSCIM.groupMembers(ctx, ex, tenantID, displayName) })
}

// lockClause is the row lock a locked read takes: FOR UPDATE on Postgres.
// SQLite has no row locks; its locked update runs in a BEGIN IMMEDIATE
// transaction, which holds the database write lock from its first read.
func (d scimSQL) lockClause() string {
	if d.pg {
		return " FOR UPDATE"
	}
	return ""
}

// lockedUpdateUser reads the user under the transaction's lock, applies
// apply, and writes the result at the version it read. The caller runs it
// inside a write transaction.
//
// Spec: §6.3.1
func (d scimSQL) lockedUpdateUser(ctx context.Context, tx sqlExec, tenantID, id string, apply func(SCIMUser) (SCIMUser, error)) (SCIMUser, error) {
	row, err := scanSCIMUser(tx.QueryRowContext(ctx, d.q(`SELECT `+scimUserCols+` FROM scim_users WHERE tenant_id = ? AND id = ?`+d.lockClause()), tenantID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return SCIMUser{}, ErrNotFound
	}
	if err != nil {
		return SCIMUser{}, err
	}
	next, err := apply(row)
	if err != nil {
		return SCIMUser{}, err
	}
	next.TenantID, next.ID, next.Version = row.TenantID, row.ID, row.Version
	return d.updateUser(ctx, tx, next)
}

// lockedUpdateGroup is lockedUpdateUser for a group and its members.
//
// Spec: §6.3.1
func (d scimSQL) lockedUpdateGroup(ctx context.Context, tx sqlExec, tenantID, id string, apply func(SCIMGroup) (SCIMGroup, error)) (SCIMGroup, error) {
	row, err := scanSCIMGroup(tx.QueryRowContext(ctx, d.q(`SELECT `+scimGroupCols+` FROM scim_groups WHERE tenant_id = ? AND id = ?`+d.lockClause()), tenantID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return SCIMGroup{}, ErrNotFound
	}
	if err != nil {
		return SCIMGroup{}, err
	}
	if row.MemberIDs, err = d.members(ctx, tx, tenantID, id); err != nil {
		return SCIMGroup{}, err
	}
	next, err := apply(row)
	if err != nil {
		return SCIMGroup{}, err
	}
	next.TenantID, next.ID, next.Version = row.TenantID, row.ID, row.Version
	return d.updateGroup(ctx, tx, next)
}

// immediateTx runs fn in a BEGIN IMMEDIATE transaction on a dedicated
// connection. The transaction takes the SQLite write lock before its first
// read, waiting up to the busy timeout for another writer, so a read and the
// write that depends on it cannot be split by a writer on another
// connection. A deferred transaction would instead fail with SQLITE_BUSY when
// it upgrades from reading to writing after another connection wrote.
func (s *SQLite) immediateTx(ctx context.Context, fn func(ex sqlExec) error) (err error) {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	if err := fn(conn); err != nil {
		// The rollback runs on a fresh context so a cancelled request still
		// releases the write lock.
		_, _ = conn.ExecContext(context.WithoutCancel(ctx), "ROLLBACK")
		return err
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		_, _ = conn.ExecContext(context.WithoutCancel(ctx), "ROLLBACK")
		return err
	}
	return nil
}

// UpdateSCIMUserLocked reads the user under the database write lock in a
// BEGIN IMMEDIATE transaction, applies apply, and writes the result at the
// version it read. It takes a function, so it is an in-process capability
// the SCIM receiver uses by type assertion rather than part of the
// wire-serializable SCIMDirectoryStore SPI (§9.3).
//
// Spec: §6.3.1
func (s *SQLite) UpdateSCIMUserLocked(ctx context.Context, tenantID, id string, apply func(SCIMUser) (SCIMUser, error)) (out SCIMUser, err error) {
	err = s.immediateTx(ctx, func(ex sqlExec) (err error) {
		out, err = sqliteSCIM.lockedUpdateUser(ctx, ex, tenantID, id, apply)
		return err
	})
	return out, err
}

// UpdateSCIMGroupLocked is UpdateSCIMUserLocked for a group and its members.
//
// Spec: §6.3.1
func (s *SQLite) UpdateSCIMGroupLocked(ctx context.Context, tenantID, id string, apply func(SCIMGroup) (SCIMGroup, error)) (out SCIMGroup, err error) {
	err = s.immediateTx(ctx, func(ex sqlExec) (err error) {
		out, err = sqliteSCIM.lockedUpdateGroup(ctx, ex, tenantID, id, apply)
		return err
	})
	return out, err
}

// UpdateSCIMUserLocked reads the user with a row lock (SELECT ... FOR UPDATE)
// in the write transaction, applies apply, and writes the result at the
// version it read, so concurrent writers on any replica queue on the row. Like
// the SQLite method, it is an in-process capability outside the SPI (§9.3).
//
// Spec: §6.3.1
func (p *Postgres) UpdateSCIMUserLocked(ctx context.Context, tenantID, id string, apply func(SCIMUser) (SCIMUser, error)) (SCIMUser, error) {
	return pgSCIMValue(ctx, p, tenantID, true, func(ex sqlExec) (SCIMUser, error) {
		return pgSCIM.lockedUpdateUser(ctx, ex, tenantID, id, apply)
	})
}

// UpdateSCIMGroupLocked is UpdateSCIMUserLocked for a group and its members.
//
// Spec: §6.3.1
func (p *Postgres) UpdateSCIMGroupLocked(ctx context.Context, tenantID, id string, apply func(SCIMGroup) (SCIMGroup, error)) (SCIMGroup, error) {
	return pgSCIMValue(ctx, p, tenantID, true, func(ex sqlExec) (SCIMGroup, error) {
		return pgSCIM.lockedUpdateGroup(ctx, ex, tenantID, id, apply)
	})
}
