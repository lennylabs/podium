package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"
)

// errNote renders whether each named step failed.
func errNote(steps map[string]error, order ...string) string {
	out := ""
	for _, name := range order {
		out += fmt.Sprintf("%s=%v ", name, steps[name] != nil)
	}
	return out
}

// Spec: §13.4 (Key migrations) — every step of a vector-keys-1 part reports
// its failure and records nothing: a store that cannot begin the record's
// transaction or read the capture, a refused part, the commit hook, a commit
// of an ended transaction, a vector backend that cannot begin a part or
// commit it, a tenant whose vectors cannot be read, and a recorded store
// whose vector table cannot be checked.
func TestVectorKeys_PartStepFailuresAreReported(t *testing.T) {
	ctx := context.Background()
	steps := map[string]error{}
	closed := openTestSQLite(t)
	_ = closed.Close()
	_, _, steps["record begin"] = closed.runRecordPart(ctx, KeyPart{Record: "x"}, true, false, nil)
	_, steps["capture read"] = closed.vectorKeysChanges(ctx, VectorKeyTarget{}, false, false)

	s := openTestSQLite(t)
	work := func(keyTx) ([]string, error) { return []string{"change"}, nil }
	finish := func(allow bool, end bool) error {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback() }()
		if end {
			_ = tx.Rollback()
		}
		_, _, err = finishRecordPart(ctx, tx, s.faultable(tx), KeyPart{Record: "x"}, allow, work)
		return err
	}
	steps["refused"] = finish(false, false)
	keyPartHook = func(string) error { return errStatementFault }
	steps["hook"] = finish(true, false)
	keyPartHook = nil
	steps["commit"] = finish(true, true)
	_, steps["separate begin"] = s.runSeparateTable(ctx, KeyPart{Record: "x"}, true, false, VectorTable{Migrator: &scriptedKeys{failBegin: true}})
	_, steps["separate commit"] = s.runSeparateTable(ctx, KeyPart{Record: "x"}, true, false, VectorTable{Migrator: &scriptedKeys{failCommit: true}})
	_, _, steps["shared begin"] = s.runSharedPart(ctx, KeyPart{Record: "x"}, true, false, false, VectorTable{Migrator: &scriptedKeys{failBegin: true}}, nil)
	_, steps["table check"] = s.tableChanges(ctx, VectorTable{Migrator: &scriptedKeys{failBegin: true}}, false)
	if _, err := s.MigrateKeys(ctx, true, VectorKeyTarget{}); err != nil {
		t.Fatal(err)
	}
	_, steps["recorded check"] = s.MigrateKeys(ctx, true, VectorKeyTarget{Tables: []VectorTable{{Migrator: &scriptedKeys{failBegin: true}}}})
	order := []string{"record begin", "capture read", "refused", "hook", "commit", "separate begin", "separate commit", "shared begin", "table check", "recorded check"}
	want := ""
	for _, name := range order {
		want += name + "=true "
	}
	if got := errNote(steps, order...); got != want {
		t.Errorf("SQLite steps that failed:\n%s\nwant:\n%s", got, want)
	}
	if os.Getenv("PODIUM_POSTGRES_DSN") == "" {
		return
	}
	p := openPG(t, pgDatabase(t, "postgres-main.sql"))
	tenant := pgKeyPart{record: "vector-keys-1/acme", ident: "org_acme", tenantID: "acme"}
	pgSteps := map[string]error{}
	_, pgSteps["table begin"] = pgTableChanges(ctx, &scriptedKeys{failBegin: true}, p.faultable(p.db), tenant, nil, false)
	_, pgSteps["rows read"] = pgTableChanges(ctx, &scriptedKeys{tenants: []string{"no-schema"}, failRows: true}, p.faultable(p.db), pgKeyPart{record: vectorKeysKeyRecord}, nil, false)
	_, pgSteps["table run"] = p.runPgTable(ctx, KeyPart{Record: tenant.record}, tenant, true, false, VectorTable{Migrator: &scriptedKeys{failBegin: true}}, nil)
	_ = p.Close()
	_, pgSteps["capture read"] = p.pgVectorKeysChanges(ctx, tenant, VectorKeyTarget{}, nil, false)
	_, _, pgSteps["record begin"] = p.runPgRecordPart(ctx, KeyPart{Record: "x"}, true, false, nil)
	pgOrder := []string{"table begin", "rows read", "table run", "capture read", "record begin"}
	want = ""
	for _, name := range pgOrder {
		want += name + "=true "
	}
	if got := errNote(pgSteps, pgOrder...); got != want {
		t.Errorf("Postgres steps that failed:\n%s\nwant:\n%s", got, want)
	}
}

// Spec: §13.4 (Key migrations), §6.10 — the refusal of an unreachable vector
// database unwraps to the database's error.
func TestVectorKeys_UnavailableErrorUnwraps(t *testing.T) {
	cause := errors.New("connection refused")
	err := VectorKeyTarget{Unreachable: []error{cause}}.unavailable("vector-keys-1")
	if !errors.Is(err, cause) || (VectorKeyTarget{}).unavailable("vector-keys-1") != nil {
		t.Errorf("refusal %v does not unwrap to %v, or a reachable target refused", err, cause)
	}
}

// Spec: §8.4, §13.4 (Key migrations) — the purge of deprecated versions
// reports a store it cannot read or write, and the drain's last step reports
// a queueing it cannot write, so the sweep retries.
func TestDeprecatedPurgeAndFinishFailures(t *testing.T) {
	ctx := context.Background()
	steps := map[string]error{}
	closed := openTestSQLite(t)
	_ = closed.Close()
	_, steps["select"] = SelectExpiredDeprecated(ctx, closed, "t", time.Now())
	_, steps["purge begin"] = closed.PurgeDeprecatedVersions(ctx, "t", nil, time.Now())
	row := ManifestRecord{TenantID: "t", Layer: "L", ArtifactID: "a", Version: "1", ContentHash: "h", Type: "agent",
		Deprecated: true, IngestedAt: time.Now().Add(-time.Hour)}
	for name, stmt := range map[string]string{
		"row delete":        `CREATE TRIGGER refuse BEFORE DELETE ON manifests BEGIN SELECT RAISE(FAIL, 'refused'); END`,
		"entry delete":      `DROP TABLE vector_rekey`,
		"attestation sweep": `DROP TABLE artifact_attestations`,
	} {
		s := openTestSQLite(t)
		if err := s.PutManifest(ctx, row); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
		_, steps[name] = s.PurgeDeprecatedVersions(ctx, "t", []ManifestRecord{row}, time.Now())
	}
	s := openTestSQLite(t)
	live := row
	live.Deprecated = false
	if err := s.PutManifest(ctx, live); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`CREATE TRIGGER refuse BEFORE INSERT ON vector_pending BEGIN SELECT RAISE(FAIL, 'refused'); END`); err != nil {
		t.Fatal(err)
	}
	_, steps["finish queue"] = s.FinishVectorRekey(ctx, VectorRekeyEntry{TenantID: "t", Layer: "L", ArtifactID: "a", Version: "1", ContentHash: "h"},
		map[string]string{"h": "text"})
	order := []string{"select", "purge begin", "row delete", "entry delete", "attestation sweep", "finish queue"}
	want := ""
	for _, name := range order {
		want += name + "=true "
	}
	if got := errNote(steps, order...); got != want {
		t.Errorf("SQLite steps that failed:\n%s\nwant:\n%s", got, want)
	}
	if os.Getenv("PODIUM_POSTGRES_DSN") == "" {
		return
	}
	p := openPG(t, pgDatabase(t, ""))
	_, orgErr := p.PurgeDeprecatedVersions(ctx, "NOT a valid org!", nil, time.Now())
	if err := p.CreateTenant(ctx, Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.db.Exec(`DROP TABLE public.vector_rekey`); err != nil {
		t.Fatal(err)
	}
	pgRow := row
	if err := p.PutManifest(ctx, pgRow); err != nil {
		t.Fatal(err)
	}
	_, entryErr := p.PurgeDeprecatedVersions(ctx, "t", []ManifestRecord{pgRow}, time.Now())
	if orgErr == nil || entryErr == nil {
		t.Errorf("Postgres: invalid tenant %v, entry delete %v; want both reported", orgErr, entryErr)
	}
}
