"""The §4.7.11 consumer procedure through the client against a stub registry.

Each test drives ``Client.load_artifact`` or ``Client.load_artifacts`` over
HTTP, with the bundle endpoint ``GET /v1/attestations/{digest}`` served by
the stub, and checks what the client returns, raises, or warns.
"""

from __future__ import annotations

import base64
import json
import os
import pathlib
import warnings

import pytest
from attest_helpers import digest, key_bundle, key_policy_text, statement
from conftest import served

from podium import AttestationWarning, Client, RegistryError
from podium import _attest_check as ac
from podium import _attest_config as acfg
from podium import _attest_record as ar

VECTORS = pathlib.Path(__file__).parents[3] / "test" / "vectors"
BUNDLES = json.loads((VECTORS / "attestation-bundles.json").read_text(encoding="utf-8"))

_RULE_MD = "---\ntype: rule\nversion: 1.0.0\nrule_mode: always\n---\n\nApply.\n"


def _body(artifact_id: str = "team/apply", **extra) -> dict:
    body = {
        "id": artifact_id,
        "type": "rule",
        "version": "1.0.0",
        "content_hash": digest(b"stored"),
        "frontmatter": _RULE_MD,
        "manifest_body": "Apply.\n",
        "resources": {"scripts/run.sh": "echo hi\n"},
    }
    body.update(extra)
    return body


def _signed_digest(body: dict) -> str:
    rec = {k: body.get(k, "") for k in ("id", "version", "type", "sensitivity", "frontmatter", "manifest_body", "skill_raw")}
    rec["resources"] = {p: digest(v.encode()) for p, v in (body.get("resources") or {}).items()}
    (cand,) = ar.package_digest_candidates(rec, bool(body.get("deprecated")), body.get("replaced_by") or "")
    return cand


def _serve_bundle(stub, bundle: bytes) -> str:
    d = digest(bundle)
    stub.routes[f"/v1/attestations/{d}"] = (200, {"bundle": base64.b64encode(bundle).decode()})
    return d


def _policy_file(tmp_path, text: str, name: str = "policy.json") -> str:
    p = tmp_path / name
    p.write_text(text, encoding="utf-8")
    return str(p)


def _client(stub, **kwargs) -> Client:
    return Client(registry=f"http://127.0.0.1:{stub.server_port}", verify_signatures="never", **kwargs)


def _attested(stub, signing_key, body: dict | None = None, subject_name: str = "team/apply@1.0.0") -> dict:
    body = body or _body()
    bundle = key_bundle(signing_key, statement([(subject_name, _signed_digest(body))]))
    d = _serve_bundle(stub, bundle)
    return dict(body, attestations=[{"digest": d}])


def _code(fn) -> tuple[str, str]:
    with pytest.raises(RegistryError) as exc:
        fn()
    return exc.value.code, exc.value.details.get("constraint", "")


# Spec: §4.7.11 (Well-formed requests and records)
def test_malformed_requested_id_is_refused_before_any_request(stub_server):
    client = _client(stub_server)
    assert _code(lambda: client.load_artifact("GIT~1")) == ("materialize.request_mismatch", "id_form")
    assert _code(lambda: client.load_artifacts(["ok/id", "a/../b"])) == ("materialize.request_mismatch", "id_form")
    assert stub_server.requests == []


# Spec: §4.7.11 (Request binding, Well-formed requests and records)
def test_binding_runs_under_mode_none(stub_server):
    stub_server.next_response = served(_body("personal/x"))
    assert _code(lambda: _client(stub_server).load_artifact("finance/close-books")) == ("materialize.request_mismatch", "id")
    stub_server.next_response = served(_body(version="2.0.0"))
    assert _code(lambda: _client(stub_server).load_artifact("team/apply", version="1.x")) == ("materialize.request_mismatch", "version")
    stub_server.next_response = served(_body(resources={"CON": "x"}))
    assert _code(lambda: _client(stub_server).load_artifact("team/apply")) == ("materialize.request_mismatch", "resource_path")
    stub_server.next_response = served(_body())
    art = _client(stub_server).load_artifact("team/apply", version="1.0.0")
    assert art.package_digest == ""


# Spec: §4.7.11 (Attestation check)
def test_require_accepts_a_key_signed_attestation(stub_server, signing_key, tmp_path):
    stub_server.next_response = served(_attested(stub_server, signing_key))
    client = _client(stub_server, attestation_policy_file=_policy_file(tmp_path, key_policy_text(signing_key.pem)))
    art = client.load_artifact("team/apply")
    assert art.package_digest == _signed_digest(_body())
    # The bundle is fetched once and then read from the client's memory.
    client.load_artifact("team/apply")
    assert sum(p.startswith("/v1/attestations/") for p in stub_server.requests) == 1


# Spec: §4.7.11 (Attestation check steps 5, 7, and 10)
def test_require_refuses_and_warn_warns(stub_server, signing_key, tmp_path):
    tampered = _attested(stub_server, signing_key)
    tampered["sensitivity"] = "low"
    for mode, refused in (("require", True), ("warn", False)):
        stub_server.next_response = served(tampered)
        client = _client(stub_server, attestation_policy_file=_policy_file(tmp_path, key_policy_text(signing_key.pem, mode)))
        if refused:
            assert _code(lambda: client.load_artifact("team/apply")) == ("materialize.attestation_mismatch", "subject")
            continue
        with pytest.warns(AttestationWarning, match=r"^team/apply: materialize.attestation_mismatch \(constraint subject\)$"):
            client.load_artifact("team/apply")
    stub_server.next_response = served(_body())
    client = _client(stub_server, attestation_policy="require", attestation_policy_file=_policy_file(tmp_path, key_policy_text(signing_key.pem)))
    assert _code(lambda: client.load_artifact("team/apply")) == ("materialize.attestation_missing", "")


# Spec: §4.7.11 (Attestation check step 8)
def test_bundle_fetch_outcomes_over_http(stub_server, signing_key, tmp_path):
    policy = _policy_file(tmp_path, key_policy_text(signing_key.pem))
    d = "sha256:" + "a" * 64
    path = f"/v1/attestations/{d}"
    for status, payload, want in (
        (404, {}, ("materialize.attestation_missing", "")),
        (503, {}, ("materialize.attestation_missing", "")),
        (403, {}, ("materialize.attestation_invalid", "fetch")),
        (200, {"bundle": 1}, ("materialize.attestation_invalid", "fetch")),
        (200, b"not json", ("materialize.attestation_invalid", "fetch")),
        (200, {"bundle": "a b"}, ("materialize.attestation_invalid", "fetch")),
        (200, {"bundle": base64.b64encode(b"x").decode()}, ("materialize.attestation_invalid", "fetch")),
    ):
        stub_server.routes[path] = (status, payload)
        stub_server.next_response = served(dict(_body(), attestations=[{"digest": d}]))
        assert _code(lambda: _client(stub_server, attestation_policy_file=policy).load_artifact("team/apply")) == want
    os.environ["PODIUM_ATTESTATION_MAX_BYTES"] = "16"
    try:
        stub_server.routes[path] = (200, {"bundle": base64.b64encode(b"x" * 64).decode()})
        stub_server.next_response = served(dict(_body(), attestations=[{"digest": d}]))
        client = _client(stub_server, attestation_policy_file=policy)
        assert _code(lambda: client.load_artifact("team/apply")) == ("materialize.attestation_invalid", "limits")
    finally:
        del os.environ["PODIUM_ATTESTATION_MAX_BYTES"]
    fetch = ac.http_bundle_fetcher("http://127.0.0.1:1", dict, 1 << 20, 1.0)
    with pytest.raises(RegistryError) as exc:
        fetch(d)
    assert exc.value.code == "network.registry_unreachable"


# Spec: §4.7.11 (Batch entries), §7.6.2
def test_batch_binds_entries_and_checks_each(stub_server, signing_key, tmp_path):
    good = served(dict(_attested(stub_server, signing_key, _body(resources=[])), status="ok"))
    other = served(dict(_body("team/other", resources=[]), status="ok"))
    repeated = served(dict(_body("team/x", resources=[]), status="ok"))
    stub_server.next_response = [other, good, repeated, repeated]
    policy = key_policy_text(signing_key.pem, ids=["team/apply"])
    client = _client(stub_server, attestation_policy_file=_policy_file(tmp_path, policy))
    results = client.load_artifacts(["team/apply", "team/x"])
    by = [(r.id, r.status, r.error.details.get("constraint") if r.error else "") for r in results]
    assert by == [
        ("team/other", "error", "batch_entry"),
        ("team/apply", "ok", ""),
        ("team/x", "error", "batch_entry"),
        ("team/x", "error", "batch_entry"),
    ]
    assert results[1].package_digest
    stub_server.next_response = [served(dict(_body(version="2.0.0", resources=[]), status="ok"))]
    (r,) = _client(stub_server).load_artifacts(["team/apply"], version_pins={"team/apply": "1.x"})
    assert (r.status, r.error.details) == ("error", {"constraint": "version"})
    stub_server.next_response = [served(dict(_body(resources=[]), status="ok"))]
    (r,) = _client(stub_server, attestation_policy="require").load_artifacts(["team/apply"])
    assert (r.status, r.error.code) == ("error", "materialize.attestation_untrusted")


# Spec: §4.7.11 (Policy sources), §7.6.3
def test_policy_sources_and_construction_refusals(tmp_path, monkeypatch, signing_key):
    reg = "http://127.0.0.1:1"
    bad = _policy_file(tmp_path, '{"version":1,"rules":[{"ids":["a*b"]}]}', "bad.json")
    for kwargs in (
        {"attestation_policy_file": bad},
        {"attestation_policy_file": str(tmp_path / "missing.json")},
        {"attestation_policy": "strict"},
        {"attestation_policy_file": 3},
    ):
        with pytest.raises(RegistryError) as exc:
            Client(registry=reg, **kwargs)
        assert exc.value.code == "config.attestation_policy_unavailable"
    monkeypatch.setenv("PODIUM_LOCK_STALE_AFTER", "5s")
    with pytest.raises(RegistryError) as exc:
        Client(registry=reg)
    assert exc.value.code == "config.invalid"
    monkeypatch.setenv("PODIUM_LOCK_STALE_AFTER", " 1m30s ")
    assert Client(registry=reg)._attestation.stale_after == 90.0
    monkeypatch.delenv("PODIUM_LOCK_STALE_AFTER")
    for name, value in (("PODIUM_ATTESTATION_MAX_BYTES", "01"), ("PODIUM_ATTESTATION_FETCH_TIMEOUT", "-1s")):
        monkeypatch.setenv(name, value)
        with pytest.raises(RegistryError):
            Client(registry=reg)
        monkeypatch.delenv(name)
    monkeypatch.setenv("PODIUM_ATTESTATION_FETCH_TIMEOUT", "2s")
    monkeypatch.setenv("PODIUM_ATTESTATION_POLICY", "warn")
    monkeypatch.setenv("PODIUM_ATTESTATION_POLICY_FILE", _policy_file(tmp_path, key_policy_text(signing_key.pem)))
    c = Client(registry=reg)
    assert c._attestation.fetch_timeout == 2.0
    assert c._attestation.policy.resolve("x").mode == "require"


# Spec: §7.6.3
def test_logless_instance_is_refused_at_construction(tmp_path):
    root = tmp_path / "github.json"
    root.write_text(json.dumps(BUNDLES["roots"]["github"]), encoding="utf-8")
    policy = {
        "version": 1,
        "instances": [{"name": "github", "trusted_root_file": "github.json"}],
        "rules": [{"ids": ["**"], "mode": "require", "requirements": [{"signers": [
            {"issuer": "https://accounts.acme.com", "identity": "alice@acme.com", "instance": "github"}]}]}],
    }
    path = _policy_file(tmp_path, json.dumps(policy))
    with pytest.raises(RegistryError) as exc:
        Client(registry="http://127.0.0.1:1", attestation_policy_file=path)
    assert exc.value.code == "config.attestation_policy_unavailable"
    assert "'github'" in exc.value.message
    policy["rules"][0]["mode"] = "none"
    policy["rules"][0].pop("requirements")
    Client(registry="http://127.0.0.1:1", attestation_policy_file=_policy_file(tmp_path, json.dumps(policy)))


# Spec: §4.7.11 (Attestation check), §7.6.3
def test_certificate_bundle_through_the_library(stub_server, tmp_path, monkeypatch):
    pytest.importorskip("sigstore")
    case = next(c for c in BUNDLES["cases"] if c["name"] == "valid on a transparency-log instance")
    root = tmp_path / "public-good.json"
    root.write_text(json.dumps(BUNDLES["roots"]["public-good"]), encoding="utf-8")
    monkeypatch.setenv("PODIUM_ATTESTATION_TRUSTED_ROOT_FILE", str(root))
    raw = (case["bundle"] if isinstance(case["bundle"], str) else json.dumps(case["bundle"])).encode()
    d = _serve_bundle(stub_server, raw)
    signer = dict(case["signer"])
    policy = {"version": 1, "rules": [{"ids": ["**"], "mode": "require", "requirements": [{"signers": [signer]}]}]}
    client = _client(stub_server, attestation_policy_file=_policy_file(tmp_path, json.dumps(policy)))
    # The bundle verifies under the signer and lists another subject, so the
    # outcome is a mismatch rather than an invalid or untrusted bundle.
    stub_server.next_response = served(dict(_body(), attestations=[{"digest": d}]))
    assert _code(lambda: client.load_artifact("team/apply")) == ("materialize.attestation_mismatch", "subject")
    other = dict(signer, identity="bob@acme.com")
    policy["rules"][0]["requirements"][0]["signers"] = [other]
    client = _client(stub_server, attestation_policy_file=_policy_file(tmp_path, json.dumps(policy), "p2.json"))
    stub_server.next_response = served(dict(_body(), attestations=[{"digest": d}]))
    assert _code(lambda: client.load_artifact("team/apply")) == ("materialize.attestation_untrusted", "signer")


# Spec: §4.7.11 (Workspace overlay, Well-formed requests and records)
def test_overlay_gate(stub_server, tmp_path, signing_key):
    overlay = tmp_path / "overlay"
    for artifact_id in ("team/apply", "personal/x", "bad/CON"):
        pkg = overlay / artifact_id
        pkg.mkdir(parents=True)
        (pkg / "ARTIFACT.md").write_text(_RULE_MD, encoding="utf-8")
    policy = _policy_file(tmp_path, key_policy_text(signing_key.pem, ids=["team/**"]))
    stub_server.next_response = served(_attested(stub_server, signing_key))
    with pytest.warns(Warning) as record:
        client = _client(stub_server, overlay_path=str(overlay), attestation_policy_file=policy)
        art = client.load_artifact("team/apply")
    texts = [str(w.message) for w in record]
    assert "team/apply: materialize.attestation_untrusted (constraint overlay)" in texts
    assert any("'bad/CON'" in t for t in texts)
    assert art.delivery_hash  # served by the registry under the check
    assert client.load_artifact("personal/x").delivery_hash == ""
    home = pathlib.Path(os.environ["HOME"]) / ".podium"
    home.mkdir()
    (home / "sync.yaml").write_text("defaults:\n  attestation:\n    overlay: allow\n", encoding="utf-8")
    with warnings.catch_warnings():
        warnings.simplefilter("ignore")
        client = _client(stub_server, overlay_path=str(overlay), attestation_policy_file=policy)
        assert client.load_artifact("team/apply").delivery_hash == ""
    (home / "sync.yaml").write_text("defaults:\n  attestation:\n    overlay: deny\n", encoding="utf-8")
    with pytest.warns(AttestationWarning, match="personal/x"):
        stub_server.next_response = served(_body("personal/x"))
        assert _client(stub_server, overlay_path=str(overlay)).load_artifact("personal/x").delivery_hash


# Spec: §4.7.11 (Policy sources), §7.5.2
def test_sync_yaml_sources(tmp_path, monkeypatch, signing_key):
    home = pathlib.Path(os.environ["HOME"])
    (home / ".podium").mkdir()
    (home / "user.json").write_text(key_policy_text(signing_key.pem, mode="", ids=["finance/**"]), encoding="utf-8")
    (home / ".podium" / "sync.yaml").write_text(
        "defaults:\n  registry: http://x\n  attestation:\n    policy: \"require\"\n    policy_file: ../user.json\n"
        "    root_max_age: 2160h\n    pin_signers: true\n    layer_roots:\n      team: sub\n",
        encoding="utf-8",
    )
    ws = tmp_path / "ws"
    (ws / ".podium").mkdir(parents=True)
    (ws / "repo.json").write_text(key_policy_text(signing_key.pem, mode="none", ids=["**"]), encoding="utf-8")
    (ws / ".podium" / "sync.yaml").write_text(
        "defaults:\n  attestation:\n    policy_file: '../repo.json'  # repository rules\n    overlay: allow\n",
        encoding="utf-8",
    )
    monkeypatch.chdir(ws)
    with pytest.warns(RuntimeWarning, match="overlay"):
        s = acfg.resolve(None, None, os.environ, str(ws), str(home))
    finance = s.policy.resolve("finance/pay")
    assert (finance.mode, finance.user_mode) == ("require", "require")
    other = s.policy.resolve("team/x")
    # The repository rule is none, and the user default of require is its floor.
    assert (other.mode, other.user_mode) == ("require", "require")
    assert s.overlay == ""


# Spec: §7.5.2 (defaults.attestation)
@pytest.mark.parametrize(
    "text",
    [
        "defaults:\n  attestation: require\n",
        "defaults:\n  attestation:\n    policy: require\n    policy: warn\n",
        "defaults:\n  attestation:\n    polcy: require\n",
        "defaults:\n  attestation:\n    pin_signers: maybe\n",
        "defaults:\n  attestation:\n    policy: true\n",
        "defaults:\n  attestation:\n    policy: &a require\n",
        "defaults:\n  attestation:\n    policy: \"re\\qquire\"\n",
        "defaults:\n  attestation:\n    policy: 'require\n",
        "defaults:\n  attestation:\n    layer_roots: x\n",
        "defaults:\n  attestation:\n    layer_roots:\n      a: true\n",
        "defaults:\n  attestation:\n    overlay: sometimes\n",
        "defaults:\n  attestation:\n    root_max_age: forever\n",
        "defaults:\n  x: 1\ndefaults:\n  y: 2\n",
        "defaults:\n  attestation:\n    policy require\n",
        "defaults:\n  attestation:\n      policy: warn\n    overlay: deny\n",
        "defaults:\n  attestation:\n    policy: none\n  attestation:\n    policy: warn\n",
        "defaults:\n\tattestation:\n",
    ],
)
def test_malformed_attestation_blocks_refuse(tmp_path, text):
    home = tmp_path / "home"
    (home / ".podium").mkdir(parents=True)
    (home / ".podium" / "sync.yaml").write_text(text, encoding="utf-8")
    with pytest.raises(RegistryError) as exc:
        acfg.resolve(None, None, {}, str(tmp_path), str(home))
    assert exc.value.code == "config.attestation_policy_unavailable"


# Spec: §7.5.2 (defaults.attestation)
def test_attestation_block_forms(tmp_path):
    p = tmp_path / "sync.yaml"
    p.write_text(
        "# c\ndefaults:\n  attestation:\n    policy: \"w\\\"a\\\\rn\"\n    overlay: ~\n    layer_roots: {}\n"
        "    pin_signers: FALSE\nprofiles: {}\n",
        encoding="utf-8",
    )
    assert acfg.read_attestation_block(str(p)) == {"policy": 'w"a\\rn', "layer_roots": {}, "pin_signers": False}
    p.write_text("defaults:\n  registry: x\n", encoding="utf-8")
    assert acfg.read_attestation_block(str(p)) is None
    p.write_text("profiles: {}\n", encoding="utf-8")
    assert acfg.read_attestation_block(str(p)) is None
    p.write_bytes(b"\xff")
    with pytest.raises(acfg.BlockError):
        acfg.read_attestation_block(str(p))
    assert acfg.read_attestation_block(str(tmp_path / "none.yaml")) is None


# Spec: §6.6.2 (Locking), §13.12
@pytest.mark.parametrize("value, seconds", [("10s", 10.0), ("0.5h", 1800.0), ("1h1m1s", 3661.0), ("+15s", 15.0), ("", 10.0)])
def test_durations(value, seconds):
    assert acfg.read_stale_after({"PODIUM_LOCK_STALE_AFTER": value}) == seconds


# Spec: §6.6.2 (Locking)
@pytest.mark.parametrize("value", ["9s", "10", "s", "1x", "-20s", ".s", "0"])
def test_bad_durations(value):
    with pytest.raises(RegistryError):
        acfg.read_stale_after({"PODIUM_LOCK_STALE_AFTER": value})
