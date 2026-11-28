// The policy sources of the TypeScript SDK (spec §4.7.11 Policy sources,
// §7.6.3): the client arguments and the environment of the process, which
// are user sources, the defaults.attestation block of ~/.podium/sync.yaml,
// a user source, and the defaults.attestation block of the workspace
// sync.yaml and sync.local.yaml, which are repository sources. Every source
// contributes, and none replaces another.

import { discoverWorkspace, scalarValue } from "../config.js";
import { CODE_CONFIG_INVALID, CODE_POLICY_UNAVAILABLE, emitAttestationWarning, fail } from "./failure.js";
import { DEFAULT_MAX_BUNDLE_BYTES } from "./check.js";
import { parseGoDuration } from "./record_lock.js";
import { newPolicyFile, parseMode, parsePolicyDocument, Policy, type Mode, type PolicyFile, type Source, type SourceClass } from "./policy.js";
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

// checkModeOption validates the attestationPolicy argument at construction.
export function checkModeOption(mode: string | undefined): void {
  if (mode !== undefined && parseMode(mode) === undefined) {
    throw fail(CODE_POLICY_UNAVAILABLE, "", `attestationPolicy must be none, warn, or require, got ${JSON.stringify(mode)}`);
  }
}

// parseAttestationBlock reads the scalar keys of the defaults.attestation
// mapping of a sync.yaml. The SDK carries no YAML parser, so it reads the one
// nested mapping it needs, as the client reads the defaults mapping.
export function parseAttestationBlock(text: string): Record<string, string> {
  const out: Record<string, string> = {};
  let inDefaults = false;
  let defaultsIndent = -1;
  let blockIndent = -1;
  let childIndent = -1;
  for (const raw of text.split(/\r?\n/)) {
    if (!raw.trim() || raw.trimStart().startsWith("#")) continue;
    const indent = raw.length - raw.trimStart().length;
    const line = raw.trim();
    if (indent === 0) {
      inDefaults = /^defaults:\s*(#.*)?$/.test(line);
      defaultsIndent = -1;
      blockIndent = -1;
      continue;
    }
    if (!inDefaults) continue;
    if (defaultsIndent < 0) defaultsIndent = indent;
    if (blockIndent >= 0 && indent > blockIndent) {
      if (childIndent < 0) childIndent = indent;
      if (indent !== childIndent) continue;
      const sep = line.indexOf(":");
      if (sep > 0) out[line.slice(0, sep).trim()] = scalarValue(line.slice(sep + 1));
      continue;
    }
    blockIndent = -1;
    childIndent = -1;
    if (indent === defaultsIndent && /^attestation:\s*(#.*)?$/.test(line)) blockIndent = indent;
  }
  return out;
}

interface SyncFile {
  path: string;
  class: SourceClass;
  keys: Record<string, string>;
}

type Fs = typeof import("node:fs/promises");
type Path = typeof import("node:path");

async function readSyncFiles(fs: Fs, path: Path, cwd: string, home: string | undefined): Promise<SyncFile[]> {
  const out: SyncFile[] = [];
  const read = async (file: string, cls: SourceClass) => {
    let text: string;
    try {
      text = await fs.readFile(file, "utf-8");
    } catch {
      return;
    }
    out.push({ path: file, class: cls, keys: parseAttestationBlock(text) });
  };
  const workspace = await discoverWorkspace(cwd);
  const user = home ? path.join(home, ".podium", "sync.yaml") : "";
  if (workspace) {
    for (const name of ["sync.local.yaml", "sync.yaml"]) {
      const file = path.join(workspace, ".podium", name);
      // A workspace that is the home directory is read once, as the user file.
      if (file !== user) await read(file, "repository");
    }
  }
  if (user) await read(user, "user");
  return out;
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
  let envRootLoaded: Promise<TrustedRoot> | undefined;
  const rootFor = (userRootFile: string) => (): Promise<TrustedRoot> => {
    if (envRoot) {
      envRootLoaded ??= loadTrustedRootFile(path.resolve(cwd, envRoot));
      return envRootLoaded;
    }
    return userRootFile ? loadTrustedRootFile(userRootFile) : embeddedPublicGoodRoot();
  };
  const loadFile = async (file: string, userRootFile = ""): Promise<PolicyFile> => {
    try {
      const doc = await parsePolicyDocument(await fs.readFile(file));
      return await newPolicyFile(file, doc, (f) => loadTrustedRootFile(path.resolve(path.dirname(file), f)), rootFor(userRootFile));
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
  for (const sync of await readSyncFiles(fs, path, cwd, home)) {
    const dir = path.dirname(sync.path);
    const k = sync.keys;
    const src: Source = { class: sync.class, name: sync.path, defaultMode: "", files: [] };
    if (k.policy) src.defaultMode = modeOf(k.policy, `defaults.attestation.policy in ${sync.path}`);
    let userRoot = "";
    if (sync.class === "user") {
      if (k.trusted_root_file) userRoot = path.resolve(dir, k.trusted_root_file);
      if (k.overlay) {
        if (k.overlay !== "allow" && k.overlay !== "deny") {
          throw fail(CODE_POLICY_UNAVAILABLE, "", `defaults.attestation.overlay in ${sync.path} is ${JSON.stringify(k.overlay)}, not allow or deny`);
        }
        overlay = k.overlay;
      }
    } else {
      for (const key of ["trusted_root_file", "root_max_age", "overlay", "layer_roots"]) {
        if (k[key] !== undefined) {
          emitAttestationWarning(
            `defaults.attestation.${key} in ${sync.path} takes effect from ~/.podium/sync.yaml alone and is ignored`,
            CODE_POLICY_UNAVAILABLE,
          );
        }
      }
    }
    if (k.policy_file) src.files.push(await loadFile(path.resolve(dir, k.policy_file), userRoot));
    sources.push(src);
  }
  return { policy: new Policy(sources), overlay };
}
