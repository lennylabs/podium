package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// scaleExec runs one statement of the rescale in tx and returns the number
// of rows it changed.
func scaleExec(ctx context.Context, tx *sql.Tx, query string, args ...any) (int, error) {
	res, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// scaleOrdersSQL multiplies every stored layer order of one schema. The
// table qualifier is empty on SQLite and the quoted org schema on Postgres.
func scaleOrdersSQL(schema, factor string) string {
	return `UPDATE ` + schema + `layer_configs SET ord = ord * ` + factor
}

// ScaleLayerOrders multiplies the order of every stored layer, live or
// soft-deleted, by LayerOrderStep in one transaction that first claims the
// DataMigrationLayerOrderScale marker. A claim that finds the marker set
// changes nothing, and a failure rolls the claim back with the orders, so
// the pass runs once whatever the failures and the overlapping starts. The
// write lock the claim takes makes a concurrent pass wait and then find the
// marker.
//
// Spec: §7.3.1 (Declared layers)
func (s *SQLite) ScaleLayerOrders(ctx context.Context) (int, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, false, err
	}
	defer func() { _ = tx.Rollback() }()
	claimed, err := scaleExec(ctx, tx, `
		INSERT OR IGNORE INTO data_migrations (name, applied_at) VALUES (?, ?)`,
		DataMigrationLayerOrderScale, time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil || claimed == 0 {
		return 0, false, err
	}
	n, err := scaleExec(ctx, tx, scaleOrdersSQL("", "?"), LayerOrderStep)
	if err != nil {
		return 0, false, err
	}
	return n, true, tx.Commit()
}

// ScaleLayerOrders is SQLite's ScaleLayerOrders across every org schema, in
// one transaction: the marker claim in public.data_migrations makes a
// concurrent pass wait on the marker's key and then claim nothing.
//
// Spec: §7.3.1 (Declared layers)
func (p *Postgres) ScaleLayerOrders(ctx context.Context) (int, bool, error) {
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, false, err
	}
	defer func() { _ = tx.Rollback() }()
	claimed, err := scaleExec(ctx, tx, `
		INSERT INTO public.data_migrations (name, applied_at) VALUES ($1, $2)
		ON CONFLICT (name) DO NOTHING`, DataMigrationLayerOrderScale, time.Now().UTC())
	if err != nil || claimed == 0 {
		return 0, false, err
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT n.nspname FROM pg_namespace n
		JOIN pg_class c ON c.relnamespace = n.oid
		WHERE n.nspname LIKE 'org\_%' ESCAPE '\' AND c.relname = 'layer_configs' AND c.relkind IN ('r', 'p')`)
	if err != nil {
		return 0, false, err
	}
	var schemas []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			_ = rows.Close()
			return 0, false, err
		}
		schemas = append(schemas, quoteIdent(name))
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, false, err
	}
	if err := rows.Close(); err != nil {
		return 0, false, err
	}
	total := 0
	for _, schema := range schemas {
		n, err := scaleExec(ctx, tx, scaleOrdersSQL(schema+".", "$1"), LayerOrderStep)
		if err != nil {
			return 0, false, fmt.Errorf("schema %s: %w", schema, err)
		}
		total += n
	}
	return total, true, tx.Commit()
}

// ScaleLayerOrders is SQLite's ScaleLayerOrders under the store lock.
//
// Spec: §7.3.1 (Declared layers)
func (s *Memory) ScaleLayerOrders(context.Context) (int, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.migrations[DataMigrationLayerOrderScale] {
		return 0, false, nil
	}
	s.migrations[DataMigrationLayerOrderScale] = true
	for key, cfg := range s.layers {
		cfg.Order *= LayerOrderStep
		s.layers[key] = cfg
	}
	return len(s.layers), true, nil
}
