package version

import (
	"errors"
	"fmt"
	"strings"
)

// LayerQualifier is the text that introduces the layer of a §4.2
// layer-qualified reference. It is lowercase only: `@Layer:x` reads as a pin.
const LayerQualifier = "layer:"

// ErrInvalidLayerRef reports a layer-ref that is not in the §4.2 canonical
// encoding, and ErrInvalidReference a reference that does not follow the
// §4.2 grammar.
var (
	ErrInvalidLayerRef  = errors.New("invalid layer reference")
	ErrInvalidReference = errors.New("invalid reference")
)

// upperHex is the digit set of a %-escape in the canonical encoding.
const upperHex = "0123456789ABCDEF"

// unreservedByte reports whether b is in the RFC 3986 unreserved set, which
// the canonical encoding writes as itself.
func unreservedByte(b byte) bool {
	switch {
	case b >= 'A' && b <= 'Z', b >= 'a' && b <= 'z', b >= '0' && b <= '9':
		return true
	}
	return b == '-' || b == '.' || b == '_' || b == '~'
}

// EncodeLayerRef returns the §4.2 canonical encoding of a raw layer ID: each
// unreserved byte of its UTF-8 encoding as itself, and every other byte as %
// and two uppercase hexadecimal digits. Every consumer derives a cache key,
// a revision mark, and a delivery directory from the layer ID the registry
// served through this function, so one layer has one key on every surface.
// The empty layer ID encodes as the empty string, and no layer ID encodes to
// a value that holds @, which keeps the reserved mark component "@" apart
// from every layer reference.
//
// Spec: §4.2 (Layer-qualified references)
func EncodeLayerRef(layerID string) string {
	var b strings.Builder
	for i := 0; i < len(layerID); i++ {
		c := layerID[i]
		if unreservedByte(c) {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(upperHex[c>>4])
		b.WriteByte(upperHex[c&0x0F])
	}
	return b.String()
}

// DecodeLayerRef returns the raw layer ID of a canonical layer-ref. It
// refuses every form other than the canonical one: an empty value, a byte
// outside the unreserved set and %, a % that two hexadecimal digits do not
// follow, a lowercase hexadecimal digit, and an escaped unreserved byte such
// as %2D. EncodeLayerRef of the result reproduces ref.
//
// Spec: §4.2 (Layer-qualified references)
func DecodeLayerRef(ref string) (string, error) {
	if ref == "" {
		return "", fmt.Errorf("%w: empty", ErrInvalidLayerRef)
	}
	out := make([]byte, 0, len(ref))
	for i := 0; i < len(ref); i++ {
		c := ref[i]
		if unreservedByte(c) {
			out = append(out, c)
			continue
		}
		if c != '%' || i+2 >= len(ref) {
			return "", fmt.Errorf("%w: %q is not in the canonical encoding", ErrInvalidLayerRef, ref)
		}
		hi, lo := strings.IndexByte(upperHex, ref[i+1]), strings.IndexByte(upperHex, ref[i+2])
		if hi < 0 || lo < 0 {
			return "", fmt.Errorf("%w: %q holds an escape that is not two uppercase hexadecimal digits", ErrInvalidLayerRef, ref)
		}
		decoded := byte(hi<<4 | lo)
		if unreservedByte(decoded) {
			return "", fmt.Errorf("%w: %q escapes the unreserved byte %q", ErrInvalidLayerRef, ref, decoded)
		}
		out = append(out, decoded)
		i += 2
	}
	return string(out), nil
}

// Reference is one parsed §4.2 reference: the canonical ID, the raw layer
// ID that a qualifier names, empty when the reference names no layer, and
// the pin, empty for latest.
type Reference struct {
	ID    string
	Layer string
	Pin   string
}

// ParseReference splits a reference of the §4.2 grammar,
// artifact-id [ "@layer:" layer-ref ] [ "@" pin ], at its literal @ signs.
// The text before the first @ is the ID; a part that begins with the
// lowercase qualifier is the layer and must come before the pin; any other
// part is the pin. A reference with an empty ID, an empty part, two layer
// parts, two pins, or a layer after the pin is refused, and so is a
// layer-ref that is not canonical. The pin itself is returned as written;
// the caller parses it with ParsePin where it accepts one.
//
// Spec: §4.2 (Layer-qualified references)
func ParseReference(s string) (Reference, error) {
	parts := strings.Split(s, "@")
	ref := Reference{ID: parts[0]}
	if ref.ID == "" {
		return Reference{}, fmt.Errorf("%w: %q has no artifact ID", ErrInvalidReference, s)
	}
	sawLayer := false
	for _, part := range parts[1:] {
		switch {
		case part == "":
			return Reference{}, fmt.Errorf("%w: %q holds an empty part", ErrInvalidReference, s)
		case strings.HasPrefix(part, LayerQualifier) && !sawLayer && ref.Pin == "":
			layer, err := DecodeLayerRef(strings.TrimPrefix(part, LayerQualifier))
			if err != nil {
				return Reference{}, fmt.Errorf("%w: %q: %w", ErrInvalidReference, s, err)
			}
			ref.Layer, sawLayer = layer, true
		case ref.Pin == "" && !strings.HasPrefix(part, LayerQualifier):
			ref.Pin = part
		default:
			return Reference{}, fmt.Errorf("%w: %q has more than one layer or pin, or a layer after the pin", ErrInvalidReference, s)
		}
	}
	return ref, nil
}

// String writes r in the §4.2 grammar, with the layer in its canonical
// encoding. A reference to the empty layer has no layer-ref, so it writes no
// qualifier.
func (r Reference) String() string {
	s := r.ID
	if r.Layer != "" {
		s += "@" + LayerQualifier + EncodeLayerRef(r.Layer)
	}
	if r.Pin != "" {
		s += "@" + r.Pin
	}
	return s
}
