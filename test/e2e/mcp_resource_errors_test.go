package e2e

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// resourceErrorEnv is the podium-mcp environment against registry.
func resourceErrorEnv(t *testing.T, registry string) []string {
	t.Helper()
	return []string{
		"PODIUM_REGISTRY=" + registry,
		"PODIUM_HARNESS=claude-code",
		"PODIUM_MATERIALIZE_ROOT=" + t.TempDir(),
		"PODIUM_CACHE_DIR=" + t.TempDir(),
		"PODIUM_VERIFY_SIGNATURES=never",
	}
}

// resourceRequests initializes podium-mcp and sends resources/list (id 2)
// and resources/read (id 3).
func resourceRequests(t *testing.T, env []string) cliResult {
	t.Helper()
	return mcpExec(t, env,
		rpcReq{ID: 1, Method: "initialize", Params: map[string]any{"protocolVersion": "2024-11-05", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "cursor", "version": "2.0"}}},
		rpcReq{ID: 2, Method: "resources/list", Params: map[string]any{}},
		rpcReq{ID: 3, Method: "resources/read", Params: map[string]any{"uri": "podium://artifact/ts-style"}},
	)
}

// Spec: §6.1.1 (Resource requests), §7.2.3 — through the built podium-mcp,
// a resources/list and a resources/read that the client version floor
// refuses answer with a JSON-RPC error and no result: code -32603, the
// rendered message as message, and the refusal envelope as data.
func TestMCPResourceErrors_ClientVersionRefusal(t *testing.T) {
	t.Parallel()
	srv := floorRegistry(t)
	res := resourceRequests(t, resourceErrorEnv(t, srv.BaseURL))
	cliWantExit(t, res, 0, "podium-mcp resources")
	for _, id := range []int{2, 3} {
		code, message, data := rpcResourceError(t, res.Stdout, id)
		if code != -32603 || message != floorWant() || data["code"] != "registry.client_version_unsupported" || data["message"] != floorWant() {
			t.Errorf("id=%d: error = %d %q %v", id, code, message, data)
		}
		if d, _ := data["details"].(map[string]any); d["client"] != "mcp" || d["minimum"] != floorMinimum {
			t.Errorf("id=%d: details = %v", id, data["details"])
		}
	}
}

// Spec: §6.1.1 (Resource requests), §6.10 — a registry that answers with a
// failure inside it, and a registry that cannot be reached, give each
// resource method a JSON-RPC error carrying registry.unavailable with its
// trace ID, or network.registry_unreachable.
func TestMCPResourceErrors_UnavailableAndUnreachableRegistry(t *testing.T) {
	t.Parallel()
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"code":"registry.unavailable","message":"The registry could not complete the request because of an internal failure.","retryable":true,"trace_id":"4bf92f3577b34da6a3ce929d0e0e4736"}`)
	}))
	t.Cleanup(failing.Close)
	res := resourceRequests(t, resourceErrorEnv(t, failing.URL))
	for _, id := range []int{2, 3} {
		code, message, data := rpcResourceError(t, res.Stdout, id)
		if code != -32603 || message != "The registry could not complete the request because of an internal failure." ||
			data["code"] != "registry.unavailable" || data["trace_id"] != "4bf92f3577b34da6a3ce929d0e0e4736" || data["retryable"] != true {
			t.Errorf("unavailable id=%d: error = %d %q %v", id, code, message, data)
		}
	}

	closed := httptest.NewServer(http.NotFoundHandler())
	url := closed.URL
	closed.Close()
	res = resourceRequests(t, resourceErrorEnv(t, url))
	for _, id := range []int{2, 3} {
		if code, _, data := rpcResourceError(t, res.Stdout, id); code != -32603 || data["code"] != "network.registry_unreachable" {
			t.Errorf("unreachable id=%d: error = %d %v", id, code, data)
		}
	}
}
