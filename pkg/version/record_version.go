package version

import "strconv"

// DeliveryRecordMax is the highest record version a request can name. The
// bound keeps the Go, Python, and TypeScript readings of the number in
// agreement, because each of them holds it exactly.
//
// Spec: §7.2 (Delivery record version)
const DeliveryRecordMax = 2147483647

// RequestedRecordVersion returns the record version a load_artifact request
// selects with the X-Podium-Delivery-Record header. The header names the
// highest version the client implements, as a decimal integer in ASCII digits
// with no sign and no leading zero, and a value from 3 to DeliveryRecordMax
// selects version 3. Every other value, an absent header included, selects
// version 2, so a client of a later release that names a later version
// receives version 3 from this release.
//
// Spec: §7.2 (Delivery record version), §4.7.10 (Record version negotiation)
func RequestedRecordVersion(header string) int {
	if !canonicalDecimal(header) {
		return DeliveryRecordV2
	}
	n, err := strconv.ParseInt(header, 10, 64)
	if err != nil || n < DeliveryRecordV3 || n > DeliveryRecordMax {
		return DeliveryRecordV2
	}
	return DeliveryRecordV3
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
