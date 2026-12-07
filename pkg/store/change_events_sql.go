package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// Spec: §7.6 (Change-event stream), §13.4 — the change-event log is a
// cross-tenant table, created additively. On Postgres it lives in public
// beside the vector outbox, because every replica reads every tenant's events
// in one ordered scan.

// sqliteChangeEventTables create the log and its retention floor. seq is
// AUTOINCREMENT because a plain rowid restarts at max(rowid)+1, which after
// retention empties the table could hand a new event a Seq at or below a
// replica's read position, and that replica would never deliver it live.
// recorded_at holds fixed-width UTC text, so text order is time order and the
// retention scan reads the index.
var sqliteChangeEventTables = []string{
	`CREATE TABLE IF NOT EXISTS change_events (
		seq INTEGER PRIMARY KEY AUTOINCREMENT,
		event_id TEXT NOT NULL UNIQUE,
		tenant_id TEXT NOT NULL,
		event_type TEXT NOT NULL,
		trace_id TEXT NOT NULL DEFAULT '',
		recorded_at TEXT NOT NULL,
		actor TEXT NOT NULL,
		data TEXT NOT NULL,
		scope TEXT NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS change_event_floor (
		id INTEGER PRIMARY KEY CHECK (id = 1),
		floor INTEGER NOT NULL
	)`,
}

var sqliteChangeEventIndexes = []string{
	`CREATE INDEX IF NOT EXISTS idx_change_events_tenant ON change_events(tenant_id, seq)`,
	`CREATE INDEX IF NOT EXISTS idx_change_events_recorded ON change_events(recorded_at)`,
}

var pgChangeEventTables = []string{
	`CREATE TABLE IF NOT EXISTS public.change_events (
		seq BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
		event_id TEXT NOT NULL UNIQUE,
		tenant_id TEXT NOT NULL,
		event_type TEXT NOT NULL,
		trace_id TEXT NOT NULL DEFAULT '',
		recorded_at TIMESTAMPTZ NOT NULL,
		actor TEXT NOT NULL,
		data TEXT NOT NULL,
		scope TEXT NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS public.change_event_floor (
		id SMALLINT PRIMARY KEY CHECK (id = 1),
		floor BIGINT NOT NULL
	)`,
}

var pgChangeEventIndexes = []string{
	`CREATE INDEX IF NOT EXISTS idx_change_events_tenant ON public.change_events(tenant_id, seq)`,
	`CREATE INDEX IF NOT EXISTS idx_change_events_recorded ON public.change_events(recorded_at)`,
}

// pgChangeEventRLS confines a non-owner session to its own org's events on the
// terms of the vector outbox: not FORCE'd, so the registry process, which owns
// the table, reads every org's events in one scan.
var pgChangeEventRLS = []string{
	`ALTER TABLE public.change_events ENABLE ROW LEVEL SECURITY`,
	`DO $$ BEGIN
		IF NOT EXISTS (
			SELECT 1 FROM pg_policies
			WHERE schemaname = 'public' AND tablename = 'change_events'
			  AND policyname = 'change_events_org_isolation'
		) THEN
			CREATE POLICY change_events_org_isolation ON public.change_events
				USING (tenant_id = current_setting('podium.org_id', true))
				WITH CHECK (tenant_id = current_setting('podium.org_id', true));
		END IF;
	END $$`,
}

// sqliteChangeEventTime is the fixed-width form of recorded_at on SQLite.
const sqliteChangeEventTime = "2006-01-02T15:04:05.000000000Z"

// changeEventPageLimit bounds one read when a caller passes no limit.
const changeEventPageLimit = 1000

// changeEventQueries holds one dialect's statements.
type changeEventQueries struct {
	insert, lookup, list, listTenant, head, cutoff, deletePrefix, raiseFloor, floor, tenantActors, setActor string
	encodeTime                                                                                              func(time.Time) any
	decodeTime                                                                                              func(any) (time.Time, error)
}

var sqliteChangeEventQueries = changeEventQueries{
	insert: `INSERT INTO change_events (event_id, tenant_id, event_type, trace_id, recorded_at, actor, data, scope)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?) RETURNING seq`,
	lookup:       `SELECT seq FROM change_events WHERE event_id = ? AND tenant_id = ?`,
	list:         `SELECT seq, event_id, tenant_id, event_type, trace_id, recorded_at, actor, data, scope FROM change_events WHERE seq > ? ORDER BY seq LIMIT ?`,
	listTenant:   `SELECT seq, event_id, tenant_id, event_type, trace_id, recorded_at, actor, data, scope FROM change_events WHERE seq > ? AND tenant_id = ? ORDER BY seq LIMIT ?`,
	head:         `SELECT COALESCE((SELECT MAX(seq) FROM change_events), 0), COALESCE((SELECT floor FROM change_event_floor WHERE id = 1), 0)`,
	cutoff:       `SELECT COALESCE(MAX(seq), 0) FROM change_events WHERE recorded_at < ?`,
	deletePrefix: `DELETE FROM change_events WHERE seq <= ?`,
	raiseFloor: `INSERT INTO change_event_floor (id, floor) VALUES (1, ?)
		ON CONFLICT (id) DO UPDATE SET floor = MAX(floor, excluded.floor)`,
	floor:        `SELECT COALESCE((SELECT floor FROM change_event_floor WHERE id = 1), 0)`,
	tenantActors: `SELECT seq, actor FROM change_events WHERE tenant_id = ? ORDER BY seq`,
	setActor:     `UPDATE change_events SET actor = ? WHERE seq = ?`,
	encodeTime:   func(t time.Time) any { return t.UTC().Format(sqliteChangeEventTime) },
	decodeTime: func(v any) (time.Time, error) {
		switch s := v.(type) {
		case string:
			return time.Parse(sqliteChangeEventTime, s)
		case []byte:
			return time.Parse(sqliteChangeEventTime, string(s))
		}
		return time.Time{}, fmt.Errorf("store: change event time %T", v)
	},
}

var pgChangeEventQueries = changeEventQueries{
	insert: `INSERT INTO public.change_events (event_id, tenant_id, event_type, trace_id, recorded_at, actor, data, scope)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8) RETURNING seq`,
	lookup:       `SELECT seq FROM public.change_events WHERE event_id = $1 AND tenant_id = $2`,
	list:         `SELECT seq, event_id, tenant_id, event_type, trace_id, recorded_at, actor, data, scope FROM public.change_events WHERE seq > $1 ORDER BY seq LIMIT $2`,
	listTenant:   `SELECT seq, event_id, tenant_id, event_type, trace_id, recorded_at, actor, data, scope FROM public.change_events WHERE seq > $1 AND tenant_id = $2 ORDER BY seq LIMIT $3`,
	head:         `SELECT COALESCE((SELECT MAX(seq) FROM public.change_events), 0), COALESCE((SELECT floor FROM public.change_event_floor WHERE id = 1), 0)`,
	cutoff:       `SELECT COALESCE(MAX(seq), 0) FROM public.change_events WHERE recorded_at < $1`,
	deletePrefix: `DELETE FROM public.change_events WHERE seq <= $1`,
	raiseFloor: `INSERT INTO public.change_event_floor (id, floor) VALUES (1, $1)
		ON CONFLICT (id) DO UPDATE SET floor = GREATEST(public.change_event_floor.floor, EXCLUDED.floor)`,
	floor:        `SELECT COALESCE((SELECT floor FROM public.change_event_floor WHERE id = 1), 0)`,
	tenantActors: `SELECT seq, actor FROM public.change_events WHERE tenant_id = $1 ORDER BY seq`,
	setActor:     `UPDATE public.change_events SET actor = $1 WHERE seq = $2`,
	encodeTime:   func(t time.Time) any { return t.UTC() },
	decodeTime: func(v any) (time.Time, error) {
		t, ok := v.(time.Time)
		if !ok {
			return time.Time{}, fmt.Errorf("store: change event time %T", v)
		}
		return t.UTC(), nil
	},
}

// pgChangeEventLock serializes the inserts of every process that shares the
// database. An identity value is assigned at insert rather than at commit, so
// without the lock two inserts could commit out of Seq order, and a reader that
// had already read past the later Seq would skip the earlier event forever.
const pgChangeEventLock = `SELECT pg_advisory_xact_lock(hashtext('podium.change-events'), 0)`

// recordChangeEvent inserts ev in one transaction, after lock when it is set.
func recordChangeEvent(ctx context.Context, db *sql.DB, q changeEventQueries, lock string, ev ChangeEvent) (int64, error) {
	ev, err := validateChangeEvent(ev)
	if err != nil {
		return 0, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("store: record change event: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if lock != "" {
		if _, err := tx.ExecContext(ctx, lock); err != nil {
			return 0, fmt.Errorf("store: record change event: lock: %w", err)
		}
	}
	var seq int64
	if err := tx.QueryRowContext(ctx, q.insert, ev.ID, ev.TenantID, ev.Type, ev.TraceID,
		q.encodeTime(ev.RecordedAt), string(ev.Actor), string(ev.Data), string(ev.Scope)).Scan(&seq); err != nil {
		return 0, fmt.Errorf("store: record change event: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("store: record change event: commit: %w", err)
	}
	return seq, nil
}

func changeEventHead(ctx context.Context, db *sql.DB, q changeEventQueries) (int64, error) {
	var head, floor int64
	if err := db.QueryRowContext(ctx, q.head).Scan(&head, &floor); err != nil {
		return 0, fmt.Errorf("store: change event head: %w", err)
	}
	return max(head, floor), nil
}

func lookupChangeEvent(ctx context.Context, db *sql.DB, q changeEventQueries, tenantID, id string) (int64, bool, error) {
	var seq int64
	err := db.QueryRowContext(ctx, q.lookup, id, tenantID).Scan(&seq)
	switch {
	case err == sql.ErrNoRows:
		return 0, false, nil
	case err != nil:
		return 0, false, fmt.Errorf("store: look up change event: %w", err)
	}
	return seq, true, nil
}

func listChangeEvents(ctx context.Context, db *sql.DB, q changeEventQueries, tenantID string, after int64, limit int) ([]ChangeEvent, error) {
	if limit <= 0 {
		limit = changeEventPageLimit
	}
	var rows *sql.Rows
	var err error
	if tenantID == "" {
		rows, err = db.QueryContext(ctx, q.list, after, limit)
	} else {
		rows, err = db.QueryContext(ctx, q.listTenant, after, tenantID, limit)
	}
	if err != nil {
		return nil, fmt.Errorf("store: list change events: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []ChangeEvent
	for rows.Next() {
		var ev ChangeEvent
		var at any
		var actor, data, scope string
		if err := rows.Scan(&ev.Seq, &ev.ID, &ev.TenantID, &ev.Type, &ev.TraceID, &at, &actor, &data, &scope); err != nil {
			return nil, fmt.Errorf("store: list change events: %w", err)
		}
		if ev.RecordedAt, err = q.decodeTime(at); err != nil {
			return nil, err
		}
		ev.Actor, ev.Data, ev.Scope = []byte(actor), []byte(data), []byte(scope)
		out = append(out, ev)
	}
	return out, rows.Err()
}

func changeEventFloor(ctx context.Context, db *sql.DB, q changeEventQueries) (int64, error) {
	var floor int64
	if err := db.QueryRowContext(ctx, q.floor).Scan(&floor); err != nil {
		return 0, fmt.Errorf("store: change event floor: %w", err)
	}
	return floor, nil
}

// deleteChangeEventsBefore deletes the expired prefix and raises the floor in
// one transaction. The error branches after the first query, a failed delete,
// floor write, or commit inside an open transaction, are the database failing
// between two statements; no test injects that, and each returns the error
// with the transaction rolled back.
func deleteChangeEventsBefore(ctx context.Context, db *sql.DB, q changeEventQueries, cutoff time.Time) (int, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("store: delete change events: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var last int64
	if err := tx.QueryRowContext(ctx, q.cutoff, q.encodeTime(cutoff)).Scan(&last); err != nil {
		return 0, fmt.Errorf("store: delete change events: %w", err)
	}
	if last == 0 {
		return 0, nil
	}
	res, err := tx.ExecContext(ctx, q.deletePrefix, last)
	if err != nil {
		return 0, fmt.Errorf("store: delete change events: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("store: delete change events: %w", err)
	}
	if _, err := tx.ExecContext(ctx, q.raiseFloor, last); err != nil {
		return 0, fmt.Errorf("store: delete change events: floor: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("store: delete change events: commit: %w", err)
	}
	return int(n), nil
}

// redactChangeEventActors rewrites the tenant's matching actors in Go rather
// than with a dialect's JSON functions, so both stores apply one rule. The
// tenant's retained events are bounded by the retention. As in
// deleteChangeEventsBefore, the branches for a statement that fails inside the
// open transaction return the error with the transaction rolled back.
func redactChangeEventActors(ctx context.Context, db *sql.DB, q changeEventQueries, tenantID, identity, replacement string) (int, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("store: redact change events: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.QueryContext(ctx, q.tenantActors, tenantID)
	if err != nil {
		return 0, fmt.Errorf("store: redact change events: %w", err)
	}
	type rewrite struct {
		seq   int64
		actor []byte
	}
	var rewrites []rewrite
	for rows.Next() {
		var seq int64
		var actor string
		if err := rows.Scan(&seq, &actor); err != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("store: redact change events: %w", err)
		}
		out, changed, err := redactActor([]byte(actor), identity, replacement)
		if err != nil {
			_ = rows.Close()
			return 0, err
		}
		if changed {
			rewrites = append(rewrites, rewrite{seq, out})
		}
	}
	if err := rows.Close(); err != nil {
		return 0, fmt.Errorf("store: redact change events: %w", err)
	}
	for _, r := range rewrites {
		if _, err := tx.ExecContext(ctx, q.setActor, string(r.actor), r.seq); err != nil {
			return 0, fmt.Errorf("store: redact change events: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("store: redact change events: commit: %w", err)
	}
	return len(rewrites), nil
}

// RecordChangeEvent appends ev. The store's BEGIN IMMEDIATE transactions
// already serialize writers, so Seq order is commit order.
func (s *SQLite) RecordChangeEvent(ctx context.Context, ev ChangeEvent) (int64, error) {
	return recordChangeEvent(ctx, s.db, sqliteChangeEventQueries, "", ev)
}

// ChangeEventHead returns the latest Seq or the floor.
func (s *SQLite) ChangeEventHead(ctx context.Context) (int64, error) {
	return changeEventHead(ctx, s.db, sqliteChangeEventQueries)
}

// LookupChangeEvent finds a retained event by tenant and ID.
func (s *SQLite) LookupChangeEvent(ctx context.Context, tenantID, id string) (int64, bool, error) {
	return lookupChangeEvent(ctx, s.db, sqliteChangeEventQueries, tenantID, id)
}

// ListChangeEvents returns retained events after a Seq.
func (s *SQLite) ListChangeEvents(ctx context.Context, tenantID string, after int64, limit int) ([]ChangeEvent, error) {
	return listChangeEvents(ctx, s.db, sqliteChangeEventQueries, tenantID, after, limit)
}

// ChangeEventFloor returns the largest deleted Seq.
func (s *SQLite) ChangeEventFloor(ctx context.Context) (int64, error) {
	return changeEventFloor(ctx, s.db, sqliteChangeEventQueries)
}

// DeleteChangeEventsBefore deletes the expired prefix of the log.
func (s *SQLite) DeleteChangeEventsBefore(ctx context.Context, cutoff time.Time) (int, error) {
	return deleteChangeEventsBefore(ctx, s.db, sqliteChangeEventQueries, cutoff)
}

// RedactChangeEventActors rewrites the tenant's matching actors.
func (s *SQLite) RedactChangeEventActors(ctx context.Context, tenantID, identity, replacement string) (int, error) {
	return redactChangeEventActors(ctx, s.db, sqliteChangeEventQueries, tenantID, identity, replacement)
}

// RecordChangeEvent appends ev under the change-event advisory lock.
func (p *Postgres) RecordChangeEvent(ctx context.Context, ev ChangeEvent) (int64, error) {
	return recordChangeEvent(ctx, p.db, pgChangeEventQueries, pgChangeEventLock, ev)
}

// ChangeEventHead returns the latest Seq or the floor.
func (p *Postgres) ChangeEventHead(ctx context.Context) (int64, error) {
	return changeEventHead(ctx, p.db, pgChangeEventQueries)
}

// LookupChangeEvent finds a retained event by tenant and ID.
func (p *Postgres) LookupChangeEvent(ctx context.Context, tenantID, id string) (int64, bool, error) {
	return lookupChangeEvent(ctx, p.db, pgChangeEventQueries, tenantID, id)
}

// ListChangeEvents returns retained events after a Seq.
func (p *Postgres) ListChangeEvents(ctx context.Context, tenantID string, after int64, limit int) ([]ChangeEvent, error) {
	return listChangeEvents(ctx, p.db, pgChangeEventQueries, tenantID, after, limit)
}

// ChangeEventFloor returns the largest deleted Seq.
func (p *Postgres) ChangeEventFloor(ctx context.Context) (int64, error) {
	return changeEventFloor(ctx, p.db, pgChangeEventQueries)
}

// DeleteChangeEventsBefore deletes the expired prefix of the log.
func (p *Postgres) DeleteChangeEventsBefore(ctx context.Context, cutoff time.Time) (int, error) {
	return deleteChangeEventsBefore(ctx, p.db, pgChangeEventQueries, cutoff)
}

// RedactChangeEventActors rewrites the tenant's matching actors.
func (p *Postgres) RedactChangeEventActors(ctx context.Context, tenantID, identity, replacement string) (int, error) {
	return redactChangeEventActors(ctx, p.db, pgChangeEventQueries, tenantID, identity, replacement)
}
