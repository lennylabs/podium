package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Spec: §7.3.1 (Writes on an unregistered layer), §8.4 — a conditional
// registration on SQLite waits for another process's write in progress
// instead of failing with "database is locked". A second connection holds
// the file's write lock while the registration reads the layer's row; a
// deferred transaction then fails its lock upgrade at once, without the busy
// timeout, so the write must start as an immediate transaction.
func TestSQLite_ConditionalRegistrationWaitsForAConcurrentWriter(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "podium.db")
	s, err := OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if err := s.CreateTenant(ctx, Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}

	other, err := sql.Open("sqlite3", path+"?_busy_timeout=5000")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	holder, err := other.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Close() }()
	if _, err := holder.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.ExecContext(ctx, `CREATE TABLE lock_holder (x INTEGER)`); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		_, err := s.RegisterLayerConfig(ctx, LayerConfig{TenantID: "t", ID: "L", SourceType: "local", LocalPath: "/x"}, nil, true)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("the registration returned while another connection held the write lock: %v", err)
	case <-time.After(500 * time.Millisecond):
	}
	if _, err := holder.ExecContext(ctx, `COMMIT`); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("registration after the other writer committed: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the registration did not finish after the other writer committed")
	}
	if got, err := s.GetLayerConfig(ctx, "t", "L"); err != nil || got.LocalPath != "/x" {
		t.Errorf("layer row = %+v, %v; want the registered row", got, err)
	}
}

// Spec: §4.7 — the SQLite outbox drain reads the due rows through an index on
// the fixed-width retry time it compares, rather than scanning the whole
// vector_pending table, and still returns the due rows only, oldest first.
func TestSQLite_DueOutboxRowsReadThroughTheIndex(t *testing.T) {
	ctx := context.Background()
	s, err := OpenSQLite(filepath.Join(t.TempDir(), "podium.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	rows, err := s.db.QueryContext(ctx, `EXPLAIN QUERY PLAN `+sqliteDueVectorPending, timeBound(`?`, time.Now()), 10)
	if err != nil {
		t.Fatal(err)
	}
	var plan []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(plan, "\n"), "USING INDEX idx_vector_pending_due") {
		t.Errorf("the due-row query does not use idx_vector_pending_due; plan = %q", plan)
	}

	now := time.Now().UTC()
	for i, at := range []time.Time{now.Add(-time.Hour), now.Add(-20 * time.Millisecond), now.Add(time.Hour)} {
		id := "a" + strconv.Itoa(i)
		rec := ManifestRecord{TenantID: "t", ArtifactID: id, Version: "1.0.0", ContentHash: "sha256:x",
			Type: "agent", Description: "d", Layer: "L"}
		if err := s.PutManifestWithVectorPending(ctx, rec, VectorPending{TenantID: "t", ArtifactID: id,
			Version: "1.0.0", Layer: "L", Text: "x", EnqueuedAt: at, NextRetryAt: at}, ""); err != nil {
			t.Fatal(err)
		}
	}
	due, err := s.ListVectorPending(ctx, 10, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(due) != 2 || due[0].ArtifactID != "a0" || due[1].ArtifactID != "a1" {
		t.Errorf("due rows = %+v, want a0 then a1", due)
	}
}
