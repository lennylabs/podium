package core_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/registry/core"
)

// Spec: §13.4 (Key migrations) — each drain pass continues the work list
// after the entries the previous pass took and starts again from the first
// entry at its end, so an entry that fails on every pass does not keep the
// entries after it from being drained.
func TestDrainVectorRekey_FailingEntriesDoNotStarveTheRest(t *testing.T) {
	f := newRekeyFixture(t, []string{"a", "b", "c"})
	reg := core.New(failingRekeyStore{Memory: f.st, fail: "finish:a"}, "t", pubLayer).WithVectorSearch(f.vec, scriptedEmbedder{dim: rekeyDim})
	var passes []string
	for range 4 {
		res, err := reg.DrainVectorRekey(f.ctx, 1, time.Minute)
		passes = append(passes, fmt.Sprintf("%d/%d %v", res.Moved, res.Failed, err))
	}
	got := strings.Join(passes, " ") + " " + f.state(t, "a", "b", "c")
	want := "0/1 <nil> 1/0 <nil> 1/0 <nil> 0/1 <nil> a:new=true,old=false,entry=true b:new=true,old=false,entry=false c:new=true,old=false,entry=false"
	if got != want {
		t.Errorf("passes:\n%s\nwant:\n%s", got, want)
	}
}

// Spec: §4.7 (Vectors written before per-layer keys), §13.4 (Key migrations)
// — when both the old ID and the new ID hold a vector, as on Pinecone after a
// write under the prefixed ID, the drain keeps the vector under the new ID,
// moves nothing over it, and deletes the old ID and the entry.
func TestDrainVectorRekey_NewVectorIsNotOverwritten(t *testing.T) {
	f := newRekeyFixture(t, []string{"a"})
	if err := f.vec.Put(f.ctx, "t", "L", "a", "1.0.0", basis(rekeyDim, 1)); err != nil {
		t.Fatal(err)
	}
	res, err := f.reg.DrainVectorRekey(f.ctx, 0, time.Minute)
	stored, _, serr := f.vec.StoredVector(f.ctx, "t", "L", "a", "1.0.0")
	moves := slices.ContainsFunc(f.vec.Ops(), func(op string) bool { return strings.HasPrefix(op, "move ") })
	got := fmt.Sprintf("%+v %v kept=%v %v moved=%v %s queued=%s", res, err, slices.Equal(stored, basis(rekeyDim, 1)), serr, moves, f.state(t, "a"), f.queued(t))
	want := "{Moved:1 Queued:0 Dropped:0 Failed:0} <nil> kept=true <nil> moved=false a:new=true,old=false,entry=false queued=[]"
	if got != want {
		t.Errorf("drain:\n%s\nwant:\n%s", got, want)
	}
}
