package store

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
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
// On both stores recorded_at holds fixed-width UTC text, so text order is time
// order, the retention scan reads the index, and one decoder reads both.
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
		recorded_at TEXT NOT NULL,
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

// changeEventTime is the fixed-width form of recorded_at on both stores.
const changeEventTime = "2006-01-02T15:04:05.000000000Z"

// changeEventPageLimit bounds one read when a caller passes no limit.
const changeEventPageLimit = 1000

// changeEventQueries holds one dialect's statements. now returns the store
// clock's current time as a bind argument when the dialect reads the process
// clock, and nil when its statements read the database clock themselves.
type changeEventQueries struct {
	insert, lookup, list, listTenant, bounds, cutoff, deletePrefix, raiseFloor, setActor string
	now                                                                                  func(offset time.Duration) any
}

// processClock is the SQLite store's clock: the process runs the database.
func processClock(offset time.Duration) any {
	return time.Now().Add(offset).UTC().Format(changeEventTime)
}

var sqliteChangeEventQueries = changeEventQueries{
	insert: `INSERT INTO change_events (event_id, tenant_id, event_type, trace_id, recorded_at, actor, data, scope)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?) RETURNING seq`,
	lookup:       `SELECT seq FROM change_events WHERE event_id = ? AND tenant_id = ?`,
	list:         `SELECT seq, event_id, tenant_id, event_type, trace_id, recorded_at, actor, data, scope FROM change_events WHERE seq > ? ORDER BY seq LIMIT ?`,
	listTenant:   `SELECT seq, event_id, tenant_id, event_type, trace_id, recorded_at, actor, data, scope FROM change_events WHERE seq > ? AND tenant_id = ? ORDER BY seq LIMIT ?`,
	bounds:       `SELECT COALESCE((SELECT MAX(seq) FROM change_events), 0), COALESCE((SELECT floor FROM change_event_floor WHERE id = 1), 0)`,
	cutoff:       `SELECT COALESCE(MAX(seq), 0) FROM change_events WHERE recorded_at < ?`,
	deletePrefix: `DELETE FROM change_events WHERE seq <= ?`,
	raiseFloor: `INSERT INTO change_event_floor (id, floor) VALUES (1, ?)
		ON CONFLICT (id) DO UPDATE SET floor = MAX(floor, excluded.floor)`,
	setActor: `UPDATE change_events SET actor = ? WHERE seq = ? AND actor = ?`,
	now:      processClock,
}

// The Postgres insert takes the change-event advisory lock in the statement
// itself, before the identity value is drawn, and holds it until the
// statement's transaction commits. An identity value is assigned at insert
// rather than at commit, so without the lock two inserts could commit out of
// Seq order, and a reader that had already read past the later Seq would skip
// the earlier event forever.
//
// Postgres stamps recorded_at and computes the retention cutoff from the
// database clock (pgClockText), so the replicas' own clocks take no part.
// clock_timestamp() rather than now() is read, because now() is the start of
// the statement's transaction, which can precede the wait for the lock and
// the commit of an earlier event.
var pgChangeEventQueries = changeEventQueries{
	insert: `WITH lock AS (SELECT pg_advisory_xact_lock(hashtext('podium.change-events'), 0))
		INSERT INTO public.change_events (event_id, tenant_id, event_type, trace_id, recorded_at, actor, data, scope)
		SELECT $1, $2, $3, $4, ` + pgClockText("") + `, $5, $6, $7 FROM lock RETURNING seq`,
	lookup:       `SELECT seq FROM public.change_events WHERE event_id = $1 AND tenant_id = $2`,
	list:         `SELECT seq, event_id, tenant_id, event_type, trace_id, recorded_at, actor, data, scope FROM public.change_events WHERE seq > $1 ORDER BY seq LIMIT $2`,
	listTenant:   `SELECT seq, event_id, tenant_id, event_type, trace_id, recorded_at, actor, data, scope FROM public.change_events WHERE seq > $1 AND tenant_id = $2 ORDER BY seq LIMIT $3`,
	bounds:       `SELECT COALESCE((SELECT MAX(seq) FROM public.change_events), 0), COALESCE((SELECT floor FROM public.change_event_floor WHERE id = 1), 0)`,
	cutoff:       `SELECT COALESCE(MAX(seq), 0) FROM public.change_events WHERE recorded_at < ` + pgClockText(" - interval '1 microsecond' * $1::double precision"),
	deletePrefix: `DELETE FROM public.change_events WHERE seq <= $1`,
	raiseFloor: `INSERT INTO public.change_event_floor (id, floor) VALUES (1, $1)
		ON CONFLICT (id) DO UPDATE SET floor = GREATEST(public.change_event_floor.floor, EXCLUDED.floor)`,
	setActor: `UPDATE public.change_events SET actor = $1 WHERE seq = $2 AND actor = $3`,
}

// pgClockText renders the database clock, shifted by offset, as recorded_at
// text: UTC, microseconds, and three zero digits for the nanoseconds, the
// fixed width changeEventTime parses and text order compares.
func pgClockText(offset string) string {
	return `to_char((clock_timestamp()` + offset + `) AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"000Z"')`
}

// recordChangeEvent inserts ev in one statement.
func recordChangeEvent(ctx context.Context, db *sql.DB, q changeEventQueries, ev ChangeEvent) (int64, error) {
	ev, err := validateChangeEvent(ev)
	if err != nil {
		return 0, err
	}
	args := []any{ev.ID, ev.TenantID, ev.Type, ev.TraceID, string(ev.Actor), string(ev.Data), string(ev.Scope)}
	if q.now != nil {
		args = slices.Insert(args, 4, q.now(0))
	}
	var seq int64
	if err := db.QueryRowContext(ctx, q.insert, args...).Scan(&seq); err != nil {
		return 0, fmt.Errorf("store: record change event: %w", err)
	}
	return seq, nil
}

func changeEventBounds(ctx context.Context, db *sql.DB, q changeEventQueries) (int64, int64, error) {
	var head, floor int64
	if err := db.QueryRowContext(ctx, q.bounds).Scan(&head, &floor); err != nil {
		return 0, 0, fmt.Errorf("store: change event bounds: %w", err)
	}
	return max(head, floor), floor, nil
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
		ev, err := scanChangeEvent(rows)
		if err != nil {
			return nil, fmt.Errorf("store: list change events: %w", err)
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

// scanChangeEvent reads one listed row.
func scanChangeEvent(rows *sql.Rows) (ChangeEvent, error) {
	var ev ChangeEvent
	var at, actor, data, scope string
	err := rows.Scan(&ev.Seq, &ev.ID, &ev.TenantID, &ev.Type, &ev.TraceID, &at, &actor, &data, &scope)
	if err == nil {
		ev.RecordedAt, err = time.Parse(changeEventTime, at)
	}
	ev.Actor, ev.Data, ev.Scope = []byte(actor), []byte(data), []byte(scope)
	return ev, err
}

// deleteExpiredChangeEvents deletes the expired prefix and raises the floor in
// one transaction. The cutoff is the store clock's time less retention.
func deleteExpiredChangeEvents(ctx context.Context, db *sql.DB, q changeEventQueries, retention time.Duration) (int, error) {
	cutoff := any(retention.Microseconds())
	if q.now != nil {
		cutoff = q.now(-retention)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("store: delete change events: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var last int64
	if err := tx.QueryRowContext(ctx, q.cutoff, cutoff).Scan(&last); err != nil {
		return 0, fmt.Errorf("store: delete change events: %w", err)
	}
	if last == 0 {
		return 0, nil
	}
	res, err := tx.ExecContext(ctx, q.deletePrefix, last)
	if err != nil {
		return 0, fmt.Errorf("store: delete change events: %w", err)
	}
	// The SQLite and Postgres drivers always report the affected rows of a
	// DELETE, so this branch does not run with them; it guards another driver.
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("store: delete change events: %w", err)
	}
	if _, err := tx.ExecContext(ctx, q.raiseFloor, last); err != nil {
		return 0, fmt.Errorf("store: delete change events: floor: %w", err)
	}
	return int(n), commitChangeEvents(tx, "delete change events")
}

// commitChangeEvents commits tx. A commit that fails after every statement of
// the transaction succeeded is the database failing at that moment, which no
// test injects; the caller's change then did not happen.
func commitChangeEvents(tx *sql.Tx, op string) error {
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: %s: commit: %w", op, err)
	}
	return nil
}

// redactChangeEventActors rewrites the tenant's matching actors in Go rather
// than with a dialect's JSON functions, so both stores apply one rule. It reads
// the tenant's events through listChangeEvents, bounded by the retention, and
// writes each changed actor only while the row still holds the actor it read.
func redactChangeEventActors(ctx context.Context, db *sql.DB, q changeEventQueries, tenantID string, identities []string, replacement string) (int, error) {
	type rewrite struct {
		seq      int64
		old, new []byte
	}
	var rewrites []rewrite
	for after := int64(0); ; {
		page, err := listChangeEvents(ctx, db, q, tenantID, after, changeEventPageLimit)
		if err != nil {
			return 0, fmt.Errorf("store: redact change events: %w", err)
		}
		for _, ev := range page {
			out, changed, err := redactActor(ev.Actor, identities, replacement)
			if err != nil {
				return 0, err
			}
			if changed {
				rewrites = append(rewrites, rewrite{ev.Seq, ev.Actor, out})
			}
			after = ev.Seq
		}
		if len(page) < changeEventPageLimit {
			break
		}
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("store: redact change events: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, r := range rewrites {
		if _, err := tx.ExecContext(ctx, q.setActor, string(r.new), r.seq, string(r.old)); err != nil {
			return 0, fmt.Errorf("store: redact change events: %w", err)
		}
	}
	return len(rewrites), commitChangeEvents(tx, "redact change events")
}

// RecordChangeEvent appends ev. The store's writers already serialize, so Seq
// order is commit order.
func (s *SQLite) RecordChangeEvent(ctx context.Context, ev ChangeEvent) (int64, error) {
	return recordChangeEvent(ctx, s.db, sqliteChangeEventQueries, ev)
}

// ChangeEventBounds returns the log's head and floor.
func (s *SQLite) ChangeEventBounds(ctx context.Context) (int64, int64, error) {
	return changeEventBounds(ctx, s.db, sqliteChangeEventQueries)
}

// LookupChangeEvent finds a retained event by tenant and ID.
func (s *SQLite) LookupChangeEvent(ctx context.Context, tenantID, id string) (int64, bool, error) {
	return lookupChangeEvent(ctx, s.db, sqliteChangeEventQueries, tenantID, id)
}

// ListChangeEvents returns retained events after a Seq.
func (s *SQLite) ListChangeEvents(ctx context.Context, tenantID string, after int64, limit int) ([]ChangeEvent, error) {
	return listChangeEvents(ctx, s.db, sqliteChangeEventQueries, tenantID, after, limit)
}

// DeleteExpiredChangeEvents deletes the expired prefix of the log.
func (s *SQLite) DeleteExpiredChangeEvents(ctx context.Context, retention time.Duration) (int, error) {
	return deleteExpiredChangeEvents(ctx, s.db, sqliteChangeEventQueries, retention)
}

// RedactChangeEventActors rewrites the tenant's matching actors.
func (s *SQLite) RedactChangeEventActors(ctx context.Context, tenantID string, identities []string, replacement string) (int, error) {
	return redactChangeEventActors(ctx, s.db, sqliteChangeEventQueries, tenantID, identities, replacement)
}

// RecordChangeEvent appends ev under the change-event advisory lock.
func (p *Postgres) RecordChangeEvent(ctx context.Context, ev ChangeEvent) (int64, error) {
	return recordChangeEvent(ctx, p.db, pgChangeEventQueries, ev)
}

// ChangeEventBounds returns the log's head and floor.
func (p *Postgres) ChangeEventBounds(ctx context.Context) (int64, int64, error) {
	return changeEventBounds(ctx, p.db, pgChangeEventQueries)
}

// LookupChangeEvent finds a retained event by tenant and ID.
func (p *Postgres) LookupChangeEvent(ctx context.Context, tenantID, id string) (int64, bool, error) {
	return lookupChangeEvent(ctx, p.db, pgChangeEventQueries, tenantID, id)
}

// ListChangeEvents returns retained events after a Seq.
func (p *Postgres) ListChangeEvents(ctx context.Context, tenantID string, after int64, limit int) ([]ChangeEvent, error) {
	return listChangeEvents(ctx, p.db, pgChangeEventQueries, tenantID, after, limit)
}

// DeleteExpiredChangeEvents deletes the expired prefix of the log.
func (p *Postgres) DeleteExpiredChangeEvents(ctx context.Context, retention time.Duration) (int, error) {
	return deleteExpiredChangeEvents(ctx, p.db, pgChangeEventQueries, retention)
}

// RedactChangeEventActors rewrites the tenant's matching actors.
func (p *Postgres) RedactChangeEventActors(ctx context.Context, tenantID string, identities []string, replacement string) (int, error) {
	return redactChangeEventActors(ctx, p.db, pgChangeEventQueries, tenantID, identities, replacement)
}
