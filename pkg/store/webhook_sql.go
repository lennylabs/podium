package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Times of the webhook tables are stored as Unix nanoseconds in a BIGINT on
// both backends, so a due or close comparison is a numeric comparison and
// zero means unset.

// webhookReceiverTable creates the §7.3.2 receiver table. On Postgres it is
// an org table, so a receiver's HMAC secret stays in its org's schema
// (§4.7.1).
func webhookReceiverTable(boolType, falseValue string) string {
	return `CREATE TABLE IF NOT EXISTS webhook_receivers (
		tenant_id TEXT NOT NULL,
		id TEXT NOT NULL,
		url TEXT NOT NULL,
		secret TEXT NOT NULL,
		event_filter TEXT NOT NULL DEFAULT '[]',
		disabled ` + boolType + ` NOT NULL DEFAULT ` + falseValue + `,
		failure_count BIGINT NOT NULL DEFAULT 0,
		last_delivery_ns BIGINT NOT NULL DEFAULT 0,
		last_failure_ns BIGINT NOT NULL DEFAULT 0,
		created_ns BIGINT NOT NULL DEFAULT 0,
		debounce_ns BIGINT NOT NULL DEFAULT 0,
		PRIMARY KEY (tenant_id, id)
	)`
}

// webhookRecordTables create the §7.3.2 event and delivery record tables
// under prefix ("public." on Postgres, where they are cross-org tables like
// the vector outbox, and "" on SQLite).
func webhookRecordTables(prefix, blobType string) []string {
	return []string{
		`CREATE TABLE IF NOT EXISTS ` + prefix + `webhook_events (
			tenant_id TEXT NOT NULL,
			id TEXT NOT NULL,
			event_type TEXT NOT NULL,
			dedup_key TEXT NOT NULL DEFAULT '',
			body ` + blobType + ` NOT NULL,
			recorded_ns BIGINT NOT NULL,
			PRIMARY KEY (tenant_id, id)
		)`,
		`CREATE TABLE IF NOT EXISTS ` + prefix + `webhook_deliveries (
			tenant_id TEXT NOT NULL,
			id TEXT NOT NULL,
			receiver_id TEXT NOT NULL,
			kind TEXT NOT NULL,
			event_type TEXT NOT NULL DEFAULT '',
			dedup_key TEXT NOT NULL DEFAULT '',
			body ` + blobType + ` NOT NULL,
			stored_ns BIGINT NOT NULL,
			close_ns BIGINT NOT NULL DEFAULT 0,
			attempts BIGINT NOT NULL DEFAULT 0,
			due_ns BIGINT NOT NULL,
			claim_token TEXT NOT NULL DEFAULT '',
			claim_until_ns BIGINT NOT NULL DEFAULT 0,
			PRIMARY KEY (tenant_id, id)
		)`,
	}
}

// webhookRecordIndexes index the event and delivery record tables.
func webhookRecordIndexes(prefix string) []string {
	return []string{
		`CREATE INDEX IF NOT EXISTS idx_webhook_events_recorded ON ` + prefix + `webhook_events(recorded_ns)`,
		`CREATE INDEX IF NOT EXISTS idx_webhook_deliveries_due ON ` + prefix + `webhook_deliveries(due_ns)`,
		`CREATE INDEX IF NOT EXISTS idx_webhook_deliveries_receiver ON ` + prefix + `webhook_deliveries(tenant_id, receiver_id, kind)`,
	}
}

// webhookRLSStmts enable §4.7.1 row-level security on the Postgres record
// tables on the vector outbox's terms: the org_id check binds a non-owner
// session, and the policy is not forced, so the registry process, which owns
// the tables, expands and claims every org's records in one scan.
var webhookRLSStmts = func() []string {
	var out []string
	for _, table := range []string{"webhook_events", "webhook_deliveries"} {
		out = append(out, `ALTER TABLE public.`+table+` ENABLE ROW LEVEL SECURITY`,
			`DO $$ BEGIN
				IF NOT EXISTS (
					SELECT 1 FROM pg_policies
					WHERE schemaname = 'public' AND tablename = '`+table+`'
					  AND policyname = '`+table+`_org_isolation'
				) THEN
					CREATE POLICY `+table+`_org_isolation ON public.`+table+`
						USING (tenant_id = current_setting('podium.org_id', true))
						WITH CHECK (tenant_id = current_setting('podium.org_id', true));
				END IF;
			END $$`)
	}
	return out
}()

// whSQL is the dialect of the webhook statements.
type whSQL struct{ attSQL }

var (
	sqliteWH = whSQL{attSQL{}}
	pgWH     = whSQL{attSQL{pg: true}}
)

// t names a record table: schema-qualified on Postgres.
func (d whSQL) t(name string) string {
	if d.pg {
		return "public." + name
	}
	return name
}

// ns renders t as stored Unix nanoseconds; the zero time is 0.
func ns(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixNano()
}

// fromNS reads a stored Unix-nanosecond time.
func fromNS(v int64) time.Time {
	if v == 0 {
		return time.Time{}
	}
	return time.Unix(0, v).UTC()
}

const whReceiverCols = `tenant_id, id, url, secret, event_filter, disabled, failure_count, last_delivery_ns, last_failure_ns, created_ns, debounce_ns`

func scanWebhookReceiver(sc rowScanner) (WebhookReceiver, error) {
	var r WebhookReceiver
	var filter string
	var delivered, failed, created, debounce int64
	if err := sc.Scan(&r.TenantID, &r.ID, &r.URL, &r.Secret, &filter, &r.Disabled, &r.FailureCount, &delivered, &failed, &created, &debounce); err != nil {
		return WebhookReceiver{}, err
	}
	if err := json.Unmarshal([]byte(filter), &r.EventFilter); err != nil {
		return WebhookReceiver{}, fmt.Errorf("store: webhook receiver %s event filter: %w", r.ID, err)
	}
	r.LastDelivery, r.LastFailure, r.CreatedAt = fromNS(delivered), fromNS(failed), fromNS(created)
	r.Debounce = time.Duration(debounce)
	return r, nil
}

// filterJSON encodes an event filter; nil is the empty list.
func filterJSON(f []string) string {
	if f == nil {
		f = []string{}
	}
	b, _ := json.Marshal(f) // a []string always encodes
	return string(b)
}

func (d whSQL) createReceiver(ctx context.Context, ex sqlExec, r WebhookReceiver) error {
	_, err := ex.ExecContext(ctx, d.q(`INSERT INTO webhook_receivers (`+whReceiverCols+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
		r.TenantID, r.ID, r.URL, r.Secret, filterJSON(r.EventFilter), r.Disabled, r.FailureCount,
		ns(r.LastDelivery), ns(r.LastFailure), ns(r.CreatedAt), int64(r.Debounce))
	return err
}

func (d whSQL) getReceiver(ctx context.Context, ex sqlExec, tenantID, id string) (WebhookReceiver, error) {
	r, err := scanWebhookReceiver(ex.QueryRowContext(ctx, d.q(`SELECT `+whReceiverCols+` FROM webhook_receivers WHERE tenant_id = ? AND id = ?`), tenantID, id))
	if err == sql.ErrNoRows {
		return WebhookReceiver{}, ErrNotFound
	}
	return r, err
}

func (d whSQL) listReceivers(ctx context.Context, ex sqlExec, tenantID string) ([]WebhookReceiver, error) {
	rows, err := ex.QueryContext(ctx, d.q(`SELECT `+whReceiverCols+` FROM webhook_receivers WHERE tenant_id = ? ORDER BY id`), tenantID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []WebhookReceiver{}
	for rows.Next() {
		r, err := scanWebhookReceiver(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// updateReceiver writes the members p names in one statement, so a
// concurrent outcome on another replica keeps its members (§7.3.2).
func (d whSQL) updateReceiver(ctx context.Context, ex sqlExec, tenantID, id string, p WebhookReceiverPatch) (WebhookReceiver, error) {
	var sets []string
	var args []any
	set := func(col string, v any) {
		sets = append(sets, col+" = ?")
		args = append(args, v)
	}
	if p.URL != nil {
		set("url", *p.URL)
	}
	if p.Secret != nil {
		set("secret", *p.Secret)
	}
	if p.EventFilter != nil {
		set("event_filter", filterJSON(*p.EventFilter))
	}
	if p.Debounce != nil {
		set("debounce_ns", int64(*p.Debounce))
	}
	if p.Disabled != nil {
		set("disabled", *p.Disabled)
		if !*p.Disabled {
			sets = append(sets, "failure_count = 0")
		}
	}
	if len(sets) > 0 {
		args = append(args, tenantID, id)
		if _, err := ex.ExecContext(ctx, d.q(`UPDATE webhook_receivers SET `+strings.Join(sets, ", ")+` WHERE tenant_id = ? AND id = ?`), args...); err != nil {
			return WebhookReceiver{}, err
		}
	}
	return d.getReceiver(ctx, ex, tenantID, id)
}

func (d whSQL) deleteReceiver(ctx context.Context, ex sqlExec, tenantID, id string) error {
	if _, err := ex.ExecContext(ctx, d.q(`DELETE FROM `+d.t("webhook_deliveries")+` WHERE tenant_id = ? AND receiver_id = ?`), tenantID, id); err != nil {
		return err
	}
	_, err := ex.ExecContext(ctx, d.q(`DELETE FROM webhook_receivers WHERE tenant_id = ? AND id = ?`), tenantID, id)
	return err
}

// insertEvents stores events in ex, the transaction of the change they
// report or one of their own (§7.3.2 Event records).
func (d whSQL) insertEvents(ctx context.Context, ex sqlExec, events []EventRecord) error {
	for _, e := range events {
		if e.ID == "" {
			e.ID = newEnqueueID()
		}
		if _, err := ex.ExecContext(ctx, d.q(`INSERT INTO `+d.t("webhook_events")+`
			(tenant_id, id, event_type, dedup_key, body, recorded_ns) VALUES (?, ?, ?, ?, ?, ?)`),
			e.TenantID, e.ID, e.Type, e.DedupKey, e.Body, ns(e.RecordedAt)); err != nil {
			return fmt.Errorf("store: record webhook event %s: %w", e.Type, err)
		}
	}
	return nil
}

func (d whSQL) listEvents(ctx context.Context, ex sqlExec, limit int) ([]WebhookEventRef, error) {
	if limit <= 0 {
		limit = 256
	}
	rows, err := ex.QueryContext(ctx, d.q(`SELECT tenant_id, id FROM `+d.t("webhook_events")+` ORDER BY recorded_ns, id LIMIT ?`), limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []WebhookEventRef
	for rows.Next() {
		var r WebhookEventRef
		if err := rows.Scan(&r.TenantID, &r.ID); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (d whSQL) eventTenants(ctx context.Context, ex sqlExec) ([]string, error) {
	rows, err := ex.QueryContext(ctx, `SELECT DISTINCT tenant_id FROM `+d.t("webhook_events")+` ORDER BY tenant_id`)
	if err != nil {
		return nil, err
	}
	return scanStrings(rows)
}

func (d whSQL) tenantEvents(ctx context.Context, ex sqlExec, tenantID string, limit int) ([]string, error) {
	if limit <= 0 {
		limit = 256
	}
	rows, err := ex.QueryContext(ctx, d.q(`SELECT id FROM `+d.t("webhook_events")+` WHERE tenant_id = ? ORDER BY recorded_ns, id LIMIT ?`), tenantID, limit)
	if err != nil {
		return nil, err
	}
	return scanStrings(rows)
}

// scanStrings reads one text column from every row.
func scanStrings(rows *sql.Rows) ([]string, error) {
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// expandEvents runs ExpandWebhookEvents in tx. The delete of each event
// record decides which expansion owns it: a concurrent expansion waits on
// the row and then deletes nothing, so it stores no delivery record for it.
func (d whSQL) expandEvents(ctx context.Context, tx sqlExec, tenantID string, eventIDs []string) (int, error) {
	receivers, err := d.listReceivers(ctx, tx, tenantID)
	if err != nil {
		return 0, err
	}
	stored := 0
	for _, id := range eventIDs {
		var ev EventRecord
		var recorded int64
		err := tx.QueryRowContext(ctx, d.q(`SELECT tenant_id, id, event_type, dedup_key, body, recorded_ns FROM `+d.t("webhook_events")+` WHERE tenant_id = ? AND id = ?`),
			tenantID, id).Scan(&ev.TenantID, &ev.ID, &ev.Type, &ev.DedupKey, &ev.Body, &recorded)
		if err == sql.ErrNoRows {
			continue
		}
		if err != nil {
			return 0, err
		}
		ev.RecordedAt = fromNS(recorded)
		owned, err := rowsChanged(tx.ExecContext(ctx, d.q(`DELETE FROM `+d.t("webhook_events")+` WHERE tenant_id = ? AND id = ?`), tenantID, id))
		if err != nil {
			return 0, err
		}
		if !owned {
			continue
		}
		for _, r := range receivers {
			if r.Disabled || !r.Matches(ev.Type) {
				continue
			}
			if err := d.insertDelivery(ctx, tx, deliveryFor(ev, r)); err != nil {
				return 0, err
			}
			stored++
		}
	}
	return stored, nil
}

func (d whSQL) insertDelivery(ctx context.Context, ex sqlExec, w WebhookDelivery) error {
	_, err := ex.ExecContext(ctx, d.q(`INSERT INTO `+d.t("webhook_deliveries")+`
		(tenant_id, id, receiver_id, kind, event_type, dedup_key, body, stored_ns, close_ns, attempts, due_ns, claim_token, claim_until_ns)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
		w.TenantID, w.ID, w.ReceiverID, w.Kind, w.EventType, w.DedupKey, w.Body,
		ns(w.StoredAt), ns(w.CloseAt), w.Attempts, ns(w.DueAt), w.ClaimToken, ns(w.ClaimUntil))
	return err
}

const whDeliveryCols = `tenant_id, id, receiver_id, kind, event_type, dedup_key, body, stored_ns, close_ns, attempts, due_ns, claim_token, claim_until_ns`

func scanWebhookDelivery(sc rowScanner) (WebhookDelivery, error) {
	var w WebhookDelivery
	var stored, closeAt, due, until int64
	if err := sc.Scan(&w.TenantID, &w.ID, &w.ReceiverID, &w.Kind, &w.EventType, &w.DedupKey, &w.Body,
		&stored, &closeAt, &w.Attempts, &due, &w.ClaimToken, &until); err != nil {
		return WebhookDelivery{}, err
	}
	w.StoredAt, w.CloseAt, w.DueAt, w.ClaimUntil = fromNS(stored), fromNS(closeAt), fromNS(due), fromNS(until)
	return w, nil
}

func scanDeliveries(rows *sql.Rows) ([]WebhookDelivery, error) {
	defer func() { _ = rows.Close() }()
	var out []WebhookDelivery
	for rows.Next() {
		w, err := scanWebhookDelivery(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

func (d whSQL) dueWindows(ctx context.Context, ex sqlExec, now time.Time) ([]WebhookDueWindow, error) {
	rows, err := ex.QueryContext(ctx, d.q(`SELECT tenant_id, receiver_id FROM `+d.t("webhook_deliveries")+`
		WHERE kind = 'window' GROUP BY tenant_id, receiver_id HAVING MIN(close_ns) <= ?
		ORDER BY tenant_id, receiver_id`), ns(now))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []WebhookDueWindow
	for rows.Next() {
		var w WebhookDueWindow
		if err := rows.Scan(&w.TenantID, &w.ReceiverID); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

func (d whSQL) windowRecords(ctx context.Context, ex sqlExec, tenantID, receiverID string) ([]WebhookDelivery, error) {
	rows, err := ex.QueryContext(ctx, d.q(`SELECT `+whDeliveryCols+` FROM `+d.t("webhook_deliveries")+`
		WHERE tenant_id = ? AND receiver_id = ? AND kind = 'window' ORDER BY stored_ns, id`), tenantID, receiverID)
	if err != nil {
		return nil, err
	}
	return scanDeliveries(rows)
}

// commitBatch removes the named window records and stores batch in tx. It
// first gathers the receiver's window records in tx, locking them on
// Postgres, and reports false, so the caller rolls back, unless they are
// exactly the named ones: a window record committed before tx belongs to
// the batch, and only one stored after tx belongs to the next window.
//
// Spec: §7.3.2 (Per-receiver debounce window)
func (d whSQL) commitBatch(ctx context.Context, tx sqlExec, tenantID, receiverID string, windowIDs []string, batch *WebhookDelivery) (bool, error) {
	lock := ""
	if d.pg {
		lock = " FOR UPDATE"
	}
	rows, err := tx.QueryContext(ctx, d.q(`SELECT id FROM `+d.t("webhook_deliveries")+`
		WHERE tenant_id = ? AND receiver_id = ? AND kind = 'window'`+lock), tenantID, receiverID)
	if err != nil {
		return false, err
	}
	held, err := scanStrings(rows)
	if err != nil {
		return false, err
	}
	named := map[string]bool{}
	for _, id := range windowIDs {
		named[id] = true
	}
	if len(held) != len(named) {
		return false, nil
	}
	for _, id := range held {
		if !named[id] {
			return false, nil
		}
	}
	for _, id := range windowIDs {
		gone, err := rowsChanged(tx.ExecContext(ctx, d.q(`DELETE FROM `+d.t("webhook_deliveries")+`
			WHERE tenant_id = ? AND id = ? AND receiver_id = ? AND kind = 'window'`), tenantID, id, receiverID))
		if err != nil {
			return false, err
		}
		if !gone {
			// The gather above found every named record in this transaction
			// and holds its lock, so no other writer removes one in
			// between; the arm guards the invariant rather than a path a
			// test can reach.
			return false, nil
		}
	}
	if batch == nil {
		return true, nil
	}
	return true, d.insertDelivery(ctx, tx, *batch)
}

// finish removes d while it holds its claim and records outcome on its
// receiver in tx, each as one statement (§7.3.2 Receiver storage).
func (d whSQL) finish(ctx context.Context, tx sqlExec, w WebhookDelivery, outcome *WebhookOutcome) (bool, error) {
	held, err := rowsChanged(tx.ExecContext(ctx, d.q(`DELETE FROM `+d.t("webhook_deliveries")+`
		WHERE tenant_id = ? AND id = ? AND claim_token = ?`), w.TenantID, w.ID, w.ClaimToken))
	if err != nil || !held || outcome == nil {
		return held, err
	}
	if outcome.Success {
		_, err = tx.ExecContext(ctx, d.q(`UPDATE webhook_receivers SET failure_count = 0, last_delivery_ns = ?
			WHERE tenant_id = ? AND id = ?`), ns(outcome.At), w.TenantID, w.ReceiverID)
		return true, err
	}
	maxFailures := outcome.MaxFailures
	if maxFailures <= 0 {
		maxFailures = int(^uint32(0) >> 1)
	}
	_, err = tx.ExecContext(ctx, d.q(`UPDATE webhook_receivers SET failure_count = failure_count + 1, last_failure_ns = ?,
			disabled = CASE WHEN failure_count + 1 >= ? THEN ? ELSE disabled END
		WHERE tenant_id = ? AND id = ?`), ns(outcome.At), maxFailures, true, w.TenantID, w.ReceiverID)
	return true, err
}

func (d whSQL) reschedule(ctx context.Context, ex sqlExec, w WebhookDelivery, due time.Time) (bool, error) {
	return rowsChanged(ex.ExecContext(ctx, d.q(`UPDATE `+d.t("webhook_deliveries")+`
		SET attempts = attempts + 1, due_ns = ?, claim_token = '', claim_until_ns = 0
		WHERE tenant_id = ? AND id = ? AND claim_token = ?`), ns(due), w.TenantID, w.ID, w.ClaimToken))
}

// ----- SQLite ------------------------------------------------------------

// CreateWebhookReceiver implements WebhookStore.
func (s *SQLite) CreateWebhookReceiver(ctx context.Context, r WebhookReceiver) error {
	return sqliteWH.createReceiver(ctx, s.db, r)
}

// GetWebhookReceiver implements WebhookStore.
func (s *SQLite) GetWebhookReceiver(ctx context.Context, tenantID, id string) (WebhookReceiver, error) {
	return sqliteWH.getReceiver(ctx, s.db, tenantID, id)
}

// ListWebhookReceivers implements WebhookStore.
func (s *SQLite) ListWebhookReceivers(ctx context.Context, tenantID string) ([]WebhookReceiver, error) {
	return sqliteWH.listReceivers(ctx, s.db, tenantID)
}

// UpdateWebhookReceiver implements WebhookStore.
func (s *SQLite) UpdateWebhookReceiver(ctx context.Context, tenantID, id string, p WebhookReceiverPatch) (WebhookReceiver, error) {
	return txValue(ctx, s.db.BeginTx, func(ex sqlExec) (WebhookReceiver, error) {
		return sqliteWH.updateReceiver(ctx, ex, tenantID, id, p)
	})
}

// DeleteWebhookReceiver implements WebhookStore.
func (s *SQLite) DeleteWebhookReceiver(ctx context.Context, tenantID, id string) error {
	return inTx(ctx, s.db.BeginTx, func(tx *sql.Tx) error { return sqliteWH.deleteReceiver(ctx, tx, tenantID, id) })
}

// RecordWebhookEvents implements WebhookStore.
func (s *SQLite) RecordWebhookEvents(ctx context.Context, events ...EventRecord) error {
	return inTx(ctx, s.db.BeginTx, func(tx *sql.Tx) error { return sqliteWH.insertEvents(ctx, tx, events) })
}

// ListWebhookEvents implements WebhookStore.
func (s *SQLite) ListWebhookEvents(ctx context.Context, limit int) ([]WebhookEventRef, error) {
	return sqliteWH.listEvents(ctx, s.db, limit)
}

// WebhookEventTenants implements WebhookStore.
func (s *SQLite) WebhookEventTenants(ctx context.Context) ([]string, error) {
	return sqliteWH.eventTenants(ctx, s.db)
}

// ListTenantWebhookEvents implements WebhookStore.
func (s *SQLite) ListTenantWebhookEvents(ctx context.Context, tenantID string, limit int) ([]string, error) {
	return sqliteWH.tenantEvents(ctx, s.db, tenantID, limit)
}

// ExpandWebhookEvents implements WebhookStore.
func (s *SQLite) ExpandWebhookEvents(ctx context.Context, tenantID string, eventIDs []string) (int, error) {
	return txValue(ctx, s.db.BeginTx, func(ex sqlExec) (int, error) { return sqliteWH.expandEvents(ctx, ex, tenantID, eventIDs) })
}

// DueWebhookWindows implements WebhookStore.
func (s *SQLite) DueWebhookWindows(ctx context.Context, now time.Time) ([]WebhookDueWindow, error) {
	return sqliteWH.dueWindows(ctx, s.db, now)
}

// WebhookWindowRecords implements WebhookStore.
func (s *SQLite) WebhookWindowRecords(ctx context.Context, tenantID, receiverID string) ([]WebhookDelivery, error) {
	return sqliteWH.windowRecords(ctx, s.db, tenantID, receiverID)
}

// CommitWebhookBatch implements WebhookStore.
func (s *SQLite) CommitWebhookBatch(ctx context.Context, tenantID, receiverID string, windowIDs []string, batch *WebhookDelivery) (bool, error) {
	return commitIf(ctx, s.db.BeginTx, func(ex sqlExec) (bool, error) {
		return sqliteWH.commitBatch(ctx, ex, tenantID, receiverID, windowIDs, batch)
	})
}

// ClaimWebhookDeliveries implements WebhookStore. The SQLite store admits
// one writing transaction at a time, so the select and the claim updates of
// one call see no other claim in between.
func (s *SQLite) ClaimWebhookDeliveries(ctx context.Context, now, until time.Time, limit int) ([]WebhookDelivery, error) {
	return txValue(ctx, s.db.BeginTx, func(ex sqlExec) ([]WebhookDelivery, error) {
		rows, err := ex.QueryContext(ctx, `SELECT `+whDeliveryCols+` FROM webhook_deliveries
			WHERE kind <> 'window' AND due_ns <= ? AND claim_until_ns <= ?
			ORDER BY due_ns, id LIMIT ?`, ns(now), ns(now), claimLimit(limit))
		if err != nil {
			return nil, err
		}
		due, err := scanDeliveries(rows)
		if err != nil {
			return nil, err
		}
		token := newEnqueueID()
		for i := range due {
			if _, err := ex.ExecContext(ctx, `UPDATE webhook_deliveries SET claim_token = ?, claim_until_ns = ? WHERE tenant_id = ? AND id = ?`,
				token, ns(until), due[i].TenantID, due[i].ID); err != nil {
				return nil, err
			}
			due[i].ClaimToken, due[i].ClaimUntil = token, until
		}
		return due, nil
	})
}

// claimLimit bounds a claim call.
func claimLimit(limit int) int {
	if limit <= 0 {
		return 8
	}
	return limit
}

// FinishWebhookDelivery implements WebhookStore.
func (s *SQLite) FinishWebhookDelivery(ctx context.Context, d WebhookDelivery, outcome *WebhookOutcome) (bool, error) {
	return commitIf(ctx, s.db.BeginTx, func(ex sqlExec) (bool, error) { return sqliteWH.finish(ctx, ex, d, outcome) })
}

// RescheduleWebhookDelivery implements WebhookStore.
func (s *SQLite) RescheduleWebhookDelivery(ctx context.Context, d WebhookDelivery, due time.Time) (bool, error) {
	return sqliteWH.reschedule(ctx, s.db, d, due)
}

// commitIf runs fn in a transaction and commits it only when fn reports true.
func commitIf(ctx context.Context, begin func(context.Context, *sql.TxOptions) (*sql.Tx, error), fn func(ex sqlExec) (bool, error)) (bool, error) {
	tx, err := begin(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	ok, err := fn(tx)
	if err != nil || !ok {
		return false, err
	}
	return true, tx.Commit()
}

// ----- Postgres ----------------------------------------------------------

// pgWHValue runs fn on a connection pinned to the tenant's org schema, in a
// transaction when write is set. The record tables are schema-qualified, so
// the same connection reaches them in public.
func pgWHValue[T any](ctx context.Context, p *Postgres, tenantID string, write bool, fn func(ex sqlExec) (T, error)) (T, error) {
	return pgSCIMValue(ctx, p, tenantID, write, fn)
}

// CreateWebhookReceiver implements WebhookStore.
func (p *Postgres) CreateWebhookReceiver(ctx context.Context, r WebhookReceiver) error {
	_, err := pgWHValue(ctx, p, r.TenantID, false, noValue(func(ex sqlExec) error { return pgWH.createReceiver(ctx, ex, r) }))
	return err
}

// GetWebhookReceiver implements WebhookStore.
func (p *Postgres) GetWebhookReceiver(ctx context.Context, tenantID, id string) (WebhookReceiver, error) {
	return pgWHValue(ctx, p, tenantID, false, func(ex sqlExec) (WebhookReceiver, error) { return pgWH.getReceiver(ctx, ex, tenantID, id) })
}

// ListWebhookReceivers implements WebhookStore.
func (p *Postgres) ListWebhookReceivers(ctx context.Context, tenantID string) ([]WebhookReceiver, error) {
	return pgWHValue(ctx, p, tenantID, false, func(ex sqlExec) ([]WebhookReceiver, error) { return pgWH.listReceivers(ctx, ex, tenantID) })
}

// UpdateWebhookReceiver implements WebhookStore.
func (p *Postgres) UpdateWebhookReceiver(ctx context.Context, tenantID, id string, patch WebhookReceiverPatch) (WebhookReceiver, error) {
	return pgWHValue(ctx, p, tenantID, true, func(ex sqlExec) (WebhookReceiver, error) {
		return pgWH.updateReceiver(ctx, ex, tenantID, id, patch)
	})
}

// DeleteWebhookReceiver implements WebhookStore.
func (p *Postgres) DeleteWebhookReceiver(ctx context.Context, tenantID, id string) error {
	_, err := pgWHValue(ctx, p, tenantID, true, noValue(func(ex sqlExec) error { return pgWH.deleteReceiver(ctx, ex, tenantID, id) }))
	return err
}

// RecordWebhookEvents implements WebhookStore.
func (p *Postgres) RecordWebhookEvents(ctx context.Context, events ...EventRecord) error {
	return inTx(ctx, p.db.BeginTx, func(tx *sql.Tx) error { return pgWH.insertEvents(ctx, tx, events) })
}

// ListWebhookEvents implements WebhookStore.
func (p *Postgres) ListWebhookEvents(ctx context.Context, limit int) ([]WebhookEventRef, error) {
	return pgWH.listEvents(ctx, p.db, limit)
}

// WebhookEventTenants implements WebhookStore.
func (p *Postgres) WebhookEventTenants(ctx context.Context) ([]string, error) {
	return pgWH.eventTenants(ctx, p.db)
}

// ListTenantWebhookEvents implements WebhookStore.
func (p *Postgres) ListTenantWebhookEvents(ctx context.Context, tenantID string, limit int) ([]string, error) {
	return pgWH.tenantEvents(ctx, p.db, tenantID, limit)
}

// ExpandWebhookEvents implements WebhookStore.
func (p *Postgres) ExpandWebhookEvents(ctx context.Context, tenantID string, eventIDs []string) (int, error) {
	return pgWHValue(ctx, p, tenantID, true, func(ex sqlExec) (int, error) { return pgWH.expandEvents(ctx, ex, tenantID, eventIDs) })
}

// DueWebhookWindows implements WebhookStore.
func (p *Postgres) DueWebhookWindows(ctx context.Context, now time.Time) ([]WebhookDueWindow, error) {
	return pgWH.dueWindows(ctx, p.db, now)
}

// WebhookWindowRecords implements WebhookStore.
func (p *Postgres) WebhookWindowRecords(ctx context.Context, tenantID, receiverID string) ([]WebhookDelivery, error) {
	return pgWH.windowRecords(ctx, p.db, tenantID, receiverID)
}

// CommitWebhookBatch implements WebhookStore.
func (p *Postgres) CommitWebhookBatch(ctx context.Context, tenantID, receiverID string, windowIDs []string, batch *WebhookDelivery) (bool, error) {
	return commitIf(ctx, p.db.BeginTx, func(ex sqlExec) (bool, error) {
		return pgWH.commitBatch(ctx, ex, tenantID, receiverID, windowIDs, batch)
	})
}

// ClaimWebhookDeliveries implements WebhookStore. SKIP LOCKED lets two
// replicas claim disjoint records in one pass.
func (p *Postgres) ClaimWebhookDeliveries(ctx context.Context, now, until time.Time, limit int) ([]WebhookDelivery, error) {
	rows, err := p.db.QueryContext(ctx, `UPDATE public.webhook_deliveries SET claim_token = $1, claim_until_ns = $2
		WHERE (tenant_id, id) IN (
			SELECT tenant_id, id FROM public.webhook_deliveries
			WHERE kind <> 'window' AND due_ns <= $3 AND claim_until_ns <= $3
			ORDER BY due_ns, id LIMIT $4
			FOR UPDATE SKIP LOCKED)
		RETURNING `+whDeliveryCols, newEnqueueID(), ns(until), ns(now), claimLimit(limit))
	if err != nil {
		return nil, err
	}
	return scanDeliveries(rows)
}

// FinishWebhookDelivery implements WebhookStore.
func (p *Postgres) FinishWebhookDelivery(ctx context.Context, d WebhookDelivery, outcome *WebhookOutcome) (bool, error) {
	return pgWHValue(ctx, p, d.TenantID, false, func(ex sqlExec) (bool, error) {
		conn, ok := ex.(*sql.Conn)
		if !ok {
			// pgSCIMValue passes the pinned *sql.Conn when write is false, so
			// this arm guards a change to that helper rather than a path a
			// test can reach.
			return false, fmt.Errorf("store: finish webhook delivery: unexpected executor %T", ex)
		}
		return commitIf(ctx, conn.BeginTx, func(tx sqlExec) (bool, error) { return pgWH.finish(ctx, tx, d, outcome) })
	})
}

// RescheduleWebhookDelivery implements WebhookStore.
func (p *Postgres) RescheduleWebhookDelivery(ctx context.Context, d WebhookDelivery, due time.Time) (bool, error) {
	return pgWH.reschedule(ctx, p.db, d, due)
}
