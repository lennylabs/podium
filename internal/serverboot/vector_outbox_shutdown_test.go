package serverboot

import (
	"context"
	"slices"
	"testing"

	"go.uber.org/goleak"

	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// Spec: §4.7.2, §13.12 (PODIUM_SHUTDOWN_TIMEOUT) — the vector outbox drain
// worker honors the server lifecycle context and runs as a background writer.
// It is counted while it runs, cancelling the context stops the goroutine, and
// the shutdown's wait returns once it has, so a graceful shutdown does not
// close the store under the worker. goleak fails the test if the goroutine
// outlives the wait.
func TestStartVectorOutboxWorker_StopsOnContextCancel(t *testing.T) {
	defer goleak.VerifyNone(t)
	st := store.NewMemory()
	vec := vector.NewMemory(8)
	ctx, cancel := context.WithCancel(context.Background())
	writers := &backgroundWriters{}
	// A long interval parks the goroutine on the ticker after its immediate pass.
	// The ctx.Done() case in the select must still unblock the worker and return.
	startVectorOutboxWorker(ctx, &Config{vectorOutboxInterval: 3600}, st, vec, fakeEmbedder{dim: 8}, nil, nil, "t", nil, nil, writers)
	if got := writers.still(); !slices.Equal(got, []string{"vector outbox drain"}) {
		t.Errorf("background writers running = %v, want the vector outbox drain", got)
	}
	cancel()
	if !writers.wait() {
		t.Errorf("the shutdown wait ended at its deadline with %v still running", writers.still())
	}
}
