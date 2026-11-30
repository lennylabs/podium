package core_test

import (
	"context"
	"testing"
	"testing/fstest"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/store"
)

// Spec: §13.8 (Metric content) — the not-found observer fires once for every
// load answered as not found, alike for an ID held only in a layer the caller
// cannot see and for an ID that does not exist, and not for a served load. The
// visibility.denied audit event is recorded for both alike.
func TestNotFoundObserver_HiddenAndMissingAlike(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	art := func(desc string) *fstest.MapFile {
		return &fstest.MapFile{Data: []byte("---\ntype: agent\nversion: 1.0.0\ndescription: " + desc + "\n---\n\nbody\n")}
	}
	for layerID, files := range map[string]fstest.MapFS{
		"pub":  {"welcome/ARTIFACT.md": art("public welcome")},
		"team": {"secret/ARTIFACT.md": art("team secret")},
	} {
		if _, err := ingest.Ingest(ctx, st, ingest.Request{TenantID: "t", LayerID: layerID, Files: files}); err != nil {
			t.Fatalf("ingest %s: %v", layerID, err)
		}
	}
	var notFound int
	var denied []string
	reg := core.New(st, "t", []layer.Layer{
		{ID: "pub", Precedence: 1, Visibility: layer.Visibility{Public: true}},
		{ID: "team", Precedence: 2, Visibility: layer.Visibility{Groups: []string{"team"}}},
	}).WithNotFoundObserver(func() { notFound++ }).
		WithAudit(func(_ context.Context, e core.AuditEvent) {
			if e.Type == "visibility.denied" {
				denied = append(denied, e.Target)
			}
		})
	anon := layer.Identity{}
	load := func(id string) {
		t.Helper()
		_, _ = reg.LoadArtifact(ctx, anon, id, core.LoadArtifactOptions{})
	}

	load("secret")
	afterHidden := notFound
	load("does-not-exist")
	afterMissing := notFound - afterHidden
	if afterHidden != 1 || afterMissing != 1 {
		t.Errorf("observer fired %d times for the hidden ID and %d for the missing one, want 1 and 1", afterHidden, afterMissing)
	}
	if _, err := reg.LoadArtifact(ctx, anon, "welcome", core.LoadArtifactOptions{}); err != nil {
		t.Fatalf("load welcome: %v", err)
	}
	if notFound != 2 {
		t.Errorf("observer fired for a served load: count %d, want 2", notFound)
	}
	if len(denied) != 2 || denied[0] != "secret" || denied[1] != "does-not-exist" {
		t.Errorf("visibility.denied events = %v, want [secret does-not-exist]", denied)
	}
}
