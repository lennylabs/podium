package storetest

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/store"
)

// domainRecordsAnEarlierReleaseLeft covers the DOMAIN.md records an earlier
// release kept live behind an unregister: a registration over the
// unregistered layer hides them, and the one-time pass hides a record of an
// unregistered layer with that layer's unregister time and one of an absent
// layer with its own time, and leaves a record that names no layer served.
//
// Spec: §8.4
func domainRecordsAnEarlierReleaseLeft(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "t")
	dom := func(layerID, path string) store.DomainRecord {
		return store.DomainRecord{TenantID: "t", Layer: layerID, Path: path, Raw: []byte(layerID + "/" + path)}
	}
	list := func() string {
		recs, err := s.ListDomains(ctx, "t")
		must(t, err)
		var parts []string
		for _, r := range recs {
			parts = append(parts, r.Layer+":"+r.Path)
		}
		return strings.Join(parts, ",")
	}
	var got []string
	// A record put without a claim after the unregister, as 0.7.0 left
	// every record of an unregistered layer live.
	for _, id := range []string{"old", "gone"} {
		must(t, s.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: id, SourceType: "local", LocalPath: "/" + id}))
		must(t, s.DeleteLayerConfig(ctx, "t", id))
		must(t, s.PutDomain(ctx, dom(id, id), ""))
	}
	must(t, s.PutDomain(ctx, dom("absent", "absent"), ""))
	must(t, s.PutDomain(ctx, dom("", "nolayer"), ""))
	got = append(got, "before="+list())
	must(t, s.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "old", SourceType: "local", LocalPath: "/old2"}))
	got = append(got, "after-registration="+list())
	n, err := s.TombstoneUnservedRows(ctx, store.UnservedDomainRows, time.Now())
	must(t, err)
	got = append(got, fmt.Sprintf("pass=%+v after=%s", n, list()))
	must(t, s.RestoreLayerConfig(ctx, "t", "gone"))
	got = append(got, "restored="+list())
	want := strings.Join([]string{
		"before=absent:absent,:nolayer",
		"after-registration=absent:absent,:nolayer",
		"pass={OnUnregisteredLayer:1 WithoutLayer:1 LegacyLayered:0 LegacyDeleted:0} after=:nolayer",
		"restored=gone:gone,:nolayer",
	}, "\n")
	if strings.Join(got, "\n") != want {
		t.Errorf("DOMAIN.md records an earlier release left:\n%s\nwant:\n%s", strings.Join(got, "\n"), want)
	}
}

// domainRecordLifecycle covers the DOMAIN.md record lifecycle: a claimed put,
// the removal of a record whose file left the source, an unregister that
// hides every record of the layer, a restore that serves again the records
// the unregister hid and leaves the removed one hidden, and the purge. Two
// layers whose IDs and paths join to the same string keep separate records.
//
// Spec: §7.3.1 (Removed artifacts), §8.4, §4.5
func domainRecordLifecycle(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "t")
	for _, id := range []string{"L", "notes", "notes/x"} {
		must(t, s.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: id, SourceType: "local", LocalPath: "/x"}))
	}
	_, _, err := s.ClaimLayerIngest(ctx, "t", "L", "c1")
	must(t, err)
	dom := func(layerID, path, raw string) store.DomainRecord {
		return store.DomainRecord{TenantID: "t", Layer: layerID, Path: path, Raw: []byte(raw)}
	}
	var got []string
	list := func(step string) {
		recs, err := s.ListDomains(ctx, "t")
		must(t, err)
		var parts []string
		for _, r := range recs {
			parts = append(parts, r.Layer+":"+r.Path+"="+string(r.Raw))
		}
		got = append(got, step+" "+strings.Join(parts, ","))
	}
	must(t, s.PutDomain(ctx, dom("L", "a", "A"), "c1"))
	must(t, s.PutDomain(ctx, dom("L", "b", "B"), "c1"))
	err = s.PutDomain(ctx, dom("L", "c", "C"), "c0")
	got = append(got, fmt.Sprintf("other-claim superseded=%v", errors.Is(err, store.ErrIngestSuperseded)))
	must(t, s.PutDomain(ctx, dom("notes/x", "y", "first"), ""))
	must(t, s.PutDomain(ctx, dom("notes", "x/y", "second"), ""))
	list("put")
	err = s.SoftDeleteDomains(ctx, "t", "L", []string{"b"}, time.Now(), "c0")
	got = append(got, fmt.Sprintf("remove-other-claim superseded=%v", errors.Is(err, store.ErrIngestSuperseded)))
	must(t, s.SoftDeleteDomains(ctx, "t", "L", []string{"b"}, time.Now().Add(-time.Minute), "c1"))
	list("removed")
	must(t, s.DeleteLayerConfig(ctx, "t", "L"))
	list("unregistered")
	must(t, s.RestoreLayerConfig(ctx, "t", "L"))
	list("restored")
	_, _, err = s.ClaimLayerIngest(ctx, "t", "L", "c2")
	must(t, err)
	must(t, s.PutDomain(ctx, dom("L", "b", "B2"), "c2"))
	list("returned")
	must(t, s.SoftDeleteDomains(ctx, "t", "L", []string{"b"}, time.Now().Add(-2*time.Hour), "c2"))
	must(t, s.DeleteLayerConfig(ctx, "t", "notes"))
	_, err = s.PurgeExpiredLayerDeletions(ctx, time.Now().Add(-time.Hour))
	must(t, err)
	must(t, s.RestoreLayerConfig(ctx, "t", "notes"))
	list("purged-own-clock")
	must(t, s.DeleteLayerConfig(ctx, "t", "L"))
	_, err = s.PurgeExpiredLayerDeletions(ctx, time.Now().Add(time.Hour))
	must(t, err)
	must(t, s.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "L", SourceType: "local", LocalPath: "/y"}))
	list("purged-layer")
	want := strings.Join([]string{
		"other-claim superseded=true",
		"put L:a=A,L:b=B,notes:x/y=second,notes/x:y=first",
		"remove-other-claim superseded=true",
		"removed L:a=A,notes:x/y=second,notes/x:y=first",
		"unregistered notes:x/y=second,notes/x:y=first",
		"restored L:a=A,notes:x/y=second,notes/x:y=first",
		"returned L:a=A,L:b=B2,notes:x/y=second,notes/x:y=first",
		"purged-own-clock L:a=A,notes:x/y=second,notes/x:y=first",
		"purged-layer notes:x/y=second,notes/x:y=first",
	}, "\n")
	if strings.Join(got, "\n") != want {
		t.Errorf("DOMAIN.md record lifecycle:\n%s\nwant:\n%s", strings.Join(got, "\n"), want)
	}
}

// registrationTombstonesEarlierRows covers the second line of defence against
// rows an earlier registration left served: a registration over an
// unregistered layer tombstones the rows still live under the ID with that
// layer's unregister time, a registration of an ID the store does not hold
// tombstones them with the registration's time, and a registration over a
// live layer leaves its rows served. The one-time pass tombstones the same
// rows an earlier release left, and edges follow their layer.
//
// Spec: §8.4
func registrationTombstonesEarlierRows(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "t")
	rec := func(layerID, id string) store.ManifestRecord {
		r := manifestRec("t", id, "1.0.0", "h-"+id)
		r.Layer = layerID
		return r
	}
	served := func() string {
		rows, err := s.ListManifests(ctx, "t")
		must(t, err)
		var ids []string
		for _, r := range rows {
			ids = append(ids, r.ArtifactID)
		}
		return strings.Join(ids, ",")
	}
	var got []string
	// "old": unregistered, then a put that named no claim left a row live, as
	// an earlier release's racing cycle did.
	must(t, s.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "old", SourceType: "local", LocalPath: "/o"}))
	must(t, s.DeleteLayerConfig(ctx, "t", "old"))
	mustPut(t, s, rec("old", "old/a"))
	// "orphan": a row whose layer the store does not hold.
	mustPut(t, s, rec("orphan", "orphan/a"))
	// "live": a live layer's row.
	must(t, s.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "live", SourceType: "local", LocalPath: "/l"}))
	mustPut(t, s, rec("live", "live/a"))
	got = append(got, "before="+served())
	must(t, s.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "old", SourceType: "local", LocalPath: "/o2"}))
	must(t, s.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "orphan", SourceType: "local", LocalPath: "/p"}))
	must(t, s.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "live", SourceType: "local", LocalPath: "/l2"}))
	got = append(got, "after-registration="+served())

	// The pass over rows an earlier release left: a row live on an
	// unregistered layer and a row of an absent layer.
	must(t, s.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "gone", SourceType: "local", LocalPath: "/g"}))
	must(t, s.DeleteLayerConfig(ctx, "t", "gone"))
	mustPut(t, s, rec("gone", "gone/a"))
	mustPut(t, s, rec("absent", "absent/a"))
	// A row that names no layer, as a release before layers stored, stays.
	mustPut(t, s, rec("", "nolayer/a"))
	n, err := s.TombstoneUnservedRows(ctx, store.UnservedManifestRows, time.Now())
	must(t, err)
	must(t, s.RestoreLayerConfig(ctx, "t", "gone"))
	got = append(got, fmt.Sprintf("pass=%+v after-restore=%s", n, served()))

	// Edges: claimed, tombstoned by an unregister, served again by a
	// restore, and deleted by the purge. A legacy edge names no layer.
	_, _, err = s.ClaimLayerIngest(ctx, "t", "live", "c1")
	must(t, err)
	edge := func(from, layerID string) store.DependencyEdge {
		return store.DependencyEdge{From: from, To: "target", Kind: "delegates_to", Layer: layerID}
	}
	must(t, s.PutDependency(ctx, "t", edge("live/a", "live"), "c1"))
	err = s.PutDependency(ctx, "t", edge("live/b", "live"), "c0")
	got = append(got, fmt.Sprintf("edge-other-claim superseded=%v", errors.Is(err, store.ErrIngestSuperseded)))
	must(t, s.PutDependency(ctx, "t", edge("legacy/a", ""), ""))
	edges := func(step string) {
		deps, err := s.DependentsOf(ctx, "t", "target")
		must(t, err)
		deg, err := s.DependencyInDegree(ctx, "t")
		must(t, err)
		var from []string
		for _, e := range deps {
			from = append(from, e.From+"@"+e.Layer)
		}
		sort.Strings(from)
		got = append(got, fmt.Sprintf("%s edges=%s in-degree=%d", step, strings.Join(from, ","), deg["target"]))
	}
	edges("claimed")
	must(t, s.DeleteLayerConfig(ctx, "t", "live"))
	edges("unregistered")
	err = s.PutDependency(ctx, "t", edge("live/c", "live"), "c1")
	got = append(got, fmt.Sprintf("edge-after-unregister superseded=%v", errors.Is(err, store.ErrIngestSuperseded)))
	must(t, s.RestoreLayerConfig(ctx, "t", "live"))
	edges("restored")
	must(t, s.DeleteLayerConfig(ctx, "t", "live"))
	_, err = s.PurgeExpiredLayerDeletions(ctx, time.Now().Add(time.Hour))
	must(t, err)
	must(t, s.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "live", SourceType: "local", LocalPath: "/l3"}))
	edges("purged")
	want := strings.Join([]string{
		"before=live/a,orphan/a",
		"after-registration=live/a",
		"pass={OnUnregisteredLayer:1 WithoutLayer:1 LegacyLayered:0 LegacyDeleted:0} after-restore=gone/a,live/a,nolayer/a",
		"edge-other-claim superseded=true",
		"claimed edges=legacy/a@,live/a@live in-degree=2",
		"unregistered edges=legacy/a@ in-degree=1",
		"edge-after-unregister superseded=true",
		"restored edges=legacy/a@,live/a@live in-degree=2",
		"purged edges=legacy/a@ in-degree=1",
	}, "\n")
	if strings.Join(got, "\n") != want {
		t.Errorf("rows an earlier registration left:\n%s\nwant:\n%s", strings.Join(got, "\n"), want)
	}
}

// manifestPutsFollowTheClaim covers the claimed manifest put an ingest cycle
// makes: it stores a version while the live layer holds the claim, and stores
// nothing once a later claim or an unregister superseded it, a restore of a
// version the layer tombstoned included. Reads serve no row of an
// unregistered layer, even a row the unregister did not reach, and the purge
// of the layer removes every row it holds, live or soft-deleted.
//
// Spec: §7.3.1 (Removed artifacts), §8.4
func manifestPutsFollowTheClaim(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	mustCreateTenant(t, s, "t")
	must(t, s.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "L", SourceType: "local", LocalPath: "/x"}))
	_, _, err := s.ClaimLayerIngest(ctx, "t", "L", "c1")
	must(t, err)
	rec := func(id, hash string) store.ManifestRecord {
		r := manifestRec("t", id, "1.0.0", hash)
		r.Layer = "L"
		return r
	}
	var got []string
	put := func(note string, r store.ManifestRecord, claim string) {
		err := s.PutManifestClaimed(ctx, r, claim)
		_, gerr := s.GetManifest(ctx, "t", r.ArtifactID, r.Version)
		got = append(got, fmt.Sprintf("%s superseded=%v served=%v", note, errors.Is(err, store.ErrIngestSuperseded), gerr == nil))
	}
	put("held", rec("a", "h1"), "c1")
	put("other-claim", rec("b", "h2"), "c0")
	must(t, s.SoftDeleteArtifacts(ctx, "t", "L", []string{"a"}, time.Now(), "c1"))
	_, _, err = s.ClaimLayerIngest(ctx, "t", "L", "c2")
	must(t, err)
	put("restore-after-later-claim", rec("a", "h1"), "c1")
	must(t, s.DeleteLayerConfig(ctx, "t", "L"))
	put("after-unregister", rec("c", "h3"), "c2")
	// A put that names no claim, as one an earlier release made while the
	// unregister ran, stores a live row the unregister did not reach.
	must(t, s.PutManifest(ctx, rec("d", "h4")))
	listed, err := s.ListManifests(ctx, "t")
	must(t, err)
	_, gerr := s.GetManifest(ctx, "t", "d", "1.0.0")
	got = append(got, fmt.Sprintf("unregistered listed=%d got=%v", len(listed), gerr == nil))
	n, err := s.PurgeExpiredLayerDeletions(ctx, time.Now().Add(time.Hour))
	must(t, err)
	all, err := s.ListManifestsIncludingDeleted(ctx, "t")
	must(t, err)
	got = append(got, fmt.Sprintf("purged layers=%d rows=%d", n, len(all)))
	want := strings.Join([]string{
		"held superseded=false served=true",
		"other-claim superseded=true served=false",
		"restore-after-later-claim superseded=true served=false",
		"after-unregister superseded=true served=false",
		"unregistered listed=0 got=false",
		"purged layers=1 rows=0",
	}, "\n")
	if strings.Join(got, "\n") != want {
		t.Errorf("claimed manifest puts:\n%s\nwant:\n%s", strings.Join(got, "\n"), want)
	}
}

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
