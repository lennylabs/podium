package core_test

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
)

// Spec: §13.4 (Key migrations) — a write of a row's vector marks the row's
// entry before its backend write: a re-embed whose embedding fails after the
// mark leaves the entry marked, so the drain still moves the old vector,
// deletes the old ID, and queues the row; a re-embed that succeeds deletes
// the entry and the old ID.
func TestDrainVectorRekey_WriterMarksTheEntryBeforeItsWrite(t *testing.T) {
	failed := newRekeyFixture(t, []string{"a"})
	broken := core.New(failed.st, "t", pubLayer).WithVectorSearch(failed.vec, scriptedEmbedder{dim: rekeyDim, err: errors.New("embedder down")})
	reembed, reembedErr := broken.Reembed(failed.ctx, core.ReembedOptions{})
	markedState := failed.state(t, "a")
	res, err := failed.reg.DrainVectorRekey(failed.ctx, 0, time.Minute)
	got := fmt.Sprintf("re-embed failed=%d %v %s | drain %+v %v %s queued=%s", len(reembed.Failed), reembedErr, markedState,
		res, err, failed.state(t, "a"), failed.queued(t))
	want := "re-embed failed=1 <nil> a:new=false,old=true,entry=true | drain {Moved:0 Queued:1 Dropped:0 Failed:0} <nil> " +
		"a:new=true,old=false,entry=false queued=[L/a]"
	if got != want {
		t.Errorf("failed write after the mark:\n%s\nwant:\n%s", got, want)
	}

	written := newRekeyFixture(t, []string{"a"})
	if _, err := written.reg.Reembed(written.ctx, core.ReembedOptions{}); err != nil {
		t.Fatal(err)
	}
	if got, want := written.state(t, "a"), "a:new=true,old=false,entry=false"; got != want {
		t.Errorf("successful write: %s, want %s", got, want)
	}
}

// Spec: §13.4 (Key migrations) — when the entry's row was purged and stored
// again with other content during the drain, step 4 queues the new row in
// its transaction, so a pass that stops before step 5, here because the
// delete of the moved vector fails, still leaves the new row queued.
func TestDrainVectorRekey_StopBetweenStepsFourAndFiveLeavesTheRowQueued(t *testing.T) {
	f := newRekeyFixtureDeprecated(t, []string{"a"}, []string{"a"})
	f.vec.BeforeMove = func() {
		f.vec.BeforeMove = nil
		if _, err := purgeDeprecated(f.ctx, f.st, time.Now()); err != nil {
			t.Error(err)
		}
		if err := f.st.PutManifest(f.ctx, store.ManifestRecord{TenantID: "t", Layer: "L", ArtifactID: "a", Version: "1.0.0",
			ContentHash: "sha256:new", Type: "agent", Description: "a"}); err != nil {
			t.Error(err)
		}
		f.vec.Fail["delete"] = errors.New("backend down")
	}
	res, err := f.reg.DrainVectorRekey(f.ctx, 0, time.Minute)
	got := fmt.Sprintf("%+v %v queued=%s", res, err, f.queued(t))
	if want := "{Moved:0 Queued:0 Dropped:1 Failed:1} <nil> queued=[L/a]"; got != want {
		t.Errorf("stop after step 4: %s, want %s", got, want)
	}
}
