package main

import (
	"errors"
	"testing"

	sh "github.com/lennylabs/podium/internal/testharness/sigstoreharness"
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

// Spec: §6.1.1, §7.2.3, §4.7.11 — a bundle fetch the client version floor
// refuses ends the load with the refusal under warn and under require: the
// tool error carries registry.client_version_unsupported, its message, and
// its details, and no attestation code or warning.
func TestAttestMCP_RefusedBundleFetchIsTheRefusal(t *testing.T) {
	t.Parallel()
	r := newAttestRegistry(t)
	r.refuseBundles.Store(true)
	for _, mode := range []string{"warn", "require"} {
		e := newConsumerEnv(t)
		requirePolicy(t, e, r, mode, sh.DefaultSAN)
		s := attestServer(t, r, e.mustLoad(t), t.TempDir(), "always-revalidate")
		m := envelope(t, s.loadArtifact(map[string]any{"id": "finance/pay"}))
		if m["code"] != "registry.client_version_unsupported" || m["message"] != "Update podium-mcp to 0.8.0." {
			t.Errorf("%s: result = %v, want the refusal", mode, m)
		}
		if d, _ := m["details"].(map[string]any); d["minimum"] != "0.8.0" {
			t.Errorf("%s: details = %v", mode, m["details"])
		}
		if _, warned := m["attestation_warning"]; warned {
			t.Errorf("%s: the refusal became a warning: %v", mode, m)
		}
		content := toolCallResult(m).(map[string]any)["content"].([]map[string]any)
		if content[0]["text"] != "Update podium-mcp to 0.8.0." {
			t.Errorf("%s: content text = %q", mode, content[0]["text"])
		}
	}
}
