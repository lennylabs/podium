"""Helpers that build key-signed bundles and policy files for the tests.

A key-signed bundle is a Sigstore bundle of version 0.3 whose verification
material is a public key hint and whose DSSE envelope carries one ECDSA
P-256 signature over the pre-authentication encoding of an in-toto
statement, which is what ``cosign attest-blob --key`` writes (§4.7.11
Key-based signers).
"""

from __future__ import annotations

import base64
import hashlib
import json
from typing import Any

from cryptography.hazmat.primitives import hashes, serialization
from cryptography.hazmat.primitives.asymmetric import ec

MEDIA_TYPE = "application/vnd.dev.sigstore.bundle.v0.3+json"
PREDICATE = "https://lennylabs.github.io/podium/attestation/subjects/v1"


class SigningKey:
    """An ECDSA P-256 key with its PEM public key."""

    def __init__(self) -> None:
        self.key = ec.generate_private_key(ec.SECP256R1())
        self.pem = (
            self.key.public_key()
            .public_bytes(serialization.Encoding.PEM, serialization.PublicFormat.SubjectPublicKeyInfo)
            .decode()
        )

    def sign(self, data: bytes) -> bytes:
        return self.key.sign(data, ec.ECDSA(hashes.SHA256()))


def statement(subjects: list[tuple[str, str]], predicate_type: str = PREDICATE) -> dict[str, Any]:
    return {
        "_type": "https://in-toto.io/Statement/v1",
        "subject": [{"name": n, "digest": {"sha256": d.removeprefix("sha256:")}} for n, d in subjects],
        "predicateType": predicate_type,
        "predicate": {},
    }


def key_bundle(key: SigningKey, stmt: dict[str, Any] | bytes, **material: Any) -> bytes:
    """Return a key-signed bundle of stmt, with extra verification material."""
    payload = stmt if isinstance(stmt, bytes) else json.dumps(stmt).encode()
    ptype = b"application/vnd.in-toto+json"
    pae = b"DSSEv1 %d %s %d %s" % (len(ptype), ptype, len(payload), payload)
    doc = {
        "mediaType": MEDIA_TYPE,
        "verificationMaterial": dict({"publicKey": {"hint": "a-hint"}}, **material),
        "dsseEnvelope": {
            "payload": base64.b64encode(payload).decode(),
            "payloadType": ptype.decode(),
            "signatures": [{"sig": base64.b64encode(key.sign(pae)).decode(), "keyid": "other"}],
        },
    }
    return json.dumps(doc).encode()


def digest(raw: bytes) -> str:
    return "sha256:" + hashlib.sha256(raw).hexdigest()


def key_policy_text(pem: str, mode: str = "require", ids: list[str] | None = None, **rule: Any) -> str:
    r: dict[str, Any] = {"ids": ids or ["**"], "requirements": [{"signers": [{"public_key": pem}]}]}
    if mode:
        r["mode"] = mode
    r.update(rule)
    return json.dumps({"version": 1, "rules": [r]})
