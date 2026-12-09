package version

import (
	"fmt"
	"strconv"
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

// Version2Message is the §6.10 message of a refused version 2 record: it
// names both causes, a registry before 0.8.0, which serves no version 3
// record, and a party on the network path that removed the request header
// from a request to a 0.8.0 registry.
const Version2Message = "the registry served a version 2 delivery record, which attests no layer and which this client refuses; a registry serves no version 3 record when it runs a release before 0.8.0 or when a party on the network path removed the request header from a request to a 0.8.0 registry"

// Version2RecordError reports a load_artifact body or batch entry that
// carries no delivery_record member, which is a version 2 record. A registry
// of this release serves none, and every consumer refuses one before it reads
// any other member, so no consumer reads a record that attests no layer and
// that a 0.8.0 registry serves to a request whose header was removed. The
// consumer reports it as materialize.request_mismatch with the constraint
// delivery_record (attest.ServedRecordFailure); it does not wrap
// ErrMalformedRecord, because the record is well formed for the release that
// served it.
//
// Spec: §4.7.10 (Record version negotiation, Verification procedure step 2),
// §6.10
type Version2RecordError struct{}

// Error renders the code, the constraint, and the message.
func (e *Version2RecordError) Error() string {
	return "materialize.request_mismatch (delivery_record): " + Version2Message
}

// ServedRecordVersion returns the record version a registry serves to every
// request: version 4 when it signs under an ML-DSA-87 key, because only a
// version 4 envelope carries such a signature, and version 3 otherwise, a
// registry that holds no signing key included. The request names the highest
// version its client implements, and the registry does not read it, so a
// party on the network path that removes or rewrites the request header or
// the batch member selects no other version, and no request receives version
// 2, which a 0.7.0 client cannot tell from an altered record.
//
// Spec: §4.7.10 (Record version negotiation), §7.2 (Delivery record version)
func ServedRecordVersion(signsWithMLDSA87 bool) int {
	if signsWithMLDSA87 {
		return DeliveryRecordV4
	}
	return DeliveryRecordV3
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
