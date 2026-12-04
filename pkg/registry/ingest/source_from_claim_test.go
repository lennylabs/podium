package ingest_test

import (
	"context"
	"errors"
	"strings"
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

// Spec: §4.7.11 (Mark reset), §7.3.1 (Removed artifacts) — a reset reingest
// checks the source configuration of the layer as the store holds it, which
// the claim then finds: a caller copy that names a source type the resolver
// refuses does not refuse a reset of a layer a start made a valid git layer,
// and a stored git layer with no ref is refused before the claim, leaving the
// recorded commit.
func TestSourceIngest_ResetChecksTheStoredSource(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	git := &fakeProvider{files: fstest.MapFS{"a/ARTIFACT.md": &fstest.MapFile{Data: []byte(agentManifestBody("a"))}}, reference: "r1"}
	resolve := func(sourceType string) (source.Provider, error) {
		if sourceType == "git" {
			return checkedProvider{git}, nil
		}
		return nil, source.ErrInvalidConfig
	}
	commit := strings.Repeat("a", 40)
	for id, ref := range map[string]string{"valid": "release", "no-ref": ""} {
		if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: id, SourceType: "git",
			Repo: "https://git.acme.com/acme/a.git", Ref: ref}); err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := st.ClaimLayerIngestWithReset(ctx, "t", id, "seed", commit); err != nil {
			t.Fatal(err)
		}
	}
	stale := store.LayerConfig{TenantID: "t", ID: "valid", SourceType: "retired"}
	reset := &ingest.MarkReset{}
	if res, err := ingest.SourceIngestWithOptions(ctx, st, nil, stale, ingest.SourceIngestOptions{ProviderFor: resolve, MarkReset: reset}); err != nil || res.Accepted != 1 {
		t.Fatalf("reset of a stored valid git layer = %+v, %v; want one accepted artifact", res, err)
	}
	_, err := ingest.SourceIngestWithOptions(ctx, st, nil, store.LayerConfig{TenantID: "t", ID: "no-ref", SourceType: "git"},
		ingest.SourceIngestOptions{ProviderFor: resolve, MarkReset: reset})
	lc, gerr := st.GetLayerConfig(ctx, "t", "no-ref")
	if !errors.Is(err, source.ErrInvalidConfig) || gerr != nil || lc.AttestationRecord.Commit != commit {
		t.Errorf("reset of a git layer with no ref = %v; recorded commit %q (%v), want ErrInvalidConfig and %q", err, lc.AttestationRecord.Commit, gerr, commit)
	}
}

// checkedProvider is a provider that refuses a configuration with no ref, as
// the git source does.
type checkedProvider struct{ *fakeProvider }

func (checkedProvider) CheckConfig(cfg source.LayerConfig) error {
	return source.Git{}.CheckConfig(cfg)
}
