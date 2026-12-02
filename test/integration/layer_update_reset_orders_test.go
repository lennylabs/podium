package integration

// Integration tests for the orders in which an update that carries the
// §4.7.11 mark reset, or a policy change, meets an ingest cycle that is
// running: the record write's policy comparison, the link write's
// comparison with an empty plan, a failed layer step under warn and
// require, an update after the link write, and the visibility write of a
// path-bootstrapped layer. Each cycle runs in its own goroutine (go test
// -race).

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/layer/source"
	"github.com/lennylabs/podium/pkg/registry/ingest"
	"github.com/lennylabs/podium/pkg/store"
)

// pausedOutcome is the result of a cycle that ran in its own goroutine.
type pausedOutcome struct {
	res *ingest.Result
	err error
}

// whilePaused installs a hook with install, runs cycle in its own goroutine
// until the hook fires, runs land while the cycle waits there, and returns
// the cycle's outcome once it ends. A cycle that ends without reaching the
// hook fails the test.
func whilePaused(t *testing.T, install func(hold func()), cycle func() (*ingest.Result, error), land func()) pausedOutcome {
	t.Helper()
	paused, resume := make(chan struct{}), make(chan struct{})
	install(func() { close(paused); <-resume })
	done := make(chan pausedOutcome, 1)
	go func() {
		res, err := cycle()
		done <- pausedOutcome{res, err}
	}()
	select {
	case <-paused:
	case got := <-done:
		t.Fatalf("the cycle ended before it reached the hook: %+v %v", got.res, got.err)
	}
	land()
	close(resume)
	return <-done
}

// seedResetRecord stores the record the reset of a reingest leaves: no mark
// and the recorded commit commit.
func (f *resetFixture) seedResetRecord(commit string) {
	f.t.Helper()
	if _, _, _, err := f.st.ClaimLayerIngestWithReset(context.Background(), "default", "team", "seed", commit); err != nil {
		f.t.Fatal(err)
	}
}

// lastRef returns the recorded reference of team.
func (f *resetFixture) lastRef() string {
	f.t.Helper()
	lc, err := f.st.GetLayerConfig(context.Background(), "default", "team")
	if err != nil {
		f.t.Fatal(err)
	}
	return lc.LastIngestedRef
}

// mustPut sends an update body for id and fails the test unless it is
// answered 200.
func (f *resetFixture) mustPut(id string, body map[string]any) {
	f.t.Helper()
	if status, out := f.put(id, body); status != http.StatusOK {
		f.t.Fatalf("update %v: %d %s", body, status, out)
	}
}

// Spec: §4.7.11 (Attestation mark, Mark reset) — a cycle's record write
// that advances the mark applies only while the layer stores the trust
// policy the cycle read at its claim. A reset that leaves the mark empty and
// the commit as stored, with a policy change, and a plain policy update
// both land before the record write of a cycle in flight: the record write
// reports the cycle superseded, and the cycle stores nothing. A reset that
// changes neither the record nor the policy passes the comparison, and the
// cycle sets the mark of its own snapshot and finishes.
func TestLayerUpdateReset_RecordWriteComparesThePolicy(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name       string
		body       map[string]any
		superseded bool
	}{
		{"equal reset with a policy change", map[string]any{"trust_mode": "warn", "reset_attestation_mark": true, "to_commit": earlierCommit}, true},
		{"plain policy update", map[string]any{"trust_require_types": []string{"hook"}}, true},
		{"equal reset with the policy kept", map[string]any{"reset_attestation_mark": true, "to_commit": earlierCommit}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newResetFixture(t)
			f.seedResetRecord(earlierCommit)
			f.signAt(tipCommit, time.Minute)
			got := whilePaused(t, func(hold func()) { f.st.pauseNext(hold, nil) }, func() (*ingest.Result, error) { return f.cycle() },
				func() { f.mustPut("team", c.body) })
			rec := f.record()
			if c.superseded {
				if got.err != nil || got.res == nil || !got.res.Superseded || f.manifests() != 0 || rec.Mark != nil || rec.Commit != earlierCommit || f.lastRef() != "" {
					t.Fatalf("cycle %+v %v, %d versions, record %+v, ref %q", got.res, got.err, f.manifests(), rec, f.lastRef())
				}
				return
			}
			if got.err != nil || got.res == nil || got.res.Superseded || f.manifests() != 2 || rec.Mark == nil || rec.Commit != tipCommit {
				t.Fatalf("cycle %+v %v, %d versions, record %+v", got.res, got.err, f.manifests(), rec)
			}
		})
	}
}

// Spec: §4.7.11 (Verified links), §7.3.1 (Removed artifacts) — a cycle of
// an unchanged tree makes its link write, with its comparison of the claim
// and the policy, though it holds no link and no outcome to change, under
// every mode, none included. A policy update that lands between the cycle's
// claim and its link write stops the cycle there as superseded: the reingest
// result carries superseded, the cycle removes nothing, and it records no
// reference.
func TestLayerUpdateReset_UnchangedTreeStopsAtTheLinkWrite(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"none", "require"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f := newResetFixture(t)
			if mode == "none" {
				f.mustPut("team", map[string]any{"trust_mode": "none", "trust_requirements": []any{}})
			} else {
				f.signAt(tipCommit, time.Minute)
			}
			if _, err := f.cycle(); err != nil || f.manifests() != 2 {
				t.Fatalf("first cycle: %v, %d versions", err, f.manifests())
			}
			first := f.lastRef()
			f.src.setRef(strings.Repeat("e", 40))
			change := map[string]any{"trust_require_types": []string{"hook"}}
			if mode == "none" {
				change = map[string]any{"trust_requirements": resetRequirement()}
			}
			got := whilePaused(t, func(hold func()) { f.st.pauseLinks(hold, nil) }, func() (*ingest.Result, error) { return f.cycle() },
				func() { f.mustPut("team", change) })
			if got.err != nil || got.res == nil || !got.res.Superseded || len(got.res.Removed) != 0 || f.manifests() != 2 || f.lastRef() != first {
				t.Fatalf("cycle %+v %v, %d versions, ref %q (first %q)", got.res, got.err, f.manifests(), f.lastRef(), first)
			}
		})
	}
}

// Spec: §4.7.11 (Mark reset) — a break-glass reingest under warn or require
// whose layer step failed, with an update stored before its record write.
// Under require the reingest ends at its record write and stores no
// artifact. Under warn its record write sets no mark, so it applies, and
// the reingest stores its versions; when the update changed the policy its
// link write stops it as superseded and it records no reference, and
// otherwise it finishes.
func TestLayerUpdateReset_BreakGlassWithAFailedLayerStep(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, mode string
		body       map[string]any
		refused    bool
		superseded bool
	}{
		{"require", "require", map[string]any{"trust_require_types": []string{"hook"}, "reset_attestation_mark": true, "to_commit": restoredCommit}, true, false},
		{"warn with a policy change", "warn", map[string]any{"trust_require_types": []string{"hook"}, "reset_attestation_mark": true, "to_commit": restoredCommit}, false, true},
		{"warn with the policy kept", "warn", map[string]any{"reset_attestation_mark": true, "to_commit": restoredCommit}, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newResetFixture(t)
			f.mustPut("team", map[string]any{"trust_mode": c.mode})
			f.seedResetRecord(earlierCommit)
			now := f.clock.Now()
			glass := ingest.FreezeWindow{Name: "release", Start: now.Add(-time.Hour), End: now.Add(time.Hour), Blocks: []string{"ingest"},
				BreakGlass: true, Approvers: []string{"alice", "bob"}, Justification: "hotfix", GrantedAt: now}
			// The stray commit does not descend from the recorded one, so the
			// layer step fails.
			f.signAt(strayCommit, time.Minute)
			got := whilePaused(t, func(hold func()) { f.st.pauseNext(hold, nil) }, func() (*ingest.Result, error) { return f.cycle(glass) },
				func() { f.mustPut("team", c.body) })
			switch {
			case c.refused:
				if !errors.Is(got.err, ingest.ErrAttestationRefused) || f.manifests() != 0 || f.lastRef() != "" {
					t.Fatalf("cycle %+v %v, %d versions, ref %q", got.res, got.err, f.manifests(), f.lastRef())
				}
			case got.err != nil || got.res == nil || got.res.Superseded != c.superseded || f.manifests() != 2 || (f.lastRef() == "") != c.superseded:
				t.Fatalf("cycle %+v %v, %d versions, ref %q", got.res, got.err, f.manifests(), f.lastRef())
			}
			if rec := f.record(); rec.Mark != nil || rec.Commit != restoredCommit || rec.Status != ingest.CodeAttestationStale {
				t.Fatalf("record %+v", rec)
			}
		})
	}
}

// Spec: §4.7.11 (Mark reset, Re-evaluation) — an update that changes the
// policy after a break-glass reingest's link write lets the reingest finish
// under the earlier policy: it keeps its links and outcomes, records its
// reference, and the update requests the cycle that evaluates the versions
// under the new policy.
func TestLayerUpdateReset_PolicyChangeAfterTheLinkWrite(t *testing.T) {
	t.Parallel()
	f := newResetFixture(t)
	f.seedResetRecord(earlierCommit)
	f.signAt(tipCommit, time.Minute)
	now := f.clock.Now()
	glass := ingest.FreezeWindow{Name: "release", Start: now.Add(-time.Hour), End: now.Add(time.Hour), Blocks: []string{"ingest"},
		BreakGlass: true, Approvers: []string{"alice", "bob"}, Justification: "hotfix", GrantedAt: now}
	got := whilePaused(t, func(hold func()) { f.st.pauseLinks(nil, hold) }, func() (*ingest.Result, error) { return f.cycle(glass) },
		func() {
			f.mustPut("team", map[string]any{"trust_require_types": []string{"hook"}, "reset_attestation_mark": true, "to_commit": restoredCommit})
		})
	links, err := f.st.ListAttestationLinks(context.Background(), "default", store.LinkFilter{LayerID: "team"})
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	requested := strings.Join(f.requested, ",")
	f.mu.Unlock()
	if got.err != nil || got.res == nil || got.res.Superseded || f.manifests() != 2 || len(links) == 0 || f.lastRef() == "" || requested != "team" {
		t.Fatalf("cycle %+v %v, %d versions, %d links, ref %q, requested %q", got.res, got.err, f.manifests(), len(links), f.lastRef(), requested)
	}
	if rec := f.record(); rec.Mark != nil || rec.Commit != restoredCommit {
		t.Fatalf("record %+v", rec)
	}
}

// Spec: §4.7.11 (Mark reset, Visibility of a path-bootstrapped layer) — a
// break-glass reingest of a layer that --layer-path bootstraps, whose record
// write precedes a reset update that lands before its visibility write,
// stops at the visibility write as superseded: it has stored its versions,
// written its links, and applied its removals, and it writes no signed
// visibility and records no reference.
func TestLayerUpdateReset_PathBootstrappedLayerStopsAtItsVisibilityWrite(t *testing.T) {
	t.Parallel()
	f := newResetFixture(t)
	ctx := context.Background()
	lc, err := f.st.GetLayerConfig(ctx, "default", "team")
	if err != nil {
		t.Fatal(err)
	}
	lc.Groups, lc.VisibilitySource = []string{"finance"}, store.VisibilitySourceDeclared
	if err := f.st.PutLayerConfig(ctx, lc); err != nil {
		t.Fatal(err)
	}
	f.seedResetRecord(earlierCommit)
	f.signAt(tipCommit, time.Minute)
	now := f.clock.Now()
	glass := ingest.FreezeWindow{Name: "release", Start: now.Add(-time.Hour), End: now.Add(time.Hour), Blocks: []string{"ingest"},
		BreakGlass: true, Approvers: []string{"alice", "bob"}, Justification: "hotfix", GrantedAt: now}
	got := whilePaused(t, func(hold func()) { f.st.pauseNext(nil, hold) }, func() (*ingest.Result, error) { return f.cycle(glass) },
		func() { f.mustPut("team", map[string]any{"reset_attestation_mark": true, "to_commit": restoredCommit}) })
	links, err := f.st.ListAttestationLinks(ctx, "default", store.LinkFilter{LayerID: "team"})
	if err != nil {
		t.Fatal(err)
	}
	after, err := f.st.GetLayerConfig(ctx, "default", "team")
	if err != nil {
		t.Fatal(err)
	}
	// The visibility write would set the source to default, because the
	// snapshot declares no visibility; the stopped cycle leaves it declared.
	if got.err != nil || got.res == nil || !got.res.Superseded || f.manifests() != 2 || len(links) == 0 || after.LastIngestedRef != "" ||
		after.VisibilitySource != store.VisibilitySourceDeclared || after.Mark != nil || after.Commit != restoredCommit {
		t.Fatalf("cycle %+v %v, %d versions, %d links, layer %+v", got.res, got.err, f.manifests(), len(links), after)
	}
}

// Spec: §4.7.11 (Mark reset), §7.3.1 (Layer CLI) — a local layer whose
// record holds the commit of its layer bundle restores from its saved layer
// object with no to_commit, so the update is accepted and clears the mark
// and the recorded commit, and the next cycle that passes the layer step
// records the commit again.
func TestLayerUpdateReset_RestoreALocalLayerWithACommit(t *testing.T) {
	t.Parallel()
	f := newResetFixture(t)
	ctx := context.Background()
	if err := f.st.PutLayerConfig(ctx, store.LayerConfig{TenantID: "default", ID: "notes", SourceType: "local", LocalPath: f.src.dir,
		TrustMode: "require", TrustRequirements: resetRequirement()}); err != nil {
		t.Fatal(err)
	}
	cycle := func() error {
		lc, err := f.st.GetLayerConfig(ctx, "default", "notes")
		if err != nil {
			return err
		}
		_, err = ingest.SourceIngestWithOptions(ctx, f.st, source.Local{}, lc, ingest.SourceIngestOptions{Attestation: f.att, Clock: f.clock})
		return err
	}
	record := func() store.AttestationRecord {
		lc, err := f.st.GetLayerConfig(ctx, "default", "notes")
		if err != nil {
			t.Fatal(err)
		}
		return lc.AttestationRecord
	}
	f.signAt(tipCommit, time.Minute)
	if err := cycle(); err != nil || record().Commit != tipCommit {
		t.Fatalf("first cycle: %v, record %+v", err, record())
	}
	saved := f.layerObject("notes")
	if status, out := f.restore("notes", saved); status != http.StatusOK || record().Mark != nil || record().Commit != "" {
		t.Fatalf("restore: %d %s, record %+v", status, out, record())
	}
	f.signAt(tipCommit, 2*time.Minute)
	if err := cycle(); err != nil || record().Commit != tipCommit || record().Mark == nil {
		t.Fatalf("next cycle: %v, record %+v", err, record())
	}
}
