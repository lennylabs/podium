"""ML-DSA-87 verification keys and delivery record version 4 in the client.

Every case reaches the client through HTTP or its constructor. A case that
makes or verifies an ML-DSA-87 signature is skipped, with the reason in the
summary, on a runtime whose ``cryptography`` lacks ML-DSA-87; the refusal of
such a runtime is tested on every runtime by simulating it.

Spec: §4.7.9 (Key formats), §4.7.10 (Record version 4, Delivery signature
envelope, Record version changes), §7.6.3
"""

from __future__ import annotations

import base64
import json
import os
import pathlib

import pytest
from conftest import (
    MLDSA_VECTOR_PUBLIC_KEY,
    MLDSA_VECTOR_SEED,
    VECTOR_PUBLIC_KEY,
    VECTOR_SEED,
    digest,
    digest384,
    mldsa_sign_envelope,
    requires_mldsa,
    served,
)

from podium import Client, RegistryError, _delivery

UNAVAILABLE = "config.signature_provider_unavailable"
SIGNATURE_INVALID = "materialize.signature_invalid"
_REVISION = "2025-06-01T12:34:56.789012Z"
_BOTH_KEYS = f"{MLDSA_VECTOR_PUBLIC_KEY},{VECTOR_PUBLIC_KEY}"


def _rule(name: str = "acme/rule", record: int = 4, layer: str = "team-finance", **extra) -> dict:
    body = {
        "id": name,
        "type": "rule",
        "version": "1.0.0",
        "content_hash": digest(b"stored " + name.encode()),
        "content_digest": digest384(b"stored " + name.encode()),
        "sensitivity": "internal",
        "artifact_revision": _REVISION,
        "frontmatter": f"---\nname: {name}\n---\nBody.\n",
        "manifest_body": "Body.\n",
        "delivery_record": record,
        "layer": layer,
    }
    body.update(extra)
    return body


def _client(stub, **kwargs) -> Client:
    return Client(registry=f"http://127.0.0.1:{stub.server_port}", **kwargs)


def _raises(code: str, call) -> RegistryError:
    with pytest.raises(RegistryError) as exc:
        call()
    assert exc.value.code == code, exc.value
    return exc.value


@pytest.fixture
def incapable_runtime(monkeypatch):
    """Simulate a runtime whose cryptography does not verify ML-DSA-87."""
    monkeypatch.setattr(_delivery, "_mldsa_runtime", lambda: None)


def _key_file(text: str) -> pathlib.Path:
    path = pathlib.Path(os.environ["HOME"]) / ".podium" / "standalone" / "registry-signing.key"
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(text, encoding="utf-8")
    return path


# ---------------------------------------------------------------------------
# The runtime check.
# ---------------------------------------------------------------------------


def _assert_runtime_message(err: RegistryError) -> None:
    assert "cryptography 48 or later" in err.message
    assert "OpenSSL 3.5 or later" in err.message
    # Spec: §7.6.3 — the message offers no policy as a remedy.
    assert "never" not in err.message
    assert "PODIUM_VERIFY_SIGNATURES" not in err.message


# Spec: §7.6.3 — a key list that holds an ML-DSA-87 key on a runtime without
# ML-DSA-87 verification fails construction, before any registry request,
# with config.signature_provider_unavailable naming the runtime requirement.
# Matrix: §6.10 (config.signature_provider_unavailable)
@pytest.mark.parametrize("keys", [MLDSA_VECTOR_PUBLIC_KEY, _BOTH_KEYS], ids=["ML-DSA-87 alone", "with Ed25519"])
def test_mldsa_key_on_an_incapable_runtime_refuses_construction(incapable_runtime, stub_server, keys):
    err = _raises(UNAVAILABLE, lambda: _client(stub_server, verify_keys=keys))
    assert err.message.startswith("verify_keys: ")
    _assert_runtime_message(err)
    assert stub_server.requests == []


# Spec: §7.6.3 — the variable and the key file reach the same check, and the
# message names the source.
def test_mldsa_key_from_the_variable_on_an_incapable_runtime(incapable_runtime, monkeypatch):
    monkeypatch.setenv("PODIUM_SIGNATURE_VERIFY_KEY", MLDSA_VECTOR_PUBLIC_KEY)
    err = _raises(UNAVAILABLE, lambda: Client(registry="http://127.0.0.1:1"))
    assert err.message.startswith("PODIUM_SIGNATURE_VERIFY_KEY: ")
    _assert_runtime_message(err)


def test_mldsa_key_file_on_an_incapable_runtime(incapable_runtime):
    path = _key_file(f"public: {MLDSA_VECTOR_PUBLIC_KEY}\nverify: {VECTOR_PUBLIC_KEY}\n")
    err = _raises(UNAVAILABLE, lambda: Client(registry="http://127.0.0.1:1"))
    _assert_runtime_message(err)
    assert str(path) in err.message


# Spec: §4.7.9 (Key formats), §7.6.3 — a seed on the private: line is checked
# against the public: line, which needs ML-DSA-87; an incapable runtime
# refuses with the runtime message and names the key file.
def test_mldsa_seed_in_the_key_file_on_an_incapable_runtime(incapable_runtime):
    seed = base64.b64encode(MLDSA_VECTOR_SEED).decode()
    path = _key_file(f"private: {seed}\npublic: {MLDSA_VECTOR_PUBLIC_KEY}\n")
    err = _raises(UNAVAILABLE, lambda: Client(registry="http://127.0.0.1:1"))
    assert str(path) in err.message
    _assert_runtime_message(err)


# Spec: §7.6.3 — an Ed25519 key set needs no ML-DSA-87 runtime, and the never
# policy resolves no key at all.
def test_ed25519_keys_and_never_need_no_mldsa_runtime(incapable_runtime, monkeypatch):
    assert Client(registry="http://127.0.0.1:1", verify_keys=VECTOR_PUBLIC_KEY).verify_signatures == "always"
    monkeypatch.setenv("PODIUM_SIGNATURE_VERIFY_KEY", MLDSA_VECTOR_PUBLIC_KEY)
    assert Client(registry="http://127.0.0.1:1", verify_signatures="never").verify_signatures == "never"


# Spec: §7.6.3 — on a runtime that lacks ML-DSA-87, the real check refuses.
@pytest.mark.skipif(_delivery.mldsa_available(), reason="this runtime verifies ML-DSA-87")
def test_this_runtime_refuses_an_mldsa_key():
    err = _raises(UNAVAILABLE, lambda: Client(registry="http://127.0.0.1:1", verify_keys=MLDSA_VECTOR_PUBLIC_KEY))
    _assert_runtime_message(err)


# Spec: §7.6.3 — on a runtime that provides ML-DSA-87 the check passes, and a
# runtime that ignored the context string would not.
@requires_mldsa
def test_this_runtime_verifies_mldsa_with_a_context():
    client = Client(registry="http://127.0.0.1:1", verify_keys=_BOTH_KEYS)
    assert client.verify_signatures == "always"


# ---------------------------------------------------------------------------
# Record version 4.
# ---------------------------------------------------------------------------


# Spec: §4.7.10 (Record version 4, Delivery signature envelope) — a version 4
# record verifies under the ML-DSA-87 key, the client reports version 4, and
# the layer the record frames is attested.
@requires_mldsa
def test_version_4_load_verifies_under_the_mldsa_key(stub_server):
    stub_server.next_response = served(_rule(), sign_with_mldsa=MLDSA_VECTOR_SEED)
    art = _client(stub_server, verify_keys=_BOTH_KEYS).load_artifact("acme/rule", layer="team-finance")
    headers = {k.lower(): v for k, v in stub_server.last_headers.items()}
    assert headers["x-podium-delivery-record"] == "4"
    assert art.delivery_record == 4
    assert art.layer == "team-finance"


# Spec: §4.7.10 (Record version changes), §4.7.11 (Request binding) — every
# version 3 rule applies to version 4: a version 4 record of a layer other
# than the one the request names is refused with the constraint layer.
# Matrix: §6.10 (materialize.request_mismatch)
def test_version_4_record_of_a_substituted_layer_is_refused(stub_server):
    stub_server.next_response = served(_rule(layer="alice-personal"))
    err = _raises("materialize.request_mismatch", lambda: _client(stub_server).load_artifact("acme/rule", layer="team-finance"))
    assert err.details == {"constraint": "layer"}


# Spec: §4.7.10 (Layer verification setting) — a version 4 record frames a
# layer, so the setting accepts it as it accepts version 3.
def test_version_4_record_passes_layer_verification(stub_server):
    stub_server.next_response = served(_rule())
    art = _client(stub_server, require_layer_verification=True).load_artifact("acme/rule")
    assert art.delivery_record == 4 and art.layer == "team-finance"


# Spec: §4.7.10 step 7 — a layer member rewritten after signing no longer
# reproduces the delivery hash.
def test_version_4_layer_rewritten_after_hashing_is_refused(stub_server):
    body = served(_rule())
    body["layer"] = "alice-personal"
    stub_server.next_response = body
    _raises("materialize.content_hash_mismatch", lambda: _client(stub_server).load_artifact("acme/rule"))


# Spec: §4.7.10 (Delivery signature envelope) — a version 4 record whose
# envelope carries an Ed25519 signature is refused, even under a key set that
# holds that Ed25519 key.
@requires_mldsa
def test_version_4_record_with_an_ed25519_signature_is_refused(stub_server):
    stub_server.next_response = served(_rule(), sign_with=VECTOR_SEED)
    client = _client(stub_server, verify_keys=_BOTH_KEYS)
    _raises(SIGNATURE_INVALID, lambda: client.load_artifact("acme/rule"))


# Spec: §4.7.10 (Delivery signature envelope) — a version 3 record whose
# envelope carries an ML-DSA-87 signature is refused.
@requires_mldsa
def test_version_3_record_with_an_mldsa_signature_is_refused(stub_server):
    stub_server.next_response = served(_rule(record=3), sign_with_mldsa=MLDSA_VECTOR_SEED)
    client = _client(stub_server, verify_keys=_BOTH_KEYS)
    _raises(SIGNATURE_INVALID, lambda: client.load_artifact("acme/rule"))


# Spec: §4.7.10 (Record version changes) — the key set is the version 4
# floor: a set that holds no Ed25519 key refuses a version 3 record, and a set
# that holds no ML-DSA-87 key refuses a version 4 record.
@requires_mldsa
def test_key_set_without_ed25519_refuses_version_3(stub_server):
    stub_server.next_response = served(_rule(record=3), sign_with=VECTOR_SEED)
    client = _client(stub_server, verify_keys=MLDSA_VECTOR_PUBLIC_KEY)
    err = _raises(SIGNATURE_INVALID, lambda: client.load_artifact("acme/rule"))
    assert "holds no Ed25519 key" in err.message


def test_key_set_without_mldsa_refuses_version_4(stub_server):
    # The client refuses before it decodes the envelope, so any value serves.
    stub_server.next_response = dict(served(_rule()), delivery_signature="{}")
    client = _client(stub_server, verify_keys=VECTOR_PUBLIC_KEY)
    err = _raises(SIGNATURE_INVALID, lambda: client.load_artifact("acme/rule"))
    assert "holds no ML-DSA-87 key" in err.message


# Spec: §4.7.10, §7.6.2 — version 4 batch entries verify per entry under the
# ML-DSA-87 key, and the batch body names version 4.
@requires_mldsa
def test_version_4_batch_entries_verify(stub_server):
    stub_server.next_response = [
        served({**_rule("a"), "status": "ok"}, sign_with_mldsa=MLDSA_VECTOR_SEED),
        served({**_rule("b"), "status": "ok"}, sign_with_mldsa=bytes(range(32, 64))),
    ]
    out = _client(stub_server, verify_keys=MLDSA_VECTOR_PUBLIC_KEY).load_artifacts(["a", "b"])
    assert [r.status for r in out] == ["ok", "error"]
    assert out[0].delivery_record == 4
    assert out[1].error.code == SIGNATURE_INVALID
    assert json.loads(stub_server.last_body)["delivery_record"] == 4


# Spec: §4.7.9 — an ML-DSA-87 envelope made under another purpose's context
# does not verify as a delivery signature.
@requires_mldsa
def test_version_4_signature_under_the_artifact_context_is_refused(stub_server):
    body = served(_rule())
    body["delivery_signature"] = mldsa_sign_envelope(MLDSA_VECTOR_SEED, body["delivery_hash"], _delivery.CONTEXT_ARTIFACT)
    stub_server.next_response = body
    _raises(SIGNATURE_INVALID, lambda: _client(stub_server, verify_keys=MLDSA_VECTOR_PUBLIC_KEY).load_artifact("acme/rule"))


# Spec: §4.7.9 (Key formats) — a key file whose ML-DSA-87 seed derives its
# public: line resolves, and its keys verify a version 4 record.
@requires_mldsa
def test_mldsa_key_file_verifies_a_version_4_record(stub_server):
    seed = base64.b64encode(MLDSA_VECTOR_SEED).decode()
    _key_file(f"private: {seed}\npublic: {MLDSA_VECTOR_PUBLIC_KEY}\nverify: {VECTOR_PUBLIC_KEY}\n")
    stub_server.next_response = served(_rule(), sign_with_mldsa=MLDSA_VECTOR_SEED)
    art = _client(stub_server).load_artifact("acme/rule")
    assert art.delivery_record == 4
