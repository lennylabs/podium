package serverboot

import (
	"context"
	"testing"

	"github.com/lennylabs/podium/pkg/vector"
)

// Spec: §4.6 (Collisions), §4.7 — the takeover's vector deletion removes the
// vector of one version from the backend, and a registry with no vector
// backend has none.
func TestBuildVectorDelete(t *testing.T) {
	t.Parallel()
	if buildVectorDelete(nil) != nil {
		t.Errorf("no backend: got a deletion, want nil")
	}
	ctx := context.Background()
	vec := vector.NewMemory(2)
	for _, v := range []string{"1.0.0", "2.0.0"} {
		if err := vec.Put(ctx, "t", "ops", "ops/x", v, []float32{1, 0}); err != nil {
			t.Fatalf("Put: %v", err)
		}
	}
	if err := buildVectorDelete(vec)(ctx, "t", "ops", "ops/x", "1.0.0"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	matches, err := vec.Query(ctx, "t", []float32{1, 0}, 10, vector.AnyLayer())
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(matches) != 1 || matches[0].Version != "2.0.0" {
		t.Errorf("matches = %+v, want only ops/x@2.0.0", matches)
	}
}
