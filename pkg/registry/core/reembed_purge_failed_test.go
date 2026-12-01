package core_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// failingFor is an embedder for model "m2" that, while fail is set, fails
// every batch holding a text that contains broken.
type failingFor struct {
	dim  int
	fail bool
}

func (failingFor) ID() string        { return "failing" }
func (failingFor) Model() string     { return "m2" }
func (e failingFor) Dimensions() int { return e.dim }
func (e failingFor) Embed(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, t := range texts {
		if e.fail && strings.Contains(t, "broken") {
			return nil, errors.New("embedding provider rejected the text")
		}
		out[i] = basis(e.dim, 0)
	}
	return out, nil
}

// Spec: §4.7 — a full re-embed in which an artifact's embedding failed purges
// no previous-model row, so that artifact keeps the vector it had; a later
// full pass without a failure purges them. Before the fix the purge ran after
// every full pass and left the failed artifact with no vector.
func TestReembed_FailedArtifactKeepsItsPreviousModelRow(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	for id, desc := range map[string]string{"pub/ok": "quokka", "pub/bad": "broken text"} {
		if err := st.PutManifest(ctx, store.ManifestRecord{TenantID: "t", ArtifactID: id, Version: "1.0.0",
			ContentHash: "sha256:" + id, Type: "agent", Description: desc, Layer: "pub"}); err != nil {
			t.Fatal(err)
		}
	}
	const dim = 8
	mem := vector.NewMemory(dim)
	// pub/gone has no manifest: only the stale-model purge removes its row.
	for _, id := range []string{"pub/ok", "pub/bad", "pub/gone"} {
		if err := mem.PutModel(ctx, "t", "pub", id, "1.0.0", basis(dim, 1), "m1"); err != nil {
			t.Fatal(err)
		}
	}
	rows := func() map[string]bool {
		t.Helper()
		got, err := mem.Query(ctx, "t", basis(dim, 1), 10, vector.AnyLayer())
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]bool{}
		for _, m := range got {
			out[m.ArtifactID] = true
		}
		return out
	}
	res, err := core.New(st, "t", pubLayer).WithVectorSearch(mem, failingFor{dim: dim, fail: true}).
		Reembed(ctx, core.ReembedOptions{})
	if err != nil || len(res.Failed) != 1 || res.Failed[0].ArtifactID != "pub/bad" {
		t.Fatalf("Reembed = %+v, %v; want pub/bad failed", res, err)
	}
	if got := rows(); !got["pub/bad"] || !got["pub/gone"] {
		t.Errorf("rows after a full pass with a failure = %v, want the previous-model rows kept", got)
	}

	// The provider accepts the text again and a full pass completes without a
	// failure: the previous model's rows are purged.
	res, err = core.New(st, "t", pubLayer).WithVectorSearch(mem, failingFor{dim: dim}).
		Reembed(ctx, core.ReembedOptions{})
	if err != nil || len(res.Failed) != 0 {
		t.Fatalf("second Reembed = %+v, %v", res, err)
	}
	if got := rows(); got["pub/gone"] || !got["pub/bad"] || !got["pub/ok"] {
		t.Errorf("rows after a full pass without a failure = %v, want pub/ok and pub/bad only", got)
	}
}
