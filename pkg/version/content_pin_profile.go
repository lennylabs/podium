package version

import "github.com/lennylabs/podium/pkg/cryptoprofile"

// ContentPinRefusal returns the cnsa2 refusal of a sha256: content pin under
// settings s, or nil: the profile refuses such a pin unless content-pin has
// an entry, and a sha384: pin needs none. The registry applies it to every
// request it resolves, and every consumer to a reference before it sends
// the request.
//
// Spec: §4.7.6, §13.12 (Evaluation)
func ContentPinRefusal(pin Pin, s cryptoprofile.Settings) error {
	if pin.Kind != PinContentHash || !s.Strict(cryptoprofile.ContentPin) {
		return nil
	}
	return &cryptoprofile.UseError{Surface: cryptoprofile.ContentPin, Detail: "the cnsa2 profile refuses the sha256: content pin " + pin.ContentHash() + "; pin the version with its sha384: content digest, or add content-pin to PODIUM_CRYPTO_EXCEPTIONS"}
}

// ContentPinRefusalOf parses pin and returns ContentPinRefusal, or nil for a
// value that is no pin, which the pin rules refuse on their own.
func ContentPinRefusalOf(pin string, s cryptoprofile.Settings) error {
	p, err := ParsePin(pin)
	if err != nil {
		return nil
	}
	return ContentPinRefusal(p, s)
}
