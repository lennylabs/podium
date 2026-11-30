package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/layer"
)

// lcHash returns the content hash of the row of id@version, soft-deleted
// rows included.
func lcHash(t *testing.T, f *lcFixture, id, version string) string {
	t.Helper()
	rows, err := f.st.ListManifestsIncludingDeleted(context.Background(), "t")
	if err != nil {
		t.Fatalf("ListManifestsIncludingDeleted: %v", err)
	}
	for _, r := range rows {
		if r.ArtifactID == id && r.Version == version {
			return r.ContentHash
		}
	}
	t.Fatalf("no row of %s@%s", id, version)
	return ""
}

// Spec: §7.3.1 (A version another layer holds, Removed artifacts), §4.6
// (Collisions, Rejection) — an ingest whose version a removed row of a layer
// the caller cannot see holds is answered with the collision rejection a
// served row gets. The response carries no conflict, no old_hash, no removed
// member, and no content hash of the hidden row, with different bytes and
// with the hidden row's own bytes.
func TestIngestConflict_OtherLayerRemovedVersionReadsAsCollision(t *testing.T) {
	payroll := rcArtifact("agent", "1.0.0", "", "tags: [layoffs]\n")
	for name, st := range lcStores(t) {
		t.Run(name, func(t *testing.T) {
			f := lcSetup(t, st)
			f.reingest(t, "fin", lcRoot, map[string]string{"finance/payroll": payroll, "fin/keep": rcArtifact("agent", "1.0.0", "", "")})
			hidden := lcHash(t, f, "finance/payroll", "1.0.0")
			if res, body := f.reingest(t, "fin", lcRoot, map[string]string{"fin/keep": rcArtifact("agent", "1.0.0", "", "")}); len(res.Removed) != 1 {
				t.Fatalf("fin cycle = %s, want finance/payroll removed", body)
			}
			for label, src := range map[string]string{"other bytes": rcArtifact("agent", "1.0.0", "", ""), "same bytes": payroll} {
				res, body := f.reingest(t, "bob-notes", lcBob, map[string]string{"finance/payroll": src})
				want := layer.Collision{ArtifactID: "finance/payroll"}.Reason()
				if len(res.Rejected) != 1 || res.Rejected[0].Code != "ingest.collision" || res.Rejected[0].Reason != want || res.Rejected[0].Details != nil {
					t.Errorf("%s: bob's cycle = %s, want only the collision rejection", label, body)
				}
				for _, leak := range []string{hidden, "old_hash", `"removed":true`, "immutable_violation"} {
					if strings.Contains(body, leak) {
						t.Errorf("%s: bob's response carries %q: %s", label, leak, body)
					}
				}
			}
		})
	}
}

// Spec: §7.3.1 (A version another layer holds, Removed artifacts) — a
// version the ingesting layer itself removed is still a same-version conflict
// that reports the layer's own row: its old_hash and removed: true.
func TestIngestConflict_OwnRemovedVersionKeepsTheConflict(t *testing.T) {
	for name, st := range lcStores(t) {
		t.Run(name, func(t *testing.T) {
			f := lcSetup(t, st)
			f.reingest(t, "bob-notes", lcBob, map[string]string{"bob/plan": rcArtifact("agent", "1.0.0", "", ""), "bob/keep": rcArtifact("agent", "1.0.0", "", "")})
			own := lcHash(t, f, "bob/plan", "1.0.0")
			f.reingest(t, "bob-notes", lcBob, map[string]string{"bob/keep": rcArtifact("agent", "1.0.0", "", "")})

			dir := t.TempDir()
			rcWrite(t, dir, "bob/plan", rcArtifact("agent", "1.0.0", "", "tags: [changed]\n"))
			cfg := f.cfgs["bob-notes"]
			cfg.LocalPath = dir
			if err := st.PutLayerConfig(context.Background(), cfg); err != nil {
				t.Fatalf("PutLayerConfig: %v", err)
			}
			status, body := layerWritePost(t, newLayerWriteEndpoint(t, st, lcBob), "/v1/layers/reingest?id=bob-notes", nil)
			var env struct {
				Code    string `json:"code"`
				Details struct {
					Conflicts []map[string]any `json:"conflicts"`
				} `json:"details"`
			}
			if err := json.Unmarshal(body, &env); err != nil {
				t.Fatalf("decode %s: %v", body, err)
			}
			if status != http.StatusConflict || env.Code != "ingest.immutable_violation" || len(env.Details.Conflicts) != 1 ||
				env.Details.Conflicts[0]["old_hash"] != own || env.Details.Conflicts[0]["removed"] != true {
				t.Errorf("status %d body %s, want 409 ingest.immutable_violation with old_hash %s and removed: true", status, body, own)
			}
		})
	}
}
