package sync

import (
	"context"
	"errors"
	"os"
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

// Spec: §7.5 (Record version floor), §7.5.3, §4.7.10 (Verification
// procedure step 2) — a run that writes an artifact from a version 3 record
// sets the floor, and a run whose view is empty keeps it; a later run against
// a registry that serves version 2 fails the target before it writes, for an
// ID the target holds and for one it does not, in sync, a watch cycle, and
// the override, and it still does after the operator removes the floor.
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
		wantVersion2Refusal(t, err, "before 0.8.0")
		if after, _ := os.ReadFile(LockFilePath(target)); string(after) != string(before) {
			t.Errorf("%s: the refused run rewrote the lock", name)
		}
	}
	_, err = Override(OverrideOptions{Target: target, Add: []string{"finance/ap/pay-invoice"}, RegistryPath: url, AdapterID: "none", Delivery: neverDelivery})
	wantVersion2Refusal(t, err, "before 0.8.0")

	// Removing the floor does not make this release accept version 2.
	lock := mustLock(t, target)
	lock.DeliveryRecord = 0
	if err := WriteLock(target, lock); err != nil {
		t.Fatal(err)
	}
	_, err = Run(opts)
	wantVersion2Refusal(t, err, "before 0.8.0")
}

// Spec: §4.7.10 (Verification procedure step 2), §7.5 — a version 2 record
// among version 3 records of one materialization, as a party on the path
// that removes the header from some requests to a 0.8.0 registry produces,
// fails the target before it writes, whichever arrives first.
// Matrix: §6.10 (materialize.request_mismatch)
func TestRun_Version2AmongVersion3Refused(t *testing.T) {
	t.Parallel()
	// The manifest lists finance/ap/pay-invoice before finance/close.
	for name, v2 := range map[string]string{"version 2 first": "finance/ap/pay-invoice", "version 3 first": "finance/close"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			stub := payInvoiceCopies()
			stub.v2IDs = map[string]bool{v2: true}
			target := t.TempDir()
			_, err := Run(Options{RegistryPath: stub.start(t), Delivery: neverDelivery, Target: target, AdapterID: "none"})
			wantVersion2Refusal(t, err, "removed the request header")
			if entries, _ := os.ReadDir(target); len(entries) != 0 {
				t.Errorf("the refused materialization wrote %v", entries)
			}
		})
	}
}

// Spec: §7.8, §7.5 (Record version floor) — a render refuses the version 2
// records of a registry before 0.8.0 and writes nothing; after a render from
// version 3 records its lock records the floor, an empty render keeps it, and
// a later render that receives version 2 fails before it writes.
// Matrix: §6.10 (materialize.request_mismatch)
func TestRender_RecordVersionFloor(t *testing.T) {
	t.Parallel()
	plugins := []PluginFilter{{Name: "p", Include: []string{"finance/**"}}}
	legacy := payInvoiceCopies()
	legacy.legacy = true
	workdir := t.TempDir()
	_, err := Render(t.Context(), RenderOptions{OutputID: "acme", Registry: legacy.start(t), Workdir: workdir,
		Harnesses: []string{"claude-code"}, Delivery: neverDelivery, Plugins: plugins})
	wantVersion2Refusal(t, err, "before 0.8.0")
	if _, err := os.Stat(LockFilePath(workdir)); !os.IsNotExist(err) {
		t.Errorf("the refused render wrote a lock: %v", err)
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
	_, err = Render(t.Context(), RenderOptions{OutputID: "acme", Registry: url, Workdir: workdir,
		Harnesses: []string{"claude-code"}, Delivery: neverDelivery, Plugins: plugins})
	wantVersion2Refusal(t, err, "before 0.8.0")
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

// Spec: §7.5 (Record version floor) — the check refuses a record below the
// floor the lock records and leaves a filesystem record alone; with no floor
// it refuses nothing.
// Matrix: §6.10 (materialize.request_mismatch)
func TestCheckRecordVersions(t *testing.T) {
	t.Parallel()
	v3 := materialRecord{ID: "b", recordVersion: 3}
	v4 := materialRecord{ID: "d", recordVersion: 4}
	fs := materialRecord{ID: "c"}
	for _, c := range []struct {
		records []materialRecord
		floor   int
		refused bool
	}{
		{[]materialRecord{v3, fs}, 0, false},
		{[]materialRecord{v3, fs}, 3, false},
		{[]materialRecord{v4, fs}, 3, false},
		{[]materialRecord{v4, v3}, 3, false},
		{[]materialRecord{v4, fs}, 4, false},
		{[]materialRecord{v4, v3}, 4, true},
		{[]materialRecord{fs}, 4, false},
	} {
		err := checkRecordVersions(c.records, c.floor)
		var f *attest.Failure
		if got := errors.As(err, &f); got != c.refused {
			t.Errorf("checkRecordVersions(%+v, %v) = %v, want refused %v", c.records, c.floor, err, c.refused)
		}
		if c.refused && (f.Details()["served"] != 3 || f.Details()["required"] != 4 || !strings.Contains(err.Error(), "version 4 record floor")) {
			t.Errorf("refusal = %v, details %v", err, f.Details())
		}
	}
}

// Spec: §4.7.11 (Request binding), §7.5 — a version 3 record must frame the
// manifest entry's layer, which is named implicitly.
// Matrix: §6.10 (materialize.request_mismatch)
func TestRun_ImplicitLayerVersion3OfAnotherLayer(t *testing.T) {
	t.Parallel()
	stub := payInvoiceCopies()
	stub.forceLayer = "elsewhere"
	res, err := Run(Options{RegistryPath: stub.start(t), Delivery: neverDelivery, Target: t.TempDir(), AdapterID: "none"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(res.Dropped) != 2 {
		t.Fatalf("dropped %v, want both records refused", res.Dropped)
	}
	for _, d := range res.Dropped {
		if d.Details["constraint"] != attest.ConstraintLayer {
			t.Errorf("drop %+v, want layer", d)
		}
	}
}

// Spec: §4.7.10 (Record version negotiation), §7.5, §7.5.5 — against a
// registry before 0.8.0, a qualified include and a qualified override --add
// refuse the version 2 record with delivery_record, as every load does.
// Matrix: §6.10 (materialize.request_mismatch)
func TestRun_ExplicitLayerRefusesVersion2(t *testing.T) {
	t.Parallel()
	stub := payInvoiceCopies()
	url := stub.start(t)
	stub.legacy = true
	_, err := Run(Options{RegistryPath: url, Delivery: neverDelivery, Target: t.TempDir(), AdapterID: "none",
		Scope: ScopeFilter{Include: []string{"finance/ap/pay-invoice@layer:team-finance"}}})
	wantVersion2Refusal(t, err, "before 0.8.0")
	stub.legacy = false
	overTarget := t.TempDir()
	if _, err := Run(Options{RegistryPath: url, Delivery: neverDelivery, Target: overTarget, AdapterID: "none",
		Scope: ScopeFilter{Include: []string{"finance/close"}}}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	stub.legacy = true
	_, err = Override(OverrideOptions{Target: overTarget, Add: []string{"finance/ap/pay-invoice@layer:team-finance"},
		RegistryPath: url, AdapterID: "none", Delivery: neverDelivery})
	wantVersion2Refusal(t, err, "before 0.8.0")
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
