package core_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/registry/core"
)

// Spec: §13.4 (Key migrations) — a write whose mark of the entry fails writes
// no vector and fails, so the re-embed reports the row; a drain whose read of
// the row for its last step fails keeps the entry for a later pass.
func TestDrainVectorRekey_MarkAndRowReadFailures(t *testing.T) {
	mark := newRekeyFixture(t, []string{"a"})
	markReg := core.New(failingRekeyStore{Memory: mark.st, fail: "mark"}, "t", pubLayer).WithVectorSearch(mark.vec, scriptedEmbedder{dim: rekeyDim})
	res, err := markReg.Reembed(mark.ctx, core.ReembedOptions{})
	read := newRekeyFixture(t, []string{"a"})
	readReg := core.New(failingRekeyStore{Memory: read.st, fail: "get"}, "t", pubLayer).WithVectorSearch(read.vec, scriptedEmbedder{dim: rekeyDim})
	drain, drainErr := readReg.DrainVectorRekey(read.ctx, 0, time.Minute)
	got := fmt.Sprintf("re-embed failed=%d %v %s | drain %+v %v %s", len(res.Failed), err, mark.state(t, "a"), drain, drainErr, read.state(t, "a"))
	want := "re-embed failed=1 <nil> a:new=false,old=true,entry=true | drain {Moved:0 Queued:0 Dropped:0 Failed:1} <nil> a:new=true,old=false,entry=true"
	if got != want {
		t.Errorf("mark and row read failures:\n%s\nwant:\n%s", got, want)
	}
}
