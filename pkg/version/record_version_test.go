package version

import (
	"errors"
	"strings"
	"testing"
)

// Spec: §4.7.10 (Verification procedure step 2), §6.10 — a body whose
// delivery_record names an integer above 3 and at most 2147483647 is refused
// with a RecordVersionUnsupportedError, before any other member is read,
// whose message, details, remedy, and retryable flag are the §6.10 values;
// every other unexpected value is a malformed record.
func TestParseLoadResponse_RecordVersionUnsupported(t *testing.T) {
	t.Parallel()
	for member, served := range map[string]int{"4": 4, "4.0": 4, "4e0": 4, "17": 17, "2147483647": 2147483647} {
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
	for _, member := range []string{"0", "2", "-4", "4.5", "2147483648", "1e300", `"4"`, "true", "[4]"} {
		_, err := ParseLoadResponse([]byte(`{"delivery_record":` + member + `}`))
		var rv *RecordVersionUnsupportedError
		if errors.As(err, &rv) || !errors.Is(err, ErrMalformedRecord) {
			t.Errorf("delivery_record %s: err = %v, want a malformed record", member, err)
		}
	}
	rv := &RecordVersionUnsupportedError{Served: 4}
	want := "The registry served delivery record version 4, which this release of the Podium client does not implement; update the client."
	if rv.Message() != want || rv.Error() != CodeRecordVersionUnsupported+": "+want {
		t.Errorf("message = %q, error = %q", rv.Message(), rv.Error())
	}
	if d := rv.Details(); d["served"] != 4 || d["implemented"] != DeliveryRecordV3 || len(d) != 2 {
		t.Errorf("details = %v", d)
	}
	if rv.Retryable() || !strings.Contains(rv.SuggestedAction(), "delivery record version 4") {
		t.Errorf("retryable %v, suggested action %q", rv.Retryable(), rv.SuggestedAction())
	}
}

// Spec: §7.6.2, §4.7.10 (Verification procedure step 2) — a batch entry of a
// later record version carries the refusal, and the other entries decode.
func TestParseBatchResponse_RecordVersionUnsupported(t *testing.T) {
	t.Parallel()
	entries, err := ParseBatchResponse([]byte(`[{"id":"a","status":"ok","delivery_record":4},{"id":"b","status":"ok","delivery_hash":"sha256:x"}]`))
	if err != nil || len(entries) != 2 {
		t.Fatalf("ParseBatchResponse = %v, %v", entries, err)
	}
	var rv *RecordVersionUnsupportedError
	if !errors.As(entries[0].Err, &rv) || rv.Served != 4 || entries[1].Err != nil {
		t.Errorf("entry errors = %v, %v; want a record version refusal and none", entries[0].Err, entries[1].Err)
	}
}

// Spec: §7.2 (Delivery record version) — the header and the batch member
// name the highest version the client implements.
func TestRequestedRecordVersion(t *testing.T) {
	t.Parallel()
	for v, want := range map[string]int{"3": 3, "4": 3, "2147483647": 3, "": 2, "2": 2, "0": 2, "03": 2, "+4": 2, "4.0": 2, "2147483648": 2, "x": 2,
		" 3 ": 3, "\t4": 3, "3\u00a0": 2, "\u00853": 2, "3\u3000": 2, "4, 3": 2, "4;alg=x": 2} {
		if got := RequestedRecordVersion(v); got != want {
			t.Errorf("RequestedRecordVersion(%q) = %d, want %d", v, got, want)
		}
	}
	for _, c := range []struct {
		lines []string
		want  int
	}{{nil, 2}, {[]string{"3"}, 3}, {[]string{" 4 "}, 3}, {[]string{"3", "4"}, 2}, {[]string{"2", "3"}, 2}, {[]string{"3", "3"}, 2}} {
		if got := RequestedRecordVersionLines(c.lines); got != c.want {
			t.Errorf("RequestedRecordVersionLines(%q) = %d, want %d", c.lines, got, c.want)
		}
	}
	for n, want := range map[float64]int{3: 3, 4: 3, 2147483647: 3, 2: 2, 3.5: 2, -4: 2, 2147483648: 2, 1e300: 2} {
		if got := RequestedRecordVersionNumber(n); got != want {
			t.Errorf("RequestedRecordVersionNumber(%v) = %d, want %d", n, got, want)
		}
	}
}
