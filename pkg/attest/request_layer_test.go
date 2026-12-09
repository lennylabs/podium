package attest_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/version"
)

// Spec: §4.7.11 (Request binding), §4.7.10 (Record version negotiation) — a
// request that names a layer, explicitly or implicitly, refuses a record of
// another layer with the constraint layer, version 3 and version 4 alike; a
// request that names none accepts a record of any layer; the ID and the pin
// are compared before the layer.
// Matrix: §6.10 (materialize.request_mismatch)
func TestBindRequest_Layer(t *testing.T) {
	t.Parallel()
	v3 := func(layer string) version.DeliveryRecord {
		return version.DeliveryRecord{ID: "a", Version: "1.0.0", RecordVersion: version.DeliveryRecordV3, Layer: layer}
	}
	v4 := func(layer string) version.DeliveryRecord {
		return version.DeliveryRecord{ID: "a", Version: "1.0.0", RecordVersion: version.DeliveryRecordV4, Layer: layer}
	}
	for _, c := range []struct {
		name       string
		req        attest.Request
		rec        version.DeliveryRecord
		constraint string
	}{
		{"named layer, other layer", attest.Request{ID: "a", Layer: "team-finance"}, v3("alice-personal"), attest.ConstraintLayer},
		{"named layer, empty layer", attest.Request{ID: "a", Layer: "team-finance"}, v3(""), attest.ConstraintLayer},
		{"named layer, same layer", attest.Request{ID: "a", Layer: "team-finance"}, v3("team-finance"), ""},
		{"no layer, version 3", attest.Request{ID: "a"}, v3("alice-personal"), ""},
		{"no layer, version 4", attest.Request{ID: "a"}, v4("org-defaults"), ""},
		// Spec: §4.7.10 — every version 3 rule applies to version 4, so a
		// version 4 record with a substituted layer is refused as well.
		{"named layer, version 4 of another layer", attest.Request{ID: "a", Layer: "team-finance"}, v4("alice-personal"), attest.ConstraintLayer},
		{"named layer, version 4 of the same layer", attest.Request{ID: "a", Layer: "team-finance"}, v4("team-finance"), ""},
		{"id before layer", attest.Request{ID: "b", Layer: "team-finance"}, v3("other"), attest.ConstraintID},
		{"pin before layer", attest.Request{ID: "a", Pin: "2.x", Layer: "team-finance"}, v3("other"), attest.ConstraintVersion},
	} {
		err := attest.BindRequest(c.req, c.rec)
		if c.constraint == "" {
			if err != nil {
				t.Errorf("%s: err = %v, want nil", c.name, err)
			}
			continue
		}
		wantFailure(t, err, attest.CodeRequestMismatch, c.constraint)
		if f, _ := attest.FailureOf(err); f.Details() != nil {
			t.Errorf("%s: details = %v, want none", c.name, f.Details())
		}
	}
}

// Spec: §4.7.10 (Verification procedure step 2), §6.10 — a version 2 record
// reaches a consumer as a decoding refusal, which ServedRecordFailure turns
// into materialize.request_mismatch with the constraint delivery_record,
// details served 2 and required 3, and a message naming both causes; every
// other error passes through unchanged.
// Matrix: §6.10 (materialize.request_mismatch)
func TestServedRecordFailure(t *testing.T) {
	t.Parallel()
	_, perr := version.ParseLoadResponse([]byte(`{"id":"a"}`))
	err := attest.ServedRecordFailure(perr)
	wantFailure(t, err, attest.CodeRequestMismatch, attest.ConstraintDeliveryRecord)
	f, _ := attest.FailureOf(err)
	if want := map[string]any{"served": 2, "required": 3}; !reflect.DeepEqual(f.Details(), want) {
		t.Errorf("details = %v, want %v", f.Details(), want)
	}
	if !strings.Contains(f.Error(), "before 0.8.0") || !strings.Contains(f.Error(), "removed the request header") {
		t.Errorf("message %q does not name both causes of a version 2 record", f.Error())
	}
	other := errors.New("x")
	if got := attest.ServedRecordFailure(other); got != other {
		t.Errorf("ServedRecordFailure(other) = %v, want it unchanged", got)
	}
}

// Spec: §4.7.11 (Batch entries) — the requested layer of a batch entry is
// the layer_pins value of its ID.
// Matrix: §6.10 (materialize.request_mismatch)
func TestBindBatch_LayerPins(t *testing.T) {
	t.Parallel()
	ok := func(id string, layer string) version.BatchEntry {
		return version.BatchEntry{Status: "ok", Served: version.Served{Record: version.DeliveryRecord{
			ID: id, Version: "1.0.0", RecordVersion: version.DeliveryRecordV3, Layer: layer}}}
	}
	entries := []version.BatchEntry{ok("a", "alice-personal"), ok("b", "team-finance"), ok("c", "org-defaults")}
	errs := attest.BindBatch(attest.BatchRequest{
		IDs:       []string{"a", "b", "c"},
		LayerPins: map[string]string{"b": "team-finance", "c": "team-finance"},
	}, entries)
	if errs[0] != nil || errs[1] != nil {
		t.Errorf("errs[0:2] = %v, want nil", errs[:2])
	}
	wantFailure(t, errs[2], attest.CodeRequestMismatch, attest.ConstraintLayer)
}
