package main

import (
	"errors"
	"testing"
)

// Spec: §6.1.1, §7.2.3 — a floor refusal from the registry becomes a tool
// error whose message is rendered and whose content text block is that
// message alone; any other error keeps the serialized envelope.
func TestClientFloorToolError(t *testing.T) {
	t.Parallel()
	err := parseRegistryError(400, []byte(`{"code":"registry.client_version_unsupported","message":"\u001b[2JUpdate podium.","details":{"client":"mcp","version":"0.7.0","minimum":"0.8.0"},"suggested_action":"Update.\u0007"}`))
	var re *registryError
	if !errors.As(err, &re) || re.Message != "[2JUpdate podium." || re.SuggestedAction != "Update." {
		t.Fatalf("parseRegistryError = %#v", err)
	}
	result := toolCallResult(errorResultFrom(err)).(map[string]any)
	if result["isError"] != true {
		t.Error("isError not set")
	}
	content := result["content"].([]map[string]any)
	if content[0]["text"] != "[2JUpdate podium." {
		t.Errorf("content text = %q", content[0]["text"])
	}
	sc := result["structuredContent"].(map[string]any)
	if sc["code"] != "registry.client_version_unsupported" || sc["details"].(map[string]any)["minimum"] != "0.8.0" {
		t.Errorf("structuredContent = %v", sc)
	}

	other := toolCallResult(errorResultFrom(parseRegistryError(404, []byte(`{"code":"registry.not_found","message":"x"}`)))).(map[string]any)
	if text := other["content"].([]map[string]any)[0]["text"].(string); text == "x" || text == "" {
		t.Errorf("another code's content text = %q, want the serialized envelope", text)
	}
	empty := contentText(map[string]any{"code": "registry.client_version_unsupported", "message": ""}, []byte("{}"))
	if empty != "{}" {
		t.Errorf("an empty message replaced the serialized envelope: %q", empty)
	}
}
