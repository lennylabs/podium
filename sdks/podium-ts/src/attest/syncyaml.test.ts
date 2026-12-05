// The defaults.attestation reader of the TypeScript SDK against the Go
// reader: the cases of internal/testharness/policyscenarios that a single
// sync.yaml decides, the forms of review round 1 of #274, the plain-scalar
// tags of gopkg.in/yaml.v3, and the constructs the SDK refuses because it
// carries no YAML library.
//
// Spec: §7.5.2 (defaults.attestation), §4.7.11 (Known keys), §7.6.3

import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";

import { parseGoDuration, parseGoDurationNs } from "./record_lock.js";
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
      // A key that breaks the §4.6 layer ID rule names no layer.
      "defaults:\n  attestation:\n    layer_roots: {Team: x}\n",
      "defaults:\n  attestation:\n    layer_roots: {overlay: x}\n",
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
    expect(tag("<<")).toBe("merge");
  });
});

// The schema decode of Go and the rules of its scanner that a fuzz of the
// readers found the reader departing from; each outcome is Go's
// (pkg/sync.ReadAttestationBlock). Go reads a nested field of the schema by
// its type, also through a merge key, and takes a merge key's value only as
// a mapping or a sequence of mappings.
//
// Spec: §7.5.2 (defaults.attestation), §7.6.3
describe("yaml.v3 parity", () => {
  const flow = "defaults: {attestation: {policy: require}}\n";
  const cases: Array<[string, string]> = [
    ["profiles:\n  <<: {p: {include: [a]}}\n" + flow, "require"],
    ["profiles:\n  <<: {p: {include: {a: b}}}\n" + flow, "refused"],
    ["profiles:\n  p: {<<: [{target: [a]}]}\n" + flow, "refused"],
    ["targets:\n  - id: t\n    <<: ~\n" + flow, "refused"],
    ["targets:\n  - id: t\n    <<: []\n" + flow, "require"],
    ["targets:\n  - id: t\n    plugins: [{name: a, include: [x]}]\n    git: {remote: r, branch: main}\n" + flow, "require"],
    [
      "targets:\n  - id: t\n    workflow: {prepare: [{run: [git], timeout: 30s, continue_on_error: false, skip_if_no_changes: 'no'}]}\n" + flow,
      "require",
    ],
    ["targets:\n  - id: t\n    workflow: {prepare: [{timeout: [1]}]}\n" + flow, "refused"],
    ["targets:\n  - id: t\n    workflow: {prepare: [{skip_if_no_changes: 1}]}\n" + flow, "refused"],
    ["targets:\n  - id: t\n    workflow: {prepare: x}\n" + flow, "refused"],
    ["targets:\n  - id: t\n    workflow: [x]\n" + flow, "refused"],
    ["defaults: {attestation: {policy: require, policy_file: -}}\n", "require"],
    ["defaults: {attestation: {policy: require, policy_file: a{}}\n", "refused"],
    ["defaults:\n  registry: ]\n  attestation: {policy: require}\n", "refused"],
    ["defaults:\n  registry: :\n  attestation: {policy: require}\n", "refused"],
    ["defaults:\n  registry: :x\n  attestation: {policy: require}\n", "require"],
    ["defaults:\n  registry: -x\n  attestation: {policy: require}\n", "require"],
    ["defaults:\n  -\tx: 1\n  attestation: {policy: require}\n", "refused"],
    ['defaults:\n  attestation: {policy: require, overlay: "al\nlow"}\n', "refused"],
    ["defaults:\n  attestation: {policy: require, # c\n    overlay: allow}\n", "require"],
    ["defaults:\n  attestation: {policy: require,\n# c\n    overlay: allow}\n", "require"],
    ["defaults:\n  attestation: {policy: require\n    }\n", "require"],
    ["defaults:\n  attestation: {policy: require, layer_roots: {<<: x}}\n", "refused"],
    ["defaults:\n  attestation:\n    policy: require\n    layer_roots: {team: <<}\n", "refused"],
    ["defaults:\n  attestation:\n    policy: require\n    pin_signers: <<\n", "refused"],
  ];
  for (const [text, want] of cases) {
    it(JSON.stringify(text), () => {
      expect(outcome(text, false)).toBe(want);
    });
  }

  // Review of #282: the forms the second review found the reader departing
  // from Go on, each outcome Go's.
  const block = "defaults:\n  attestation:\n    policy: require\n";
  it("refuses a tab after a sequence entry, also at the end of the line", () => {
    for (const entry of ["- \t", "-\t", "- - \t", "- \t# c", "- \tx"]) {
      expect(outcome(`targets:\n${entry}\n${block}`, false), entry).toBe("refused");
    }
    expect(outcome(`listing_budgets:\n- x\t\n${block}`, false)).toBe("require");
  });
  it("refuses a # that begins a token of a flow collection", () => {
    for (const flow of ["{#x: 1}", "[a,#b]", "{a: b,#: c}", '{a: "b"#c\n}']) {
      expect(outcome(`listing_budgets: ${flow}\n${block}`, false), flow).toBe("refused");
    }
    expect(outcome(`listing_budgets: {a: b#c}\n${block}`, false)).toBe("require");
  });
  it("resolves the integer, float, and timestamp forms of yaml.v3", () => {
    const tag = (v: string) => tagOf({ kind: "scalar", value: v, quoted: false });
    expect(["0X1", "0B1", "0O7", "+_1", "-_1", "0x_1", "1__0", "-0B1"].map(tag)).toEqual(Array(8).fill("int"));
    expect(["08", "99999999999999999999", "1.", "+.5e3"].map(tag)).toEqual(Array(4).fill("float"));
    expect(["_1", "0b2", "1e400", ".٣", "0X", "+-1"].map(tag)).toEqual(Array(6).fill("str"));
    expect(["0000-01-01", "0000-02-29", "2000-02-29", "2001-1-1T1:2:3Z", "2001-01-01 23:59:59.5"].map(tag)).toEqual(Array(5).fill("timestamp"));
    expect(["1900-02-29", "2001-13-01", "2001-01-01 24:00:00", "2001-02-30"].map(tag)).toEqual(Array(4).fill("str"));
  });
  it("refuses a key longer than 1024 characters", () => {
    expect(outcome(`${"k".repeat(1024)}: 1\n${block}`, false)).toBe("require");
    expect(outcome(`${"k".repeat(1025)}: 1\n${block}`, false)).toBe("refused");
    expect(outcome(`"${"k".repeat(1023)}": 1\n${block}`, false)).toBe("refused");
    expect(outcome(`x: {${"k".repeat(1025)}: 1}\n${block}`, false)).toBe("refused");
  });
  it("decodes the bytes of a file as UTF-8 and refuses bytes that are no UTF-8", () => {
    const bytes = (...parts: Array<string | number[]>) =>
      new Uint8Array(parts.flatMap((p) => (typeof p === "string" ? [...new TextEncoder().encode(p)] : p)));
    const read = (b: Uint8Array) => {
      try {
        return readAttestationBlock(b, "sync.yaml", false)?.policy ?? "unset";
      } catch (e) {
        expect((e as { code?: string }).code).toBe("config.attestation_policy_unavailable");
        return "refused";
      }
    };
    expect(read(bytes(block))).toBe("require");
    expect(read(bytes([0xef, 0xbb, 0xbf], block))).toBe("require");
    for (const bad of [[0xff], [0xc0, 0xaf], [0xe0, 0x80, 0xaf], [0xed, 0xa0, 0x80], [0xf4, 0x90, 0x80, 0x80], [0xe2, 0x82]]) {
      expect(read(bytes("# ", bad, "\n", block)), JSON.stringify(bad)).toBe("refused");
    }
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

// The sync_yaml_block vectors, which Go generates from
// pkg/sync.ReadAttestationBlock: an empty value is never unset, no
// surrounding whitespace is removed, a layer ID is a string, and a key or a
// layer given twice refuses the file.
//
// Spec: §4.7.11 (Keys), §7.5 (Author attestation), §7.5.2 (defaults.attestation)
describe("sync_yaml_block vectors", () => {
  const consumer = JSON.parse(readFileSync(new URL("../../../../test/vectors/attestation-consumer.json", import.meta.url), "utf-8"));
  // The cases Go reads through a construct this reader refuses because it
  // carries no YAML library (§7.6.3), which fails closed. The reader refuses
  // no case that Go refuses.
  const subsetRefused: Record<string, string> = {
    "accepted-layer-root-tagged-str-key": "a tag",
    "alias-of-no-anchor-later": "a second document",
    "anchor-after-bad-document": "a second document",
    "block-scalar-tab-after-header": "a block scalar",
    "comment-tab-line-after-document-start": "a tab in indentation",
    "comment-tab-line-between-comments": "a tab in indentation",
    "directive-tab-before-comment": "a directive",
    "document-second-bad": "a document marker after content",
    "document-second-marker": "a second document",
    "flow-hash-layer-roots": "a comment inside a flow collection",
    "key-tagged-seq-profile": "a tag",
    "flow-value-spans-lines-ls": "a scalar that spans lines",
    "tag-handle-not-closed": "a tag",
    "tag-tab-after": "a tag",
    "value-binary-timeout": "a tag",
  };
  for (const c of consumer.sync_yaml_block) {
    it(c.name, () => {
      let keys;
      try {
        keys = readAttestationBlock(c.text, "sync.yaml", false);
      } catch (e) {
        expect((e as { code?: string }).code).toBe("config.attestation_policy_unavailable");
        expect(c.code === "config.attestation_policy_unavailable" || Object.hasOwn(subsetRefused, c.name)).toBe(true);
        return;
      }
      expect(c.code).toBe("");
      expect(Object.hasOwn(subsetRefused, c.name)).toBe(false);
      expect(keys !== undefined).toBe(c.block);
      if (keys === undefined) return;
      const age = keys.root_max_age;
      // root_max_age_ns is a string in the table, compared exactly; a JS
      // number cannot tell 2^63-1 from 2^63.
      expect({
        policy: keys.policy ?? "",
        policy_file: keys.policy_file ?? "",
        trusted_root_file: keys.trusted_root_file ?? "",
        root_max_age_set: age !== undefined,
        root_max_age_ns: age === undefined ? "0" : String(parseGoDurationNs(age)),
        overlay: keys.overlay ?? "",
        layer_roots: keys.layer_roots ?? {},
        pin_signers: keys.pin_signers ?? false,
      }).toEqual({
        policy: c.policy,
        policy_file: c.policy_file,
        trusted_root_file: c.trusted_root_file,
        root_max_age_set: c.root_max_age_set,
        root_max_age_ns: c.root_max_age_ns,
        overlay: c.overlay,
        layer_roots: c.layer_roots,
        pin_signers: c.pin_signers,
      });
    });
  }
  it("holds root_max_age_ns as a string, so 2^63-1 is compared exactly", () => {
    const largest = consumer.sync_yaml_block.find((c: { name: string }) => c.name === "accepted-root-max-age-largest");
    expect(largest.root_max_age_ns).toBe("9223372036854775807");
  });
});

// The SDK reads a Go duration as Go's time.ParseDuration does, its overflow
// included; each outcome below is Go's.
//
// Spec: §13.12
describe("Go durations", () => {
  const accepted: Array<[string, bigint]> = [
    ["0", 0n],
    ["-0", 0n],
    ["+5s", 5_000_000_000n],
    ["1h30m", 5_400_000_000_000n],
    [".5h1.5m", 1_890_000_000_000n],
    ["1.s", 1_000_000_000n],
    ["1µs2μs3us", 6_000n],
    ["9223372036854775807ns", (1n << 63n) - 1n],
    ["-9223372036854775808ns", -(1n << 63n)],
    ["2562047h47m16.854775807s", (1n << 63n) - 1n],
    ["0.000000000000000000001s", 0n],
    ["1.00000000000000000000000000001s", 1_000_000_000n],
    ["1.99999999999999999999999s", 2_000_000_000n],
    ["0.12345678901234567890123h", 444_444_440_444n],
  ];
  for (const [text, ns] of accepted) {
    it(`accepts ${JSON.stringify(text)}`, () => {
      expect(parseGoDurationNs(text)).toBe(ns);
      expect(parseGoDuration(text)).toBe(Number(ns) / 1e6);
    });
  }
  const refused = [
    "", "+", "1", ".", ".s", "1x", "1hx", " 1s", "1s ", "1s\n", "1m5", "9223372036854775808ns",
    "2562047h47m16.854775808s", "3000000h", "9223372036.854775809s", "2562047h2562047h", "99999999999999999999ns",
    "-9223372036854775809ns", "\u0661s", "1toString",
  ];
  for (const text of refused) {
    it(`refuses ${JSON.stringify(text)}`, () => {
      expect(parseGoDurationNs(text)).toBeUndefined();
      expect(parseGoDuration(text)).toBeUndefined();
    });
  }
});

// White space and line breaks as gopkg.in/yaml.v3 reads them: a space and a
// tab are white space, every other space character is text, and CR, U+0085,
// U+2028, and U+2029 end a line, so a project's stricter policy is never
// dropped and a user's value is never read through a space Go keeps.
//
// Spec: §7.5.2 (defaults.attestation), §4.7.11 (Known keys), §7.6.3
describe("white space and line breaks", () => {
  it("reads the block after a U+0085 line break, as Go does", () => {
    expect(readAttestationBlock("\u0085defaults:\n  attestation:\n    policy: require\n", "sync.yaml", false)?.policy).toBe("require");
  });
  it("refuses a Unicode space around a value or before a key of the user's own file", () => {
    for (const text of [
      "defaults:\n  attestation:\n    overlay: allow \n",
      "defaults:\n  attestation:\n    policy:  require\n",
      "defaults:\n  attestation:\n     policy: require\n",
      " defaults:\n  attestation:\n    policy: require\n",
      "　defaults:\n  attestation:\n    policy: require\n",
      "defaults:\n  ﻿attestation:\n    policy: require\n",
    ]) {
      expect(outcome(text, true), JSON.stringify(text)).toBe("refused");
    }
  });
  it("refuses a second byte order mark at the start of the stream, never reading it as no block", () => {
    expect(readAttestationBlock("\ufeffdefaults:\n  attestation:\n    policy: require\n", "sync.yaml", false)?.policy).toBe("require");
    for (const n of [2, 3]) {
      expect(outcome(`${"\ufeff".repeat(n)}defaults:\n  attestation:\n    policy: require\n`, false)).toBe("refused");
    }
  });
  it("refuses a line whose leading blanks hold a tab, also a blank or comment line, in either file", () => {
    for (const line of ["\t", " \t", "\t ", "\t# c", "  \t# c"]) {
      for (const user of [true, false]) {
        expect(outcome(`defaults:\n${line}\n  attestation:\n    policy: require\n`, user), JSON.stringify(line)).toBe("refused");
      }
    }
    expect(outcome("defaults:\n  # a\tb\n  attestation:\n    policy: require\n", false)).toBe("require");
  });
  it("reads a long run of blanks or slashes in linear time", () => {
    const start = Date.now();
    expect(outcome(`defaults:\n  attestation:\n    policy_file: a${" \t".repeat(100_000)}b\n`, false)).toBe("unset");
    expect(outcome(`defaults:\n  attestation: {policy_file: a${" ".repeat(200_000)}b}\n`, false)).toBe("unset");
    expect(outcome(`defaults:\n  attestation:\n    policy_file${" ".repeat(200_000)}x\n`, false)).toBe("refused");
    expect(outcome(`defaults:\n  attestation:\n    layer_roots: {team: a${"/".repeat(200_000)}b}\n`, false)).toBe("refused");
    expect(Date.now() - start).toBeLessThan(2_000);
  });
});
