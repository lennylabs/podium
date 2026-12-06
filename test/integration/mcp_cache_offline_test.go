package integration

import (
	"bytes"
	"encoding/json"
	"os/exec"
	"testing"

	"github.com/lennylabs/podium/internal/testharness"
	"github.com/lennylabs/podium/internal/testharness/cmdharness"
	"github.com/lennylabs/podium/internal/testharness/registryharness"
)

// loadArtifactOver runs one load_artifact call for the artifact "x" through a
// freshly built and spawned MCP bridge process against the given registry URL
// and cache dir, returning the decoded result map.
func loadArtifactOver(t *testing.T, registry, cacheDir string, extraEnv ...string) map[string]any {
	t.Helper()
	return loadArtifactWith(t, buildMCP(t), registry, cacheDir, map[string]any{"id": "x"}, extraEnv...)
}

// loadArtifactWith runs one load_artifact call with args through a spawned
// process of the prebuilt bridge bin against the given registry URL and cache
// dir, returning the decoded result map. Each call is a separate process, so
// in-process state such as the bridge's session ID does not carry over.
func loadArtifactWith(t *testing.T, bin, registry, cacheDir string, args map[string]any, extraEnv ...string) map[string]any {
	t.Helper()
	cmd := exec.Command(bin, cmdharness.MCPSeamArgs(t)...)
	cmd.Dir = cmdharness.IsolatedHome(t)
	cmd.Env = append(cmd.Env,
		"PODIUM_MATERIALIZE_ROOT=none",
		"PODIUM_VERIFY_SIGNATURES=never",
		"PODIUM_REGISTRY="+registry,
		"PODIUM_HARNESS=none",
		"PODIUM_CACHE_DIR="+cacheDir,
	)
	cmd.Env = append(cmd.Env, extraEnv...)
	cmd.Stdin = bytes.NewReader(newlineDelimitedRequests([]rpcCall{
		{Method: "tools/call", ID: 1, Params: map[string]any{
			"name":      "load_artifact",
			"arguments": args,
		}},
	}))
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		t.Fatalf("run mcp: %v\nstdout:\n%s", err, stdout.String())
	}
	// The domain object lives under structuredContent in the §6.1.1
	// CallToolResult envelope; meta-tool fields (id, manifest_body, error)
	// live there.
	var resp struct {
		Result struct {
			StructuredContent map[string]any `json:"structuredContent"`
		} `json:"result"`
	}
	if err := json.NewDecoder(&stdout).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v\nstdout: %s", err, stdout.String())
	}
	return resp.Result.StructuredContent
}

// Spec: §6.5 — a first load populates the content
// cache and the BoltDB resolution index, so a later offline-first load serves
// the artifact from the persisted index without contacting the registry. This
// exercises the (id, "latest") → semver → content_hash chain end to end.
func TestPodiumMCP_OfflineFirstServesFromPersistedIndex(t *testing.T) {
	t.Parallel()

	h := registryharness.New(t,
		testharness.WriteTreeOption{
			Path: "x/ARTIFACT.md",
			Content: "---\ntype: agent\nversion: 1.0.0\n" +
				"description: x\n---\n\nbody-text\n",
		},
	)
	cache := t.TempDir()

	// First load against the live registry populates the caches.
	first := loadArtifactOver(t, h.URL, cache)
	if first["id"] != "x" {
		t.Fatalf("first load id = %v, want x", first["id"])
	}

	// Take the registry down. A second load in offline-first mode must serve
	// from the persisted index + content cache. TTL is disabled so the test
	// never depends on wall-clock timing. The bridge names the same registry
	// URL, because a resolution is scoped to the registry that resolved it.
	h.Close()
	second := loadArtifactOver(t, h.URL, cache,
		"PODIUM_CACHE_MODE=offline-first",
		"PODIUM_CACHE_RESOLUTION_TTL_SECONDS=0",
	)
	if second["id"] != "x" {
		t.Fatalf("offline-first load id = %v (registry down), want x; result=%v", second["id"], second)
	}
	if second["manifest_body"] != "body-text\n" {
		t.Errorf("offline-first manifest_body = %v, want body-text", second["manifest_body"])
	}
}

// Spec: §6.5 — the default always-revalidate mode HEAD-revalidates a
// cached resolution against the live registry. A second load through a fresh
// bridge process reusing the same cache directory exercises the registry HEAD
// route and still returns the artifact.
func TestPodiumMCP_AlwaysRevalidateHeadRoundTrip(t *testing.T) {
	t.Parallel()

	h := registryharness.New(t,
		testharness.WriteTreeOption{
			Path: "x/ARTIFACT.md",
			Content: "---\ntype: agent\nversion: 1.0.0\n" +
				"description: x\n---\n\nbody-text\n",
		},
	)
	cache := t.TempDir()

	if first := loadArtifactOver(t, h.URL, cache); first["id"] != "x" {
		t.Fatalf("first load id = %v, want x", first["id"])
	}
	// Second load: registry up, cache warm → HEAD revalidation path.
	second := loadArtifactOver(t, h.URL, cache)
	if second["id"] != "x" {
		t.Fatalf("revalidated load id = %v, want x; result=%v", second["id"], second)
	}
	if second["manifest_body"] != "body-text\n" {
		t.Errorf("revalidated manifest_body = %v, want body-text", second["manifest_body"])
	}
}

// Spec: §6.5 / §7.4 — offline-only never contacts the registry and reports the
// structured network.offline_cache_miss error for content that was never
// cached (the code lives in the §6.10 network.* namespace; there is no cache.*
// namespace).
func TestPodiumMCP_OfflineOnlyMissReportsOfflineMiss(t *testing.T) {
	t.Parallel()

	res := loadArtifactOver(t, "http://127.0.0.1:1", t.TempDir(),
		"PODIUM_CACHE_MODE=offline-only",
	)
	errText, _ := res["error"].(string)
	if errText == "" || !bytes.Contains([]byte(errText), []byte("network.offline_cache_miss")) {
		t.Errorf("error = %v, want network.offline_cache_miss", res["error"])
	}
}
