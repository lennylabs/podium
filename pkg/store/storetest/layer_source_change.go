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

// sourceChangeFixture holds the layers of one source-change case set: each
// layer is registered on created, claimed by the cycle "c-<id>", and records
// ref at at.
type sourceChangeFixture struct {
	t       *testing.T
	s       store.Store
	created time.Time
	at      time.Time
	ref     string
	got     []string
}

func newSourceChangeFixture(t *testing.T, s store.Store) *sourceChangeFixture {
	t.Helper()
	mustCreateTenant(t, s, "t")
	return &sourceChangeFixture{
		t: t, s: s, ref: strings.Repeat("a", 40),
		created: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC),
		at:      time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC),
	}
}

// seed registers layer id on repo at ref main, claims it for the cycle
// "c-<id>", records the fixture's reference, and returns the row as read.
func (f *sourceChangeFixture) seed(id, sourceType, repo string) store.LayerConfig {
	f.t.Helper()
	ctx := context.Background()
	must(f.t, f.s.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: id, SourceType: sourceType, Repo: repo, Ref: "main", CreatedAt: f.created}))
	_, _, err := f.s.ClaimLayerIngest(ctx, "t", id, "c-"+id)
	must(f.t, err)
	must(f.t, f.s.RecordLayerIngest(ctx, "t", id, "c-"+id, f.ref, &f.at))
	lc, err := f.s.GetLayerConfig(ctx, "t", id)
	must(f.t, err)
	return lc
}

// note records the ingest record of layer id after op, and whether the cycle
// "c-<id>" still holds the claim. The claim probe is a record write of the
// values the row holds, so it changes nothing whichever way it answers.
func (f *sourceChangeFixture) note(op, id string, err error) {
	f.t.Helper()
	ctx := context.Background()
	lc, gerr := f.s.GetLayerConfig(ctx, "t", id)
	must(f.t, gerr)
	held := f.s.RecordLayerIngest(ctx, "t", id, "c-"+id, lc.LastIngestedRef, lc.LastIngestedAt) == nil
	f.got = append(f.got, fmt.Sprintf("%s err=%v ref=%s ingested_ref=%v ingested_at=%v created=%v claimed=%v",
		op, err, lc.Ref, lc.LastIngestedRef == f.ref, lc.LastIngestedAt != nil && lc.LastIngestedAt.Equal(f.at), lc.CreatedAt.Equal(f.created), held))
}

// Spec: §7.3.1 (Patch semantics on the update body, Removed artifacts, Concurrent writes of a layer), §4.7.11 (Mark reset)
//
// An update that changes the stored ref of a git layer empties
// last_ingested_ref and clears the claim in its write, through each update
// write, the write that carries the §4.7.11 mark reset included, and keeps
// last_ingested_at and created_at. An update that changes
// only the force-push policy, the visibility, or the repository credential,
// and an update of the ref of a local layer, keep both. The cycle whose claim
// the update cleared can neither record a reference nor hand its claim back,
// and a write built from the row read before the update is refused as a
// concurrent write, after which a reorder leaves the reference empty. A write
// the repository credential rule refuses stores nothing.
func layerUpdateSourceChange(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	f := newSourceChangeFixture(t, s)
	const repo = "https://example.invalid/acme/a.git"

	policy := f.seed("policy", "git", repo)
	policy.ForcePushPolicy = "strict"
	f.note("policy", "policy", s.PutLayerConfigKeepingVisibility(ctx, policy))
	vis := f.seed("visibility", "git", repo)
	visState := vis.VisibilityState()
	vis.Public = true
	f.note("visibility", "visibility", s.PutLayerConfigIf(ctx, vis, visState))
	cred := f.seed("credential", "git", repo)
	cred.Repo, cred.RegisteredRepo = "https://x-access-token:t0k3n@example.invalid/acme/a.git", ""
	f.note("credential", "credential", s.PutLayerConfigIfTrust(ctx, cred, nil, nil))
	local := f.seed("local", "local", "")
	local.Ref = "release"
	f.note("local-ref", "local", s.PutLayerConfigKeepingVisibility(ctx, local))

	keep := f.seed("keep", "git", repo)
	stale := keep
	keep.Ref = "release"
	f.note("keep-ref", "keep", s.PutLayerConfigKeepingVisibility(ctx, keep))
	cond := f.seed("if", "git", repo)
	condState := cond.VisibilityState()
	cond.Ref, cond.Public = "release", true
	f.note("if-ref", "if", s.PutLayerConfigIf(ctx, cond, condState))
	trust := f.seed("trust", "git", repo)
	trust.Ref = "release"
	f.note("trust-ref", "trust", s.PutLayerConfigIfTrust(ctx, trust, nil, nil))
	trustVis := f.seed("trust-vis", "git", repo)
	trustVisState := trustVis.VisibilityState()
	trustVis.Ref = "release"
	f.note("trust-vis-ref", "trust-vis", s.PutLayerConfigIfTrust(ctx, trustVis, nil, &trustVisState))
	// The update that carries the §4.7.11 mark reset applies the same rule in
	// its one write, with and without a visibility condition, and a reset
	// that keeps the ref keeps the record and the claim. Each write
	// increments the revision.
	resetRef := f.seed("reset-ref", "git", repo)
	resetRef.Ref = "release"
	_, err := s.PutLayerConfigWithReset(ctx, resetRef, "", store.LayerWriteConditions{})
	f.note("reset-ref", "reset-ref", err)
	resetVis := f.seed("reset-vis", "git", repo)
	resetVisState := resetVis.VisibilityState()
	resetVis.Ref, resetVis.Public = "release", true
	_, err = s.PutLayerConfigWithReset(ctx, resetVis, "", store.LayerWriteConditions{Visibility: &resetVisState})
	f.note("reset-vis-ref", "reset-vis", err)
	resetKeep := f.seed("reset-keep", "git", repo)
	resetKeep.ForcePushPolicy = "strict"
	_, err = s.PutLayerConfigWithReset(ctx, resetKeep, "", store.LayerWriteConditions{})
	f.note("reset-policy", "reset-keep", err)
	var revisions []string
	for _, seeded := range []store.LayerConfig{resetRef, resetVis, resetKeep} {
		lc, err := s.GetLayerConfig(ctx, "t", seeded.ID)
		must(t, err)
		revisions = append(revisions, fmt.Sprintf("%s:%v", seeded.ID, lc.Revision == seeded.Revision+1))
	}
	f.got = append(f.got, "reset revisions "+strings.Join(revisions, " "))

	// A write whose registered repo does not redact to its repo is refused
	// before the source comparison stores anything.
	bad := f.seed("mismatch", "git", repo)
	bad.Repo, bad.RegisteredRepo = "https://example.invalid/acme/b.git", "https://t0k3n@example.invalid/acme/a.git"
	f.note("mismatch", "mismatch", s.PutLayerConfigKeepingVisibility(ctx, bad))

	// The cycle whose claim the update cleared records nothing and hands
	// nothing back; the next claim finds no claim to replace.
	recordErr := s.RecordLayerIngest(ctx, "t", "keep", "c-keep", f.ref, &f.at)
	must(t, s.ReleaseLayerIngest(ctx, "t", "keep", "c-keep", "c-earlier"))
	_, previous, err := s.ClaimLayerIngest(ctx, "t", "keep", "c-next")
	must(t, err)
	staleErr := s.PutLayerConfigKeepingVisibility(ctx, stale)
	_, reorderErr := s.ReorderLayerConfigs(ctx, "t", []store.LayerOrderWrite{{ID: "keep", Order: 50, CreatedAt: stale.CreatedAt, Revision: stale.Revision}})
	fresh, err := s.GetLayerConfig(ctx, "t", "keep")
	must(t, err)
	_, freshErr := s.ReorderLayerConfigs(ctx, "t", []store.LayerOrderWrite{{ID: "keep", Order: 50, CreatedAt: fresh.CreatedAt, Revision: fresh.Revision}})
	after, err := s.GetLayerConfig(ctx, "t", "keep")
	must(t, err)
	f.got = append(f.got, fmt.Sprintf("superseded record=%v previous=%q stale=%v reorder=%v fresh=%v order=%d ingested_ref=%q",
		errors.Is(recordErr, store.ErrIngestSuperseded), previous, errors.Is(staleErr, store.ErrLayerChanged),
		errors.Is(reorderErr, store.ErrLayerChanged), freshErr, after.Order, after.LastIngestedRef))

	kept := ` ingested_ref=true ingested_at=true created=true claimed=true`
	cleared := ` ingested_ref=false ingested_at=true created=true claimed=false`
	want := strings.Join([]string{
		`policy err=<nil> ref=main` + kept,
		`visibility err=<nil> ref=main` + kept,
		`credential err=<nil> ref=main` + kept,
		`local-ref err=<nil> ref=release` + kept,
		`keep-ref err=<nil> ref=release` + cleared,
		`if-ref err=<nil> ref=release` + cleared,
		`trust-ref err=<nil> ref=release` + cleared,
		`trust-vis-ref err=<nil> ref=release` + cleared,
		`reset-ref err=<nil> ref=release` + cleared,
		`reset-vis-ref err=<nil> ref=release` + cleared,
		`reset-policy err=<nil> ref=main` + kept,
		`reset revisions reset-ref:true reset-vis:true reset-keep:true`,
		`mismatch err=store: layer repo and registered repo disagree ref=main` + kept,
		`superseded record=true previous="" stale=true reorder=true fresh=<nil> order=50 ingested_ref=""`,
	}, "\n")
	sameLines(t, "ingest record across updates", strings.Join(f.got, "\n"), want)
}

// Spec: §7.3.1 (Declared layers, Removed artifacts, Writes on an unregistered layer)
//
// A start that finds the layer registered and writes a different ref, or a
// different repo, empties last_ingested_ref and clears the claim, and keeps
// last_ingested_at and created_at. The repo compares with the URL userinfo
// removed where it parses as a URL with a scheme and userinfo, so a start
// that changes only the credential of an http(s) or ssh URL keeps the
// reference, and an scp-like remote compares as a whole. A start that
// registers a soft-deleted layer again stamps a new created_at and stores no
// ingest record, and a register over a live layer clears its claim.
func layerStartSourceChange(t *testing.T, s store.Store) {
	t.Helper()
	ctx := context.Background()
	f := newSourceChangeFixture(t, s)
	declare := func(op, id, from, to, ref string) {
		lc := f.seed(id, "git", from)
		lc.Repo, lc.RegisteredRepo, lc.Ref, lc.Declared = to, "", ref, true
		f.note(op, id, s.PutDeclaredLayerConfig(ctx, lc))
	}
	const repo = "https://example.invalid/acme/a.git"
	declare("same", "same", repo, repo, "main")
	declare("ref", "ref", repo, repo, "release")
	declare("repo", "repo", repo, "https://example.invalid/acme/b.git", "main")
	declare("https-credential", "https", "https://alice:old@example.invalid/acme/a.git", "https://alice:new@example.invalid/acme/a.git", "main")
	declare("https-credential-added", "https-added", repo, "https://t0k3n@example.invalid/acme/a.git", "main")
	declare("ssh-user", "ssh", "ssh://git@example.invalid/acme/a.git", "ssh://deploy@example.invalid/acme/a.git", "main")
	declare("scp-same", "scp", "git@example.invalid:acme/a.git", "git@example.invalid:acme/a.git", "main")
	declare("scp-user", "scp-user", "git@example.invalid:acme/a.git", "deploy@example.invalid:acme/a.git", "main")

	// A start over a soft-deleted row registers the layer again.
	f.seed("gone", "git", repo)
	must(t, s.DeleteLayerConfig(ctx, "t", "gone"))
	deleted, err := s.ListDeletedLayerConfigs(ctx, "t")
	must(t, err)
	reseed := store.LayerConfig{TenantID: "t", ID: "gone", SourceType: "git", Repo: repo, Ref: "release", Declared: true}
	_, regErr := s.RegisterLayerConfig(ctx, reseed, &deleted[0], true)
	f.note("reseed", "gone", regErr)

	// A register over a live layer clears the claim of its cycle.
	live := f.seed("live", "git", repo)
	again := store.LayerConfig{TenantID: "t", ID: "live", SourceType: "git", Repo: repo, Ref: "main", CreatedAt: f.created}
	wasLive, regErr := s.RegisterLayerConfig(ctx, again, &live, false)
	f.note(fmt.Sprintf("register live=%v", wasLive), "live", regErr)
	f.seed("put", "git", repo)
	f.note("put", "put", s.PutLayerConfig(ctx, store.LayerConfig{TenantID: "t", ID: "put", SourceType: "git", Repo: repo, Ref: "main", CreatedAt: f.created}))
	_, previous, err := s.ClaimLayerIngest(ctx, "t", "live", "c-next")
	must(t, err)
	f.got = append(f.got, fmt.Sprintf("previous=%q", previous))

	kept := ` ingested_ref=true ingested_at=true created=true claimed=true`
	cleared := ` ingested_ref=false ingested_at=true created=true claimed=false`
	want := strings.Join([]string{
		`same err=<nil> ref=main` + kept,
		`ref err=<nil> ref=release` + cleared,
		`repo err=<nil> ref=main` + cleared,
		`https-credential err=<nil> ref=main` + kept,
		`https-credential-added err=<nil> ref=main` + kept,
		`ssh-user err=<nil> ref=main` + kept,
		`scp-same err=<nil> ref=main` + kept,
		`scp-user err=<nil> ref=main` + cleared,
		`reseed err=<nil> ref=release ingested_ref=false ingested_at=false created=false claimed=false`,
		`register live=true err=<nil> ref=main ingested_ref=false ingested_at=false created=true claimed=false`,
		`put err=<nil> ref=main ingested_ref=false ingested_at=false created=true claimed=false`,
		`previous=""`,
	}, "\n")
	sameLines(t, "ingest record across starts and registrations", strings.Join(f.got, "\n"), want)
}
