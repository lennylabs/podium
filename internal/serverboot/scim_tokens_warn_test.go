package serverboot

import (
	"bytes"
	"context"
	"log"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/scim"
	"github.com/lennylabs/podium/pkg/store"
)

// Spec: §6.3.1, §13.12 — a multi-tenant start logs a warning for each
// PODIUM_SCIM_TOKENS organization that names no active tenant at boot, and it
// still starts, because the operator may provision the tenant afterwards.
// The warning names the organization and never the token.
func TestBuildSCIMHandler_WarnsForUnresolvedOrganization(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })

	resolve := func(_ context.Context, org string) (store.Tenant, bool) {
		if org == "acme" {
			return store.Tenant{ID: "tenant-acme", Active: true}, true
		}
		return store.Tenant{}, false
	}
	h, err := buildSCIMHandler(t.Context(), scim.NewMemory(),
		"acme=acme-scim-token-0001,initech=initech-scim-token-01", true, "sole", resolve, 0)
	if err != nil || h == nil {
		t.Fatalf("buildSCIMHandler = %v, %v; want a handler", h, err)
	}
	out := buf.String()
	if !strings.Contains(out, `"initech"`) || !strings.Contains(out, "names no active tenant") {
		t.Errorf("log = %q, want a warning naming initech", out)
	}
	if strings.Contains(out, `"acme"`) || strings.Contains(out, "scim-token") {
		t.Errorf("log = %q, want no warning for acme and no token", out)
	}
}
