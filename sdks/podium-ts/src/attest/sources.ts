// The policy sources of the TypeScript SDK (spec §4.7.11 Policy sources,
// §7.6.3): the client arguments and the environment of the process, which
// are user sources, the defaults.attestation block of ~/.podium/sync.yaml,
// a user source, and the defaults.attestation block of the workspace
// sync.yaml and sync.local.yaml, which are repository sources. Every source
// contributes, and none replaces another.

import { discoverWorkspace } from "../config.js";
import { EMBEDDED_ROOT_DATE } from "./root_date.js";
import { readAttestationBlock, type AttestationKeys } from "./syncyaml.js";
import { AttestationFailure, CODE_CONFIG_INVALID, CODE_POLICY_UNAVAILABLE, emitAttestationWarning, fail } from "./failure.js";
import { CODE_UNAVAILABLE as CODE_SIGNATURE_UNAVAILABLE, MLDSA_REQUIREMENT, mldsaAvailable } from "../delivery.js";
import { DEFAULT_MAX_BUNDLE_BYTES } from "./check.js";
import { parseGoDuration } from "./record_lock.js";
import {
  aboveNone,
  newPolicyFile,
  parseMode,
  parsePolicyDocument,
  Policy,
  type Mode,
  type PolicyFile,
  type PublicGoodRoot,
  type Source,
  type SourceClass,
} from "./policy.js";
import { embeddedPublicGoodRoot, loadTrustedRootFile, type TrustedRoot } from "./roots.js";

type Env = Record<string, string | undefined>;

// AttestationOptions are the client's own attestation arguments.
export interface AttestationOptions {
  attestationPolicy?: string;
  attestationPolicyFile?: string | string[];
}

// AttestationSettings are the resolved settings of a client.
export interface AttestationSettings {
  policy: Policy;
  // overlay is the defaults.attestation.overlay value of ~/.podium/sync.yaml:
  // allow, deny, or "" when unset.
  overlay: "" | "allow" | "deny";
}

const MAX_BUNDLE_BYTES_LIMIT = 1 << 30;

// readMaxBundleBytes reads PODIUM_ATTESTATION_MAX_BYTES: unset or blank is
// the default of 1 MiB, and a value that is not plain decimal digits from 1
// to 1 GiB is config.invalid.
//
// Spec: §13.12
export function readMaxBundleBytes(env: Env): number {
  const raw = (env.PODIUM_ATTESTATION_MAX_BYTES ?? "").trim();
  if (raw === "") return DEFAULT_MAX_BUNDLE_BYTES;
  const n = /^[0-9]+$/.test(raw) ? Number(raw) : NaN;
  if (!(n >= 1 && n <= MAX_BUNDLE_BYTES_LIMIT)) {
    throw fail(CODE_CONFIG_INVALID, "", `PODIUM_ATTESTATION_MAX_BYTES must be a number of bytes from 1 to ${MAX_BUNDLE_BYTES_LIMIT}, got ${JSON.stringify(raw)}`);
  }
  return n;
}

// DEFAULT_FETCH_TIMEOUT_MS is the default deadline of one bundle fetch.
export const DEFAULT_FETCH_TIMEOUT_MS = 30_000;

// readFetchTimeout reads PODIUM_ATTESTATION_FETCH_TIMEOUT, the deadline of
// one bundle fetch of step 8, as a Go duration above zero; the client's other
// registry requests carry no deadline of their own. An empty value is the
// default of 30 seconds, and any other value is
// config.attestation_policy_unavailable.
//
// Spec: §4.7.11 (Attestation check, step 8), §6.2, §7.6.3
export function readFetchTimeout(env: Env): number {
  const raw = (env.PODIUM_ATTESTATION_FETCH_TIMEOUT ?? "").trim();
  if (raw === "") return DEFAULT_FETCH_TIMEOUT_MS;
  const ms = parseGoDuration(raw);
  if (ms === undefined || ms <= 0) {
    throw fail(CODE_POLICY_UNAVAILABLE, "", `PODIUM_ATTESTATION_FETCH_TIMEOUT must be a duration above zero, got ${JSON.stringify(raw)}`);
  }
  return ms;
}

// DEFAULT_ROOT_MAX_AGE_MS is the default of PODIUM_SIGSTORE_ROOT_MAX_AGE,
// 2160h (90 days).
export const DEFAULT_ROOT_MAX_AGE_MS = 2160 * 3_600_000;

// readRootMaxAge reads PODIUM_SIGSTORE_ROOT_MAX_AGE: a Go duration of zero
// or more, where 0 removes the limit; empty is unset. Another value is
// config.attestation_policy_unavailable.
//
// Spec: §4.7.11 (Maximum age), §7.6.3, §13.12
export function readRootMaxAge(raw: string | undefined, where: string): number | undefined {
  const v = (raw ?? "").trim();
  if (v === "") return undefined;
  const ms = parseGoDuration(v);
  if (ms === undefined || ms < 0) {
    throw fail(CODE_POLICY_UNAVAILABLE, "", `${where} must be a duration of zero or more, got ${JSON.stringify(v)}`);
  }
  return ms;
}

// embeddedRootStaleness returns the staleness of the embedded root under a
// maximum age: its age counts from the release date, and a root of unknown
// age exceeds every limit but 0.
export function embeddedRootStaleness(maxAgeMs: number, releasedAt: string, now: () => number): () => boolean {
  const at = releasedAt ? Date.parse(releasedAt) : NaN;
  return () => maxAgeMs > 0 && (Number.isNaN(at) || now() - at > maxAgeMs);
}

// RootClock lets a test set the release date and the time.
export interface RootClock {
  releasedAt?: string;
  now?: () => number;
}

// checkModeOption validates the attestationPolicy argument at construction.
export function checkModeOption(mode: string | undefined): void {
  if (mode !== undefined && parseMode(mode) === undefined) {
    throw fail(CODE_POLICY_UNAVAILABLE, "", `attestationPolicy must be none, warn, or require, got ${JSON.stringify(mode)}`);
  }
}

interface SyncFile {
  path: string;
  class: SourceClass;
  // workspace is the workspace directory of a repository-source file.
  workspace?: string;
  // content is the file's bytes, read once; readAttestationBlock decodes
  // them, refusing bytes that are no UTF-8.
  content: Uint8Array;
}

type Fs = typeof import("node:fs/promises");
type Path = typeof import("node:path");

async function readSyncFiles(fs: Fs, path: Path, cwd: string, home: string | undefined): Promise<SyncFile[]> {
  const out: SyncFile[] = [];
  const read = async (file: string, cls: SourceClass, workspace?: string) => {
    let content: Uint8Array;
    try {
      content = await fs.readFile(file);
    } catch {
      return;
    }
    out.push({ path: file, class: cls, workspace, content });
  };
  const workspace = await discoverWorkspace(cwd);
  const user = home ? path.join(home, ".podium", "sync.yaml") : "";
  if (workspace) {
    for (const name of ["sync.local.yaml", "sync.yaml"]) {
      const file = path.join(workspace, ".podium", name);
      // A workspace that is the home directory is read once, as the user file.
      if (file !== user) await read(file, "repository", workspace);
    }
  }
  if (user) await read(user, "user");
  return out;
}

// ownWorkspaceFile reports whether a workspace sync.yaml is this user's own
// file: neither it nor its .podium directory is a symbolic link, and lstat
// gives it the user ID of the process where the platform has one.
async function ownWorkspaceFile(fs: Fs, path: Path, file: string): Promise<boolean> {
  try {
    if ((await fs.lstat(path.dirname(file))).isSymbolicLink()) return false;
    const st = await fs.lstat(file);
    if (st.isSymbolicLink()) return false;
    const uid = globalThis.process?.getuid?.();
    return uid === undefined || st.uid === uid;
  } catch {
    return true;
  }
}

async function sameDir(fs: Fs, a: string, b: string): Promise<boolean> {
  try {
    return (await fs.realpath(a)) === (await fs.realpath(b));
  } catch {
    return false;
  }
}

function modeOf(value: string, where: string): Mode {
  const m = parseMode(value.trim());
  if (m === undefined) throw fail(CODE_POLICY_UNAVAILABLE, "", `${where} is ${JSON.stringify(value)}, not none, warn, or require`);
  return m;
}

function resolveWithoutFilesystem(opts: AttestationOptions, env: Env): AttestationSettings {
  const files = [opts.attestationPolicyFile ?? []].flat().filter((f) => f.trim());
  if (files.length > 0 || (env.PODIUM_ATTESTATION_POLICY_FILE ?? "").trim()) {
    throw fail(CODE_POLICY_UNAVAILABLE, "", "a policy file is named, and the runtime has no filesystem to read it from");
  }
  const sources: Source[] = [];
  if (opts.attestationPolicy) {
    sources.push({ class: "user", name: "client arguments", defaultMode: modeOf(opts.attestationPolicy, "attestationPolicy"), files: [] });
  }
  const envMode = (env.PODIUM_ATTESTATION_POLICY ?? "").trim();
  if (envMode) sources.push({ class: "user", name: "environment", defaultMode: modeOf(envMode, "PODIUM_ATTESTATION_POLICY"), files: [] });
  return { policy: new Policy(sources), overlay: "" };
}

// resolveAttestation resolves the client's policy sources and loads every
// policy file they name. A file that cannot be loaded refuses with
// config.attestation_policy_unavailable whatever the modes, because the
// rules of a file that cannot be read are unknown. The public-good root of a
// file's rules is the file that PODIUM_ATTESTATION_TRUSTED_ROOT_FILE names,
// which the environment of the SDK process, a user source, sets for every
// rule; otherwise, for the file that ~/.podium/sync.yaml names, the
// trusted_root_file of that sync.yaml; otherwise the root of this release.
//
// Spec: §4.7.11 (Policy sources, Trusted roots of a consumer, Policy load), §7.6.3
export async function resolveAttestation(
  opts: AttestationOptions,
  env: Env,
  cwd: string,
  home: string | undefined,
  clock: RootClock = {},
): Promise<AttestationSettings> {
  let fs: Fs;
  let path: Path;
  try {
    fs = await import("node:fs/promises");
    path = await import("node:path");
  } catch {
    // A runtime without a filesystem has no sync.yaml scope and no policy
    // file, so only a default mode can apply; a named file refuses.
    return resolveWithoutFilesystem(opts, env);
  }
  const envRoot = (env.PODIUM_ATTESTATION_TRUSTED_ROOT_FILE ?? "").trim();
  const envMaxAge = readRootMaxAge(env.PODIUM_SIGSTORE_ROOT_MAX_AGE, "PODIUM_SIGSTORE_ROOT_MAX_AGE");
  let envRootLoaded: Promise<TrustedRoot> | undefined;
  // rootFor returns the public-good root of a file's rules: the file that
  // the environment names, then the user's trusted_root_file, then the
  // embedded root under the maximum age of the environment, then of the
  // user's root_max_age, then the default. A root read from a file has no
  // age (§4.7.11 Static root file).
  const rootFor = (userRootFile: string, userMaxAge?: number) => async (): Promise<TrustedRoot | PublicGoodRoot> => {
    if (envRoot) {
      envRootLoaded ??= loadTrustedRootFile(path.resolve(cwd, envRoot));
      return envRootLoaded;
    }
    if (userRootFile) return loadTrustedRootFile(userRootFile);
    const maxAge = envMaxAge ?? userMaxAge ?? DEFAULT_ROOT_MAX_AGE_MS;
    return {
      root: await embeddedPublicGoodRoot(),
      stale: embeddedRootStaleness(maxAge, clock.releasedAt ?? EMBEDDED_ROOT_DATE, clock.now ?? Date.now),
    };
  };
  const loadFile = async (file: string, userRootFile = "", userMaxAge?: number): Promise<PolicyFile> => {
    try {
      const doc = await parsePolicyDocument(await fs.readFile(file));
      return await newPolicyFile(
        file,
        doc,
        (f) => loadTrustedRootFile(path.resolve(path.dirname(file), f)),
        rootFor(userRootFile, userMaxAge),
      );
    } catch (err) {
      const detail = err instanceof Error ? err.message.replace(`${CODE_POLICY_UNAVAILABLE}: `, "") : String(err);
      throw fail(CODE_POLICY_UNAVAILABLE, "", `policy file ${file}: ${detail}`);
    }
  };
  const sources: Source[] = [];
  const argFiles = opts.attestationPolicyFile === undefined ? [] : [opts.attestationPolicyFile].flat();
  const args: Source = { class: "user", name: "client arguments", defaultMode: "", files: [] };
  if (opts.attestationPolicy) args.defaultMode = modeOf(opts.attestationPolicy, "attestationPolicy");
  for (const f of argFiles) if (f.trim()) args.files.push(await loadFile(path.resolve(cwd, f.trim())));
  sources.push(args);
  const envSource: Source = { class: "user", name: "environment", defaultMode: "", files: [] };
  const envMode = (env.PODIUM_ATTESTATION_POLICY ?? "").trim();
  if (envMode) envSource.defaultMode = modeOf(envMode, "PODIUM_ATTESTATION_POLICY");
  const envFile = (env.PODIUM_ATTESTATION_POLICY_FILE ?? "").trim();
  if (envFile) envSource.files.push(await loadFile(path.resolve(cwd, envFile)));
  sources.push(envSource);
  let overlay: AttestationSettings["overlay"] = "";
  const sourceOf = async (sync: SyncFile): Promise<{ src: Source; overlay: AttestationSettings["overlay"] }> => {
    const k = readAttestationBlock(sync.content, sync.path, sync.class === "user") ?? {};
    const dir = path.dirname(sync.path);
    const src: Source = { class: sync.class, name: sync.path, defaultMode: "", files: [] };
    if (k.policy) src.defaultMode = modeOf(k.policy, `defaults.attestation.policy in ${sync.path}`);
    let userRoot = "";
    let userMaxAge: number | undefined;
    let fileOverlay: AttestationSettings["overlay"] = "";
    if (sync.class === "user") {
      if (k.trusted_root_file) userRoot = path.resolve(dir, k.trusted_root_file);
      userMaxAge = readRootMaxAge(k.root_max_age, `defaults.attestation.root_max_age in ${sync.path}`);
      if (k.overlay === "allow" || k.overlay === "deny") fileOverlay = k.overlay;
    } else {
      for (const key of ["trusted_root_file", "root_max_age", "overlay", "layer_roots"] as const) {
        if (k[key] !== undefined) {
          emitAttestationWarning(
            `defaults.attestation.${key} in ${sync.path} takes effect from ~/.podium/sync.yaml alone and is ignored`,
            CODE_POLICY_UNAVAILABLE,
          );
        }
      }
    }
    if (k.policy_file) src.files.push(await loadFile(path.resolve(dir, k.policy_file), userRoot, userMaxAge));
    return { src, overlay: fileOverlay };
  };
  for (const sync of await readSyncFiles(fs, path, cwd, home)) {
    let src: Source;
    let syncOverlay: AttestationSettings["overlay"] = "";
    try {
      ({ src, overlay: syncOverlay } = await sourceOf(sync));
    } catch (err) {
      // A workspace file that does not load refuses the client only when it
      // is this user's own file in the working directory; another local user
      // can place a file in an ancestor directory, and a workspace file holds
      // repository-source rules alone, so such a file is ignored with a
      // warning, as the MCP server ignores it.
      if (
        sync.class === "repository" &&
        !((await sameDir(fs, sync.workspace as string, cwd)) && (await ownWorkspaceFile(fs, path, sync.path)))
      ) {
        emitAttestationWarning(
          `ignoring the workspace file ${sync.path}, which is not this user's own file in the working directory: ${(err as Error).message}`,
          CODE_POLICY_UNAVAILABLE,
        );
        continue;
      }
      throw err;
    }
    if (syncOverlay) overlay = syncOverlay;
    sources.push(src);
  }
  return { policy: new Policy(sources), overlay };
}

// checkMldsaSigners refuses a policy whose rule above none names an ML-DSA-87
// key-based signer on a runtime whose Web Crypto does not verify ML-DSA-87,
// with config.signature_provider_unavailable and a message that names the
// runtime requirement and offers no weaker mode. A rule under none checks
// nothing, so its signers need no verifier.
//
// Spec: §7.6.3, §4.7.11 (Key-based signers)
export async function checkMldsaSigners(policy: Policy, available: () => Promise<boolean> = mldsaAvailable): Promise<void> {
  const named = policy.ruleModes().find(
    ({ rule, mode }) => aboveNone(mode) && rule.requirements.some((q) => q.signers.some((s) => s.publicKey?.algorithm === "ML-DSA-87")),
  );
  if (named === undefined || (await available())) return;
  throw new AttestationFailure(
    CODE_SIGNATURE_UNAVAILABLE,
    "",
    `policy file ${named.file.path} names an ML-DSA-87 key-based signer, and this runtime's Web Crypto does not verify ML-DSA-87 signatures; ${MLDSA_REQUIREMENT}`,
  );
}
