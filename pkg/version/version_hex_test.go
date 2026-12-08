package version

import (
	"errors"
	"strings"
	"testing"
)

// Spec: §4.7.6 — content_hash pins are SHA-256 digests; ParsePin
// must reject 64-char strings that contain non-hex characters
// even though the length matches.
func TestParsePin_RejectsNonHexHash(t *testing.T) {
	t.Parallel()
	bad := "sha256:" + strings.Repeat("g", 64) // length 64 but g is not hex
	_, err := ParsePin(bad)
	if !errors.Is(err, ErrInvalidPin) {
		t.Errorf("ParsePin(%q) = %v, want ErrInvalidPin", bad, err)
	}
}

// Spec: §4.7.6 — ParsePin accepts canonical hex-only digests.
func TestParsePin_AcceptsHexHash(t *testing.T) {
	t.Parallel()
	good := "sha256:" + strings.Repeat("a", 64)
	pin, err := ParsePin(good)
	if err != nil {
		t.Fatalf("ParsePin(%q): %v", good, err)
	}
	if pin.Kind != PinContentHash {
		t.Errorf("Kind = %v, want PinContentHash", pin.Kind)
	}
}

// Spec: §4.7.6, §4.7.9 — the lowercase rule binds only the values the
// registry-managed key signs. A content pin keeps accepting uppercase
// hexadecimal digits and keeps them as written, and the §4.7.11 request
// binding compares them in lowercase.
func TestParsePin_StillAcceptsUppercaseHexHash(t *testing.T) {
	t.Parallel()
	digits := strings.Repeat("AB", 32)
	pin, err := ParsePin("sha256:" + digits)
	if err != nil {
		t.Fatalf("ParsePin(uppercase): %v", err)
	}
	if pin.Kind != PinContentHash || pin.Hash != digits {
		t.Errorf("pin = %+v, want PinContentHash with the digits as written", pin)
	}
}

// Spec: §4.7.6 — a content pin selects the stored hash "sha256:" followed by
// its digits in lowercase, and CanonicalPin spells both cases of one content
// pin alike while it leaves every other pin, and a string that is no pin,
// unchanged.
func TestPin_ContentHashLowercasesTheDigits(t *testing.T) {
	t.Parallel()
	pin, err := ParsePin("sha256:" + strings.Repeat("AB", 32))
	if err != nil {
		t.Fatal(err)
	}
	want := "sha256:" + strings.Repeat("ab", 32)
	if got := pin.ContentHash(); got != want {
		t.Errorf("ContentHash = %q, want %q", got, want)
	}
	for in, out := range map[string]string{
		"sha256:" + strings.Repeat("AB", 32): want,
		want:                                 want,
		"1.2.3":                              "1.2.3",
		"":                                   "",
		"sha256:XYZ":                         "sha256:XYZ",
	} {
		if got := CanonicalPin(in); got != out {
			t.Errorf("CanonicalPin(%q) = %q, want %q", in, got, out)
		}
	}
}

// Spec: §4.2, §4.7.6 — a sha384: pin carries 96 hexadecimal digits in either
// case and parses as a content-digest pin with its digits as written; its
// ContentDigest and CanonicalPin forms carry them in lowercase. A digit count
// other than 96, a non-hex digit, and a sha256: pin of 96 digits are refused.
func TestParsePin_ContentDigest(t *testing.T) {
	t.Parallel()
	digits := strings.Repeat("AB", 48)
	pin, err := ParsePin("sha384:" + digits)
	if err != nil {
		t.Fatalf("ParsePin(sha384:): %v", err)
	}
	want := "sha384:" + strings.Repeat("ab", 48)
	if pin.Kind != PinContentDigest || pin.Hash != digits || pin.ContentDigest() != want {
		t.Errorf("pin = %+v, ContentDigest %q; want PinContentDigest with %q", pin, pin.ContentDigest(), want)
	}
	if got := CanonicalPin("sha384:" + digits); got != want {
		t.Errorf("CanonicalPin = %q, want %q", got, want)
	}
	for _, bad := range []string{
		"sha384:" + strings.Repeat("a", 64),
		"sha384:" + strings.Repeat("a", 97),
		"sha384:" + strings.Repeat("g", 96),
		"sha256:" + strings.Repeat("a", 96),
	} {
		if _, err := ParsePin(bad); !errors.Is(err, ErrInvalidPin) {
			t.Errorf("ParsePin(%q) = %v, want ErrInvalidPin", bad[:10], err)
		}
	}
	ref, err := ParseReference("finance/pay@layer:team@sha384:" + digits)
	if err != nil || ref.Pin != "sha384:"+digits || ref.Layer != "team" {
		t.Errorf("ParseReference = %+v, %v", ref, err)
	}
}
