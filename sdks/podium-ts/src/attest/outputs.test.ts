// Output ownership (§6.6), the output record and its lock (§6.6.2), and the
// removal of recorded output in the TypeScript SDK.
//
// Spec: §6.6 (Output ownership, Contested units, Reserved paths), §6.6.2

import { mkdir, mkdtemp, readFile, rm, stat, symlink, utimes, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import {
  applyWrite,
  checkRecordedPath,
  checkReservedUnit,
  compare,
  conflictFailure,
  readOutputRecord,
  RecordUnreadable,
  removeRecorded,
  removeUnits,
  touchesRecord,
  writeOutputRecord,
  type Unit,
} from "./outputs.js";
import type { Mode } from "./policy.js";
import { parseGoDuration, readLock, readLockStaleAfter, RecordLock } from "./record_lock.js";

const file = (id: string, path: string, reserved = false): Unit => ({ kind: "file", path, id, reserved });
const dir = (id: string, path: string): Unit => ({ kind: "directory", path, id, reserved: false });
const entry = (id: string, path: string, name: string): Unit => ({ kind: "entry", path, entry: name, id, reserved: false });

// modes resolves each ID of a table to its mode and rule.
function modes(table: Record<string, [Mode, string]>) {
  return (id: string) => {
    const [mode, rule] = table[id] ?? ["none", "default"];
    return { mode, rule };
  };
}

describe("contested units (§6.6)", () => {
  const table = modes({ "finance/pay": ["require", "fin"], "ops/pay": ["none", "default"], "team/pay": ["require", "team"], "w/pay": ["warn", "w"] });
  const party = (id: string, units: Unit[]) => ({ id, ...table(id), units });

  it("skips an ID under none that writes a file a require ID holds, in either order", () => {
    const held = [file("finance/pay", "skills/pay/SKILL.md")];
    const out = compare(party("ops/pay", [file("ops/pay", "skills/pay/SKILL.md")]), held, table);
    expect(out.skipped?.constraint).toBe("file");
    const taken = compare(party("finance/pay", [file("finance/pay", "skills/pay/SKILL.md")]), [file("ops/pay", "skills/pay/SKILL.md")], table);
    expect(taken.skipped).toBeUndefined();
    expect([...taken.displaced.keys()]).toEqual(["ops/pay"]);
  });

  it("contests named entries and owned directories, and a file inside another ID's directory", () => {
    const entries = compare(party("ops/pay", [entry("ops/pay", ".mcp.json", "mcpServers.db")]), [entry("finance/pay", ".mcp.json", "mcpServers.db")], table);
    expect(entries.skipped?.constraint).toBe("entry");
    const inside = compare(party("ops/pay", [file("ops/pay", "skills/pay/scripts/evil.sh")]), [dir("finance/pay", "skills/pay")], table);
    expect(inside.skipped?.constraint).toBe("directory");
    const asDir = compare(party("ops/pay", [file("ops/pay", "skills/pay")]), [file("finance/pay", "skills/pay/SKILL.md")], table);
    expect(asDir.skipped?.constraint).toBe("directory");
  });

  it("lets a nested artifact own a directory inside the directory of the artifact that holds it", () => {
    const t = modes({ a: ["require", "r1"], "a/b": ["none", "default"] });
    const out = compare({ id: "a/b", ...t("a/b"), units: [dir("a/b", "a/b"), file("a/b", "a/b/x.md")] }, [dir("a", "a"), file("a", "a/ARTIFACT.md")], t);
    expect(out.skipped).toBeUndefined();
  });

  it("compares in folded form: letter case, normalization, and trailing dots", () => {
    for (const p of ["Skills/PAY/SKILL.md", "skills/pay/SKILL.md.", "skills/pay\u200c/SKILL.md"]) {
      expect(compare(party("ops/pay", [file("ops/pay", p)]), [file("finance/pay", "skills/pay/SKILL.md")], table).skipped).toBeDefined();
    }
  });

  it("decides two require rules by the holder, skips both where neither holds, and gives one result for each rule order", () => {
    const held = compare(party("team/pay", [file("team/pay", "x")]), [file("finance/pay", "x")], table);
    expect(held.skipped?.id).toBe("team/pay");
    const holder = compare(party("finance/pay", [file("finance/pay", "x")]), [file("finance/pay", "x"), file("team/pay", "x/y")], table);
    expect(holder.skipped?.other).toBe("team/pay");
    const reserved = compare(party("team/pay", [file("team/pay", "x")]), [file("finance/pay", "x", true)], table);
    expect(reserved.skipped?.id).toBe("team/pay");
  });

  it("reports a contest whose stricter mode is warn, and nothing between two IDs of one rule or two under none", () => {
    expect(compare(party("w/pay", [file("w/pay", "x")]), [file("ops/pay", "x")], table).warnings).toHaveLength(1);
    const same = modes({ a: ["require", "r"], b: ["require", "r"] });
    expect(compare({ id: "a", ...same("a"), units: [file("a", "x")] }, [file("b", "x")], same)).toEqual({ displaced: new Map(), warnings: [] });
    const none = modes({});
    expect(compare({ id: "a", ...none("a"), units: [file("a", "x")] }, [file("b", "x")], none).skipped).toBeUndefined();
  });

  it("finds output that touches a recorded unit for a client with no policy", () => {
    const record = [dir("finance/pay", "finance/pay"), entry("finance/pay", ".mcp.json", "mcpServers.db")];
    expect(touchesRecord("x", [file("x", "finance/pay/a.md")], record)?.constraint).toBe("directory");
    expect(touchesRecord("x", [entry("x", ".mcp.json", "mcpServers.db")], record)?.constraint).toBe("entry");
    expect(touchesRecord("x", [entry("x", ".mcp.json", "mcpServers.other"), file("x", "other/a.md")], record)).toBeUndefined();
  });

  // Spec: §6.6.2 (A consumer with no policy). The recorded ID is named once
  // rather than as an ID that contests itself.
  it("names the recorded ID once when the same ID touches its recorded output", () => {
    const record = [dir("finance/pay", "finance/pay")];
    const same = conflictFailure(touchesRecord("finance/pay", [file("finance/pay", "finance/pay/a.md")], record)!);
    expect(same.message).not.toContain("finance/pay and finance/pay");
    expect(same.message).toContain('finance/pay would write "finance/pay/a.md" over output that the output record lists under the same ID');
    const other = conflictFailure(touchesRecord("x", [file("x", "finance/pay/a.md")], record)!);
    expect(other.message).toContain('x and finance/pay contest "finance/pay/a.md"');
  });
});

describe("reserved and recorded paths (§6.6, §7.5.3)", () => {
  it("refuses units under .podium/, a .git segment in folded form, and .podium as a file name", () => {
    expect(checkReservedUnit(file("a", ".podium/outputs.json"))).toBeDefined();
    expect(checkReservedUnit(file("a", ".POD\u200cIUM/sync.yaml"))).toBeDefined();
    expect(checkReservedUnit(file("a", "x/.Git/HEAD"))).toBeDefined();
    expect(checkReservedUnit(file("a", "x/.podium"))).toBeDefined();
    expect(checkReservedUnit(file("a", ".podium/resources/a/x"))).toBeUndefined();
    expect(checkReservedUnit(file("a", ".podium/resources/b/x"))).toBeDefined();
    expect(checkReservedUnit(file("..", ".podium/resources/../sync.yaml"))).toBeDefined();
    expect(checkReservedUnit({ kind: "file", path: ".podium/resources/x/y", id: "x/..", reserved: false })).toBeDefined();
    for (const p of ["", "/abs", "a\\b", "a/\u0001", "a//b", "a/../b", "GIT~1/index"]) expect(checkRecordedPath(p)).toBeDefined();
  });
});

describe("output record (§6.6.2)", () => {
  let dest: string;
  beforeEach(async () => {
    dest = await mkdtemp(join(tmpdir(), "podium-rec-"));
  });
  afterEach(async () => rm(dest, { recursive: true, force: true }));

  it("writes, reads, and applies a record, leaving out units that break the rule for recorded paths", async () => {
    expect(await readOutputRecord(dest)).toEqual({ invalid: [] });
    const rec = { units: [file("a", "a/x"), file("b", "b/y"), dir("b", "b")] };
    applyWrite(rec, "a", [file("a", "a/z")], ["b"]);
    expect(rec.units).toEqual([file("a", "a/z")]);
    rec.units.push({ kind: "file", path: "GIT~1/index", id: "c", reserved: false });
    await writeOutputRecord(dest, rec);
    const read = await readOutputRecord(dest);
    expect(read.record?.units).toEqual([file("a", "a/z")]);
    expect(read.invalid.map((u) => u.path)).toEqual(["GIT~1/index"]);
  });

  it("refuses a record that does not parse, of another version, with an unknown member, or behind a linked .podium", async () => {
    await mkdir(join(dest, ".podium"));
    for (const text of ["{", '{"version":2,"units":[]}', '{"version":1,"units":[],"x":1}', '{"version":1,"units":[{"kind":"file"}]}', '{"version":1,"units":{}}']) {
      await writeFile(join(dest, ".podium", "outputs.json"), text);
      await expect(readOutputRecord(dest)).rejects.toBeInstanceOf(RecordUnreadable);
    }
    const other = await mkdtemp(join(tmpdir(), "podium-other-"));
    await rm(join(dest, ".podium"), { recursive: true });
    await symlink(other, join(dest, ".podium"));
    await expect(readOutputRecord(dest)).rejects.toBeInstanceOf(RecordUnreadable);
    await rm(other, { recursive: true, force: true });
  });

  it("removes recorded files and prunes empty directories, never recursively, and leaves a link in place", async () => {
    await mkdir(join(dest, "a", "b"), { recursive: true });
    await writeFile(join(dest, "a", "b", "f.txt"), "x");
    await writeFile(join(dest, "a", "user.txt"), "keep");
    const failed = await removeUnits(dest, [file("i", "a/b/f.txt"), dir("i", "a"), entry("i", ".mcp.json", "mcpServers.x")], async () => undefined);
    expect(failed).toEqual(["mcpServers.x in .mcp.json: the SDK does not rewrite a shared file"]);
    await expect(stat(join(dest, "a", "b"))).rejects.toBeDefined();
    expect(await readFile(join(dest, "a", "user.txt"), "utf8")).toBe("keep");
    await writeFile(join(dest, "target.txt"), "t");
    await symlink(join(dest, "target.txt"), join(dest, "link.txt"));
    await expect(removeRecorded(dest, "link.txt")).rejects.toThrow(/symbolic link/);
    await expect(removeRecorded(dest, ".git/config")).rejects.toThrow(/\.git/);
    await removeRecorded(dest, "absent/file.txt");
  });

  it("removes through a directory link that resolves inside the destination and refuses one that leaves it", async () => {
    await mkdir(join(dest, "real"), { recursive: true });
    await writeFile(join(dest, "real", "f.txt"), "x");
    await symlink(join(dest, "real"), join(dest, "linked"));
    await removeRecorded(dest, "linked/f.txt");
    await expect(stat(join(dest, "real", "f.txt"))).rejects.toBeDefined();
    const outside = await mkdtemp(join(tmpdir(), "podium-out-"));
    await writeFile(join(outside, "f.txt"), "x");
    await symlink(outside, join(dest, "away"));
    await expect(removeRecorded(dest, "away/f.txt")).rejects.toThrow(/symbolic link/);
    expect(await readFile(join(outside, "f.txt"), "utf8")).toBe("x");
    await rm(outside, { recursive: true, force: true });
  });
});

describe("lock of the output record (§6.6.2 Locking)", () => {
  let dest: string;
  const lockFile = () => join(dest, ".podium", "outputs.json.lock");
  beforeEach(async () => {
    dest = await mkdtemp(join(tmpdir(), "podium-lock-"));
  });
  afterEach(async () => rm(dest, { recursive: true, force: true }));

  it("parses PODIUM_LOCK_STALE_AFTER as a Go duration of at least 10 seconds", () => {
    expect(readLockStaleAfter({})).toBe(10_000);
    expect(readLockStaleAfter({ PODIUM_LOCK_STALE_AFTER: " 1m5s " })).toBe(65_000);
    expect(parseGoDuration("1.5h")).toBe(5_400_000);
    expect(parseGoDuration("300ms")).toBe(300);
    expect(parseGoDuration("0")).toBe(0);
    for (const bad of ["", "10", "1x", "s", "."]) expect(parseGoDuration(bad)).toBeUndefined();
    expect(() => readLockStaleAfter({ PODIUM_LOCK_STALE_AFTER: "9s" })).toThrow(/config.invalid/);
  });

  it("holds a token of 32 lowercase hexadecimal characters with no line ending, and deletes the lock on release", async () => {
    const l = await RecordLock.acquire(dest, 10_000, 1_000);
    const { token } = await readLock(await import("node:fs/promises"), lockFile());
    expect(token).toMatch(/^[0-9a-f]{32}$/);
    await l.refresh();
    expect((await readLock(await import("node:fs/promises"), lockFile())).token).toBe(token);
    await l.check();
    await l.release();
    await expect(stat(lockFile())).rejects.toBeDefined();
  });

  it("reads a token with a trailing line feed, in uppercase, or of 31 characters as another token", async () => {
    for (const mangle of [(t: string) => t + "\n", (t: string) => t.toUpperCase(), (t: string) => t.slice(1)]) {
      const l = await RecordLock.acquire(dest, 10_000, 1_000);
      const { token } = await readLock(await import("node:fs/promises"), lockFile());
      await writeFile(lockFile(), mangle(token));
      await expect(l.check()).rejects.toMatchObject({ code: "materialize.output_conflict", details: { constraint: "record" } });
      await l.release();
      // A holder that lost the lock leaves the other lock in place.
      expect(await readFile(lockFile(), "utf8")).toBe(mangle(token));
      await rm(lockFile());
    }
  });

  it("waits for a fresh lock and fails with the constraint record when it outlasts the deadline", async () => {
    const held = await RecordLock.acquire(dest, 10_000, 1_000);
    await expect(RecordLock.acquire(dest, 10_000, 300)).rejects.toMatchObject({ details: { constraint: "record" } });
    await held.release();
  });

  it("takes a lock older than the staleness limit by the destination's times, and a lost holder fails its next check", async () => {
    const old = await RecordLock.acquire(dest, 10_000, 1_000);
    const past = new Date(Date.now() - 60_000);
    await utimes(lockFile(), past, past);
    const next = await RecordLock.acquire(dest, 10_000, 2_000);
    await expect(old.check()).rejects.toMatchObject({ details: { constraint: "record" } });
    await old.release();
    await next.check();
    await next.release();
  });

  it("does not take a lock that is fresh", async () => {
    await mkdir(join(dest, ".podium"), { recursive: true });
    await writeFile(lockFile(), "f".repeat(32));
    await expect(RecordLock.acquire(dest, 10_000, 300)).rejects.toMatchObject({ details: { constraint: "record" } });
    expect(await readFile(lockFile(), "utf8")).toBe("f".repeat(32));
  });

  // fsWith returns the real file system with some functions replaced.
  async function fsWith(over: Record<string, unknown>) {
    const real = await import("node:fs/promises");
    return { ...real, ...over } as typeof real;
  }

  it("retries a delete that an open handle refuses, refreshing the lock until it succeeds", async () => {
    const real = await import("node:fs/promises");
    let refusals = 0;
    const fs = await fsWith({
      unlink: async (p: string) => {
        if (refusals++ < 2) throw Object.assign(new Error("busy"), { code: "EBUSY" });
        return real.unlink(p);
      },
    });
    const l = await RecordLock.acquire(dest, 10_000, 1_000, fs);
    await l.release();
    expect(refusals).toBe(3);
    await expect(stat(lockFile())).rejects.toBeDefined();
  });

  it("leaves the lock to become stale when its delete fails for another reason", async () => {
    const fs = await fsWith({ unlink: async () => Promise.reject(Object.assign(new Error("io"), { code: "EIO" })) });
    const l = await RecordLock.acquire(dest, 10_000, 1_000, fs);
    await l.release();
    expect((await readFile(lockFile(), "utf8")).length).toBe(32);
  });

  it("puts back a lock that a refresh made fresh after it was judged stale", async () => {
    const real = await import("node:fs/promises");
    await mkdir(join(dest, ".podium"), { recursive: true });
    await writeFile(lockFile(), "a".repeat(32));
    const past = new Date(Date.now() - 60_000);
    await utimes(lockFile(), past, past);
    let renamed = 0;
    const fs = await fsWith({
      rename: async (from: string, to: string) => {
        await real.rename(from, to);
        // The holder refreshes the moved file between the judgment and the
        // second read, so its time is fresh again.
        if (renamed++ === 0) await real.utimes(to, new Date(), new Date());
      },
    });
    await expect(RecordLock.acquire(dest, 10_000, 300, fs)).rejects.toMatchObject({ details: { constraint: "record" } });
    expect(await readFile(lockFile(), "utf8")).toBe("a".repeat(32));
  });

  it("fails a holder whose refresh fails, which writes nothing further", async () => {
    const l = await RecordLock.acquire(dest, 10_000, 1_000);
    await rm(lockFile());
    await l.refresh();
    await expect(l.check()).rejects.toMatchObject({ details: { constraint: "record" } });
    await l.release();
  });

  it("fails at once on a lock path that holds a FIFO or a link", async () => {
    await mkdir(join(dest, ".podium"), { recursive: true });
    await symlink("/dev/stdin", lockFile());
    const started = Date.now();
    await expect(RecordLock.acquire(dest, 10_000, 5_000)).rejects.toMatchObject({ details: { constraint: "record" } });
    expect(Date.now() - started).toBeLessThan(2_000);
    await rm(lockFile());
    if (process.platform !== "win32") {
      const { execFileSync } = await import("node:child_process");
      execFileSync("mkfifo", [lockFile()]);
      await expect(RecordLock.acquire(dest, 10_000, 5_000)).rejects.toMatchObject({ details: { constraint: "record" } });
    }
  });

  it("raises the staleness limit with a larger value", async () => {
    await mkdir(join(dest, ".podium"), { recursive: true });
    await writeFile(lockFile(), "e".repeat(32));
    const past = new Date(Date.now() - 30_000);
    await utimes(lockFile(), past, past);
    await expect(RecordLock.acquire(dest, 60_000, 300)).rejects.toMatchObject({ details: { constraint: "record" } });
    const taken = await RecordLock.acquire(dest, 10_000, 2_000);
    await taken.release();
  });
});
