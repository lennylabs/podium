// Output ownership of spec §6.6 for the SDK materialize calls: the output
// units of a record, the output record .podium/outputs.json, the comparison
// of the units of one record with the record by the modes of the rules of the
// two IDs, and the removal of recorded output under the conditions of the
// §7.5.3 stale-file cleanup. Mirrors pkg/materialize/outputs.go,
// pkg/materialize/ownership.go, pkg/materialize/recorded_path.go, and the
// single-record write of cmd/podium-mcp/ownership.go.

import { namesDotGit, namesDotPodium } from "../reserved_names.js";
import { C, CODE_OUTPUT_CONFLICT, fail, type AttestationFailure } from "./failure.js";
import { foldPath } from "./fold.js";
import { isObject, JsonNumber, parseJsonBytes, type JsonValue } from "./json.js";
import type { Mode } from "./policy.js";
import { checkRequestedID, isControl, nonPortableSegment } from "./request.js";

type Fs = typeof import("node:fs/promises");
type Path = typeof import("node:path");

export const OUTPUT_RECORD_PATH = ".podium/outputs.json";
const RECORD_VERSION = 1;

export type UnitKind = "file" | "entry" | "directory";

// Unit is one output unit of an ID at a destination. path is relative to the
// destination root and slash-separated; entry is the name of a named entry,
// its key levels joined by ".".
export interface Unit {
  kind: UnitKind;
  path: string;
  entry?: string;
  id: string;
  reserved: boolean;
}

export interface OutputRecord {
  units: Unit[];
}

// unitKey returns the unit in folded form without its ID, so two units that
// a file system resolves to one place have one key.
export function unitKey(u: Unit): string {
  let k = `${u.kind}\0${foldPath(u.path)}`;
  if (u.kind === "entry") k += `\0${foldPath((u.entry ?? "").split(".").join("/"))}`;
  return k;
}

function describe(u: Unit): string {
  if (u.kind === "entry") return `${u.entry} in ${u.path}`;
  return u.kind === "directory" ? `${u.path}/` : u.path;
}

// checkRecordedPath applies the §7.5.3 rule for recorded paths: a non-empty
// relative path separated by / with no empty, ".", or ".." segment, no
// segment that names .git, no backslash, no control character, no volume
// name, and no sync state under .podium/.
//
// Spec: §7.5.3
export function checkRecordedPath(p: string): string | undefined {
  if (p === "") return "empty path";
  if (p.startsWith("/")) return "absolute path";
  if (p.includes("\\")) return "backslash";
  if (Array.from(p, (c) => c.codePointAt(0) as number).some(isControl)) return "control character";
  if (/^[A-Za-z]:/.test(p) && globalThis.process?.platform === "win32") return "volume name";
  const segs = p.split("/");
  for (const s of segs) {
    if (s === "" || s === "." || s === "..") return 'empty, ".", or ".." segment';
    if (namesDotGit(s)) return `.git segment ${JSON.stringify(s)}`;
  }
  if (namesDotPodium(segs[0]) && (segs.length < 3 || segs[1] !== "resources")) return "sync state under .podium/";
  return undefined;
}

// checkReservedUnit applies the reserved-path rule to a unit: the §7.5.3
// rule, no .git segment in folded form, no unit under .podium/ in folded form
// outside .podium/resources/<id>/, and no unit that uses .podium as a file
// name.
//
// Spec: §6.6 (Output ownership, Reserved paths)
export function checkReservedUnit(u: Unit): string | undefined {
  const rule = checkRecordedPath(u.path);
  if (rule) return rule;
  const folded = foldPath(u.path).split("/");
  if (folded.includes(".git")) return `.git segment in ${JSON.stringify(u.path)}`;
  // The exemption of the per-artifact tree reads the unit's ID, which a
  // record can carry, so it applies only to a well-formed ID: an ID such as
  // ".." would otherwise widen it to the whole of .podium/.
  let idWellFormed = true;
  try {
    checkRequestedID(u.id);
  } catch {
    idWellFormed = false;
  }
  const tree = idWellFormed ? foldPath(`.podium/resources/${u.id}`) + "/" : "\0";
  if (folded[0] === ".podium" && !(folded.join("/") + "/").startsWith(tree)) {
    return `${JSON.stringify(u.path)} lies under .podium/ outside .podium/resources/${u.id}/`;
  }
  if (u.kind !== "directory" && folded[folded.length - 1] === ".podium") return `${JSON.stringify(u.path)} uses .podium as a file name`;
  return undefined;
}

function validUnit(u: Unit): boolean {
  if (u.kind !== "file" && u.kind !== "entry" && u.kind !== "directory") return false;
  if (u.id === "") return false;
  if ((u.kind === "entry") !== (u.entry !== undefined && u.entry !== "")) return false;
  if (nonPortableSegment(u.path) !== undefined) return false;
  return checkReservedUnit(u) === undefined;
}

export class RecordUnreadable extends Error {}

function unitOf(v: JsonValue): Unit | undefined {
  if (!isObject(v)) return undefined;
  for (const k of v.keys()) if (!["kind", "path", "entry", "id", "reserved"].includes(k)) return undefined;
  const kind = v.get("kind");
  const path = v.get("path");
  const id = v.get("id");
  const entry = v.get("entry");
  const reserved = v.get("reserved");
  if (typeof kind !== "string" || typeof path !== "string" || typeof id !== "string") return undefined;
  if (entry !== undefined && entry !== null && typeof entry !== "string") return undefined;
  if (reserved !== undefined && reserved !== null && typeof reserved !== "boolean") return undefined;
  return { kind: kind as UnitKind, path, id, entry: typeof entry === "string" && entry !== "" ? entry : undefined, reserved: reserved === true };
}

// statePath resolves a file of the destination's .podium directory and
// refuses a .podium that is a symbolic link or not a directory, because a
// repository can commit .podium as a link.
async function statePath(fs: Fs, path: Path, destination: string, rel: string): Promise<string | undefined> {
  try {
    const st = await fs.lstat(path.join(destination, ".podium"));
    if (!st.isDirectory()) throw new RecordUnreadable("the destination's .podium is a symbolic link or not a directory");
  } catch (err) {
    if ((err as NodeJS.ErrnoException).code === "ENOENT") return undefined;
    throw err;
  }
  return path.join(destination, ...rel.split("/"));
}

// readOutputRecord reads the output record of destination: undefined when
// the destination holds none. A record that does not parse, or whose version
// is not 1, throws RecordUnreadable. A unit that breaks the rule for recorded
// paths, holds a segment that is not a portable name, or lies at a reserved
// path is left out and returned in invalid.
//
// Spec: §6.6.2 (Output record, Valid units)
export async function readOutputRecord(destination: string): Promise<{ record?: OutputRecord; invalid: Unit[] }> {
  const fs = await import("node:fs/promises");
  const path = await import("node:path");
  const file = await statePath(fs, path, destination, OUTPUT_RECORD_PATH).catch((err) => {
    throw err instanceof RecordUnreadable ? err : new RecordUnreadable((err as Error).message);
  });
  if (!file) return { invalid: [] };
  let raw: Uint8Array;
  try {
    const st = await fs.lstat(file);
    if (!st.isFile()) throw new RecordUnreadable(`${OUTPUT_RECORD_PATH} is not a regular file`);
    raw = await fs.readFile(file);
  } catch (err) {
    if ((err as NodeJS.ErrnoException).code === "ENOENT") return { invalid: [] };
    throw err instanceof RecordUnreadable ? err : new RecordUnreadable((err as Error).message);
  }
  let top: JsonValue;
  try {
    const parsed = parseJsonBytes(raw);
    if (parsed.duplicate) throw new Error("a member occurs twice");
    top = parsed.value;
  } catch (err) {
    throw new RecordUnreadable(`${OUTPUT_RECORD_PATH}: ${(err as Error).message}`);
  }
  if (!isObject(top) || [...top.keys()].some((k) => k !== "version" && k !== "units")) {
    throw new RecordUnreadable(`${OUTPUT_RECORD_PATH} is not an output record`);
  }
  const version = top.get("version");
  if (!(version instanceof JsonNumber) || Number(version.raw) !== RECORD_VERSION) {
    throw new RecordUnreadable(`${OUTPUT_RECORD_PATH}: the version is not ${RECORD_VERSION}`);
  }
  const rawUnits = top.get("units") ?? [];
  if (!Array.isArray(rawUnits)) throw new RecordUnreadable(`${OUTPUT_RECORD_PATH}: units is not an array`);
  const record: OutputRecord = { units: [] };
  const invalid: Unit[] = [];
  for (const v of rawUnits) {
    const u = unitOf(v);
    if (!u) throw new RecordUnreadable(`${OUTPUT_RECORD_PATH}: a unit does not parse`);
    if (validUnit(u)) record.units.push(u);
    else invalid.push(u);
  }
  return { record, invalid };
}

// writeOutputRecord replaces the output record through a temporary file and
// a rename, in a stable order.
//
// Spec: §6.6.2 (Output record)
export async function writeOutputRecord(destination: string, record: OutputRecord): Promise<void> {
  const fs = await import("node:fs/promises");
  const path = await import("node:path");
  const units = [...record.units].sort((a, b) => {
    const ka = `${a.id}\0${unitKey(a)}`;
    const kb = `${b.id}\0${unitKey(b)}`;
    return ka < kb ? -1 : ka > kb ? 1 : 0;
  });
  const doc = {
    version: RECORD_VERSION,
    units: units.map((u) => ({ kind: u.kind, path: u.path, ...(u.entry ? { entry: u.entry } : {}), id: u.id, reserved: u.reserved })),
  };
  const file = path.join(destination, ...OUTPUT_RECORD_PATH.split("/"));
  const tmp = `${file}.tmp`;
  await fs.mkdir(path.dirname(file), { recursive: true });
  await fs.rm(tmp, { force: true });
  try {
    await fs.writeFile(tmp, JSON.stringify(doc, null, 2) + "\n", { flag: "wx" });
    await fs.rename(tmp, file);
  } catch (err) {
    await fs.rm(tmp, { force: true });
    throw err;
  }
}

// applyWrite records the units of a written ID, which replace its earlier
// units, and drops the units of the displaced IDs. A unit of another ID that
// a written unit equals in folded form passes to the written ID.
//
// Spec: §6.6.2 (Reservation, Release)
export function applyWrite(record: OutputRecord, id: string, units: Unit[], dropped: string[]): void {
  const taken = new Set(units.map(unitKey));
  const drop = new Set([...dropped, id]);
  record.units = [
    ...record.units.filter((u) => !drop.has(u.id) && !taken.has(unitKey(u))),
    ...units.map((u) => ({ ...u, id, reserved: false })),
  ];
}

// ---------------------------------------------------------------------------
// The comparison.
// ---------------------------------------------------------------------------

// Party is the one record of a materialize call: its ID, the mode and the
// rule key of the ID under the client's policy, and its units.
export interface Party {
  id: string;
  mode: Mode;
  rule: string;
  units: Unit[];
}

export interface Conflict {
  id: string;
  other: string;
  constraint: string;
  unit: Unit;
}

export function conflictFailure(c: Conflict): AttestationFailure {
  const unit = JSON.stringify(describe(c.unit));
  // A client with no policy refuses an ID whose output the record lists under
  // that same ID (§6.6.2), so that conflict names the ID once.
  if (c.id === c.other) {
    return fail(CODE_OUTPUT_CONFLICT, c.constraint, `${c.id} would write ${unit} over output that the output record lists under the same ID`);
  }
  return fail(CODE_OUTPUT_CONFLICT, c.constraint, `${c.id} and ${c.other} contest ${unit}`);
}

export interface Outcome {
  skipped?: Conflict;
  displaced: Map<string, Conflict>;
  warnings: Conflict[];
}

interface Side {
  id: string;
  unit: Unit;
  held: boolean;
}

function constraintOf(k: UnitKind): string {
  return k === "entry" ? C.entry : k === "directory" ? C.directory : C.file;
}

// contests returns every pair of sides of distinct IDs that contest a unit:
// one file path, one named entry, one owned directory, a file inside a
// directory the other owns, or a file at a path the other uses as a
// directory. A file belongs to the innermost owned directory that holds it.
function contests(sides: Side[]): Array<{ a: Side; b: Side; constraint: string }> {
  const out: Array<{ a: Side; b: Side; constraint: string }> = [];
  const seen = new Set<string>();
  const add = (a: Side, b: Side, constraint: string) => {
    if (a.id === b.id) return;
    if (a.id > b.id) [a, b] = [b, a];
    const k = `${a.id}\0${b.id}\0${unitKey(a.unit)}\0${unitKey(b.unit)}`;
    if (seen.has(k)) return;
    seen.add(k);
    out.push({ a, b, constraint });
  };
  const byKey = new Map<string, Side[]>();
  const dirs = new Map<string, Side[]>();
  const prefixes = new Map<string, Side[]>();
  const push = (m: Map<string, Side[]>, k: string, s: Side) => m.set(k, [...(m.get(k) ?? []), s]);
  for (const s of sides) {
    push(byKey, unitKey(s.unit), s);
    const folded = foldPath(s.unit.path);
    if (s.unit.kind === "directory") push(dirs, folded, s);
    const segs = folded.split("/");
    for (let i = 1; i < segs.length; i++) push(prefixes, segs.slice(0, i).join("/"), s);
    if (s.unit.kind === "directory") push(prefixes, folded, s);
  }
  for (const k of [...byKey.keys()].sort()) {
    const g = byKey.get(k) as Side[];
    for (let i = 0; i < g.length; i++) for (let j = i + 1; j < g.length; j++) add(g[i], g[j], constraintOf(g[i].unit.kind));
  }
  for (const s of sides) {
    if (s.unit.kind !== "file") continue;
    const folded = foldPath(s.unit.path);
    const segs = folded.split("/");
    for (let i = segs.length - 1; i >= 1; i--) {
      const owners = dirs.get(segs.slice(0, i).join("/"));
      if (!owners) continue;
      if (!owners.some((o) => o.id === s.id)) for (const o of owners) add(s, o, C.directory);
      break;
    }
    for (const o of prefixes.get(folded) ?? []) add(s, o, C.directory);
  }
  return out;
}

// compare decides the contests of one record against the output record by
// the modes of the rules of the two IDs and by which of them holds the unit.
// Two IDs that resolve to one rule contest nothing. Under require against a
// less strict mode the require ID keeps or takes the unit and the other is
// skipped or displaced; between two require rules the holder keeps it and
// the other is skipped, and both are skipped where neither holds it; where
// the stricter mode is warn the contest is a warning.
//
// Spec: §6.6 (Output ownership, Contested units)
export function compare(party: Party, record: Unit[], resolve: (id: string) => { mode: Mode; rule: string }): Outcome {
  const out: Outcome = { displaced: new Map(), warnings: [] };
  const sides: Side[] = party.units.map((u) => ({ id: party.id, unit: { ...u, id: party.id }, held: false }));
  const holders = new Map<string, Set<string>>();
  for (const u of record) {
    if (!holders.has(u.id)) holders.set(u.id, new Set());
    holders.get(u.id)?.add(unitKey(u));
    sides.push({ id: u.id, unit: u, held: true });
  }
  const modeOf = (id: string) => (id === party.id ? { mode: party.mode, rule: party.rule } : resolve(id));
  const holds = (s: Side) => s.held || (holders.get(s.id)?.has(unitKey(s.unit)) ?? false);
  const skip = (c: Conflict) => {
    if (c.id === party.id && !out.skipped) out.skipped = c;
  };
  for (const { a, b, constraint } of contests(sides)) {
    if (a.id !== party.id && b.id !== party.id) continue;
    const ma = modeOf(a.id);
    const mb = modeOf(b.id);
    if (ma.rule === mb.rule) continue;
    const conflict = (x: Side, y: Side): Conflict => ({ id: x.id, other: y.id, constraint, unit: x.unit });
    const take = (x: Side, y: Side) => {
      skip(conflict(y, x));
      if (holds(y) && !out.displaced.has(y.id) && y.id !== party.id) out.displaced.set(y.id, conflict(y, x));
    };
    if (ma.mode === "require" && mb.mode !== "require") take(a, b);
    else if (mb.mode === "require" && ma.mode !== "require") take(b, a);
    else if (ma.mode === "require") {
      if (holds(a) && !holds(b)) skip(conflict(b, a));
      else if (holds(b) && !holds(a)) skip(conflict(a, b));
      else {
        skip(conflict(a, b));
        skip(conflict(b, a));
      }
    } else if (ma.mode === "warn" || mb.mode === "warn") {
      out.warnings.push(conflict(a, b));
    }
  }
  return out;
}

// touchesRecord applies the check of a client with no policy: the first unit
// that would write a file, add a named entry, or write inside a directory
// that the record lists, under any ID, the ID of the record included.
//
// Spec: §6.6.2 (A consumer with no policy)
export function touchesRecord(id: string, units: Unit[], record: Unit[]): Conflict | undefined {
  const keys = new Map(record.map((r) => [unitKey(r), r]));
  const dirs = new Map(record.filter((r) => r.kind === "directory").map((r) => [foldPath(r.path), r]));
  for (const u of units) {
    const r = keys.get(unitKey(u));
    if (r) return { id, other: r.id, constraint: constraintOf(u.kind), unit: u };
    if (u.kind === "entry") continue;
    const segs = foldPath(u.path).split("/");
    for (let i = segs.length - 1; i >= 1; i--) {
      const d = dirs.get(segs.slice(0, i).join("/"));
      if (d) return { id, other: d.id, constraint: C.directory, unit: u };
    }
  }
  return undefined;
}

// ---------------------------------------------------------------------------
// Removal.
// ---------------------------------------------------------------------------

async function realInside(fs: Fs, path: Path, root: string, p: string): Promise<boolean> {
  try {
    const real = await fs.realpath(p);
    return real === root || real.startsWith(root + path.sep);
  } catch {
    return false;
  }
}

// removeRecorded deletes the regular file at rel below destination under the
// conditions of the stale-file cleanup: each directory on the way is a
// directory, or a link that resolves inside the destination, no directory on
// the way that names .podium is a link, and the path itself is a regular file
// and no link. It then prunes the directories that held it while they are
// empty. An absent path prunes and succeeds; a path that fails the
// conditions is left in place and throws. Each component is checked and the
// file is then removed, so a concurrent writer of the destination can replace
// a component in between.
//
// Spec: §6.6.2 (Recorded paths and removal), §7.5.3
export async function removeRecorded(destination: string, rel: string): Promise<void> {
  const fs = await import("node:fs/promises");
  const path = await import("node:path");
  const why = checkRecordedPath(rel);
  if (why) throw new Error(`${rel}: ${why}`);
  const root = await fs.realpath(path.resolve(destination));
  const segs = rel.split("/");
  let cur = root;
  for (let i = 0; i < segs.length; i++) {
    cur = path.join(cur, segs[i]);
    let st;
    try {
      st = await fs.lstat(cur);
    } catch (err) {
      if ((err as NodeJS.ErrnoException).code === "ENOENT") break;
      throw err;
    }
    const last = i === segs.length - 1;
    if (st.isSymbolicLink()) {
      if (last || namesDotPodium(segs[i]) || !(await realInside(fs, path, root, cur))) {
        throw new Error(`${rel}: ${segs.slice(0, i + 1).join("/")} is a symbolic link`);
      }
      continue;
    }
    if (!last && !st.isDirectory()) throw new Error(`${rel}: ${segs.slice(0, i + 1).join("/")} is not a directory`);
    if (last && !st.isFile()) throw new Error(`${rel} is not a regular file`);
    if (last) await fs.unlink(cur);
  }
  for (let n = segs.length - 1; n >= 1; n--) {
    const dir = path.join(root, ...segs.slice(0, n));
    try {
      const st = await fs.lstat(dir);
      if (!st.isDirectory()) return;
      await fs.rmdir(dir);
    } catch {
      return;
    }
  }
}

// removeUnits deletes the output that the units of one ID name: each file
// unit through removeRecorded, and each directory unit by pruning it while it
// is empty. No directory is removed recursively. A named entry lives in a
// shared file that only podium sync and the MCP server write and rewrite, so
// the SDK leaves it and reports it. check runs before each removal. The
// returned messages name the units whose output stays in place.
//
// Spec: §6.6.2 (Recorded paths and removal)
export async function removeUnits(destination: string, units: Unit[], check: () => Promise<void>): Promise<string[]> {
  const rank: Record<UnitKind, number> = { file: 0, entry: 1, directory: 2 };
  const order = [...units].sort((a, b) => rank[a.kind] - rank[b.kind] || b.path.split("/").length - a.path.split("/").length);
  const failed: string[] = [];
  for (const u of order) {
    await check();
    try {
      if (u.kind === "file") await removeRecorded(destination, u.path);
      else if (u.kind === "directory") await removeRecorded(destination, `${u.path}/.podium-prune`);
      else failed.push(`${describe(u)}: the SDK does not rewrite a shared file`);
    } catch (err) {
      failed.push(`${describe(u)}: ${(err as Error).message}`);
    }
  }
  return failed;
}
