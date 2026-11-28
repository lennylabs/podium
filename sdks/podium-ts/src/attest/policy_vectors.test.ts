// Runs the Go-generated pattern and policy resolution vectors of the §4.7.11
// consumer trust policy through the TypeScript port.
//
// Spec: §4.7.11 (Consumer trust policy, Policy sources, Attestation check step 1)

import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";

import { matchPattern, newPolicyFile, parsePolicyDocument, plan, Policy, type Mode, type Source } from "./policy.js";
import { embeddedPublicGoodRoot } from "./roots.js";

const CONSUMER = JSON.parse(readFileSync(new URL("../../../../test/vectors/attestation-consumer.json", import.meta.url), "utf-8"));

describe("pattern vectors", () => {
  for (const c of CONSUMER.pattern_match) {
    it(c.name, () => expect(matchPattern(c.pattern, c.id)).toBe(c.match));
  }
});

async function policyOf(sources: Array<{ class: "user" | "repository"; default_mode: string; files: string[] }>) {
  const out: Source[] = [];
  for (const [i, s] of sources.entries()) {
    const files = [];
    for (const [j, text] of s.files.entries()) {
      const doc = await parsePolicyDocument(new TextEncoder().encode(text));
      files.push(
        await newPolicyFile(`source${i}-file${j}`, doc, async () => {
          throw new Error("no instance file in a vector");
        }, embeddedPublicGoodRoot),
      );
    }
    out.push({ class: s.class, name: `source ${i}`, defaultMode: s.default_mode as Mode, files });
  }
  return new Policy(out);
}

describe("policy resolution vectors", () => {
  for (const c of CONSUMER.policy_resolution) {
    it(c.name, async () => {
      const policy = await policyOf(c.sources);
      for (const want of c.ids) {
        const r = policy.resolve(want.id);
        const fileCount = c.sources.reduce((n: number, s: { files: string[] }) => n + s.files.length, 0);
        const indexes = Array.from({ length: fileCount }, (_, f) => r.matches.find((m) => m.fileIndex === f)?.index ?? -1);
        expect([r.mode, r.userMode, indexes]).toEqual([want.mode, want.user_mode, want.rule_indexes]);
        const checked = r.mode === "warn" || r.mode === "require";
        expect(checked).toBe(want.checked);
        if (!checked) continue;
        const p = plan(r);
        expect([p.failure?.code ?? "", p.failure?.constraint ?? ""]).toEqual([want.step1_code, want.step1_constraint]);
        expect(p.plan.enforced.map((m) => [m.fileIndex, m.index])).toEqual(want.enforced);
        expect(p.plan.reported.map((m) => [m.fileIndex, m.index])).toEqual(want.reported);
        expect(p.plan.warnings.map((w) => w.constraint)).toEqual(want.warnings);
      }
    });
  }
});
