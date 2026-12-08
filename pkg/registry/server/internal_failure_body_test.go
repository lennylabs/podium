package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/lint"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/registry/server"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/store/storetest"
	"github.com/lennylabs/podium/pkg/vector"
)

// errDependency stands in for the error an embedding provider, a signing
// provider, or an object store returns. It names an internal host, its
// address, and a bucket, which no response may carry.
var errDependency = errors.New(`embed: Post "http://embed.internal.acme:11434/api/embed": dial tcp 10.20.30.41:11434: connect: connection refused (bucket podium-prod at s3.internal.acme)`)

// dependencyMarkers are the fragments of errDependency no response may carry.
var dependencyMarkers = []string{"embed.internal.acme", "10.20.30.41", "s3.internal.acme", "podium-prod", "connection refused"}

// reingestBody is the part of a reingest response these tests read.
type reingestBody struct {
	Rejected []struct {
		ArtifactID string `json:"artifact_id"`
		Code       string `json:"code"`
		Reason     string `json:"reason"`
	} `json:"rejected"`
	EmbeddingFailures []struct {
		ArtifactID string `json:"artifact_id"`
		Reason     string `json:"reason"`
	} `json:"embedding_failures"`
	TraceID string `json:"trace_id"`
}

// Spec: §6.10 (Internal failures), §7.3.1 — a successful reingest response
// reports an artifact a dependency failed with the fixed reason of the
// failure's kind and the request's trace ID, and the registry log records the
// dependency's error under that trace ID. A reason about the layer's own
// content, here a lint refusal, is returned as it is. Before the fix the
// reasons carried the signing provider's, the object store's, and the
// embedding provider's errors.
func TestInternalFailure_ReingestReasonsHideDependencies(t *testing.T) {
	logs := captureLog(t)
	st := store.NewMemory()
	ctx := context.Background()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	dirs := map[string]string{}
	for _, id := range []string{"sign", "res", "emb", "dom"} {
		dir := t.TempDir()
		writeTree(t, dir, map[string]string{
			id + "/tool/ARTIFACT.md":     "---\ntype: agent\nversion: 1.0.0\ndescription: A tool for the " + id + " case.\n---\n\nBody.\n",
			id + "/tool/scripts/run.txt": "echo " + id + "\n",
		})
		dirs[id] = dir
		if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: id, SourceType: "local", LocalPath: dir, Public: true}); err != nil {
			t.Fatal(err)
		}
	}
	runner := func(ctx context.Context, cfg store.LayerConfig, _ *server.BreakGlass) (*ingest.Result, error) {
		claim, _, _, err := ingest.ClaimLayer(ctx, st, "t", cfg.ID)
		if err != nil {
			return nil, err
		}
		req := ingest.Request{TenantID: "t", LayerID: cfg.ID, Files: os.DirFS(dirs[cfg.ID]), IngestClaim: claim, Linter: &lint.Linter{}}
		switch cfg.ID {
		case "sign":
			req.Signer = func(context.Context, string, string) (string, error) { return "", errDependency }
		case "res":
			req.ResourcePut = func(context.Context, string, []byte, string) error { return errDependency }
		case "emb":
			req.Embedder = func(context.Context, string) ([]float32, error) { return nil, errDependency }
			req.VectorPut = func(context.Context, string, string, string, string, []float32) error { return nil }
		case "dom":
			// A cycle that embeds no DOMAIN.md deletes the stale DOMAIN.md
			// embeddings, and the store fails the listing of them.
			req.DomainVectorDelete = func(context.Context, string, string, string) error { return nil }
			return ingest.Ingest(ctx, domainPendingFailStore{st}, req)
		}
		return ingest.Ingest(ctx, st, req)
	}
	ts := httptest.NewServer(server.NewLayerEndpoint(st, "t", nil).WithReingestRunner(runner).Handler())
	t.Cleanup(ts.Close)

	for id, want := range map[string]string{
		"sign": "the registry could not sign the artifact",
		"res":  "the registry could not store the artifact's bundled resources",
		"emb":  "the registry could not embed the artifact",
		"dom":  "the registry could not delete a stale DOMAIN.md embedding",
	} {
		label := "reingest " + id
		status, raw := call(t, http.MethodPost, ts.URL+"/v1/layers/reingest?id="+id, "", nil)
		if status != http.StatusOK {
			t.Fatalf("%s: status = %d: %s", label, status, raw)
		}
		for _, m := range dependencyMarkers {
			if strings.Contains(string(raw), m) {
				t.Errorf("%s: response carries %q: %s", label, m, raw)
			}
		}
		var body reingestBody
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatal(err)
		}
		var reasons []string
		for _, rj := range body.Rejected {
			reasons = append(reasons, rj.Reason)
		}
		for _, ef := range body.EmbeddingFailures {
			reasons = append(reasons, ef.Reason)
		}
		if len(reasons) != 1 || reasons[0] != want {
			t.Errorf("%s: reasons = %q, want [%q]", label, reasons, want)
		}
		if !traceIDForm.MatchString(body.TraceID) {
			t.Errorf("%s: trace_id = %q, want 32 lowercase hexadecimal characters", label, body.TraceID)
			continue
		}
		if !logLine(logs.String(), "trace_id="+body.TraceID, "10.20.30.41") {
			t.Errorf("%s: no log line carries trace_id=%s and the dependency's error:\n%s", label, body.TraceID, logs.String())
		}
	}

	// A lint refusal describes the layer's own content: its reason is
	// returned as it is, and the response carries no trace ID.
	lintDir := t.TempDir()
	writeTree(t, lintDir, map[string]string{"bad/tool/ARTIFACT.md": "---\ntype: agent\nversion: 1.0.0\n---\n\nNo description.\n"})
	dirs["lint"] = lintDir
	if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "lint", SourceType: "local", LocalPath: lintDir, Public: true}); err != nil {
		t.Fatal(err)
	}
	status, raw := call(t, http.MethodPost, ts.URL+"/v1/layers/reingest?id=lint", "", nil)
	if strings.Contains(string(raw), "trace_id") || strings.Contains(string(raw), "the registry could not") {
		t.Errorf("lint refusal = %d %s, want its own reason and no trace ID", status, raw)
	}
}

// domainPendingFailStore fails the listing of pending DOMAIN.md embedding
// deletions with errDependency.
type domainPendingFailStore struct{ store.Store }

func (domainPendingFailStore) ListDomainEmbeddingsPending(context.Context, string) ([]store.DomainKey, error) {
	return nil, errDependency
}

// logLine reports whether one line of log carries every fragment.
func logLine(log string, fragments ...string) bool {
	for _, line := range strings.Split(log, "\n") {
		all := true
		for _, f := range fragments {
			all = all && strings.Contains(line, f)
		}
		if all {
			return true
		}
	}
	return false
}

// leakingEmbedder is an embedding provider whose every call fails with
// errDependency.
type leakingEmbedder struct{}

func (leakingEmbedder) ID() string      { return "leaking" }
func (leakingEmbedder) Model() string   { return "leaking-model" }
func (leakingEmbedder) Dimensions() int { return 8 }
func (leakingEmbedder) Embed(context.Context, []string) ([][]float32, error) {
	return nil, errDependency
}

// Spec: §6.10 (Internal failures), §4.7 — a re-embed pass reports each
// failure with the fixed reason and the request's trace ID, and the registry
// log records the embedding provider's error under it. Before the fix each
// failed entry carried the provider's error.
func TestInternalFailure_ReembedReasonsHideDependencies(t *testing.T) {
	logs := captureLog(t)
	st := store.NewMemory()
	if err := st.CreateTenant(context.Background(), store.Tenant{ID: "default"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutManifest(context.Background(), storetest.Seal(t, store.ManifestRecord{
		TenantID: "default", ArtifactID: "alpha", Version: "1.0.0",
		Description: "alpha desc", Body: []byte("body alpha"), Layer: "l",
	}, nil, nil)); err != nil {
		t.Fatal(err)
	}
	// A DOMAIN.md record of layer D, so the pass re-embeds a domain row too.
	ctx := context.Background()
	if err := st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "default", ID: "d", SourceType: "local", LocalPath: t.TempDir(), Public: true}); err != nil {
		t.Fatal(err)
	}
	claim, _, _, err := ingest.ClaimLayer(ctx, st, "default", "d")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutDomain(ctx, store.DomainRecord{TenantID: "default", Path: "team", Layer: "d", Raw: []byte("---\ndescription: The team domain.\n---\n")}, claim); err != nil {
		t.Fatal(err)
	}
	reg := core.New(st, "default", nil).WithVectorSearch(vector.NewMemory(8), leakingEmbedder{})
	ts := httptest.NewServer(server.New(reg, server.WithUnauthenticatedReembed()).Handler())
	t.Cleanup(ts.Close)
	status, raw := call(t, http.MethodPost, ts.URL+"/v1/admin/reembed", "", nil)
	if status != http.StatusOK {
		t.Fatalf("reembed = %d %s", status, raw)
	}
	for _, m := range dependencyMarkers {
		if strings.Contains(string(raw), m) {
			t.Errorf("reembed response carries %q: %s", m, raw)
		}
	}
	var body struct {
		Failed []struct {
			ArtifactID string `json:"artifact_id"`
			Reason     string `json:"reason"`
		} `json:"failed"`
		TraceID string `json:"trace_id"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	// The artifact and the DOMAIN.md each carry the text ingest uses for the
	// same failure.
	got := map[string]string{}
	for _, f := range body.Failed {
		got[f.ArtifactID] = f.Reason
	}
	want := map[string]string{"alpha": "the registry could not embed the artifact", "team": "the registry could not embed the DOMAIN.md"}
	if fmt.Sprint(got) != fmt.Sprint(want) || !traceIDForm.MatchString(body.TraceID) {
		t.Fatalf("reembed body = %s, want reasons %v and a trace ID", raw, want)
	}
	if !logLine(logs.String(), "trace_id="+body.TraceID, "10.20.30.41") {
		t.Errorf("no log line carries trace_id=%s and the provider's error:\n%s", body.TraceID, logs.String())
	}
}

// Log injection: an error whose text holds a newline is logged on one line
// with the newline escaped, so it cannot forge a second registry log line.
// The reingest failure reaches internalFailure, and the admin check reaches
// WithAdminAuth's log line.
func TestInternalFailure_LoggedErrorCannotForgeALine(t *testing.T) {
	logs := captureLog(t)
	mem := store.NewMemory()
	if err := mem.CreateTenant(context.Background(), store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := mem.PutLayerConfig(context.Background(), store.LayerConfig{TenantID: "t", ID: "l", SourceType: "git", Repo: "https://git.acme.com/l.git", Public: true}); err != nil {
		t.Fatal(err)
	}
	forged := errors.New("refused\nregistry: GET \"/v1/forged\": registry.unavailable (trace_id=00000000000000000000000000000001): forged")
	reingest := httptest.NewServer(server.NewLayerEndpoint(mem, "t", nil).
		WithReingestRunner(func(context.Context, store.LayerConfig, *server.BreakGlass) (*ingest.Result, error) {
			return nil, forged
		}).Handler())
	t.Cleanup(reingest.Close)
	admin := httptest.NewServer(server.NewLayerEndpoint(mem, "t", nil).
		WithAdminAuth(func(*http.Request) error { return errors.Join(core.ErrUnavailable, forged) }).Handler())
	t.Cleanup(admin.Close)
	if status, raw := call(t, http.MethodPost, reingest.URL+"/v1/layers/reingest?id=l", "", nil); status != http.StatusInternalServerError {
		t.Fatalf("reingest = %d %s, want 500", status, raw)
	}
	if status, raw := call(t, http.MethodPost, admin.URL+"/v1/layers", `{"id":"fresh","source_type":"local","local_path":"/srv/fresh"}`, nil); status != http.StatusForbidden {
		t.Fatalf("register = %d %s, want 403", status, raw)
	}
	escaped := 0
	for _, line := range strings.Split(logs.String(), "\n") {
		if !strings.Contains(line, "forged") {
			continue
		}
		if !strings.Contains(line, `refused\nregistry`) {
			t.Errorf("a logged error forged a line: %q", line)
			continue
		}
		escaped++
	}
	if escaped != 2 {
		t.Errorf("%d log lines carry the escaped error, want 2 (reingest and admin check):\n%s", escaped, logs.String())
	}
}
