package sync

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/attest"
)

// mustLock reads the lock of target, failing the test when it has none.
func mustLock(t *testing.T, target string) *LockFile {
	t.Helper()
	lock, err := ReadLock(target)
	if err != nil || lock == nil {
		t.Fatalf("ReadLock = %v, %v", lock, err)
	}
	return lock
}

// wantVersion2Refusal fails unless err is the delivery_record refusal of a
// version 2 record whose message holds phrase.
func wantVersion2Refusal(t *testing.T, err error, phrase string) {
	t.Helper()
	f, ok := attest.FailureOf(err)
	if !ok || f.Code != attest.CodeRequestMismatch || f.Constraint != attest.ConstraintDeliveryRecord {
		t.Fatalf("err = %v, want request_mismatch (delivery_record)", err)
	}
	if d := f.Details(); d["served"] != 2 || d["required"] != 3 {
		t.Errorf("details = %v, want served 2 and required 3", d)
	}
	if !strings.Contains(err.Error(), phrase) {
		t.Errorf("message %q, want it to say %q", err.Error(), phrase)
	}
}

// Spec: §7.5 (Layer member check) — a version 2 response whose layer member
// names another layer than the manifest entry, as when the registry's rows
// changed between the manifest read and the load, is refused with the
// constraint layer, and so is an empty member, which is present; a response
// that omits the member is accepted under the entry's layer.
// Matrix: §6.10 (materialize.request_mismatch)
func TestRun_LayerMemberCheck(t *testing.T) {
	t.Parallel()
	stub := payInvoiceCopies()
	stub.legacy = true
	stub.loadServing = map[string]string{"finance/ap/pay-invoice": "team-finance"}
	res, err := Run(Options{RegistryPath: stub.start(t), Delivery: neverDelivery, Target: t.TempDir(), AdapterID: "none"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if d := dropOf(t, res, "finance/ap/pay-invoice"); d.Code != attest.CodeRequestMismatch || d.Details["constraint"] != attest.ConstraintLayer {
		t.Errorf("drop %+v, want request_mismatch (layer)", d)
	}
	if got := layersOf(res); !reflect.DeepEqual(got, map[string]string{"finance/close": "team-finance"}) {
		t.Errorf("written = %v, want finance/close alone", got)
	}

	empty := payInvoiceCopies()
	empty.legacy, empty.emptyMember = true, true
	res, err = Run(Options{RegistryPath: empty.start(t), Delivery: neverDelivery, Target: t.TempDir(), AdapterID: "none"})
	if err != nil {
		t.Fatalf("Run with an empty member: %v", err)
	}
	if len(res.Artifacts) != 0 || len(res.Dropped) != 2 {
		t.Fatalf("empty member: artifacts %v dropped %v, want both refused", res.Artifacts, res.Dropped)
	}
	for _, d := range res.Dropped {
		if d.Details["constraint"] != attest.ConstraintLayer {
			t.Errorf("empty member drop %+v, want layer", d)
		}
	}

	omitted := payInvoiceCopies()
	omitted.legacy, omitted.omitMember = true, true
	target := t.TempDir()
	res, err = Run(Options{RegistryPath: omitted.start(t), Delivery: neverDelivery, Target: target, AdapterID: "none"})
	if err != nil || len(res.Dropped) != 0 {
		t.Fatalf("Run without the member = %+v, %v", res, err)
	}
	for _, a := range mustLock(t, target).Artifacts {
		if a.Layer != omitted.serving[a.ID] {
			t.Errorf("lock entry %s layer %q, want the manifest's %q", a.ID, a.Layer, omitted.serving[a.ID])
		}
	}
}

// Spec: §4.7.10 (Layer verification setting), §7.5 — under true an implicit
// layer name refuses the version 2 record too.
// Matrix: §6.10 (materialize.request_mismatch)
func TestRun_ImplicitLayerUnderTrue(t *testing.T) {
	t.Parallel()
	stub := payInvoiceCopies()
	stub.legacy = true
	res, err := Run(Options{RegistryPath: stub.start(t), Delivery: neverDelivery, Target: t.TempDir(), AdapterID: "none",
		LayerVerification: func() (bool, error) { return true, nil }})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(res.Artifacts) != 0 || len(res.Dropped) != 2 {
		t.Fatalf("artifacts %v dropped %v, want every record refused", res.Artifacts, res.Dropped)
	}
	for _, d := range res.Dropped {
		if d.Details["constraint"] != attest.ConstraintDeliveryRecord {
			t.Errorf("drop %+v, want delivery_record", d)
		}
	}
}

// Spec: §7.5 (Record version floor), §7.5.3 — a run that writes an artifact
// from a version 3 record sets the floor; a later run against a registry
// that serves version 2 fails the target before it writes, for an ID the
// target holds and for one it does not, in sync, a watch cycle, and the
// override; a run whose view is empty keeps the floor; and removing the
// top-level member alone lets the next run accept version 2 records.
// Matrix: §6.10 (materialize.request_mismatch)
func TestRun_RecordVersionFloor(t *testing.T) {
	t.Parallel()
	stub := payInvoiceCopies()
	url := stub.start(t)
	target := t.TempDir()
	closeOnly := ScopeFilter{Include: []string{"finance/close"}}
	opts := Options{RegistryPath: url, Delivery: neverDelivery, Target: target, AdapterID: "none", Scope: closeOnly}
	if _, err := Run(opts); err != nil {
		t.Fatalf("version 3 run: %v", err)
	}
	if got := mustLock(t, target).DeliveryRecord; got != 3 {
		t.Fatalf("floor = %d, want 3 after a version 3 record", got)
	}
	empty := opts
	empty.Scope = ScopeFilter{Include: []string{"nothing/**"}}
	if _, err := Run(empty); err != nil {
		t.Fatalf("empty run: %v", err)
	}
	if got := mustLock(t, target).DeliveryRecord; got != 3 {
		t.Fatalf("floor = %d after a run with an empty view, want it kept", got)
	}
	if _, err := Run(opts); err != nil {
		t.Fatalf("version 3 run: %v", err)
	}
	before, err := os.ReadFile(LockFilePath(target))
	if err != nil {
		t.Fatal(err)
	}

	stub.legacy = true
	for name, o := range map[string]Options{
		"held ID":     opts,
		"unheld ID":   {RegistryPath: url, Delivery: neverDelivery, Target: target, AdapterID: "none", Scope: ScopeFilter{Include: []string{"finance/ap/pay-invoice"}}},
		"watch cycle": {RegistryPath: url, Delivery: neverDelivery, Target: target, AdapterID: "none", Scope: closeOnly, PreserveToggles: true, LastSyncedBy: "watch"},
	} {
		_, err := Run(o)
		wantVersion2Refusal(t, err, "version 3 record floor")
		if after, _ := os.ReadFile(LockFilePath(target)); string(after) != string(before) {
			t.Errorf("%s: the refused run rewrote the lock", name)
		}
	}
	_, err = Override(OverrideOptions{Target: target, Add: []string{"finance/ap/pay-invoice"}, RegistryPath: url, AdapterID: "none", Delivery: neverDelivery})
	wantVersion2Refusal(t, err, "version 3 record floor")

	// The operator removes the top-level member; the entries stay.
	lock := mustLock(t, target)
	lock.DeliveryRecord = 0
	if err := WriteLock(target, lock); err != nil {
		t.Fatal(err)
	}
	entries := lockEntriesOf(t, target, "finance/close")
	if _, err := Run(opts); err != nil {
		t.Fatalf("run after removing the floor: %v", err)
	}
	after := mustLock(t, target)
	if after.DeliveryRecord != 0 {
		t.Errorf("floor = %d after a version 2 run, want none", after.DeliveryRecord)
	}
	if got := lockEntriesOf(t, target, "finance/close"); len(got) != len(entries) || got[0].Layer != entries[0].Layer {
		t.Errorf("entries %+v, want %+v", got, entries)
	}
}

// Spec: §7.5 (Record version floor) — within one materialization, a
// version 2 record from the source is refused when the materialization also
// loads a version 3 record from it, whichever arrives first, with the
// in-materialization message, and the target fails before it writes.
// Matrix: §6.10 (materialize.request_mismatch)
func TestRun_InMaterializationVersion2Refused(t *testing.T) {
	t.Parallel()
	// The manifest lists finance/ap/pay-invoice before finance/close.
	for name, v2 := range map[string]string{"version 2 first": "finance/ap/pay-invoice", "version 3 first": "finance/close"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			stub := payInvoiceCopies()
			stub.v2IDs = map[string]bool{v2: true}
			target := t.TempDir()
			_, err := Run(Options{RegistryPath: stub.start(t), Delivery: neverDelivery, Target: target, AdapterID: "none"})
			wantVersion2Refusal(t, err, "served version 3 to other requests of this materialization")
			if entries, _ := os.ReadDir(target); len(entries) != 0 {
				t.Errorf("the refused materialization wrote %v", entries)
			}
		})
	}
}

// Spec: §4.7.10 (Record version negotiation), §7.5.4, §7.5.5 — a qualified
// toggle is named explicitly: a watch cycle and an override of another ID
// replay it and refuse the version 2 record of a registry before 0.8.0,
// keeping the copy the target holds, and a manual sync clears the toggle.
// Matrix: §6.10 (materialize.request_mismatch)
func TestRun_ReplayedQualifiedToggleRefusesVersion2(t *testing.T) {
	t.Parallel()
	stub := payInvoiceCopies()
	stub.legacy = true
	url := stub.start(t)
	target := t.TempDir()
	opts := Options{RegistryPath: url, Delivery: neverDelivery, Target: target, AdapterID: "none"}
	if _, err := Run(opts); err != nil {
		t.Fatalf("Run: %v", err)
	}
	lock := mustLock(t, target)
	lock.Toggles.Add = []LockToggle{{ID: "finance/ap/pay-invoice", Layer: "team-finance"}}
	if err := WriteLock(target, lock); err != nil {
		t.Fatal(err)
	}
	held := lockEntriesOf(t, target, "finance/ap/pay-invoice")
	watch := opts
	watch.PreserveToggles, watch.LastSyncedBy = true, "watch"
	res, err := Run(watch)
	if err != nil {
		t.Fatalf("watch cycle: %v", err)
	}
	if d := dropOf(t, res, "finance/ap/pay-invoice"); d.Details["constraint"] != attest.ConstraintDeliveryRecord || !d.PreviousOutputKept {
		t.Errorf("watch drop %+v, want delivery_record with the previous output kept", d)
	}
	if got := lockEntriesOf(t, target, "finance/ap/pay-invoice"); !reflect.DeepEqual(got, held) {
		t.Errorf("entries after the refusal = %+v, want %+v", got, held)
	}
	over, err := Override(OverrideOptions{Target: target, Remove: []string{"finance/close"}, RegistryPath: url, AdapterID: "none", Delivery: neverDelivery})
	if err != nil {
		t.Fatalf("Override: %v", err)
	}
	if d := dropOf(t, over.Materialized, "finance/ap/pay-invoice"); d.Details["constraint"] != attest.ConstraintDeliveryRecord {
		t.Errorf("override drop %+v, want delivery_record", d)
	}
	if _, err := Run(opts); err != nil {
		t.Fatalf("manual sync: %v", err)
	}
	if got := mustLock(t, target).Toggles; len(got.Add) != 0 || len(got.Remove) != 0 {
		t.Errorf("toggles after a manual sync = %+v, want none", got)
	}
}

// Spec: §7.5, §7.5.5 — an override --add of a bare ID re-materializes
// through the manifest entries, so against a registry before 0.8.0 it
// accepts the version 2 record under the manifest's layer.
func TestOverride_ImplicitLayerAcceptsVersion2(t *testing.T) {
	t.Parallel()
	stub := payInvoiceCopies()
	stub.legacy = true
	url := stub.start(t)
	target := t.TempDir()
	if _, err := Run(Options{RegistryPath: url, Delivery: neverDelivery, Target: target, AdapterID: "none",
		Scope: ScopeFilter{Include: []string{"finance/close"}}}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	res, err := Override(OverrideOptions{Target: target, Add: []string{"finance/ap/pay-invoice"}, RegistryPath: url, AdapterID: "none", Delivery: neverDelivery})
	if err != nil {
		t.Fatalf("Override: %v", err)
	}
	if got := layersOf(res.Materialized); got["finance/ap/pay-invoice"] != "alice-personal" {
		t.Errorf("materialized = %v, want the manifest's alice-personal copy", got)
	}
	if got := mustLock(t, target).DeliveryRecord; got != 0 {
		t.Errorf("floor = %d, want none", got)
	}
}

// Spec: §7.8, §7.5 (Record version floor) — a render names the manifest
// layers implicitly: against a registry before 0.8.0 it renders the version
// 2 records and records no floor; after a render from version 3 records its
// lock records the floor, and a later render that receives version 2 fails
// before it writes.
// Matrix: §6.10 (materialize.request_mismatch)
func TestRender_RecordVersionFloor(t *testing.T) {
	t.Parallel()
	plugins := []PluginFilter{{Name: "p", Include: []string{"finance/**"}}}
	legacy := payInvoiceCopies()
	legacy.legacy = true
	workdir := t.TempDir()
	if _, err := Render(t.Context(), RenderOptions{OutputID: "acme", Registry: legacy.start(t), Workdir: workdir,
		Harnesses: []string{"claude-code"}, Delivery: neverDelivery, Plugins: plugins}); err != nil {
		t.Fatalf("version 2 render: %v", err)
	}
	if got := mustLock(t, workdir).DeliveryRecord; got != 0 {
		t.Errorf("floor = %d after version 2 records, want none", got)
	}

	stub := payInvoiceCopies()
	url := stub.start(t)
	workdir = t.TempDir()
	if _, err := Render(t.Context(), RenderOptions{OutputID: "acme", Registry: url, Workdir: workdir,
		Harnesses: []string{"claude-code"}, Delivery: neverDelivery, Plugins: plugins}); err != nil {
		t.Fatalf("version 3 render: %v", err)
	}
	if got := mustLock(t, workdir).DeliveryRecord; got != 3 {
		t.Fatalf("floor = %d, want 3", got)
	}
	// A render whose plugins select nothing keeps the floor.
	if _, err := Render(t.Context(), RenderOptions{OutputID: "acme", Registry: url, Workdir: workdir,
		Harnesses: []string{"claude-code"}, Delivery: neverDelivery,
		Plugins: []PluginFilter{{Name: "p", Include: []string{"nothing/**"}}}}); err != nil {
		t.Fatalf("empty render: %v", err)
	}
	if got := mustLock(t, workdir).DeliveryRecord; got != 3 {
		t.Fatalf("floor = %d after an empty render, want it kept", got)
	}
	before, _ := os.ReadFile(LockFilePath(workdir))
	stub.legacy = true
	_, err := Render(t.Context(), RenderOptions{OutputID: "acme", Registry: url, Workdir: workdir,
		Harnesses: []string{"claude-code"}, Delivery: neverDelivery, Plugins: plugins})
	wantVersion2Refusal(t, err, "version 3 record floor")
	if after, _ := os.ReadFile(LockFilePath(workdir)); string(after) != string(before) {
		t.Error("the refused render rewrote its lock")
	}
}

// Spec: §7.5.3 (Record version floor) — a filesystem source, which serves
// no delivery record, records no floor, and keeps one a previous lock
// records.
func TestRun_FilesystemSourceFloor(t *testing.T) {
	t.Parallel()
	reg := twoAgentLayer(t)
	target := t.TempDir()
	opts := Options{RegistryPath: reg, Target: target, AdapterID: "none"}
	if _, err := Run(opts); err != nil {
		t.Fatalf("Run: %v", err)
	}
	lock := mustLock(t, target)
	if lock.DeliveryRecord != 0 {
		t.Fatalf("floor = %d, want none from a filesystem source", lock.DeliveryRecord)
	}
	lock.DeliveryRecord = 3
	if err := WriteLock(target, lock); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(opts); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := mustLock(t, target).DeliveryRecord; got != 3 {
		t.Errorf("floor = %d, want the previous lock's floor kept", got)
	}
}

// Spec: §7.5 (Record version floor) — the check passes a materialization
// without version 2 records and one of version 2 records alone.
func TestCheckRecordVersions(t *testing.T) {
	t.Parallel()
	v2 := materialRecord{ID: "a", recordVersion: 2}
	v3 := materialRecord{ID: "b", recordVersion: 3}
	v4 := materialRecord{ID: "d", recordVersion: 4}
	fs := materialRecord{ID: "c"}
	for _, c := range []struct {
		records []materialRecord
		floor   int
		refused bool
	}{
		{[]materialRecord{v3, fs}, 3, false},
		{[]materialRecord{v2, fs}, 0, false},
		{[]materialRecord{v2}, 3, true},
		{[]materialRecord{v3, v2}, 0, true},
		// Spec: §4.7.10 — a version 4 record counts as a version 3 one.
		{[]materialRecord{v4, fs}, 3, false},
		{[]materialRecord{v4, v2}, 0, true},
		{[]materialRecord{v4, v3}, 0, false},
		// Spec: §7.5 (Record version floor) — a floor of 4 refuses every
		// record below version 4, and leaves a filesystem record alone.
		{[]materialRecord{v4, fs}, 4, false},
		{[]materialRecord{v4, v3}, 4, true},
		{[]materialRecord{v2}, 4, true},
	} {
		err := checkRecordVersions(c.records, c.floor)
		var f *attest.Failure
		if got := errors.As(err, &f); got != c.refused {
			t.Errorf("checkRecordVersions(%+v, %v) = %v, want refused %v", c.records, c.floor, err, c.refused)
		}
	}
}

// Spec: §4.7.11 (Request binding), §7.5 — a version 3 record must frame the
// manifest entry's layer, which is named implicitly, under either setting.
// Matrix: §6.10 (materialize.request_mismatch)
func TestRun_ImplicitLayerVersion3OfAnotherLayer(t *testing.T) {
	t.Parallel()
	for _, required := range []bool{false, true} {
		stub := payInvoiceCopies()
		stub.forceLayer = "elsewhere"
		res, err := Run(Options{RegistryPath: stub.start(t), Delivery: neverDelivery, Target: t.TempDir(), AdapterID: "none",
			LayerVerification: func() (bool, error) { return required, nil }})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if len(res.Dropped) != 2 {
			t.Fatalf("required %v: dropped %v, want both records refused", required, res.Dropped)
		}
		for _, d := range res.Dropped {
			if d.Details["constraint"] != attest.ConstraintLayer {
				t.Errorf("required %v: drop %+v, want layer", required, d)
			}
		}
	}
}

// Spec: §4.7.10 (Record version negotiation), §7.5, §7.5.5 — against a
// registry before 0.8.0, a qualified include and a qualified override --add
// name their layer explicitly and refuse the version 2 record with
// delivery_record under the default setting.
// Matrix: §6.10 (materialize.request_mismatch)
func TestRun_ExplicitLayerRefusesVersion2(t *testing.T) {
	t.Parallel()
	stub := payInvoiceCopies()
	stub.legacy = true
	url := stub.start(t)
	target := t.TempDir()
	res, err := Run(Options{RegistryPath: url, Delivery: neverDelivery, Target: target, AdapterID: "none",
		Scope: ScopeFilter{Include: []string{"finance/ap/pay-invoice@layer:team-finance", "finance/close"}}})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if d := dropOf(t, res, "finance/ap/pay-invoice"); d.Details["constraint"] != attest.ConstraintDeliveryRecord {
		t.Errorf("qualified include drop %+v, want delivery_record", d)
	}
	overTarget := t.TempDir()
	if _, err := Run(Options{RegistryPath: url, Delivery: neverDelivery, Target: overTarget, AdapterID: "none",
		Scope: ScopeFilter{Include: []string{"finance/close"}}}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	over, err := Override(OverrideOptions{Target: overTarget, Add: []string{"finance/ap/pay-invoice@layer:team-finance"},
		RegistryPath: url, AdapterID: "none", Delivery: neverDelivery})
	if err != nil {
		t.Fatalf("Override: %v", err)
	}
	if d := dropOf(t, over.Materialized, "finance/ap/pay-invoice"); d.Details["constraint"] != attest.ConstraintDeliveryRecord {
		t.Errorf("qualified --add drop %+v, want delivery_record", d)
	}
}

// Spec: §4.7.10 (Layer verification setting), §7.5.5 — under true the
// override's re-materialization refuses the version 2 record of a manifest
// entry too.
// Matrix: §6.10 (materialize.request_mismatch)
func TestOverride_RefusesVersion2UnderTrue(t *testing.T) {
	t.Parallel()
	stub := payInvoiceCopies()
	stub.legacy = true
	url := stub.start(t)
	target := t.TempDir()
	if _, err := Run(Options{RegistryPath: url, Delivery: neverDelivery, Target: target, AdapterID: "none",
		Scope: ScopeFilter{Include: []string{"finance/close"}}}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	over, err := Override(OverrideOptions{Target: target, Add: []string{"finance/ap/pay-invoice"}, RegistryPath: url, AdapterID: "none",
		Delivery: neverDelivery, LayerVerification: func() (bool, error) { return true, nil }})
	if err != nil {
		t.Fatalf("Override: %v", err)
	}
	if d := dropOf(t, over.Materialized, "finance/ap/pay-invoice"); d.Details["constraint"] != attest.ConstraintDeliveryRecord {
		t.Errorf("drop %+v, want delivery_record", d)
	}
}

// Spec: §7.5.3 (Record version floor), §7.5.4, §7.5.5 — an override and a
// --watch cycle that write an artifact from a version 3 record write the
// floor into a lock that recorded none.
func TestOverrideAndWatch_WriteTheFloor(t *testing.T) {
	t.Parallel()
	stub := payInvoiceCopies()
	url := stub.start(t)
	clear := func(target string) {
		t.Helper()
		lock := mustLock(t, target)
		lock.DeliveryRecord = 0
		if err := WriteLock(target, lock); err != nil {
			t.Fatal(err)
		}
	}
	base := Options{RegistryPath: url, Delivery: neverDelivery, AdapterID: "none", Scope: ScopeFilter{Include: []string{"finance/close"}}}

	overTarget := t.TempDir()
	o := base
	o.Target = overTarget
	if _, err := Run(o); err != nil {
		t.Fatalf("Run: %v", err)
	}
	clear(overTarget)
	if _, err := Override(OverrideOptions{Target: overTarget, Add: []string{"finance/ap/pay-invoice"}, RegistryPath: url, AdapterID: "none", Delivery: neverDelivery}); err != nil {
		t.Fatalf("Override: %v", err)
	}
	if got := mustLock(t, overTarget).DeliveryRecord; got != 3 {
		t.Errorf("floor after the override = %d, want 3", got)
	}

	watchTarget := t.TempDir()
	w := base
	w.Target = watchTarget
	if _, err := Run(w); err != nil {
		t.Fatalf("Run: %v", err)
	}
	clear(watchTarget)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	events, err := Watch(ctx, WatchOptions{Sync: w})
	if err != nil {
		t.Fatalf("Watch: %v", err)
	}
	first := <-events
	cancel()
	if first.Err != nil {
		t.Fatalf("watch cycle: %v", first.Err)
	}
	if got := mustLock(t, watchTarget); got.DeliveryRecord != 3 || got.LastSyncedBy != "watch" {
		t.Errorf("lock after the watch cycle = floor %d, by %q; want 3 and watch", got.DeliveryRecord, got.LastSyncedBy)
	}
}
