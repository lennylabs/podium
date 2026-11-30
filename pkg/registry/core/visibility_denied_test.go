package core_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
)

// Spec: §8.1 — when LoadArtifact returns not_found because the
// artifact's layer is invisible to the caller, the registry
// emits a visibility.denied audit event naming the target.
func TestLoadArtifact_EmitsVisibilityDeniedWhenLayerInvisible(t *testing.T) {
	t.Parallel()
	const tenantID = "t"
	st := store.NewMemory()
	if err := st.CreateTenant(context.Background(), store.Tenant{ID: tenantID}); err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}
	if err := st.PutManifest(context.Background(), store.ManifestRecord{
		TenantID: tenantID, ArtifactID: "team/secret", Version: "1.0.0",
		ContentHash: "sha256:a", Type: "agent", Layer: "private",
	}); err != nil {
		t.Fatalf("PutManifest: %v", err)
	}
	rec := &recorder{}
	reg := core.New(st, tenantID, []layer.Layer{
		{ID: "private", Precedence: 1, Visibility: layer.Visibility{Users: []string{"alice"}}},
	}).WithAudit(rec.emit)

	bob := layer.Identity{Sub: "bob", IsAuthenticated: true}
	_, err := reg.LoadArtifact(context.Background(), bob, "team/secret", core.LoadArtifactOptions{})
	if err == nil {
		t.Fatalf("LoadArtifact: want not_found, got nil")
	}

	denied := false
	for _, e := range rec.events {
		if e.Type == "visibility.denied" && e.Target == "team/secret" {
			denied = true
		}
	}
	if !denied {
		t.Errorf("audit events missing visibility.denied for team/secret: %+v", rec.events)
	}
}

// Spec: §8.1, §13.8 (Metric content) — a load of an ID that does not exist
// writes the same audit records as a load of an ID hidden from the caller: an
// artifact.loaded event of result size 0 and a visibility.denied event, with no
// field that tells the two apart, so the audit delivery series and the audit
// volume carry no existence signal.
func TestLoadArtifact_MissingIDAuditsAsHiddenID(t *testing.T) {
	t.Parallel()
	const tenantID = "t"
	st := store.NewMemory()
	_ = st.CreateTenant(context.Background(), store.Tenant{ID: tenantID})
	if err := st.PutManifest(context.Background(), store.ManifestRecord{
		TenantID: tenantID, ArtifactID: "team/aaaaaa", Version: "1.0.0",
		ContentHash: "sha256:a", Type: "agent", Layer: "private",
	}); err != nil {
		t.Fatalf("PutManifest: %v", err)
	}
	reg := func() (*core.Registry, *recorder) {
		rec := &recorder{}
		return core.New(st, tenantID, []layer.Layer{
			{ID: "private", Precedence: 1, Visibility: layer.Visibility{Users: []string{"alice"}}},
		}).WithAudit(rec.emit), rec
	}
	bob := layer.Identity{Sub: "bob", IsAuthenticated: true}
	shape := func(id string) []string {
		r, rec := reg()
		_, _ = r.LoadArtifact(context.Background(), bob, id, core.LoadArtifactOptions{})
		var out []string
		for _, e := range rec.events {
			out = append(out, fmt.Sprintf("%s caller=%s size=%d ctx=%v redact=%v", e.Type, e.Caller, e.ResultSize, e.Context, e.RedactKeys))
			if e.Target != id {
				t.Errorf("%s event names target %q, want %q", e.Type, e.Target, id)
			}
		}
		return out
	}
	hidden, missing := shape("team/aaaaaa"), shape("team/zzzzzz")
	if fmt.Sprint(hidden) != fmt.Sprint(missing) {
		t.Errorf("hidden-ID load audited %v, missing-ID load audited %v; want the same records", hidden, missing)
	}
	if len(missing) != 2 {
		t.Errorf("missing-ID load audited %v, want artifact.loaded and visibility.denied", missing)
	}
}
