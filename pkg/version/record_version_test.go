package version

import (
	"errors"
	"strings"
	"testing"
)

// Spec: §4.7.10 (Verification procedure step 2), §6.10 — a body whose
// delivery_record names an integer above 4 and at most 2147483647 is refused
// with a RecordVersionUnsupportedError, before any other member is read,
// whose message, details, remedy, and retryable flag are the §6.10 values;
// every other unexpected value is a malformed record.
func TestParseLoadResponse_RecordVersionUnsupported(t *testing.T) {
	t.Parallel()
	for member, served := range map[string]int{"5": 5, "5.0": 5, "5e0": 5, "17": 17, "2147483647": 2147483647} {
		// The version member has the wrong type, so a parser that read it
		// before delivery_record would refuse the body as malformed.
		_, err := ParseLoadResponse([]byte(`{"version":5,"delivery_record":` + member + `}`))
		var rv *RecordVersionUnsupportedError
		if !errors.As(err, &rv) || rv.Served != served {
			t.Fatalf("delivery_record %s: err = %v, want a record version %d refusal", member, err, served)
		}
		if errors.Is(err, ErrMalformedRecord) {
			t.Errorf("delivery_record %s: the refusal wraps ErrMalformedRecord", member)
		}
	}
	for _, member := range []string{"0", "2", "-4", "4.5", "2147483648", "1e300", `"4"`, `"5"`, "true", "[4]"} {
		_, err := ParseLoadResponse([]byte(`{"delivery_record":` + member + `}`))
		var rv *RecordVersionUnsupportedError
		if errors.As(err, &rv) || !errors.Is(err, ErrMalformedRecord) {
			t.Errorf("delivery_record %s: err = %v, want a malformed record", member, err)
		}
	}
	rv := &RecordVersionUnsupportedError{Served: 5}
	want := "The registry served delivery record version 5, which this release of the Podium client does not implement; update the client."
	if rv.Message() != want || rv.Error() != CodeRecordVersionUnsupported+": "+want {
		t.Errorf("message = %q, error = %q", rv.Message(), rv.Error())
	}
	if d := rv.Details(); d["served"] != 5 || d["implemented"] != DeliveryRecordV4 || len(d) != 2 {
		t.Errorf("details = %v", d)
	}
	if rv.Retryable() || !strings.Contains(rv.SuggestedAction(), "delivery record version 5") {
		t.Errorf("retryable %v, suggested action %q", rv.Retryable(), rv.SuggestedAction())
	}
}

// Spec: §4.7.10 (Record version negotiation, Verification procedure step 2),
// §6.10 — a body or batch entry whose delivery_record is absent or null is a
// version 2 record, refused with a Version2RecordError before any other
// member is read, whatever those members hold, and the error leads with the
// code and constraint of the refusal.
func TestParseLoadResponse_RefusesVersion2(t *testing.T) {
	t.Parallel()
	for _, body := range []string{
		`{"id":"a","delivery_hash":"sha256:x"}`,
		`{"id":"a","delivery_record":null,"layer":"team","content_digest":"sha384:x"}`,
		`{"id":1,"resources":"not an object"}`,
	} {
		_, err := ParseLoadResponse([]byte(body))
		var v2 *Version2RecordError
		if !errors.As(err, &v2) || errors.Is(err, ErrMalformedRecord) {
			t.Errorf("ParseLoadResponse(%s) = %v, want a Version2RecordError", body, err)
		}
	}
	if got := (&Version2RecordError{}).Error(); !strings.HasPrefix(got, "materialize.request_mismatch (delivery_record): ") || !strings.Contains(got, "0.8.0") {
		t.Errorf("error text = %q", got)
	}
	entries, err := ParseBatchResponse([]byte(`[{"id":"a","status":"ok"},{"id":"b","status":"error"}]`))
	var v2 *Version2RecordError
	if err != nil || len(entries) != 2 || !errors.As(entries[0].Err, &v2) || entries[1].Err != nil {
		t.Errorf("batch = %v, %v; want a Version2RecordError for the ok entry only", entries, err)
	}
}

// Spec: §7.6.2, §4.7.10 (Verification procedure step 2) — a batch entry of a
// later record version carries the refusal, and the other entries decode.
func TestParseBatchResponse_RecordVersionUnsupported(t *testing.T) {
	t.Parallel()
	entries, err := ParseBatchResponse([]byte(`[{"id":"a","status":"ok","delivery_record":5},{"id":"b","status":"ok","delivery_record":3,"delivery_hash":"sha384:x"}]`))
	if err != nil || len(entries) != 2 {
		t.Fatalf("ParseBatchResponse = %v, %v", entries, err)
	}
	var rv *RecordVersionUnsupportedError
	if !errors.As(entries[0].Err, &rv) || rv.Served != 5 || entries[1].Err != nil {
		t.Errorf("entry errors = %v, %v; want a record version refusal and none", entries[0].Err, entries[1].Err)
	}
}

// Spec: §4.7.10 (Record version negotiation, Verification procedure step 2)
// — a body whose delivery_record is the number 4 is a version 4 record, which
// reads the layer and the content digest as a version 3 record does.
func TestParseLoadResponse_Version4(t *testing.T) {
	t.Parallel()
	for _, member := range []string{"4", "4.0", "4e0"} {
		s, err := ParseLoadResponse([]byte(`{"delivery_record":` + member + `,"layer":"team","content_digest":"sha384:ab"}`))
		if err != nil {
			t.Fatalf("delivery_record %s: %v", member, err)
		}
		if s.Record.RecordVersion != DeliveryRecordV4 || s.Record.Layer != "team" || s.Record.ContentDigest != "sha384:ab" {
			t.Errorf("delivery_record %s: record = %+v", member, s.Record)
		}
	}
}

// Spec: §4.7.10, §7.2 (Delivery record version) — an ML-DSA-87 registry
// serves version 4 and every other registry serves version 3; no registry
// serves version 2, and every load names version 4.
func TestServedRecordVersion(t *testing.T) {
	t.Parallel()
	if got := ServedRecordVersion(true); got != DeliveryRecordV4 {
		t.Errorf("ServedRecordVersion(ML-DSA-87) = %d, want 4", got)
	}
	if got := ServedRecordVersion(false); got != DeliveryRecordV3 {
		t.Errorf("ServedRecordVersion(Ed25519 or none) = %d, want 3", got)
	}
	if DeliveryRecordHeaderValue() != "4" {
		t.Errorf("header value = %q, want 4", DeliveryRecordHeaderValue())
	}
}
