package version

import "testing"

// Spec: §7.2 (Delivery record version) — the header and the batch member
// name the highest version the client implements.
func TestRequestedRecordVersion(t *testing.T) {
	t.Parallel()
	for v, want := range map[string]int{"3": 3, "4": 3, "2147483647": 3, "": 2, "2": 2, "0": 2, "03": 2, "+4": 2, "4.0": 2, "2147483648": 2, "x": 2} {
		if got := RequestedRecordVersion(v); got != want {
			t.Errorf("RequestedRecordVersion(%q) = %d, want %d", v, got, want)
		}
	}
	for n, want := range map[float64]int{3: 3, 4: 3, 2147483647: 3, 2: 2, 3.5: 2, -4: 2, 2147483648: 2, 1e300: 2} {
		if got := RequestedRecordVersionNumber(n); got != want {
			t.Errorf("RequestedRecordVersionNumber(%v) = %d, want %d", n, got, want)
		}
	}
}
