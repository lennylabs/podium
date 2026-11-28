// The defaults.attestation reader of the TypeScript SDK against the Go
// reader: the cases of internal/testharness/policyscenarios that a single
// sync.yaml decides, the forms of review round 1 of #274, the plain-scalar
// tags of gopkg.in/yaml.v3, and the constructs the SDK refuses because it
// carries no YAML library.
//
// Spec: §7.5.2 (defaults.attestation), §4.7.11 (Known keys), §7.6.3

import { describe, expect, it } from "vitest";

import { readAttestationBlock, tagOf } from "./syncyaml.js";

// outcome is the policy value a file gives, "unset" for none, or "refused".
function outcome(text: string, user: boolean): string {
  try {
    return readAttestationBlock(text, "sync.yaml", user)?.policy ?? "unset";
  } catch (e) {
    expect((e as { code?: string }).code).toBe("config.attestation_policy_unavailable");
    return "refused";
  }
}

// The policyscenarios cases decided by one file, with the outcome Go's
// podium sync and podium-mcp give it (user: the user's own file).
const SCENARIOS: Array<[string, string, boolean, string]> = [
  ["user-require", "defaults:\n  attestation:\n    policy: require\n    policy_file: user.json\n", true, "require"],
  ["ws-none-with-user-keys", "defaults:\n  attestation:\n    policy: none\n    overlay: allow\n    pin_signers: false\n    layer_roots: {team: a}\n", false, "none"],
  ["user-typo-defaults-attestations", "defaults:\n  attestations:\n    policy: require\n", true, "refused"],
  ["user-top-level-attestation", "attestation:\n  policy: require\n", true, "refused"],
  ["user-merge-key-defaults", "defaults:\n  <<: {attestation: {policy: require}}\n", true, "refused"],
  ["ws-merge-key-defaults", "defaults:\n  <<: {attestation: {policy: require}}\n", false, "require"],
  ["user-pin-signers-only", "defaults:\n  attestation:\n    pin_signers: true\n", true, "unset"],
  ["user-bad-layer-root", "defaults:\n  attestation:\n    layer_roots: {team: '../x'}\n", true, "refused"],
  ["user-dup-defaults", "defaults:\n  attestation:\n    policy: none\ndefaults:\n  attestation:\n    policy: require\n", true, "refused"],
  ["user-dup-attestation", "defaults:\n  attestation:\n    policy: none\n  attestation:\n    policy: require\n", true, "refused"],
  ["ws-dup-attestation", "defaults:\n  attestation:\n    policy: none\n  attestation:\n    policy: require\n", false, "refused"],
  ["ancestor-ws-valid", "defaults:\n  attestation:\n    policy: warn\n", false, "warn"],
  ["top-level-merge-ws", "<<: {defaults: {attestation: {policy: require}}}\n", false, "require"],
  ["merge-seq-ws", "defaults:\n  <<: [{attestation: {policy: warn}}, {attestation: {policy: require}}]\n", false, "warn"],
  ["merge-explicit-wins-ws", "defaults:\n  <<: {attestation: {policy: require}}\n  attestation: {policy: warn}\n", false, "warn"],
  ["user-two-merges", "defaults:\n  <<: {attestation: {policy: none}}\n  <<: {attestation: {policy: require}}\n", true, "refused"],
  ["ws-two-merges", "defaults:\n  <<: {attestation: {policy: none}}\n  <<: {attestation: {policy: require}}\n", false, "refused"],
  ["ws-anchor-dup-inside", "profiles:\n  p: &a {attestation: {policy: none, policy: require}}\ndefaults:\n  attestation: {policy: warn}\n", false, "refused"],
  ["ws-dup-in-unrelated", "profiles:\n  p:\n    include: [a]\n    x: {k: 1, k: 2}\ndefaults:\n  attestation: {policy: warn}\n", false, "refused"],
  ["ws-alias-block-dup", "profiles:\n  p: {x: &b {policy: none, policy: require}}\ndefaults:\n  attestation: *b\n", false, "refused"],
  ["ws-quoted-dup", 'defaults:\n  attestation: {policy: warn}\n  "attestation": {policy: none}\n', false, "refused"],
  ["user-merge-dup-via-anchor", "defaults:\n  <<: [{attestation: {policy: none}}, {attestation: {policy: require}}]\n", true, "refused"],
  ["ancestor-ws-broken", "defaults:\n  attestation:\n    policy: strict\n", false, "refused"],
  ["ws-self-merge", "defaults: &d\n  <<: *d\n", false, "refused"],
  ["ws-nested-merge-cycle", "a: &a {x: &b {<<: *a}}\ndefaults: *b\n", false, "refused"],
  ["user-alias-cycle", "defaults: &d {attestation: *d}\n", true, "refused"],
  // The SDK reads no machine file; the same text as a workspace file.
  ["machine-alias-cycle", "a: &a [*a]\ndefaults: {attestation: {policy: warn}}\n", false, "refused"],
  ["ws-billion-laughs", billionLaughs(), false, "refused"],
  ["ws-merge-chain-2000", mergeChain(2000), false, "refused"],
  ["user-defaults-scalar", "defaults: 3\n", true, "refused"],
  ["ws-defaults-scalar", "defaults: 3\n", false, "refused"],
  ["ws-top-level-sequence", "- defaults:\n    attestation: {policy: none}\n", false, "refused"],
  ["ws-top-level-scalar", "policy\n", false, "refused"],
  ["ws-profiles-scalar-include", "profiles:\n  p:\n    include: a\ndefaults:\n  attestation: {policy: warn}\n", false, "refused"],
  ["ws-targets-mapping", "targets: {a: 1}\n", false, "refused"],
  ["ws-registry-sequence", "defaults:\n  registry: [a]\n", false, "refused"],
  ["ws-null-sections", "defaults:\nprofiles:\ntargets:\n", false, "unset"],
];

// billionLaughs and mergeChain write the documents of the policyscenarios
// rows of those names.
function billionLaughs(): string {
  let b = "profiles:\n  l0: &l0 [lol]\n";
  for (let i = 1; i <= 9; i++) b += `  l${i}: &l${i} [${Array.from({ length: 10 }, () => `*l${i - 1}`).join(",")}]\n`;
  return b + "defaults:\n  attestation: {policy: warn}\n";
}

function mergeChain(n: number): string {
  let b = "profiles:\n  m0: &m0 {attestation: {policy: require}}\n";
  for (let i = 1; i < n; i++) b += `  m${i}: &m${i} {<<: *m${i - 1}}\n`;
  return b + `defaults:\n  <<: *m${n - 1}\n`;
}

describe("the policyscenarios cases of one sync.yaml", () => {
  for (const [name, text, user, want] of SCENARIOS) {
    it(name, () => expect(outcome(text, user)).toBe(want));
  }
});

describe("the forms of review round 1 of #274", () => {
  it("reads a flow block and a quoted key as Go does, and refuses a repeated key", () => {
    expect(outcome("defaults:\n  attestation: {policy: require}\n", true)).toBe("require");
    expect(outcome('defaults:\n  attestation:\n    "policy": require\n', true)).toBe("require");
    expect(outcome("defaults:\n  'attestation':\n    policy: 'require'\n", true)).toBe("require");
    expect(outcome("defaults:\n  attestation:\n    policy: require\n    policy: none\n", true)).toBe("refused");
    expect(outcome("defaults: {attestation: {\n  policy: require}}\n", true)).toBe("require");
    expect(outcome("defaults:\n  attestation:\n  - policy\n", true)).toBe("refused");
  });

  it("refuses every construct the SDK does not parse, so no block is dropped", () => {
    const refused = [
      "defaults:\n  attestation: &a\n    policy: require\n",
      "defaults:\n  attestation: !!map {policy: require}\n",
      "defaults:\n  attestation:\n    policy: !!str require\n",
      "defaults:\n  attestation:\n    policy: |\n      require\n",
      "defaults:\n  attestation:\n    policy: >\n      require\n",
      "defaults:\n  attestation:\n    policy: re\n      quire\n",
      "defaults:\n  ? attestation\n  : {policy: require}\n",
      "%YAML 1.2\n---\ndefaults: {}\n",
      "defaults: {}\n---\ndefaults: {}\n",
      "defaults:\n\tattestation: {policy: require}\n",
      'defaults:\n  attestation:\n    policy: "require\n',
      "defaults:\n  attestation: {policy require}\n",
      "defaults:\n  attestation:\n    policy: a: b\n",
      "defaults:\n  attestation:\n      policy: require\n    overlay: allow\n",
    ];
    for (const text of refused) expect(outcome(text, false), text).toBe("refused");
  });

  it("decodes each key by the type Go requires", () => {
    expect(readAttestationBlock("defaults:\n  attestation:\n    pin_signers: True\n    root_max_age: 0s\n", "f", false)).toEqual({
      pin_signers: true,
      root_max_age: "0s",
    });
    // A bare 0 is an integer to gopkg.in/yaml.v3, which the Go reader refuses.
    expect(outcome("defaults:\n  attestation:\n    root_max_age: 0\n", false)).toBe("refused");
    for (const text of [
      "defaults:\n  attestation:\n    pin_signers: yes\n",
      "defaults:\n  attestation:\n    policy_file: 12\n",
      "defaults:\n  attestation:\n    policy_file: 2024-01-02\n",
      "defaults:\n  attestation:\n    root_max_age: soon\n",
      "defaults:\n  attestation:\n    overlay: maybe\n",
      "defaults:\n  attestation:\n    layer_roots: [a]\n",
      "defaults:\n  attestation:\n    layer_roots: {team: 1}\n",
      "defaults:\n  attestation:\n    unknown: x\n",
      "defaults:\n  attestation: require\n",
    ]) {
      expect(outcome(text, false), text).toBe("refused");
    }
    expect(readAttestationBlock("defaults:\n  attestation:\n    policy: ~\n    overlay: deny\n    pin_signers: true\n", "f", true)).toEqual({
      overlay: "deny",
      pin_signers: true,
    });
  });

  it("applies the Known keys rule to the user's file alone", () => {
    expect(outcome("defaults:\n  registry: x\nother: 1\n", true)).toBe("refused");
    expect(outcome("defaults:\n  registry: x\nother: 1\n", false)).toBe("unset");
    expect(outcome("defaults:\n  default_harness: x\n", true)).toBe("refused");
  });

  it("resolves plain-scalar tags as gopkg.in/yaml.v3", () => {
    const tag = (v: string) => tagOf({ kind: "scalar", value: v, quoted: false });
    expect(["", "~", "null", "NULL"].map(tag)).toEqual(["null", "null", "null", "null"]);
    expect(["true", "False", "yes", "on"].map(tag)).toEqual(["bool", "bool", "str", "str"]);
    expect(["12", "-0x1f", "0o17", "1_000"].map(tag)).toEqual(["int", "int", "int", "int"]);
    expect(["1.5", ".inf", "1e3", "2024-01-02", "require"].map(tag)).toEqual(["float", "float", "float", "timestamp", "str"]);
    expect(tagOf({ kind: "scalar", value: "12", quoted: true })).toBe("str");
  });
});

// Review round 2 of #274 (N1): a double-quoted scalar takes the escapes of
// gopkg.in/yaml.v3 and no others, so \/, which JSON admits, refuses the file
// as it refuses it in Go.
describe("escapes of a double-quoted scalar", () => {
  const value = (q: string) => readAttestationBlock(`defaults:\n  attestation: {policy_file: ${q}}\n`, "/w/sync.yaml", false)?.policy_file;
  it("refuses an escape that yaml.v3 does not define", () => {
    for (const q of ['"\\/x"', '"\\q"', '"\\x4"', '"\\uD800"', '"\\U00110000"', '"\\u00"']) {
      expect(outcome(`defaults:\n  attestation: {policy_file: ${q}}\n`, false), q).toBe("refused");
    }
  });
  it("decodes the escapes that yaml.v3 defines", () => {
    expect(value('"a\\tb\\x41\\u00e9\\U0001F600\\_\\N\\L\\P\\e\\0\\ \\"\\\\\\\'"')).toBe(
      "a\tbA\u00e9\u{1F600}\u00a0\u0085\u2028\u2029\u001b\u0000 \"\\'",
    );
    expect(value('"a\tb"')).toBe("a\tb");
  });
  it("refuses a character that a YAML stream may not hold", () => {
    expect(outcome("defaults:\n  attestation:\n    policy_file: a\u0001b\n", false)).toBe("refused");
  });
});

// Deep nesting refuses with config.attestation_policy_unavailable rather
// than escaping as a RangeError, in a sync.yaml and in a policy file.
describe("deep nesting", () => {
  for (const depth of [20_000, 100_000]) {
    it(`refuses ${depth} levels of a flow sequence or mapping, and of block indentation`, () => {
      expect(outcome(`defaults:\n  attestation: ${"[".repeat(depth)}\n`, false)).toBe("refused");
      expect(outcome(`defaults:\n  attestation: ${"{a: ".repeat(depth)}b${"}".repeat(depth)}\n`, false)).toBe("refused");
      expect(outcome(`x: ${"[".repeat(depth)}${"]".repeat(depth)}\n`, true)).toBe("refused");
    });
  }
  it("refuses block indentation deeper than the bound", () => {
    const lines = Array.from({ length: 2_000 }, (_, i) => `${" ".repeat(i)}k${i}:`);
    expect(outcome(lines.join("\n") + "\n", false)).toBe("refused");
  });
});
