package ingest_test

import (
	"context"
	"errors"
	"testing"

	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/store"
)

// takeoverFaultStore fails the takeover of an unchanged version, which carries
// no put, or every dependency-edge write.
type takeoverFaultStore struct {
	store.Store
	failUnchangedTake, failEdges bool
}

var errTakeoverFault = errors.New("store unavailable")

func (s *takeoverFaultStore) TakeArtifact(ctx context.Context, tenantID, artifactID string, put *store.ManifestRecord, pending *store.VectorPending) ([]store.TakenRow, error) {
	if put == nil && s.failUnchangedTake {
		return nil, errTakeoverFault
	}
	return s.Store.TakeArtifact(ctx, tenantID, artifactID, put, pending)
}

func (s *takeoverFaultStore) PutDependency(ctx context.Context, tenantID string, edge store.DependencyEdge, claim string) error {
	if s.failEdges {
		return errTakeoverFault
	}
	return s.Store.PutDependency(ctx, tenantID, edge, claim)
}

// seedBobRow stores a row of ops/x that bob's user-defined layer holds beside
// the admin layer's, as a cycle racing an earlier takeover leaves it.
func seedBobRow(t *testing.T, st store.Store) {
	t.Helper()
	if err := st.PutManifest(context.Background(), store.ManifestRecord{TenantID: "tenant-1", ArtifactID: "ops/x",
		Version: "0.5.0", Layer: "bob-notes", ContentHash: "sha256:bob", Type: "agent"}); err != nil {
		t.Fatalf("PutManifest: %v", err)
	}
}

// Spec: §4.6 (Collisions), §4.7.3 — a store failure in the takeover of an
// unchanged version, or in the edge write that follows a takeover, fails the
// cycle, as every other store failure of ingest does, rather than leaving the
// ID without the edges of the version it serves.
func TestTakeover_StoreFaultsFailTheCycle(t *testing.T) {
	t.Parallel()
	org := map[string]string{
		"ops/y": tkArtifact("1.0.0", "target", ""),
		"ops/x": tkArtifact("1.0.0", "org", "delegates_to: [ops/y]\n"),
	}
	for name, tc := range map[string]struct {
		fault    takeoverFaultStore
		priorOrg bool
	}{
		"takeover of an unchanged version": {fault: takeoverFaultStore{failUnchangedTake: true}, priorOrg: true},
		"edges of an unchanged version":    {fault: takeoverFaultStore{failEdges: true}, priorOrg: true},
		"edges of a stored version":        {fault: takeoverFaultStore{failEdges: true}},
	} {
		t.Run(name, func(t *testing.T) {
			base := tkStore(t)
			if tc.priorOrg {
				tkIngest(t, base, "org", org, nil)
			}
			seedBobRow(t, base)
			fs := tc.fault
			fs.Store = base
			files := tkFiles(org)
			_, err := ingest.Ingest(context.Background(), &fs, ingest.Request{TenantID: "tenant-1", LayerID: "org", Files: files})
			if !errors.Is(err, errTakeoverFault) {
				t.Errorf("err = %v, want the store failure", err)
			}
		})
	}
}

// Spec: §4.6 (Collisions), §4.7 — a vector the takeover cannot delete is
// logged and does not fail the cycle, because the store already holds the
// takeover; the admin version is stored.
func TestTakeover_FailedVectorDeleteIsLogged(t *testing.T) {
	t.Parallel()
	st := tkStore(t)
	seedBobRow(t, st)
	res := tkIngest(t, st, "org", map[string]string{"ops/x": tkArtifact("1.0.0", "org", "")}, func(req *ingest.Request) {
		req.VectorDelete = func(context.Context, string, string, string) error { return errTakeoverFault }
	})
	if res.Accepted != 1 {
		t.Errorf("org cycle = %+v, want ops/x accepted", res)
	}
	if got := tkRows(t, st, "ops/x"); got != "1.0.0 org" {
		t.Errorf("rows of ops/x = %q, want only org's", got)
	}
}
