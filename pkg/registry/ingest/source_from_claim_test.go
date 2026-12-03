package ingest_test

import (
	"context"
	"errors"
	"testing"
	"testing/fstest"

	"github.com/lennylabs/podium/pkg/layer/source"
	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/store"
)

// Spec: §7.3.1 (Removed artifacts) — a cycle takes the layer's source type,
// repo, ref, and last_ingested_ref from the layer as its claim finds it. A
// caller that read the layer as a local layer before a start made it a git
// layer runs the provider of the stored git source, on the stored ref, with no
// prior reference. A stored source type the resolver refuses fails the cycle
// before its first write, and the cycle hands its claim back.
func TestSourceIngest_ProviderFromTheClaimedSourceType(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	stale := store.LayerConfig{TenantID: "t", ID: "L", SourceType: "local", LocalPath: "/srv/layer"}
	if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "L", SourceType: "git",
		Repo: "https://git.acme.com/acme/a.git", Ref: "release"}); err != nil {
		t.Fatal(err)
	}
	git := &fakeProvider{files: fstest.MapFS{"a/ARTIFACT.md": &fstest.MapFile{Data: []byte(agentManifestBody("a"))}}, reference: "r1"}
	resolve := func(sourceType string) (source.Provider, error) {
		if sourceType == "git" {
			return git, nil
		}
		return nil, source.ErrInvalidConfig
	}
	res, err := ingest.SourceIngestWithOptions(ctx, st, source.Local{}, stale, ingest.SourceIngestOptions{ProviderFor: resolve})
	if err != nil || res.Accepted != 1 {
		t.Fatalf("cycle = %+v, %v; want one accepted artifact", res, err)
	}
	if git.calledWithRepo != "https://git.acme.com/acme/a.git" || git.calledWithRef != "release" || git.calledWithPrior != "" {
		t.Errorf("snapshot source = %q %q prior %q, want the stored git source with no prior reference",
			git.calledWithRepo, git.calledWithRef, git.calledWithPrior)
	}

	// A refused source type hands the claim back to the claim it displaced.
	if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "M", SourceType: "unknown"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.ClaimLayerIngest(ctx, "t", "M", "displaced"); err != nil {
		t.Fatal(err)
	}
	_, err = ingest.SourceIngestWithOptions(ctx, st, git, store.LayerConfig{TenantID: "t", ID: "M"}, ingest.SourceIngestOptions{ProviderFor: resolve})
	_, previous, cerr := st.ClaimLayerIngest(ctx, "t", "M", "next")
	if !errors.Is(err, source.ErrInvalidConfig) || cerr != nil || previous != "displaced" {
		t.Errorf("refused cycle = %v; next claim replaced %q (%v), want ErrInvalidConfig and the displaced claim handed back", err, previous, cerr)
	}
}
