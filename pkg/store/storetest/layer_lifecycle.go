package storetest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/store"
)

// layerLiveWritesKeepUnregistered covers the layer writes built from a row
// read earlier: PutLayerConfigKeepingVisibility, PutLayerConfigIf, and
// PutLayerConfigIfTrust, with and without an expected visibility, write
// nothing over a soft-deleted row and return ErrNotFound, so the row stays
// soft-deleted and a restore returns it as the unregister left it. The
// registration write, PutLayerConfig, registers the layer again, and the
// writes built from a row of the earlier registration write nothing over the
// new one, which a different created_at tells apart.
//
// Spec: §7.3.1 (Writes on an unregistered layer), §8.4
func layerLiveWritesKeepUnregistered(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "t")
	row := store.LayerConfig{TenantID: "t", ID: "L", SourceType: "git", Repo: "https://example.invalid/a.git", Ref: "main",
		Order: 10, Groups: []string{"g"}, CreatedAt: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)}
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
	again.Ref, again.Groups, again.CreatedAt = "release", []string{"other"}, row.CreatedAt.Add(time.Hour)
	note("register", s.PutLayerConfig(ctx, again))
	registered, err := s.GetLayerConfig(ctx, "t", "L")
	must(t, err)
	got = append(got, fmt.Sprintf("registered ref=%s deleted=%v", registered.Ref, registered.DeletedAt != nil))
	// The writes built from the earlier registration's row leave the new
	// registration as it is.
	note("keep-earlier", s.PutLayerConfigKeepingVisibility(ctx, stale))
	note("if-earlier", s.PutLayerConfigIf(ctx, stale, registered.VisibilityState()))
	note("if-trust-earlier", s.PutLayerConfigIfTrust(ctx, stale, nil, nil))
	current, err := s.GetLayerConfig(ctx, "t", "L")
	must(t, err)
	got = append(got, fmt.Sprintf("current ref=%s order=%d groups=%v", current.Ref, current.Order, current.Groups))
	want := strings.Join([]string{
		"keep notfound=true live=false",
		"if notfound=true live=false",
		"if-trust notfound=true live=false",
		"if-trust-vis notfound=true live=false",
		"restored ref=main order=10 groups=[g]",
		"register notfound=false live=true",
		"registered ref=release deleted=false",
		"keep-earlier notfound=true live=true",
		"if-earlier notfound=true live=true",
		"if-trust-earlier notfound=true live=true",
		"current ref=release order=10 groups=[other]",
	}, "\n")
	if strings.Join(got, "\n") != want {
		t.Errorf("layer writes over an unregistered layer:\n%s\nwant:\n%s", strings.Join(got, "\n"), want)
	}
}
