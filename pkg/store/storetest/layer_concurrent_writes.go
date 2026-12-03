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

// layerWriteAfterStart covers the sequence of a reorder and an update that
// read a declared layer before a registry start rewrote it: the start writes
// ref release and trust mode require over ref main and trust mode none, and
// the reorder's and the update's writes, built from the earlier read, return
// ErrLayerChanged and write nothing, so the declared source and trust policy
// stay as the start wrote them.
//
// Spec: §7.3.1 (Concurrent writes of a layer, Declared layers)
func layerWriteAfterStart(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "t")
	declared := store.LayerConfig{TenantID: "t", ID: "D", SourceType: "git", Repo: "https://example.invalid/d.git",
		Ref: "main", Order: 10, Public: true, Declared: true, TrustMode: "none"}
	must(t, s.PutLayerConfig(ctx, declared))
	stale, err := s.GetLayerConfig(ctx, "t", "D")
	must(t, err)
	start := declared
	start.Ref, start.TrustMode, start.Revision = "release", "require", stale.Revision
	must(t, s.PutDeclaredLayerConfig(ctx, start))

	_, reorderErr := s.ReorderLayerConfigs(ctx, "t", []store.LayerOrderWrite{{ID: "D", Order: 20, CreatedAt: stale.CreatedAt, Revision: stale.Revision}})
	update := stale
	update.WebhookSecret = "rotated"
	updateErr := s.PutLayerConfigIfTrust(ctx, update, stale.TrustRequirements, nil)
	keepErr := s.PutLayerConfigKeepingVisibility(ctx, update)
	got, err := s.GetLayerConfig(ctx, "t", "D")
	must(t, err)
	line := fmt.Sprintf("reorder=%v update=%v keep=%v ref=%s trust_mode=%s ord=%d secret=%q",
		errors.Is(reorderErr, store.ErrLayerChanged), errors.Is(updateErr, store.ErrLayerChanged), errors.Is(keepErr, store.ErrLayerChanged),
		got.Ref, got.TrustMode, got.Order, got.WebhookSecret)
	sameLines(t, "stale writes after a start", line, `reorder=true update=true keep=true ref=release trust_mode=require ord=10 secret=""`)
}

// layerRegistrationFollowsTheRead covers RegisterLayerConfig: a register
// that read no row applies only while the store holds none, live or
// soft-deleted; a register that read a row applies only while the row carries
// the revision it read, and an unregister and a restore in between leave that
// revision, so the write applies; with unlessLive it refuses a live row.
//
// Spec: §7.3.1 (Concurrent writes of a layer, Writes on an unregistered layer)
func layerRegistrationFollowsTheRead(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "t")
	var got []string
	note := func(op string, live bool, err error) {
		lc, gerr := s.GetLayerConfig(ctx, "t", "L")
		got = append(got, fmt.Sprintf("%s live=%v err=%v stored=%v path=%s", op, live, err, gerr == nil, lc.LocalPath))
	}
	admin := store.LayerConfig{TenantID: "t", ID: "L", SourceType: "local", LocalPath: "/admin"}
	live, err := s.RegisterLayerConfig(ctx, admin, nil, false)
	note("absent", live, err)
	user := store.LayerConfig{TenantID: "t", ID: "L", SourceType: "local", LocalPath: "/user", UserDefined: true, Owner: "bob"}
	live, err = s.RegisterLayerConfig(ctx, user, nil, false)
	note("absent-read-live-row", live, err)
	read, err := s.GetLayerConfig(ctx, "t", "L")
	must(t, err)
	live, err = s.RegisterLayerConfig(ctx, user, &read, true)
	note("unless-live", live, err)
	next := read
	next.LocalPath = "/updated"
	must(t, s.PutLayerConfigKeepingVisibility(ctx, next))
	live, err = s.RegisterLayerConfig(ctx, user, &read, false)
	note("stale-read", live, err)
	read, err = s.GetLayerConfig(ctx, "t", "L")
	must(t, err)
	must(t, s.DeleteLayerConfig(ctx, "t", "L"))
	live, err = s.RegisterLayerConfig(ctx, user, nil, false)
	note("absent-read-deleted-row", live, err)
	must(t, s.RestoreLayerConfig(ctx, "t", "L"))
	again := read
	again.LocalPath = "/after-restore"
	note("keep-after-restore", false, s.PutLayerConfigKeepingVisibility(ctx, again))
	read, err = s.GetLayerConfig(ctx, "t", "L")
	must(t, err)
	must(t, s.DeleteLayerConfig(ctx, "t", "L"))
	live, err = s.RegisterLayerConfig(ctx, user, &read, true)
	note("deleted-read", live, err)
	read, err = s.GetLayerConfig(ctx, "t", "L")
	must(t, err)
	live, err = s.RegisterLayerConfig(ctx, admin, &read, false)
	note("live-read", live, err)
	want := strings.Join([]string{
		"absent live=false err=<nil> stored=true path=/admin",
		"absent-read-live-row live=false err=" + store.ErrLayerChanged.Error() + " stored=true path=/admin",
		"unless-live live=false err=" + store.ErrLayerLive.Error() + " stored=true path=/admin",
		"stale-read live=false err=" + store.ErrLayerChanged.Error() + " stored=true path=/updated",
		"absent-read-deleted-row live=false err=" + store.ErrLayerChanged.Error() + " stored=false path=",
		"keep-after-restore live=false err=<nil> stored=true path=/after-restore",
		"deleted-read live=false err=<nil> stored=true path=/user",
		"live-read live=true err=<nil> stored=true path=/admin",
	}, "\n")
	sameLines(t, "registrations against the read", strings.Join(got, "\n"), want)
}

// layerReorderIsOneWrite covers ReorderLayerConfigs: a guarded write on any
// named layer since the reorder read it makes the reorder write no order at
// all; a layer unregistered, or registered again, since the read is left as
// it is and named back while the other orders are written; an unregister and
// a restore in between leave the read valid; and the write changes the order
// alone.
//
// Spec: §7.3.1 (Concurrent writes of a layer, Writes on an unregistered layer)
func layerReorderIsOneWrite(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "t")
	created := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	for i, id := range []string{"a", "b", "c"} {
		must(t, s.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: id, SourceType: "local", LocalPath: "/" + id,
			Order: (i + 1) * 10, CreatedAt: created}))
	}
	read := func() []store.LayerOrderWrite {
		var out []store.LayerOrderWrite
		for i, id := range []string{"c", "b", "a"} {
			lc, err := s.GetLayerConfig(ctx, "t", id)
			must(t, err)
			out = append(out, store.LayerOrderWrite{ID: id, Order: (i + 1) * 10, CreatedAt: lc.CreatedAt, Revision: lc.Revision})
		}
		return out
	}
	var got []string
	note := func(op string, skipped []string, err error) {
		layers, lerr := s.ListLayerConfigs(ctx, "t")
		must(t, lerr)
		var seq []string
		for _, l := range layers {
			seq = append(seq, fmt.Sprintf("%s:%d:%s", l.ID, l.Order, l.LocalPath))
		}
		got = append(got, fmt.Sprintf("%s skipped=%v err=%v layers=%v", op, skipped, err, seq))
	}
	stale := read()
	b, err := s.GetLayerConfig(ctx, "t", "b")
	must(t, err)
	b.LocalPath = "/b2"
	must(t, s.PutLayerConfigKeepingVisibility(ctx, b))
	skipped, err := s.ReorderLayerConfigs(ctx, "t", stale)
	note("changed", skipped, err)
	stale = read()
	must(t, s.DeleteLayerConfig(ctx, "t", "a"))
	must(t, s.RestoreLayerConfig(ctx, "t", "a"))
	skipped, err = s.ReorderLayerConfigs(ctx, "t", stale)
	note("restored", skipped, err)
	stale = read()
	must(t, s.DeleteLayerConfig(ctx, "t", "c"))
	must(t, s.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "b", SourceType: "local", LocalPath: "/b3", Order: 50,
		CreatedAt: created.Add(time.Hour)}))
	for i := range stale {
		stale[i].Order = 100 - stale[i].Order
	}
	skipped, err = s.ReorderLayerConfigs(ctx, "t", stale)
	note("unregistered", skipped, err)
	want := strings.Join([]string{
		"changed skipped=[] err=" + store.ErrLayerChanged.Error() + " layers=[a:10:/a b:20:/b2 c:30:/c]",
		"restored skipped=[] err=<nil> layers=[c:10:/c b:20:/b2 a:30:/a]",
		"unregistered skipped=[c b] err=<nil> layers=[b:50:/b3 a:70:/a]",
	}, "\n")
	sameLines(t, "reorders", strings.Join(got, "\n"), want)
}

// sameLines reports a difference between the rendered result of a
// conformance case and the result it expects, printing both, so a case
// carries no assertion branch of its own.
func sameLines(t *testing.T, label, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("%s:\n%s\nwant:\n%s", label, got, want)
	}
}
