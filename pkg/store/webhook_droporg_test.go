package store

import (
	"context"
	"strconv"
	"testing"
	"time"
)

// Spec: §7.3.2, §4.7.1 — dropping an org on Postgres removes its webhook
// event and delivery records from the cross-org tables, and leaves another
// org's records. It skips without PODIUM_POSTGRES_DSN.
func TestPostgres_DropOrgRemovesWebhookRecords(t *testing.T) {
	gone := "drophooks-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	kept := gone + "-kept"
	p, _ := openPostgresOrg(t, gone)
	ctx := context.Background()
	if err := p.CreateTenant(ctx, Tenant{ID: kept, Name: kept}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.DropOrg(context.Background(), kept) })
	now := time.Now()
	for _, tenant := range []string{gone, kept} {
		if err := p.CreateWebhookReceiver(ctx, WebhookReceiver{TenantID: tenant, ID: "r", URL: "https://hooks.acme.com/r", Secret: "s"}); err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{"e1", "e2"} {
			if err := p.RecordWebhookEvents(ctx, EventRecord{TenantID: tenant, ID: id, Type: "layer.ingested", Body: []byte("{}"), RecordedAt: now}); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := p.ExpandWebhookEvents(ctx, tenant, []string{"e1"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.DropOrg(ctx, gone); err != nil {
		t.Fatal(err)
	}
	count := func(table, tenant string) int {
		var n int
		if err := p.db.QueryRowContext(ctx, `SELECT count(*) FROM public.`+table+` WHERE tenant_id = $1`, tenant).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	got := [4]int{count("webhook_events", gone), count("webhook_deliveries", gone), count("webhook_events", kept), count("webhook_deliveries", kept)}
	if got != [4]int{0, 0, 1, 1} {
		t.Errorf("records after the drop (events, deliveries of the dropped org, then of the kept org) = %v, want [0 0 1 1]", got)
	}
}
