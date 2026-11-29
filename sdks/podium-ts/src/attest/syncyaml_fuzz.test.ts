// A fixed-seed fuzz of the defaults.attestation reader (review round 2 of
// #274). The generator writes sync.yaml texts around the block, with the
// value forms, quoting, comments, flow and merge forms, and indentation
// that the review compared with Go's pkg/sync.ReadAttestationBlock over
// 140,000 texts, where the SDK read no text that Go refuses and no value
// that Go reads otherwise. This test runs a bounded count offline and holds
// the invariants that comparison rests on: the reader refuses only with
// config.attestation_policy_unavailable, every value it returns is one that
// the Go reader would decode for its key, and it gives one answer per text.
//
// Spec: §7.5.2 (defaults.attestation), §7.6.3

import { expect, it } from "vitest";

import { parseGoDuration } from "./record_lock.js";
import { readAttestationBlock, type AttestationKeys } from "./syncyaml.js";

let seed = 987654321;
const rnd = (n: number) => { seed = (seed * 1103515245 + 12345) & 0x7fffffff; return seed % n; };
const pick = <T>(a: T[]): T => a[rnd(a.length)];
const KEYS = ["policy", "policy_file", "overlay", "trusted_root_file", "root_max_age"];
const VALS: Record<string, string[]> = {
  policy: ["require", "warn", "none", "Require", "'require'", '"require"', "require # c", "require#c", "require ", "~", "null", "", "yes", "!!str require", "&a require", "*a", "|", ">", "re quire", "require:", '"req\\u0075ire"', "'re''quire'", "[require]", "{a: b}", "require, x", "- require", "@require", "`require`", "%require", "?require", "require\t", "'require' # x", '"require"#x', "requi\u00a0re", "1", "true", "0x10"],
  policy_file: ["p.json", "./p.json", "'p.json'", "p.json # c", "p#x.json", "123", "1_0", "1e3", "2024-01-01", "0o17", ".5", "true", "on", "off", "~p", "p: x", "-p", "--p", "a,b", "a]b", "a}b", "{p}", "'a''b'", '"a\\tb"', '"a\\xb"', '"\\/x"', "0b101", "+12", "-.inf", ".NaN", "1:2", "12:30", "p.json\t# c"],
  overlay: ["allow", "deny", "Allow", "'deny'", "allow #c", "~"],
  trusted_root_file: ["r.json", "'r.json'", "r.json #c", "null"],
  root_max_age: ["90h", "0", "'0'", "0s", "1h30m", "-1h", "1d", "1.5h", '"0"', "0x0"],
};
const SP = [" ", "  ", "   ", "    "];
const colon = () => pick([": ", ":  ", " : ", ":\t", ": "]);
const qkey = (k: string) => pick([k, k, k, "'" + k + "'", '"' + k + '"']);
function blockDoc(): string {
  const i1 = pick(SP), i2 = i1 + pick(SP);
  const lines: string[] = [];
  if (rnd(6) === 0) lines.push(pick(["---", "--- # x", "# c", "%YAML 1.2\n---", "\uFEFF"]));
  if (rnd(4) === 0) lines.push("registry_x: 1");
  lines.push(qkey("defaults") + pick([":", ": ", ": # c", ":  "]));
  if (rnd(4) === 0) lines.push(i1 + "registry" + colon() + pick(["http://x", "'h # x'", "a #b"]));
  const n = 1 + rnd(3);
  if (rnd(4) === 0) {
    const ents: string[] = [];
    for (let j = 0; j < n; j++) { const k = pick(KEYS); ents.push(qkey(k) + pick([": ", ":", " : "]) + pick(VALS[k])); }
    lines.push(i1 + qkey("attestation") + colon() + "{" + ents.join(pick([", ", ","])) + pick(["}", ",}", "} # c", " }"]));
  } else if (rnd(8) === 0) {
    lines.push(i1 + "<<" + colon() + "{attestation: {policy: " + pick(VALS.policy) + "}}");
    if (rnd(2)) lines.push(i1 + "attestation" + colon() + "{policy: " + pick(VALS.policy) + "}");
  } else {
    lines.push(i1 + qkey("attestation") + pick([":", ": # c", ":  "]));
    for (let j = 0; j < n; j++) {
      const k = pick(KEYS);
      const ind = rnd(10) === 0 ? i2 + " " : i2;
      lines.push(ind + qkey(k) + colon() + pick(VALS[k]));
      if (rnd(12) === 0) lines.push(i2 + pick(SP) + pick(["continued", "- x", "# c", "x: y"]));
    }
  }
  if (rnd(5) === 0) lines.push(pick(["other: 1", "defaults: {}", "...", "--- ", "  # tail", "profiles:", "  x: 1"]));
  return lines.join(rnd(10) === 0 ? "\r\n" : "\n") + (rnd(2) ? "\n" : "");
}
const COUNT = 4000;

function read(text: string): AttestationKeys | null | "refused" {
  try {
    return readAttestationBlock(text, "/x/sync.yaml", false) ?? null;
  } catch (e) {
    expect((e as { code?: string }).code).toBe("config.attestation_policy_unavailable");
    return "refused";
  }
}

it("reads or refuses each generated sync.yaml as the Go reader's rules allow", () => {
  for (let n = 0; n < COUNT; n++) {
    const text = blockDoc();
    const got = read(text);
    expect(read(text)).toEqual(got);
    if (got === null || got === "refused") continue;
    if (got.policy !== undefined) expect(["none", "warn", "require"]).toContain(got.policy);
    if (got.overlay !== undefined) expect(["allow", "deny"]).toContain(got.overlay);
    if (got.root_max_age !== undefined) expect(parseGoDuration(got.root_max_age)).toBeGreaterThanOrEqual(0);
  }
});
