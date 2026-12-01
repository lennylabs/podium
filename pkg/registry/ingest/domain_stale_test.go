package ingest_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/store"
)

// Spec: §4.7 — when a DOMAIN.md's embedding or its write fails, ingest deletes
// the layer's row for the path and reports the failure, joined with the
// deletion's own error when that fails too.
func TestIngest_DomainEmbedFailureDeletesRow(t *testing.T) {
	cases := map[string]struct {
		embedErr, putErr, delErr error
		wantReason               []string
	}{
		"embed fails":            {embedErr: errors.New("model down"), wantReason: []string{"embed: model down"}},
		"put fails":              {putErr: errors.New("index down"), wantReason: []string{"vector put: index down"}},
		"put and delete fail":    {putErr: errors.New("index down"), delErr: errors.New("still down"), wantReason: []string{"vector put: index down", "vector delete: still down"}},
		"empty text, delete err": {delErr: errors.New("still down"), wantReason: []string{"vector delete: still down"}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			st := store.NewMemory()
			if err := st.CreateTenant(context.Background(), store.Tenant{ID: "t"}); err != nil {
				t.Fatal(err)
			}
			raw := "---\ndescription: AP ops\n---\n"
			if name == "empty text, delete err" {
				raw = "---\nunlisted: false\n---\n"
			}
			var deletes int
			res, err := ingest.Ingest(context.Background(), st, ingest.Request{
				TenantID: "t", LayerID: "L",
				Files: fstest.MapFS{
					"finance/DOMAIN.md":       &fstest.MapFile{Data: []byte(raw)},
					"finance/pay/ARTIFACT.md": &fstest.MapFile{Data: []byte(agentArtifact("pay"))},
				},
				Embedder: func(_ context.Context, text string) ([]float32, error) {
					if strings.Contains(text, "AP ops") && tc.embedErr != nil {
						return nil, tc.embedErr
					}
					return []float32{1, 0}, nil
				},
				DomainVectorPut: func(_ context.Context, _, _, _ string, v []float32) error {
					if v == nil {
						deletes++
						return tc.delErr
					}
					return tc.putErr
				},
			})
			if err != nil {
				t.Fatalf("Ingest: %v", err)
			}
			if deletes != 1 {
				t.Errorf("row deletions = %d, want 1", deletes)
			}
			if len(res.EmbeddingFailures) != 1 {
				t.Fatalf("embedding failures = %+v, want one", res.EmbeddingFailures)
			}
			for _, want := range tc.wantReason {
				if !strings.Contains(res.EmbeddingFailures[0].Reason, want) {
					t.Errorf("failure reason %q lacks %q", res.EmbeddingFailures[0].Reason, want)
				}
			}
		})
	}
}
