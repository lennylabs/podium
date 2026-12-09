// The §4.7.11 consumer procedure of the TypeScript SDK on a registry-served
// record: the well-formed rule, the request binding, and the attestation
// check, after the §4.7.10 delivery check and before the client returns,
// caches, or writes any byte of the record. Mirrors pkg/attest/consumer.go.

import { CODE_USE_VIOLATION, Settings as CryptoSettings, profileRefusal } from "../crypto_profile.js";
import {
  AttestationFailure,
  C,
  CODE_ATTESTATION_INVALID,
  CODE_ATTESTATION_MISMATCH,
  CODE_ATTESTATION_MISSING,
  CODE_ATTESTATION_ROOT_STALE,
  CODE_ATTESTATION_UNTRUSTED,
  CODE_REGISTRY_UNREACHABLE,
  fail,
} from "./failure.js";
import {
  checkDocumentSlots,
  checkManifestBody,
  expectedSubjectName,
  fileDigest,
  packageDigestPairs,
  type Candidate,
  readLifecycle,
  readReferences,
  type CheckedRecord,
} from "./record.js";
import { ClientVersionUnsupported } from "../errors.js";
import { bindRequest, checkRecordPaths, checkRequestedID, type Request } from "./request.js";
import { plan, PUBLIC_GOOD, ruleOf, type Policy, type PolicyFile, type Requirement, type Resolution, type RuleMatch, type Signer } from "./policy.js";
import {
  acceptsSigner,
  AttestationRefusal,
  laterReason,
  lists,
  verifyCertificateBundle,
  verifyKeySignedBundle,
  type Reason,
  type Verified,
} from "./verify.js";

// DEFAULT_MAX_BUNDLE_BYTES is the §13.12 default of
// PODIUM_ATTESTATION_MAX_BYTES.
export const DEFAULT_MAX_BUNDLE_BYTES = 1 << 20;

// BundleNotFound reports a digest the registry answers with not found, and
// BundleUnavailable a registry that answered with a 5xx status. Each makes
// its reference unusable, and the check goes on with the others.
export class BundleNotFound extends Error {}
export class BundleUnavailable extends Error {}

// BundleSource supplies a bundle by its attestation digest. It throws
// BundleNotFound, BundleUnavailable, an AttestationFailure with a code of its
// own, or any other error for a registry it cannot reach.
export interface BundleSource {
  bundle(digest: string): Promise<Uint8Array>;
}

// Delivery is one record a client received: the request it sent, the
// verified record, and the exact-name members of the response.
export interface Delivery {
  request: Request;
  record: CheckedRecord;
  members: Map<string, unknown>;
}

export interface AcceptedBundle {
  digest: string;
  predicateType: string;
  instance: string;
  issuer: string;
  identity: string;
}

export interface CheckResult {
  resolution: Resolution;
  checked: boolean;
  candidates: string[];
  subjectName: string;
  packageDigest: string;
  accepted: AcceptedBundle[];
  warnings: AttestationFailure[];
}

// Observation is what one fetched bundle showed for one signer of a
// requirement in step 10. Each flag holds only when the ones before it hold.
export interface Observation {
  verified: boolean;
  reason?: Reason;
  accepted: boolean;
  predicateType: boolean;
  subject: boolean;
  // profile is why the cryptography profile kept a bundle that met the
  // requirement otherwise from meeting it.
  profile?: string;
}

// requirementFailure chooses the outcome of a requirement from its
// observations: undefined when one meets it, and otherwise the failure of the
// observation that came closest.
//
// Spec: §4.7.11 (Attestation check, step 10)
export function requirementFailure(obs: Observation[]): AttestationFailure | undefined {
  let best = 0;
  let reason: Reason | "" = "";
  for (const o of obs) {
    if (o.subject) return undefined;
    if (o.predicateType) best = Math.max(best, 3);
    else if (o.accepted) best = Math.max(best, 2);
    else if (o.verified) best = Math.max(best, 1);
    else if (o.reason) reason = laterReason(reason, o.reason);
  }
  if (best === 3) return fail(CODE_ATTESTATION_MISMATCH, C.subject, "no accepted bundle lists the expected subject with a candidate package digest");
  if (best === 2) return fail(CODE_ATTESTATION_MISMATCH, C.predicateType, "an accepted bundle carries another predicate type");
  if (best === 1) return fail(CODE_ATTESTATION_UNTRUSTED, C.signer, "no bundle is accepted for a signer of the requirement");
  return fail(CODE_ATTESTATION_INVALID, reason || "signature", "no bundle verifies for a signer of the requirement");
}

// profileFailure is the failure of a check that the cnsa2 profile kept a
// bundle from meeting: materialize.crypto_profile_violation with
// details.surface attestation, a warning under warn as every failure is.
//
// Spec: §4.7.11 (Cryptography profile), §6.10
export function profileFailure(detail: string): AttestationFailure {
  return new AttestationFailure(
    CODE_USE_VIOLATION,
    "",
    `${detail}; add attestation to PODIUM_CRYPTO_EXCEPTIONS, or sign with an ML-DSA-87 key and sha384 subject digests`,
    { surface: "attestation" },
  );
}

interface Fetched {
  digest: string;
  raw: Uint8Array;
}

function asFailure(err: unknown): AttestationFailure {
  return err instanceof AttestationFailure ? err : fail(CODE_ATTESTATION_INVALID, "", "the attestation check failed");
}

// Checker runs the consumer procedure. It memoizes the verification of a
// bundle under one trusted root or one key, so a record delivered again does
// not repeat it.
export class Checker {
  private readonly memo = new Map<string, Promise<Verified>>();

  constructor(
    readonly policy: Policy | undefined,
    readonly bundles: BundleSource | undefined,
    readonly maxBytes = DEFAULT_MAX_BUNDLE_BYTES,
    readonly crypto: CryptoSettings = new CryptoSettings(),
  ) {}

  // resolve returns the resolution of an ID, none when the checker holds no
  // policy.
  resolve(id: string): Resolution {
    return this.policy?.resolve(id) ?? { id, mode: "none", userMode: "none", matches: [], ruleKey: "default" };
  }

  // verify runs the procedure on one delivery. The well-formed rule and the
  // request binding run under every mode and refuse with
  // materialize.request_mismatch. The attestation check runs when the
  // requested ID resolves to a mode above none: under require a failure is
  // thrown, and under warn it is a warning of the result.
  //
  // Spec: §4.7.11 (Well-formed requests and records, Request binding,
  // Attestation check)
  async verify(d: Delivery): Promise<CheckResult> {
    checkRequestedID(d.request.id);
    checkRecordPaths(d.record.resources.keys());
    bindRequest(d.request, {
      id: d.record.id,
      version: d.record.version,
      contentHash: d.record.content_hash,
      contentDigest: d.record.content_digest,
      recordVersion: d.record.record_version,
      layer: d.record.layer,
    });
    const res: CheckResult = {
      resolution: this.resolve(d.request.id),
      checked: false,
      candidates: [],
      subjectName: "",
      packageDigest: "",
      accepted: [],
      warnings: [],
    };
    if (res.resolution.mode !== "warn" && res.resolution.mode !== "require") return res;
    res.checked = true;
    try {
      await this.check(d, res);
    } catch (err) {
      // spec: §7.2.3 — a client version refusal of a bundle fetch is raised as
      // it is under every mode, never turned into an attestation code or a
      // warning.
      if (err instanceof ClientVersionUnsupported) throw err;
      if (res.resolution.mode === "require") throw asFailure(err);
      res.warnings.push(asFailure(err));
    }
    return res;
  }

  private async check(d: Delivery, res: CheckResult): Promise<void> {
    const p = plan(res.resolution);
    res.warnings.push(...p.plan.warnings);
    if (p.failure) throw p.failure;
    checkDocumentSlots(d.record);
    checkManifestBody(d.record);
    const life = readLifecycle(d.members);
    const pairs = await packageDigestPairs(d.record, life);
    res.candidates = pairs.map((c) => c.digest);
    res.subjectName = expectedSubjectName(d.request.id, d.record);
    const bundles = await this.fetch(d.members);
    for (const m of p.plan.enforced) await this.applyRule(m, bundles, res, pairs);
    for (const m of p.plan.reported) {
      try {
        await this.applyRule(m, bundles, res, pairs);
      } catch (err) {
        res.warnings.push(asFailure(err));
      }
    }
  }

  private async applyRule(m: RuleMatch, bundles: Fetched[], res: CheckResult, pairs: Candidate[]): Promise<void> {
    // Step 9: a rule whose signer names public-good fails while that root is
    // past its maximum age.
    const pg = m.file.instance(PUBLIC_GOOD);
    const namesPublicGood = ruleOf(m).requirements.some((r) => r.signers.some((s) => !s.publicKey && s.instance === PUBLIC_GOOD));
    if (namesPublicGood && pg?.stale?.()) {
      throw fail(CODE_ATTESTATION_ROOT_STALE, "", "the public-good root is past its maximum age");
    }
    // Every bundle that met a requirement is recorded, and the package digest
    // is the first candidate, in candidate order, that a bundle meeting the
    // first requirement lists, so neither depends on the order of the
    // references, as in the Go consumer.
    //
    // Spec: §4.7.11 (Attestation check, step 10), §7.5.3 (Attestation members)
    for (const req of ruleOf(m).requirements) {
      const met = await this.meetRequirement(m.file, req, bundles, res.subjectName, pairs);
      if (res.packageDigest === "") {
        res.packageDigest = res.candidates.find((c) => met.some((a) => a.candidate === c)) ?? "";
      }
      for (const a of met) res.accepted.push(a.bundle);
    }
  }

  // fetch applies steps 7 and 8: the usable references and their bundles,
  // each checked for its size and its digest. A reference whose bundle is not
  // found, unavailable, unreachable, or not cached is unusable, and the others
  // are still fetched.
  private async fetch(members: Map<string, unknown>): Promise<Fetched[]> {
    const refs = readReferences(members);
    if (refs.length === 0) throw fail(CODE_ATTESTATION_MISSING, "", "the record carries no usable attestation reference");
    if (!this.bundles) throw fail(CODE_ATTESTATION_MISSING, "", "the client has no bundle source");
    const out: Fetched[] = [];
    let unreachable = false;
    for (const digest of refs) {
      let raw: Uint8Array;
      try {
        raw = await this.bundles.bundle(digest);
      } catch (err) {
        // spec: §7.2.3 — a client version refusal is no attestation outcome.
        if (err instanceof ClientVersionUnsupported) throw err;
        if (err instanceof BundleNotFound || err instanceof BundleUnavailable) continue;
        if (err instanceof AttestationFailure && err.code === CODE_ATTESTATION_MISSING) continue;
        if (err instanceof AttestationFailure && err.code !== CODE_REGISTRY_UNREACHABLE) throw err;
        unreachable = true;
        continue;
      }
      if (raw.length > this.maxBytes) throw fail(CODE_ATTESTATION_INVALID, C.limits, "a bundle exceeds the size limit");
      if ((await fileDigest(raw)) !== digest) {
        throw fail(CODE_ATTESTATION_INVALID, C.fetch, "a fetched bundle's digest differs from its reference");
      }
      out.push({ digest, raw });
    }
    if (out.length > 0) return out;
    if (unreachable) {
      throw fail(CODE_REGISTRY_UNREACHABLE, "", "no referenced bundle could be fetched, and the registry could not be reached");
    }
    throw fail(CODE_ATTESTATION_MISSING, "", "no referenced bundle can be read");
  }

  // meetRequirement applies step 10 to one requirement. Each pair of a
  // fetched bundle and a signer gives an observation. The requirement is met
  // when an observation meets it, and every bundle that meets it is returned
  // once, with the candidate it lists and the first signer in policy order
  // that accepts it, sorted by bundle digest. An error other than a refusal,
  // such as a library that does not load, fails the requirement only when no
  // bundle meets it, so the outcome does not depend on the order of the
  // references. Otherwise requirementFailure chooses the code.
  //
  // Spec: §4.7.11 (Attestation check, step 10), §7.5.3 (Attestation members)
  private async meetRequirement(
    file: PolicyFile,
    req: Requirement,
    bundles: Fetched[],
    name: string,
    candidates: Candidate[],
  ): Promise<Array<{ candidate: string; bundle: AcceptedBundle }>> {
    const obs: Observation[] = [];
    const met: Array<{ candidate: string; bundle: AcceptedBundle }> = [];
    let hard: unknown;
    for (const b of bundles) {
      for (const s of req.signers) {
        let o: { obs: Observation; met?: { candidate: string; bundle: AcceptedBundle } };
        try {
          o = await this.observe(file, req, s, b, name, candidates);
        } catch (err) {
          hard ??= err;
          continue;
        }
        if (o.met) {
          met.push(o.met);
          break;
        }
        obs.push(o.obs);
      }
    }
    if (met.length > 0) return met.sort((x, y) => (x.bundle.digest < y.bundle.digest ? -1 : x.bundle.digest > y.bundle.digest ? 1 : 0));
    if (hard !== undefined) throw hard;
    // Spec: §4.7.11 (Cryptography profile) — a failure the profile caused
    // carries materialize.crypto_profile_violation with the surface.
    const kept = obs.find((o) => o.profile);
    if (kept?.profile) throw profileFailure(kept.profile);
    throw requirementFailure(obs);
  }

  // observe verifies one fetched bundle for one signer of a requirement and
  // returns the observation, with the candidate and the accepted bundle when
  // it meets the requirement. An error other than a refusal is thrown.
  private async observe(
    file: PolicyFile,
    req: Requirement,
    s: Signer,
    b: Fetched,
    name: string,
    candidates: Candidate[],
  ): Promise<{ obs: Observation; met?: { candidate: string; bundle: AcceptedBundle } }> {
    let v: Verified;
    try {
      v = await this.verifyFor(file, s, b);
    } catch (err) {
      if (!(err instanceof AttestationRefusal)) throw err;
      return { obs: { verified: false, reason: err.reason, accepted: false, predicateType: false, subject: false } };
    }
    let accepted = true;
    try {
      acceptsSigner(v, s);
    } catch {
      accepted = false;
    }
    const predicateType = accepted && (req.predicateType === "" || v.statement.predicateType === req.predicateType);
    // Spec: §4.7.11 (Subject digest) — the sha256 member is compared with
    // the /1 form and a sha384 member with the /2 form.
    const candidate = candidates.find((c) => lists(v.statement, name, c.digest.slice("sha256:".length), c.digest2.slice("sha384:".length)))?.digest;
    const obs: Observation = { verified: true, accepted, predicateType, subject: Boolean(predicateType && candidate) };
    if (!predicateType || !candidate) return { obs };
    // Spec: §4.7.11 (Cryptography profile) — under cnsa2 a bundle of a signer
    // the profile refuses, or of a CNSA key-based signer whose statement
    // lists a subject without sha384, meets nothing.
    const why = profileRefusal(this.crypto, s, v.statement.subjects);
    if (why) return { obs: { ...obs, subject: false, profile: why } };
    return {
      obs,
      met: {
        candidate,
        bundle: {
          digest: b.digest,
          predicateType: v.statement.predicateType,
          instance: v.instance,
          issuer: v.key ? "" : (v.fields?.issuer ?? ""),
          identity: v.key || (v.fields?.identity ?? ""),
        },
      },
    };
  }

  // verifyFor verifies a bundle for one signer, under the signer's key or
  // under the instance it names in its own file, memoized by the bundle
  // digest and the root digest or key identifier.
  private verifyFor(file: PolicyFile, s: Signer, b: Fetched): Promise<Verified> {
    let key: string;
    let run: () => Promise<Verified>;
    if (s.publicKey) {
      const pk = s.publicKey;
      key = `${b.digest}|key|${pk.id}`;
      run = () => verifyKeySignedBundle(b.raw, pk);
    } else {
      const inst = file.instance(s.instance);
      if (!inst) return Promise.reject(new AttestationRefusal("chain", "the signer's instance has no trusted root"));
      key = `${b.digest}|${inst.name}|${inst.root.digest}|${inst.transparencyLog},${inst.certificateTransparency},${inst.timestampRequired === true}`;
      run = () => verifyCertificateBundle(b.raw, inst);
    }
    let p = this.memo.get(key);
    if (!p) {
      if (this.memo.size >= 1024) this.memo.clear();
      p = run();
      this.memo.set(key, p);
      // A failure other than a refusal, such as a library that does not
      // load, is not kept.
      p.catch((err) => {
        if (!(err instanceof AttestationRefusal)) this.memo.delete(key);
      });
    }
    return p;
  }
}
