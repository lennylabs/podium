package serverboot

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// cancelledCheck is a managed backend whose layerless check blocks until its
// context ends, as a check does when the registry shuts down mid-check.
type cancelledCheck struct{ vector.Provider }

func (cancelledCheck) HasRowsWithoutLayer(ctx context.Context, _ string) (bool, error) {
	<-ctx.Done()
	return false, ctx.Err()
}

// Spec: §4.7 — a start marks before its check only a tenant whose repair
// never completed, and a check cut short by shutdown sets no mark. Before the
// fix every start marked every tenant, so a start stopped mid-check left the
// whole fleet reporting degraded.
func TestRepairLegacyVectors_AbortedStartLeavesNoMark(t *testing.T) {
	st, newReg := checkFixture(t)
	// An earlier start's check answered: no layerless vector.
	clean := &scriptedCheck{Provider: vector.NewMemory(8), answers: []checkAnswer{{}}}
	replicaB := newReg(clean)
	repairLegacyVectors(context.Background(), legacyRepair{st: st, vec: clean, reg: replicaB})
	if searchDegraded(t, replicaB) {
		t.Fatalf("control: degraded after a clean check")
	}
	// Replica A starts and is stopped while its check runs.
	ctx, cancel := context.WithCancel(context.Background())
	blocked := cancelledCheck{Provider: vector.NewMemory(8)}
	done := make(chan struct{})
	go func() {
		repairLegacyVectors(ctx, legacyRepair{st: st, vec: blocked, reg: newReg(blocked), retry: time.Millisecond})
		close(done)
	}()
	time.Sleep(20 * time.Millisecond)
	if searchDegraded(t, replicaB) {
		t.Errorf("replica B reports degraded while replica A's check runs on a repaired tenant")
	}
	cancel()
	<-done
	if searchDegraded(t, replicaB) {
		t.Errorf("replica B reports degraded after replica A's start was stopped")
	}
}

// Spec: §4.7 — a tenant whose repair never completed is marked before its
// check, and the mark stands when that check is cut short by shutdown; a
// check that finds layerless vectors drops the completed-repair record, so
// the next start marks the tenant again.
func TestRepairLegacyVectors_RepairRecordFollowsTheCheck(t *testing.T) {
	st, newReg := checkFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	blocked := cancelledCheck{Provider: vector.NewMemory(8)}
	done := make(chan struct{})
	go func() {
		repairLegacyVectors(ctx, legacyRepair{st: st, vec: blocked, reg: newReg(blocked), retry: time.Millisecond})
		close(done)
	}()
	cancel()
	<-done
	bg := context.Background()
	if marked, _ := st.VectorLayerMark(bg, "t"); !marked {
		t.Errorf("a first start stopped mid-check left an unrepaired tenant unmarked")
	}
	clean := &scriptedCheck{Provider: vector.NewMemory(8), answers: []checkAnswer{{}}}
	repairLegacyVectors(bg, legacyRepair{st: st, vec: clean, reg: newReg(clean)})
	if ok, _ := st.VectorLayerRepaired(bg, "t"); !ok {
		t.Fatalf("a clean check recorded no completed repair")
	}
	dirty := &scriptedCheck{Provider: vector.NewMemory(8), answers: []checkAnswer{{has: true}}}
	repairLegacyVectors(bg, legacyRepair{st: st, vec: dirty, reg: newReg(dirty)})
	if ok, _ := st.VectorLayerRepaired(bg, "t"); ok {
		t.Errorf("a check that found layerless vectors kept the completed-repair record")
	}
	if marked, _ := st.VectorLayerMark(bg, "t"); !marked {
		t.Errorf("a check that found layerless vectors left the tenant unmarked")
	}
}

// repairedFails is a store whose completed-repair record cannot be read or
// written.
type repairedFails struct{ *store.Memory }

func (repairedFails) VectorLayerRepaired(context.Context, string) (bool, error) {
	return false, errors.New("db down")
}

func (repairedFails) SetVectorLayerRepaired(context.Context, string, bool) error {
	return errors.New("db down")
}

// Spec: §4.7 — a completed-repair record that cannot be read counts as
// absent, so the tenant is marked before its check; one that cannot be
// written is logged.
func TestRepairLegacyVectors_UnreadableRepairRecordMarks(t *testing.T) {
	st, _ := checkFixture(t)
	failing := repairedFails{st}
	ctx, cancel := context.WithCancel(context.Background())
	blocked := cancelledCheck{Provider: vector.NewMemory(8)}
	reg := core.New(failing, "t", []layer.Layer{{ID: "pub", Precedence: 1, Visibility: layer.Visibility{Public: true}}}).
		WithVectorSearch(blocked, topicEmbedder{})
	done := make(chan struct{})
	go func() {
		repairLegacyVectors(ctx, legacyRepair{st: failing, vec: blocked, reg: reg, retry: time.Millisecond})
		close(done)
	}()
	cancel()
	<-done
	if marked, _ := st.VectorLayerMark(context.Background(), "t"); !marked {
		t.Errorf("an unreadable completed-repair record left the tenant unmarked")
	}
	clean := &scriptedCheck{Provider: vector.NewMemory(8), answers: []checkAnswer{{}}}
	repairLegacyVectors(context.Background(), legacyRepair{st: failing, vec: clean, reg: reg})
	if marked, _ := st.VectorLayerMark(context.Background(), "t"); marked {
		t.Errorf("a clean check left the tenant marked")
	}
}
