"""Run the Go-generated §4.7.10 and §4.7.9 vectors through the SDK decoders.

``test/vectors/delivery-record.json`` declares each case's outcome from the
spec, and the Go generator fails when Go reaches another one, so a case that
fails here is an SDK divergence from Go.
"""

from __future__ import annotations

import base64
import sys

import pytest
from conftest import VECTORS, requires_mldsa

from podium import RecordVersionUnsupported, RegistryError, _delivery

_OK = "ok"
_PUBLIC_KEYS = [base64.b64decode(VECTORS["public_key"])]
_MLDSA_KEYS = [base64.b64decode(VECTORS["mldsa_public_key"])]


def _cases(section):
    return pytest.mark.parametrize("case", VECTORS[section], ids=[c["name"] for c in VECTORS[section]])


def _fetch(fetched, url):
    if url not in fetched:
        raise RegistryError(_delivery.CODE_MISMATCH, f"object store serves no {url}")
    return base64.b64decode(fetched[url])


def _verify_response(body, fetched):
    """Run steps 1 to 7 on a load_artifact body and return the served record."""
    served = _delivery.parse_load_response(body)
    if served.manifest_link is not None:
        doc = _fetch(fetched, served.manifest_link["presigned_url"])
        link = served.manifest_link
        _delivery.check_linked(doc, link["content_hash"], "manifest document", link.get("content_digest", ""))
        _delivery.place_manifest_document(served, doc, _delivery.manifest_body_of(doc))
    for path in sorted(served.links):
        link = served.links[path]
        _delivery.check_linked(
            _fetch(fetched, link["presigned_url"]), link["content_hash"], path, link.get("content_digest", "")
        )
    _delivery.check_delivery(served, _delivery.Verification(_delivery.POLICY_NEVER))
    return served


def _expect_refusal(case, call):
    with pytest.raises(RegistryError) as exc:
        call()
    _check_refusal(case, exc.value)


def _check_refusal(case, err):
    """Assert err carries the case's code and, for a record version refusal,
    the served and implemented versions (§4.7.10 step 2, §6.10)."""
    assert err.code == case["outcome"]
    served = case.get("served")
    assert isinstance(err, RecordVersionUnsupported) == (served is not None)
    if served is not None:
        assert err.details == {"served": served, "implemented": 4}
        assert err.retryable is False
        assert str(err) == (
            f"The registry served delivery record version {served}, which this "
            "release of the Podium client does not implement; update the client."
        )


@_cases("responses")
# Spec: §4.7.10
def test_response_vectors(case):
    body = base64.b64decode(case["body_base64"])
    fetched = case.get("fetched") or {}
    if case["outcome"] != _OK:
        _expect_refusal(case, lambda: _verify_response(body, fetched))
        return
    served = _verify_response(body, fetched)
    assert served.hash == case["served_hash"]
    # Spec: §4.7.10 — the record version and the layer the record frames.
    assert served.record["record_version"] == case["record_version"]
    assert served.record["layer"] == case.get("layer", "")
    # Every vector signature is made with the vector seed, so an ok record
    # also passes the always policy under the vector public key.
    _delivery.check_delivery(served, _delivery.Verification(_delivery.POLICY_ALWAYS, tuple(_PUBLIC_KEYS)))


@_cases("batch")
# Spec: §4.7.10
def test_batch_vectors(case):
    body = base64.b64decode(case["body_base64"])
    if case["outcome"] != _OK:
        _expect_refusal(case, lambda: _delivery.parse_batch_response(body))
        return
    entries = _delivery.parse_batch_response(body)
    assert len(entries) == len(case["entries"])
    for entry, want in zip(entries, case["entries"]):
        if want["outcome"] != _OK:
            if entry.error is None:
                _expect_refusal(
                    want,
                    lambda: _delivery.check_delivery(entry.served, _delivery.Verification(_delivery.POLICY_NEVER)),
                )
            else:
                _check_refusal(want, entry.error)
            continue
        assert entry.error is None, entry.error
        _delivery.check_delivery(entry.served, _delivery.Verification(_delivery.POLICY_NEVER))
        assert entry.served.hash == want["served_hash"]
        assert entry.served.record["record_version"] == want["record_version"]
        assert entry.served.record["layer"] == want.get("layer", "")


@_cases("base64")
# Spec: §4.7.10
def test_base64_vectors(case):
    if case["outcome"] != _OK:
        _expect_refusal(case, lambda: _delivery.decode_base64(case["input"]))
        return
    assert _delivery.decode_base64(case["input"]) == base64.b64decode(case.get("decoded", ""))


@_cases("envelope")
# Spec: §4.7.9
def test_envelope_vectors(case):
    keys = [base64.b64decode(k) for k in case["keys"]]
    if case["outcome"] != _OK:
        _expect_refusal(case, lambda: _delivery.verify_envelope(case["envelope"], case["signed_hash"], keys))
        return
    assert _delivery.verify_envelope(case["envelope"], case["signed_hash"], keys) == case["key_id"]


@_cases("manifest_body")
# Spec: §4.7.10
def test_manifest_body_vectors(case):
    doc = base64.b64decode(case["document_base64"])
    assert _delivery.manifest_body_of(doc) == base64.b64decode(case["body_base64"])


@_cases("verify_key_list")
# Spec: §4.7.9
def test_verify_key_list_vectors(case):
    if case["outcome"] != _OK:
        _expect_refusal(case, lambda: _delivery.parse_verify_key_list(case["input"]))
        return
    keys = _delivery.parse_verify_key_list(case["input"])
    assert [base64.b64encode(k).decode() for k in keys] == case["keys"]


@_cases("key_file")
# Spec: §4.7.9
def test_key_file_vectors(case):
    if case["outcome"] != _OK:
        _expect_refusal(case, lambda: _delivery.parse_key_file(case["input"]))
        return
    keys = _delivery.parse_key_file(case["input"])
    assert [base64.b64encode(k).decode() for k in keys] == case["keys"]


# ---------------------------------------------------------------------------
# Record version 4 and ML-DSA-87 (§4.7.9, §4.7.10).
# ---------------------------------------------------------------------------


def _check_v4_served(served, want):
    assert served.hash == want["served_hash"]
    assert served.record["record_version"] == want["record_version"] == _delivery.RECORD_V4
    assert served.record["layer"] == want.get("layer", "")


@_cases("responses_v4")
# Spec: §4.7.10 — a version 4 record is the version 3 serialization under the
# version 4 tag, so a body that claims one version under the other's hash, or
# whose layer or content digest changed after hashing, is refused.
def test_response_v4_vectors(case):
    body = base64.b64decode(case["body_base64"])
    if case["outcome"] != _OK:
        _expect_refusal(case, lambda: _verify_response(body, {}))
        return
    _check_v4_served(_verify_response(body, {}), case)


@pytest.mark.parametrize(
    "case",
    [c for c in VECTORS["responses_v4"] if c["outcome"] == _OK],
    ids=[c["name"] for c in VECTORS["responses_v4"] if c["outcome"] == _OK],
)
@requires_mldsa
# Spec: §4.7.10 (Delivery signature envelope) — every ok version 4 vector
# carries an ML-DSA-87 delivery signature under podium/delivery/v1, which
# verifies under the ML-DSA-87 key and under no Ed25519 key of the set.
def test_response_v4_vectors_verify_under_the_mldsa_key(case):
    served = _verify_response(base64.b64decode(case["body_base64"]), {})
    _delivery.check_delivery(
        served, _delivery.Verification(_delivery.POLICY_ALWAYS, tuple(_PUBLIC_KEYS + _MLDSA_KEYS))
    )
    with pytest.raises(RegistryError) as exc:
        _delivery.check_delivery(served, _delivery.Verification(_delivery.POLICY_ALWAYS, tuple(_PUBLIC_KEYS)))
    assert exc.value.code == _delivery.CODE_SIGNATURE_INVALID


@_cases("batch_v4")
# Spec: §4.7.10, §7.6.2
def test_batch_v4_vectors(case):
    entries = _delivery.parse_batch_response(base64.b64decode(case["body_base64"]))
    assert len(entries) == len(case["entries"])
    for entry, want in zip(entries, case["entries"]):
        if want["outcome"] != _OK:
            _expect_refusal(
                want, lambda: _delivery.check_delivery(entry.served, _delivery.Verification(_delivery.POLICY_NEVER))
            )
            continue
        assert entry.error is None, entry.error
        _delivery.check_delivery(entry.served, _delivery.Verification(_delivery.POLICY_NEVER))
        _check_v4_served(entry.served, want)
        if _delivery.mldsa_available():
            _delivery.check_delivery(entry.served, _delivery.Verification(_delivery.POLICY_ALWAYS, tuple(_MLDSA_KEYS)))


def _needs_mldsa(case) -> bool:
    return any(len(base64.b64decode(k)) == 2592 for k in case["keys"])


@_cases("envelope_mldsa")
# Spec: §4.7.9 — an ML-DSA-87 envelope verifies under its purpose's context
# only, and under no Ed25519 key.
def test_envelope_mldsa_vectors(case):
    if _needs_mldsa(case) and not _delivery.mldsa_available():
        pytest.skip("ML-DSA-87 needs cryptography 48 or later with OpenSSL 3.5 or later")
    keys = [base64.b64decode(k) for k in case["keys"]]
    context = case["context"].encode()
    verify = lambda: _delivery.verify_envelope(case["envelope"], case["signed_hash"], keys, context)  # noqa: E731
    if case["outcome"] != _OK:
        _expect_refusal(case, verify)
        return
    assert verify() == case["key_id"]


@_cases("verify_key_list_mldsa")
# Spec: §4.7.9 (Key formats) — a key list holds keys of either algorithm, told
# apart by length, and a seed in place of a public key reads as Ed25519.
def test_verify_key_list_mldsa_vectors(case):
    if case["outcome"] != _OK:
        _expect_refusal(case, lambda: _delivery.parse_verify_key_list(case["input"]))
        return
    keys = _delivery.parse_verify_key_list(case["input"])
    assert [base64.b64encode(k).decode() for k in keys] == case["keys"]


@_cases("key_file_mldsa")
# Spec: §4.7.9 (Key formats) — an ML-DSA-87 seed on the private: line must
# derive the public: key.
def test_key_file_mldsa_vectors(case):
    seed = "private: AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8=\n"
    if case["input"].startswith(seed) and not _delivery.mldsa_available():
        pytest.skip("deriving an ML-DSA-87 key from its seed needs cryptography 48 or later with OpenSSL 3.5 or later")
    if case["outcome"] != _OK:
        _expect_refusal(case, lambda: _delivery.parse_key_file(case["input"]))
        return
    keys = _delivery.parse_key_file(case["input"])
    assert [base64.b64encode(k).decode() for k in keys] == case["keys"]


# Spec: §7.6.3, §4.7.9 (Key formats) — a key file whose private: line holds an
# ML-DSA-87 seed, read on a runtime whose cryptography has no mldsa module at
# all (releases before 47), refuses with config.signature_provider_unavailable
# naming the runtime requirement rather than raising ImportError.
def test_key_file_mldsa_seed_without_the_mldsa_module(monkeypatch):
    seed = base64.b64encode(bytes(range(32))).decode()
    public = base64.b64encode(bytes(2592)).decode()
    from cryptography.hazmat.primitives import asymmetric

    # Both are needed: an earlier import leaves mldsa as an attribute of the
    # package, which "from ... import mldsa" reads before sys.modules.
    monkeypatch.delattr(asymmetric, "mldsa", raising=False)
    monkeypatch.setitem(sys.modules, "cryptography.hazmat.primitives.asymmetric.mldsa", None)
    _delivery._mldsa_runtime.cache_clear()
    try:
        with pytest.raises(RegistryError) as exc:
            _delivery.parse_key_file(f"private: {seed}\npublic: {public}\n")
    finally:
        _delivery._mldsa_runtime.cache_clear()
    assert exc.value.code == "config.signature_provider_unavailable"
    assert "cryptography 48" in exc.value.message
