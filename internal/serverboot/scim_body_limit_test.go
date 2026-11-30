package serverboot

import (
	"testing"

	"github.com/lennylabs/podium/pkg/scim"
)

// Spec: §6.3.1, §13.12 — PODIUM_SCIM_MAX_BODY_BYTES sets the SCIM receiver's
// body limit. An unset value, and a value that is not a positive integer,
// keep the 1 MiB default, so a typo never removes the bound.
func TestSCIMMaxBodyBytes(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]int64{
		"":        scim.DefaultMaxBodyBytes,
		"4096":    4096,
		" 8192 ":  8192,
		"0":       scim.DefaultMaxBodyBytes,
		"-1":      scim.DefaultMaxBodyBytes,
		"1MiB":    scim.DefaultMaxBodyBytes,
		"1048577": 1048577,
	} {
		if got := scimMaxBodyBytes(raw); got != want {
			t.Errorf("scimMaxBodyBytes(%q) = %d, want %d", raw, got, want)
		}
	}
	if scim.DefaultMaxBodyBytes != 1<<20 {
		t.Errorf("default = %d, want 1 MiB", scim.DefaultMaxBodyBytes)
	}
}

// Spec: §13.12 — the handler the registry mounts carries the limit the
// variable sets.
func TestBuildSCIMHandler_BodyLimit(t *testing.T) {
	t.Parallel()
	h, err := buildSCIMHandler(t.Context(), scim.NewMemory(), "tok", false, "sole", nil, scimMaxBodyBytes("2048"))
	if err != nil || h == nil || h.MaxBodyBytes != 2048 {
		t.Fatalf("handler = %+v, %v; want MaxBodyBytes 2048", h, err)
	}
}
