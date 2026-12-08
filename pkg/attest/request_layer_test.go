package attest_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/lennylabs/podium/pkg/attest"
	"github.com/lennylabs/podium/pkg/version"
)

// Spec: §4.7.11 (Request binding), §4.7.10 (Record version negotiation,
// Layer verification setting) — a request that names a layer, and any
// request of a consumer whose layer verification setting is true, refuses a
// version 2 record with the constraint delivery_record, details served 2
// and required 3, and a message naming a release before 0.8.0. A request
// that names a layer refuses a version 3 record of another layer with the
// constraint layer. A request that names none under the default setting
// accepts either version, of any layer.
// Matrix: §6.10 (materialize.request_mismatch)
func TestBindRequest_Layer(t *testing.T) {
	t.Parallel()
	v2 := version.DeliveryRecord{ID: "a", Version: "1.0.0"}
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
		{"named layer, version 2", attest.Request{ID: "a", Layer: "team-finance"}, v2, attest.ConstraintDeliveryRecord},
		{"required, version 2", attest.Request{ID: "a", RequireLayerVerification: true}, v2, attest.ConstraintDeliveryRecord},
		{"named layer, other layer", attest.Request{ID: "a", Layer: "team-finance"}, v3("alice-personal"), attest.ConstraintLayer},
		{"named layer, empty layer", attest.Request{ID: "a", Layer: "team-finance"}, v3(""), attest.ConstraintLayer},
		{"named layer, same layer", attest.Request{ID: "a", Layer: "team-finance"}, v3("team-finance"), ""},
		{"required, version 3", attest.Request{ID: "a", RequireLayerVerification: true}, v3("org-defaults"), ""},
		{"default, version 2", attest.Request{ID: "a"}, v2, ""},
		{"default, version 3", attest.Request{ID: "a"}, v3("alice-personal"), ""},
		// Spec: §4.7.10 — every version 3 rule applies to version 4, so a
		// version 4 record with a substituted layer is refused as well.
		{"named layer, version 4 of another layer", attest.Request{ID: "a", Layer: "team-finance"}, v4("alice-personal"), attest.ConstraintLayer},
		{"named layer, version 4 of the same layer", attest.Request{ID: "a", Layer: "team-finance"}, v4("team-finance"), ""},
		{"required, version 4", attest.Request{ID: "a", RequireLayerVerification: true}, v4("org-defaults"), ""},
		{"implicit layer, version 4 of another layer", attest.Request{ID: "a", Layer: "team", ImplicitLayer: true}, v4("other"), attest.ConstraintLayer},
		{"id before layer", attest.Request{ID: "b", Layer: "team-finance"}, v2, attest.ConstraintID},
		{"pin before layer", attest.Request{ID: "a", Pin: "2.x", Layer: "team-finance"}, v2, attest.ConstraintVersion},
	} {
		err := attest.BindRequest(c.req, c.rec)
		if c.constraint == "" {
			if err != nil {
				t.Errorf("%s: err = %v, want nil", c.name, err)
			}
			continue
		}
		wantFailure(t, err, attest.CodeRequestMismatch, c.constraint)
		f, _ := attest.FailureOf(err)
		if c.constraint != attest.ConstraintDeliveryRecord {
			if f.Details() != nil {
				t.Errorf("%s: details = %v, want none", c.name, f.Details())
			}
			continue
		}
		want := map[string]any{"served": 2, "required": 3}
		if got := f.Details(); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: details = %v, want %v", c.name, got, want)
		}
		if !strings.Contains(f.Error(), "before 0.8.0") || !strings.Contains(f.Error(), "removed the request header") {
			t.Errorf("%s: message %q does not name both causes of a version 2 record", c.name, f.Error())
		}
	}
}

// Spec: §4.7.11 (Request binding), §4.7.10 (Record version negotiation) — a
// layer named implicitly, the layer of a sync-manifest entry, accepts a
// version 2 record under the default setting and refuses it under true; a
// version 3 record must still frame that layer.
// Matrix: §6.10 (materialize.request_mismatch)
func TestBindRequest_ImplicitLayer(t *testing.T) {
	t.Parallel()
	v2 := version.DeliveryRecord{ID: "team/x", RecordVersion: version.DeliveryRecordV2}
	v3 := version.DeliveryRecord{ID: "team/x", RecordVersion: version.DeliveryRecordV3, Layer: "other"}
	implicit := attest.Request{ID: "team/x", Layer: "team", ImplicitLayer: true}
	if err := attest.BindRequest(implicit, v2); err != nil {
		t.Errorf("implicit name, version 2 = %v, want accepted", err)
	}
	if implicit.RequiresRecordV3() {
		t.Error("an implicit name requires version 3 under the default setting")
	}
	strict := implicit
	strict.RequireLayerVerification = true
	if f, ok := attest.FailureOf(attest.BindRequest(strict, v2)); !ok || f.Constraint != attest.ConstraintDeliveryRecord {
		t.Errorf("implicit name under true = %v, want delivery_record", f)
	}
	if f, ok := attest.FailureOf(attest.BindRequest(implicit, v3)); !ok || f.Constraint != attest.ConstraintLayer {
		t.Errorf("implicit name, version 3 of another layer = %v, want layer", f)
	}
}

// Spec: §4.7.11 (Batch entries) — the requested layer of a batch entry is
// the layer_pins value of its ID, and the setting applies to every entry.
// Matrix: §6.10 (materialize.request_mismatch)
func TestBindBatch_LayerPins(t *testing.T) {
	t.Parallel()
	ok := func(id string, rv int, layer string) version.BatchEntry {
		return version.BatchEntry{Status: "ok", Served: version.Served{Record: version.DeliveryRecord{
			ID: id, Version: "1.0.0", RecordVersion: rv, Layer: layer}}}
	}
	entries := []version.BatchEntry{ok("a", 2, ""), ok("b", 3, "team-finance"), ok("c", 3, "org-defaults"), ok("d", 2, "")}
	errs := attest.BindBatch(attest.BatchRequest{
		IDs:       []string{"a", "b", "c", "d"},
		LayerPins: map[string]string{"b": "team-finance", "c": "team-finance", "d": "team-finance"},
	}, entries)
	if errs[0] != nil || errs[1] != nil {
		t.Errorf("errs[0:2] = %v, want nil", errs[:2])
	}
	wantFailure(t, errs[2], attest.CodeRequestMismatch, attest.ConstraintLayer)
	wantFailure(t, errs[3], attest.CodeRequestMismatch, attest.ConstraintDeliveryRecord)
	errs = attest.BindBatch(attest.BatchRequest{IDs: []string{"a", "b"}, RequireLayerVerification: true}, entries[:2])
	wantFailure(t, errs[0], attest.CodeRequestMismatch, attest.ConstraintDeliveryRecord)
	if errs[1] != nil {
		t.Errorf("errs[1] = %v, want nil", errs[1])
	}
}
