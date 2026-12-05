// The §4.6 layer ID rule, which mirrors pkg/layer/layerid in the Go module.

/** LAYER_ID_RULE states the rule for a refusal message. */
export const LAYER_ID_RULE =
  'a layer ID is 1 to 64 characters, each a lowercase ASCII letter, an ASCII digit, \'-\', \'_\', or \'.\', begins and ends with a letter or a digit, and is not "overlay"';

/** RESERVED_LAYER_ID names the workspace overlay on every consumer (§6.4), so no registry layer takes it. */
export const RESERVED_LAYER_ID = "overlay";

const PATTERN = /^[a-z0-9](?:[a-z0-9._-]{0,62}[a-z0-9])?$/;

/** validLayerID reports whether id meets the §4.6 layer ID rule. */
export function validLayerID(id: string): boolean {
  return PATTERN.test(id) && id !== RESERVED_LAYER_ID;
}
