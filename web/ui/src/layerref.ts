// The canonical encoding of a layer ID inside a reference, which the web UI's
// artifact address writes after its `@layer:` qualifier. It mirrors
// EncodeLayerRef and DecodeLayerRef in pkg/version/reference.go, and the
// shared vectors in pkg/version/testdata/layer_ref_vectors.json pin both
// sides to the same answers.
//
// encodeURIComponent does not produce this encoding: it leaves `!`, `'`,
// `(`, `)`, and `*` unescaped and writes nothing for a lone surrogate, so an
// address the UI wrote that way would name a layer-ref that no other surface
// writes for the same layer.
//
// Spec: §4.2 (Layer-qualified references), §13.10

/** upperHex is the digit set of a %-escape in the canonical encoding. */
const upperHex = '0123456789ABCDEF';

/** unreservedByte reports whether b is in the RFC 3986 unreserved set, which
 * the canonical encoding writes as itself. */
function unreservedByte(b: number): boolean {
  return (
    (b >= 0x41 && b <= 0x5a) ||
    (b >= 0x61 && b <= 0x7a) ||
    (b >= 0x30 && b <= 0x39) ||
    b === 0x2d ||
    b === 0x2e ||
    b === 0x5f ||
    b === 0x7e
  );
}

/** encodeLayerRef returns the canonical encoding of a raw layer ID: each
 * unreserved byte of its UTF-8 encoding as itself, and every other byte as %
 * and two uppercase hexadecimal digits. The empty layer ID encodes as the
 * empty string, which names no layer.
 *
 * Spec: §4.2 (Layer-qualified references) */
export function encodeLayerRef(layerID: string): string {
  let out = '';
  for (const b of new TextEncoder().encode(layerID)) {
    out += unreservedByte(b) ? String.fromCharCode(b) : `%${upperHex[b >> 4]}${upperHex[b & 0x0f]}`;
  }
  return out;
}

/** decodeLayerRef returns the raw layer ID of a canonical layer-ref, or null
 * for every other form: an empty value, a byte outside the unreserved set and
 * %, a % that two hexadecimal digits do not follow, a lowercase hexadecimal
 * digit, and an escaped unreserved byte such as %2D. It also answers null for
 * escapes whose bytes are not UTF-8: a layer ID is text, so such bytes are the
 * canonical encoding of no layer ID, and a browser string cannot hold them to
 * send. encodeLayerRef of a result reproduces ref.
 *
 * Spec: §4.2 (Layer-qualified references) */
export function decodeLayerRef(ref: string): string | null {
  if (ref === '') {
    return null;
  }
  const bytes: number[] = [];
  for (let i = 0; i < ref.length; i++) {
    const c = ref.charCodeAt(i);
    if (unreservedByte(c)) {
      bytes.push(c);
      continue;
    }
    if (c !== 0x25 || i + 2 >= ref.length) {
      return null;
    }
    const hi = upperHex.indexOf(ref[i + 1]);
    const lo = upperHex.indexOf(ref[i + 2]);
    if (hi < 0 || lo < 0) {
      return null;
    }
    const decoded = (hi << 4) | lo;
    if (unreservedByte(decoded)) {
      return null;
    }
    bytes.push(decoded);
    i += 2;
  }
  try {
    return new TextDecoder('utf-8', { fatal: true, ignoreBOM: true }).decode(new Uint8Array(bytes));
  } catch {
    return null;
  }
}
