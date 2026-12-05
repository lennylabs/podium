"""Output ownership and the output record of an SDK materialize call.

Spec: §6.6.1 (Output Ownership), §6.6.2 (Output Record)

A materialize call writes the canonical layout, which owns ``<id>/``. Before
it writes, the call compares the units of its output with the output record
of its ``to`` directory, ``.podium/outputs.json``, under the record's lock,
so an ID under one policy rule does not replace or join the output that an
ID under another rule of the same or a stricter mode holds. A client whose
policy holds a rule or a default above ``none`` keeps the record; a client
whose every rule and default is ``none`` reads a record that the destination
holds, without the lock, and refuses output that would touch a recorded
unit. The comparison ports ``pkg/materialize`` (``ownership.go``,
``outputs.go``), and the lock protocol ports ``recordlock.go``, so a Go, a
Python, and a TypeScript consumer can share one destination.
"""

from __future__ import annotations

import json
import ntpath
import os
import random
import secrets
import stat
import threading
import time
import warnings
from collections.abc import Callable
from dataclasses import dataclass, field

from . import _attest_policy as policy
from ._attest_failure import (
    C_DIRECTORY,
    C_ENTRY,
    C_FILE,
    C_RECORD,
    C_RECORDED_PATH,
    C_RESERVED_PATH,
    CODE_OUTPUT_CONFLICT,
    AttestationFailure,
    AttestationWarning,
    fail,
)
from ._fold import fold_path
from ._reserved_names import names_dot_git, names_dot_podium
from ._wellformed import non_portable_segment, segment_violation

RECORD_PATH = ".podium/outputs.json"
LOCK_PATH = ".podium/outputs.json.lock"
FILE, ENTRY, DIRECTORY = "file", "entry", "directory"
_REFRESH_EVERY = 2.0


@dataclass(frozen=True)
class Unit:
    """One output unit of an ID at a destination, as the record lists it."""

    kind: str
    path: str
    id: str
    entry: str = ""
    reserved: bool = False

    def key(self) -> str:
        """Return the unit in folded form, without its ID."""
        k = self.kind + "\x00" + fold_path(self.path)
        if self.kind == ENTRY:
            k += "\x00" + fold_path(self.entry.replace(".", "/"))
        return k

    def label(self) -> str:
        """Name the unit for a report."""
        if self.kind == ENTRY:
            return f"{self.entry} in {self.path}"
        return self.path + "/" if self.kind == DIRECTORY else self.path

    def to_json(self) -> dict[str, object]:
        out: dict[str, object] = {"kind": self.kind, "path": self.path}
        if self.entry:
            out["entry"] = self.entry
        out["id"] = self.id
        out["reserved"] = self.reserved
        return out


def canonical_units(artifact_id: str, files: list[str]) -> list[Unit]:
    """Return the units of a canonical-layout output: each file and ``<id>/``.

    Spec: §6.6.1 (Output units), §6.7
    """
    out: list[Unit] = []
    seen: set[str] = set()
    for u in [Unit(FILE, p, artifact_id) for p in files] + [Unit(DIRECTORY, artifact_id, artifact_id)]:
        if u.key() not in seen:
            seen.add(u.key())
            out.append(u)
    return out


# ---------------------------------------------------------------------------
# Recorded and reserved paths.
# ---------------------------------------------------------------------------


def _is_control(ch: str) -> bool:
    return ord(ch) < 0x20 or 0x7F <= ord(ch) <= 0x9F


def recorded_path_violation(p: str) -> str:
    """Return why p breaks the §7.5.3 rule for recorded paths, or ``""``."""
    if not p:
        return "empty path"
    if p.startswith("/"):
        return "absolute path"
    if "\\" in p:
        return "backslash"
    if any(_is_control(ch) for ch in p):
        return "control character"
    if os.name == "nt" and ntpath.splitdrive(p)[0]:
        return "volume name"
    segs = p.split("/")
    for s in segs:
        if s in ("", ".", ".."):
            return 'empty, ".", or ".." segment'
        if names_dot_git(s):
            return ".git segment"
    if names_dot_podium(segs[0]) and (len(segs) < 3 or segs[1] != "resources"):
        return "sync state under .podium/"
    return ""


def reserved_violation(u: Unit) -> str:
    """Apply the §6.6.1 reserved-path rule to a unit; return why it breaks it.

    Spec: §6.6.1 (Reserved paths)
    """
    why = recorded_path_violation(u.path)
    if why:
        return why
    folded = fold_path(u.path).split("/")
    if ".git" in folded:
        return ".git segment in folded form"
    tree = fold_path(f".podium/resources/{u.id}") + "/"
    # The exemption of the per-artifact tree holds for a well-formed ID
    # alone, so a recorded ID such as ".." cannot widen it to .podium/.
    exempt = all(not segment_violation(seg) for seg in u.id.split("/"))
    if folded[0] == ".podium" and not (exempt and ("/".join(folded) + "/").startswith(tree)):
        return "under .podium/ outside the per-artifact tree of its ID"
    if u.kind != DIRECTORY and folded[-1] == ".podium":
        return "uses .podium as a file name"
    return ""


def _unit_violation(u: Unit) -> str:
    if u.kind not in (FILE, ENTRY, DIRECTORY):
        return "unit kind"
    if not u.id:
        return "unit with no id"
    if (u.kind == ENTRY) != bool(u.entry):
        return "entry name"
    if non_portable_segment(u.path) is not None:
        return "a segment that is not a portable name"
    return reserved_violation(u)


# ---------------------------------------------------------------------------
# The record file.
# ---------------------------------------------------------------------------


class RecordUnreadable(Exception):
    """An output record that does not parse or whose version is not 1."""


def _state_dir_ok(destination: str) -> bool:
    return not os.path.islink(os.path.join(destination, ".podium"))


def read_record(destination: str) -> tuple[list[Unit], list[dict]] | None:
    """Read the output record of destination.

    Returns None when the destination holds no record, and the valid units
    with the invalid ones, which the caller reports with ``recorded_path`` and
    which the next record leaves out. A record that does not parse, whose
    ``version`` is not 1, or that lies under a linked ``.podium`` raises
    ``RecordUnreadable``.

    Spec: §6.6.2 (Content, Valid units, Unreadable record)
    """
    path = os.path.join(destination, *RECORD_PATH.split("/"))
    if not _state_dir_ok(destination) or os.path.islink(path):
        if os.path.lexists(path):
            raise RecordUnreadable(f"{RECORD_PATH} is reached through a symbolic link")
        return None
    try:
        with open(path, "rb") as fh:
            raw = fh.read()
    except FileNotFoundError:
        return None
    except OSError as exc:
        raise RecordUnreadable(str(exc)) from exc
    try:
        doc = json.loads(raw.decode("utf-8"))
    except (UnicodeDecodeError, ValueError) as exc:
        raise RecordUnreadable(f"{RECORD_PATH} does not parse") from exc
    if not isinstance(doc, dict) or set(doc) - {"version", "units"}:
        raise RecordUnreadable(f"{RECORD_PATH} is not a record")
    version = doc.get("version")
    if isinstance(version, bool) or version != 1:
        raise RecordUnreadable(f"{RECORD_PATH}: version {version!r} is not 1")
    units = doc.get("units")
    if units is None:
        units = []
    if not isinstance(units, list):
        raise RecordUnreadable(f"{RECORD_PATH}: units is not an array")
    valid: list[Unit] = []
    invalid: list[dict] = []
    for raw_unit in units:
        if not isinstance(raw_unit, dict) or set(raw_unit) - {"kind", "path", "entry", "id", "reserved"}:
            raise RecordUnreadable(f"{RECORD_PATH}: a unit is not an object of the record's members")
        try:
            u = Unit(
                kind=_str(raw_unit.get("kind")),
                path=_str(raw_unit.get("path")),
                id=_str(raw_unit.get("id")),
                entry=_str(raw_unit.get("entry")),
                reserved=_flag(raw_unit.get("reserved")),
            )
        except TypeError as exc:
            raise RecordUnreadable(f"{RECORD_PATH}: a unit member has another type") from exc
        (invalid.append(raw_unit) if _unit_violation(u) else valid.append(u))
    return valid, invalid


def _str(v: object) -> str:
    if v is None:
        return ""
    if not isinstance(v, str):
        raise TypeError("not a string")
    return v


def _flag(v: object) -> bool:
    if v is None:
        return False
    if not isinstance(v, bool):
        raise TypeError("not a boolean")
    return v


def write_record(destination: str, units: list[Unit]) -> None:
    """Replace the output record through a temporary file and a rename.

    Spec: §6.6.2 (Content, Locking)
    """
    ordered = sorted(units, key=lambda u: u.id + "\x00" + u.key())
    data = json.dumps({"version": 1, "units": [u.to_json() for u in ordered]}, indent=2, ensure_ascii=False) + "\n"
    state = os.path.join(destination, ".podium")
    tmp = os.path.join(state, f"outputs.json.tmp-{secrets.token_hex(8)}")
    with open(tmp, "x", encoding="utf-8", newline="\n") as fh:
        fh.write(data)
    try:
        os.replace(tmp, os.path.join(state, "outputs.json"))
    except OSError:
        os.unlink(tmp)
        raise


def apply(units: list[Unit], written: dict[str, list[Unit]], dropped: list[str]) -> list[Unit]:
    """Apply one write to the record's units.

    The units of a written ID replace its earlier ones, a unit of another ID
    that a written unit equals in folded form passes to the written ID, and
    the units of a dropped ID leave the record.

    Spec: §6.6.2 (Reservation, Release)
    """
    taken = {u.key() for us in written.values() for u in us}
    drop = set(dropped) | set(written)
    kept = [u for u in units if u.id not in drop and u.key() not in taken]
    for wid in sorted(written):
        kept.extend(Unit(u.kind, u.path, wid, u.entry, False) for u in written[wid])
    return kept


# ---------------------------------------------------------------------------
# The comparison.
# ---------------------------------------------------------------------------


@dataclass(frozen=True)
class Conflict:
    """One contest of an ID with another ID over a unit."""

    id: str
    other: str
    constraint: str
    unit: Unit

    def failure(self) -> AttestationFailure:
        # A client with no policy refuses an ID whose output the record lists
        # under that same ID (§6.6.2), so that conflict names the ID once.
        if self.id == self.other:
            return fail(
                CODE_OUTPUT_CONFLICT,
                self.constraint,
                f"{self.id} would write {self.unit.label()!r} over output that the output record lists under the same ID",
            )
        return fail(CODE_OUTPUT_CONFLICT, self.constraint, f"{self.id} and {self.other} contest {self.unit.label()!r}")


@dataclass
class Party:
    """An ID of the run with the mode and the rule key it resolves to."""

    id: str
    mode: str
    rule: str
    units: list[Unit]
    blocked: bool = False


@dataclass
class Outcome:
    """The result of ``compare``."""

    skipped: dict[str, Conflict] = field(default_factory=dict)
    displaced: dict[str, Conflict] = field(default_factory=dict)
    warnings: list[Conflict] = field(default_factory=list)


def _constraint_of(kind: str) -> str:
    return {ENTRY: C_ENTRY, DIRECTORY: C_DIRECTORY}.get(kind, C_FILE)


def _contests(sides: list[tuple[str, Unit, bool]]) -> list[tuple[tuple[str, Unit, bool], tuple[str, Unit, bool], str]]:
    out = []
    seen: set[str] = set()

    def add(a, b, constraint):
        if a[0] == b[0]:
            return
        if a[0] > b[0]:
            a, b = b, a
        k = "\x00".join((a[0], b[0], a[1].key(), b[1].key()))
        if k not in seen:
            seen.add(k)
            out.append((a, b, constraint))

    by_key: dict[str, list] = {}
    dirs: dict[str, list] = {}
    prefixes: dict[str, list] = {}
    for s in sides:
        by_key.setdefault(s[1].key(), []).append(s)
        folded = fold_path(s[1].path)
        segs = folded.split("/")
        if s[1].kind == DIRECTORY:
            dirs.setdefault(folded, []).append(s)
            prefixes.setdefault(folded, []).append(s)
        for i in range(1, len(segs)):
            prefixes.setdefault("/".join(segs[:i]), []).append(s)
    for k in sorted(by_key):
        group = by_key[k]
        for i in range(len(group)):
            for j in range(i + 1, len(group)):
                add(group[i], group[j], _constraint_of(group[i][1].kind))
    for s in sides:
        if s[1].kind != FILE:
            continue
        segs = fold_path(s[1].path).split("/")
        for i in range(len(segs) - 1, 0, -1):
            owners = dirs.get("/".join(segs[:i]))
            if not owners:
                continue
            if not any(o[0] == s[0] for o in owners):
                for o in owners:
                    add(s, o, C_DIRECTORY)
            break
        for o in prefixes.get("/".join(segs), []):
            add(s, o, C_DIRECTORY)
    return out


def compare(run: list[Party], record: list[Unit], resolve: Callable[[str], tuple[str, str]]) -> Outcome:
    """Decide the contests of the run against the output record.

    Spec: §6.6.1 (Contested units)
    """
    out = Outcome()
    parties = {p.id: p for p in run}
    sides = [(p.id, Unit(u.kind, u.path, p.id, u.entry), False) for p in run for u in p.units]
    holders: dict[str, set[str]] = {}
    for u in record:
        holders.setdefault(u.id, set()).add(u.key())
        sides.append((u.id, u, True))

    def mode(i: str) -> tuple[str, str]:
        return (parties[i].mode, parties[i].rule) if i in parties else resolve(i)

    def holds(s) -> bool:
        return s[2] or s[1].key() in holders.get(s[0], set())

    def skip(x, other, constraint):
        if x[0] in parties and x[0] not in out.skipped:
            out.skipped[x[0]] = Conflict(x[0], other[0], constraint, x[1])

    for a, b, constraint in _contests(sides):
        if a[0] not in parties and b[0] not in parties:
            continue
        (ma, ra), (mb, rb) = mode(a[0]), mode(b[0])
        if ra == rb:
            continue
        ha, hb = holds(a), holds(b)
        if ma == policy.REQUIRE and mb != policy.REQUIRE:
            x, y, hy = a, b, hb
        elif mb == policy.REQUIRE and ma != policy.REQUIRE:
            x, y, hy = b, a, ha
        elif ma == policy.REQUIRE:
            if ha and not hb:
                skip(b, a, constraint)
            elif hb and not ha:
                skip(a, b, constraint)
            else:
                skip(a, b, constraint)
                skip(b, a, constraint)
            continue
        else:
            if policy.WARN in (ma, mb):
                out.warnings.append(Conflict(a[0], b[0], constraint, a[1]))
            continue
        skip(y, x, constraint)
        blocked = x[0] in parties and parties[x[0]].blocked
        if hy and not blocked and y[0] not in out.displaced:
            out.displaced[y[0]] = Conflict(y[0], x[0], constraint, y[1])
    # A holder is displaced only by a taker that is written: a blocked taker,
    # and one that another contest skips, takes no unit and removes nothing.
    for i in list(out.displaced):
        if out.displaced[i].other in out.skipped:
            del out.displaced[i]
    for i in list(out.skipped):
        if parties[i].blocked:
            del out.skipped[i]
    return out


def touches_record(artifact_id: str, units: list[Unit], record: list[Unit]) -> Conflict | None:
    """Apply the check of a client with no policy (§6.6.2).

    Returns the first unit that would write a file, add a named entry, or
    write inside a directory that the record lists, under any ID.

    Spec: §6.6.2 (A consumer with no policy)
    """
    keys = {r.key(): r for r in record}
    dirs = {fold_path(r.path): r for r in record if r.kind == DIRECTORY}
    for u in units:
        r = keys.get(u.key())
        if r is not None:
            return Conflict(artifact_id, r.id, _constraint_of(u.kind), u)
        if u.kind == ENTRY:
            continue
        segs = fold_path(u.path).split("/")
        for i in range(len(segs) - 1, 0, -1):
            r = dirs.get("/".join(segs[:i]))
            if r is not None:
                return Conflict(artifact_id, r.id, C_DIRECTORY, u)
    return None


# ---------------------------------------------------------------------------
# Removal of recorded output.
# ---------------------------------------------------------------------------


def _inside(destination: str, path: str) -> bool:
    root = os.path.realpath(destination)
    real = os.path.realpath(path)
    return real == root or real.startswith(root + os.sep)


def _removable(destination: str, rel: str) -> str:
    """Return the absolute path of a recorded file the rules let a removal delete.

    Each directory on the way resolves inside the destination, no directory
    on the way is a ``.podium`` directory that is a symbolic link, and the
    path itself is a regular file that is no symbolic link. Returns ``""``
    when a rule refuses it.
    """
    segs = rel.split("/")
    cur = destination
    for seg in segs[:-1]:
        cur = os.path.join(cur, seg)
        if seg == ".podium" and os.path.islink(cur):
            return ""
        if not os.path.isdir(cur) or not _inside(destination, cur):
            return ""
    target = os.path.join(cur, segs[-1])
    try:
        st = os.lstat(target)
    except OSError:
        return ""
    if not stat.S_ISREG(st.st_mode) or not _inside(destination, os.path.dirname(target)):
        return ""
    return target


def _prune(destination: str, rel_dir: str) -> None:
    """Remove the directory at rel_dir and empty parents while they are empty."""
    segs = rel_dir.split("/")
    for n in range(len(segs), 0, -1):
        d = os.path.join(destination, *segs[:n])
        if os.path.islink(d) or not os.path.isdir(d) or not _inside(destination, d):
            return
        try:
            os.rmdir(d)
        except OSError:
            return


def remove_units(destination: str, units: list[Unit], check: Callable[[], None]) -> list[str]:
    """Delete the output that the units of one ID name, and return what stays.

    A file unit is deleted when the rules of ``_removable`` hold, a directory
    unit is pruned while it is empty and never removed recursively, and a
    named entry is left in place, because the canonical layout writes no
    shared file. ``check`` runs before each removal. The returned labels name
    the units whose output was left in place.

    Spec: §6.6.2 (Recorded paths and removal)
    """
    left: list[str] = []
    rank = {FILE: 0, ENTRY: 1, DIRECTORY: 2}
    for u in sorted(units, key=lambda u: (rank[u.kind], -u.path.count("/"))):
        check()
        if u.kind == FILE:
            target = _removable(destination, u.path)
            if not target:
                if os.path.lexists(os.path.join(destination, *u.path.split("/"))):
                    left.append(u.label())
                continue
            os.unlink(target)
            if "/" in u.path:
                _prune(destination, u.path.rsplit("/", 1)[0])
        elif u.kind == DIRECTORY:
            _prune(destination, u.path)
        else:
            left.append(u.label())
    return left


# ---------------------------------------------------------------------------
# The lock of the record.
# ---------------------------------------------------------------------------


def new_token() -> str:
    """Return a lock token: 32 lowercase hexadecimal characters."""
    return secrets.token_hex(16)


def read_lock(path: str) -> tuple[str, float]:
    """Read the token and the modification time of a lock through a descriptor.

    The file is opened and read and its time taken from the descriptor, so
    NFS revalidates the attributes and SMB queries the server. The token is
    the whole content, compared with no trimming.
    """
    if not hasattr(os, "O_NOFOLLOW") and not stat.S_ISREG(os.lstat(path).st_mode):
        raise NotRegularLock(path)
    flags = os.O_RDONLY | getattr(os, "O_BINARY", 0) | getattr(os, "O_NOFOLLOW", 0) | getattr(os, "O_NONBLOCK", 0)
    try:
        fd = os.open(path, flags)
    except OSError as exc:
        if os.path.islink(path):
            raise NotRegularLock(path) from exc
        raise
    try:
        st = os.fstat(fd)
        if not stat.S_ISREG(st.st_mode):
            raise NotRegularLock(path)
        data = os.read(fd, 64)
    finally:
        os.close(fd)
    return data.decode("latin-1"), st.st_mtime


class NotRegularLock(OSError):
    """A lock path that holds no regular file, such as a link or a FIFO.

    The lock is opened without following a link and without blocking, so a
    committed link to a FIFO or a device cannot hold the call past its
    deadline or read another stream.
    """


class LockLost(Exception):
    """The holder found no lock or another token, or a refresh failed."""


class RecordLock:
    """A held lock of the output record of one destination.

    Spec: §6.6.2 (Locking)
    """

    def __init__(self, destination: str, stale_after: float) -> None:
        self.dir = os.path.join(destination, ".podium")
        self.path = os.path.join(self.dir, "outputs.json.lock")
        self.stale_after = max(stale_after, 10.0)
        self.token = ""
        self._fd = -1
        # _mu guards _fd and _lost between the holder and its refresh thread.
        self._mu = threading.Lock()
        self._lost = False
        self._stop = threading.Event()
        self._thread: threading.Thread | None = None

    @classmethod
    def acquire(cls, destination: str, stale_after: float, timeout: float) -> "RecordLock":
        """Take the lock, waiting for a held one and taking over a stale one.

        A lock that outlasts ``timeout`` seconds raises
        ``materialize.output_conflict`` with the constraint ``record``.
        """
        lock = cls(destination, stale_after)
        if os.path.islink(lock.dir):
            raise fail(CODE_OUTPUT_CONFLICT, C_RECORD, "the .podium directory of the destination is a symbolic link")
        os.makedirs(lock.dir, exist_ok=True)
        deadline = time.monotonic() + timeout
        while True:
            if lock._try_create():
                lock._thread = threading.Thread(target=lock._refresh_loop, name="podium-outputs-lock", daemon=True)
                lock._thread.start()
                return lock
            try:
                lock._take_if_stale()
            except NotRegularLock as exc:
                raise fail(CODE_OUTPUT_CONFLICT, C_RECORD, f"{LOCK_PATH} is not a regular file") from exc
            if time.monotonic() >= deadline:
                raise fail(CODE_OUTPUT_CONFLICT, C_RECORD, f"the lock {LOCK_PATH} outlasted the deadline of the call")
            time.sleep(random.uniform(0.2, 0.5))

    def _try_create(self) -> bool:
        flags = os.O_CREAT | os.O_EXCL | os.O_RDWR | getattr(os, "O_BINARY", 0)
        try:
            fd = os.open(self.path, flags, 0o644)
        except FileExistsError:
            return False
        token = new_token()
        try:
            _write_at_zero(fd, token.encode("ascii"))
            os.fsync(fd)
        except OSError:
            os.close(fd)
            os.unlink(self.path)
            raise
        self._fd, self.token = fd, token
        return True

    def _probe_time(self) -> float:
        p = os.path.join(self.dir, "outputs.json.probe-" + new_token())
        fd = os.open(p, os.O_CREAT | os.O_EXCL | os.O_RDWR | getattr(os, "O_BINARY", 0), 0o644)
        try:
            os.write(fd, b"p")
            os.fsync(fd)
            return os.fstat(fd).st_mtime
        finally:
            os.close(fd)
            os.unlink(p)

    def _stale(self, mtime: float) -> bool:
        try:
            return self._probe_time() - mtime > self.stale_after
        except OSError:
            return False

    def _take_if_stale(self) -> None:
        """Take over a stale lock by a rename, checked against a new probe."""
        try:
            token, mtime = read_lock(self.path)
        except NotRegularLock:
            raise
        except OSError:
            return
        if not self._stale(mtime):
            return
        moved = os.path.join(self.dir, "outputs.json.lock.take-" + new_token())
        try:
            os.rename(self.path, moved)
        except OSError:
            return
        try:
            got, mtime2 = read_lock(moved)
        except OSError:
            got, mtime2 = "", 0.0
        if got == token and self._stale(mtime2):
            _unlink_quietly(moved)
            return
        try:
            os.link(moved, self.path)
        except OSError:
            pass
        _unlink_quietly(moved)

    def _check_locked(self) -> None:
        try:
            got, _ = read_lock(self.path)
        except OSError:
            got = ""
        if got != self.token:
            self._lost = True
            raise LockLost(self.path)

    def check(self) -> None:
        """Read the token; a holder that lost the lock raises output_conflict/record."""
        with self._mu:
            try:
                if self._lost:
                    raise LockLost(self.path)
                self._check_locked()
            except LockLost as exc:
                raise fail(CODE_OUTPUT_CONFLICT, C_RECORD, "the lock of the output record was taken by another consumer") from exc

    def refresh(self) -> None:
        """Write the token at offset 0 through the creating descriptor and flush it."""
        with self._mu:
            if self._lost:
                raise LockLost(self.path)
            self._check_locked()
            try:
                _write_at_zero(self._fd, self.token.encode("ascii"))
                os.fsync(self._fd)
            except OSError as exc:
                self._lost = True
                raise LockLost(self.path) from exc

    def _refresh_loop(self) -> None:
        while not self._stop.wait(_REFRESH_EVERY):
            try:
                self.refresh()
            except LockLost:
                return

    def release(self) -> None:
        """Stop the refresh and delete the lock while it holds the token."""
        self._stop.set()
        if self._thread is not None:
            self._thread.join()
        with self._mu:
            try:
                if not self._lost:
                    self._check_locked()
            except LockLost:
                pass
            lost = self._lost
            os.close(self._fd)
        if lost:
            return
        deadline = time.monotonic() + self.stale_after
        last = time.monotonic()
        while True:
            try:
                os.unlink(self.path)
                return
            except FileNotFoundError:
                return
            except OSError:
                if time.monotonic() > deadline:
                    return
            time.sleep(random.uniform(0.05, 0.2))
            if time.monotonic() - last >= _REFRESH_EVERY:
                if not _refresh_by_open(self.path, self.token):
                    return
                last = time.monotonic()
            try:
                if read_lock(self.path)[0] != self.token:
                    return
            except OSError:
                return


def _write_at_zero(fd: int, data: bytes) -> None:
    if hasattr(os, "pwrite"):
        os.pwrite(fd, data, 0)
    else:  # pragma: no cover - Windows has no os.pwrite
        os.lseek(fd, 0, os.SEEK_SET)
        os.write(fd, data)


def _refresh_by_open(path: str, token: str) -> bool:
    try:
        fd = os.open(path, os.O_RDWR | getattr(os, "O_BINARY", 0))
    except OSError:
        return False
    try:
        _write_at_zero(fd, token.encode("ascii"))
        os.fsync(fd)
        return True
    except OSError:
        return False
    finally:
        os.close(fd)


def _unlink_quietly(path: str) -> None:
    try:
        os.unlink(path)
    except OSError:
        pass


# ---------------------------------------------------------------------------
# The guarded write of a materialize call.
# ---------------------------------------------------------------------------


def _warn(text: str) -> None:
    warnings.warn(text, AttestationWarning, stacklevel=4)


def guarded_write(
    destination: str,
    artifact_id: str,
    files: list[tuple[str, str, bytes]],
    pol: policy.Policy,
    stale_after: float,
    write: Callable[[str, bytes], None],
) -> None:
    """Write one record's canonical output under the output ownership rule.

    ``files`` holds the unit path, the absolute path, and the bytes of each
    file. A skipped ID raises ``materialize.output_conflict`` and writes
    nothing. Under a policy above ``none`` the call keeps the record under
    its lock and waits for a held lock three staleness limits, as
    ``podium sync`` does.

    Spec: §6.6.1, §6.6.2
    """
    units = canonical_units(artifact_id, [p for p, _, _ in files])
    for u in units:
        why = reserved_violation(u)
        if why:
            raise fail(CODE_OUTPUT_CONFLICT, C_RESERVED_PATH, f"{artifact_id} writes {u.label()!r}: {why}")
    if not pol.above_none():
        _write_without_policy(destination, artifact_id, units, files, write)
        return
    lock = RecordLock.acquire(destination, stale_after, 3 * stale_after)
    try:
        try:
            read = read_record(destination)
        except RecordUnreadable as exc:
            if pol.holds_require():
                raise fail(CODE_OUTPUT_CONFLICT, C_RECORD, f"the output record cannot be read: {exc}") from exc
            _warn(f"{artifact_id}: {CODE_OUTPUT_CONFLICT} (constraint {C_RECORD})")
            for _, path, data in files:
                lock.check()
                write(path, data)
            return
        record, invalid = read or ([], [])
        if invalid:
            _warn(f"{artifact_id}: {CODE_OUTPUT_CONFLICT} (constraint {C_RECORDED_PATH})")

        def resolve(i: str) -> tuple[str, str]:
            r = pol.resolve(i)
            return r.mode, r.key

        mode, key = resolve(artifact_id)
        outcome = compare([Party(artifact_id, mode, key, units)], record, resolve)
        if artifact_id in outcome.skipped:
            raise outcome.skipped[artifact_id].failure()
        for c in outcome.warnings:
            _warn(f"{artifact_id}: {CODE_OUTPUT_CONFLICT} (constraint {c.constraint})")
        for displaced in sorted(outcome.displaced):
            left = remove_units(destination, [u for u in record if u.id == displaced], lock.check)
            if left:
                _warn(f"{displaced}: {CODE_OUTPUT_CONFLICT} (constraint {C_RECORDED_PATH})")
        for _, path, data in files:
            lock.check()
            write(path, data)
        lock.check()
        write_record(destination, apply(record, {artifact_id: units}, sorted(outcome.displaced)))
    finally:
        lock.release()


def _write_without_policy(
    destination: str, artifact_id: str, units: list[Unit], files: list[tuple[str, str, bytes]], write: Callable[[str, bytes], None]
) -> None:
    try:
        read = read_record(destination)
    except RecordUnreadable:
        _warn(f"{artifact_id}: {CODE_OUTPUT_CONFLICT} (constraint {C_RECORD})")
        read = None
    if read is not None:
        conflict = touches_record(artifact_id, units, read[0])
        if conflict is not None:
            raise conflict.failure()
    for _, path, data in files:
        write(path, data)
