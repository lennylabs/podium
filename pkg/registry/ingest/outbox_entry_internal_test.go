package ingest

import (
	"context"
	"errors"
	"testing"

	"github.com/lennylabs/podium/pkg/store"
)

// plainStore hides the vector outbox of the store it wraps.
type plainStore struct{ store.Store }

// Spec: §4.7 — the takeover's commit writes an outbox row only on the outbox
// path, to a store that keeps one, and for a record with embedding text.
func TestOutboxEntry(t *testing.T) {
	t.Parallel()
	mem := store.NewMemory()
	mr := store.ManifestRecord{TenantID: "t", ArtifactID: "x", Version: "1.0.0", Description: "text"}
	outbox := Request{UseVectorOutbox: true}
	for name, tc := range map[string]struct {
		st   store.Store
		req  Request
		mr   store.ManifestRecord
		want bool
	}{
		"inline path":       {st: mem, req: Request{}, mr: mr},
		"no outbox":         {st: plainStore{mem}, req: outbox, mr: mr},
		"no embedding text": {st: mem, req: outbox, mr: store.ManifestRecord{TenantID: "t", ArtifactID: "x", Version: "1.0.0"}},
		"outbox row":        {st: mem, req: outbox, mr: mr, want: true},
	} {
		if got := outboxEntry(tc.st, tc.req, tc.mr); (got != nil) != tc.want {
			t.Errorf("%s: outboxEntry = %+v, want an entry: %v", name, got, tc.want)
		}
	}
}

// failingEdges refuses every dependency-edge write.
type failingEdges struct{ store.Store }

var errEdges = errors.New("edges unavailable")

func (failingEdges) PutDependency(context.Context, string, store.DependencyEdge, string) error {
	return errEdges
}

// Spec: §4.7.3 — an edge the store refuses fails the write of the edges.
func TestPutEdges_StoreError(t *testing.T) {
	t.Parallel()
	err := putEdges(context.Background(), failingEdges{store.NewMemory()}, Request{TenantID: "t"}, []store.DependencyEdge{{From: "a", To: "b", Kind: "delegates_to"}})
	if !errors.Is(err, errEdges) {
		t.Errorf("err = %v, want the store error", err)
	}
	if err := putEdges(context.Background(), failingEdges{store.NewMemory()}, Request{TenantID: "t"}, nil); err != nil {
		t.Errorf("no edges: err = %v, want nil", err)
	}
}
