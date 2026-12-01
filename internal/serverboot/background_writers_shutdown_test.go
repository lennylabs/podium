package serverboot

import (
	"context"
	"net"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lennylabs/podium/internal/clock"
	"github.com/lennylabs/podium/internal/testharness"
	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/store/storetest"
	"github.com/lennylabs/podium/pkg/webhook"
)

// heldUsageStore holds every usage flush until the flush's context ends, as
// a store whose write is slow when the shutdown begins.
type heldUsageStore struct {
	*store.Memory
	entered chan struct{}
	once    sync.Once
}

func (h *heldUsageStore) AddUsageCounts(ctx context.Context, tenantID string, rows []store.UsageCount) error {
	h.once.Do(func() { close(h.entered) })
	<-ctx.Done()
	return ctx.Err()
}

// Spec: §8.7, §13.12 (PODIUM_SHUTDOWN_TIMEOUT) — the usage flush and
// retention loops run as background writers. A flush held in flight is
// counted under "usage flush", and the shutdown's wait returns only once the
// cancelled flush has returned, so the store does not close under it.
func TestStartUsageCounts_ShutdownWaitsForAFlush(t *testing.T) {
	t.Parallel()
	st := &heldUsageStore{Memory: store.NewMemory(), entered: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutManifest(ctx, storetest.Seal(t, store.ManifestRecord{TenantID: "t", ArtifactID: "x", Version: "1.0.0", ContentHash: "sha256:x", Type: "agent", Body: []byte("b"), Layer: "team"}, nil, nil)); err != nil {
		t.Fatal(err)
	}
	now := clock.NewFrozen(time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC))
	counter := core.NewUsageCounter(now)
	reg := core.New(st, "t", nil).WithUsageCounts(counter)
	writers := &backgroundWriters{timeout: time.Minute}
	startUsageCounts(ctx, usageConfig{flushInterval: 10 * time.Millisecond, retentionDays: 10}, st, counter, now, writers)
	if _, err := reg.LoadArtifact(ctx, layer.Identity{IsPublic: true}, "x", core.LoadArtifactOptions{}); err != nil {
		t.Fatalf("LoadArtifact: %v", err)
	}
	select {
	case <-st.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("no usage flush reached the store")
	}
	if got := writers.still(); !slices.Equal(got, []string{"usage flush", "usage retention"}) {
		t.Errorf("background writers running = %v, want the usage flush and retention loops", got)
	}
	cancel()
	if !writers.wait() {
		t.Fatalf("the shutdown wait ended at its deadline with %v still running", writers.still())
	}
	if got := writers.still(); len(got) != 0 {
		t.Errorf("background writers still running after the wait: %v", got)
	}
}

// Spec: §7.3.2, §13.12 (PODIUM_SHUTDOWN_TIMEOUT) — a stopping registry
// cancels a webhook delivery in flight and waits for it before it returns,
// and the cancelled delivery records nothing on the receiver. The receiver's
// host accepts the connection and never answers, so the delivery is held in
// its TLS handshake when the shutdown begins. A registry that delivered
// under a background context returned with the delivery still running; that
// delivery then recorded a failure on the receiver after the registry
// stopped.
func TestRun_ShutdownWaitsForAWebhookDelivery(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	connected := make(chan struct{})
	var held []net.Conn
	var heldMu sync.Mutex
	go func() {
		var once sync.Once
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			heldMu.Lock()
			held = append(held, c)
			heldMu.Unlock()
			once.Do(func() { close(connected) })
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		heldMu.Lock()
		defer heldMu.Unlock()
		for _, c := range held {
			_ = c.Close()
		}
	})

	f := newBootFixture(t)
	hooks := filepath.Join(f.home, "webhooks.json")
	fs, err := webhook.LoadFileStore(hooks)
	if err != nil {
		t.Fatal(err)
	}
	receiver := webhook.Receiver{
		ID: "held", TenantID: core.OrgIDForName("default"), URL: "https://" + ln.Addr().String() + "/hook",
		Secret: "s", CreatedAt: time.Now().UTC(),
	}
	if err := fs.Put(context.Background(), receiver); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PODIUM_WEBHOOK_STORE_PATH", hooks)
	t.Setenv("PODIUM_WEBHOOK_ALLOWED_TARGETS", "127.0.0.1")
	root := filepath.Join(f.home, "client-layer")
	testharness.WriteTree(t, root, testharness.WriteTreeOption{Path: "beta/ARTIFACT.md", Content: artifactBody})

	logs, err := f.bootWith(t, func() {
		registerClientLayer(t, f.addr, root)
		reingestClientLayer(t, f.addr)
		select {
		case <-connected:
		case <-time.After(10 * time.Second):
			t.Error("no webhook delivery reached the receiver's host")
		}
	})
	if err != nil {
		t.Fatalf("run: %v\n%s", err, logs)
	}
	if running := goroutinesIn("webhook.(*Worker).Deliver"); running != 0 {
		t.Errorf("%d webhook deliveries still ran after run returned", running)
	}
	after, err := webhook.LoadFileStore(hooks)
	if err != nil {
		t.Fatal(err)
	}
	got, err := after.Get(context.Background(), receiver.TenantID, receiver.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.FailureCount != 0 || !got.LastFailure.IsZero() {
		t.Errorf("the cancelled delivery recorded failure_count %d at %v, want nothing recorded", got.FailureCount, got.LastFailure)
	}
}

// goroutinesIn counts the goroutines whose stack holds a frame of fn.
func goroutinesIn(fn string) int {
	buf := make([]byte, 1<<20)
	n := runtime.Stack(buf, true)
	count := 0
	for _, g := range strings.Split(string(buf[:n]), "\n\n") {
		if strings.Contains(g, fn) {
			count++
		}
	}
	return count
}
