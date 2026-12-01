package core_test

import (
	"context"
	"testing"

	"github.com/lennylabs/podium/pkg/layer"
	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/store/storetest"
)

// sharedSession is the session_id every caller in these tests presents. The
// host chooses it, so nothing stops two callers from sending the same value.
const sharedSession = "11111111-2222-4333-8444-555555555555"

var (
	sessionAlice = layer.Identity{Sub: "alice", IsAuthenticated: true}
	sessionBob   = layer.Identity{Sub: "bob", IsAuthenticated: true}
	sessionAnon  = layer.Identity{}
)

// loadLatestIn loads id as caller in ctx's tenant under sharedSession and
// returns the served version.
func loadLatestIn(ctx context.Context, t *testing.T, reg *core.Registry, caller layer.Identity, id string) string {
	t.Helper()
	got, err := reg.LoadArtifact(ctx, caller, id, core.LoadArtifactOptions{SessionID: sharedSession})
	if err != nil {
		t.Fatalf("LoadArtifact(%s as %q): %v", id, caller.Sub, err)
	}
	return got.Version
}

// Spec: §4.7.6 — a session belongs to one tenant. Tenant acme pins x@1.0.0
// under a session_id; tenant globex, whose latest x is 2.0.0 and which also
// stores an x@1.0.0, presents the same session_id and the same caller subject
// and is served its own latest. Before the fix the pin was keyed by
// (session, id) alone, so globex was served 1.0.0, which told it the version
// acme's session resolved.
func TestLoadArtifact_SessionPinIsPerTenant(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := store.NewMemory()
	for _, tenant := range []string{"acme", "globex"} {
		if err := st.CreateTenant(ctx, store.Tenant{ID: tenant, Name: tenant}); err != nil {
			t.Fatalf("CreateTenant: %v", err)
		}
		if err := st.PutLayerConfig(ctx, store.LayerConfig{
			TenantID: tenant, ID: "L", SourceType: "local", Order: 1, Public: true,
		}); err != nil {
			t.Fatalf("PutLayerConfig: %v", err)
		}
	}
	put := func(tenant, ver string, offset int) {
		t.Helper()
		if err := st.PutManifest(ctx, storetest.Seal(t, store.ManifestRecord{
			TenantID: tenant, ArtifactID: "x", Version: ver,
			ContentHash: "sha256:" + tenant + ver, Type: "agent", Layer: "L",
			IngestedAt: revAt(offset),
		}, nil, nil)); err != nil {
			t.Fatalf("PutManifest %s x@%s: %v", tenant, ver, err)
		}
	}
	put("acme", "1.0.0", 1)
	put("globex", "1.0.0", 1)
	put("globex", "2.0.0", 2)
	reg, err := core.New(st, "unrouted", nil).WithLayerRows(ctx, "acme")
	if err != nil {
		t.Fatalf("WithLayerRows: %v", err)
	}
	acme := core.ContextWithTenant(ctx, "acme")
	globex := core.ContextWithTenant(ctx, "globex")

	if got := loadLatestIn(acme, t, reg, sessionAlice, "x"); got != "1.0.0" {
		t.Fatalf("acme first load = %s, want 1.0.0", got)
	}
	if got := loadLatestIn(globex, t, reg, sessionAlice, "x"); got != "2.0.0" {
		t.Errorf("globex load under acme's session_id = %s, want its own latest 2.0.0", got)
	}
	// Each tenant keeps its own pin: a newer acme version does not move acme's
	// session, and globex's session stays on what globex resolved.
	put("acme", "3.0.0", 3)
	put("globex", "4.0.0", 4)
	if got := loadLatestIn(acme, t, reg, sessionAlice, "x"); got != "1.0.0" {
		t.Errorf("acme pinned load = %s, want 1.0.0", got)
	}
	if got := loadLatestIn(globex, t, reg, sessionAlice, "x"); got != "2.0.0" {
		t.Errorf("globex pinned load = %s, want 2.0.0", got)
	}
}

// Spec: §4.7.6 — a session belongs to one caller. alice pins x@1.0.0; after
// 2.0.0 lands, bob presents the same session_id in the same tenant and is
// served the current latest, and alice's session stays pinned.
func TestLoadArtifact_SessionPinIsPerCaller(t *testing.T) {
	t.Parallel()
	reg, st := newRegistryWithStore(t)
	ctx := context.Background()
	putAt(t, st, "x", "1.0.0", 1, false)
	if got := loadLatestIn(ctx, t, reg, sessionAlice, "x"); got != "1.0.0" {
		t.Fatalf("alice first load = %s, want 1.0.0", got)
	}
	putAt(t, st, "x", "2.0.0", 2, false)
	if got := loadLatestIn(ctx, t, reg, sessionBob, "x"); got != "2.0.0" {
		t.Errorf("bob load under alice's session_id = %s, want the current latest 2.0.0", got)
	}
	putAt(t, st, "x", "3.0.0", 3, false)
	if got := loadLatestIn(ctx, t, reg, sessionAlice, "x"); got != "1.0.0" {
		t.Errorf("alice pinned load = %s, want 1.0.0", got)
	}
	if got := loadLatestIn(ctx, t, reg, sessionBob, "x"); got != "2.0.0" {
		t.Errorf("bob pinned load = %s, want 2.0.0", got)
	}
}

// Spec: §4.7.6 — an anonymous caller and an authenticated caller that present
// the same session_id hold separate sessions, in both orders. The anonymous
// caller is one caller whatever form its identity takes, so a public-mode
// identity reuses an unauthenticated caller's pin.
func TestLoadArtifact_SessionPinSeparatesAnonymousAndAuthenticated(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("anonymous first", func(t *testing.T) {
		t.Parallel()
		reg, st := newRegistryWithStore(t)
		putAt(t, st, "x", "1.0.0", 1, false)
		if got := loadLatestIn(ctx, t, reg, sessionAnon, "x"); got != "1.0.0" {
			t.Fatalf("anonymous first load = %s, want 1.0.0", got)
		}
		putAt(t, st, "x", "2.0.0", 2, false)
		if got := loadLatestIn(ctx, t, reg, sessionAlice, "x"); got != "2.0.0" {
			t.Errorf("alice load under the anonymous session_id = %s, want 2.0.0", got)
		}
		if got := loadLatestIn(ctx, t, reg, publicID, "x"); got != "1.0.0" {
			t.Errorf("public-mode load = %s, want the anonymous pin 1.0.0", got)
		}
	})
	t.Run("authenticated first", func(t *testing.T) {
		t.Parallel()
		reg, st := newRegistryWithStore(t)
		putAt(t, st, "x", "1.0.0", 1, false)
		if got := loadLatestIn(ctx, t, reg, sessionAlice, "x"); got != "1.0.0" {
			t.Fatalf("alice first load = %s, want 1.0.0", got)
		}
		putAt(t, st, "x", "2.0.0", 2, false)
		if got := loadLatestIn(ctx, t, reg, sessionAnon, "x"); got != "2.0.0" {
			t.Errorf("anonymous load under alice's session_id = %s, want 2.0.0", got)
		}
	})
}

// Spec: §4.7.6 — a pinned version is served only while the caller's view holds
// it. alice pins x@2.0.0 from a layer her groups claim reaches; with a token
// that no longer carries the group, the same session resolves latest afresh
// from what she can still see and records that answer as the pin.
func TestLoadArtifact_SessionPinRecheckedAgainstCurrentView(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}
	reg := core.New(st, "t", []layer.Layer{
		{ID: "L", Visibility: layer.Visibility{Public: true}, Precedence: 1},
		{ID: "eng", Visibility: layer.Visibility{Groups: []string{"eng"}}, Precedence: 2},
	})
	for _, m := range []store.ManifestRecord{
		{TenantID: "t", ArtifactID: "x", Version: "1.0.0", ContentHash: "sha256:a", Type: "agent", Layer: "L", IngestedAt: revAt(1)},
		{TenantID: "t", ArtifactID: "x", Version: "2.0.0", ContentHash: "sha256:b", Type: "agent", Layer: "eng", IngestedAt: revAt(2)},
	} {
		if err := st.PutManifest(ctx, storetest.Seal(t, m, nil, nil)); err != nil {
			t.Fatalf("PutManifest: %v", err)
		}
	}
	inEng := layer.Identity{Sub: "alice", Groups: []string{"eng"}, IsAuthenticated: true}
	if got := loadLatestIn(ctx, t, reg, inEng, "x"); got != "2.0.0" {
		t.Fatalf("alice in eng first load = %s, want 2.0.0", got)
	}
	if got := loadLatestIn(ctx, t, reg, sessionAlice, "x"); got != "1.0.0" {
		t.Errorf("alice outside eng = %s, want 1.0.0 (2.0.0 left her view)", got)
	}
	// The fresh answer is the session's pin from now on.
	if got := loadLatestIn(ctx, t, reg, inEng, "x"); got != "1.0.0" {
		t.Errorf("alice back in eng = %s, want the re-recorded pin 1.0.0", got)
	}
}
