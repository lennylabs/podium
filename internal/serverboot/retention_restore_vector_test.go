package serverboot

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
)

// restoreBeforeFirstDelete runs restore once, just before the sweep's first
// vector deletion: an ingest that stores a selected row again, and writes its
// vector, after the sweep selected the row and before it deleted the row's
// vector.
type restoreBeforeFirstDelete struct {
	*vector.Memory
	restore func()
}

func (v *restoreBeforeFirstDelete) Delete(ctx context.Context, tenant, layerID, id, version string) error {
	if f := v.restore; f != nil {
		v.restore = nil
		f()
	}
	return v.Memory.Delete(ctx, tenant, layerID, id, version)
}

// restoreMidSweepFixture holds a version and a DOMAIN.md record of layer
// "live", both removed 40 days ago with their vectors kept, and a vector
// backend that stores both again, with their vectors, just before the sweep's
// first deletion.
type restoreMidSweepFixture struct {
	st  store.Store
	vec *restoreBeforeFirstDelete
}

func newRestoreMidSweepFixture(t *testing.T) restoreMidSweepFixture {
	t.Helper()
	ctx := context.Background()
	st := store.NewMemory()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(st.CreateTenant(ctx, store.Tenant{ID: "t"}))
	must(st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "live", SourceType: "local", LocalPath: "/x"}))
	rec := store.ManifestRecord{TenantID: "t", ArtifactID: "live/a", Version: "1.0.0", ContentHash: "sha256:a",
		Type: "agent", Description: "d", Layer: "live"}
	dom := store.DomainRecord{TenantID: "t", Layer: "live", Path: "hr", Raw: []byte("---\ndescription: d\n---\n")}
	must(st.PutManifest(ctx, rec))
	must(st.PutDomain(ctx, dom, ""))
	removedAt := time.Now().UTC().Add(-40 * 24 * time.Hour)
	must(st.SoftDeleteArtifacts(ctx, "t", "live", []string{"live/a"}, removedAt, ""))
	must(st.SoftDeleteDomains(ctx, "t", "live", []string{"hr"}, removedAt, ""))
	unit := make([]float32, 8)
	unit[0] = 1
	vec := &restoreBeforeFirstDelete{Memory: vector.NewMemory(8)}
	writeVectors := func() {
		must(vec.Put(ctx, "t", "live", "live/a", "1.0.0", unit))
		must(vec.Put(ctx, "t", "live", "hr", core.DomainVectorVersion("live"), unit))
	}
	writeVectors()
	vec.restore = func() {
		must(st.PutManifest(ctx, rec))
		must(st.PutDomain(ctx, dom, ""))
		writeVectors()
	}
	return restoreMidSweepFixture{st: st, vec: vec}
}

// vectorKeys lists the id@version of every vector of layer "live".
func (f restoreMidSweepFixture) vectorKeys(t *testing.T) map[string]bool {
	t.Helper()
	unit := make([]float32, 8)
	unit[0] = 1
	got, err := f.vec.Query(context.Background(), "t", unit, 10, vector.Layers("live"))
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]bool{}
	for _, m := range got {
		keys[m.ArtifactID+"@"+m.Version] = true
	}
	return keys
}

// Spec: §8.4 — a version and a DOMAIN.md record that an ingest stores again,
// with their vectors, between the sweep's selection and its vector deletion
// keep their rows, and the sweep writes their vectors again after the purge,
// so neither is served without one.
func TestStoreRetention_RewritesVectorsOfRowsStoredAgainMidSweep(t *testing.T) {
	f := newRestoreMidSweepFixture(t)
	reg := core.New(f.st, "t", nil).WithVectorSearch(f.vec, fakeEmbedder{dim: 8})
	r := storeRetention{st: f.st, vec: f.vec, rewrite: reg, layerWindow: 30 * 24 * time.Hour}
	r.runOnce(context.Background())

	if _, err := f.st.GetManifest(context.Background(), "t", "live/a", "1.0.0"); err != nil {
		t.Fatalf("control: the version stored again is not served: %v", err)
	}
	keys := f.vectorKeys(t)
	if !keys["live/a@1.0.0"] {
		t.Errorf("live/a@1.0.0 is served again but has no vector after the sweep; vectors = %v", keys)
	}
	if !keys["hr@"+core.DomainVectorVersion("live")] {
		t.Errorf("the DOMAIN.md record of hr is served again but has no embedding after the sweep; vectors = %v", keys)
	}
}

// Spec: §8.4 — when the sweep cannot write the vector of a version stored
// again mid-sweep, the version stays served without one and the sweep logs it
// with the re-embed that writes it, credentials removed.
func TestStoreRetention_LogsAVectorItCannotWriteAgain(t *testing.T) {
	f := newRestoreMidSweepFixture(t)
	embedErr := errors.New("embedder down at https://alice:s3cr3t@embed.acme.com")
	reg := core.New(f.st, "t", nil).WithVectorSearch(f.vec, fakeEmbedder{dim: 8, err: embedErr})
	r := storeRetention{st: f.st, vec: f.vec, rewrite: reg, layerWindow: 30 * 24 * time.Hour}
	logs := captureLog(t)
	r.runOnce(context.Background())

	if _, err := f.st.GetManifest(context.Background(), "t", "live/a", "1.0.0"); err != nil {
		t.Fatalf("the version stored again is not served: %v", err)
	}
	out := logs.String()
	if !strings.Contains(out, "write the vector of live/a@1.0.0 in tenant t again") || !strings.Contains(out, "podium admin reembed") {
		t.Errorf("the sweep did not log the vector it could not write:\n%s", out)
	}
	if strings.Contains(out, "s3cr3t") {
		t.Errorf("the log line carries a credential:\n%s", out)
	}
}
