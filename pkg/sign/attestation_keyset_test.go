package sign

import "testing"

// Spec: §13.12 (Posture) — the key set of a trusted root lists its
// certificate-authority, timestamp-authority, and log keys, and two sets
// compare equal only when they hold the same keys.
func TestAttestationRoot_KeySet(t *testing.T) {
	r, err := ParseAttestationRoot(EmbeddedPublicGoodRoot())
	if err != nil {
		t.Fatal(err)
	}
	set := r.KeySet()
	kinds := map[string]bool{}
	for k := range set {
		kinds[k[:len(k)-65]] = true
	}
	for _, want := range []string{"ca", "tsa", "rekor", "ct"} {
		if !kinds[want] {
			t.Errorf("the key set lacks a %s key: %v", want, kinds)
		}
	}
	if !sameKeySet(set, r.KeySet()) {
		t.Fatal("a root's key set differs from itself")
	}
	smaller := map[string]bool{}
	for k := range set {
		smaller[k] = true
		break
	}
	other := map[string]bool{}
	for k := range set {
		other[k+"x"] = true
	}
	if sameKeySet(set, smaller) || sameKeySet(set, other) {
		t.Fatal("different key sets compared equal")
	}
}
