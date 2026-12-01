package serverboot

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// scriptedCheck is a managed backend whose layerless check returns the
// scripted answers in turn, repeating the last one.
type scriptedCheck struct {
	vector.Provider
	mu      sync.Mutex
	answers []checkAnswer
	calls   int
}

type checkAnswer struct {
	has bool
	err error
}

func (s *scriptedCheck) HasRowsWithoutLayer(context.Context, string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.answers[min(s.calls, len(s.answers)-1)]
	s.calls++
	return a.has, a.err
}

// errNullState is the error Weaviate answers on a collection created without
// null-state indexing.
var errNullState = errors.New("weaviate: graphql: Nullstate must be indexed to be filterable")

func checkFixture(t *testing.T) (*store.Memory, func(vector.Provider) *core.Registry) {
	t.Helper()
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutManifest(ctx, store.ManifestRecord{TenantID: "t", ArtifactID: "pub/x", Version: "1.0.0",
		ContentHash: "sha256:x", Type: "agent", Description: "quokka", Layer: "pub"}); err != nil {
		t.Fatal(err)
	}
	newReg := func(vec vector.Provider) *core.Registry {
		return core.New(st, "t", []layer.Layer{{ID: "pub", Precedence: 1, Visibility: layer.Visibility{Public: true}}}).
			WithVectorSearch(vec, topicEmbedder{})
	}
	return st, newReg
}

func searchDegraded(t *testing.T, reg *core.Registry) bool {
	t.Helper()
	res, err := reg.SearchArtifacts(core.ContextWithTenant(context.Background(), "t"), publicIdentity,
		core.SearchArtifactsOptions{Query: "zebra"})
	if err != nil {
		t.Fatal(err)
	}
	return res.Degraded
}

// Spec: §4.7 — a layerless check that cannot answer, such as the error
// Weaviate returns on a collection without null-state indexing, marks the
// tenant, so its searches report degraded. Before the fix the error was only
// logged and search reported degraded=false while every vector the earlier
// release wrote was unreachable.
func TestRepairLegacyVectors_CheckErrorMarksDegraded(t *testing.T) {
	for name, answer := range map[string]checkAnswer{
		"holds layerless rows": {has: true},
		"check errors":         {err: errNullState},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			st, newReg := checkFixture(t)
			vec := &scriptedCheck{Provider: vector.NewMemory(8), answers: []checkAnswer{answer}}
			reg := newReg(vec)
			repairLegacyVectors(ctx, legacyRepair{st: st, vec: vec, reg: reg, staticLayers: []string{"pub"}})
			if !searchDegraded(t, reg) {
				t.Errorf("%s: search reports degraded=false after the startup check", name)
			}
		})
	}
}

// Spec: §4.7 — a check that could not answer runs again every retry interval;
// once it answers that the tenant holds no layerless vector, the mark clears.
func TestRepairLegacyVectors_RetriesAFailedCheck(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st, newReg := checkFixture(t)
	vec := &scriptedCheck{Provider: vector.NewMemory(8), answers: []checkAnswer{{err: errNullState}, {err: errNullState}, {}}}
	reg := newReg(vec)
	repairLegacyVectors(ctx, legacyRepair{st: st, vec: vec, reg: reg, retry: time.Millisecond})
	deadline := time.Now().Add(5 * time.Second)
	for searchDegraded(t, reg) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if searchDegraded(t, reg) {
		t.Fatalf("the mark survived a retried check that found no layerless vector")
	}
	vec.mu.Lock()
	calls := vec.calls
	vec.mu.Unlock()
	if calls != 3 {
		t.Errorf("check ran %d times, want 3 (two failures, then the answer)", calls)
	}
}

// Spec: §4.7 — the retry loop stops when the registry shuts down.
func TestRepairLegacyVectors_RetryStopsWithContext(t *testing.T) {
	st, newReg := checkFixture(t)
	vec := &scriptedCheck{Provider: vector.NewMemory(8), answers: []checkAnswer{{err: errNullState}}}
	ctx, cancel := context.WithCancel(context.Background())
	r := legacyRepair{st: st, vec: vec, reg: newReg(vec)}
	done := make(chan struct{})
	go func() {
		r.retryUntil(ctx, func() bool { return r.checkTenant(ctx, vec, "t") })
		close(done)
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("retryUntil did not return after its context ended")
	}
}

// Spec: §4.7 — the mark lives in the metadata store: a replica that never ran
// the check reports degraded, and a full re-embed on another replica clears
// the mark for both.
func TestLegacyVectorMark_SharedAcrossReplicas(t *testing.T) {
	ctx := context.Background()
	st, newReg := checkFixture(t)
	vec := &scriptedCheck{Provider: vector.NewMemory(8), answers: []checkAnswer{{has: true}}}
	replicaA, replicaB := newReg(vec), newReg(vec)
	repairLegacyVectors(ctx, legacyRepair{st: st, vec: vec, reg: replicaA})
	if !searchDegraded(t, replicaB) {
		t.Fatalf("replica B reports degraded=false while the tenant is marked")
	}
	res, err := replicaA.Reembed(core.ContextWithTenant(ctx, "t"), core.ReembedOptions{})
	if err != nil || len(res.Failed) != 0 {
		t.Fatalf("full re-embed = %+v, %v", res, err)
	}
	if searchDegraded(t, replicaB) {
		t.Errorf("replica B still reports degraded after a full re-embed on replica A")
	}
}

// markFails is a store whose layerless-vector mark cannot be read or written.
type markFails struct{ *store.Memory }

func (markFails) VectorLayerMark(context.Context, string) (bool, error) {
	return false, errors.New("db down")
}

func (markFails) SetVectorLayerMark(context.Context, string, bool) error {
	return errors.New("db down")
}

// Spec: §4.7 — a mark that cannot be read counts as set, so search reports
// degraded; a mark that cannot be written is logged.
func TestLegacyVectorMark_UnreadableMarkIsDegraded(t *testing.T) {
	ctx := context.Background()
	st, _ := checkFixture(t)
	failing := markFails{st}
	vec := &scriptedCheck{Provider: vector.NewMemory(8), answers: []checkAnswer{{}}}
	reg := core.New(failing, "t", []layer.Layer{{ID: "pub", Precedence: 1, Visibility: layer.Visibility{Public: true}}}).
		WithVectorSearch(vec, topicEmbedder{})
	repairLegacyVectors(ctx, legacyRepair{st: failing, vec: vec, reg: reg})
	if !searchDegraded(t, reg) {
		t.Errorf("search reports degraded=false with an unreadable mark")
	}
}

// Spec: §4.7 — on a collocated store the repair marks the tenant while it
// runs and clears the mark when it completes; a repair that fails keeps it.
func TestRepairLegacyVectors_CollocatedMark(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st, newReg := checkFixture(t)
	mem := vector.NewMemory(8)
	v := make([]float32, 8)
	v[0] = 1
	if err := mem.Put(ctx, "t", "", "pub/x", "1.0.0", v); err != nil {
		t.Fatal(err)
	}
	failing := failingBackfill{Memory: mem, setErr: errors.New("write failed")}
	repairLegacyVectors(ctx, legacyRepair{st: st, vec: failing, reg: newReg(failing), staticLayers: []string{"pub"}})
	if marked, _ := st.VectorLayerMark(ctx, "t"); !marked {
		t.Errorf("a failed collocated repair left the tenant unmarked")
	}
	repairLegacyVectors(ctx, legacyRepair{st: st, vec: mem, reg: newReg(mem), staticLayers: []string{"pub"}})
	if marked, _ := st.VectorLayerMark(ctx, "t"); marked {
		t.Errorf("a completed collocated repair left the tenant marked")
	}
	if rows, _ := mem.RowsWithoutLayer(ctx, "t"); len(rows) != 0 {
		t.Errorf("rows without a layer after the repair: %v", rows)
	}
}

// slowCheck is a managed backend whose layerless check answers "none" only
// once release is closed.
type slowCheck struct {
	vector.Provider
	release chan struct{}
}

func (s slowCheck) HasRowsWithoutLayer(ctx context.Context, _ string) (bool, error) {
	select {
	case <-s.release:
	case <-ctx.Done():
	}
	return false, nil
}

// Spec: §4.7 — every tenant is marked before its check starts, so search
// reports degraded while the first check after an upgrade runs. Before the
// fix no mark existed until the check answered, up to its 30 s timeout.
func TestRepairLegacyVectors_MarkedBeforeTheCheckAnswers(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st, newReg := checkFixture(t)
	vec := slowCheck{Provider: vector.NewMemory(8), release: make(chan struct{})}
	reg := newReg(vec)
	done := make(chan struct{})
	go func() {
		repairLegacyVectors(ctx, legacyRepair{st: st, vec: vec, reg: reg, retry: time.Hour})
		close(done)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for !searchDegraded(t, reg) && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if !searchDegraded(t, reg) {
		t.Errorf("search reports degraded=false while the first check runs")
	}
	close(vec.release)
	<-done
	if searchDegraded(t, reg) {
		t.Errorf("the mark survived a check that found no layerless vector")
	}
}

// scanFails is the in-memory backend whose scan for layerless rows fails the
// first fails times.
type scanFails struct {
	*vector.Memory
	mu    sync.Mutex
	fails int
}

func (s *scanFails) RowsWithoutLayer(ctx context.Context, tenant string) ([]vector.RowKey, error) {
	s.mu.Lock()
	if s.fails > 0 {
		s.fails--
		s.mu.Unlock()
		return nil, errors.New("db down")
	}
	s.mu.Unlock()
	return s.Memory.RowsWithoutLayer(ctx, tenant)
}

// Spec: §4.7 — a collocated repair whose scan fails keeps the tenant marked
// and runs again every retry interval until it completes. Before the fix the
// tenant was never marked and the repair never ran again.
func TestRepairLegacyVectors_CollocatedScanErrorRetries(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st, newReg := checkFixture(t)
	mem := vector.NewMemory(8)
	v := make([]float32, 8)
	v[0] = 1
	if err := mem.Put(ctx, "t", "", "pub/x", "1.0.0", v); err != nil {
		t.Fatal(err)
	}
	vec := &scanFails{Memory: mem, fails: 2}
	reg := newReg(vec)
	repairLegacyVectors(ctx, legacyRepair{st: st, vec: vec, reg: reg, staticLayers: []string{"pub"}, retry: time.Millisecond})
	if marked, _ := st.VectorLayerMark(ctx, "t"); !marked {
		t.Fatalf("a repair whose scan failed left the tenant unmarked")
	}
	deadline := time.Now().Add(5 * time.Second)
	for searchDegraded(t, reg) && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if searchDegraded(t, reg) {
		t.Fatalf("the repair did not run again after its scan failed")
	}
	if rows, _ := mem.RowsWithoutLayer(ctx, "t"); len(rows) != 0 {
		t.Errorf("rows without a layer after the retried repair: %v", rows)
	}
}
