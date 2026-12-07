package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"time"
)

// PassStoreRetention names the §8.4 store retention sweep in the run claims.
const PassStoreRetention = "store_retention"

// FlagVectorOutboxLagging names the §4.7 outbox lagging state among the
// deployment flags.
const FlagVectorOutboxLagging = "vector_outbox_lagging"

// BackgroundPasses coordinates the background passes of the replicas that
// share one store (§13.1.3).
//
// Spec: §13.1.3
type BackgroundPasses interface {
	// ClaimPassRun claims a run of pass for holder at now, a time read from
	// ClockNow, in one conditional write. It succeeds when no run of pass was
	// claimed, when the last claimed run started at least interval before
	// now, or when the recorded start lies more than interval after now,
	// which happens when the store's clock moved back; it then records now as
	// the start of the run and holder as the replica that claimed it. It
	// reports whether the claim succeeded.
	ClaimPassRun(ctx context.Context, pass, holder string, now time.Time, interval time.Duration) (bool, error)
	// ClockNow reads the current time from the store's clock: the database
	// server's clock on Postgres, and the process clock on SQLite and in
	// memory, where every process of the store runs on one host. A run claim
	// takes its time from it, so the replicas' own clocks play no part.
	ClockNow(ctx context.Context) (time.Time, error)
	// DeploymentFlag reads the named flag, false when it was never written.
	DeploymentFlag(ctx context.Context, name string) (bool, error)
	// SetDeploymentFlag writes value to the named flag, which starts false,
	// in one conditional write that applies only while the stored value
	// differs from value. It reports whether the write changed the value.
	SetDeploymentFlag(ctx context.Context, name string, value bool, now time.Time) (bool, error)
}

// backgroundState holds the memory store's run claims and deployment flags.
// mu guards both maps, apart from the store's own lock, because neither
// relates to another table.
type backgroundState struct {
	mu     sync.Mutex
	starts map[string]time.Time
	flags  map[string]bool
}

// ClockNow reads the memory store's clock, the process clock.
//
// Spec: §13.1.3
func (s *Memory) ClockNow(context.Context) (time.Time, error) { return time.Now().UTC(), nil }

// ClaimPassRun claims a run of pass in the memory store.
//
// Spec: §13.1.3
func (s *Memory) ClaimPassRun(_ context.Context, pass, _ string, now time.Time, interval time.Duration) (bool, error) {
	b := &s.background
	b.mu.Lock()
	defer b.mu.Unlock()
	if last, ok := b.starts[pass]; ok && last.After(now.Add(-interval)) && !last.After(now.Add(interval)) {
		return false, nil
	}
	if b.starts == nil {
		b.starts = map[string]time.Time{}
	}
	b.starts[pass] = now
	return true, nil
}

// DeploymentFlag reads a deployment flag in the memory store.
//
// Spec: §13.1.3
func (s *Memory) DeploymentFlag(_ context.Context, name string) (bool, error) {
	b := &s.background
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.flags[name], nil
}

// SetDeploymentFlag writes a deployment flag in the memory store.
//
// Spec: §13.1.3
func (s *Memory) SetDeploymentFlag(_ context.Context, name string, value bool, _ time.Time) (bool, error) {
	b := &s.background
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.flags[name] == value {
		return false, nil
	}
	if b.flags == nil {
		b.flags = map[string]bool{}
	}
	b.flags[name] = value
	return true, nil
}

// ClockNow reads the SQLite store's clock, the process clock: every process
// of a SQLite store runs on the host that holds its file.
//
// Spec: §13.1.3
func (s *SQLite) ClockNow(context.Context) (time.Time, error) { return time.Now().UTC(), nil }

// ClaimPassRun claims a run of pass in the SQLite store.
//
// Spec: §13.1.3
func (s *SQLite) ClaimPassRun(ctx context.Context, pass, holder string, now time.Time, interval time.Duration) (bool, error) {
	return claimPassRun(ctx, s.db, `?`, `background_passes`, pass, holder, now, interval)
}

// DeploymentFlag reads a deployment flag in the SQLite store.
//
// Spec: §13.1.3
func (s *SQLite) DeploymentFlag(ctx context.Context, name string) (bool, error) {
	return deploymentFlag(ctx, s.db, `?`, `deployment_flags`, name)
}

// SetDeploymentFlag writes a deployment flag in the SQLite store.
//
// Spec: §13.1.3
func (s *SQLite) SetDeploymentFlag(ctx context.Context, name string, value bool, now time.Time) (bool, error) {
	return setDeploymentFlag(ctx, s.db, `?`, `deployment_flags`, name, value, now)
}

// ClockNow reads the database server's clock, so every replica of a
// Postgres store takes its claim times from one clock.
//
// Spec: §13.1.3
func (p *Postgres) ClockNow(ctx context.Context) (time.Time, error) {
	var now time.Time
	if err := p.db.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return time.Time{}, fmt.Errorf("store: read the database clock: %w", err)
	}
	return now.UTC(), nil
}

// ClaimPassRun claims a run of pass in the Postgres store. The claims live in
// public, outside every org schema, because a pass covers every tenant.
//
// Spec: §13.1.3
func (p *Postgres) ClaimPassRun(ctx context.Context, pass, holder string, now time.Time, interval time.Duration) (bool, error) {
	return claimPassRun(ctx, p.db, `$`, `public.background_passes`, pass, holder, now, interval)
}

// DeploymentFlag reads a deployment flag in the Postgres store.
//
// Spec: §13.1.3
func (p *Postgres) DeploymentFlag(ctx context.Context, name string) (bool, error) {
	return deploymentFlag(ctx, p.db, `$`, `public.deployment_flags`, name)
}

// SetDeploymentFlag writes a deployment flag in the Postgres store.
//
// Spec: §13.1.3
func (p *Postgres) SetDeploymentFlag(ctx context.Context, name string, value bool, now time.Time) (bool, error) {
	return setDeploymentFlag(ctx, p.db, `$`, `public.deployment_flags`, name, value, now)
}

// execer runs one statement. *sql.DB implements it, and an internal test
// substitutes one whose statement or affected-row count fails.
type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// claimPassRun runs the claim as one upsert whose update applies only when
// the stored start is at least interval before now, or more than interval
// after it, so the affected-row count says whether this claim won.
func claimPassRun(ctx context.Context, db execer, dialect, table, pass, holder string, now time.Time, interval time.Duration) (bool, error) {
	// Postgres keeps microseconds, so the start and the bound are taken at
	// that precision on every SQL store and compare as the stored values do.
	now = now.Truncate(time.Microsecond)
	// Postgres names the conflicting row by an alias of the schema-qualified
	// table; SQLite names it by the table.
	target, row := table, table
	if dialect != `?` {
		target, row = table+` AS t`, `t`
	}
	q := `INSERT INTO ` + target + ` (pass, started_at, holder) VALUES (` + ph(dialect, 1) + `, ` + ph(dialect, 2) + `, ` + ph(dialect, 3) + `)
		ON CONFLICT (pass) DO UPDATE SET started_at = excluded.started_at, holder = excluded.holder
		WHERE ` + timeKey(dialect, row+`.started_at`) + ` <= ` + ph(dialect, 4) + `
		OR ` + timeKey(dialect, row+`.started_at`) + ` > ` + ph(dialect, 5)
	res, err := db.ExecContext(ctx, q, pass, storedTime(dialect, now), holder,
		timeBound(dialect, now.Add(-interval)), timeBound(dialect, now.Add(interval)))
	if err != nil {
		return false, fmt.Errorf("store: claim a run of %s: %w", pass, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: claim a run of %s: %w", pass, err)
	}
	return n > 0, nil
}

// deploymentFlag reads the flag, false when no row holds it.
func deploymentFlag(ctx context.Context, db *sql.DB, dialect, table, name string) (bool, error) {
	var v bool
	err := db.QueryRowContext(ctx, `SELECT value FROM `+table+` WHERE name = `+ph(dialect, 1), name).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("store: read deployment flag %s: %w", name, err)
	}
	return v, nil
}

// setDeploymentFlag creates the flag as false when absent and then writes
// value only where the stored value differs, so the affected-row count says
// whether this write changed it.
func setDeploymentFlag(ctx context.Context, db execer, dialect, table, name string, value bool, now time.Time) (bool, error) {
	at := storedTime(dialect, now)
	if _, err := db.ExecContext(ctx, `INSERT INTO `+table+` (name, value, changed_at) VALUES (`+ph(dialect, 1)+`, `+ph(dialect, 2)+`, `+ph(dialect, 3)+`)
		ON CONFLICT (name) DO NOTHING`, name, false, at); err != nil {
		return false, fmt.Errorf("store: set deployment flag %s: %w", name, err)
	}
	res, err := db.ExecContext(ctx, `UPDATE `+table+` SET value = `+ph(dialect, 1)+`, changed_at = `+ph(dialect, 2)+`
		WHERE name = `+ph(dialect, 3)+` AND value <> `+ph(dialect, 4), value, at, name, value)
	if err != nil {
		return false, fmt.Errorf("store: set deployment flag %s: %w", name, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: set deployment flag %s: %w", name, err)
	}
	return n > 0, nil
}

// ph returns the n-th bind placeholder of the dialect.
func ph(dialect string, n int) string {
	if dialect == `?` {
		return `?`
	}
	return fmt.Sprintf("$%d", n)
}

// storedTime returns the value a time column takes for the dialect: SQLite
// stores RFC3339Nano text, as every other SQLite time column does.
func storedTime(dialect string, t time.Time) any {
	if dialect == `?` {
		return t.UTC().Format(time.RFC3339Nano)
	}
	return t.UTC()
}
