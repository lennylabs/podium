package e2e

// End-to-end coverage for the §5.0 resource mirror and the
// MCP server's initialize capability set. The resource mirror exposes
// artifact bodies through MCP's resources/list + resources/read as a
// read-only mirror of load_artifact. User-invoked skills are delivered
// through harness-native materialization (§5.2, §6.7) rather than an MCP
// prompt projection, so initialize advertises no `prompts` capability. Tests
// drive the podium-mcp bridge against a standalone server.

import (
	"strings"
	"testing"
)

// spec: §5.0 — resources/list mirrors the effective view and
// resources/read returns the artifact manifest body.
func TestMCPResources_MirrorListAndRead(t *testing.T) {
	t.Parallel()
	srv := startServer(t, writeRegistry(t, map[string]string{
		"reference/glossary/ARTIFACT.md": agentArtifact("glossary"),
	}))
	env := mcpServerEnv(t, srv.BaseURL)

	listRes := mcpExec(t, env, rpcReq{ID: 1, Method: "resources/list", Params: map[string]any{}})
	listBody := mustJSON(rpcResult(t, listRes.Stdout, 1))
	if !strings.Contains(listBody, "podium://artifact/reference/glossary") {
		t.Errorf("resources/list missing the artifact URI:\n%s", listBody)
	}

	readRes := mcpExec(t, env, rpcReq{ID: 1, Method: "resources/read", Params: map[string]any{"uri": "podium://artifact/reference/glossary"}})
	result := rpcResult(t, readRes.Stdout, 1)
	contents, _ := result["contents"].([]any)
	if len(contents) == 0 {
		t.Fatalf("resources/read returned no contents: %v", result)
	}
	first, _ := contents[0].(map[string]any)
	if text, _ := first["text"].(string); !strings.Contains(text, "type: agent") {
		t.Errorf("resources/read content missing manifest frontmatter: %q", text)
	}
	if mt, _ := first["mimeType"].(string); mt != "text/markdown" {
		t.Errorf("mimeType = %q, want text/markdown", mt)
	}
}

// spec: §5.0, §6.1.1 — a URI that does not carry the podium artifact scheme
// is rejected with a JSON-RPC invalid-params error whose data is the
// registry.invalid_argument envelope.
func TestMCPResources_ReadRejectsBadURI(t *testing.T) {
	t.Parallel()
	srv := startServer(t, writeRegistry(t, map[string]string{
		"reference/glossary/ARTIFACT.md": agentArtifact("glossary"),
	}))
	res := mcpExec(t, mcpServerEnv(t, srv.BaseURL), rpcReq{ID: 1, Method: "resources/read", Params: map[string]any{"uri": "file:///etc/passwd"}})
	env := rpcEnvelope(t, res.Stdout, 1)
	e, _ := env["error"].(map[string]any)
	data, _ := e["data"].(map[string]any)
	if env["result"] != nil || asInt(e["code"]) != -32602 || data["code"] != "registry.invalid_argument" {
		t.Errorf("response = %v, want a -32602 error carrying registry.invalid_argument", env)
	}
}

// Covers: spec §5.2 (User-Invoked Skills), §5.0 — the MCP server projects no
// prompts; user-invoked skills materialize through the harness adapters (§6.7)
// instead. initialize advertises {tools, resources, sessionCorrelation} and no
// `prompts` capability, even when a user-invoked skill is present.
func TestMCPInitialize_AdvertisesNoPromptsCapability(t *testing.T) {
	t.Parallel()

	// A user-invoked skill in the view does not add a prompts capability.
	withCommand := startServer(t, writeRegistry(t, map[string]string{standupFile: standupSkill}))
	res := mcpExec(t, mcpServerEnv(t, withCommand.BaseURL),
		rpcReq{ID: 1, Method: "initialize", Params: map[string]any{"protocolVersion": "2024-11-05"}})
	caps, _ := rpcResult(t, res.Stdout, 1)["capabilities"].(map[string]any)
	if _, ok := caps["prompts"]; ok {
		t.Errorf("initialize advertised a prompts capability (projection was removed): %+v", caps)
	}

	// The advertised set is tools + resources + sessionCorrelation, both with
	// and without a user-invoked skill.
	plain := startServer(t, writeRegistry(t, map[string]string{
		"reference/glossary/ARTIFACT.md": agentArtifact("glossary"),
	}))
	res2 := mcpExec(t, mcpServerEnv(t, plain.BaseURL),
		rpcReq{ID: 1, Method: "initialize", Params: map[string]any{"protocolVersion": "2024-11-05"}})
	caps2, _ := rpcResult(t, res2.Stdout, 1)["capabilities"].(map[string]any)
	if _, ok := caps2["prompts"]; ok {
		t.Errorf("initialize advertised prompts: %+v", caps2)
	}
	for _, want := range []string{"tools", "resources", "sessionCorrelation"} {
		if _, ok := caps2[want]; !ok {
			t.Errorf("initialize missing %q capability: %+v", want, caps2)
		}
	}
}
