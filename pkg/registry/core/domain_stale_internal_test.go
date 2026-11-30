package core

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// deleteFailingVec is the in-memory backend whose Delete fails.
type deleteFailingVec struct{ *vector.Memory }

func (deleteFailingVec) Delete(context.Context, string, string, string, string) error {
	return errors.New("index down")
}

// Spec: §4.7 — a re-embed that cannot delete a stale domain row reports the
// deletion error, joined with the embedding error when the embedding failed first.
func TestEmbedAndUpsertDomain_ReportsDeleteFailure(t *testing.T) {
	r := New(store.NewMemory(), "t", nil).WithVectorSearch(deleteFailingVec{vector.NewMemory(2)}, staticEmbedder{dim: 2})
	err := r.embedAndUpsertDomain(context.Background(), store.DomainRecord{TenantID: "t", Layer: "L", Path: "p",
		Raw: []byte("---\nunlisted: false\n---\n")})
	if err == nil || !strings.Contains(err.Error(), "vector delete: index down") {
		t.Fatalf("embedAndUpsertDomain = %v, want the deletion error", err)
	}
	r = New(store.NewMemory(), "t", nil).WithVectorSearch(deleteFailingVec{vector.NewMemory(2)}, staticEmbedder{dim: 2, fail: true})
	err = r.embedAndUpsertDomain(context.Background(), store.DomainRecord{TenantID: "t", Layer: "L", Path: "p",
		Raw: []byte("---\ndescription: text\n---\n")})
	if err == nil || !strings.Contains(err.Error(), "embed") || !strings.Contains(err.Error(), "vector delete") {
		t.Fatalf("embedAndUpsertDomain = %v, want the embedding and the deletion errors", err)
	}
}

// staticEmbedder returns a unit vector of dim for every text, or an error when fail is set.
type staticEmbedder struct {
	dim  int
	fail bool
}

func (staticEmbedder) ID() string        { return "static" }
func (staticEmbedder) Model() string     { return "static" }
func (e staticEmbedder) Dimensions() int { return e.dim }
func (e staticEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	if e.fail {
		return nil, errors.New("model down")
	}
	out := make([][]float32, len(texts))
	for i := range texts {
		v := make([]float32, e.dim)
		v[0] = 1
		out[i] = v
	}
	return out, nil
}
