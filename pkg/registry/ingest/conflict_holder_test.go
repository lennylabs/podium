package ingest_test

import (
	"context"
	"testing"
	"testing/fstest"

	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/store"
)

// racingStore stores row, a row of another layer, the first time the cycle
// reads the key row names: after the listing (onGet false), or after the
// pre-check's read of the artifact's rows (onGet true), which is a concurrent
// ingest that commits between the pre-check and the commit.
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

func (s *racingStore) ListManifestsInLayers(ctx context.Context, tenantID string, layerIDs []string, artifactID string) ([]store.ManifestRecord, error) {
	rows, err := s.Store.ListManifestsInLayers(ctx, tenantID, layerIDs, artifactID)
	if err == nil && s.onGet && !s.done && artifactID == s.row.ArtifactID {
		s.done = true
		err = s.PutManifest(ctx, s.row)
	}
	return rows, err
}

// Spec: §7.3.1 (A version another layer holds), §13.4 (Key migrations) — a
// row of another layer that a concurrent ingest stores at the cycle's version
// after the cycle listed the rows refuses the commit through the transitional
// unique index, which answers an authored version with a concurrent conflict
// that carries no hash of that row. A registry-assigned version is assigned
// again and stored.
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
			id: "ops/a", ver: "1.0.0", want: "concurrent"},
		"authored, commit": {files: fstest.MapFS{"ops/a/ARTIFACT.md": {Data: []byte(agentArtifact("a"))}},
			id: "ops/a", ver: "1.0.0", onGet: true, want: "concurrent"},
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
			got := "unexpected"
			switch {
			case res.Accepted == 1 && len(res.Ingested) == 1 && len(res.Conflicts) == 0:
				got = res.Ingested[0].Version
			case len(res.Conflicts) == 1 && res.Conflicts[0].Concurrent && res.Conflicts[0].OldHash == "" &&
				!res.Conflicts[0].Removed && len(res.Rejected) == 0:
				got = "concurrent"
			}
			if got != tc.want {
				t.Errorf("result = %+v, want %s", res, tc.want)
			}
		})
	}
}
