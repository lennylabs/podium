// The canonical layer-ref encoding the artifact address writes its layer in.
// The cases read the vector file the registry's own encoding is tested
// against (TestLayerRefVectors in pkg/version), so the address the UI writes
// for a layer is the layer-ref every other surface writes for it, and an
// address the UI accepts names the layer the registry would read.
//
// Spec: §4.2 (Layer-qualified references), §13.10

import { describe, expect, it } from 'vitest';

import vectors from '../../../pkg/version/testdata/layer_ref_vectors.json?raw';
import { decodeLayerRef, encodeLayerRef } from './layerref';

interface Vectors {
  encode: { raw: string; ref: string }[];
  refuse: string[];
  not_text: string[];
}

const shared = JSON.parse(vectors) as Vectors;

describe('the layer-ref encoding', () => {
  it('reads a vector file that holds every list', () => {
    expect(shared.encode.length).toBeGreaterThan(0);
    expect(shared.refuse.length).toBeGreaterThan(0);
    expect(shared.not_text.length).toBeGreaterThan(0);
  });

  it.each(shared.encode)('encodes $raw as the registry does', ({ raw, ref }) => {
    expect(encodeLayerRef(raw)).toBe(ref);
  });

  it.each(shared.encode.filter((c) => c.raw !== ''))('decodes $ref back to its layer ID', ({ raw, ref }) => {
    expect(decodeLayerRef(ref)).toBe(raw);
  });

  it.each(shared.refuse)('refuses %j, which is not in the canonical encoding', (ref) => {
    expect(decodeLayerRef(ref)).toBeNull();
  });

  // The registry decodes these to bytes that are not UTF-8. A layer ID is
  // text, so no layer has such an ID, and the UI cannot send one either.
  it.each(shared.not_text)('refuses %j, whose bytes are not UTF-8', (ref) => {
    expect(decodeLayerRef(ref)).toBeNull();
  });

  // encodeURIComponent leaves these unescaped, so an address written with it
  // names a layer-ref no other surface writes for the same layer.
  it('escapes the characters encodeURIComponent leaves as they are', () => {
    for (const ch of ["!", "'", '(', ')', '*']) {
      expect(encodeURIComponent(ch)).toBe(ch);
      expect(encodeLayerRef(ch)).toMatch(/^%[0-9A-F]{2}$/);
    }
  });
});
