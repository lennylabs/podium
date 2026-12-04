// The layer-ref the artifact address writes its layer in, which is the layer
// ID as it is under the §4.6 layer ID rule. The cases read the vector file the
// registry's own parser is tested against (TestLayerRefVectors in
// pkg/version), so an address the UI accepts names the layer the registry
// would read.
//
// Spec: §4.2 (Layer-qualified references), §4.6 (Layer IDs), §13.10

import { describe, expect, it } from 'vitest';

import vectors from '../../../pkg/version/testdata/layer_ref_vectors.json?raw';
import { encodeLayerRef, parseLayerRef, validLayerID } from './layerref';

interface Vectors {
  valid: string[];
  refuse: string[];
}

const shared = JSON.parse(vectors) as Vectors;

describe('the layer-ref', () => {
  it('reads a vector file that holds every list', () => {
    expect(shared.valid.length).toBeGreaterThan(0);
    expect(shared.refuse.length).toBeGreaterThan(0);
  });

  it.each(shared.valid)('accepts %j and writes it as it is', (ref) => {
    expect(parseLayerRef(ref)).toBe(ref);
    expect(validLayerID(ref)).toBe(true);
    expect(encodeLayerRef(ref)).toBe(ref);
  });

  it.each(shared.refuse)('refuses %j, which breaks the layer ID rule', (ref) => {
    expect(parseLayerRef(ref)).toBeNull();
    expect(validLayerID(ref)).toBe(false);
  });

  // An ID the rule refuses can still reach a href from a stale value; the
  // encoder escapes it so no raw control character enters an address, and the
  // escaped text parses as no layer.
  it('escapes an ID that breaks the rule', () => {
    for (const id of ['team finance', 'a\nb', "it's (new)*!"]) {
      const ref = encodeLayerRef(id);
      expect(ref).not.toMatch(/[\s'()*!]/);
      expect(parseLayerRef(ref)).toBeNull();
    }
  });
});
