"""The §4.7.11 key-based signer algorithms and the timestamp option in podium-py.

``test/vectors/attestation-signers.json`` declares each outcome, and the Go
generator fails when Go reaches another one, so a case that fails here is a
divergence of the SDK from Go.
"""

from __future__ import annotations

import base64
import json
import pathlib

import pytest

from podium import _attest_bundle as ab
from podium import _attest_config as ac
from podium import _attest_policy as ap
from podium import _delivery
from podium._attest_failure import AttestationFailure

VECTORS = pathlib.Path(__file__).parents[3] / "test" / "vectors"
SIGNERS = json.loads((VECTORS / "attestation-signers.json").read_text(encoding="utf-8"))

needs_mldsa = pytest.mark.skipif(not _delivery.mldsa_available(), reason="this runtime does not verify ML-DSA-87 (cryptography 48 with OpenSSL 3.5)")


def _cases(category):
    cases = [c for c in SIGNERS["cases"] if c["category"] == category]
    return pytest.mark.parametrize("case", cases, ids=[c["name"] for c in cases])


# Spec: §4.7.11 (Key-based signers)
@_cases("key")
def test_key_signer_vectors(case):
    if case.get("algorithm") == "ML-DSA-87" and not _delivery.mldsa_available():
        pytest.skip("this runtime does not verify ML-DSA-87 (cryptography 48 with OpenSSL 3.5)")
    signer = ab.Signer(public_key=case["signer"]["public_key"])
    try:
        v = ab.verify_key_signed(case["bundle"].encode(), ab.parse_public_key(signer.public_key))
        v.accepts(signer)
        got = "accepted"
    except ab.BundleRefusal as exc:
        got = exc.reason
    assert got == ("accepted" if case["accepted"] else case["reason"])
    if case["accepted"]:
        assert v.attested_time.strftime("%Y-%m-%dT%H:%M:%SZ") == case["attested_time"]


# Spec: §4.7.11 (Timestamp option, Acceptance conditions)
@_cases("timestamp")
def test_timestamp_option_vectors(case):
    pytest.importorskip("sigstore")
    inst = SIGNERS["instances"][case["instance"]]
    root = ab.Root(json.dumps(SIGNERS["roots"][inst["root"]]).encode())
    try:
        v = ab.verify_certificate_bundle(case["bundle"].encode(), case["instance"], root, inst["timestamp"] == "required")
        v.accepts(ab.Signer(**case["signer"]))
        got = "accepted"
    except ab.BundleRefusal as exc:
        got = exc.reason
    assert got == ("accepted" if case["accepted"] else case["reason"])


def _pem(key) -> str:
    from cryptography.hazmat.primitives import serialization

    return key.public_bytes(serialization.Encoding.PEM, serialization.PublicFormat.SubjectPublicKeyInfo).decode()


# Spec: §4.7.11 (Key-based signers)
def test_public_key_algorithms():
    from cryptography.hazmat.primitives.asymmetric import ec

    p384 = ab.parse_public_key(_pem(ec.generate_private_key(ec.SECP384R1()).public_key()))
    assert p384.algorithm == ab.ALGORITHM_P384 and p384.key is not None
    with pytest.raises(ValueError, match="secp521r1"):
        ab.parse_public_key(_pem(ec.generate_private_key(ec.SECP521R1()).public_key()))


# Spec: §4.7.11 (Key-based signers)
@needs_mldsa
def test_mldsa_public_keys():
    from cryptography.hazmat.primitives.asymmetric import mldsa

    k = ab.parse_public_key(_pem(mldsa.MLDSA87PrivateKey.generate().public_key()))
    assert k.algorithm == ab.ALGORITHM_MLDSA87 and k.key is not None
    for cls, name in ((mldsa.MLDSA44PrivateKey, "ML-DSA-44"), (mldsa.MLDSA65PrivateKey, "ML-DSA-65")):
        with pytest.raises(ValueError, match=name):
            ab.parse_public_key(_pem(cls.generate().public_key()))


def _mldsa_case():
    return next(c for c in SIGNERS["cases"] if c["name"] == "ML-DSA-87 key under the empty context")


# Spec: §4.7.11 (Key-based signers), §7.6.3
def test_mldsa_key_without_runtime(monkeypatch):
    monkeypatch.setattr(_delivery, "mldsa_available", lambda: False)
    case = _mldsa_case()
    key = ab.parse_public_key(case["signer"]["public_key"])
    assert key.key is None and key.algorithm == ab.ALGORITHM_MLDSA87
    with pytest.raises(ab.BundleRefusal) as exc:
        ab.verify_key_signed(case["bundle"].encode(), key)
    assert exc.value.reason == "signature"
    der = base64.b64decode("".join(case["signer"]["public_key"].splitlines()[1:-1]))
    for broken in (der[:-1], der[:-1] + b"\x00\x00", der.replace(b"\x03\x82", b"\x04\x82", 1)):
        pem = "-----BEGIN PUBLIC KEY-----\n" + base64.encodebytes(broken).decode() + "-----END PUBLIC KEY-----\n"
        with pytest.raises(ValueError):
            ab.parse_public_key(pem)


def _policy(mode: str, pem: str) -> ap.Policy:
    text = json.dumps({"version": 1, "rules": [{"ids": ["**"], "mode": mode, "requirements": [{"signers": [{"public_key": pem}]}]}]}).encode()
    doc = ap.parse_policy_document(text)
    f = ap.PolicyFile("mem", doc, {})
    return ap.Policy([ap.Source(ap.USER, "test", files=[f])])


# Spec: §7.6.3, §4.7.11 (Key-based signers)
def test_mldsa_capability_check(monkeypatch):
    pem = _mldsa_case()["signer"]["public_key"]
    monkeypatch.setattr(_delivery, "mldsa_available", lambda: False)
    require, none = _policy("require", pem), _policy("none", pem)
    with pytest.raises(AttestationFailure) as exc:
        ac._check_mldsa(require)
    assert exc.value.code == "config.signature_provider_unavailable"
    assert "cryptography 48" in exc.value.message and "never" not in exc.value.message
    ac._check_mldsa(none)
    monkeypatch.setattr(_delivery, "mldsa_available", lambda: True)
    ac._check_mldsa(require)


# Spec: §4.7.11 (Consumer trust policy, Policy sources)
def test_policy_timestamp_option():
    inst = {"name": "acme", "trusted_root_file": "r.json", "transparency_log": "required", "timestamp": "required"}
    doc = ap.parse_policy_document(json.dumps({"version": 1, "public_good": {"timestamp": "required"}, "instances": [inst], "rules": []}).encode())
    assert doc.public_good_timestamp_required and doc.instances[0].timestamp_required
    doc = ap.parse_policy_document(json.dumps({"version": 1, "public_good": {}, "rules": []}).encode())
    assert not doc.public_good_timestamp_required
    for bad in (
        {"version": 1, "public_good": {"timestamp": "always"}, "rules": []},
        {"version": 1, "public_good": {"timestamps": "required"}, "rules": []},
        {"version": 1, "public_good": "required", "rules": []},
        {"version": 1, "instances": [dict(inst, timestamp="Required")], "rules": []},
    ):
        with pytest.raises(AttestationFailure) as exc:
            ap.parse_policy_document(json.dumps(bad).encode())
        assert exc.value.code == "config.attestation_policy_unavailable"
    user = ap.PolicyFile("u", ap.parse_policy_document(b'{"version":1,"instances":[' + json.dumps(inst).encode() + b'],"rules":[]}'), {})
    repo = ap.PolicyFile("r", ap.parse_policy_document(b'{"version":1,"public_good":{"timestamp":"required"},"rules":[]}'), {})
    assert not user.timestamp_required(ap.PUBLIC_GOOD)
    ap.Policy([ap.Source(ap.USER, "u", files=[user]), ap.Source(ap.REPOSITORY, "r", files=[repo])])
    assert user.timestamp_required(ap.PUBLIC_GOOD) and repo.timestamp_required(ap.PUBLIC_GOOD)
    assert user.timestamp_required("acme") and not repo.timestamp_required("acme")


# Spec: §4.7.11 (Key-based signers)
def test_spki_reading_edges():
    assert ab._spki_algorithm(b"\x04\x00") == ""
    assert ab._spki_algorithm(b"\x30\x03\x02\x01\x00") == ""
    assert ab._spki_algorithm(b"\x30\x81") == ""
    oid = bytes.fromhex("0609608648016503040313")
    alg = b"\x30" + bytes([len(oid)]) + oid
    body = alg + bytes.fromhex("03820a21")
    truncated = b"\x30" + bytes([len(body)]) + body
    assert ab._spki_algorithm(truncated) == "2.16.840.1.101.3.4.3.19"
    pem = "-----BEGIN PUBLIC KEY-----\n" + base64.encodebytes(truncated).decode() + "-----END PUBLIC KEY-----\n"
    with pytest.raises(ValueError, match="DER encoding of an ML-DSA-87 key"):
        ab.parse_public_key(pem)


# Spec: §4.7.11 (Key-based signers: Identifier)
def test_mldsa_key_with_padded_oid(monkeypatch):
    monkeypatch.setattr(_delivery, "mldsa_available", lambda: False)
    der = base64.b64decode("".join(_mldsa_case()["signer"]["public_key"].splitlines()[1:-1]))
    # The last subidentifier of 2.16.840.1.101.3.4.3.19 written as 0x80 0x13.
    padded = bytes.fromhex("30820a33300c060a60864801650304038013") + der[17:]
    assert ab._spki_algorithm(padded) == "2.16.840.1.101.3.4.3.19"
    pem = "-----BEGIN PUBLIC KEY-----\n" + base64.encodebytes(padded).decode() + "-----END PUBLIC KEY-----\n"
    with pytest.raises(ValueError, match="DER encoding of an ML-DSA-87 key"):
        ab.parse_public_key(pem)
