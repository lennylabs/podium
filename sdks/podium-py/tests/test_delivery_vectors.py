"""Run the Go-generated §4.7.10 and §4.7.9 vectors through the SDK decoders.

``test/vectors/delivery-record.json`` declares each case's outcome from the
spec, and the Go generator fails when Go reaches another one, so a case that
fails here is an SDK divergence from Go.
"""

from __future__ import annotations

import base64

import pytest
from conftest import VECTORS

from podium import RecordVersionUnsupported, RegistryError, _delivery

_OK = "ok"
_PUBLIC_KEYS = [base64.b64decode(VECTORS["public_key"])]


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
        assert err.details == {"served": served, "implemented": 3}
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
