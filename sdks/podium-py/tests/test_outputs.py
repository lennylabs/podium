"""Output ownership, the output record, and its lock in podium-py.

The comparison cases follow the output ownership cases of D11 and §6.6.1,
and the lock cases the §6.6.2 locking protocol, which a Go, a Python, and a
TypeScript consumer share at one destination.
"""

from __future__ import annotations

import json
import os
import threading
import time

import pytest
from attest_helpers import key_policy_text

from podium import AttestationWarning, Client, LoadedArtifact, RegistryError
from podium import _attest_policy as ap
from podium import _outputs as out
from podium.client import _Owner

R, N, W = "require", "none", "warn"


def _resolver(table: dict[str, tuple[str, str]]):
    return lambda i: table.get(i, (N, "default"))


def _party(i: str, mode: str, rule: str, *paths: str, kind: str = out.FILE, blocked: bool = False) -> out.Party:
    return out.Party(i, mode, rule, [out.Unit(kind, p, i) for p in paths], blocked)


# Spec: §6.6.1 (Contested units)
@pytest.mark.parametrize("kind, constraint", [(out.FILE, "file"), (out.DIRECTORY, "directory")])
def test_require_beats_none_in_each_order(kind, constraint):
    table = {"fin/pay": (R, "1"), "ops/pay": (N, "0")}
    # The none ID arrives after the require ID holds the unit.
    held = [out.Unit(kind, "skills/pay", "fin/pay")]
    o = out.compare([_party("ops/pay", N, "0", "skills/pay", kind=kind)], held, _resolver(table))
    assert o.skipped["ops/pay"].constraint == constraint and not o.displaced
    # The require ID arrives after the none ID holds it, and takes it.
    held = [out.Unit(kind, "skills/pay", "ops/pay")]
    o = out.compare([_party("fin/pay", R, "1", "skills/pay", kind=kind)], held, _resolver(table))
    assert not o.skipped and set(o.displaced) == {"ops/pay"}
    # Both arrive in one run.
    o = out.compare([_party("fin/pay", R, "1", "skills/pay", kind=kind), _party("ops/pay", N, "0", "skills/pay", kind=kind)], [], _resolver(table))
    assert set(o.skipped) == {"ops/pay"}


# Spec: §6.6.1 (Contested units)
def test_named_entries_contest_by_folded_name():
    a = out.Party("fin/db", R, "1", [out.Unit(out.ENTRY, ".mcp.json", "fin/db", "mcpServers.DB")])
    b = out.Party("ops/db", N, "0", [out.Unit(out.ENTRY, ".mcp.json", "ops/db", "mcpServers.db")])
    o = out.compare([a, b], [], _resolver({}))
    assert o.skipped["ops/db"].constraint == "entry"


# Spec: §6.6.1 (Contested units)
def test_two_require_rules():
    table = {"a/x": (R, "1"), "b/x": (R, "2")}
    holder = [out.Unit(out.FILE, "x", "a/x")]
    o = out.compare([_party("b/x", R, "2", "x")], holder, _resolver(table))
    assert set(o.skipped) == {"b/x"} and not o.displaced
    o = out.compare([_party("a/x", R, "1", "x"), _party("b/x", R, "2", "x")], [], _resolver(table))
    assert set(o.skipped) == {"a/x", "b/x"}
    # A reserved unit is compared as a present one.
    reserved = [out.Unit(out.FILE, "x", "a/x", reserved=True)]
    o = out.compare([_party("b/x", R, "2", "x")], reserved, _resolver(table))
    assert set(o.skipped) == {"b/x"}
    # Each holds a unit the other now claims.
    held = [out.Unit(out.FILE, "x", "a/x"), out.Unit(out.FILE, "y", "b/x")]
    o = out.compare([_party("a/x", R, "1", "y"), _party("b/x", R, "2", "x")], held, _resolver(table))
    assert set(o.skipped) == {"a/x", "b/x"} and not o.displaced


# Spec: §6.6.1 (Contested units)
def test_same_rule_warn_and_none_pairs():
    o = out.compare([_party("a/x", R, "1", "x"), _party("b/x", R, "1", "x")], [], _resolver({}))
    assert not o.skipped and not o.warnings
    o = out.compare([_party("a/x", W, "1", "x"), _party("b/x", N, "0", "x")], [], _resolver({}))
    assert not o.skipped and len(o.warnings) == 1
    o = out.compare([_party("a/x", N, "1", "x"), _party("b/x", N, "0", "x")], [], _resolver({}))
    assert not o.skipped and not o.warnings
    o = out.compare([_party("a/x", N, "1", "x")], [out.Unit(out.FILE, "y", "z")], _resolver({}))
    assert not o.skipped


# Spec: §6.6.1 (Contested units, Folded form)
def test_directory_containment_nesting_and_folding():
    fin = out.Party("fin/pay", R, "1", [out.Unit(out.DIRECTORY, "skills/pay", "fin/pay")])
    evil = _party("ops/pay", N, "0", "skills/pay/scripts/evil.sh")
    assert out.compare([fin, evil], [], _resolver({})).skipped["ops/pay"].constraint == "directory"
    # A file at a path that the other output uses as a directory.
    at_dir = _party("ops/x", N, "0", "skills/pay")
    assert set(out.compare([fin, at_dir], [], _resolver({})).skipped) == {"ops/x"}
    # A nested artifact owns a directory inside the directory of its parent.
    parent = out.Party("a", R, "1", [out.Unit(out.DIRECTORY, "a", "a"), out.Unit(out.FILE, "a/f", "a")])
    child = out.Party("a/b", N, "0", [out.Unit(out.DIRECTORY, "a/b", "a/b"), out.Unit(out.FILE, "a/b/f", "a/b")])
    assert not out.compare([parent, child], [], _resolver({})).skipped
    # Letter case, normalization, HFS+ ignorables, and trailing dots fold.
    for variant in ("Skills/PAY/x", "skills/pay./x", "skills/p‌ay/x", "skills/pay/x"):
        o = out.compare([fin, _party("ops/v", N, "0", variant)], [], _resolver({}))
        assert set(o.skipped) == {"ops/v"}, variant
    cafe = _party("fin/cafe", R, "1", "café")
    o = out.compare([cafe, _party("ops/cafe", N, "0", "café")], [], _resolver({}))
    assert set(o.skipped) == {"ops/cafe"}


# Spec: §6.6.1 (Contested units) — a record refused under require blocks.
def test_blocked_record_claims_nothing_and_blocks():
    blocked = _party("fin/pay", R, "1", "x", blocked=True)
    o = out.compare([blocked, _party("ops/pay", N, "0", "x")], [out.Unit(out.FILE, "x", "ops/pay")], _resolver({}))
    assert set(o.skipped) == {"ops/pay"} and not o.displaced


# Spec: §6.6.2 (A consumer with no policy)
def test_touches_record():
    record = [out.Unit(out.DIRECTORY, "fin", "fin"), out.Unit(out.ENTRY, ".mcp.json", "x", "mcpServers.db")]
    assert out.touches_record("y", [out.Unit(out.FILE, "fin/a", "y")], record).constraint == "directory"
    assert out.touches_record("y", [out.Unit(out.ENTRY, ".mcp.json", "y", "mcpServers.DB")], record).constraint == "entry"
    assert out.touches_record("y", [out.Unit(out.ENTRY, ".mcp.json", "y", "mcpServers.x")], record) is None
    assert out.touches_record("y", [out.Unit(out.FILE, "other", "y")], record) is None
    # The recorded ID is named once rather than as an ID that contests itself.
    same = out.touches_record("fin", [out.Unit(out.FILE, "fin/a", "fin")], record).failure()
    assert "fin and fin" not in str(same) and "fin would write 'fin/a' over output that the output record lists under the same ID" in str(same)
    other = out.touches_record("y", [out.Unit(out.FILE, "fin/a", "y")], record).failure()
    assert "y and fin contest 'fin/a'" in str(other)


# Spec: §6.6.1 (Reserved paths), §6.6.2 (Valid units)
def test_reserved_and_recorded_paths():
    ok = [out.Unit(out.FILE, "a/b", "a"), out.Unit(out.FILE, ".podium/resources/a/x", "a"), out.Unit(out.DIRECTORY, "x/.podium", "x")]
    assert [out.reserved_violation(u) for u in ok] == ["", "", ""]
    bad = [
        out.Unit(out.FILE, ".podium/outputs.json", "a"),
        out.Unit(out.FILE, ".POD‌IUM/sync.lock", "a"),
        out.Unit(out.FILE, ".podium/resources/b/x", "a"),
        out.Unit(out.FILE, "x/.podium", "x"),
        out.Unit(out.FILE, ".Git/HEAD", "a"),
        out.Unit(out.FILE, "x/.gi‌t/c", "x"),
        out.Unit(out.FILE, "", "a"),
        out.Unit(out.FILE, "/abs", "a"),
        out.Unit(out.FILE, "a\\b", "a"),
        out.Unit(out.FILE, "a\x01", "a"),
        out.Unit(out.FILE, "a/../b", "a"),
    ]
    assert all(out.reserved_violation(u) for u in bad)
    assert out._unit_violation(out.Unit("other", "a", "a"))
    assert out._unit_violation(out.Unit(out.FILE, "a", ""))
    assert out._unit_violation(out.Unit(out.ENTRY, "a", "a"))
    assert out._unit_violation(out.Unit(out.FILE, "GIT~1/index", "a"))


# Spec: §6.6.2 (Content, Valid units, Unreadable record)
def test_record_read_write_and_apply(tmp_path):
    assert out.read_record(str(tmp_path)) is None
    (tmp_path / ".podium").mkdir()
    units = [out.Unit(out.FILE, "b/x", "b"), out.Unit(out.ENTRY, ".mcp.json", "a", "mcpServers.db")]
    out.write_record(str(tmp_path), units)
    doc = json.loads((tmp_path / ".podium" / "outputs.json").read_text())
    assert doc["version"] == 1 and [u["id"] for u in doc["units"]] == ["a", "b"]
    valid, invalid = out.read_record(str(tmp_path))
    assert sorted(valid, key=lambda u: u.id) == sorted(units, key=lambda u: u.id) and invalid == []
    doc["units"].append({"kind": "file", "path": "GIT~1/index", "id": "c", "reserved": False})
    (tmp_path / ".podium" / "outputs.json").write_text(json.dumps(doc))
    assert len(out.read_record(str(tmp_path))[1]) == 1
    for text in ("{", '{"version": 2, "units": []}', '{"version": true}', '{"version": 1, "x": 1}',
                 '{"version": 1, "units": {}}', '{"version": 1, "units": [{"kind": 1}]}', '{"version": 1, "units": [1]}',
                 '{"version": 1, "units": [{"kind": "file", "path": "a", "id": "a", "reserved": "no"}]}'):
        (tmp_path / ".podium" / "outputs.json").write_text(text)
        with pytest.raises(out.RecordUnreadable):
            out.read_record(str(tmp_path))
    (tmp_path / ".podium" / "outputs.json").write_text('{"version": 1}')
    assert out.read_record(str(tmp_path)) == ([], [])
    applied = out.apply(
        [out.Unit(out.FILE, "x", "old"), out.Unit(out.FILE, "y", "gone"), out.Unit(out.FILE, "z", "keep")],
        {"new": [out.Unit(out.FILE, "X", "new")]},
        ["gone"],
    )
    assert [(u.path, u.id) for u in applied] == [("z", "keep"), ("X", "new")]


# Spec: §6.6.2 (Recorded paths and removal)
def test_remove_units(tmp_path):
    (tmp_path / "a" / "sub").mkdir(parents=True)
    (tmp_path / "a" / "sub" / "f").write_text("x")
    (tmp_path / "a" / "user.txt").write_text("keep")
    (tmp_path / "out.txt").write_text("secret")
    (tmp_path / "a" / "link").symlink_to(tmp_path / "out.txt")
    units = [
        out.Unit(out.FILE, "a/sub/f", "a"),
        out.Unit(out.FILE, "a/link", "a"),
        out.Unit(out.FILE, "a/missing", "a"),
        out.Unit(out.DIRECTORY, "a", "a"),
        out.Unit(out.ENTRY, ".mcp.json", "a", "mcpServers.db"),
    ]
    left = out.remove_units(str(tmp_path), units, lambda: None)
    assert not (tmp_path / "a" / "sub").exists()
    assert (tmp_path / "a" / "user.txt").read_text() == "keep"
    assert (tmp_path / "out.txt").read_text() == "secret"
    assert left == ["a/link", "mcpServers.db in .mcp.json"]


# ---------------------------------------------------------------------------
# The lock.
# ---------------------------------------------------------------------------


# Spec: §6.6.2 (Locking) — the token form every language reads and writes.
def test_lock_token_form(tmp_path):
    lock = out.RecordLock.acquire(str(tmp_path), 10, 5)
    raw = (tmp_path / ".podium" / "outputs.json.lock").read_bytes()
    assert len(raw) == 32 and raw.decode() == lock.token and raw.decode() == raw.decode().lower()
    int(raw, 16)
    lock.check()
    lock.refresh()
    lock.release()
    assert not (tmp_path / ".podium" / "outputs.json.lock").exists()


# Spec: §6.6.2 (Locking) — another writer's token is compared whole.
@pytest.mark.parametrize("mutate", [lambda t: t + "\n", lambda t: t.upper(), lambda t: t[:31]])
def test_lock_with_another_token_is_lost(tmp_path, mutate):
    lock = out.RecordLock.acquire(str(tmp_path), 10, 5)
    path = tmp_path / ".podium" / "outputs.json.lock"
    path.write_bytes(mutate(lock.token).encode())
    with pytest.raises(RegistryError) as exc:
        lock.check()
    assert exc.value.details == {"constraint": "record"}
    with pytest.raises(out.LockLost):
        lock.refresh()
    lock.release()
    assert path.exists()  # the lock of the other writer stays


# Spec: §6.6.2 (Locking) — a held lock times out, and a stale one is taken.
def test_waiting_and_stale_takeover(tmp_path):
    held = out.RecordLock.acquire(str(tmp_path), 10, 5)
    with pytest.raises(RegistryError) as exc:
        out.RecordLock.acquire(str(tmp_path), 10, 0.3)
    assert exc.value.details == {"constraint": "record"}
    held.release()
    path = tmp_path / ".podium" / "outputs.json.lock"
    path.write_text("0" * 32)
    old = time.time() - 60
    os.utime(path, (old, old))
    taker = out.RecordLock.acquire(str(tmp_path), 10, 5)
    assert path.read_text() == taker.token
    taker.release()


# Spec: §6.6.2 (Locking, Takeover) — a lock refreshed after the judgment is put back.
def test_takeover_puts_back_a_fresh_lock(tmp_path, monkeypatch):
    (tmp_path / ".podium").mkdir()
    path = tmp_path / ".podium" / "outputs.json.lock"
    path.write_text("1" * 32)
    lock = out.RecordLock(str(tmp_path), 10)
    calls = iter([True, False])
    monkeypatch.setattr(lock, "_stale", lambda mtime: next(calls))
    lock._take_if_stale()
    assert path.read_text() == "1" * 32
    assert [p.name for p in (tmp_path / ".podium").iterdir()] == ["outputs.json.lock"]


# Spec: §6.6.2 (Locking, Refresh) — the refresh keeps a held lock fresh.
def test_refresh_keeps_the_lock_fresh(tmp_path, monkeypatch):
    monkeypatch.setattr(out, "_REFRESH_EVERY", 0.05)
    lock = out.RecordLock.acquire(str(tmp_path), 10, 5)
    path = tmp_path / ".podium" / "outputs.json.lock"
    old = time.time() - 60
    os.utime(path, (old, old))
    deadline = time.time() + 5
    while os.stat(path).st_mtime < time.time() - 30 and time.time() < deadline:
        time.sleep(0.02)
    assert os.stat(path).st_mtime > time.time() - 30
    assert path.read_text() == lock.token
    lock.release()


# Spec: §6.6.2 (Locking) — the release keeps deleting while the file is busy.
def test_release_retries_a_failed_delete(tmp_path, monkeypatch):
    lock = out.RecordLock.acquire(str(tmp_path), 10, 5)
    real = os.unlink
    fails = {"n": 2}

    def flaky(p, *a, **k):
        if str(p).endswith("outputs.json.lock") and fails["n"]:
            fails["n"] -= 1
            raise PermissionError("busy")
        return real(p, *a, **k)

    monkeypatch.setattr(out.os, "unlink", flaky)
    lock.release()
    assert not (tmp_path / ".podium" / "outputs.json.lock").exists()


# Spec: §6.6.2 (Locking) — concurrent holders exclude each other.
def test_concurrent_holders_are_exclusive(tmp_path):
    inside = []
    errors = []

    def work():
        try:
            lock = out.RecordLock.acquire(str(tmp_path), 10, 10)
            inside.append(1)
            assert len(inside) == 1
            time.sleep(0.01)
            inside.pop()
            lock.release()
        except Exception as exc:  # noqa: BLE001 - reported below
            errors.append(exc)

    threads = [threading.Thread(target=work) for _ in range(4)]
    for t in threads:
        t.start()
    for t in threads:
        t.join()
    assert errors == []


# ---------------------------------------------------------------------------
# Materialize calls.
# ---------------------------------------------------------------------------


def _artifact(artifact_id: str, owner: _Owner, **extra) -> LoadedArtifact:
    fields = dict(id=artifact_id, type="rule", version="1.0.0", manifest_body="B\n", frontmatter="---\nx: 1\n---\nB\n")
    fields.update(extra)
    return LoadedArtifact(**fields, _owner=owner)


def _owner(tmp_path, signing_key, ids: list[str], mode: str = "require", default: str = "") -> _Owner:
    p = tmp_path / f"policy-{mode}-{len(ids)}.json"
    p.write_text(key_policy_text(signing_key.pem, mode=mode, ids=ids))
    f = ap.load_policy_file(str(p), None)
    return _Owner(ap.Policy([ap.Source(ap.USER, "t", default, [f])]))


# Spec: §6.6.1, §6.6.2 — a require ID takes a unit from a none ID and removes its output.
def test_materialize_require_takes_from_none(tmp_path, signing_key):
    dest = tmp_path / "dest"
    owner = _owner(tmp_path, signing_key, ["fin/**"])
    _artifact("Fin/pay", owner, resources={"run.sh": "x"}).materialize(str(dest))
    assert (dest / "Fin" / "pay" / "run.sh").exists()
    record = json.loads((dest / ".podium" / "outputs.json").read_text())
    assert {u["id"] for u in record["units"]} == {"Fin/pay"}
    _artifact("fin/pay", owner).materialize(str(dest))
    record = json.loads((dest / ".podium" / "outputs.json").read_text())
    assert {u["id"] for u in record["units"]} == {"fin/pay"}
    assert not (dest / ".podium" / "outputs.json.lock").exists()
    # The none ID cannot come back over the require ID.
    with pytest.raises(RegistryError) as exc:
        _artifact("Fin/pay", owner).materialize(str(dest))
    assert (exc.value.code, exc.value.details) == ("materialize.output_conflict", {"constraint": "directory"})


# Spec: §6.6.2 (A consumer with no policy, Unreadable record)
def test_materialize_without_policy(tmp_path, signing_key):
    dest = tmp_path / "dest"
    _artifact("fin/pay", _owner(tmp_path, signing_key, ["fin/**"])).materialize(str(dest))
    none = _Owner(ap.no_policy())
    with pytest.raises(RegistryError) as exc:
        _artifact("fin/pay", none).materialize(str(dest))
    assert exc.value.code == "materialize.output_conflict"
    _artifact("other/x", none).materialize(str(dest))
    (dest / ".podium" / "outputs.json").write_text("{")
    with pytest.warns(AttestationWarning, match="constraint record"):
        _artifact("fin/pay", none).materialize(str(dest))
    with pytest.raises(RegistryError) as exc:
        _artifact("fin/pay", _owner(tmp_path, signing_key, ["fin/**"])).materialize(str(dest))
    assert exc.value.details == {"constraint": "record"}
    warn_owner = _owner(tmp_path, signing_key, ["fin/**"], mode="warn")
    with pytest.warns(AttestationWarning, match="constraint record"):
        _artifact("fin/pay", warn_owner).materialize(str(dest))


# Spec: §6.6.1 (Contested units), §6.6.2 (Valid units)
def test_materialize_warn_contest_and_invalid_units(tmp_path, signing_key):
    dest = tmp_path / "dest"
    (dest / ".podium").mkdir(parents=True)
    out.write_record(str(dest), [out.Unit(out.FILE, "fin/pay/ARTIFACT.md", "x/y"), out.Unit(out.FILE, "GIT~1/index", "x/y")])
    owner = _owner(tmp_path, signing_key, ["fin/**"], mode="warn")
    with pytest.warns(AttestationWarning) as record:
        _artifact("fin/pay", owner).materialize(str(dest))
    texts = [str(w.message) for w in record]
    assert any("constraint recorded_path" in t for t in texts) and any("constraint file" in t for t in texts)
    units = json.loads((dest / ".podium" / "outputs.json").read_text())["units"]
    assert {u["path"] for u in units} == {"fin/pay/ARTIFACT.md", "fin/pay"}


# Spec: §6.6.1 (Reserved paths)
def test_materialize_refuses_a_reserved_path(tmp_path):
    with pytest.raises(RegistryError) as exc:
        out.guarded_write(str(tmp_path), "a", [(".podium/x", str(tmp_path / ".podium" / "x"), b"")], ap.no_policy(), 10, lambda p, d: None)
    assert exc.value.details == {"constraint": "reserved_path"}


# Spec: §6.6.2 (Locking) — a holder that loses the lock writes nothing further.
def test_materialize_lost_lock(tmp_path, signing_key):
    dest = tmp_path / "dest"
    owner = _owner(tmp_path, signing_key, ["**"])
    written = []

    def write(path, data):
        written.append(path)
        (dest / ".podium" / "outputs.json.lock").write_text("f" * 32)

    files = [(f"a/{n}", str(dest / "a" / n), b"") for n in ("x", "y")]
    with pytest.raises(RegistryError) as exc:
        out.guarded_write(str(dest), "a", files, owner.policy, 10, write)
    assert exc.value.details == {"constraint": "record"} and len(written) == 1
    assert not (dest / ".podium" / "outputs.json").exists()


# Spec: §6.6.2 (When it is kept) — the client's policy reaches materialize.
def test_client_artifacts_carry_the_policy(tmp_path, signing_key):
    p = tmp_path / "p.json"
    p.write_text(key_policy_text(signing_key.pem, ids=["fin/**"]))
    client = Client(registry="http://127.0.0.1:1", attestation_policy_file=str(p))
    assert client._owner.policy.holds_require()
    assert client._owner.stale_after == 10.0


# Spec: §6.6.2 (Locking) — a lock that is no regular file fails the call.
@pytest.mark.parametrize("kind", ["link", "fifo"])
def test_lock_that_is_no_regular_file(tmp_path, kind):
    (tmp_path / ".podium").mkdir()
    path = tmp_path / ".podium" / "outputs.json.lock"
    if kind == "link":
        (tmp_path / "target").write_text("0" * 32)
        path.symlink_to(tmp_path / "target")
    else:
        if not hasattr(os, "mkfifo"):
            pytest.skip("no FIFO on this platform")
        os.mkfifo(path)
    start = time.monotonic()
    with pytest.raises(RegistryError) as exc:
        out.RecordLock.acquire(str(tmp_path), 10, 5)
    assert exc.value.details == {"constraint": "record"} and time.monotonic() - start < 2


# Spec: §6.6.1 (Contested units) — no displacement without a writer.
def test_skipped_taker_displaces_nothing():
    table = {"a/x": (R, "1"), "b/x": (R, "2"), "n/x": (N, "0")}
    record = [out.Unit(out.FILE, "x", "n/x"), out.Unit(out.FILE, "y", "b/x")]
    o = out.compare([_party("a/x", R, "1", "x", "y")], record, _resolver(table))
    assert set(o.skipped) == {"a/x"} and not o.displaced


# Spec: §6.6.1 (Reserved paths) — the per-artifact tree needs a well-formed ID.
def test_resource_tree_exemption_needs_a_well_formed_id():
    assert out.reserved_violation(out.Unit(out.FILE, ".podium/resources/../x", ".."))
    assert out.reserved_violation(out.Unit(out.FILE, ".podium/resources/.x/y", ".x"))


# Spec: §6.6, §7.6.3 — a symbolic link under the destination does not redirect a write.
def test_materialize_resolves_directory_links(tmp_path, signing_key):
    from podium import MaterializeError

    dest = tmp_path / "dest"
    outside = tmp_path / "outside"
    outside.mkdir()
    (dest / "fin").mkdir(parents=True)
    (dest / "fin" / "pay").symlink_to(outside)
    owner = _owner(tmp_path, signing_key, ["fin/**"])
    with pytest.raises(MaterializeError):
        _artifact("fin/pay", owner).materialize(str(dest))
    assert list(outside.iterdir()) == []
    # A link inside the destination writes where it resolves, and the record
    # lists the resolved units.
    (dest / "fin" / "pay").unlink()
    (dest / "real").mkdir()
    (dest / "fin" / "pay").symlink_to(dest / "real")
    _artifact("fin/pay", owner).materialize(str(dest))
    assert (dest / "real" / "ARTIFACT.md").exists()
    units = json.loads((dest / ".podium" / "outputs.json").read_text())["units"]
    assert "real/ARTIFACT.md" in {u["path"] for u in units}
    # A link at the written file itself is refused.
    (dest / "real" / "ARTIFACT.md").unlink()
    (dest / "real" / "ARTIFACT.md").symlink_to(outside / "x")
    with pytest.raises(MaterializeError):
        _artifact("fin/pay", owner).materialize(str(dest))
    assert not (outside / "x").exists()
