// The §4.6 layer ID rule, mirrored from pkg/layer/layerid. The cases read the
// vector file the Go module and the web UI are tested against.
//
// Spec: §4.6 (Layer IDs)

import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

import { describe, expect, it } from "vitest";

import { validLayerID } from "./layerid.js";

const vectors = JSON.parse(
  readFileSync(fileURLToPath(new URL("../../../pkg/version/testdata/layer_ref_vectors.json", import.meta.url)), "utf8"),
) as { valid: string[]; refuse: string[] };

describe("validLayerID", () => {
  it.each(vectors.valid)("accepts %j", (ref) => {
    expect(validLayerID(ref)).toBe(true);
  });
  it.each(vectors.refuse)("refuses %j", (ref) => {
    expect(validLayerID(ref)).toBe(false);
  });
});
