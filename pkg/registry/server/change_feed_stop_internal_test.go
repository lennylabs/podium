package server

import (
	"context"
	"errors"
	"testing"

	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
)

// Spec: §7.6 (Stop) — subscribe checks for the stop under the bus's mutex,
// so a request that passed the handler's check while the registry stopped
// gets the stopped refusal and starts no feed.
func TestEventBus_SubscribeAfterStopIsRefused(t *testing.T) {
	t.Parallel()
	srv := New(core.New(store.NewMemory(), "t", nil))
	srv.events.stop()
	_, _, _, err := srv.events.subscribe(context.Background(), "t", nil)
	if !errors.Is(err, errEventsStopped) {
		t.Fatalf("subscribe after the stop = %v, want errEventsStopped", err)
	}
	srv.events.mu.Lock()
	running := srv.events.running
	srv.events.mu.Unlock()
	if running {
		t.Fatal("a subscription after the stop started the feed")
	}
}
