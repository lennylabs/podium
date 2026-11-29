// The lock of the §6.6.2 output record. Several consumers, podium sync, the
// MCP server, and the SDKs, can write one destination, and each reads the
// record, writes its output, and replaces the record. The lock is a file
// created with an exclusive create that holds a random token. Its holder
// refreshes it every 2 seconds by a write and a flush through the descriptor
// that created it, so the file system stamps the time, and another consumer
// takes it over once its modification time is more than the staleness limit
// behind that of a probe file it creates beside it. No clock of a consumer
// enters the comparison. Node has no file lock in its standard library, so
// the protocol uses the exclusive create, the rename, the hard link, and the
// write and flush of a descriptor. Mirrors pkg/materialize/recordlock.go.

import { C, CODE_CONFIG_INVALID, CODE_OUTPUT_CONFLICT, fail, AttestationFailure } from "./failure.js";

type FileHandle = import("node:fs/promises").FileHandle;
type Fs = typeof import("node:fs/promises");
type Path = typeof import("node:path");

export const OUTPUT_LOCK_PATH = ".podium/outputs.json.lock";
export const LOCK_STALE_AFTER_SETTING = "PODIUM_LOCK_STALE_AFTER";
export const DEFAULT_LOCK_STALE_AFTER_MS = 10_000;
const REFRESH_EVERY_MS = 2_000;

// Go's time.ParseDuration units in nanoseconds.
const UNITS_NS: Record<string, bigint> = {
  ns: 1n, us: 1_000n, "µs": 1_000n, "μs": 1_000n, ms: 1_000_000n, s: 1_000_000_000n, m: 60_000_000_000n, h: 3_600_000_000_000n,
};
const LIMIT = 1n << 63n;
const isDigit = (c: string | undefined) => c !== undefined && c >= "0" && c <= "9";

// leadingInt consumes the leading digits of s, refusing a value above 1<<63.
function leadingInt(s: string): { x: bigint; rest: string } | undefined {
  let i = 0;
  let x = 0n;
  for (; isDigit(s[i]); i++) {
    if (x > LIMIT / 10n) return undefined;
    x = x * 10n + BigInt(s[i]);
    if (x > LIMIT) return undefined;
  }
  return { x, rest: s.slice(i) };
}

// leadingFraction consumes the leading digits of a fraction; the digits
// past the precision that Go keeps are consumed and dropped.
function leadingFraction(s: string): { x: bigint; scale: number; rest: string } {
  let i = 0;
  let x = 0n;
  let scale = 1;
  let overflow = false;
  for (; isDigit(s[i]); i++) {
    if (overflow) continue;
    const y = x * 10n + BigInt(s[i]);
    if (x > (LIMIT - 1n) / 10n || y > LIMIT) {
      overflow = true;
      continue;
    }
    x = y;
    scale *= 10;
  }
  return { x, scale, rest: s.slice(i) };
}

// parseGoDurationNs reads a duration as Go's time.ParseDuration does, its
// overflow included, and returns nanoseconds: a value outside the range of a
// Go time.Duration, such as "3000000h", is undefined, as Go refuses it.
export function parseGoDurationNs(text: string): bigint | undefined {
  let s = text;
  let neg = false;
  if (s[0] === "-" || s[0] === "+") {
    neg = s[0] === "-";
    s = s.slice(1);
  }
  if (s === "0") return 0n;
  if (s === "") return undefined;
  let total = 0n;
  while (s !== "") {
    if (s[0] !== "." && !isDigit(s[0])) return undefined;
    const int = leadingInt(s);
    if (!int) return undefined;
    const pre = int.rest.length !== s.length;
    let v = int.x;
    s = int.rest;
    let f = 0n;
    let scale = 1;
    let post = false;
    if (s[0] === ".") {
      const frac = leadingFraction(s.slice(1));
      post = frac.rest.length !== s.length - 1;
      ({ x: f, scale } = frac);
      s = frac.rest;
    }
    if (!pre && !post) return undefined;
    let i = 0;
    while (i < s.length && s[i] !== "." && !isDigit(s[i])) i++;
    const unit = i > 0 && Object.hasOwn(UNITS_NS, s.slice(0, i)) ? UNITS_NS[s.slice(0, i)] : undefined;
    if (unit === undefined) return undefined;
    s = s.slice(i);
    if (v > LIMIT / unit) return undefined;
    v *= unit;
    if (f > 0n) {
      v += BigInt(Math.trunc(Number(f) * (Number(unit) / scale)));
      if (v > LIMIT) return undefined;
    }
    total += v;
    if (total > LIMIT) return undefined;
  }
  if (neg) return -total;
  return total > LIMIT - 1n ? undefined : total;
}

// parseGoDuration reads a duration in the form of Go's time.ParseDuration,
// such as "10s", "1m30s", or "1.5h", and returns milliseconds.
export function parseGoDuration(s: string): number | undefined {
  const ns = parseGoDurationNs(s);
  return ns === undefined ? undefined : Number(ns) / 1e6;
}

// readLockStaleAfter reads PODIUM_LOCK_STALE_AFTER: surrounding white space is
// removed, an empty value is the default of 10 seconds, and a value that is
// not a duration of at least 10 seconds is config.invalid, naming the
// variable. A client validates it at its construction, also one whose policy
// takes no lock.
//
// Spec: §6.6.2 (Locking), §13.12
export function readLockStaleAfter(env: Record<string, string | undefined>): number {
  const raw = (env[LOCK_STALE_AFTER_SETTING] ?? "").trim();
  if (raw === "") return DEFAULT_LOCK_STALE_AFTER_MS;
  const ms = parseGoDuration(raw);
  if (ms === undefined || ms < DEFAULT_LOCK_STALE_AFTER_MS) {
    throw fail(CODE_CONFIG_INVALID, "", `${LOCK_STALE_AFTER_SETTING} must be a duration of at least 10s, got ${JSON.stringify(raw)}`);
  }
  return ms;
}

function newToken(): string {
  return Array.from(crypto.getRandomValues(new Uint8Array(16)), (b) => b.toString(16).padStart(2, "0")).join("");
}

const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));
const jitter = (lo: number, hi: number) => lo + Math.floor(Math.random() * (hi - lo + 1));

// inUse reports an error of a rename or a delete that another process's open
// handle causes on Windows.
function inUse(err: unknown): boolean {
  const code = (err as NodeJS.ErrnoException)?.code;
  return code === "EBUSY" || code === "EPERM" || code === "EACCES";
}

function lost(detail: string): AttestationFailure {
  return fail(CODE_OUTPUT_CONFLICT, C.record, `the lock of the output record was taken by another consumer: ${detail}`);
}

// readLock reads the token and the modification time of the file at p
// through an open descriptor, which revalidates the attributes on NFS and
// queries the server on SMB, and closes the descriptor.
export async function readLock(fs: Fs, p: string): Promise<{ token: string; mtimeMs: number }> {
  // The lock is opened without following a link and without blocking, and
  // must be a regular file, so a FIFO or a link at its path, such as one to
  // /dev/stdin, neither hangs the reader nor reads another file.
  const { constants } = await import("node:fs");
  const h = await fs.open(p, constants.O_RDONLY | (constants.O_NOFOLLOW ?? 0) | (constants.O_NONBLOCK ?? 0));
  try {
    const st = await h.stat();
    if (!st.isFile()) throw new NotRegular(p);
    const buf = new Uint8Array(64);
    const { bytesRead } = await h.read(buf, 0, 64, 0);
    return { token: new TextDecoder().decode(buf.subarray(0, bytesRead)), mtimeMs: st.mtimeMs };
  } finally {
    await h.close();
  }
}

// NotRegular reports a lock path that holds no regular file.
class NotRegular extends Error {}

// RecordLock is a held lock of the output record of one destination.
export class RecordLock {
  private lostErr?: AttestationFailure;
  private timer?: ReturnType<typeof setInterval>;
  // pending serializes the refresh and the checks of the holder.
  private pending: Promise<unknown> = Promise.resolve();

  private constructor(
    private readonly fs: Fs,
    private readonly dir: string,
    private readonly path: string,
    private readonly staleAfterMs: number,
    private handle: FileHandle,
    private readonly token: string,
  ) {}

  // acquire takes the lock of the output record of destination. It waits
  // for a lock that another consumer holds, reading it again after 200 to
  // 500 milliseconds, takes over a stale lock, and fails with the constraint
  // record when the lock outlasts waitMs.
  //
  // Spec: §6.6.2 (Locking)
  static async acquire(destination: string, staleAfterMs: number, waitMs: number, fsImpl?: Fs): Promise<RecordLock> {
    // fsImpl lets a test stand in for the file system, such as a Windows
    // delete that another process's open handle refuses.
    const fs = fsImpl ?? (await import("node:fs/promises"));
    const path: Path = await import("node:path");
    staleAfterMs = Math.max(staleAfterMs, DEFAULT_LOCK_STALE_AFTER_MS);
    const dir = path.join(destination, ".podium");
    await fs.mkdir(dir, { recursive: true });
    const st = await fs.lstat(dir);
    if (!st.isDirectory()) throw fail(CODE_OUTPUT_CONFLICT, C.record, "the destination's .podium is a symbolic link or not a directory");
    const lockPath = path.join(destination, ...OUTPUT_LOCK_PATH.split("/"));
    const deadline = Date.now() + waitMs;
    for (;;) {
      await RecordLock.refuseIrregular(fs, lockPath);
      const created = await RecordLock.tryCreate(fs, lockPath);
      if (created) {
        const l = new RecordLock(fs, dir, lockPath, staleAfterMs, created.handle, created.token);
        l.timer = setInterval(() => void l.refresh(), REFRESH_EVERY_MS);
        l.timer.unref?.();
        return l;
      }
      await RecordLock.takeIfStale(fs, path, dir, lockPath, staleAfterMs);
      if (Date.now() >= deadline) {
        throw fail(CODE_OUTPUT_CONFLICT, C.record, `the lock of the output record outlasted the deadline: ${lockPath}`);
      }
      await sleep(jitter(200, 500));
    }
  }

  // refuseIrregular fails at once, with the constraint record, when the lock
  // path holds a link, a FIFO, or anything else that is no regular file,
  // because no consumer creates such a lock and it never becomes stale.
  private static async refuseIrregular(fs: Fs, lockPath: string): Promise<void> {
    let st;
    try {
      st = await fs.lstat(lockPath);
    } catch {
      return;
    }
    if (!st.isFile()) {
      throw fail(CODE_OUTPUT_CONFLICT, C.record, `the lock of the output record is not a regular file: ${lockPath}`);
    }
  }

  private static async tryCreate(fs: Fs, p: string): Promise<{ handle: FileHandle; token: string } | undefined> {
    let h: FileHandle;
    try {
      h = await fs.open(p, "wx+");
    } catch (err) {
      if ((err as NodeJS.ErrnoException).code === "EEXIST") return undefined;
      throw err;
    }
    const token = newToken();
    try {
      await h.write(token, 0);
      await h.sync();
    } catch (err) {
      await h.close();
      await fs.rm(p, { force: true });
      throw err;
    }
    return { handle: h, token };
  }

  // probeTime creates a probe file in dir and returns the modification time
  // the file system gave it.
  private static async probeTime(fs: Fs, path: Path, dir: string): Promise<number> {
    const p = path.join(dir, `outputs.json.probe-${newToken()}`);
    const h = await fs.open(p, "wx+");
    try {
      await h.write("p", 0);
      await h.sync();
      return (await h.stat()).mtimeMs;
    } finally {
      await h.close();
      await fs.rm(p, { force: true });
    }
  }

  private static async stale(fs: Fs, path: Path, dir: string, mtimeMs: number, staleAfterMs: number): Promise<boolean> {
    try {
      return (await RecordLock.probeTime(fs, path, dir)) - mtimeMs > staleAfterMs;
    } catch {
      return false;
    }
  }

  // takeIfStale takes over a stale lock: it reads the token, renames the lock
  // to a name of its own, and reads the renamed file against a new probe.
  // Where the token is the one judged stale and the file is still stale, it
  // deletes the renamed file, and the caller creates the lock. Otherwise it
  // moved the fresh lock of another consumer, or a holder refreshed it, and
  // it puts the lock back with a hard link, which replaces no file. A rename
  // that fails because the lock is open means the lock is in use.
  private static async takeIfStale(fs: Fs, path: Path, dir: string, lockPath: string, staleAfterMs: number): Promise<void> {
    let first;
    try {
      first = await readLock(fs, lockPath);
    } catch {
      return;
    }
    if (!(await RecordLock.stale(fs, path, dir, first.mtimeMs, staleAfterMs))) return;
    const moved = path.join(dir, `outputs.json.lock.take-${newToken()}`);
    try {
      await fs.rename(lockPath, moved);
    } catch {
      return;
    }
    let again;
    try {
      again = await readLock(fs, moved);
    } catch {
      again = undefined;
    }
    if (again && again.token === first.token && (await RecordLock.stale(fs, path, dir, again.mtimeMs, staleAfterMs))) {
      await fs.rm(moved, { force: true });
      return;
    }
    await fs.link(moved, lockPath).catch(() => undefined);
    await fs.rm(moved, { force: true });
  }

  private serialize<T>(fn: () => Promise<T>): Promise<T> {
    const run = this.pending.then(fn, fn);
    this.pending = run.catch(() => undefined);
    return run;
  }

  private async checkToken(): Promise<void> {
    if (this.lostErr) throw this.lostErr;
    let got;
    try {
      got = await readLock(this.fs, this.path);
    } catch {
      got = undefined;
    }
    if (!got || got.token !== this.token) {
      this.lostErr = lost(this.path);
      throw this.lostErr;
    }
  }

  // refresh reads the token, writes it again at offset 0 through the
  // descriptor that created the lock, and flushes it, so the file system
  // stamps the time. Any error counts as a lost lock, and the refresh stops.
  async refresh(): Promise<void> {
    await this.serialize(async () => {
      try {
        await this.checkToken();
        await this.handle.write(this.token, 0);
        await this.handle.sync();
      } catch (err) {
        this.lostErr ??= lost(`refresh: ${(err as Error).message}`);
        this.stopTimer();
      }
    });
  }

  // check reads the token of the lock. A holder calls it before each output
  // file it writes, before each removal, and before it replaces the record;
  // a holder that finds no lock or another token has lost the lock.
  //
  // Spec: §6.6.2 (Locking)
  check(): Promise<void> {
    return this.serialize(() => this.checkToken());
  }

  private stopTimer(): void {
    if (this.timer) clearInterval(this.timer);
    this.timer = undefined;
  }

  // release stops the refresh, closes the descriptor, and deletes the lock
  // when it still holds the token. A holder that lost the lock leaves the
  // lock of the other consumer in place. A delete that fails because another
  // process holds the file open is retried after 50 to 200 milliseconds, with
  // a refresh every 2 seconds through a descriptor opened for it, until it
  // succeeds or the staleness limit passes.
  async release(): Promise<void> {
    this.stopTimer();
    const held = await this.serialize(async () => {
      try {
        await this.checkToken();
        return true;
      } catch {
        return false;
      } finally {
        await this.handle.close().catch(() => undefined);
      }
    });
    if (!held) return;
    const deadline = Date.now() + this.staleAfterMs;
    let lastRefresh = Date.now();
    for (;;) {
      try {
        await this.fs.unlink(this.path);
        return;
      } catch (err) {
        if ((err as NodeJS.ErrnoException).code === "ENOENT" || !inUse(err) || Date.now() > deadline) return;
      }
      await sleep(jitter(50, 200));
      if (Date.now() - lastRefresh >= REFRESH_EVERY_MS) {
        try {
          const h = await this.fs.open(this.path, "r+");
          try {
            await h.write(this.token, 0);
            await h.sync();
          } finally {
            await h.close();
          }
        } catch {
          return;
        }
        lastRefresh = Date.now();
      }
      try {
        if ((await readLock(this.fs, this.path)).token !== this.token) return;
      } catch {
        return;
      }
    }
  }

  // directory is the .podium directory of the lock.
  get directory(): string {
    return this.dir;
  }
}
