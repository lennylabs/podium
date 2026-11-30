package serverboot

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/store"
)

// legacyFault fails one step of the legacy edge rebuild.
type legacyFault struct {
	store.Store
	step string
}

var errLegacyFault = errors.New("connection refused")

func (s legacyFault) ListTenants(ctx context.Context) ([]store.Tenant, error) {
	if s.step == "tenants" {
		return nil, errLegacyFault
	}
	return s.Store.ListTenants(ctx)
}

func (s legacyFault) HasLegacyEdges(ctx context.Context, tenantID string) (bool, error) {
	if s.step == "has" {
		return false, errLegacyFault
	}
	return s.Store.HasLegacyEdges(ctx, tenantID)
}

func (s legacyFault) ListManifestsIncludingDeleted(ctx context.Context, tenantID string) ([]store.ManifestRecord, error) {
	if s.step == "list" {
		return nil, errLegacyFault
	}
	return s.Store.ListManifestsIncludingDeleted(ctx, tenantID)
}

// TestRebuildLegacyEdges_Failures pins that a rebuild step the store fails
// is reported with its tenant, while the rows of the store stay as they were
// and the rest of the pass still runs.
//
// Spec: §8.4
func TestRebuildLegacyEdges_Failures(t *testing.T) {
	ctx := context.Background()
	var got []string
	for _, step := range []string{"tenants", "has", "list"} {
		st := newMemoryStoreWithTenant(t)
		if err := st.PutDependency(ctx, "default", store.DependencyEdge{From: "gone/a", To: "x/y", Kind: "delegates_to"}, ""); err != nil {
			t.Fatal(err)
		}
		err := tombstoneUnservedRows(ctx, legacyFault{Store: st, step: step}, time.Now(), func(string, ...any) {})
		has, _ := st.HasLegacyEdges(ctx, "default")
		got = append(got, fmt.Sprintf("%s err=%v kept=%v", step, err != nil && errors.Is(err, errLegacyFault) && strings.Contains(err.Error(), "unserved dependencies"), has))
	}
	if s := strings.Join(got, " "); s != "tenants err=true kept=true has err=true kept=true list err=true kept=true" {
		t.Errorf("rebuild failures: %s", s)
	}
}
