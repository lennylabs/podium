package serverboot

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector/vectortest"
)

// putHookVec is a managed backend whose Put runs afterPut once the vector is
// written, so a test can hold one replica's outbox attempt between its
// backend write and its completion.
type putHookVec struct {
	*vectortest.Managed
	afterPut func()
}

func (v putHookVec) Put(ctx context.Context, tenantID, layerID, artifactID, version string, vec []float32) error {
	if err := v.Managed.Put(ctx, tenantID, layerID, artifactID, version, vec); err != nil {
		return err
	}
	if v.afterPut != nil {
		v.afterPut()
	}
	return nil
}

// Spec: §4.7, §13.4 (Key migrations) — two replicas share one store: replica
// B's re-key drain reads no vector under the row's new ID, replica A's outbox
// attempt marks the row's entry and writes the current vector, B's move then
// writes the old vector over it, and B's last step finds the entry marked
// and queues the row again. A's completion, which lands after that queueing,
// removes no row, because the row is no longer the enqueue A read, so A's
// next pass writes the current vector again and empties the outbox.
func TestVectorOutbox_CompletionKeepsARowTheDrainQueuedAgain(t *testing.T) {
	ctx := context.Background()
	vec := vectortest.NewManaged(8)
	st := rekeyStore(t, vec, [2]string{"team", "team/a"})
	if err := st.EnqueueVectorPending(ctx, store.VectorPending{TenantID: "t", Layer: "team", ArtifactID: "team/a", Version: "1.0.0", Text: "a"}); err != nil {
		t.Fatal(err)
	}
	emb := fakeEmbedder{dim: 8}
	regB := core.New(st, "t", []layer.Layer{{ID: "team", Precedence: 1, Visibility: layer.Visibility{Public: true}}}).WithVectorSearch(vec, emb)
	putDone, bDone, aDone := make(chan struct{}), make(chan struct{}), make(chan struct{})
	vecA := putHookVec{Managed: vec, afterPut: func() { close(putDone); <-bDone }}
	replicaA := &vectorDrainWorker{outbox: st, vec: vecA, embedder: emb, interval: time.Second, batch: 50, layers: st, rekey: st}
	now := time.Now().UTC().Add(time.Minute)
	vec.BeforeMove = func() {
		vec.BeforeMove = nil
		go func() {
			replicaA.runOnce(ctx, now)
			close(aDone)
		}()
		<-putDone
	}
	rekeyDrain(regB, 50, vectorCallTimeout)(ctx)
	close(bDone)
	<-aDone
	afterFirst, _ := st.ListVectorPending(ctx, 10, now.Add(time.Hour))
	second := &vectorDrainWorker{outbox: st, vec: vec, embedder: emb, interval: time.Second, batch: 50, layers: st, rekey: st}
	second.runOnce(ctx, now.Add(time.Hour))
	got, _, err := vec.StoredVector(ctx, "t", "team", "team/a", "1.0.0")
	left, _ := st.ListVectorPending(ctx, 10, now.Add(2*time.Hour))
	current := make([]float32, 8)
	current[0] = 1
	if len(afterFirst) != 1 || err != nil || !slices.Equal(got, current) || len(left) != 0 {
		t.Errorf("after A's first attempt %d outbox row(s); after its next pass vector %v %v and %d row(s); want 1 row kept, then the current vector and none",
			len(afterFirst), got, err, len(left))
	}
}
