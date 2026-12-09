package sync

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/version"
)

// countedStub serves stub behind a handler that counts every request.
func countedStub(t *testing.T, stub *copiesStub) (string, *atomic.Int64) {
	t.Helper()
	var n atomic.Int64
	h := stub.handler(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, &n
}

// writeLaterFloor writes a lock to target whose top-level delivery_record is
// floor and returns its bytes.
func writeLaterFloor(t *testing.T, target string, floor int) []byte {
	t.Helper()
	if err := os.MkdirAll(target+"/.podium", 0o755); err != nil {
		t.Fatal(err)
	}
	lock := "version: 2\nprofile: null\ndelivery_record: " + strconv.Itoa(floor) + "\n"
	if err := os.WriteFile(LockFilePath(target), []byte(lock), 0o644); err != nil {
		t.Fatal(err)
	}
	return []byte(lock)
}

// wantLaterFloorRefusal fails unless err is the record version refusal of a
// lock floor of served.
func wantLaterFloorRefusal(t *testing.T, err error, served int) {
	t.Helper()
	var rv *version.RecordVersionUnsupportedError
	if !errors.As(err, &rv) || rv.Served != served {
		t.Fatalf("err = %v, want a record version %d refusal", err, served)
	}
	if !strings.Contains(err.Error(), version.CodeRecordVersionUnsupported+": The registry served delivery record version "+strconv.Itoa(served)) {
		t.Errorf("error text %q does not carry the code and the message", err)
	}
	if d := rv.Details(); d["served"] != served || d["implemented"] != version.DeliveryRecordImplemented {
		t.Errorf("details = %v", d)
	}
}

// Spec: §7.5.3 (Record version floor), §7.5, §6.10 — a lock whose
// delivery_record names a version above the one this client implements is a
// floor a later release recorded: a server-source sync, a watch cycle, a
// filesystem-source sync, an override, the checklist view of the
// interactive override, and a render refuse the target with
// materialize.record_version_unsupported before any request, and leave the
// lock and the target as they were.
// Matrix: §6.10 (materialize.record_version_unsupported)
func TestLockFloorAboveImplemented_Refused(t *testing.T) {
	t.Parallel()
	for _, floor := range []int{version.DeliveryRecordImplemented + 1, version.DeliveryRecordMax} {
		t.Run(strconv.Itoa(floor), func(t *testing.T) {
			t.Parallel()
			url, requests := countedStub(t, payInvoiceCopies())
			check := func(name, target string, before []byte, err error) {
				t.Helper()
				wantLaterFloorRefusal(t, err, floor)
				if after, _ := os.ReadFile(LockFilePath(target)); string(after) != string(before) {
					t.Errorf("%s: the refused run changed the lock to %s", name, after)
				}
				if entries, _ := os.ReadDir(target); len(entries) != 1 {
					t.Errorf("%s: the refused run wrote %v beside .podium", name, entries)
				}
			}
			for name, o := range map[string]Options{
				"sync":       {RegistryPath: url, Delivery: neverDelivery, AdapterID: "none"},
				"watch":      {RegistryPath: url, Delivery: neverDelivery, AdapterID: "none", PreserveToggles: true, LastSyncedBy: "watch"},
				"filesystem": {RegistryPath: twoAgentLayer(t), AdapterID: "none"},
			} {
				o.Target = t.TempDir()
				before := writeLaterFloor(t, o.Target, floor)
				_, err := Run(o)
				check(name, o.Target, before, err)
			}

			target := t.TempDir()
			before := writeLaterFloor(t, target, floor)
			_, err := Override(OverrideOptions{Target: target, Add: []string{"finance/ap/pay-invoice"}, RegistryPath: url, AdapterID: "none", Delivery: neverDelivery})
			check("override", target, before, err)

			// The interactive override resolves its checklist view first.
			viewTarget := t.TempDir()
			before = writeLaterFloor(t, viewTarget, floor)
			_, err = ResolveEffectiveView(Options{RegistryPath: url, Target: viewTarget, AdapterID: "none", Delivery: neverDelivery})
			check("interactive override view", viewTarget, before, err)

			workdir := t.TempDir()
			before = writeLaterFloor(t, workdir, floor)
			_, err = Render(t.Context(), RenderOptions{OutputID: "acme", Registry: url, Workdir: workdir,
				Harnesses: []string{"claude-code"}, Delivery: neverDelivery,
				Plugins: []PluginFilter{{Name: "p", Include: []string{"finance/**"}}}})
			check("render", workdir, before, err)

			if n := requests.Load(); n != 0 {
				t.Errorf("the refused runs sent %d requests, want none", n)
			}
		})
	}
}

// Spec: §7.5.3 (Record version floor) — a lock value below 3 records no
// floor: the run refuses none of its version 3 records, and the next write of
// the lock replaces the value with the floor 3 those records set, as for a
// lock that records none.
func TestLockFloorBelowThree_RecordsNoFloor(t *testing.T) {
	t.Parallel()
	stub := payInvoiceCopies()
	url := stub.start(t)
	for _, floor := range []int{0, 2, -1} {
		target := t.TempDir()
		writeLaterFloor(t, target, floor)
		if _, err := Run(Options{RegistryPath: url, Delivery: neverDelivery, Target: target, AdapterID: "none"}); err != nil {
			t.Fatalf("floor %d: Run = %v, want the version 3 records accepted", floor, err)
		}
		if got := mustLock(t, target).DeliveryRecord; got != 3 {
			t.Errorf("floor %d: lock records %d, want 3", floor, got)
		}
	}
}

// Spec: §7.5.3 (Record version floor) — every write of the lock replaces a
// value below 3, so a toggle-only override and save-as record no floor for 2
// or -1, and save-as keeps 3 and a floor above 3 that it cannot honor.
func TestWriteLock_ReplacesValuesBelowThree(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		floor, want int
	}{{2, 0}, {-1, 0}, {3, 3}, {4, 4}} {
		if c.floor <= 3 {
			target := t.TempDir()
			writeLaterFloor(t, target, c.floor)
			if _, err := Override(OverrideOptions{Target: target, Add: []string{"team/x"}}); err != nil {
				t.Fatalf("floor %d: Override = %v", c.floor, err)
			}
			if got := mustLock(t, target).DeliveryRecord; got != c.want {
				t.Errorf("floor %d: toggle-only override wrote %d, want %d", c.floor, got, c.want)
			}
		}
		target := t.TempDir()
		writeLaterFloor(t, target, c.floor)
		if _, err := SaveAs(SaveAsOptions{Target: target, Profile: "p"}); err != nil {
			t.Fatalf("floor %d: SaveAs = %v", c.floor, err)
		}
		if got := mustLock(t, target).DeliveryRecord; got != c.want {
			t.Errorf("floor %d: save-as wrote %d, want %d", c.floor, got, c.want)
		}
	}
}

// Spec: §7.5 (Record version floor), §7.5.3 (Record version floor) — a lock
// floor from 3 to the highest record version this build implements is
// applied as written: a floor of 4 refuses a version 3 record with
// materialize.request_mismatch, details.served 3, and details.required 4,
// writes nothing, and accepts a version 4 record, whose run keeps the floor
// of 4 in the lock it writes. A run that writes from a version 4 record into
// a target whose lock records no floor writes delivery_record: 3.
// Matrix: §6.10 (materialize.request_mismatch)
func TestLockFloorFour_AppliedAsWritten(t *testing.T) {
	t.Parallel()
	url := payInvoiceCopies().start(t)
	target := t.TempDir()
	before := writeLaterFloor(t, target, 4)
	_, err := Run(Options{RegistryPath: url, Target: target, Delivery: neverDelivery, AdapterID: "none"})
	var f *attest.Failure
	if !errors.As(err, &f) || f.Constraint != attest.ConstraintDeliveryRecord ||
		f.Details()["served"] != version.DeliveryRecordV3 || f.Details()["required"] != 4 ||
		!strings.Contains(err.Error(), "a version 4 record floor (delivery_record: 4)") {
		t.Fatalf("Run under a floor of 4 = %v, want the record floor refusal of a version 3 record", err)
	}
	if after, _ := os.ReadFile(LockFilePath(target)); string(after) != string(before) {
		t.Errorf("the refused run changed the lock to %s", after)
	}

	v4 := payInvoiceCopies()
	v4.v4 = true
	url4 := v4.start(t)
	if _, err := Run(Options{RegistryPath: url4, Target: target, Delivery: neverDelivery, AdapterID: "none"}); err != nil {
		t.Fatalf("Run of version 4 records under a floor of 4: %v", err)
	}
	if got := mustLock(t, target).DeliveryRecord; got != 4 {
		t.Errorf("floor = %d, want the previous lock's floor of 4 kept", got)
	}

	fresh := t.TempDir()
	if _, err := Run(Options{RegistryPath: url4, Target: fresh, Delivery: neverDelivery, AdapterID: "none"}); err != nil {
		t.Fatalf("Run of version 4 records: %v", err)
	}
	if got := mustLock(t, fresh).DeliveryRecord; got != version.DeliveryRecordV3 {
		t.Errorf("floor = %d, want 3 after a run that wrote from version 4 records", got)
	}
}
