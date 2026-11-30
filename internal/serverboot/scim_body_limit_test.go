package serverboot

import (
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/scim"
)

// Spec: §6.3.1, §13.12 — PODIUM_SCIM_MAX_BODY_BYTES sets the SCIM receiver's
// body limit. An unset value keeps the 1 MiB default, and a value that is not
// a positive integer is a config.invalid refusal that names the value.
func TestResolveSCIMMaxBody(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]int64{"": scim.DefaultMaxBodyBytes, "4096": 4096, " 8192 ": 8192, "1048577": 1048577} {
		if got := resolveSCIMMaxBody(raw); got.err != nil || got.bytes != want {
			t.Errorf("resolveSCIMMaxBody(%q) = %+v, want %d", raw, got, want)
		}
	}
	for _, raw := range []string{"0", "-1", "1MiB"} {
		got := resolveSCIMMaxBody(raw)
		if got.err == nil || !strings.HasPrefix(got.err.Error(), "config.invalid: PODIUM_SCIM_MAX_BODY_BYTES") || got.display() != raw+" (invalid)" {
			t.Errorf("resolveSCIMMaxBody(%q) = %+v, want a config.invalid refusal", raw, got)
		}
	}
	if got := resolveSCIMMaxBody("2048").display(); got != "2048" {
		t.Errorf("display = %q", got)
	}
}

// Spec: §13.12 — the handler the registry mounts carries the limit.
func TestBuildSCIMHandler_BodyLimit(t *testing.T) {
	t.Parallel()
	h, err := buildSCIMHandler(t.Context(), scim.NewMemory(), "tok", false, "sole", nil, resolveSCIMMaxBody("2048").bytes)
	if err != nil || h == nil || h.MaxBodyBytes != 2048 {
		t.Fatalf("handler = %+v, %v; want MaxBodyBytes 2048", h, err)
	}
}
