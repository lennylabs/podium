package version

import (
	"fmt"
	"strconv"
	"strings"
)

// DeliveryRecordImplemented is the highest §4.7.10 record version this build
// implements. A client names it when it selects a record version (§7.2), and
// a served record of a higher version is refused with
// CodeRecordVersionUnsupported.
const DeliveryRecordImplemented = DeliveryRecordV4

// DeliveryRecordHeaderValue is the X-Podium-Delivery-Record value every
// load of this build sends: DeliveryRecordImplemented in decimal, so raising
// the implemented version raises what every request names.
//
// Spec: §7.2 (Delivery record version), §4.7.10 (Record version negotiation)
func DeliveryRecordHeaderValue() string {
	return strconv.Itoa(DeliveryRecordImplemented)
}

// DeliveryRecordMax is the highest record version a request can name and the
// highest served version a consumer reports as one it does not implement.
// The bound keeps the Go, Python, and TypeScript readings of the number in
// agreement, because each of them holds it exactly.
//
// Spec: §4.7.10 (Verification procedure step 2), §7.2 (Delivery record version)
const DeliveryRecordMax = 2147483647

// CodeRecordVersionUnsupported is the §6.10 code of a served record whose
// version is above the highest version the consumer implements.
const CodeRecordVersionUnsupported = "materialize.record_version_unsupported"

// RecordVersionUnsupportedError reports a load_artifact body or batch entry
// whose delivery_record names a record version above DeliveryRecordImplemented.
// It does not wrap ErrMalformedRecord: the record is well formed for the
// release that served it, and the consumer reports an upgrade notice rather
// than the content-hash mismatch of a malformed or altered record. Error
// renders the code and the §6.10 message, so a consumer that reports an error
// by its text reports the code it leads with.
//
// Spec: §4.7.10 (Record version changes, Verification procedure step 2), §6.10
type RecordVersionUnsupportedError struct {
	// Served is the record version the body names.
	Served int
}

// Error renders the code and the message.
func (e *RecordVersionUnsupportedError) Error() string {
	return CodeRecordVersionUnsupported + ": " + e.Message()
}

// Message is the fixed §6.10 sentence with the served version substituted.
func (e *RecordVersionUnsupportedError) Message() string {
	return fmt.Sprintf("The registry served delivery record version %d, which this release of the Podium client does not implement; update the client.", e.Served)
}

// SuggestedAction is the remedy the §6.10 envelope carries.
func (e *RecordVersionUnsupportedError) SuggestedAction() string {
	return fmt.Sprintf("Update the client to a release that implements delivery record version %d.", e.Served)
}

// Details returns the §6.10 details members: served and implemented.
func (e *RecordVersionUnsupportedError) Details() map[string]any {
	return map[string]any{"served": e.Served, "implemented": DeliveryRecordImplemented}
}

// Retryable reports false: the same client release refuses every record of
// the served version.
func (e *RecordVersionUnsupportedError) Retryable() bool { return false }

// RequestedRecordVersion returns the record version a load_artifact request
// selects with the X-Podium-Delivery-Record header. The header names the
// highest version the client implements, as a decimal integer in ASCII digits
// with no sign and no leading zero, and a value from 3 to DeliveryRecordMax
// selects version 3. The spaces and horizontal tabs HTTP allows around a field
// value are not part of it, and no other character is removed: a value with
// Unicode white space, a list, or a parameter is another value. Every other
// value, an absent header included, selects version 2, so a client of a later
// release that names a later version receives version 3 from this release.
//
// Spec: §7.2 (Delivery record version), §4.7.10 (Record version negotiation,
// Record version changes)
func RequestedRecordVersion(header string) int {
	header = strings.Trim(header, " \t")
	if !canonicalDecimal(header) {
		return DeliveryRecordV2
	}
	n, err := strconv.ParseInt(header, 10, 64)
	if err != nil || n < DeliveryRecordV3 || n > DeliveryRecordMax {
		return DeliveryRecordV2
	}
	return DeliveryRecordV3
}

// RequestedRecordVersionLines returns the record version a load_artifact
// request selects with the field lines of its X-Podium-Delivery-Record
// header, as http.Header.Values returns them. Exactly one line is read by
// RequestedRecordVersion. Repeated lines combine into a list under HTTP,
// which is a reserved form, so they select version 2, as no line does.
//
// Spec: §7.2 (Delivery record version), §4.7.10 (Record version changes)
func RequestedRecordVersionLines(lines []string) int {
	if len(lines) != 1 {
		return DeliveryRecordV2
	}
	return RequestedRecordVersion(lines[0])
}

// RequestedRecordVersionNumber returns the record version a batch request
// selects with its delivery_record member, already decoded as a JSON number:
// version 3 for an integer value from 3 to DeliveryRecordMax, so 4.0 names 4,
// and version 2 for every other value.
//
// Spec: §7.2 (Delivery record version), §7.6.2
func RequestedRecordVersionNumber(n float64) int {
	if n < DeliveryRecordV3 || n > DeliveryRecordMax || n != float64(int64(n)) {
		return DeliveryRecordV2
	}
	return DeliveryRecordV3
}

// ServedRecordVersion returns the record version a registry serves to a
// request whose X-Podium-Delivery-Record header or delivery_record member
// selects requested (RequestedRecordVersion or RequestedRecordVersionNumber).
// A registry that signs under an ML-DSA-87 key serves version 4 whatever the
// request selects, because a version 3 record's delivery signature is an
// Ed25519 signature that such a registry cannot make; every other registry,
// one that holds no signing key included, serves what the request selects.
// The registry's own key decides, so a party on the network path that
// rewrites the request selects no other version from an ML-DSA-87 registry.
//
// Spec: §4.7.10 (Record version negotiation), §7.2 (Delivery record version)
func ServedRecordVersion(requested int, signsWithMLDSA87 bool) int {
	if signsWithMLDSA87 {
		return DeliveryRecordV4
	}
	return requested
}

// canonicalDecimal reports whether s is a non-empty run of ASCII digits with
// no leading zero.
func canonicalDecimal(s string) bool {
	if s == "" || (s[0] == '0' && len(s) > 1) {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// unimplementedRecordVersion reports whether the numeric value of a served
// delivery_record member names a record version this build does not
// implement: an integer above DeliveryRecordImplemented and at most
// DeliveryRecordMax.
//
// Spec: §4.7.10 (Verification procedure step 2)
func unimplementedRecordVersion(f float64) bool {
	return f > DeliveryRecordImplemented && f <= DeliveryRecordMax && f == float64(int64(f))
}
