// The layer ID inside a reference, which the web UI's artifact address writes
// after its `@layer:` qualifier. A layer-ref is the layer ID as it is under the
// §4.6 layer ID rule. parseLayerRef mirrors ParseLayerRef in
// pkg/version/reference.go, and the shared vectors in
// pkg/version/testdata/layer_ref_vectors.json pin both sides to the same
// answers. encodeLayerRef mirrors EncodeLayerRef: it writes a valid ID as it
// is and escapes every other byte, so an address never carries a raw control
// character even for an ID the rule refuses.
//
// Spec: §4.2 (Layer-qualified references), §13.10

/** upperHex is the digit set of a %-escape. */
const upperHex = '0123456789ABCDEF';

/** unreservedByte reports whether b is in the RFC 3986 unreserved set. */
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

/** encodeLayerRef writes a layer ID for an address: an ID that meets the §4.6
 * rule as itself, and for any other ID each unreserved byte of its UTF-8
 * encoding as itself and every other byte as % and two uppercase hexadecimal
 * digits, which parseLayerRef refuses. The empty layer ID encodes as the empty
 * string, which names no layer.
 *
 * Spec: §4.2 (Layer-qualified references) */
export function encodeLayerRef(layerID: string): string {
  let out = '';
  for (const b of new TextEncoder().encode(layerID)) {
    out += unreservedByte(b) ? String.fromCharCode(b) : `%${upperHex[b >> 4]}${upperHex[b & 0x0f]}`;
  }
  return out;
}

/** layerIDMaxLength is the longest layer ID under the §4.6 rule. */
export const layerIDMaxLength = 64;

/** reservedLayerID names the workspace overlay in the MCP server's responses
 * (§6.4), so no registry layer takes it. */
export const reservedLayerID = 'overlay';

const layerIDPattern = /^[a-z0-9](?:[a-z0-9._-]{0,62}[a-z0-9])?$/;

/** layerIDRule states the §4.6 layer ID rule for a form's message. */
export const layerIDRule =
  'A layer ID is 1 to 64 characters: lowercase letters, digits, "-", "_", and ".", beginning and ending with a letter or a digit. "overlay" is reserved.';

/** validLayerID reports whether id meets the §4.6 layer ID rule: 1 to 64
 * characters, each a lowercase ASCII letter, an ASCII digit, `-`, `_`, or
 * `.`, a letter or a digit first and last, and not the reserved ID. It mirrors
 * layerid.Valid in pkg/layer/layerid.
 *
 * Spec: §4.6 (Layer IDs) */
export function validLayerID(id: string): boolean {
  return layerIDPattern.test(id) && id !== reservedLayerID;
}

/** parseLayerRef returns the layer ID a layer-ref names, or null for a value
 * that breaks the §4.6 layer ID rule. A layer-ref is the layer ID written as
 * it is, so a percent-encoded byte, `~`, an uppercase letter, white space, and
 * the reserved ID are all refused. It mirrors ParseLayerRef in
 * pkg/version/reference.go.
 *
 * Spec: §4.2 (Layer-qualified references), §4.6 (Layer IDs) */
export function parseLayerRef(ref: string): string | null {
  return validLayerID(ref) ? ref : null;
}
