package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os/exec"
	"testing"

	"github.com/lennylabs/podium/internal/testharness"
	"github.com/lennylabs/podium/internal/testharness/cmdharness"
	"github.com/lennylabs/podium/internal/testharness/registryharness"
	"github.com/lennylabs/podium/pkg/registry/server"
)

// healthToolResult mirrors the §13.9 health tool payload on the wire.
type healthToolResult struct {
	Registry           string   `json:"registry"`
	Connected          bool     `json:"connected"`
	Mode               string   `json:"mode"`
	Degraded           []string `json:"degraded"`
	CacheSize          int      `json:"cache_size"`
	LastSuccessfulCall string   `json:"last_successful_call"`
}

// runHealthTool drives the real podium-mcp binary through a single
// tools/call health request against the given registry and returns the
// decoded result. The binary exits on stdin EOF, so the call is bounded.
func runHealthTool(t *testing.T, registry string) healthToolResult {
	t.Helper()
	bin := buildMCP(t)
	cmd := exec.Command(bin, cmdharness.MCPSeamArgs(t)...)
	cmd.Dir = cmdharness.IsolatedHome(t)
	cmd.Env = append(cmd.Env, "PODIUM_MATERIALIZE_ROOT=none", "PODIUM_VERIFY_SIGNATURES=never", "PODIUM_REGISTRY="+registry)
	cmd.Stdin = bytes.NewReader(newlineDelimitedRequests([]rpcCall{
		{Method: "tools/call", ID: 1, Params: map[string]any{"name": "health"}},
	}))
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		t.Fatalf("run: %v\n%s", err, stdout.String())
	}
	// The health payload is the meta-tool domain object, carried under
	// structuredContent in the §6.1.1 CallToolResult envelope.
	var resp struct {
		Result struct {
			StructuredContent healthToolResult `json:"structuredContent"`
		} `json:"result"`
	}
	if err := json.NewDecoder(&stdout).Decode(&resp); err != nil {
		t.Fatalf("decode: %v\n%s", err, stdout.String())
	}
	return resp.Result.StructuredContent
}

// Spec: §13.9 — the health tool reports the registry as
// connected and in ready mode when it answers /readyz, and stamps the
// last successful call timestamp.
func TestPodiumMCP_HealthToolReportsReady(t *testing.T) {
	t.Parallel()
	h := registryharness.New(t)
	res := runHealthTool(t, h.URL)
	if res.Mode != "ready" {
		t.Errorf("mode = %q, want ready", res.Mode)
	}
	if !res.Connected {
		t.Errorf("connected = false, want true")
	}
	if res.Registry != h.URL {
		t.Errorf("registry = %q, want %q", res.Registry, h.URL)
	}
	if res.LastSuccessfulCall == "" {
		t.Errorf("last_successful_call empty, want a timestamp after a successful probe")
	}
}

// Spec: §13.9 — the health tool reports mode unreachable and
// connected false when nothing answers at the registry address.
func TestPodiumMCP_HealthToolReportsUnreachable(t *testing.T) {
	t.Parallel()
	res := runHealthTool(t, deadRegistryURL(t))
	if res.Mode != "unreachable" {
		t.Errorf("mode = %q, want unreachable", res.Mode)
	}
	if res.Connected {
		t.Errorf("connected = true, want false (no listener)")
	}
}

// Spec: §13.10 — the MCP health tool surfaces mode public when
// the registry runs in public mode. The real binary probes /healthz (the
// public-mode signal) in addition to /readyz, so a consumer reading the tool
// can detect the unauthenticated deployment without inspecting startup config.
func TestPodiumMCP_HealthToolReportsPublicMode(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	testharness.WriteTree(t, dir,
		testharness.WriteTreeOption{
			Path:    "alice-personal/notes/welcome/ARTIFACT.md",
			Content: "---\ntype: skill\nversion: 1.0.0\nsensitivity: low\n---\n\n<!-- body in SKILL.md -->\n",
		},
		testharness.WriteTreeOption{
			Path:    "alice-personal/notes/welcome/SKILL.md",
			Content: "---\nname: welcome\ndescription: A welcome skill for the workspace.\n---\n\nhi\n",
		},
	)
	srv, err := server.NewFromFilesystem(dir, server.WithPublicMode())
	if err != nil {
		t.Fatalf("server.NewFromFilesystem: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	res := runHealthTool(t, ts.URL)
	if res.Mode != "public" {
		t.Errorf("mode = %q, want public", res.Mode)
	}
	if !res.Connected {
		t.Errorf("connected = false, want true (public registry answered)")
	}
}

// Spec: §13.9 — against a registry whose object-store probe fails, the
// real podium-mcp binary reports mode degraded, connected, with the
// registry's degraded list naming object_store.
func TestPodiumMCP_HealthToolReportsDegraded(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	srv, err := server.NewFromFilesystem(dir, server.WithDegradingReadiness(server.DependencyObjectStore,
		func(context.Context) error { return errors.New("object store unreachable") }))
	if err != nil {
		t.Fatalf("server.NewFromFilesystem: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	res := runHealthTool(t, ts.URL)
	if res.Mode != "degraded" || !res.Connected {
		t.Fatalf("health = (%q, connected %v), want (degraded, true)", res.Mode, res.Connected)
	}
	if len(res.Degraded) != 1 || res.Degraded[0] != "object_store" {
		t.Errorf("degraded = %v, want [object_store]", res.Degraded)
	}
}

// deadRegistryURL returns an http URL whose port has no listener, so a dial is
// refused. 127.0.0.1:1 is a reserved port nothing listens on. An earlier
// approach bound an ephemeral port and closed it, but the OS could reassign
// that port to a parallel test's httptest server before the health probe ran,
// making the "dead" registry answer and the health tool report
// connected=true. This package's offline tests use 127.0.0.1:1 for the same
// reason.
func deadRegistryURL(t *testing.T) string {
	t.Helper()
	return "http://127.0.0.1:1"
}
