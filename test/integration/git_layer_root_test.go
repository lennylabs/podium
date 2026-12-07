package integration

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"
)

// Spec: §4.6, §7.3.1 — a git layer registered with root: shared/, the
// trailing-slash form of the §4.6 config schema example, ingests the
// artifacts under shared/ on a manual reingest. The canonical ID is the
// path below the root, so the artifact at shared/alpha is stored as alpha.
func TestGitLayerRoot_TrailingSlashIngests(t *testing.T) {
	t.Parallel()
	st := openCredentialStore(t)
	ts := newCredentialLayerServer(t, st, &notificationRecorder{})
	repo := gitLayerRepoAt(t, "shared", "shared skill")

	status, body := sendLayerJSON(t, http.MethodPost, ts.URL, "/v1/layers", map[string]any{
		"id": "shared", "source_type": "git", "repo": repo, "ref": "master", "root": "shared/",
	})
	if status != http.StatusCreated {
		t.Fatalf("register status=%d body=%s, want 201", status, body)
	}

	resp, err := http.Post(ts.URL+"/v1/layers/reingest?id=shared", "application/json", nil)
	if err != nil {
		t.Fatalf("reingest: %v", err)
	}
	raw, readErr := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if readErr != nil {
		t.Fatalf("read reingest response: %v", readErr)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil || resp.StatusCode != http.StatusOK || m["accepted"] != float64(1) {
		t.Fatalf("reingest status=%d body=%s, want 200 with accepted=1", resp.StatusCode, raw)
	}

	rows, err := st.ListManifestsInLayers(context.Background(), "t", []string{"shared"}, "")
	if err != nil {
		t.Fatalf("ListManifestsInLayers: %v", err)
	}
	if len(rows) != 1 || rows[0].ArtifactID != "alpha" {
		ids := make([]string, len(rows))
		for i, r := range rows {
			ids[i] = r.ArtifactID
		}
		t.Errorf("layer serves %v, want [alpha]", ids)
	}
}
