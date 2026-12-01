package serverboot

import (
	"testing"
	"time"
)

// waitBegun reports whether b's shutdown wait has begun.
func (b *backgroundWriters) waitBegun() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.stopping
}

// Spec: §13.12 (PODIUM_SHUTDOWN_TIMEOUT) — the start rules of the background
// writers. During the wait, while a writer still runs, Go starts work and
// runs it, as a webhook delivery that a running writer's event starts. Once
// the wait has ended at its deadline with that writer still counted, the
// stores are about to close, so Go starts nothing even though a writer runs.
// A context deliveryContext returns after the wait has ended has ended too.
func TestBackgroundWriters_StartRulesDuringAndAfterTheWait(t *testing.T) {
	b := &backgroundWriters{timeout: 300 * time.Millisecond}
	held := make(chan struct{})
	defer close(held)
	if !b.Go("held writer", func() { <-held }) {
		t.Fatal("Go refused a start before the shutdown")
	}
	returned := make(chan bool, 1)
	go func() { returned <- b.wait() }()
	deadline := time.Now().Add(5 * time.Second)
	for !b.waitBegun() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if !b.waitBegun() {
		t.Fatal("the wait did not begin")
	}
	ran := make(chan struct{})
	if !b.Go("webhook delivery", func() { close(ran) }) {
		t.Fatal("Go refused a start during the wait while a writer still runs")
	}
	select {
	case <-ran:
	case <-time.After(5 * time.Second):
		t.Fatal("the work Go started during the wait did not run")
	}
	if <-returned {
		t.Fatal("the wait reported every writer returned, want it ended at the deadline with the held writer running")
	}
	if got := b.still(); len(got) != 1 || got[0] != "held writer" {
		t.Fatalf("writers running after the deadline = %v, want the held writer", got)
	}
	if b.Go("late delivery", func() {}) {
		t.Error("Go started work after the wait ended at its deadline, while the stores close")
	}
	if b.deliveryContext().Err() == nil {
		t.Error("deliveryContext after the wait returned a context that has not ended")
	}
}

// Spec: §13.12 (PODIUM_SHUTDOWN_TIMEOUT) — after a wait that returned
// because nothing ran, Go starts nothing.
func TestBackgroundWriters_NoStartDuringAnIdleWait(t *testing.T) {
	b := &backgroundWriters{timeout: time.Minute}
	if !b.wait() {
		t.Fatal("an idle wait did not return true")
	}
	if b.Go("late delivery", func() {}) {
		t.Error("Go started work after the wait returned")
	}
}
