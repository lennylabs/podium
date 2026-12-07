package server_test

import (
	"context"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/webhook"
)

// publishIngest records the §7.3.2 event record that an ingest write commits
// with its change, then publishes the event as the ingest path does after
// that commit, so both the change-event stream and the webhook path see it.
func publishIngest(t testing.TB, ctx context.Context, srv *server.Server, w *webhook.Worker, scope core.EventScope, eventType string, data map[string]any) {
	t.Helper()
	if ev, ok := srv.WebhookEvent(ctx, scope, eventType, data); ok {
		if err := w.Store.RecordWebhookEvents(ctx, ev); err != nil {
			t.Fatalf("record %s: %v", eventType, err)
		}
	}
	srv.PublishEvent(ctx, scope, eventType, data)
}

// runWorker runs w's dispatcher with a short poll interval until the test
// ends.
func runWorker(t testing.TB, w *webhook.Worker) {
	t.Helper()
	w.PollInterval = 10 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); w.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
}
