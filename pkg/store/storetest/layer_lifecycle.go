package storetest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/store"
)

// layerLiveWritesKeepUnregistered covers the layer writes built from a row
// read earlier: PutLayerConfigKeepingVisibility, PutLayerConfigIf, and
// PutLayerConfigIfTrust, with and without an expected visibility, write
// nothing over a soft-deleted row and return ErrNotFound, so the row stays
// soft-deleted and a restore returns it as the unregister left it. The
// registration write, PutLayerConfig, registers the layer again.
//
// Spec: §7.3.1 (Writes on an unregistered layer), §8.4
func layerLiveWritesKeepUnregistered(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "t")
	row := store.LayerConfig{TenantID: "t", ID: "L", SourceType: "git", Repo: "https://example.invalid/a.git", Ref: "main",
		Order: 10, Groups: []string{"g"}}
	must(t, s.PutLayerConfig(ctx, row))
	held, err := s.GetLayerConfig(ctx, "t", "L")
	must(t, err)
	must(t, s.DeleteLayerConfig(ctx, "t", "L"))

	stale := held
	stale.Ref, stale.Order, stale.Groups = "dev", 20, []string{"wider"}
	state := held.VisibilityState()
	var got []string
	note := func(op string, err error) {
		_, gerr := s.GetLayerConfig(ctx, "t", "L")
		got = append(got, fmt.Sprintf("%s notfound=%v live=%v", op, errors.Is(err, store.ErrNotFound), gerr == nil))
	}
	note("keep", s.PutLayerConfigKeepingVisibility(ctx, stale))
	note("if", s.PutLayerConfigIf(ctx, stale, state))
	note("if-trust", s.PutLayerConfigIfTrust(ctx, stale, nil, nil))
	note("if-trust-vis", s.PutLayerConfigIfTrust(ctx, stale, nil, &state))
	must(t, s.RestoreLayerConfig(ctx, "t", "L"))
	restored, err := s.GetLayerConfig(ctx, "t", "L")
	must(t, err)
	got = append(got, fmt.Sprintf("restored ref=%s order=%d groups=%v", restored.Ref, restored.Order, restored.Groups))

	must(t, s.DeleteLayerConfig(ctx, "t", "L"))
	again := row
	again.Ref = "release"
	note("register", s.PutLayerConfig(ctx, again))
	registered, err := s.GetLayerConfig(ctx, "t", "L")
	must(t, err)
	got = append(got, fmt.Sprintf("registered ref=%s deleted=%v", registered.Ref, registered.DeletedAt != nil))
	want := strings.Join([]string{
		"keep notfound=true live=false",
		"if notfound=true live=false",
		"if-trust notfound=true live=false",
		"if-trust-vis notfound=true live=false",
		"restored ref=main order=10 groups=[g]",
		"register notfound=false live=true",
		"registered ref=release deleted=false",
	}, "\n")
	if strings.Join(got, "\n") != want {
		t.Errorf("layer writes over an unregistered layer:\n%s\nwant:\n%s", strings.Join(got, "\n"), want)
	}
}
