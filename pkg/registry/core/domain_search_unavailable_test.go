package core_test

import (
	"context"
	"errors"
	"testing"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
)

// domainOutageStore fails ListDomains, as an unreachable metadata store does.
type domainOutageStore struct{ store.Store }

func (domainOutageStore) ListDomains(context.Context, string) ([]store.DomainRecord, error) {
	return nil, errors.New("simulated db outage")
}

// Spec: §6.10 — search_domains maps a failure to read the DOMAIN.md records
// to registry.unavailable.
func TestSearchDomains_StoreFailureMapsToUnavailable(t *testing.T) {
	t.Parallel()
	reg := core.New(domainOutageStore{Store: store.NewMemory()}, "t",
		[]layer.Layer{{ID: "L", Visibility: layer.Visibility{Public: true}}})
	if _, err := reg.SearchDomains(context.Background(), publicID, core.SearchDomainsOptions{Query: "x"}); !errors.Is(err, core.ErrUnavailable) {
		t.Errorf("SearchDomains = %v, want ErrUnavailable", err)
	}
}
