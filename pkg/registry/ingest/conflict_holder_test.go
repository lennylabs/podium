package ingest_test

import (
	"context"
	"testing"
	"testing/fstest"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/store"
)

// racingStore stores row, a row of another layer, the first time the cycle
// reads the key row names: after the listing for a lookup made by the
// pre-check (onGet false is the listing), or in place of the pre-check's
// answer (onGet true), which is a concurrent ingest that commits between the
// pre-check and the commit.
type racingStore struct {
	store.Store
	row   store.ManifestRecord
	onGet bool
	done  bool
}

func (s *racingStore) ListManifestsIncludingDeleted(ctx context.Context, tenantID string) ([]store.ManifestRecord, error) {
	rows, err := s.Store.ListManifestsIncludingDeleted(ctx, tenantID)
	if err == nil && !s.onGet && !s.done {
		s.done = true
		err = s.PutManifest(ctx, s.row)
	}
	return rows, err
}

func (s *racingStore) GetManifest(ctx context.Context, tenantID, artifactID, version string) (store.ManifestRecord, error) {
	if s.onGet && !s.done && artifactID == s.row.ArtifactID && version == s.row.Version {
		s.done = true
		if err := s.PutManifest(ctx, s.row); err != nil {
			return store.ManifestRecord{}, err
		}
		return store.ManifestRecord{}, store.ErrNotFound
	}
	return s.Store.GetManifest(ctx, tenantID, artifactID, version)
}

// Spec: §7.3.1 (A version another layer holds), §4.6 (Collisions) — a row of
// another layer that a concurrent ingest stores at the cycle's version, found
// by the pre-check or by the commit, answers an authored version with the
// collision rejection, which carries no hash of that row. A registry-assigned
// version is assigned again and stored.
func TestIngest_VersionTakenByAnotherLayerConcurrently(t *testing.T) {
	t.Parallel()
	other := store.ManifestRecord{TenantID: "tenant-1", Layer: "other", Type: "agent", ContentHash: "sha256:other"}
	for name, tc := range map[string]struct {
		files   fstest.MapFS
		id, ver string
		onGet   bool
		want    string
	}{
		"authored, pre-check": {files: fstest.MapFS{"ops/a/ARTIFACT.md": {Data: []byte(agentArtifact("a"))}},
			id: "ops/a", ver: "1.0.0", want: "rejected"},
		"authored, commit": {files: fstest.MapFS{"ops/a/ARTIFACT.md": {Data: []byte(agentArtifact("a"))}},
			id: "ops/a", ver: "1.0.0", onGet: true, want: "rejected"},
		"assigned, pre-check": {files: fstest.MapFS{"ops/s/SKILL.md": {Data: []byte(skillBody("s"))}},
			id: "ops/s", ver: "0.0.0-auto.0", want: "0.0.0-auto.1"},
	} {
		t.Run(name, func(t *testing.T) {
			row := other
			row.ArtifactID, row.Version = tc.id, tc.ver
			st := &racingStore{Store: newStore(t), row: row, onGet: tc.onGet}
			res, err := ingest.Ingest(context.Background(), st, ingest.Request{TenantID: "tenant-1", LayerID: "team", Files: tc.files})
			if err != nil {
				t.Fatalf("Ingest: %v", err)
			}
			if len(res.Conflicts) != 0 {
				t.Fatalf("Conflicts = %+v, want none", res.Conflicts)
			}
			got := "rejected"
			if res.Accepted == 1 && len(res.Ingested) == 1 {
				got = res.Ingested[0].Version
			} else if len(res.Rejected) != 1 || res.Rejected[0].Code != "ingest.collision" ||
				res.Rejected[0].Reason != (layer.Collision{ArtifactID: tc.id}).Reason() {
				got = "unexpected"
			}
			if got != tc.want {
				t.Errorf("result = %+v, want %s", res, tc.want)
			}
		})
	}
}
