package core_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/lennylabs/podium/pkg/registry/core"
	"github.com/lennylabs/podium/pkg/store"
	"github.com/lennylabs/podium/pkg/vector"
	"github.com/lennylabs/podium/pkg/vector/vectortest"
)

const rekeyDim = 4

// rekeyFixture is tenant t on a managed backend with old IDs: layer L holds
// the rows of names, each seeded with a vector under its old ID unless
// oldless names it, and the work list is captured.
type rekeyFixture struct {
	ctx context.Context
	st  *store.Memory
	vec *vectortest.Managed
	reg *core.Registry
}

func newRekeyFixture(t *testing.T, names []string, oldless ...string) rekeyFixture {
	return newRekeyFixtureDeprecated(t, names, nil, oldless...)
}

// newRekeyFixtureDeprecated is newRekeyFixture with the rows of deprecated
// marked deprecated an hour ago, so purgeDeprecated removes them with their
// entries.
func newRekeyFixtureDeprecated(t *testing.T, names, deprecated []string, oldless ...string) rekeyFixture {
	t.Helper()
	ctx := context.Background()
	st := store.NewMemory()
	if err := st.CreateTenant(ctx, store.Tenant{ID: "t"}); err != nil {
		t.Fatal(err)
	}
	vec := vectortest.NewManaged(rekeyDim)
	skip := map[string]bool{}
	for _, n := range oldless {
		skip[n] = true
	}
	old := map[string]bool{}
	for _, n := range deprecated {
		old[n] = true
	}
	hourAgo := time.Now().Add(-time.Hour)
	for _, n := range names {
		rec := store.ManifestRecord{TenantID: "t", Layer: "L", ArtifactID: n, Version: "1.0.0",
			ContentHash: "sha256:" + n, Type: "agent", Description: n}
		if old[n] {
			rec.Deprecated, rec.DeprecatedAt = true, &hourAgo
		}
		if err := st.PutManifest(ctx, rec); err != nil {
			t.Fatal(err)
		}
		if !skip[n] {
			vec.PutOld("t", n, "1.0.0", basis(rekeyDim, 0))
		}
	}
	if _, err := st.MigrateKeys(ctx, true, store.VectorKeyTarget{}); err != nil {
		t.Fatal(err)
	}
	emb := scriptedEmbedder{dim: rekeyDim, vecs: map[string][]float32{}}
	reg := core.New(st, "t", pubLayer).WithVectorSearch(vec, emb)
	return rekeyFixture{ctx: ctx, st: st, vec: vec, reg: reg}
}

// state renders, for each name, whether its row has a vector under its new
// ID, whether its old ID holds one, and whether its entry is pending.
func (f rekeyFixture) state(t *testing.T, names ...string) string {
	t.Helper()
	var out []string
	for _, n := range names {
		_, _, err := f.vec.StoredVector(f.ctx, "t", "L", n, "1.0.0")
		pending, perr := f.st.VectorRekeyPending(f.ctx, "t", "L", n, "1.0.0")
		if perr != nil {
			t.Fatal(perr)
		}
		out = append(out, fmt.Sprintf("%s:new=%v,old=%v,entry=%v", n, err == nil, f.vec.HasOld("t", n, "1.0.0"), pending))
	}
	return strings.Join(out, " ")
}

// queued lists the outbox rows as layer/id.
func (f rekeyFixture) queued(t *testing.T) string {
	t.Helper()
	rows, err := f.st.ListVectorPending(f.ctx, 10, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, p := range rows {
		out = append(out, p.Layer+"/"+p.ArtifactID)
	}
	return "[" + strings.Join(out, " ") + "]"
}

// Spec: §4.7 (Vectors written before per-layer keys), §13.4 (Key migrations)
// — the drain moves each entry's vector from its old ID to its new ID and
// deletes the old ID and the entry; it queues for an embedding a row whose
// old ID holds no vector, and takes as moved one whose new ID already holds
// one; an entry whose row no longer exists with its content hash, as when a
// purge lands between the listing and the first step, deletes the old ID and
// the entry and writes nothing.
func TestDrainVectorRekey_MovesQueuesAndDrops(t *testing.T) {
	f := newRekeyFixture(t, []string{"moved", "present", "missing", "gone"}, "present", "missing")
	if err := f.vec.Put(f.ctx, "t", "L", "present", "1.0.0", basis(rekeyDim, 1)); err != nil {
		t.Fatal(err)
	}
	reg := core.New(failingRekeyStore{Memory: f.st, gone: "gone"}, "t", pubLayer).WithVectorSearch(f.vec, scriptedEmbedder{dim: rekeyDim})
	res, err := reg.DrainVectorRekey(f.ctx, 0, time.Minute)
	again, againErr := reg.DrainVectorRekey(f.ctx, 0, time.Minute)
	got := fmt.Sprintf("%+v %v\n%s\nqueued=%s\nagain=%+v %v", res, err,
		f.state(t, "moved", "present", "missing", "gone"), f.queued(t), again, againErr)
	want := "{Moved:2 Queued:1 Dropped:1 Failed:0} <nil>\n" +
		"moved:new=true,old=false,entry=false present:new=true,old=false,entry=false missing:new=false,old=false,entry=false gone:new=false,old=false,entry=false\n" +
		"queued=[L/missing]\nagain={Moved:0 Queued:0 Dropped:0 Failed:0} <nil>"
	if got != want {
		t.Errorf("drain:\n%s\nwant:\n%s", got, want)
	}
}

// Spec: §13.4 (Key migrations) — a row that a purge removes, with its entry,
// between the drain's check and its last step loses the new vector the drain
// wrote as well as its old ID (step 5), for the purge of removed versions and
// the purge of deprecated versions; and a row stored again under the entry's
// key with other content during the drain keeps no vector the drain moved and
// is queued for its own embedding (steps 4 and 5).
func TestDrainVectorRekey_RowRemovedOrReplacedDuringTheDrain(t *testing.T) {
	for _, tc := range []struct {
		name   string
		after  func(f rekeyFixture) error
		queued string
	}{
		{"deprecated version purged", func(f rekeyFixture) error {
			_, err := purgeDeprecated(f.ctx, f.st, time.Now())
			return err
		}, "[]"},
		{"removed version purged", func(f rekeyFixture) error {
			if err := f.st.SoftDeleteArtifacts(f.ctx, "t", "L", []string{"a"}, time.Now().Add(-time.Hour), ""); err != nil {
				return err
			}
			due, err := store.SelectExpiredRemovals(f.ctx, f.st, "t", time.Now())
			if err != nil {
				return err
			}
			_, err = f.st.PurgeExpiredArtifactRemovals(f.ctx, "t", due)
			return err
		}, "[]"},
		{"re-registered with other content", func(f rekeyFixture) error {
			if _, err := purgeDeprecated(f.ctx, f.st, time.Now()); err != nil {
				return err
			}
			return f.st.PutManifest(f.ctx, store.ManifestRecord{TenantID: "t", Layer: "L", ArtifactID: "a", Version: "1.0.0",
				ContentHash: "sha256:new", Type: "agent", Description: "a"})
		}, "[L/a]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRekeyFixtureDeprecated(t, []string{"a"}, []string{"a"})
			f.vec.BeforeMove = func() {
				f.vec.BeforeMove = nil
				if err := tc.after(f); err != nil {
					t.Error(err)
				}
			}
			res, err := f.reg.DrainVectorRekey(f.ctx, 0, time.Minute)
			got := fmt.Sprintf("%v failed=%d %s queued=%s", err, res.Failed, f.state(t, "a"), f.queued(t))
			if want := "<nil> failed=0 a:new=false,old=false,entry=false queued=" + tc.queued; got != want {
				t.Errorf("%s: %s, want %s", tc.name, got, want)
			}
		})
	}
}

// Spec: §13.4 (Key migrations), §4.7 — a re-embed that writes a row's new ID
// while the drain moves the row's old vector deletes the row's entry and old
// ID, so the drain's last step finds the entry gone and queues the row for an
// embedding, which writes the current vector again.
func TestDrainVectorRekey_ReembedDuringTheDrainQueuesTheRow(t *testing.T) {
	f := newRekeyFixture(t, []string{"a"})
	f.vec.BeforeMove = func() {
		f.vec.BeforeMove = nil
		if _, err := f.reg.Reembed(f.ctx, core.ReembedOptions{}); err != nil {
			t.Error(err)
		}
	}
	res, err := f.reg.DrainVectorRekey(f.ctx, 0, time.Minute)
	got := fmt.Sprintf("%+v %v %s queued=%s", res, err, f.state(t, "a"), f.queued(t))
	if want := "{Moved:0 Queued:1 Dropped:0 Failed:0} <nil> a:new=true,old=false,entry=false queued=[L/a]"; got != want {
		t.Errorf("re-embed during the drain: %s, want %s", got, want)
	}
}

// failingRekeyStore fails one work-list or outbox operation by name, and
// reports the row of the artifact gone missing, as a purge that lands between
// the drain's listing and its first step leaves it.
type failingRekeyStore struct {
	*store.Memory
	fail string
	gone string
}

var errRekeyStore = errors.New("store down")

func (s failingRekeyStore) ListVectorRekey(ctx context.Context, after *store.VectorRekeyEntry, limit int) ([]store.VectorRekeyEntry, error) {
	if s.fail == "list" {
		return nil, errRekeyStore
	}
	return s.Memory.ListVectorRekey(ctx, after, limit)
}

func (s failingRekeyStore) VectorRekeyRowExists(ctx context.Context, e store.VectorRekeyEntry) (bool, error) {
	if s.fail == "row" {
		return false, errRekeyStore
	}
	if e.ArtifactID == s.gone {
		return false, nil
	}
	return s.Memory.VectorRekeyRowExists(ctx, e)
}

func (s failingRekeyStore) MarkVectorRekey(ctx context.Context, tenantID, layerID, artifactID, version string) error {
	if s.fail == "mark" {
		return errRekeyStore
	}
	return s.Memory.MarkVectorRekey(ctx, tenantID, layerID, artifactID, version)
}

func (s failingRekeyStore) DeleteVectorRekey(ctx context.Context, tenantID, layerID, artifactID, version string) error {
	if s.fail == "delete" {
		return errRekeyStore
	}
	return s.Memory.DeleteVectorRekey(ctx, tenantID, layerID, artifactID, version)
}

func (s failingRekeyStore) EnqueueVectorPending(ctx context.Context, p store.VectorPending) error {
	if s.fail == "enqueue" {
		return errRekeyStore
	}
	return s.Memory.EnqueueVectorPending(ctx, p)
}

func (s failingRekeyStore) FinishVectorRekey(ctx context.Context, e store.VectorRekeyEntry, texts map[string]string) (store.VectorRekeyFinish, error) {
	if s.fail == "finish" || s.fail == "finish:"+e.ArtifactID {
		return store.VectorRekeyFinish{}, errRekeyStore
	}
	return s.Memory.FinishVectorRekey(ctx, e, texts)
}

func (s failingRekeyStore) VectorRekeyPending(ctx context.Context, tenantID, layerID, artifactID, version string) (bool, error) {
	if s.fail == "pending" {
		return false, errRekeyStore
	}
	return s.Memory.VectorRekeyPending(ctx, tenantID, layerID, artifactID, version)
}

// storeOnly exposes only the store.Store methods of a store, so it carries no
// vector outbox.
type storeOnly struct{ store.Store }

// oldIDsOnly is a managed backend with old IDs that reads no stored vector.
type oldIDsOnly struct {
	vector.Provider
	vector.OldIDs
}

// Spec: §13.4 (Key migrations) — a row whose old ID holds no vector is left
// without a queued embedding on a store without a vector outbox, and on a
// backend that reads no stored vector the drain cannot find a vector under
// the new ID, so it queues the row.
func TestDrainVectorRekey_StoreAndBackendCapabilities(t *testing.T) {
	f := newRekeyFixture(t, []string{"a"}, "a")
	plain := core.New(storeOnly{f.st}, "t", pubLayer).WithVectorSearch(f.vec, scriptedEmbedder{dim: rekeyDim})
	noOutbox, err := plain.DrainVectorRekey(f.ctx, 0, time.Minute)
	g := newRekeyFixture(t, []string{"a"}, "a")
	reader := core.New(g.st, "t", pubLayer).WithVectorSearch(oldIDsOnly{Provider: g.vec, OldIDs: g.vec}, scriptedEmbedder{dim: rekeyDim})
	noReader, rerr := reader.DrainVectorRekey(g.ctx, 0, time.Minute)
	got := fmt.Sprintf("%+v %v queued=%s | %+v %v queued=%s", noOutbox, err, f.queued(t), noReader, rerr, g.queued(t))
	want := "{Moved:0 Queued:0 Dropped:0 Failed:0} <nil> queued=[] | {Moved:0 Queued:1 Dropped:0 Failed:0} <nil> queued=[L/a]"
	if got != want {
		t.Errorf("capabilities: %s, want %s", got, want)
	}
}

// Spec: §13.4 (Key migrations) — the drain's steps around a removed row fail
// as the others do: the old-ID delete of an entry whose row is gone, the
// removal of the entry, and the delete of a moved vector whose row went
// during the move each count as a failure; a cancelled pass stops before its
// next entry; and a write whose entry read fails, or whose DOMAIN.md old-ID
// delete fails, fails the re-embed.
func TestDrainVectorRekey_RemovalFailures(t *testing.T) {
	gone := newRekeyFixture(t, []string{"a"})
	gone.vec.Fail["delete-old"] = errors.New("backend down")
	goneReg := core.New(failingRekeyStore{Memory: gone.st, gone: "a"}, "t", pubLayer).WithVectorSearch(gone.vec, scriptedEmbedder{dim: rekeyDim})
	dropFail, _ := goneReg.DrainVectorRekey(gone.ctx, 0, time.Minute)

	finish := newRekeyFixture(t, []string{"a"})
	finishReg := core.New(failingRekeyStore{Memory: finish.st, fail: "finish"}, "t", pubLayer).WithVectorSearch(finish.vec, scriptedEmbedder{dim: rekeyDim})
	finishFail, _ := finishReg.DrainVectorRekey(finish.ctx, 0, time.Minute)
	dropFinish := newRekeyFixture(t, []string{"a"})
	dropFinishReg := core.New(failingRekeyStore{Memory: dropFinish.st, fail: "delete", gone: "a"}, "t", pubLayer).WithVectorSearch(dropFinish.vec, scriptedEmbedder{dim: rekeyDim})
	dropFinishFail, _ := dropFinishReg.DrainVectorRekey(dropFinish.ctx, 0, time.Minute)

	moved := newRekeyFixtureDeprecated(t, []string{"a"}, []string{"a"})
	moved.vec.Fail["delete"] = errors.New("backend down")
	moved.vec.BeforeMove = func() {
		moved.vec.BeforeMove = nil
		if _, err := purgeDeprecated(moved.ctx, moved.st, time.Now()); err != nil {
			t.Error(err)
		}
	}
	movedFail, _ := moved.reg.DrainVectorRekey(moved.ctx, 0, 0)

	cancelled := newRekeyFixture(t, []string{"a"})
	ctx, cancel := context.WithCancel(cancelled.ctx)
	cancel()
	stopped, stopErr := cancelled.reg.DrainVectorRekey(ctx, 0, time.Minute)

	pending := newRekeyFixture(t, []string{"a"})
	pendingReg := core.New(failingRekeyStore{Memory: pending.st, fail: "pending"}, "t", pubLayer).WithVectorSearch(pending.vec, scriptedEmbedder{dim: rekeyDim})
	pendingRes, perr := pendingReg.Reembed(pending.ctx, core.ReembedOptions{})

	domain := newRekeyFixture(t, nil)
	if err := domain.st.PutDomain(domain.ctx, store.DomainRecord{TenantID: "t", Layer: "L", Path: "fin",
		Raw: []byte("---\ndescription: finance\n---\n")}, ""); err != nil {
		t.Fatal(err)
	}
	domain.vec.Fail["delete-old"] = errors.New("backend down")
	domainRes, derr := domain.reg.Reembed(domain.ctx, core.ReembedOptions{})

	got := fmt.Sprintf("drop=%d finish=%d drop finish=%d moved=%d cancelled=%+v %v pending=%d %v domain=%d %v",
		dropFail.Failed, finishFail.Failed, dropFinishFail.Failed, movedFail.Failed, stopped, stopErr,
		len(pendingRes.Failed), perr, len(domainRes.Failed), derr)
	want := "drop=1 finish=1 drop finish=1 moved=1 cancelled={Moved:0 Queued:0 Dropped:0 Failed:0} <nil> pending=1 <nil> domain=1 <nil>"
	if got != want {
		t.Errorf("removal failures: %s, want %s", got, want)
	}
}

func (s failingRekeyStore) GetManifest(ctx context.Context, tenantID, layerID, artifactID, version string) (store.ManifestRecord, error) {
	if s.fail == "get" {
		return store.ManifestRecord{}, errRekeyStore
	}
	return s.Memory.GetManifest(ctx, tenantID, layerID, artifactID, version)
}

// Spec: §13.4 (Key migrations) — an entry whose step fails, a read of the
// row, of the old vector, a write of the new one, the delete of the old ID,
// or the queueing of its row, stays for a later pass, which finishes it; a
// work list that cannot be read fails the pass.
func TestDrainVectorRekey_FailedStepsKeepTheEntry(t *testing.T) {
	for _, tc := range []struct{ name, storeFail, vecFail, oldless string }{
		{"row read", "row", "", ""},
		{"old vector read", "", "old-vector", ""},
		{"move", "", "move", ""},
		{"old ID delete", "", "delete-old", ""},
		{"queue", "enqueue", "", "a"},
		{"read to queue", "get", "", "a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRekeyFixture(t, []string{"a"}, tc.oldless)
			if tc.vecFail != "" {
				f.vec.Fail[tc.vecFail] = errors.New("backend down")
			}
			reg := core.New(failingRekeyStore{Memory: f.st, fail: tc.storeFail}, "t", pubLayer).
				WithVectorSearch(f.vec, scriptedEmbedder{dim: rekeyDim})
			res, err := reg.DrainVectorRekey(f.ctx, 0, time.Minute)
			kept := f.state(t, "a")
			delete(f.vec.Fail, tc.vecFail)
			healed, herr := f.reg.DrainVectorRekey(f.ctx, 0, time.Minute)
			got := fmt.Sprintf("%v failed=%d kept=%v healed=%d %v", err, res.Failed, strings.Contains(kept, "entry=true") || tc.oldless != "",
				healed.Moved+healed.Queued, herr)
			if want := "<nil> failed=1 kept=true healed=1 <nil>"; got != want {
				t.Errorf("%s: %s (%s), want %s", tc.name, got, kept, want)
			}
		})
	}
	f := newRekeyFixture(t, []string{"a"})
	reg := core.New(failingRekeyStore{Memory: f.st, fail: "list"}, "t", pubLayer).WithVectorSearch(f.vec, scriptedEmbedder{dim: rekeyDim})
	if _, err := reg.DrainVectorRekey(f.ctx, 0, time.Minute); !errors.Is(err, errRekeyStore) {
		t.Errorf("a pass over an unreadable work list = %v, want the store error", err)
	}
	plain := core.New(f.st, "t", pubLayer).WithVectorSearch(vector.NewMemory(rekeyDim), scriptedEmbedder{dim: rekeyDim})
	if res, err := plain.DrainVectorRekey(f.ctx, 0, time.Minute); err != nil || res != (core.RekeyResult{}) {
		t.Errorf("a backend without old IDs drained %+v, %v", res, err)
	}
}

// Spec: §4.7 (Vectors written before per-layer keys) — every write of a row
// under its new ID deletes the row's entry and old ID; a row without an
// entry keeps the old ID, which another layer's entry may name; each DOMAIN.md
// write deletes the old ID of its layer and path where earlier builds wrote
// one, so a full re-embed of a store an earlier build wrote leaves one vector
// per layer and path; and a failed old-ID delete fails the re-embed.
func TestReleaseOldVectorID_NewerWrites(t *testing.T) {
	f := newRekeyFixture(t, []string{"a", "b"})
	if err := f.st.DeleteVectorRekey(f.ctx, "t", "L", "b", "1.0.0"); err != nil {
		t.Fatal(err)
	}
	for _, layer := range []string{"L", "M"} {
		if err := f.st.PutDomain(f.ctx, store.DomainRecord{TenantID: "t", Layer: layer, Path: "fin",
			Raw: []byte("---\ndescription: finance\n---\n")}, ""); err != nil {
			t.Fatal(err)
		}
		f.vec.PutOld("t", "fin", core.DomainVectorVersion(layer), basis(rekeyDim, 2))
	}
	res, err := f.reg.Reembed(f.ctx, core.ReembedOptions{})
	domainOld := f.vec.HasOld("t", "fin", core.DomainVectorVersion("L")) || f.vec.HasOld("t", "fin", core.DomainVectorVersion("M"))
	got := fmt.Sprintf("%d of %d %v %s domain old=%v", res.Succeeded, res.Total, err, f.state(t, "a", "b"), domainOld)
	want := "4 of 4 <nil> a:new=true,old=false,entry=false b:new=true,old=true,entry=false domain old=false"
	if got != want {
		t.Errorf("re-embed: %s, want %s", got, want)
	}

	kept := newRekeyFixture(t, []string{"a"})
	kept.vec.DomainOld = false
	if err := kept.st.PutDomain(kept.ctx, store.DomainRecord{TenantID: "t", Layer: "L", Path: "fin",
		Raw: []byte("---\ndescription: finance\n---\n")}, ""); err != nil {
		t.Fatal(err)
	}
	kept.vec.PutOld("t", "fin", core.DomainVectorVersion("L"), basis(rekeyDim, 2))
	kept.vec.Fail["delete-old"] = errors.New("backend down")
	failed, err := kept.reg.Reembed(kept.ctx, core.ReembedOptions{})
	if err != nil || len(failed.Failed) != 1 || failed.Failed[0].ArtifactID != "a" ||
		!kept.vec.HasOld("t", "fin", core.DomainVectorVersion("L")) {
		t.Errorf("re-embed with failing old-ID deletes = %+v, %v; want a failed and the DOMAIN.md old ID left on a backend without DOMAIN.md old IDs", failed, err)
	}
}
