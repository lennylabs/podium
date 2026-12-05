package version

import (
	"errors"
	"fmt"
	"strings"

	"github.com/lennylabs/podium/pkg/layer/layerid"
)

// LayerQualifier is the text that introduces the layer of a §4.2
// layer-qualified reference. It is lowercase only: `@Layer:x` reads as a pin.
const LayerQualifier = "layer:"

// ErrInvalidLayerRef reports a layer-ref that breaks the §4.6 layer ID rule,
// and ErrInvalidReference a reference that does not follow the §4.2 grammar.
var (
	ErrInvalidLayerRef  = errors.New("invalid layer reference")
	ErrInvalidReference = errors.New("invalid reference")
)

// upperHex is the digit set of a %-escape in a key encoding.
const upperHex = "0123456789ABCDEF"

// unreservedByte reports whether b is in the RFC 3986 unreserved set.
func unreservedByte(b byte) bool {
	switch {
	case b >= 'A' && b <= 'Z', b >= 'a' && b <= 'z', b >= '0' && b <= '9':
		return true
	}
	return b == '-' || b == '.' || b == '_' || b == '~'
}

// EncodeLayerRef returns the key component a consumer derives from a layer ID
// the registry served (§6.5): the cache keys, the revision marks, and the
// delivery directory. For an ID that meets the §4.6 layer ID rule, which is
// every ID a registry of this release serves, it is the ID itself and so the
// §4.2 layer-ref. A registry of an earlier release can serve an ID that breaks
// the rule, so every byte outside the RFC 3986 unreserved set is written as %
// and two uppercase hexadecimal digits: the result never holds @ or NUL, which
// keeps the reserved mark component "@" and the NUL separator of a key apart
// from every layer component. The empty layer ID encodes as the empty string.
//
// Spec: §4.2 (Layer-qualified references), §6.5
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

// ParseLayerRef returns the layer ID that a §4.2 layer-ref names. A layer-ref
// is the layer ID written as it is, so it refuses every value that breaks the
// §4.6 layer ID rule: an empty value, one that holds %, ~, an uppercase
// letter, white space, or any other character outside the rule, and the
// reserved ID "overlay".
//
// Spec: §4.2 (Layer-qualified references), §4.6 (Layer IDs)
func ParseLayerRef(ref string) (string, error) {
	if !layerid.Valid(ref) {
		return "", fmt.Errorf("%w: %q: %s", ErrInvalidLayerRef, ref, layerid.Rule)
	}
	return ref, nil
}

// Reference is one parsed §4.2 reference: the canonical ID, the layer ID
// that a qualifier names, empty when the reference names no layer, and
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
// layer-ref that breaks the §4.6 layer ID rule. The pin itself is returned as written;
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
			layer, err := ParseLayerRef(strings.TrimPrefix(part, LayerQualifier))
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

// String writes r in the §4.2 grammar, with the layer ID as its layer-ref. The
// layer passes through EncodeLayerRef, which writes an ID that meets the §4.6
// rule as it is; an ID that breaks the rule, such as one a lock file of an
// earlier release records, comes out escaped, so the text carries no control
// character to a terminal or a file and parses as no reference. A
// reference to the empty layer has no layer-ref, so it writes no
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
