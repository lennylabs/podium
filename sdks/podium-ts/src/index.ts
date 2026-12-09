// Podium TypeScript SDK — thin HTTP client over the registry API
// (spec §7.6). The client resolves the registry from sync.yaml, merges the
// workspace overlay client-side, and runs the §6.3 oauth-device-code flow
// via Client.login(). The config/overlay/oauth helpers load Node's fs/path
// lazily, so importing the SDK stays safe in edge bundles.

import { resolveRegistry, resolveVerification } from "./config.js";
import {
  checkEnvProxy,
  checkPin,
  checkPolicySigners,
  configViolation,
  fromEnv as cryptoFromEnv,
  isProfileRefusal,
  loadNodeModules,
  originRoutedFetch,
  profileFetch,
  type Settings as CryptoSettings,
  type Surface,
} from "./crypto_profile.js";
import {
  POLICIES,
  checkDelivery,
  checkLinked,
  decodeBase64,
  decodeJsonText,
  manifestBodyOf,
  parseBatchResponse,
  parseLoadResponse,
  placeManifestDocument,
  plainJson,
  type BatchEntry,
  type ManifestLink,
  type ParsedLoad,
  type Verification,
  type VerifyPolicy,
  applyProfile,
} from "./delivery.js";
import {
  ClientVersionUnsupported,
  errorFromResponse,
  RECORD_VERSION_IMPLEMENTED,
  RecordVersionUnsupported,
  RegistryError,
  RegistryReadOnly,
  registryErrorFromEnvelope,
} from "./errors.js";
import {
  LocalOverlay,
  OverlayRefused,
  resolveOverlayPath,
  rrfFuse,
  fallbackDescription,
  globLiteralPrefix,
  resolveImports,
  matchAny,
  type OverlayArtifact,
  type OverlayDomain,
} from "./overlay.js";
import {
  DeviceCodeError,
  PendingLogin,
  createPendingLogin,
  discoverIdp,
  finishPending,
  initiate,
  type DeviceCodeErrorReason,
  type Tokens,
} from "./oauth.js";
import { RESERVED_LAYER_ID } from "./layerid.js";
import { namesDotGit } from "./reserved_names.js";
import { isSynthesizedSkillDocument } from "./skill_document.js";
import { BundleNotFound, BundleUnavailable, Checker, type BundleSource } from "./attest/check.js";
import {
  AttestationFailure,
  C,
  CODE_ATTESTATION_INVALID,
  CODE_ATTESTATION_UNTRUSTED,
  CODE_OUTPUT_CONFLICT,
  CODE_POLICY_UNAVAILABLE,
  CODE_REGISTRY_UNREACHABLE,
  emitAttestationWarning,
  fail,
} from "./attest/failure.js";
import {
  applyWrite,
  checkReservedUnit,
  compare,
  conflictFailure,
  readOutputRecord,
  RecordUnreadable,
  removeUnits,
  touchesRecord,
  writeOutputRecord,
  type Unit,
} from "./attest/outputs.js";
import type { Policy } from "./attest/policy.js";
import { fileDigest, type CheckedRecord } from "./attest/record.js";
import { RecordLock, readLockStaleAfter } from "./attest/record_lock.js";
import { bindBatch, checkRequestedID, checkResourcePath } from "./attest/request.js";
import {
  checkMldsaSigners,
  checkModeOption,
  readFetchTimeout,
  readMaxBundleBytes,
  readRootMaxAge,
  resolveAttestation,
  type AttestationSettings,
} from "./attest/sources.js";
import { loadSigstore } from "./attest/verify.js";

export { DeviceCodeError, PendingLogin, type DeviceCodeErrorReason, type Tokens };
export { ClientVersionUnsupported, RecordVersionUnsupported, RegistryError, RegistryReadOnly, registryErrorFromEnvelope };
export { AttestationFailure };

// LoginOptions configures the device-authorization request that startLogin()
// and login() issue. Unset fields fall back to the PODIUM_OAUTH_* environment
// variables and then to RFC 8414 discovery against the registry.
export interface LoginOptions {
  clientID?: string;
  scopes?: string[];
  audience?: string;
  deviceAuthorizationEndpoint?: string;
  tokenEndpoint?: string;
}

// FinishLoginOptions bounds a finishLogin() call. timeoutMs runs from the
// finish call (10 minutes by default); signal cancels the polling.
export interface FinishLoginOptions {
  timeoutMs?: number;
  signal?: AbortSignal;
}

interface DeviceFlow {
  deviceUrl: string;
  tokenUrl: string;
  clientID: string;
  scopes: string[];
  audience: string;
}

export interface ArtifactDescriptor {
  id: string;
  type: string;
  version?: string;
  description?: string;
  tags?: string[];
  score?: number;
  // spec: §7.6.1 — a search_artifacts result carries the artifact's
  // frontmatter (the documented {id, type, version, score, frontmatter}
  // schema). Absent on load_domain notable entries.
  frontmatter?: string;
  // spec: §7.2 (Attestation outcome of a listed artifact) — the outcome the
  // registry serves for the version the result names, absent for
  // not_evaluated and on a workspace-overlay hit.
  attestation_outcome?: AttestationOutcome;
  // spec: §5, §4.6 (Same-ID copies) — the serving layer of the result for the
  // caller, as the registry names it; `overlay` for a hit that the workspace
  // overlay serves (§6.4 Overlay layer label).
  layer?: string;
}

// AttestationOutcome is the §7.2 attestation_outcome member the registry
// serves for a version: `verified` or `failed`, the failure of a failed
// outcome, and the time of the evaluation that produced the stored outcome.
// The registry asserts it; the SDK verifies attestations at load under its
// own consumer trust policy.
export interface AttestationOutcome {
  outcome: string;
  failure?: AttestationOutcomeFailure;
  evaluated_at?: string;
}

// AttestationOutcomeFailure is the failure of a failed outcome: the §6.10
// code, the scope (`layer` or `artifact`), the constraint where the code
// carries one, and for the scope `artifact` the position of the failed
// requirement in the layer's trust_requirements, counted from zero.
export interface AttestationOutcomeFailure {
  code: string;
  scope: string;
  constraint?: string;
  requirement?: number;
}

export interface SearchResult {
  query?: string;
  total_matched: number;
  results?: ArtifactDescriptor[];
  domains?: Record<string, unknown>[];
}

// LoadDomainResult mirrors the /v1/load_domain wire envelope (§5). subdomains
// and notable are always present arrays, matching the registry; the merge
// composes the workspace overlay onto this same schema and re-emits it.
export interface LoadDomainResult {
  path: string;
  description?: string;
  keywords?: string[];
  subdomains: LoadDomainSubdomain[];
  notable: LoadDomainNotable[];
  note?: string;
}

// LoadDomainSubdomain mirrors a load_domain subdomain entry.
export interface LoadDomainSubdomain {
  path: string;
  name: string;
  description?: string;
  subdomains?: LoadDomainSubdomain[];
}

// LoadDomainNotable mirrors a load_domain notable entry ({id, type, summary,
// source, folded_from}, §7.6.1). overlay marks an entry surfaced from the
// workspace overlay, mirroring the search_artifacts overlay annotation; the
// registry never sets it.
export interface LoadDomainNotable {
  id: string;
  type?: string;
  version?: string;
  summary?: string;
  source?: string;
  folded_from?: string;
  overlay?: boolean;
  // spec: §5 — the serving layer of the entry; `overlay` for an entry the
  // workspace overlay serves (§6.4 Overlay layer label).
  layer?: string;
  // spec: §7.2 (Attestation outcome of a listed artifact) — absent for
  // not_evaluated and on an overlay entry.
  attestation_outcome?: AttestationOutcome;
}

// defaultRenderDepth is the §4.5.5 max_depth default. The SDK does not know
// the tenant's resolved max_depth, so an overlay-introduced subtree renders to
// the caller's requested depth, falling back to this default.
const DEFAULT_RENDER_DEPTH = 3;

// renderDepth reads the caller's requested depth, falling back to the §4.5.5
// default when unset or non-positive.
function renderDepth(depth?: number): number {
  return depth !== undefined && depth > 0 ? depth : DEFAULT_RENDER_DEPTH;
}

// uniqueAppend appends src to dst, dropping values already present, preserving
// order (§4.5.4 append-unique).
function uniqueAppend(dst: string[], src: string[]): string[] {
  const seen = new Set(dst);
  const out = [...dst];
  for (const v of src) {
    if (!seen.has(v)) {
      seen.add(v);
      out.push(v);
    }
  }
  return out;
}

// parentOf returns the parent domain path of a canonical id ("" for a
// top-level id).
function parentOf(p: string): string {
  const i = p.lastIndexOf("/");
  return i >= 0 ? p.slice(0, i) : "";
}

// joinSeg joins a domain path and a child segment.
function joinSeg(path: string, seg: string): string {
  return path === "" ? seg : path + "/" + seg;
}

// underRest returns id's remainder beyond prefix when id is at or under prefix
// (segment-aligned), or "" otherwise. An empty prefix returns id unchanged.
function underRest(id: string, prefix: string): string {
  if (prefix === "") return id;
  if (!id.startsWith(prefix)) return "";
  if (id.length === prefix.length) return "";
  if (id[prefix.length] !== "/") return "";
  return id.slice(prefix.length + 1);
}

// overlayHasDomainContent reports whether the overlay carries anything at or
// under path: a DOMAIN.md at path, a deeper DOMAIN.md, or an artifact under
// path. Gates synthesizing a result for an overlay-only domain the registry
// 404s (§4.5.2, §6.4).
function overlayHasDomainContent(
  path: string,
  domains: Map<string, OverlayDomain>,
  records: OverlayArtifact[],
): boolean {
  if (domains.has(path)) return true;
  for (const dp of domains.keys()) {
    if (dp !== path && underRest(dp, path) !== "") return true;
  }
  return records.some((r) => underRest(r.id, path) !== "");
}

// overlaySearchDescriptor maps an overlay artifact to a search result ranked
// at score. The overlay serves the result, so its layer is the overlay label
// and it carries no registry-only member (§5, §6.4 Overlay layer label).
function overlaySearchDescriptor(a: OverlayArtifact, score: number): ArtifactDescriptor {
  return {
    id: a.id,
    type: a.type,
    version: a.version,
    description: a.description,
    tags: [...a.tags],
    score,
    layer: RESERVED_LAYER_ID,
  };
}

// overlayArtifactDescriptor maps an overlay artifact to a load_domain notable
// descriptor, tagged as overlay-sourced (§4.5.5). Its layer is the overlay
// label, the serving layer §5 requires on every notable entry (§6.4 Overlay
// layer label).
function overlayArtifactDescriptor(rec: OverlayArtifact): LoadDomainNotable {
  return {
    id: rec.id,
    type: rec.type,
    layer: RESERVED_LAYER_ID,
    version: rec.version,
    summary: rec.description,
    overlay: true,
  };
}

// mergeNotable appends the overlay candidates to the registry notable list with
// overlay precedence on a shared id, tags each entry's §4.5.5 notable source
// (featured wins), orders featured entries first, and caps the result when the
// overlay DOMAIN.md sets a notable_count.
function mergeNotable(
  reg: LoadDomainNotable[],
  candidates: LoadDomainNotable[],
  featured: Set<string>,
  cap: number,
): LoadDomainNotable[] {
  const out: LoadDomainNotable[] = [];
  const idx = new Map<string, number>();
  for (const a of reg) {
    idx.set(a.id, out.length);
    out.push(a);
  }
  for (const c of candidates) {
    const i = idx.get(c.id);
    if (i !== undefined) {
      out[i] = c; // overlay precedence shadows the registry descriptor
      continue;
    }
    idx.set(c.id, out.length);
    out.push(c);
  }
  for (const a of out) {
    if (featured.has(a.id)) a.source = "featured";
    else if (!a.source) a.source = "signal";
  }
  const feat = out.filter((a) => a.source === "featured");
  const rest = out.filter((a) => a.source !== "featured");
  let merged = [...feat, ...rest];
  if (cap > 0 && merged.length > cap) merged = merged.slice(0, cap);
  return merged;
}

// mergedFeatured is the union of the registry's featured ids (notable entries
// already tagged source: featured) and the overlay DOMAIN.md featured list
// (§4.5.4 featured append-unique).
function mergedFeatured(reg: LoadDomainNotable[], od: OverlayDomain | undefined): Set<string> {
  const m = new Set<string>();
  for (const a of reg) {
    if (a.source === "featured") m.add(a.id);
  }
  if (od) {
    for (const f of od.featured) m.add(f);
  }
  return m;
}

// unlistedOverlay reports whether path resolves under an overlay-unlisted
// folder (the path or any ancestor has an overlay DOMAIN.md with unlisted:
// true). The root ("") carries no DOMAIN.md (§4.5.3).
function unlistedOverlay(path: string, domains: Map<string, OverlayDomain>): boolean {
  for (let p = path; p !== ""; p = parentOf(p)) {
    const d = domains.get(p);
    if (d && d.unlisted) return true;
  }
  return false;
}

// overlayChildDescription resolves a child/sibling subdomain's §4.5.5
// description: the overlay DOMAIN.md frontmatter description when set, otherwise
// the synthesized basename fallback. The prose body is never returned for a
// non-requested entry (§4.5.5).
function overlayChildDescription(path: string, domains: Map<string, OverlayDomain>): string {
  const d = domains.get(path);
  if (d && d.description !== "") return d.description;
  return fallbackDescription(path);
}

// overlayImmediateChildren returns the immediate subdomain child names under
// path implied by the overlay: a first segment beyond path that has an overlay
// artifact below it (id has a deeper segment) or an overlay DOMAIN.md at or
// below it. A direct child artifact (no deeper segment) is a notable entry, not
// a subdomain, and is excluded here.
function overlayImmediateChildren(
  path: string,
  domains: Map<string, OverlayDomain>,
  records: OverlayArtifact[],
): string[] {
  const seen = new Set<string>();
  const names: string[] = [];
  const add = (name: string): void => {
    if (name === "" || seen.has(name)) return;
    seen.add(name);
    names.push(name);
  };
  for (const rec of records) {
    const rest = underRest(rec.id, path);
    if (rest === "" || !rest.includes("/")) continue;
    add(rest.split("/", 1)[0]);
  }
  for (const dp of domains.keys()) {
    if (dp === path) continue;
    const rest = underRest(dp, path);
    if (rest === "") continue;
    add(rest.split("/", 1)[0]);
  }
  names.sort();
  return names;
}

// renderOverlaySubtree renders the overlay-only subdomain tree under path to
// depth levels, dropping unlisted subtrees (§4.5.5). It does not apply
// pass-through folding; an overlay-introduced subtree renders its literal
// directory structure.
function renderOverlaySubtree(
  path: string,
  depth: number,
  domains: Map<string, OverlayDomain>,
  records: OverlayArtifact[],
): LoadDomainSubdomain[] {
  if (depth <= 0) return [];
  const out: LoadDomainSubdomain[] = [];
  for (const name of overlayImmediateChildren(path, domains, records)) {
    const childPath = joinSeg(path, name);
    if (unlistedOverlay(childPath, domains)) continue;
    out.push({
      path: childPath,
      name,
      description: overlayChildDescription(childPath, domains),
      subdomains: renderOverlaySubtree(childPath, depth - 1, domains, records),
    });
  }
  out.sort((a, b) => (a.path < b.path ? -1 : a.path > b.path ? 1 : 0));
  return out;
}

// pruneUnlisted recursively drops every subdomain the overlay marks unlisted
// (the path or an ancestor carries unlisted: true), per §4.5.3.
function pruneUnlisted(
  subs: LoadDomainSubdomain[],
  domains: Map<string, OverlayDomain>,
): LoadDomainSubdomain[] {
  const out: LoadDomainSubdomain[] = [];
  for (const sd of subs) {
    if (unlistedOverlay(sd.path, domains)) continue;
    sd.subdomains = pruneUnlisted(sd.subdomains ?? [], domains);
    out.push(sd);
  }
  return out;
}

// mergeSubdomains extends the registry subdomain list with overlay-only
// children, overrides a child's description from an overlay DOMAIN.md, and
// drops every overlay-unlisted subtree (§4.5.3, §4.5.5).
function mergeSubdomains(
  reg: LoadDomainSubdomain[],
  path: string,
  depth: number,
  domains: Map<string, OverlayDomain>,
  records: OverlayArtifact[],
): LoadDomainSubdomain[] {
  const out = pruneUnlisted(reg, domains);
  const byPath = new Map<string, number>();
  out.forEach((sd, i) => byPath.set(sd.path, i));
  for (const name of overlayImmediateChildren(path, domains, records)) {
    const childPath = joinSeg(path, name);
    if (unlistedOverlay(childPath, domains)) continue;
    const i = byPath.get(childPath);
    if (i !== undefined) {
      const od = domains.get(childPath);
      if (od && od.description !== "") out[i].description = od.description;
      continue;
    }
    out.push({
      path: childPath,
      name,
      description: overlayChildDescription(childPath, domains),
      subdomains: renderOverlaySubtree(childPath, depth - 1, domains, records),
    });
  }
  out.sort((a, b) => (a.path < b.path ? -1 : a.path > b.path ? 1 : 0));
  return out;
}

// §7.2 large-resource reference: the response delivers bytes out of band
// via a presigned URL the consumer fetches from object storage.
export interface LargeResourceLink {
  url: string;
  content_hash?: string;
  // content_digest is the §4.7.10 resource content digest the response
  // serves for the linked bytes.
  content_digest?: string;
  size?: number;
  content_type?: string;
}

// presignedSigV4 reports whether raw is an AWS Signature V4 presigned URL, one
// whose query carries a non-empty X-Amz-Signature parameter. spec §13.12: a
// consumer sends no credential when following an S3 presigned URL, and sends
// its token to the filesystem backend's /objects route, which authorizes the
// read against the caller. A URL that fails to parse is treated as not
// presigned, matching the Go consumers.
function presignedSigV4(raw: string): boolean {
  try {
    return (new URL(raw).searchParams.get("X-Amz-Signature") ?? "") !== "";
  } catch {
    return false;
  }
}

export interface MaterializeOptions {
  // Spec §2.2 / §7.6. The SDK embeds no harness adapter and writes the
  // canonical layout, which is the output of the `none` adapter. Any other
  // value throws before a file is written; run `podium sync --harness <name>`
  // for harness-native files.
  harness?: "none";
  // Override the fetcher used to pull §7.2 presigned large resources.
  // Defaults to the global fetch.
  fetcher?: typeof fetch;
}

// Spec §2.2 / §7.6: the type narrowing protects TypeScript callers only, so
// a plain JavaScript caller passing another harness is rejected at runtime.
function requireCanonicalHarness(harness: unknown): void {
  if (harness !== undefined && harness !== "none") {
    throw new Error(
      `materialize() writes the canonical layout only; harness must be "none", got ${JSON.stringify(harness)}. ` +
        "Use `podium sync --harness <name>` for harness-native files.",
    );
  }
}

// Spec §6.6 sandbox contract: a resource path that escapes the destination
// root is rejected rather than written through the traversal.
export class MaterializeError extends Error {
  constructor(message: string) {
    super(message);
    this.name = "MaterializeError";
  }
}

// loadOverlayOrWarn loads the workspace overlay at overlayPath.
//
// Spec: §6.4, §6.9 — an overlay that holds a package whose canonical ID names
// .git or .podium fails to load. The SDK skips the overlay with a warning
// naming the path, as the MCP server does, and serves none of its packages.
async function loadOverlayOrWarn(overlayPath: string): Promise<LocalOverlay | null> {
  try {
    return await LocalOverlay.load(overlayPath);
  } catch (err) {
    if (!(err instanceof OverlayRefused)) throw err;
    globalThis.process?.emitWarning(
      `workspace overlay path ${JSON.stringify(overlayPath)} unavailable (${err.message}); overlay disabled`,
    );
    return null;
  }
}

// refuseDotGit rejects a path below the destination, the canonical ID or a
// resource path, when a segment names .git, literally or under the aliasing
// rule, because a filesystem resolves it to a .git directory where a written
// config can set a command Git runs. The caller's destination is not checked.
//
// Spec: §7.5.3, §7.6
function refuseDotGit(rel: string): void {
  for (const seg of rel.replace(/\\/g, "/").split("/")) {
    if (namesDotGit(seg)) {
      throw new MaterializeError(`path segment ${JSON.stringify(seg)} of ${JSON.stringify(rel)} names .git`);
    }
  }
}

// materializeCanonical writes one artifact to disk in the canonical
// (`none`-adapter) layout under `<to>/<id>/` (spec §6.6, §6.7): ARTIFACT.md
// unless it equals the §4.3.4 synthesized document, SKILL.md for skills
// (reconstructed as frontmatter + manifest body, mirroring the registry's
// server-source delivery), and each bundled resource at its package-relative
// path. Node-only filesystem and
// path modules load lazily so the SDK stays importable in edge bundles that
// never materialize.
//
// Spec: §4.7.10, §7.6.3 — every large resource is fetched and checked against
// its link's content_hash before the first file of the artifact is written, so
// a mismatch rejects with materialize.content_hash_mismatch and leaves no file
// of the artifact on disk. Every destination path is resolved first too, so a
// path that escapes the root rejects before any fetch.
async function materializeCanonical(args: {
  to: string;
  id: string;
  type: string;
  frontmatter: string;
  manifestBody: string;
  skillRaw: string;
  inline: Record<string, string | Uint8Array>;
  large: Record<string, LargeResourceLink>;
  fetcher: typeof fetch;
  ownership?: Ownership;
}): Promise<string[]> {
  if (!args.to) throw new MaterializeError("destination path is empty");
  const fs = await import("node:fs/promises");
  const path = await import("node:path");

  refuseDotGit(args.id);
  const rootAbs = path.resolve(args.to);
  // rels maps each target to its path below the destination, which the
  // §6.6 output units name.
  const rels = new Map<string, string>();
  const safeJoin = (rel: string): string => {
    const parts = rel
      .replace(/\\/g, "/")
      .split("/")
      .filter((p) => p !== "" && p !== ".");
    refuseDotGit(rel);
    const target = path.resolve(rootAbs, args.id, ...parts);
    const base = path.resolve(rootAbs, args.id);
    if (target !== base && !target.startsWith(base + path.sep)) {
      throw new MaterializeError(`resource path escapes destination root: ${rel}`);
    }
    rels.set(target, [args.id, ...parts].join("/"));
    return target;
  };

  const files: Array<[string, Uint8Array | string]> = [];
  // Spec: §6.7, §7.6, §4.3.4 — a plain skill materializes as a plain Agent
  // Skills directory, so the synthesized ARTIFACT.md, recognized by byte
  // equality as the none adapter recognizes it, is not written.
  if (!isSynthesizedSkillDocument(args.frontmatter)) {
    files.push([safeJoin("ARTIFACT.md"), args.frontmatter]);
  }
  if (args.type === "skill") {
    // spec: §4.3.4 / §11 — prefer the verbatim SKILL.md the registry delivers;
    // fall back to frontmatter + body only when it is absent.
    files.push([safeJoin("SKILL.md"), args.skillRaw !== "" ? args.skillRaw : args.frontmatter + args.manifestBody]);
  }
  for (const rel of Object.keys(args.inline).sort()) {
    files.push([safeJoin(rel), args.inline[rel]]);
  }
  const links = Object.keys(args.large)
    .sort()
    .map((rel) => {
      const link = args.large[rel];
      if (!link?.url) throw new MaterializeError(`large resource ${rel} has no presigned URL`);
      return { rel, link, target: safeJoin(rel) };
    });
  for (const { rel, link, target } of links) {
    const resp = await args.fetcher(link.url);
    if (!resp.ok) {
      throw new MaterializeError(`fetch large resource ${rel}: HTTP ${resp.status}`);
    }
    const body = new Uint8Array(await resp.arrayBuffer());
    await checkLinked(body, link.content_hash ?? "", `large resource ${JSON.stringify(rel)}`, link.content_digest ?? "");
    files.push([target, body]);
  }

  // Spec: §6.6, §6.7, §7.6.3 — every path is resolved through the links of
  // the destination before anything is written: the deepest existing
  // ancestor of each target resolves inside the destination, and no target
  // is a link itself. The canonical layout owns <id>/, and each written file
  // is a file unit, named by its resolved path, so a link inside the
  // destination cannot carry one ID's output into another ID's directory
  // unseen. The units are checked against the reserved paths and compared
  // with the output record before the first file is written.
  await fs.mkdir(rootAbs, { recursive: true });
  const rootReal = await fs.realpath(rootAbs);
  const resolved = new Map<string, string>();
  for (const [target] of files) resolved.set(target, await confinedTarget(rootReal, path.join(rootReal, ...(rels.get(target) as string).split("/")), true));
  const dirReal = await confinedTarget(rootReal, path.join(rootReal, ...args.id.split("/")), false);
  const relOf = (p: string) => path.relative(rootReal, p).split(path.sep).join("/");
  const units: Unit[] = [
    ...files.map(([target]): Unit => ({ kind: "file", path: relOf(resolved.get(target) as string), id: args.id, reserved: false })),
    { kind: "directory", path: relOf(dirReal), id: args.id, reserved: false },
  ];
  for (const u of units) {
    const why = checkReservedUnit(u);
    if (why) throw fail(CODE_OUTPUT_CONFLICT, C.reservedPath, `${args.id} would write ${JSON.stringify(u.path)}: ${why}`);
  }
  await writeOwned(rootReal, args.id, units, args.ownership, async (check) => {
    for (const [target, bytes] of files) {
      await check();
      // The path is resolved again at the write, and the file is replaced by
      // a rename, which replaces a link placed at the path since rather than
      // writing through it.
      const real = await confinedTarget(rootReal, resolved.get(target) as string, true);
      await fs.mkdir(path.dirname(real), { recursive: true });
      const tmp = `${real}.podium-tmp-${Math.random().toString(16).slice(2)}`;
      try {
        await fs.writeFile(tmp, bytes, { flag: "wx" });
        await fs.rename(tmp, real);
      } catch (err) {
        await fs.rm(tmp, { force: true });
        throw err;
      }
    }
  });
  return files.map(([target]) => target);
}

// confinedTarget resolves target, a path below rootReal, through the links
// of the destination: the deepest existing ancestor is resolved with
// realpath and must lie inside rootReal, and the rest of the path is joined
// to it. With file set, a link at the target itself is refused, because the
// writer replaces a file rather than writing through a link.
//
// Spec: §6.6 step 5, §6.7, §7.5.3
async function confinedTarget(rootReal: string, target: string, file: boolean): Promise<string> {
  const fs = await import("node:fs/promises");
  const path = await import("node:path");
  if (file) {
    try {
      if ((await fs.lstat(target)).isSymbolicLink()) {
        throw new MaterializeError(`${target} is a symbolic link`);
      }
    } catch (err) {
      if (err instanceof MaterializeError) throw err;
    }
  }
  let existing = target;
  const rest: string[] = [];
  for (;;) {
    try {
      existing = await fs.realpath(existing);
      break;
    } catch {
      const parent = path.dirname(existing);
      if (parent === existing) throw new MaterializeError(`${target} has no existing ancestor`);
      rest.unshift(path.basename(existing));
      existing = parent;
    }
  }
  const real = path.join(existing, ...rest);
  if (real !== rootReal && !real.startsWith(rootReal + path.sep)) {
    throw new MaterializeError(`${target} resolves outside the destination`);
  }
  return real;
}

// Ownership is what a materialize call needs of its client for the §6.6
// output ownership rule: the client's trust policy, absent for a client
// whose every rule and default is none, and the staleness limit of the lock
// of the output record.
interface Ownership {
  policy?: Policy;
  staleAfterMs: number;
  // crypto is the client's cryptography profile, which a presigned fetch
  // applies (§7.6.3), and registry the registry URL, whose origin it routes
  // to registry-client.
  crypto?: CryptoSettings;
  registry?: string;
}

// presignedFetcher returns the fetch of a presigned URL or a
// manifest_body_url: under cnsa2 the client's own transport, which sends a
// request to the registry's origin on registry-client and any other request
// on objectstore, as the Go consumers route it, and a caller-supplied fetcher
// only when objectstore has an entry, because it can follow redirects the
// client does not see.
//
// Spec: §7.6.3 (Caller-supplied fetch functions), §13.12 (Surfaces)
function presignedFetcher(ownership: Ownership | undefined, fetcher: typeof fetch | undefined): typeof fetch {
  const crypto = ownership?.crypto;
  if (!crypto?.cnsa2) return fetcher ?? fetch;
  if (fetcher) {
    crypto.checkFetcher(["objectstore"], "a caller-supplied fetcher");
    return fetcher;
  }
  return originRoutedFetch(crypto, ownership?.registry ?? "", "objectstore");
}

// ownershipOf holds the ownership context of each LoadedArtifact and
// BatchResult a client returns, so the public classes keep their members. A
// result built by its constructor alone has none and writes as a client with
// no policy.
const ownershipOf = new WeakMap<object, Ownership>();

function warnEach(id: string, failures: AttestationFailure[]): void {
  for (const f of failures) emitAttestationWarning(f.warningText(id), f.code);
}

function recordedPathWarnings(invalid: Unit[]): AttestationFailure[] {
  return invalid.map((u) =>
    fail(CODE_OUTPUT_CONFLICT, C.recordedPath, `the output record lists ${JSON.stringify(u.path)}, which breaks the rule for recorded paths`),
  );
}

// writeOwned applies the §6.6 output ownership rule to the output of one
// record and writes it at root. The run is the one record. Under a policy
// that holds a rule or a default above none, the client takes the lock of
// the output record, compares the units with the record, removes the
// recorded output of an ID under warn or none whose unit the record's ID
// under require takes, writes with a read of the token before each file, and
// records the units. A client whose every rule and default is none reads a
// record without the lock and refuses output that touches a recorded unit. A
// skipped ID raises materialize.output_conflict and writes nothing.
//
// Spec: §6.6 (Output ownership), §6.6.2, §7.6.3
async function writeOwned(
  root: string,
  id: string,
  units: Unit[],
  ownership: Ownership | undefined,
  write: (check: () => Promise<void>) => Promise<void>,
): Promise<void> {
  const policy = ownership?.policy;
  if (!policy || !policy.aboveNone()) {
    let held: Unit[] = [];
    try {
      const { record, invalid } = await readOutputRecord(root);
      warnEach(id, recordedPathWarnings(invalid));
      held = record?.units ?? [];
    } catch (err) {
      if (!(err instanceof RecordUnreadable)) throw err;
      warnEach(id, [fail(CODE_OUTPUT_CONFLICT, C.record, err.message)]);
    }
    const c = touchesRecord(id, units, held);
    if (c) throw conflictFailure(c);
    await write(async () => undefined);
    return;
  }
  const staleAfterMs = ownership.staleAfterMs;
  const lock = await RecordLock.acquire(root, staleAfterMs, 3 * staleAfterMs);
  try {
    let record;
    // unreadable is set when the record does not parse; the client then
    // leaves the file as it is, as §6.6.2 states, and records nothing.
    let unreadable = false;
    try {
      const read = await readOutputRecord(root);
      warnEach(id, recordedPathWarnings(read.invalid));
      record = read.record;
    } catch (err) {
      if (!(err instanceof RecordUnreadable)) throw err;
      const f = fail(CODE_OUTPUT_CONFLICT, C.record, err.message);
      if (policy.holdsRequire()) throw f;
      warnEach(id, [f]);
      unreadable = true;
    }
    const resolve = (x: string) => {
      const r = policy.resolve(x);
      return { mode: r.mode, rule: r.ruleKey };
    };
    const own = resolve(id);
    const outcome = compare({ id, mode: own.mode, rule: own.rule, units }, record?.units ?? [], resolve);
    if (outcome.skipped) throw conflictFailure(outcome.skipped);
    warnEach(id, outcome.warnings.map(conflictFailure));
    const check = () => lock.check();
    const dropped: string[] = [];
    for (const other of outcome.displaced.keys()) {
      const failed = await removeUnits(root, (record?.units ?? []).filter((u) => u.id === other), check);
      warnEach(other, failed.map((m) => fail(CODE_OUTPUT_CONFLICT, C.recordedPath, m)));
      dropped.push(other);
    }
    await write(check);
    if (unreadable) return;
    const next = record ?? { units: [] };
    applyWrite(next, id, units, dropped);
    await check();
    await writeOutputRecord(root, next);
  } finally {
    await lock.release();
  }
}

// decodeInlineForMaterialize decodes a base64-flagged inline resource set
// (spec §4.1 / §7.2 resources_base64) back to raw bytes so a binary
// resource materializes uncorrupted. encoding/json replaces invalid UTF-8 in
// a string with U+FFFD, so the registry base64-encodes the whole inline set
// when any member is binary; the flag is response-wide. It decodes with
// decodeBase64, the §4.7.10 step 3 decoder that checked each served value at
// load, so materialize writes exactly the bytes the delivery hash covered.
function decodeInlineForMaterialize(
  resources: Record<string, string>,
  b64: boolean | undefined,
): Record<string, string | Uint8Array> {
  return Object.fromEntries(
    Object.entries(resources).map(([k, v]) => [k, b64 ? decodeBase64(v) : v]),
  );
}

// Spec §7.6 / §2.2 — the loaded-artifact object exposes materialize(to),
// which writes the canonical layout; resources are inline bytes;
// largeResources are §7.2 presigned references fetched on demand.
export class LoadedArtifact {
  id: string;
  type: string;
  version: string;
  manifest_body: string;
  frontmatter: string;
  // spec: §4.3.4 / §11 — verbatim SKILL.md for a skill, delivered so the
  // materialized file is byte-identical to the authored source.
  skill_raw?: string;
  resources?: Record<string, string>;
  // §4.1/§7.2: when true, every resources value is base64-encoded
  // so a binary bundled resource survives JSON transport. materialize decodes.
  resources_base64?: boolean;
  large_resources?: Record<string, LargeResourceLink>;
  deprecated?: boolean;
  replaced_by?: string;
  deprecation_warning?: string;
  // spec: §4.7.10, §7.6.3 — the registry's delivery attestation. On every
  // registry-served load the client recomputes delivery_hash from the served
  // record, compares it with this value, and applies its §4.7.9 policy to
  // delivery_signature before it returns the artifact. A §6.4
  // workspace-overlay load is exempt from the check and carries neither
  // field, because no registry served the record.
  delivery_hash?: string;
  delivery_signature?: string;
  // spec: §4.6 (Same-ID copies), §4.7.10, §7.2 — the copy the registry
  // served. deliveryRecord is the delivery record version, 4 or 3. layer is
  // the serving layer the record frames, which the delivery hash covers.
  // overrides
  // lists the visible layers below the serving layer that hold the ID,
  // highest first, outside the record and absent when the response omits
  // the member. A §6.4 workspace-overlay load carries the layer `overlay`
  // (§6.4 Overlay layer label), whatever the overlay directory is called,
  // and neither deliveryRecord nor overrides.
  layer?: string;
  deliveryRecord?: number;
  overrides?: string[];

  constructor(data: Partial<LoadedArtifact>) {
    this.id = data.id ?? "";
    this.type = data.type ?? "";
    this.version = data.version ?? "";
    this.manifest_body = data.manifest_body ?? "";
    this.frontmatter = data.frontmatter ?? "";
    this.skill_raw = data.skill_raw;
    this.resources = data.resources;
    this.resources_base64 = data.resources_base64;
    this.large_resources = data.large_resources
      ? Object.fromEntries(Object.entries(data.large_resources))
      : undefined;
    this.deprecated = data.deprecated;
    this.replaced_by = data.replaced_by;
    this.deprecation_warning = data.deprecation_warning;
    this.delivery_hash = data.delivery_hash;
    this.delivery_signature = data.delivery_signature;
    this.layer = data.layer;
    this.deliveryRecord = data.deliveryRecord;
    this.overrides = data.overrides ? [...data.overrides] : undefined;
  }

  async materialize(to: string, opts: MaterializeOptions = {}): Promise<string[]> {
    requireCanonicalHarness(opts.harness);
    return materializeCanonical({
      to,
      id: this.id,
      type: this.type,
      frontmatter: this.frontmatter,
      manifestBody: this.manifest_body,
      skillRaw: this.skill_raw ?? "",
      inline: decodeInlineForMaterialize(this.resources ?? {}, this.resources_base64),
      large: this.large_resources ?? {},
      fetcher: presignedFetcher(ownershipOf.get(this), opts.fetcher),
      ownership: ownershipOf.get(this),
    });
  }
}

// Spec §7.6.2 — one bulk-load envelope with a materialize() helper. Status
// is "ok" when the artifact resolved and "error" otherwise; the error
// envelope carries the §6.10 code. A resource the registry holds inline on
// the manifest record travels inline, and materialize fetches every other
// resource from its presigned reference.
export class BatchResult {
  id: string;
  status: "ok" | "error";
  type?: string;
  version?: string;
  content_hash?: string;
  manifest_body?: string;
  frontmatter?: string;
  // spec: §4.3.4 / §11 — verbatim SKILL.md for a skill (byte-identical).
  skill_raw?: string;
  // A resource the registry holds inline on the manifest record carries its
  // bytes inline (base64-encoded when inline_base64 is set), at any size and
  // whether or not an object store is configured; every other resource
  // carries presigned_url (§7.6.2). A loaded entry holds only the members
  // §4.7.10 step 2 reads: a link reference {path, presigned_url,
  // content_hash}, and an inline reference {path, content_hash, inline,
  // inline_base64} whose body passed step 6. A reference of a version 3 entry
  // also holds content_digest.
  resources?: {
    path: string;
    presigned_url?: string;
    content_hash?: string;
    content_digest?: string;
    inline?: string;
    inline_base64?: boolean;
  }[];
  deprecated?: boolean;
  replaced_by?: string;
  deprecation_warning?: string;
  // spec: §4.7.10, §7.6.3 — the registry's delivery attestation. On every ok
  // batch entry the client recomputes delivery_hash from the served record,
  // compares it with this value, and applies its §4.7.9 policy to
  // delivery_signature; an entry that fails becomes an error result whose
  // error is the RegistryError (§7.6.2). A §6.4 workspace-overlay load is
  // exempt from the check and carries neither field, because no registry
  // served the record.
  delivery_hash?: string;
  delivery_signature?: string;
  // spec: §4.6 (Same-ID copies), §4.7.10, §7.2 — the copy the registry
  // served. deliveryRecord is the delivery record version, 4 or 3. layer is
  // the serving layer the record frames, which the delivery hash covers.
  // overrides
  // lists the visible layers below the serving layer that hold the ID,
  // highest first, outside the record and absent when the response omits
  // the member. A batch entry is always registry-served; the workspace
  // overlay answers no batch load.
  layer?: string;
  deliveryRecord?: number;
  overrides?: string[];
  error?: {
    code: string;
    message: string;
    retryable?: boolean;
    // spec: §6.10 — a batch error item carries the full envelope.
    details?: Record<string, unknown>;
    suggested_action?: string;
  };

  constructor(data: Partial<BatchResult>) {
    this.id = data.id ?? "";
    this.status = data.status ?? "error";
    this.type = data.type;
    this.version = data.version;
    this.content_hash = data.content_hash;
    this.manifest_body = data.manifest_body;
    this.frontmatter = data.frontmatter;
    this.skill_raw = data.skill_raw;
    this.resources = data.resources;
    this.deprecated = data.deprecated;
    this.replaced_by = data.replaced_by;
    this.deprecation_warning = data.deprecation_warning;
    this.delivery_hash = data.delivery_hash;
    this.delivery_signature = data.delivery_signature;
    this.layer = data.layer;
    this.deliveryRecord = data.deliveryRecord;
    this.overrides = data.overrides ? [...data.overrides] : undefined;
    this.error = data.error;
  }

  async materialize(to: string, opts: MaterializeOptions = {}): Promise<string[]> {
    requireCanonicalHarness(opts.harness);
    if (this.status !== "ok") {
      // A delivery-check refusal is already the RegistryError.
      if (this.error instanceof RegistryError) throw this.error;
      // spec: §13.2.1 / §6.10 — re-raise the specific subclass so a
      // registry.read_only batch item surfaces as RegistryReadOnly.
      throw registryErrorFromEnvelope({
        code: this.error?.code ?? "registry.unknown",
        message: this.error?.message ?? `cannot materialize ${this.id}`,
        retryable: this.error?.retryable,
        details: this.error?.details,
        suggested_action: this.error?.suggested_action,
      });
    }
    // Spec: §4.7.10 step 2 — a reference with a non-empty presigned_url is a
    // link reference, fetched and checked against its content_hash; every
    // other reference is inline, its bytes base64-encoded when inline_base64
    // is set (§7.6.2).
    const refs = this.resources ?? [];
    const large: Record<string, LargeResourceLink> = Object.fromEntries(
      refs
        .filter((r) => r.presigned_url)
        .map((r) => [
          r.path,
          { url: r.presigned_url as string, content_hash: r.content_hash, content_digest: r.content_digest },
        ]),
    );
    const inline: Record<string, string | Uint8Array> = Object.fromEntries(
      refs
        .filter((r) => !r.presigned_url)
        .map((r) => [r.path, r.inline_base64 ? decodeBase64(r.inline ?? "") : (r.inline ?? "")]),
    );
    return materializeCanonical({
      to,
      id: this.id,
      type: this.type ?? "",
      frontmatter: this.frontmatter ?? "",
      manifestBody: this.manifest_body ?? "",
      skillRaw: this.skill_raw ?? "",
      inline,
      large,
      fetcher: presignedFetcher(ownershipOf.get(this), opts.fetcher),
      ownership: ownershipOf.get(this),
    });
  }
}

// recordText returns a record field as text. A field placed from a fetched
// manifest document holds the fetched bytes, which §7.6.3 returns decoded as
// UTF-8 with each invalid sequence replaced by U+FFFD.
function recordText(value: string | Uint8Array): string {
  return typeof value === "string" ? value : new TextDecoder().decode(value);
}

// loadedArtifactFrom builds the public LoadedArtifact from a verified
// load_artifact body. Every path-keyed object is a plain-object copy built with
// Object.fromEntries, so a "__proto__" path stays an own property.
// servedCopyOf returns the members that name the copy a verified response or
// ok batch entry served: the record version, the serving layer, which the
// version 3 or version 4 record attests, and overrides. overrides lies
// outside the record and is copied only when it has its §7.2 JSON type, and
// otherwise is absent without a refusal.
//
// Spec: §4.6 (Same-ID copies), §4.7.10, §7.2 (Other response members)
function servedCopyOf(
  served: ParsedLoad["served"],
  members: Map<string, unknown>,
): { layer?: string; deliveryRecord: number; overrides?: string[] } {
  const deliveryRecord = served.record.record_version as number;
  const layer = served.record.layer ?? "";
  const raw = members.get("overrides");
  const overrides = Array.isArray(raw) && raw.every((v) => typeof v === "string") ? (raw as string[]) : undefined;
  return { layer, deliveryRecord, overrides };
}

function loadedArtifactFrom(parsed: ParsedLoad): LoadedArtifact {
  const rec = parsed.served.record;
  return new LoadedArtifact({
    id: recordText(rec.id),
    type: recordText(rec.type),
    version: recordText(rec.version),
    manifest_body: recordText(rec.manifest_body),
    frontmatter: recordText(rec.frontmatter),
    skill_raw: recordText(rec.skill_raw),
    // §4.1/§7.2: when resources_base64 is set every value is base64 text,
    // which materialize decodes back to raw bytes.
    resources: parsed.resources,
    resources_base64: parsed.resourcesBase64 || undefined,
    // §7.2 large resources travel as presigned references the consumer
    // fetches from object storage; materialize() pulls them.
    large_resources: parsed.largeResources,
    ...parsed.lifecycle,
    delivery_hash: parsed.served.hash,
    delivery_signature: parsed.served.signature || undefined,
    ...servedCopyOf(parsed.served, parsed.members),
  });
}

// batchResultFrom builds one BatchResult from a parsed §7.6.2 entry, verifying
// an ok entry. An ok entry that fails §4.7.10 steps 2 to 7 or the §4.7.9
// policy becomes status "error" carrying the RegistryError, and the other
// entries load.
//
// Spec: §4.7.10, §7.6.2, §7.6.3
async function batchResultFrom(
  entry: BatchEntry,
  verification: Verification,
  checker?: Checker,
  pin = "",
  binding?: Error,
  request: { layer?: string } = {},
): Promise<BatchResult> {
  if (!entry.served && !entry.error) {
    const envelope = plainJson(entry.members.get("error"));
    return new BatchResult({
      id: entry.id,
      status: "error",
      error: typeof envelope === "object" && envelope !== null && !Array.isArray(envelope)
        ? (envelope as BatchResult["error"])
        : undefined,
    });
  }
  let err = entry.error;
  if (!err && entry.served) {
    try {
      await checkDelivery(entry.served, verification);
    } catch (e) {
      // checkDelivery refuses only with RegistryError; anything else is a
      // defect that must surface rather than become an error entry.
      if (!(e instanceof RegistryError)) throw e;
      err = e;
    }
  }
  // spec: §4.7.11 — the batch binding, the request binding of the entry's ID
  // and pin, and the attestation check; a refusal becomes an error result.
  if (!err && entry.served && checker) {
    try {
      if (binding) throw binding;
      const rec = checkedRecordOf(entry.served.record);
      const result = await checker.verify({ request: { id: rec.id, pin, ...request }, record: rec, members: entry.members });
      warnEach(rec.id, result.warnings);
    } catch (e) {
      if (!(e instanceof RegistryError)) throw e;
      err = e;
    }
  }
  if (err || !entry.served) return new BatchResult({ id: entry.id, status: "error", error: err });
  const rec = entry.served.record;
  return new BatchResult({
    id: recordText(rec.id),
    status: "ok",
    type: recordText(rec.type),
    version: recordText(rec.version),
    content_hash: recordText(rec.content_hash),
    manifest_body: recordText(rec.manifest_body),
    frontmatter: recordText(rec.frontmatter),
    skill_raw: recordText(rec.skill_raw),
    resources: entry.references.map((r) => ({ ...r })),
    ...entry.lifecycle,
    delivery_hash: entry.served.hash,
    delivery_signature: entry.served.signature || undefined,
    ...servedCopyOf(entry.served, entry.members),
  });
}

export interface DependencyEdge {
  from: string;
  to: string;
  kind: "delegates_to" | "mcpServers";
}

export interface ScopePreview {
  layers: string[];
  artifact_count: number;
  by_type: Record<string, number>;
  by_sensitivity: Record<string, number>;
}

export interface RegistryEvent {
  event: string;
  // Spec §7.6 — the change event's id, which `subscribe` takes as `after`
  // to resume. `_heartbeat` and `_resync` lines carry none.
  id?: string;
  trace_id?: string;
  timestamp?: string;
  actor?: Record<string, unknown>;
  data?: Record<string, unknown>;
}

// spec: §11 (Search browse mode test) — the search top_k cap. Distinct from the
// §7.6.2 batch-load 50-ID cap; this bounds the number of returned search results.
const MAX_TOP_K = 50;

// checkTopK rejects top_k > 50 before the request is sent (spec §11, §6.10).
function checkTopK(topK: number): void {
  if (topK > MAX_TOP_K) {
    throw new RegistryError("registry.invalid_argument", "top_k > 50");
  }
}

// clientHeader returns the X-Podium-Client value the SDK sends on a
// control-plane request: name set to the program's client name, or "sdk" when
// it sets none, plus version and harness when they are non-empty, because
// §7.2.2 omits a member with no value.
//
// Spec: §7.2.2, §7.6
export function clientHeader(version: string, clientName = "", harness = ""): string {
  return new URLSearchParams({
    name: clientName || "sdk",
    ...(version ? { version } : {}),
    ...(harness ? { harness } : {}),
  }).toString();
}

let sdkVersionPromise: Promise<string> | undefined;

// sdkVersion resolves the SDK release from its package.json, once per module
// load. node:fs/promises loads through a guarded import so the SDK stays
// importable in edge bundles, and any failure resolves to "": the header then
// carries no version member and the request proceeds (§7.2.2).
function sdkVersion(): Promise<string> {
  sdkVersionPromise ??= readSdkVersion();
  return sdkVersionPromise;
}

async function readSdkVersion(): Promise<string> {
  try {
    const fs = await import("node:fs/promises");
    const raw = await fs.readFile(new URL("../package.json", import.meta.url), "utf8");
    const version = (JSON.parse(raw) as { version?: unknown }).version;
    return typeof version === "string" ? version : "";
  } catch {
    return "";
  }
}

// spec: §6.5 / §6.2 — the recognized PODIUM_CACHE_MODE values.
export type CacheMode = "always-revalidate" | "offline-first" | "offline-only";
const CACHE_MODES: readonly CacheMode[] = [
  "always-revalidate",
  "offline-first",
  "offline-only",
];

export interface ClientOptions {
  registry: string;
  identityProvider?: string;
  overlayPath?: string;
  fetcher?: typeof fetch;
  // spec: §7.6 — the session/access token the client attaches as its Bearer
  // credential so it reaches the registry with the same identity as the MCP
  // path. fromEnv reads it from PODIUM_SESSION_TOKEN.
  token?: string;
  // spec: §7.4 — the cache mode the SDK applies, shared with the MCP server
  // and podium sync. fromEnv reads it from PODIUM_CACHE_MODE.
  cacheMode?: CacheMode;
  // spec: §4.7.9 / §7.6.3 — the delivery-check policy, which takes precedence
  // over PODIUM_VERIFY_SIGNATURES and defaults.verify_signatures. Unset, the
  // SDK default applies: always when a verification key is configured and
  // never otherwise.
  verifySignatures?: VerifyPolicy;
  // spec: §4.7.9 — a PODIUM_SIGNATURE_VERIFY_KEY key list that takes
  // precedence over the variable and the key file.
  verifyKeys?: string;
  // spec: §7.2.2, §8.7 — the client name and harness the program reports in
  // X-Podium-Client, so the usage report counts its calls under its own name.
  // Unset, the SDK reports the name "sdk" and no harness.
  clientName?: string;
  harness?: string;
  // spec: §4.7.11, §7.6.3 — the default mode of the consumer trust policy
  // (none, warn, or require) and the policy files the application names.
  // Both are user sources, beside PODIUM_ATTESTATION_POLICY,
  // PODIUM_ATTESTATION_POLICY_FILE, and the defaults.attestation keys of the
  // sync.yaml scopes. A mode above none needs the optional peer dependencies
  // @sigstore/verify, @sigstore/bundle, and @sigstore/protobuf-specs.
  attestationPolicy?: "none" | "warn" | "require";
  attestationPolicyFile?: string | string[];
}

// Attestation is a client's resolved §4.7.11 consumer procedure.
interface Attestation {
  settings: AttestationSettings;
  checker: Checker;
}

// readBody reads at most limit bytes of a response body and reports whether
// the body was longer, so a bundle response over the size limit is not read
// whole.
async function readBody(resp: Response, limit: number): Promise<{ body: Uint8Array; over: boolean }> {
  if (!resp.body) {
    const body = new Uint8Array(await resp.arrayBuffer());
    return { body, over: body.length > limit };
  }
  const reader = resp.body.getReader();
  const chunks: Uint8Array[] = [];
  let n = 0;
  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    chunks.push(value);
    n += value.length;
    if (n > limit) {
      await reader.cancel().catch(() => undefined);
      return { body: new Uint8Array(0), over: true };
    }
  }
  const body = new Uint8Array(n);
  let off = 0;
  for (const c of chunks) {
    body.set(c, off);
    off += c.length;
  }
  return { body, over: false };
}

// The bounds of a client's bundle cache: 256 bundles and 64 MiB.
const BUNDLE_CACHE_MAX_ENTRIES = 256;
const BUNDLE_CACHE_MAX_BYTES = 64 << 20;

// refusedStatus reports whether a bundle fetch answered with status is a 4xx
// answer other than 404, which §4.7.11 step 8 makes
// materialize.attestation_invalid with the constraint fetch.
function refusedStatus(status: number): boolean {
  return status >= 400 && status < 500 && status !== 404;
}

// bundleCacheKey is the bundle-cache key of a digest fetched under a
// credential: the SHA-256 digest of the exact Authorization value the fetch
// sent, "" for none, followed by the bundle's digest. The exact value keeps
// the token "X" apart from the token "Bearer X", and the hash keeps the token
// itself out of the cache's keys.
//
// Spec: §4.7.11 (Attestation check, step 8)
async function bundleCacheKey(authorization: string, digest: string): Promise<string> {
  return `${await fileDigest(new TextEncoder().encode(authorization))} ${digest}`;
}

// DELIVERY_RECORD_HEADER is the §7.2 request header that asks for a delivery
// record version.
const DELIVERY_RECORD_HEADER = "X-Podium-Delivery-Record";

// checkPinKeys refuses a layerPins or versionPins key that names no ID of the
// call with registry.invalid_argument naming the key, before any request.
// The check runs against the IDs of the whole call, so a key whose ID falls
// in another 50-ID chunk is valid. layerPins is checked first, and each
// member's keys in sorted order, as the registry checks them. A mistyped key
// would otherwise load another copy or version than the caller meant,
// because each chunk's body carries only the pins of its own IDs.
//
// Spec: §7.6.2 (Wire format)
function checkPinKeys(
  ids: string[],
  layerPins: Record<string, string> | undefined,
  versionPins: Record<string, string> | undefined,
): void {
  const requested = new Set(ids);
  for (const [member, pins] of [
    ["layer_pins", layerPins],
    ["version_pins", versionPins],
  ] as const) {
    const stray = Object.keys(pins ?? {})
      .filter((k) => !requested.has(k))
      .sort();
    if (stray.length > 0) {
      throw new RegistryError("registry.invalid_argument", `${member} key ${JSON.stringify(stray[0])} names no ID that ids lists`);
    }
  }
}

// pinSubset returns the entries of pins whose ID is in chunk and whose value
// is non-empty, or undefined when none is, so a batch request carries a pin
// map only when one of its IDs has a pin.
function pinSubset(pins: Record<string, string> | undefined, chunk: string[]): Record<string, string> | undefined {
  if (!pins) return undefined;
  const subset: Record<string, string> = {};
  for (const id of chunk) {
    if (Object.hasOwn(pins, id) && pins[id]) subset[id] = pins[id];
  }
  return Object.keys(subset).length > 0 ? subset : undefined;
}

// checkedRecordOf is the record the §4.7.11 checks read from a verified
// delivery record.
function checkedRecordOf(rec: ParsedLoad["served"]["record"]): CheckedRecord {
  return {
    id: recordText(rec.id),
    version: recordText(rec.version),
    type: recordText(rec.type),
    content_hash: recordText(rec.content_hash),
    sensitivity: rec.sensitivity,
    frontmatter: rec.frontmatter,
    manifest_body: rec.manifest_body,
    skill_raw: rec.skill_raw,
    resources: rec.resources,
    record_version: rec.record_version,
    layer: rec.layer,
    content_digest: rec.content_digest,
    resource_digests: rec.resource_digests,
  };
}

export class Client {
  readonly registry: string;
  readonly identityProvider: string;
  readonly overlayPath?: string;
  readonly cacheMode: CacheMode;
  readonly clientName: string;
  readonly harness: string;
  private readonly fetcher: typeof fetch;
  // crypto is the §13.12 cryptography profile the client read at
  // construction, and callerFetcher the fetcher the caller supplied.
  private readonly crypto: CryptoSettings;
  private readonly callerFetcher?: typeof fetch;
  private token: string;
  private readonly explicitVerification: { verifySignatures?: string; verifyKeys?: string };
  // The memoized §4.7.9 resolution; resolvedPolicy is set once it settles.
  private verificationPromise?: Promise<Verification>;
  private resolvedPolicy?: VerifyPolicy;
  // spec §6.4 — the overlay index is read on demand and cached per
  // session_id ("cached for the duration of a session_id"). The empty-string
  // key holds the most recent no-session read, which is refreshed each call.
  private readonly overlayCache = new Map<string, LocalOverlay | null>();
  private readonly attestationOptions: { attestationPolicy?: string; attestationPolicyFile?: string | string[] };
  private attestationPromise?: Promise<Attestation>;
  private readonly lockStaleAfterMs: number;
  private readonly maxBundleBytes: number;
  private readonly fetchTimeoutMs: number;
  // bundleCache keeps fetched bundles by the credential that fetched them and
  // the attestation digest, so the client fetches a bundle at most once per
  // digest and credential (§4.7.11 step 8). The registry decides per caller
  // whether it serves a bundle (§7.3.5), so a bundle fetched under one token
  // never answers a check after finishLogin() replaces it with another.
  private readonly bundleCache = new Map<string, Uint8Array>();
  private bundleCacheBytes = 0;

  constructor(opts: ClientOptions) {
    this.registry = opts.registry.replace(/\/$/, "");
    this.identityProvider = opts.identityProvider ?? "oauth-device-code";
    // The explicit/env overlay candidate; the <CWD>/.podium/overlay/ fallback
    // is applied lazily on the first overlay read (§6.4).
    this.overlayPath = opts.overlayPath ?? process.env.PODIUM_OVERLAY_PATH;
    // Spec: §7.6.3 (Cryptography profile in the SDKs) — the profile is read
    // first; under cnsa2 an https registry needs registry-client, Node's
    // environment-proxy mode with an https:// proxy is refused, and a
    // caller-supplied fetcher needs an entry for every surface it serves.
    const proc = globalThis.process;
    this.crypto = cryptoFromEnv(proc?.env ?? {});
    if (this.crypto.cnsa2) {
      if (this.crypto.strict("registry-client") && new URL(this.registry).protocol === "https:") {
        throw configViolation("registry-client", `the registry URL ${this.registry} uses TLS, which the SDK cannot restrict`);
      }
      checkEnvProxy(this.crypto, proc?.env ?? {}, proc?.execArgv ?? []);
      if (!loadNodeModules()) throw configViolation("registry-client", "node:http and node:https cannot be loaded");
      if (opts.fetcher) this.crypto.checkFetcher(["registry-client", "identity", "objectstore"], "a caller-supplied fetcher");
    }
    this.callerFetcher = opts.fetcher;
    this.fetcher = this.fetchOn("registry-client");
    this.token = opts.token ?? "";
    this.clientName = opts.clientName ?? "";
    this.harness = opts.harness ?? "";
    // spec: §7.4 — "podium sync and the SDKs apply the same cache modes." The
    // SDK keeps no persistent content cache, so always-revalidate and
    // offline-first both fetch on every call (nothing is cached to serve),
    // while offline-only "never contact the registry" and raises a structured
    // cache-miss error before any request.
    const mode = opts.cacheMode ?? "always-revalidate";
    if (!CACHE_MODES.includes(mode)) {
      throw new Error(
        `cacheMode must be one of ${CACHE_MODES.join(" | ")}, got ${String(mode)}`,
      );
    }
    this.cacheMode = mode;
    // spec: §4.7.9 / §7.6.3 — an explicit policy is validated here, and the
    // policy and key set resolve on the first registry request, so the
    // constructor performs no I/O.
    if (opts.verifySignatures !== undefined && !POLICIES.includes(opts.verifySignatures)) {
      throw new Error(
        `verifySignatures must be one of ${POLICIES.join(" | ")}, got ${String(opts.verifySignatures)}`,
      );
    }
    this.explicitVerification = {
      verifySignatures: opts.verifySignatures,
      verifyKeys: opts.verifyKeys,
    };
    // spec: §6.6.2, §13.12 — PODIUM_LOCK_STALE_AFTER and
    // PODIUM_ATTESTATION_MAX_BYTES are validated at construction with
    // config.invalid, also for a client whose policy takes no lock, and
    // PODIUM_ATTESTATION_FETCH_TIMEOUT with config.attestation_policy_unavailable.
    const env = globalThis.process?.env ?? {};
    this.lockStaleAfterMs = readLockStaleAfter(env);
    this.maxBundleBytes = readMaxBundleBytes(env);
    this.fetchTimeoutMs = readFetchTimeout(env);
    readRootMaxAge(env.PODIUM_SIGSTORE_ROOT_MAX_AGE, "PODIUM_SIGSTORE_ROOT_MAX_AGE");
    checkModeOption(opts.attestationPolicy);
    this.attestationOptions = { attestationPolicy: opts.attestationPolicy, attestationPolicyFile: opts.attestationPolicyFile };
  }

  // fetchOn returns the fetch of a surface: the caller's fetcher or the
  // global fetch under default, and under cnsa2 the client's own transport
  // unless the caller supplied a fetcher, which construction admitted.
  //
  // Spec: §7.6.3 (Cryptography profile in the SDKs)
  private fetchOn(surface: Surface): typeof fetch {
    if (this.callerFetcher || !this.crypto.cnsa2) return this.callerFetcher ?? fetch;
    return profileFetch(this.crypto, surface);
  }

  // loginFetcher is the fetch of the device flow: under cnsa2 a request to
  // the registry's origin is the registry-client surface, and a request to
  // any other origin, such as a discovered identity endpoint, the identity
  // surface.
  private loginFetcher(): typeof fetch {
    if (this.callerFetcher || !this.crypto.cnsa2) return this.fetcher;
    return originRoutedFetch(this.crypto, this.registry, "identity");
  }

  // attestation resolves the §4.7.11 policy sources and loads every policy
  // file once, before the client's first registry request. A policy above
  // none also loads the optional Sigstore libraries, and a client that
  // cannot load them refuses with config.attestation_policy_unavailable.
  //
  // Spec: §4.7.11 (Policy load), §7.6.3
  private attestation(): Promise<Attestation> {
    if (!this.attestationPromise) {
      const proc = globalThis.process;
      this.attestationPromise = (async () => {
        const settings = await resolveAttestation(
          this.attestationOptions,
          proc?.env ?? {},
          proc ? proc.cwd() : "",
          proc ? (proc.env.HOME ?? proc.env.USERPROFILE) : undefined,
        );
        // Spec: §4.7.11 (Cryptography profile), §7.6.3 — a policy source that
        // names a signer the profile refuses fails the client where it loads.
        checkPolicySigners(this.crypto, settings.policy.signers());
        if (settings.policy.aboveNone()) {
          await checkMldsaSigners(settings.policy);
          try {
            await loadSigstore();
          } catch (e) {
            throw new AttestationFailure(
              CODE_POLICY_UNAVAILABLE,
              "",
              `the attestation policy is above none, and the Sigstore libraries cannot be loaded (${(e as Error).message}); install @sigstore/verify, @sigstore/bundle, @sigstore/protobuf-specs, and @sigstore/core at the versions @lennylabs/podium-sdk names as peer dependencies`,
            );
          }
        }
        return { settings, checker: new Checker(settings.policy, this.bundleSource(), this.maxBundleBytes, this.crypto) };
      })();
    }
    return this.attestationPromise;
  }

  // ownership is the §6.6 context the client's materialize calls write under.
  private async ownership(): Promise<Ownership> {
    return { policy: (await this.attestation()).settings.policy, staleAfterMs: this.lockStaleAfterMs, crypto: this.crypto, registry: this.registry };
  }

  // bundleSource fetches bundles from GET /v1/attestations/{digest} with the
  // client's credential and keeps each one it fetched under the credential
  // the fetch sent. A lookup reads only the bundles kept under the client's
  // current credential.
  //
  // Spec: §4.7.11 (Attestation check, step 8), §7.3.5
  private bundleSource(): BundleSource {
    return {
      bundle: async (digest: string): Promise<Uint8Array> => {
        const cached = this.bundleCache.get(await bundleCacheKey(this.headers().Authorization ?? "", digest));
        if (cached) return cached;
        // PODIUM_ATTESTATION_FETCH_TIMEOUT is one wall-clock deadline over the
        // request and the read of its body together.
        const controller = new AbortController();
        const answered = { status: 0 };
        let timer: ReturnType<typeof setTimeout> | undefined;
        const deadline = new Promise<never>((_, reject) => {
          timer = setTimeout(() => {
            controller.abort();
            // Spec: §4.7.11 step 8 — the status of a 4xx answer other than
            // 404 decides the outcome, so a 400 whose body is still being
            // read for a §7.2.3 refusal at the deadline is invalid (fetch).
            if (refusedStatus(answered.status)) {
              reject(fail(CODE_ATTESTATION_INVALID, C.fetch, `the registry answered the bundle fetch with ${answered.status}`));
              return;
            }
            reject(fail(CODE_REGISTRY_UNREACHABLE, "", "the bundle fetch reached its deadline"));
          }, this.fetchTimeoutMs);
        });
        try {
          const { bundle, credential } = await Promise.race([this.fetchBundle(digest, controller.signal, answered), deadline]);
          await this.keepBundle(credential, digest, bundle);
          return bundle;
        } finally {
          clearTimeout(timer);
        }
      },
    };
  }

  // fetchBundle sends GET /v1/attestations/{digest} and reads the bundle of
  // its answer, at most the base64 length of a bundle at the size limit
  // and 1 KiB more. It returns the bundle with the credential the request
  // sent, "" for none, which the bundle is kept under. It records the status
  // of the answer in answered once the headers arrive.
  //
  // Spec: §4.7.11 (Attestation check, step 8), §7.3.5
  private async fetchBundle(
    digest: string,
    signal: AbortSignal,
    answered: { status: number },
  ): Promise<{ bundle: Uint8Array; credential: string }> {
    const headers = await this.apiHeaders();
    const credential = headers.Authorization ?? "";
    let resp: Response;
    try {
      resp = await this.fetcher(`${this.registry}/v1/attestations/${encodeURIComponent(digest)}`, {
        headers,
        signal,
      });
    } catch (e) {
      if (isProfileRefusal(e)) throw e;
      throw fail(CODE_REGISTRY_UNREACHABLE, "", "the bundle fetch did not reach the registry");
    }
    answered.status = resp.status;
    // spec: §7.2.3 — a bundle fetch the client version floor refuses raises
    // ClientVersionUnsupported, which the attestation check passes on.
    if (resp.status === 400) {
      const err = await errorFromResponse(resp.clone(), "", "");
      if (err instanceof ClientVersionUnsupported) throw err;
    }
    if (resp.status === 404) throw new BundleNotFound(digest);
    if (resp.status >= 500) throw new BundleUnavailable(digest);
    if (resp.status !== 200) throw fail(CODE_ATTESTATION_INVALID, C.fetch, `the registry answered the bundle fetch with ${resp.status}`);
    const limit = Math.ceil(this.maxBundleBytes / 3) * 4 + 1024;
    let read: { body: Uint8Array; over: boolean };
    try {
      read = await readBody(resp, limit);
    } catch {
      throw fail(CODE_REGISTRY_UNREACHABLE, "", "the bundle response could not be read");
    }
    if (read.over) throw fail(CODE_ATTESTATION_INVALID, C.limits, "the bundle response exceeds the size limit");
    try {
      const m = decodeJsonText(read.body);
      const b64 = m instanceof Map ? m.get("bundle") : undefined;
      if (typeof b64 !== "string") throw new Error("no bundle string");
      return { bundle: decodeBase64(b64), credential };
    } catch {
      throw fail(CODE_ATTESTATION_INVALID, C.fetch, "the bundle response is not a JSON object with a canonical base64 bundle");
    }
  }

  // keepBundle keeps a bundle under the credential that fetched it once it
  // passed the step 8 checks of size and digest, so one bad answer is not
  // replayed to later loads. credential is the exact Authorization value the
  // fetch sent, "" for none. The cache is bounded by its count and its total
  // bytes, and reaching a bound empties it.
  private async keepBundle(credential: string, digest: string, bundle: Uint8Array): Promise<void> {
    if (bundle.length > this.maxBundleBytes || (await fileDigest(bundle)) !== digest) return;
    if (this.bundleCache.size >= BUNDLE_CACHE_MAX_ENTRIES || this.bundleCacheBytes + bundle.length > BUNDLE_CACHE_MAX_BYTES) {
      this.bundleCache.clear();
      this.bundleCacheBytes = 0;
    }
    this.bundleCache.set(await bundleCacheKey(credential, digest), bundle);
    this.bundleCacheBytes += bundle.length;
  }


  // verifySignatures is the resolved §4.7.9 policy, or undefined before the
  // client has resolved it.
  get verifySignatures(): VerifyPolicy | undefined {
    return this.resolvedPolicy;
  }

  // verification resolves the §4.7.9 policy and key set once and memoizes the
  // result, a rejection included. Every method that sends a request to the
  // registry awaits it before the request, so an unusable key refuses the call
  // before the registry is contacted; presigned object-store fetches do not
  // await it. The process global is read only when the runtime has one.
  //
  // Spec: §4.7.9, §7.6.3
  private async verification(): Promise<Verification> {
    // spec: §7.6.3 — the attestation policy loads before the first registry
    // request as well.
    await this.attestation();
    if (!this.verificationPromise) {
      const proc = globalThis.process;
      this.verificationPromise = resolveVerification(
        this.explicitVerification,
        proc?.env ?? {},
        proc ? proc.cwd() : "",
        proc ? (proc.env.HOME ?? proc.env.USERPROFILE) : undefined,
      )
        .then((v) => applyProfile(v, this.crypto))
        .then((v) => {
          this.resolvedPolicy = v.policy;
          return v;
        });
    }
    return this.verificationPromise;
  }

  // spec §14.4 / §13.10 — fromEnv "picks up registry URL from sync.yaml +
  // overlay path". The registry resolves from PODIUM_REGISTRY first, then the
  // project-local, project-shared, and user-global sync.yaml scopes (§7.5.2);
  // reading sync.yaml is async, so fromEnv returns a promise. When the
  // registry is unset across every scope the SDK reports the same
  // config.no_registry condition the CLI does (§6.10), pointing at
  // `podium init`.
  static async fromEnv(): Promise<Client> {
    const registry = await resolveRegistry(
      process.env.PODIUM_REGISTRY,
      process.cwd(),
      process.env.HOME ?? process.env.USERPROFILE,
    );
    if (!registry) {
      throw new RegistryError(
        "config.no_registry",
        "no registry configured: set PODIUM_REGISTRY, add defaults.registry to sync.yaml, or run `podium init`",
      );
    }
    // spec: §4.7.9 / §7.6.3 — resolve the delivery-check policy and key set
    // before the client exists, so an unusable key rejects fromEnv.
    const home = process.env.HOME ?? process.env.USERPROFILE;
    const verification = await resolveVerification({}, process.env, process.cwd(), home);
    const client = new Client({
      registry,
      identityProvider: process.env.PODIUM_IDENTITY_PROVIDER,
      overlayPath: process.env.PODIUM_OVERLAY_PATH,
      // §6.3.2 injected session token: the env credential the MCP bridge also
      // reads, so the SDK reaches the registry as the same identity.
      token: process.env.PODIUM_SESSION_TOKEN,
      // §7.4 cache mode, shared with the MCP server and podium sync.
      cacheMode: (process.env.PODIUM_CACHE_MODE as CacheMode) || "always-revalidate",
    });
    client.verificationPromise = Promise.resolve(await applyProfile(verification, client.crypto));
    client.resolvedPolicy = verification.policy;
    return client;
  }

  // guardOffline enforces §7.4 offline-only: the SDK has no local cache, so an
  // offline-only call is always a cache miss and throws the structured
  // network.offline_cache_miss error (the §6.10 network.* namespace, matching
  // the MCP server) before a request is issued.
  private guardOffline(): void {
    if (this.cacheMode === "offline-only") {
      throw new RegistryError(
        "network.offline_cache_miss",
        "offline-only mode: the registry was not contacted and the SDK keeps no offline cache",
      );
    }
  }

  // unreachableError maps a transport-level fetch rejection to the §7.4
  // network.registry_unreachable structured error. A connection
  // refused or DNS failure rejects the fetch promise (a TypeError) before any
  // Response exists. The SDK keeps no content cache, so an unreachable registry
  // in any mode that contacts it (always-revalidate and offline-first;
  // offline-only short-circuits in guardOffline) is a no-cache miss. The error
  // mirrors the MCP bridge's namespaced code, retryable flag, and hint.
  private unreachableError(cause: unknown): RegistryError {
    const detail = cause instanceof Error ? cause.message : String(cause);
    return new RegistryError(
      "network.registry_unreachable",
      `the registry at ${this.registry} is unreachable: ${detail}`,
      true,
      {},
      "Check network connectivity to the registry; the request can be retried once it is reachable.",
    );
  }

  // headers returns request headers with the Bearer credential attached when
  // a token is configured (spec: §7.6).
  private headers(extra?: Record<string, string>): Record<string, string> {
    const h: Record<string, string> = { ...(extra ?? {}) };
    if (this.token) h.Authorization = `Bearer ${this.token}`;
    return h;
  }

  // apiHeaders returns the headers of a control-plane request, which names the
  // client in X-Podium-Client. The manifest-link and large-resource fetches
  // keep headers(), because §7.2.2 sends the value on no request that follows
  // a presigned or /objects link.
  //
  // Spec: §7.2.2, §7.6
  private async apiHeaders(extra?: Record<string, string>): Promise<Record<string, string>> {
    return {
      ...this.headers(extra),
      "X-Podium-Client": clientHeader(await sdkVersion(), this.clientName, this.harness),
    };
  }

  // overlayIndex reads the overlay on demand, applying the §6.4 CWD fallback
  // and caching per session_id. With no session_id the overlay is re-read on
  // each call so in-progress edits stay visible.
  private async overlayIndex(sessionID = ""): Promise<LocalOverlay | null> {
    if (sessionID && this.overlayCache.has(sessionID)) {
      return this.overlayCache.get(sessionID) ?? null;
    }
    const path = await resolveOverlayPath(
      this.overlayPath,
      undefined,
      process.cwd(),
    );
    let index: LocalOverlay | null = path ? await loadOverlayOrWarn(path) : null;
    if (index) await this.filterOverlay(index);
    if (index && index.artifacts.size === 0) index = null;
    if (sessionID) this.overlayCache.set(sessionID, index);
    return index;
  }

  // filterOverlay applies the §4.7.11 rules to the workspace overlay, a
  // repository source of artifacts: a package whose ID or resource path
  // breaks the well-formed rule is skipped under every mode, and a package
  // whose ID the user sources resolve to require is not applied unless
  // defaults.attestation.overlay in ~/.podium/sync.yaml is allow; deny skips
  // every package. Each skip is a warning, and the ID is served from the
  // registry.
  //
  // Spec: §4.7.11 (Well-formed requests and records, Workspace overlay)
  private async filterOverlay(index: LocalOverlay): Promise<void> {
    const { settings } = await this.attestation();
    for (const [id, art] of [...index.artifacts]) {
      try {
        checkRequestedID(id);
        for (const rel of Object.keys(art.resources)) checkResourcePath(rel);
      } catch (e) {
        index.artifacts.delete(id);
        globalThis.process?.emitWarning(`workspace overlay package ${JSON.stringify(id)} skipped: ${(e as Error).message}`);
        continue;
      }
      const skip =
        settings.overlay === "deny" ||
        (settings.overlay !== "allow" && settings.policy.resolve(id).userMode === "require");
      if (skip) {
        index.artifacts.delete(id);
        const f = fail(CODE_ATTESTATION_UNTRUSTED, C.overlay, "the overlay artifact is not applied");
        emitAttestationWarning(f.warningText(id), f.code);
      }
    }
  }

  // resolveDeviceFlow resolves the device-flow configuration for startLogin()
  // and login(): explicit options win, then the PODIUM_OAUTH_* environment
  // variables, then the registry's RFC 8414 metadata.
  private async resolveDeviceFlow(opts: LoginOptions): Promise<DeviceFlow> {
    const clientID =
      opts.clientID ?? process.env.PODIUM_OAUTH_CLIENT_ID ?? "podium-cli";
    const scopes = opts.scopes ?? ["openid", "profile", "email", "groups"];
    const audience = opts.audience ?? process.env.PODIUM_OAUTH_AUDIENCE ?? "";
    let deviceUrl =
      opts.deviceAuthorizationEndpoint ??
      process.env.PODIUM_OAUTH_AUTHORIZATION_ENDPOINT ??
      "";
    let tokenUrl = opts.tokenEndpoint ?? process.env.PODIUM_OAUTH_TOKEN_URL ?? "";
    if (!deviceUrl) {
      // Discovery is a registry request, so the §4.7.9 resolution precedes it.
      await this.verification();
      const discovered = await discoverIdp(this.registry, this.loginFetcher());
      deviceUrl = discovered.deviceUrl;
      if (!tokenUrl) tokenUrl = discovered.tokenUrl;
    }
    if (!tokenUrl) tokenUrl = this.registry.replace(/\/$/, "") + "/oauth2/token";
    return { deviceUrl, tokenUrl, clientID, scopes, audience };
  }

  // Spec: §6.3 — startLogin() is the start call of the non-blocking pair. It
  // sends the device-authorization request and returns a PendingLogin whose
  // code expiry runs from this call. It prints nothing, opens no browser, and
  // does not poll, so the calling application decides how to show the code.
  async startLogin(opts: LoginOptions = {}): Promise<PendingLogin> {
    const flow = await this.resolveDeviceFlow(opts);
    const auth = await initiate(
      flow.deviceUrl,
      flow.clientID,
      flow.scopes,
      flow.audience,
      this.loginFetcher(),
    );
    return createPendingLogin(auth, flow.tokenUrl, flow.clientID, this.loginFetcher(), Date.now);
  }

  // Spec: §6.3 — finishLogin() is the finish call. It polls until the user
  // approves, the code expires, timeoutMs elapses, or signal aborts, and it
  // consumes the handle whatever the outcome. On success the access token is
  // held in memory on this client and attached as the Authorization: Bearer
  // credential on later requests (§7.6); it is neither persisted nor
  // refreshed. A handle belongs to the client whose startLogin() produced it.
  // Finishing it on another client is unsupported: the polling uses the
  // starting client's fetcher, but the token lands on this one.
  async finishLogin(
    pending: PendingLogin,
    opts: FinishLoginOptions = {},
  ): Promise<Tokens> {
    const tokens = await finishPending(pending, opts);
    this.token = tokens.accessToken;
    return tokens;
  }

  // Spec: §6.3 — login() composes the pair: startLogin(), the verification URL
  // and user code printed to stderr, then finishLogin(). It blocks until the
  // flow completes and keeps the blocking contract for scripts.
  async login(opts: LoginOptions & { timeoutMs?: number } = {}): Promise<Tokens> {
    const pending = await this.startLogin(opts);
    process.stderr.write(`Visit: ${pending.verificationUri}\n`);
    process.stderr.write(`User code: ${pending.userCode}\n`);
    return this.finishLogin(pending, { timeoutMs: opts.timeoutMs });
  }

  // spec: §4.5.4 / §4.5.5 / §5.1 — load_domain proxies the
  // registry's rendered result and, when a workspace overlay is configured,
  // composes the overlay DOMAIN.md set and overlay artifacts onto it
  // client-side. The overlay is the highest-precedence layer in the caller's
  // effective view (§6.4). With no overlay the behavior is identical to the
  // pre-merge proxy.
  //
  // depth is unset by default. The query parameter is omitted unless the
  // caller supplies one (get() drops undefined values), so the registry
  // applies its configured default max_depth (3) rather than the SDK forcing a
  // single rendered level.
  async loadDomain(path = "", depth?: number): Promise<LoadDomainResult> {
    const params = {
      ...(path ? { path } : {}),
      ...(depth !== undefined ? { depth } : {}),
    };
    const index = await this.overlayForDomain();
    if (!index || (index.domains.size === 0 && index.artifacts.size === 0)) {
      return (await this.get("/v1/load_domain", params)) as LoadDomainResult;
    }
    let reg: LoadDomainResult;
    try {
      reg = (await this.get("/v1/load_domain", params)) as LoadDomainResult;
    } catch (e) {
      // spec §4.5.2 / §6.4 — a domain that exists only in the workspace overlay
      // is part of the effective view, but the registry 404s it because it never
      // sees the overlay. Synthesize an empty result and compose the overlay onto
      // it; any other error propagates.
      if (
        e instanceof RegistryError &&
        e.code === "domain.not_found" &&
        overlayHasDomainContent(path, index.domains, [...index.artifacts.values()])
      ) {
        reg = { path, subdomains: [], notable: [] };
      } else {
        throw e;
      }
    }
    return this.mergeDomain(reg, path, depth, index);
  }

  // catalog issues GET /v1/catalog?scope=<scope> and returns the visible
  // artifact descriptors under that scope (§4.5.2 merged-view glob
  // resolution). A registry-side error degrades the merge to overlay-only
  // resolution rather than failing the call, so any rejection yields [].
  private async catalog(
    scope: string,
  ): Promise<Array<{ id: string; type?: string; summary?: string }>> {
    try {
      const body = (await this.get("/v1/catalog", scope ? { scope } : {})) as {
        artifacts?: Array<{ id: string; type?: string; summary?: string }>;
      };
      return body.artifacts ?? [];
    } catch {
      return [];
    }
  }

  // mergeDomain composes the workspace overlay onto the registry load_domain
  // result for path, per §4.5.4. With no overlay domains and no overlay
  // artifacts the registry result passes through unchanged.
  private async mergeDomain(
    reg: LoadDomainResult,
    path: string,
    depth: number | undefined,
    index: LocalOverlay | null,
  ): Promise<LoadDomainResult> {
    if (!index || (index.domains.size === 0 && index.artifacts.size === 0)) {
      reg.subdomains = reg.subdomains ?? [];
      reg.notable = reg.notable ?? [];
      return reg;
    }
    const domains = index.domains;
    const records = [...index.artifacts.values()];
    const od = domains.get(path);

    // §4.5.4 keywords append-unique. The root has no DOMAIN.md (§4.5.5), so a
    // description/keyword override applies only to a non-root requested path.
    if (path !== "" && od && od.keywords.length > 0) {
      reg.keywords = uniqueAppend(reg.keywords ?? [], od.keywords);
    }
    // §4.5.4 description/body, overlay highest precedence.
    if (path !== "" && od) {
      if (od.body.trim() !== "") reg.description = od.body;
      else if (od.description !== "") reg.description = od.description;
    }

    // §4.5.5 notable candidate pool extension.
    const candidates = await this.overlayNotableCandidates(path, od, records);
    reg.notable = mergeNotable(
      reg.notable ?? [],
      candidates,
      mergedFeatured(reg.notable ?? [], od),
      od?.notableCount ?? 0,
    );

    // §4.5.5 subdomain enumeration extension and §4.5.3 unlisted pruning.
    reg.subdomains = mergeSubdomains(
      reg.subdomains ?? [],
      path,
      renderDepth(depth),
      domains,
      records,
    );
    return reg;
  }

  // overlayNotableCandidates returns the overlay's contribution to the §4.5.5
  // notable candidate pool for path: the overlay's direct child artifacts
  // (after the merged DOMAIN.md exclude:) plus the overlay DOMAIN.md include:
  // set resolved over the merged view (registry catalog ∪ overlay).
  private async overlayNotableCandidates(
    path: string,
    od: OverlayDomain | undefined,
    records: OverlayArtifact[],
  ): Promise<LoadDomainNotable[]> {
    const include = od?.include ?? [];
    const exclude = od?.exclude ?? [];
    const out: LoadDomainNotable[] = [];
    const seen = new Set<string>();
    for (const rec of records) {
      if (parentOf(rec.id) !== path) continue;
      if (matchAny(exclude, rec.id)) continue;
      if (seen.has(rec.id)) continue;
      seen.add(rec.id);
      out.push(overlayArtifactDescriptor(rec));
    }
    if (include.length > 0) {
      for (const m of await this.resolveOverlayIncludes(include, exclude, records)) {
        if (seen.has(m.id)) continue;
        seen.add(m.id);
        out.push(m);
      }
    }
    return out;
  }

  // resolveOverlayIncludes resolves the overlay DOMAIN.md include:/exclude:
  // globs over the merged view (registry catalog ∪ overlay) per §4.5.2 and maps
  // each match to a notable descriptor: an overlay record (highest precedence)
  // when the id is in the overlay, otherwise the registry catalog descriptor.
  private async resolveOverlayIncludes(
    include: string[],
    exclude: string[],
    records: OverlayArtifact[],
  ): Promise<LoadDomainNotable[]> {
    const catalog = await this.fetchCatalogForIncludes(include);
    const overlayByID = new Map<string, OverlayArtifact>();
    for (const rec of records) overlayByID.set(rec.id, rec);
    const seen = new Set<string>();
    const ids: string[] = [];
    for (const id of catalog.keys()) {
      if (!seen.has(id)) {
        seen.add(id);
        ids.push(id);
      }
    }
    for (const id of overlayByID.keys()) {
      if (!seen.has(id)) {
        seen.add(id);
        ids.push(id);
      }
    }
    ids.sort();
    const out: LoadDomainNotable[] = [];
    for (const id of resolveImports(include, exclude, ids)) {
      const rec = overlayByID.get(id);
      if (rec) {
        out.push(overlayArtifactDescriptor(rec));
        continue;
      }
      const e = catalog.get(id);
      if (e) out.push(e);
    }
    return out;
  }

  // fetchCatalogForIncludes fetches the registry catalog descriptors needed to
  // resolve include over the merged view, keyed by id. It scopes each request
  // to the literal path prefix of an include pattern; a leading-glob pattern
  // widens the fetch to the whole visible catalog.
  private async fetchCatalogForIncludes(
    include: string[],
  ): Promise<Map<string, LoadDomainNotable>> {
    const prefixes = new Set<string>();
    let full = false;
    for (const p of include) {
      const pre = globLiteralPrefix(p);
      if (pre === "") {
        full = true;
        break;
      }
      prefixes.add(pre);
    }
    const out = new Map<string, LoadDomainNotable>();
    const fetch = async (scope: string): Promise<void> => {
      for (const e of await this.catalog(scope)) {
        out.set(e.id, { id: e.id, type: e.type, summary: e.summary });
      }
    };
    if (full) {
      await fetch("");
      return out;
    }
    for (const pre of prefixes) await fetch(pre);
    return out;
  }

  // overlayForDomain reads the overlay for the load_domain merge. Unlike
  // overlayIndex it keeps a domain-only overlay (DOMAIN.md files with no
  // overlay artifacts) visible, so an overlay that only re-describes or prunes
  // domains still composes onto the registry tree (§4.5.4).
  private async overlayForDomain(): Promise<LocalOverlay | null> {
    const overlayPath = await resolveOverlayPath(this.overlayPath, undefined, process.cwd());
    return overlayPath ? loadOverlayOrWarn(overlayPath) : null;
  }

  async searchDomains(
    query = "",
    opts: { scope?: string; topK?: number } = {},
  ): Promise<SearchResult> {
    // spec: §11 (Search browse mode test) — top_k > 50 is rejected with a
    // structured registry.invalid_argument error, enforced client-side in the
    // SDK as well as server-side at the registry (§6.10).
    checkTopK(opts.topK ?? 10);
    const params: Record<string, unknown> = { top_k: opts.topK ?? 10 };
    if (query) params.query = query;
    if (opts.scope) params.scope = opts.scope;
    return this.get("/v1/search_domains", params) as Promise<SearchResult>;
  }

  async searchArtifacts(
    query = "",
    opts: {
      type?: string;
      scope?: string;
      tags?: string[];
      topK?: number;
      // spec: §7.6 — session_id for session-consistent retrieval.
      sessionID?: string;
    } = {},
  ): Promise<SearchResult> {
    // spec: §11 (Search browse mode test) — client-side top_k cap, mirroring
    // the server's registry.invalid_argument rejection (§6.10).
    checkTopK(opts.topK ?? 10);
    const params: Record<string, unknown> = { top_k: opts.topK ?? 10 };
    if (query) params.query = query;
    if (opts.type) params.type = opts.type;
    if (opts.scope) params.scope = opts.scope;
    if (opts.tags?.length) params.tags = opts.tags.join(",");
    if (opts.sessionID) params.session_id = opts.sessionID;
    const body = (await this.get("/v1/search_artifacts", params)) as SearchResult;
    return this.fuseOverlay(body, query, opts);
  }

  // fuseOverlay merges workspace-overlay hits into the registry results via
  // RRF (spec §6.4, §6.4.1). The overlay is the highest-precedence layer, so
  // an overlay artifact's metadata wins over a same-id registry hit. With no
  // overlay configured the registry result passes through unchanged.
  private async fuseOverlay(
    body: SearchResult,
    query: string,
    opts: { type?: string; scope?: string; tags?: string[]; topK?: number; sessionID?: string },
  ): Promise<SearchResult> {
    const index = await this.overlayIndex(opts.sessionID ?? "");
    if (!index) return { ...body, results: body.results ?? [] };
    const topK = opts.topK ?? 10;
    const filters = { type: opts.type, scope: opts.scope, tags: opts.tags };
    // spec: §5, §6.4 (Collisions with registry-side artifacts) — the overlay
    // replaces the registry's copy of every ID it holds, whether or not the
    // overlay's own text matches the query, so each such registry result
    // describes the overlay copy, as loadArtifact does, and one whose overlay
    // copy fails the filters leaves the results.
    const eligible = new Set(index.search("", { ...filters, topK: Math.max(index.artifacts.size, 1) }).map((a) => a.id));
    const served: ArtifactDescriptor[] = [];
    for (const r of body.results ?? []) {
      const held = index.get(r.id);
      if (!held) served.push(r);
      else if (eligible.has(r.id)) served.push(overlaySearchDescriptor(held, r.score ?? 0));
    }
    const total = Math.max((body.total_matched ?? 0) - ((body.results ?? []).length - served.length), 0);
    const registryResults = served;
    // spec §6.4: thread `scope` into the overlay search so a scoped query
    // excludes out-of-scope overlay artifacts, matching the registry stream
    // and the Go MCP server.
    const hits = index.search(query, { ...filters, topK });
    if (hits.length === 0) return { ...body, results: registryResults, total_matched: total };
    const overlayIDs = hits.map((h) => h.id);
    const registryIDs = registryResults.map((r) => r.id);
    const fused = rrfFuse([overlayIDs, registryIDs]);
    const byID = new Map<string, ArtifactDescriptor>();
    for (const r of registryResults) byID.set(r.id, { ...r });
    for (const h of hits) byID.set(h.id, overlaySearchDescriptor(h, fused.get(h.id) ?? 0));
    for (const r of registryResults) {
      if (!overlayIDs.includes(r.id)) {
        const d = byID.get(r.id);
        if (d) d.score = fused.get(r.id) ?? r.score ?? 0;
      }
    }
    const merged = [...byID.values()]
      .sort((a, b) => (b.score ?? 0) - (a.score ?? 0) || (a.id < b.id ? -1 : 1))
      .slice(0, topK);
    const extra = overlayIDs.filter((id) => !registryIDs.includes(id)).length;
    return { ...body, results: merged, total_matched: total + extra };
  }

  // spec: §7.6.1 — load_artifact accepts session_id for consistent latest
  // resolution within a session (§4.7.6). opts.layer names the layer of the
  // copy to load (§4.6 Same-ID copies, §7.2 Load request); empty or absent
  // loads the copy of the caller's serving layer.
  async loadArtifact(
    id: string,
    version?: string,
    opts: { sessionID?: string; layer?: string; fetcher?: typeof fetch } = {},
  ): Promise<LoadedArtifact> {
    // spec: §4.7.11 — the requested ID meets the well-formed rule before any
    // request, under every attestation mode.
    checkRequestedID(id);
    // spec §6.4 — the overlay is the highest-precedence layer, so an
    // in-progress overlay artifact resolves ahead of the registry. A pinned
    // version still goes to the registry: the overlay carries a single
    // working copy, not a version history. A load that names a registry
    // layer is answered by that layer's copy, and the overlay does not
    // answer it.
    if (!version && !opts.layer) {
      const index = await this.overlayIndex(opts.sessionID ?? "");
      const art = index?.get(id);
      if (art) {
        return this.owned(new LoadedArtifact({
          id: art.id,
          type: art.type,
          version: art.version,
          manifest_body: art.body,
          frontmatter: art.frontmatter,
          skill_raw: art.skillRaw,
          resources: art.resources,
          large_resources: {},
          // spec §6.4 (Overlay layer label) — every consumer names the
          // overlay `overlay`, whatever the overlay directory is called.
          layer: RESERVED_LAYER_ID,
        }));
      }
    }
    const layer = opts.layer ?? "";
    const params: Record<string, unknown> = { id };
    // Spec: §4.7.6, §7.6.3 — under cnsa2 a sha256: content pin is refused
    // before the request unless content-pin has an entry.
    if (version) checkPin(this.crypto, version);
    if (version) params.version = version;
    if (opts.sessionID) params.session_id = opts.sessionID;
    if (layer) params.layer = layer;
    // spec: §4.7.10 / §7.6.3 — the body is decoded by the verification
    // procedure from its raw bytes, the manifest document is fetched and
    // checked, and the record is verified before anything is returned. Every
    // load names the highest delivery record version this release
    // implements, which a release before 0.8.0 ignores.
    const parsed = await parseLoadResponse(
      await this.getRaw("/v1/load_artifact", params, { [DELIVERY_RECORD_HEADER]: String(RECORD_VERSION_IMPLEMENTED) }),
    );
    if (parsed.manifestLink) {
      await this.placeManifestBody(parsed, presignedFetcher({ staleAfterMs: 0, crypto: this.crypto, registry: this.registry }, opts.fetcher));
    }
    const verification = await this.verification();
    await checkDelivery(parsed.served, verification);
    // spec: §4.7.11 — the request binding, which names the requested layer,
    // and, under a mode above none, the
    // attestation check run on the verified record before it is returned.
    const { checker } = await this.attestation();
    const result = await checker.verify({
      request: { id, pin: version ?? "", layer },
      record: checkedRecordOf(parsed.served.record),
      members: parsed.members,
    });
    warnEach(id, result.warnings);
    return this.owned(loadedArtifactFrom(parsed));
  }

  // owned attaches the client's §6.6 ownership context to a result.
  private async owned<T extends object>(result: T): Promise<T> {
    ownershipOf.set(result, await this.ownership());
    return result;
  }

  // placeManifestBody resolves a presigned manifest_body_url (spec §6.6) into
  // the served record. A canonical manifest above the 256 KB inline cutoff
  // arrives as a link with the inline manifest fields cleared. The document is
  // fetched from the link's exact-name presigned_url, so an unknown url member
  // is ignored as the Go consumers ignore it, and the fetched bytes are checked
  // against the link's content_hash and, in a version 3 response, its
  // content_digest before the body is derived. The record
  // keeps the fetched bytes rather than decoded text, because the registry
  // frames the raw document and a document that is not valid UTF-8 would
  // otherwise fail the delivery hash.
  private async placeManifestBody(parsed: ParsedLoad, fetcher: typeof fetch): Promise<void> {
    const link = parsed.manifestLink as ManifestLink;
    // The client's token goes to a URL that is not SigV4 presigned (§13.12).
    const resp = await fetcher(link.presigned_url, {
      headers: presignedSigV4(link.presigned_url) ? {} : this.headers(),
    });
    if (!resp.ok) {
      throw new RegistryError("registry.unknown", `fetch manifest body: HTTP ${resp.status}`);
    }
    const doc = new Uint8Array(await resp.arrayBuffer());
    await checkLinked(doc, link.content_hash, "manifest_body_url document", link.content_digest);
    placeManifestDocument(parsed.served, doc, manifestBodyOf(doc));
  }

  // Spec §7.6.2 — bulk fetch via POST /v1/artifacts:batchLoad. The
  // §7.6.2 hard cap is 50 IDs per request; this method splits
  // larger sets transparently. Each returned envelope carries
  // status="ok" with manifest bytes, or status="error" with a
  // §6.10 envelope. Partial failure does not throw. The request
  // selects no harness (§7.6.2), so the body carries only ids,
  // session_id, version_pins, layer_pins, and delivery_record.
  // opts.layerPins maps an ID to the layer of its copy (§4.6 Same-ID
  // copies); an ID it does not name loads the serving layer's copy.
  async loadArtifacts(
    ids: string[],
    opts: {
      sessionID?: string;
      versionPins?: Record<string, string>;
      layerPins?: Record<string, string>;
    } = {},
  ): Promise<BatchResult[]> {
    // spec: §7.6.2 — a pin key that names no requested ID is refused before
    // the empty-call return, so a call with no IDs refuses every pin.
    checkPinKeys(ids, opts.layerPins, opts.versionPins);
    if (ids.length === 0) return [];
    // spec: §4.7.11 — every requested ID meets the well-formed rule before
    // the request is sent.
    for (const id of ids) checkRequestedID(id);
    // Spec: §4.7.6, §7.6.3 — a sha256: content pin is refused under cnsa2
    // before any request unless content-pin has an entry.
    for (const pin of Object.values(opts.versionPins ?? {})) checkPin(this.crypto, pin);
    // spec: §7.6.3 — resolve the §4.7.9 policy before the registry request.
    const verification = await this.verification();
    // §7.4 offline-only short-circuit before any network request.
    this.guardOffline();
    // Every chunk is parsed before any result is built, so a refused body in
    // any chunk rejects the call with no entries (§7.6.3).
    const entries: BatchEntry[] = [];
    const cap = 50;
    for (let i = 0; i < ids.length; i += cap) {
      const chunk = ids.slice(i, i + cap);
      // spec: §7.2, §7.6.2 — every batch names the highest record version
      // this release implements.
      const body: Record<string, unknown> = { ids: chunk, delivery_record: RECORD_VERSION_IMPLEMENTED };
      if (opts.sessionID) body.session_id = opts.sessionID;
      const versionPins = pinSubset(opts.versionPins, chunk);
      if (versionPins) body.version_pins = versionPins;
      const layerPins = pinSubset(opts.layerPins, chunk);
      if (layerPins) body.layer_pins = layerPins;
      let resp: Response;
      try {
        resp = await this.fetcher(this.registry + "/v1/artifacts:batchLoad", {
          method: "POST",
          headers: await this.apiHeaders({ "Content-Type": "application/json" }),
          body: JSON.stringify(body),
        });
      } catch (e) {
        if (isProfileRefusal(e)) throw e;
        // spec: §7.4 — an unreachable registry on the batch path also surfaces
        // the structured no-cache error.
        throw this.unreachableError(e);
      }
      if (!resp.ok) {
        let envelope: Record<string, unknown> = {};
        try {
          envelope = (await resp.json()) as Record<string, unknown>;
        } catch {
          // ignore parse errors
        }
        // spec: §13.2.1 / §6.10 — a write rejected with registry.read_only
        // surfaces as RegistryReadOnly (a RegistryError subclass).
        throw registryErrorFromEnvelope({
          code: envelope.code ?? "registry.unknown",
          message: envelope.message ?? `HTTP ${resp.status}`,
          retryable: envelope.retryable,
          details: envelope.details,
          suggested_action: envelope.suggested_action,
        });
      }
      entries.push(...(await parseBatchResponse(new Uint8Array(await resp.arrayBuffer()))));
    }
    // spec: §4.7.11 Batch entries — each decoded ok entry is matched to the
    // request by its id; an entry that answers no requested ID, or repeats
    // one, becomes an error result.
    const pins = opts.versionPins ?? {};
    const layerPins = opts.layerPins ?? {};
    const decoded = entries.filter((e) => e.served && !e.error);
    const bound = bindBatch(
      ids,
      pins,
      decoded.map((e) => {
        const rec = (e.served as NonNullable<BatchEntry["served"]>).record;
        return {
          id: recordText(rec.id),
          version: recordText(rec.version),
          contentHash: recordText(rec.content_hash),
          contentDigest: rec.content_digest,
          recordVersion: rec.record_version,
          layer: rec.layer,
        };
      }),
      { layerPins },
    );
    const binding = new Map(decoded.map((e, i) => [e, bound[i]]));
    const { checker } = await this.attestation();
    const ownership = await this.ownership();
    const out: BatchResult[] = [];
    for (const entry of entries) {
      const result = await batchResultFrom(
        entry,
        verification,
        checker,
        Object.hasOwn(pins, entry.id) ? pins[entry.id] : "",
        binding.get(entry),
        { layer: Object.hasOwn(layerPins, entry.id) ? layerPins[entry.id] : "" },
      );
      ownershipOf.set(result, ownership);
      out.push(result);
    }
    return out;
  }

  // Spec §7.6 — dependents_of returns reverse-dependency edges for
  // impact analysis (delegates_to and mcpServers).
  async dependentsOf(artifactID: string): Promise<DependencyEdge[]> {
    const body = (await this.get("/v1/dependents", { id: artifactID })) as {
      edges?: DependencyEdge[];
    };
    return body.edges ?? [];
  }

  // Spec §3.5 — preview_scope returns aggregated metadata for the
  // calling identity's effective view (counts only).
  async previewScope(): Promise<ScopePreview> {
    return this.get("/v1/scope/preview", {}) as Promise<ScopePreview>;
  }

  // Spec §7.6 — subscribe streams change events as JSON Lines, yielding
  // every line, `_heartbeat` and `_resync` included. The iteration ends with
  // the connection and does not reconnect: a caller resumes by calling
  // subscribe again with `opts.after` set to the `id` of the last event it
  // received, and re-reads the state it follows on `_resync`.
  async *subscribe(eventTypes: string[], opts: { after?: string } = {}): AsyncIterable<RegistryEvent> {
    // spec: §7.6.3 — resolve the §4.7.9 policy before the registry request.
    await this.verification();
    // §7.4 offline-only short-circuit before opening the event stream.
    this.guardOffline();
    const url = new URL(this.registry + "/v1/events");
    for (const t of eventTypes) {
      url.searchParams.append("type", t);
    }
    if (opts.after !== undefined) {
      url.searchParams.set("after", opts.after);
    }
    let resp: Response;
    try {
      resp = await this.fetcher(url.toString(), { headers: await this.apiHeaders() });
    } catch (e) {
      if (isProfileRefusal(e)) throw e;
      // spec: §7.4 — an unreachable registry on the event stream surfaces the
      // structured no-cache error.
      throw this.unreachableError(e);
    }
    // spec: §6.10, §7.2.3 — a refused subscription surfaces its envelope, so
    // a client version refusal raises ClientVersionUnsupported here as on
    // every other request.
    if (!resp.ok) {
      throw await errorFromResponse(resp, "registry.unavailable", `subscribe HTTP ${resp.status}`);
    }
    if (!resp.body) {
      throw new RegistryError("registry.unavailable", `subscribe HTTP ${resp.status}`);
    }
    const reader = resp.body.getReader();
    const decoder = new TextDecoder();
    let buffer = "";
    for (;;) {
      const { value, done } = await reader.read();
      if (done) return;
      buffer += decoder.decode(value, { stream: true });
      let nl = buffer.indexOf("\n");
      while (nl >= 0) {
        const line = buffer.slice(0, nl);
        buffer = buffer.slice(nl + 1);
        if (line.trim() !== "") {
          yield JSON.parse(line) as RegistryEvent;
        }
        nl = buffer.indexOf("\n");
      }
    }
  }

  private async get(path: string, params: Record<string, unknown>): Promise<unknown> {
    return JSON.parse(new TextDecoder().decode(await this.getRaw(path, params)));
  }

  // getRaw issues a registry GET and returns the raw response body.
  private async getRaw(path: string, params: Record<string, unknown>, extra?: Record<string, string>): Promise<Uint8Array> {
    // spec: §7.6.3 — resolve the §4.7.9 policy before the registry request.
    await this.verification();
    // §7.4 offline-only short-circuit before any network request.
    this.guardOffline();
    const url = new URL(this.registry + path);
    for (const [k, v] of Object.entries(params)) {
      if (v === undefined || v === null) continue;
      url.searchParams.set(k, String(v));
    }
    let resp: Response;
    try {
      resp = await this.fetcher(url.toString(), { headers: await this.apiHeaders(extra) });
    } catch (e) {
      if (isProfileRefusal(e)) throw e;
      // spec: §7.4 — a rejected fetch (no Response) is the always-revalidate
      // no-cache case.
      throw this.unreachableError(e);
    }
    if (!resp.ok) {
      let envelope: Record<string, unknown> = {};
      try {
        envelope = (await resp.json()) as Record<string, unknown>;
      } catch {
        // ignore parse errors; fall through to generic error.
      }
      // spec: §13.2.1 / §6.10 — registry.read_only surfaces as
      // RegistryReadOnly so read callers can detect the degraded mode.
      throw registryErrorFromEnvelope({
        code: envelope.code ?? "registry.unknown",
        message: envelope.message ?? `HTTP ${resp.status}`,
        retryable: envelope.retryable,
        details: envelope.details,
        suggested_action: envelope.suggested_action,
      });
    }
    return new Uint8Array(await resp.arrayBuffer());
  }
}
