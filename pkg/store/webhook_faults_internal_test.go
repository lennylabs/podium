package store

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// webhookCalls runs every WebhookStore method once and returns how many
// returned an error.
func webhookCalls(ctx context.Context, s WebhookStore) (calls, failed int) {
	now := time.Now()
	d := WebhookDelivery{TenantID: "t", ID: "d", ReceiverID: "r", ClaimToken: "c"}
	errs := []error{
		s.CreateWebhookReceiver(ctx, WebhookReceiver{TenantID: "t", ID: "r", URL: "https://hooks.acme.com/r", Secret: "s"}),
		s.DeleteWebhookReceiver(ctx, "t", "r"),
		s.RecordWebhookEvents(ctx, EventRecord{TenantID: "t", ID: "e", Type: "layer.ingested", Body: []byte("{}"), RecordedAt: now}),
	}
	_, err := s.GetWebhookReceiver(ctx, "t", "r")
	errs = append(errs, err)
	_, err = s.ListWebhookReceivers(ctx, "t")
	errs = append(errs, err)
	off := true
	_, err = s.UpdateWebhookReceiver(ctx, "t", "r", WebhookReceiverPatch{Disabled: &off})
	errs = append(errs, err)
	_, err = s.ListWebhookEvents(ctx, 0)
	errs = append(errs, err)
	_, err = s.WebhookEventTenants(ctx)
	errs = append(errs, err)
	_, err = s.ListTenantWebhookEvents(ctx, "t", 0)
	errs = append(errs, err)
	_, err = s.ExpandWebhookEvents(ctx, "t", []string{"e"})
	errs = append(errs, err)
	_, err = s.DueWebhookWindows(ctx, now)
	errs = append(errs, err)
	_, err = s.WebhookWindowRecords(ctx, "t", "r")
	errs = append(errs, err)
	_, err = s.CommitWebhookBatch(ctx, "t", "r", []string{"w"}, &d)
	errs = append(errs, err)
	_, err = s.ClaimWebhookDeliveries(ctx, now, now, 0)
	errs = append(errs, err)
	_, err = s.FinishWebhookDelivery(ctx, d, &WebhookOutcome{At: now})
	errs = append(errs, err)
	_, err = s.RescheduleWebhookDelivery(ctx, d, now)
	errs = append(errs, err)
	for _, e := range errs {
		if e != nil {
			failed++
		}
	}
	return len(errs), failed
}

// Spec: §7.3.2 — every webhook store method reports the failure of the
// database it reads or writes rather than an empty result, on SQLite and,
// with PODIUM_POSTGRES_DSN set, on Postgres.
func TestWebhookStore_ClosedDatabaseFails(t *testing.T) {
	ctx := context.Background()
	lite, err := OpenSQLite(filepath.Join(t.TempDir(), "podium.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := lite.Close(); err != nil {
		t.Fatal(err)
	}
	if calls, failed := webhookCalls(ctx, lite); failed != calls {
		t.Errorf("SQLite: %d of %d calls on a closed database failed", failed, calls)
	}
	dsn := os.Getenv("PODIUM_POSTGRES_DSN")
	if dsn == "" {
		return
	}
	pg, err := OpenPostgres(dsn)
	if err != nil {
		t.Skipf("OpenPostgres: %v", err)
	}
	if err := pg.Close(); err != nil {
		t.Fatal(err)
	}
	if calls, failed := webhookCalls(ctx, pg); failed != calls {
		t.Errorf("Postgres: %d of %d calls on a closed database failed", failed, calls)
	}
}

// Spec: §7.3.2 — a receiver row whose stored event filter is not a JSON
// list is reported as an error rather than read as an empty filter, which
// would widen the receiver to every event; and the steps inside an
// expansion, a batch commit, and a claim report a failing table rather than
// committing part of their work.
func TestWebhookStore_FaultsInsideTransactions(t *testing.T) {
	ctx := context.Background()
	open := func(t *testing.T) *SQLite {
		t.Helper()
		s, err := OpenSQLite(filepath.Join(t.TempDir(), "podium.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	}
	t.Run("corrupt filter", func(t *testing.T) {
		s := open(t)
		if err := s.CreateWebhookReceiver(ctx, WebhookReceiver{TenantID: "t", ID: "r", URL: "https://hooks.acme.com/r", Secret: "s"}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.ExecContext(ctx, `UPDATE webhook_receivers SET event_filter = 'not json'`); err != nil {
			t.Fatal(err)
		}
		if _, err := s.GetWebhookReceiver(ctx, "t", "r"); err == nil {
			t.Error("a receiver with a corrupt filter was read")
		}
		if _, err := s.ListWebhookReceivers(ctx, "t"); err == nil {
			t.Error("a list holding a corrupt filter was read")
		}
		if err := s.RecordWebhookEvents(ctx, EventRecord{TenantID: "t", ID: "e", Type: "x", Body: []byte("{}"), RecordedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.ExpandWebhookEvents(ctx, "t", []string{"e"}); err == nil {
			t.Error("an expansion over a corrupt receiver succeeded")
		}
	})
	t.Run("deliveries table gone", func(t *testing.T) {
		s := open(t)
		if err := s.CreateWebhookReceiver(ctx, WebhookReceiver{TenantID: "t", ID: "r", URL: "https://hooks.acme.com/r", Secret: "s"}); err != nil {
			t.Fatal(err)
		}
		if err := s.RecordWebhookEvents(ctx, EventRecord{TenantID: "t", ID: "e", Type: "x", Body: []byte("{}"), RecordedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.ExecContext(ctx, `DROP TABLE webhook_deliveries`); err != nil {
			t.Fatal(err)
		}
		if _, err := s.ExpandWebhookEvents(ctx, "t", []string{"e"}); err == nil {
			t.Error("an expansion stored no delivery record and reported success")
		}
		if ids, _ := s.ListTenantWebhookEvents(ctx, "t", 0); len(ids) != 1 {
			t.Errorf("a failed expansion removed its event record: %v", ids)
		}
		if _, err := s.CommitWebhookBatch(ctx, "t", "r", []string{"w"}, nil); err == nil {
			t.Error("a batch commit without its table succeeded")
		}
		if _, err := s.ClaimWebhookDeliveries(ctx, time.Now(), time.Now(), 0); err == nil {
			t.Error("a claim without its table succeeded")
		}
		if err := s.DeleteWebhookReceiver(ctx, "t", "r"); err == nil {
			t.Error("a receiver delete that could not remove its records succeeded")
		}
	})
	t.Run("receivers table gone", func(t *testing.T) {
		s := open(t)
		if err := s.RecordWebhookEvents(ctx, EventRecord{TenantID: "t", ID: "e", Type: "x", Body: []byte("{}"), RecordedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.ExecContext(ctx, `DROP TABLE webhook_receivers`); err != nil {
			t.Fatal(err)
		}
		if _, err := s.ExpandWebhookEvents(ctx, "t", []string{"e"}); err == nil {
			t.Error("an expansion that could not read the receivers succeeded")
		}
		off := true
		if _, err := s.UpdateWebhookReceiver(ctx, "t", "r", WebhookReceiverPatch{Disabled: &off}); err == nil {
			t.Error("an update without its table succeeded")
		}
	})
}
