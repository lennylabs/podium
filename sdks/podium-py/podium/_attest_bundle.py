"""Author attestation bundles: parsing, verification, and the signer comparison.

Spec: §4.7.11 (Bundle format, Acceptance conditions, Log entries, Identity
comparison, Certificate fields, Key-based signers, Refusal reasons)

A certificate bundle is verified by ``sigstore``, the Sigstore project's
Python library, which the ``podium-sdk[attest]`` extra installs. Podium code
runs the checks the spec assigns to every implementation before the library
runs: the media type, the DSSE envelope, the statement, the reserved subject
names, the count of log entries, the form of the log entry, and the validity
window of the log key. The library verifies the chain, the time, the signed
certificate timestamp, the log entry, and the signature. It receives a policy
object that makes no decision, and Podium code compares the issuer, the
identity, and the binding members on the leaf certificate that the library
verified, read from the raw extension values. The library's own identity
policy differs from the spec: it reads the older Issuer extension and matches
an OtherName.

A key-signed bundle carries no certificate and no log entry, which the
library's bundle model refuses, so Podium code verifies its one DSSE
signature with the ECDSA P-256, ECDSA P-384, and ML-DSA-87 primitives of
``cryptography``, by the algorithm of the signer's key.

Every refusal raises ``BundleRefusal`` with one §4.7.11 refusal reason. A
reason that the library reports at another step than the Go verifier is the
library's own (§4.7.11 permits a library-specific refusal reason), and
whether a bundle is accepted is the same in every implementation.
"""

from __future__ import annotations

import base64
import binascii
import hashlib
import json
import re
import urllib.parse
from dataclasses import dataclass, field
from datetime import datetime, timezone
from collections.abc import Mapping
from typing import Any

from . import _delivery
from ._errors import RegistryError

MEDIA_TYPES = (
    "application/vnd.dev.sigstore.bundle.v0.3+json",
    "application/vnd.dev.sigstore.bundle+json;version=0.3",
)
IN_TOTO_PAYLOAD_TYPE = "application/vnd.in-toto+json"
IN_TOTO_STATEMENT_V1 = "https://in-toto.io/Statement/v1"
SIGNED_AT_PREFIX = ".podium/signed-at/"
_LAYER_SUBJECT = ".podium/layer"
_MAX_SIGNED_TIME_DIGITS = 11

# The §4.7.11 refusal reasons, in the order the spec lists them.
REASONS = (
    "parse",
    "media_type",
    "payload",
    "reserved_subject",
    "timestamp_condition",
    "time",
    "chain",
    "certificate_timestamp",
    "log_entry",
    "signature",
    "issuer",
    "identity",
    "source_binding",
    "ref_binding",
    "predicate_type",
)

# Fulcio extensions read by exact OID (§4.7.11 Certificate fields).
OID_ISSUER_V2 = "1.3.6.1.4.1.57264.1.8"
OID_SUBJECT_ALT_NAME = "2.5.29.17"
_BINDING_OIDS = {
    "source_repository": "1.3.6.1.4.1.57264.1.12",
    "source_repository_digest": "1.3.6.1.4.1.57264.1.13",
    "source_repository_ref": "1.3.6.1.4.1.57264.1.14",
    "source_repository_id": "1.3.6.1.4.1.57264.1.15",
    "source_repository_owner": "1.3.6.1.4.1.57264.1.16",
    "source_repository_owner_id": "1.3.6.1.4.1.57264.1.17",
}
_SOURCE_MEMBERS = (
    "source_repository",
    "source_repository_owner",
    "source_repository_id",
    "source_repository_owner_id",
)

_EXTRA_HINT = "install the podium-sdk[attest] extra (pip install 'podium-sdk[attest]')"


class BundleRefusal(Exception):
    """A refused bundle: ``reason`` is one value of ``REASONS``.

    The message is Podium's own text and carries no bundle text.
    """

    def __init__(self, reason: str, detail: str) -> None:
        super().__init__(f"attestation bundle refused: {reason}: {detail}")
        self.reason = reason


def later_reason(a: str, b: str) -> str:
    """Return whichever of a and b comes later in the §4.7.11 list.

    A value outside the list ranks before every listed value.
    """

    def rank(r: str) -> int:
        return REASONS.index(r) if r in REASONS else -1

    return b if rank(b) > rank(a) else a


# ---------------------------------------------------------------------------
# JSON helpers.
# ---------------------------------------------------------------------------


def _decode_object(raw: bytes, reason: str, what: str) -> dict[str, Any]:
    """Apply the §4.7.10 JSON rule to raw and return its top-level object."""
    try:
        value = _delivery.decode_json_text(raw)
    except RegistryError as exc:
        raise BundleRefusal(reason, f"{what} fails the JSON rule") from exc
    if not isinstance(value, dict):
        raise BundleRefusal(reason, f"{what} is not a JSON object")
    return value


def _has_duplicate_member(raw: bytes) -> bool:
    found = False

    def hook(pairs):
        nonlocal found
        names = [k for k, _ in pairs]
        found = found or len(names) != len(set(names))
        return {}

    try:
        json.loads(raw, object_pairs_hook=hook)
    except ValueError:
        return True
    return found


def _member(obj: Any, camel: str) -> Any:
    """Read a protobuf JSON member under its JSON name or its field name.

    The protobuf JSON mapping accepts either spelling, so a member that
    carries both is refused as a bundle that does not parse.
    """
    if not isinstance(obj, dict):
        return None
    snake = re.sub(r"(?<!^)([A-Z])", r"_\1", camel).lower()
    if camel != snake and camel in obj and snake in obj:
        raise BundleRefusal("parse", f"the member {camel} is given twice")
    return obj.get(camel, obj.get(snake))


def _b64(value: Any, reason: str, what: str) -> bytes:
    """Decode a protobuf JSON bytes value: standard or URL-safe base64, padded or not."""
    if not isinstance(value, str):
        raise BundleRefusal(reason, f"{what} is not a base64 string")
    s = value.replace("-", "+").replace("_", "/")
    s += "=" * (-len(s) % 4)
    try:
        return base64.b64decode(s, validate=True)
    except (binascii.Error, ValueError) as exc:
        raise BundleRefusal(reason, f"{what} is not base64") from exc


def _string(value: Any) -> str | None:
    return value if isinstance(value, str) else None


# ---------------------------------------------------------------------------
# The statement.
# ---------------------------------------------------------------------------


def _excluded_subject_char(ch: str) -> bool:
    cp = ord(ch)
    if cp <= 0x20 or 0x7F <= cp <= 0xA0 or 0x2000 <= cp <= 0x200A or 0xD800 <= cp <= 0xDFFF:
        return True
    return ch == "\\" or cp in (0x1680, 0x2028, 0x2029, 0x202F, 0x205F, 0x3000, 0xFEFF)


def _valid_subject_name(name: str) -> bool:
    return name != "" and not any(_excluded_subject_char(ch) for ch in name)


def _is_lower_hex64(s: str) -> bool:
    return len(s) == 64 and all(ch in "0123456789abcdef" for ch in s)


def _lists_sha384(digest: Mapping[str, str], hex_digest2: str) -> bool:
    """Apply the sha384 half of the §4.7.11 subject digest rule.

    A subject without a ``sha384`` member lists the digest, and one with a
    member lists it only when the member is 96 lowercase hexadecimal digits
    equal to ``hex_digest2``.
    """
    second = digest.get("sha384")
    if second is None:
        return True
    return bool(hex_digest2) and len(second) == 96 and all(ch in "0123456789abcdef" for ch in second) and second == hex_digest2


@dataclass
class Statement:
    """An in-toto Statement v1: its predicate type and its subjects."""

    predicate_type: str
    subjects: list[tuple[str, dict[str, str]]] = field(default_factory=list)

    def lists(self, name: str, hex_digest: str, hex_digest2: str = "") -> bool:
        """Report whether the statement lists a subject with name and digest.

        The subject's ``sha256`` member equals ``hex_digest``, the /1 form,
        and its ``sha384`` member, when it carries one, equals
        ``hex_digest2``, the /2 form. Every digest the verifier recognizes
        must match, so a ``sha384`` member of another form or value matches
        nothing, and so does any ``sha384`` member when ``hex_digest2`` is
        empty. A name that breaks the §4.7.6 subject name rule, and a digest
        that is not 64 lowercase hexadecimal digits, match nothing.

        Spec: §4.7.6, §4.7.11 (Subject format, Subject digest)
        """
        if not _valid_subject_name(name) or not _is_lower_hex64(hex_digest):
            return False
        return any(n == name and d.get("sha256") == hex_digest and _lists_sha384(d, hex_digest2) for n, d in self.subjects)


def _parse_subject(raw: Any) -> tuple[str, dict[str, str]] | None:
    if not isinstance(raw, dict):
        return None
    name = raw.get("name")
    if name is not None and not isinstance(name, str):
        return None
    digest = raw.get("digest")
    if not isinstance(digest, dict) or not digest:
        return None
    if not all(isinstance(v, str) for v in digest.values()):
        return None
    return name or "", dict(digest)


def parse_statement(payload: bytes) -> Statement:
    """Parse the DSSE payload as an in-toto Statement v1.

    Spec: §4.7.11 (Acceptance conditions)
    """
    members = _decode_object(payload, "payload", "the payload")
    if _has_duplicate_member(payload):
        raise BundleRefusal("payload", "an object of the payload names one member twice")
    if members.get("_type") != IN_TOTO_STATEMENT_V1:
        raise BundleRefusal("payload", "the payload is not an in-toto Statement v1")
    predicate_type = members.get("predicateType")
    if not isinstance(predicate_type, str) or not predicate_type:
        raise BundleRefusal("payload", "the statement has no predicate type")
    raw_subjects = members.get("subject")
    if not isinstance(raw_subjects, list) or not raw_subjects:
        raise BundleRefusal("payload", "the statement has no subject array")
    st = Statement(predicate_type)
    for raw in raw_subjects:
        sub = _parse_subject(raw)
        if sub is None:
            raise BundleRefusal("payload", "a statement subject is malformed")
        st.subjects.append(sub)
    return st


def _refuse_signed_time_subjects(st: Statement) -> None:
    if any(name.startswith(SIGNED_AT_PREFIX) for name, _ in st.subjects):
        raise BundleRefusal("reserved_subject", "the statement lists a subject under .podium/signed-at/")


# ---------------------------------------------------------------------------
# The bundle.
# ---------------------------------------------------------------------------


@dataclass
class ParsedBundle:
    """The members of a bundle that Podium code reads before any library."""

    raw: bytes
    material: dict[str, Any]
    payload_type: str
    payload: bytes
    signature: bytes


# The members of the bundle messages that a protobuf JSON reader admits,
# by JSON name. A message is a dict of its members, a repeated message a
# one-element list, and a scalar None. The groups list the members of one
# oneof, of which a bundle sets at most one.
_SCHEMA: dict = {
    "mediaType": None,
    "verificationMaterial": {
        "publicKey": {"hint": None},
        "x509CertificateChain": {"certificates": [{"rawBytes": None}]},
        "certificate": {"rawBytes": None},
        "tlogEntries": [
            {
                "logIndex": None,
                "logId": {"keyId": None},
                "kindVersion": {"kind": None, "version": None},
                "integratedTime": None,
                "inclusionPromise": {"signedEntryTimestamp": None},
                "inclusionProof": {
                    "logIndex": None,
                    "rootHash": None,
                    "treeSize": None,
                    "hashes": None,
                    "checkpoint": {"envelope": None},
                },
                "canonicalizedBody": None,
            }
        ],
        "timestampVerificationData": {"rfc3161Timestamps": [{"signedTimestamp": None}]},
    },
    "dsseEnvelope": {"payload": None, "payloadType": None, "signatures": [{"sig": None, "keyid": None}]},
    "messageSignature": {"messageDigest": {"algorithm": None, "digest": None}, "signature": None},
}
_ONEOFS = (
    ("dsseEnvelope", "messageSignature"),
    ("publicKey", "x509CertificateChain", "certificate"),
)


def _snake(name: str) -> str:
    return re.sub(r"(?<!^)([A-Z])", r"_\1", name).lower()


def _check_schema(obj: Any, schema: dict, where: str) -> None:
    """Refuse a member a protobuf JSON reader refuses, as ``parse``.

    A member of another name, a member given under both its JSON name and
    its field name, two members of one oneof, and a message member that is
    not an object or an array of objects are refused, as Go's protojson
    refuses them when it reads a bundle.
    """
    if obj is None:
        return
    if not isinstance(obj, dict):
        raise BundleRefusal("parse", f"{where} is not an object")
    names = {n: n for n in schema} | {_snake(n): n for n in schema}
    set_names: list[str] = []
    for key, value in obj.items():
        name = names.get(key)
        if name is None:
            raise BundleRefusal("parse", f"{where} holds the member {key!r}, which the bundle format does not name")
        if name in set_names:
            raise BundleRefusal("parse", f"{where} holds the member {name} twice")
        set_names.append(name)
        sub = schema[name]
        if isinstance(sub, dict):
            _check_schema(value, sub, f"{where}.{name}")
        elif isinstance(sub, list) and value is not None:
            if not isinstance(value, list):
                raise BundleRefusal("parse", f"{where}.{name} is not an array")
            for i, item in enumerate(value):
                _check_schema(item, sub[0], f"{where}.{name}[{i}]")
    for group in _ONEOFS:
        if sum(1 for n in group if n in set_names and obj.get(n, obj.get(_snake(n))) is not None) > 1:
            raise BundleRefusal("parse", f"{where} sets more than one of {', '.join(group)}")


def parse_bundle(raw: bytes) -> ParsedBundle:
    """Apply the bundle format checks of §4.7.11 in Podium code.

    The media type is compared before any library runs, because a library
    also accepts a version 0.1 bundle, which carries an inclusion promise and
    no inclusion proof. The bundle carries a DSSE envelope with the in-toto
    payload type and exactly one signature.

    Spec: §4.7.11 (Bundle format, Acceptance conditions)
    """
    members = _decode_object(raw, "parse", "the bundle")
    if members.get("mediaType") not in MEDIA_TYPES:
        raise BundleRefusal("media_type", "the mediaType member names no accepted bundle version")
    # A JSON reader keeps one of two same-named members, and two readers can
    # keep different ones, so a repeated member anywhere refuses the bundle.
    if _has_duplicate_member(raw):
        raise BundleRefusal("parse", "an object of the bundle names one member twice")
    _check_schema(members, _SCHEMA, "the bundle")
    material = _member(members, "verificationMaterial")
    if not isinstance(material, dict):
        raise BundleRefusal("parse", "the bundle carries no verification material")
    env = _member(members, "dsseEnvelope")
    if not isinstance(env, dict):
        raise BundleRefusal("payload", "the bundle carries no DSSE envelope")
    if _member(env, "payloadType") != IN_TOTO_PAYLOAD_TYPE:
        raise BundleRefusal("payload", "the DSSE payload type is not the in-toto type")
    sigs = env.get("signatures")
    if not isinstance(sigs, list) or len(sigs) != 1 or not isinstance(sigs[0], dict):
        raise BundleRefusal("payload", "the DSSE envelope does not carry exactly one signature")
    return ParsedBundle(
        raw=bytes(raw),
        material=material,
        payload_type=IN_TOTO_PAYLOAD_TYPE,
        payload=_b64(env.get("payload"), "parse", "the DSSE payload"),
        signature=_b64(sigs[0].get("sig"), "parse", "the DSSE signature"),
    )


def _pae(payload_type: str, payload: bytes) -> bytes:
    t = payload_type.encode()
    return b"DSSEv1 %d %s %d %s" % (len(t), t, len(payload), payload)


# ---------------------------------------------------------------------------
# DER reading of the leaf certificate.
# ---------------------------------------------------------------------------


class _DERError(ValueError):
    pass


def _tlv(buf: bytes, pos: int) -> tuple[int, int, int]:
    """Read one DER TLV at pos and return (tag, content start, content end)."""
    if pos + 2 > len(buf):
        raise _DERError("truncated")
    tag = buf[pos]
    if tag & 0x1F == 0x1F:
        raise _DERError("high tag number")
    first = buf[pos + 1]
    pos += 2
    if first < 0x80:
        length = first
    else:
        n = first & 0x7F
        if n == 0 or n > 4 or pos + n > len(buf) or buf[pos] == 0:
            raise _DERError("length")
        length = int.from_bytes(buf[pos : pos + n], "big")
        if length < 0x80 or (n > 1 and length < 1 << (8 * (n - 1))):
            raise _DERError("non-minimal length")
        pos += n
    if pos + length > len(buf):
        raise _DERError("truncated")
    return tag, pos, pos + length


def _oid(body: bytes) -> str:
    if not body or body[-1] & 0x80:
        raise _DERError("oid")
    out: list[int] = []
    value = 0
    for b in body:
        value = (value << 7) | (b & 0x7F)
        if not b & 0x80:
            out.append(value)
            value = 0
    first = out[0]
    head = [0, first] if first < 40 else [1, first - 40] if first < 80 else [2, first - 80]
    return ".".join(str(x) for x in head + out[1:])


def certificate_extensions(der: bytes) -> list[tuple[str, bytes]]:
    """Return the (OID, raw value) of each extension of a certificate, in order."""
    tag, start, end = _tlv(der, 0)
    if tag != 0x30:
        raise _DERError("certificate")
    tag, pos, tbs_end = _tlv(der, start)
    if tag != 0x30:
        raise _DERError("tbsCertificate")
    if der[pos] == 0xA0:
        pos = _tlv(der, pos)[2]
    for _ in range(6):  # serial, signature, issuer, validity, subject, spki
        pos = _tlv(der, pos)[2]
    out: list[tuple[str, bytes]] = []
    while pos < tbs_end:
        tag, s, e = _tlv(der, pos)
        pos = e
        if tag != 0xA3:
            continue
        tag, s, e = _tlv(der, s)
        if tag != 0x30:
            raise _DERError("extensions")
        while s < e:
            tag, es, ee = _tlv(der, s)
            s = ee
            if tag != 0x30:
                raise _DERError("extension")
            tag, os_, oe = _tlv(der, es)
            if tag != 0x06:
                raise _DERError("extension oid")
            oid = _oid(der[os_:oe])
            tag, vs, ve = _tlv(der, oe)
            if tag == 0x01:
                tag, vs, ve = _tlv(der, ve)
            if tag != 0x04:
                raise _DERError("extension value")
            out.append((oid, der[vs:ve]))
    return out


@dataclass
class CertificateFields:
    """The values of the leaf certificate that the signer comparison reads.

    Each value is the exact content of its extension, kept as bytes, and an
    absent extension is ``None``.
    """

    issuer: bytes | None = None
    identity: bytes | None = None
    identity_is_uri: bool = False
    bindings: dict[str, bytes | None] = field(default_factory=dict)

    def text(self, value: bytes | None) -> str:
        """Return a value as text for a record, replacing invalid UTF-8."""
        return (value or b"").decode("utf-8", errors="replace")


def _utf8_string(value: bytes) -> bytes:
    tag, s, e = _tlv(value, 0)
    if tag != 0x0C or e != len(value):
        raise _DERError("not exactly one DER UTF8String")
    content = value[s:e]
    content.decode("utf-8")
    return content


def _san_identity(value: bytes) -> tuple[bytes, bool]:
    tag, s, e = _tlv(value, 0)
    if tag != 0x30 or e != len(value):
        raise _DERError("the subject alternative name does not parse")
    if s == e:
        raise _DERError("the subject alternative name holds no name")
    tag, cs, ce = _tlv(value, s)
    if ce != e:
        raise _DERError("the subject alternative name holds more than one name")
    if tag == 0x81:
        return value[cs:ce], False
    if tag == 0x86:
        return value[cs:ce], True
    raise _DERError("the subject alternative name is neither an email address nor a URI")


def read_certificate_fields(der: bytes) -> CertificateFields:
    """Read the issuer, the identity, and the binding members of a leaf.

    The issuer is the one DER UTF8String of the Issuer (V2) extension, and a
    certificate without it is refused. The identity is the one URI or email
    name of the subject alternative name. An extension of the table that
    occurs twice, or whose value is not one DER UTF8String, refuses the
    certificate, and an extension that occurs twice anywhere is a certificate
    that does not parse.

    Spec: §4.7.11 (Identity comparison, Certificate fields)
    """
    try:
        exts = certificate_extensions(der)
    except (_DERError, IndexError) as exc:
        raise BundleRefusal("parse", "the leaf certificate does not parse") from exc
    oids = [oid for oid, _ in exts]
    if len(oids) != len(set(oids)):
        raise BundleRefusal("parse", "an extension of the leaf certificate occurs twice")
    by_oid = dict(exts)
    out = CertificateFields()
    malformed: dict[str, bool] = {}
    specs = [("issuer", OID_ISSUER_V2, "issuer")] + [
        (name, oid, "ref_binding" if name == "source_repository_ref" else "source_binding")
        for name, oid in _BINDING_OIDS.items()
    ]
    for name, oid, reason in specs:
        if oid not in by_oid:
            continue
        try:
            value = _utf8_string(by_oid[oid])
        except (_DERError, UnicodeDecodeError):
            malformed[reason] = True
            continue
        if name == "issuer":
            out.issuer = value
        else:
            out.bindings[name] = value
    if OID_SUBJECT_ALT_NAME in by_oid:
        try:
            out.identity, out.identity_is_uri = _san_identity(by_oid[OID_SUBJECT_ALT_NAME])
        except _DERError:
            malformed["identity"] = True
    else:
        malformed["identity"] = True
    if malformed.get("issuer"):
        raise BundleRefusal("issuer", "the issuer extension is malformed")
    if out.issuer is None:
        raise BundleRefusal("issuer", "the certificate carries no Issuer (V2) extension")
    for reason in ("identity", "source_binding", "ref_binding"):
        if malformed.get(reason):
            raise BundleRefusal(reason, "a certificate field is malformed")
    return out


# ---------------------------------------------------------------------------
# Signers.
# ---------------------------------------------------------------------------


@dataclass(frozen=True)
class Signer:
    """A signer of a requirement (§4.7.11 Layer trust policy)."""

    issuer: str = ""
    identity: str = ""
    source_repository: str = ""
    source_repository_owner: str = ""
    source_repository_id: str = ""
    source_repository_owner_id: str = ""
    any_source: bool = False
    source_repository_ref: str = ""
    any_ref: bool = False
    public_key: str = ""

    def bound(self) -> bool:
        """Report whether the signer names a source binding member."""
        return any(getattr(self, m) for m in _SOURCE_MEMBERS)


def is_uri_identity(identity: str) -> bool:
    """Report whether identity reads as a URI with a scheme, as Go's url.Parse does."""
    if any(ord(ch) < 0x20 or ord(ch) == 0x7F for ch in identity):
        return False
    m = re.match(r"[A-Za-z][A-Za-z0-9+.\-]*:", identity)
    return m is not None


def validate_signer(s: Signer) -> str:
    """Return why a signer breaks the signer rules, or ``""``.

    Spec: §4.7.11 (Policy rules, Source binding, Ref binding, Key-based signers)
    """
    if s.public_key:
        if s.issuer or s.identity or s.bound() or s.any_source or s.source_repository_ref or s.any_ref:
            return (
                "a signer that names public_key names no issuer, identity, source binding member, "
                "any_source, source_repository_ref, or any_ref"
            )
        try:
            parse_public_key(s.public_key)
        except ValueError as exc:
            return str(exc)
        return ""
    if not s.issuer:
        return "the signer names no issuer"
    if not s.identity:
        return "the signer names no identity"
    if is_uri_identity(s.identity) and not s.bound() and not s.any_source:
        return "a signer with a URI identity names no source binding and no any_source"
    if s.bound() and not s.source_repository_ref and not s.any_ref:
        return "a signer with a source binding names no source_repository_ref and no any_ref"
    return ""


def match_signer(f: CertificateFields, s: Signer) -> None:
    """Compare a certificate with a certificate signer, byte for byte.

    No pattern, case fold, Unicode normalization, or URI normalization
    applies. A failure raises ``BundleRefusal`` with the reason of the first
    member that differs.

    Spec: §4.7.11 (Identity comparison, Source binding, Ref binding)
    """
    if not s.issuer:
        raise BundleRefusal("issuer", "the signer names no issuer")
    if not s.identity:
        raise BundleRefusal("identity", "the signer names no identity")
    if f.issuer != s.issuer.encode("utf-8"):
        raise BundleRefusal("issuer", "the certificate issuer differs from the signer's")
    if f.identity != s.identity.encode("utf-8"):
        raise BundleRefusal("identity", "the certificate identity differs from the signer's")
    if f.identity_is_uri and not s.bound() and not s.any_source:
        raise BundleRefusal("source_binding", "the signer has a URI identity and names no source binding")
    for member in _SOURCE_MEMBERS:
        want = getattr(s, member)
        if want and f.bindings.get(member) != want.encode("utf-8"):
            raise BundleRefusal("source_binding", "a source binding member is absent or differs")
    if s.source_repository_ref:
        if f.bindings.get("source_repository_ref") != s.source_repository_ref.encode("utf-8"):
            raise BundleRefusal("ref_binding", "the source repository ref is absent or differs")
    elif s.bound() and not s.any_ref:
        raise BundleRefusal("ref_binding", "the signer has a source binding and names no ref binding")


# ---------------------------------------------------------------------------
# Key-based signers.
# ---------------------------------------------------------------------------

def _pem_line(data: str) -> tuple[str, str]:
    """Port of encoding/pem getLine: one line without its end and trailing blanks."""
    i = data.find("\n")
    if i < 0:
        i = j = len(data)
    else:
        j = i + 1
        if i > 0 and data[i - 1] == "\r":
            i -= 1
    return data[:i].rstrip(" \t"), data[j:]


def _pem_decode(data: str) -> tuple[str, dict[str, str], bytes, str] | None:
    """Port of Go's encoding/pem Decode for the first block of data.

    Returns the type, the headers, the bytes, and the rest, or None when no
    block decodes. The body admits spaces, tabs, carriage returns, and line
    feeds between its base64 characters and nothing else, as Go does.
    """
    rest = data
    while True:
        if rest.startswith("-----BEGIN "):
            rest = rest[len("-----BEGIN ") :]
        elif "\n-----BEGIN " in rest:
            rest = rest.split("\n-----BEGIN ", 1)[1]
        else:
            return None
        type_line, rest = _pem_line(rest)
        if not type_line.endswith("-----"):
            continue
        ptype = type_line[: -len("-----")]
        headers: dict[str, str] = {}
        while True:
            if not rest:
                return None
            line, nxt = _pem_line(rest)
            if ":" not in line:
                break
            key, val = line.split(":", 1)
            headers[key.strip()] = val.strip()
            rest = nxt
        if not headers and rest.startswith("-----END "):
            end, trailer_at = 0, len("-----END ")
        else:
            end = rest.find("\n-----END ")
            trailer_at = end + len("\n-----END ")
        if end < 0:
            continue
        trailer = rest[trailer_at:]
        need = len(ptype) + len("-----")
        if len(trailer) < need or not trailer[:need].startswith(ptype) or not trailer[:need].endswith("-----"):
            continue
        if _pem_line(trailer[need:])[0]:
            continue
        body = "".join(ch for ch in rest[:end] if ch not in " \t\r\n")
        try:
            der = base64.b64decode(body.encode("ascii"), validate=True)
        except (binascii.Error, ValueError, UnicodeEncodeError):
            continue
        return ptype, headers, der, _pem_line(rest[end + len("\n-----END ") - 1 :])[1]


def _load_crypto():
    try:
        from cryptography.exceptions import InvalidSignature
        from cryptography.hazmat.primitives import hashes, serialization
        from cryptography.hazmat.primitives.asymmetric import ec
    except ImportError as exc:  # pragma: no cover - the extra pins cryptography
        raise ValueError(f"a key-based signer needs the cryptography package; {_EXTRA_HINT}") from exc
    return ec, hashes, serialization, InvalidSignature


# The algorithms a key-based signer takes (§4.7.11 Key-based signers).
ALGORITHM_P256 = "ECDSA P-256"
ALGORITHM_P384 = "ECDSA P-384"
ALGORITHM_MLDSA87 = "ML-DSA-87"

# The SubjectPublicKeyInfo algorithm identifiers of the ML-DSA parameter
# sets (RFC 9881). A key-based signer takes ML-DSA-87 alone.
_OID_MLDSA = {
    "2.16.840.1.101.3.4.3.17": "ML-DSA-44",
    "2.16.840.1.101.3.4.3.18": "ML-DSA-65",
    "2.16.840.1.101.3.4.3.19": ALGORITHM_MLDSA87,
}
_MLDSA87_PUBLIC_KEY_SIZE = 2592
_ACCEPTED_KEYS = "a key-based signer takes an ECDSA P-256, ECDSA P-384, or ML-DSA-87 key"


@dataclass(frozen=True)
class PublicKey:
    """A key-based signer's key, its algorithm, and its identifier.

    ``key`` is the ``cryptography`` key object, and ``None`` for an
    ML-DSA-87 key on a runtime whose ``cryptography`` provides no ML-DSA-87,
    which the client refuses at construction under a mode above ``none``
    (§7.6.3) and which verifies no signature.
    """

    key: Any
    key_id: str
    algorithm: str = ALGORITHM_P256


def parse_public_key(text: str) -> PublicKey:
    """Parse the ``public_key`` member of a key-based signer.

    The value holds one PEM block of type ``PUBLIC KEY`` with no header and
    no text around it, which holds the DER SubjectPublicKeyInfo of an ECDSA
    P-256 key with its point in uncompressed form. The identifier is
    ``sha256:`` and the hexadecimal SHA-256 digest of that DER encoding.
    Every refusal raises ``ValueError``.

    Spec: §4.7.11 (Key-based signers)
    """
    trimmed = text.strip(" \t\r\n")
    if not trimmed.startswith("-----BEGIN "):
        raise ValueError("the public_key value does not open with a PEM block")
    if trimmed.count("-----BEGIN") != 1 or trimmed.count("-----END") != 1:
        raise ValueError("the public_key value holds text or a second block beside the PEM block")
    block = _pem_decode(trimmed)
    if block is None:
        raise ValueError("the PEM block does not decode")
    ptype, headers, der, rest = block
    if ptype != "PUBLIC KEY":
        raise ValueError(f"the PEM block has the type {ptype!r}, not PUBLIC KEY")
    if headers:
        raise ValueError("the PEM block holds a header line")
    if rest.strip(" \t\r\n"):
        raise ValueError("the public_key value holds text or a second block after the PEM block")
    key_id = "sha256:" + hashlib.sha256(der).hexdigest()
    oid = _spki_algorithm(der)
    if oid in _OID_MLDSA:
        return _parse_mldsa_key(der, _OID_MLDSA[oid], key_id)
    ec, _, serialization, _ = _load_crypto()
    try:
        key = serialization.load_der_public_key(der)
    except Exception as exc:  # noqa: BLE001 - an unsupported algorithm raises its own type
        raise ValueError("the PEM block holds no SubjectPublicKeyInfo that decodes") from exc
    if not isinstance(key, ec.EllipticCurvePublicKey):
        raise ValueError(_ACCEPTED_KEYS)
    algorithm = {"secp256r1": ALGORITHM_P256, "secp384r1": ALGORITHM_P384}.get(key.curve.name)
    if algorithm is None:
        raise ValueError(f"the key is on the {key.curve.name} curve; {_ACCEPTED_KEYS}")
    again = key.public_bytes(serialization.Encoding.DER, serialization.PublicFormat.SubjectPublicKeyInfo)
    if again != der:
        raise ValueError("the PEM block does not hold the DER encoding of the key with an uncompressed point")
    return PublicKey(key, key_id, algorithm)


def _spki_algorithm(der: bytes) -> str:
    """Return the algorithm OID of a SubjectPublicKeyInfo, or "" when it does not read."""
    try:
        tag, start, end = _tlv(der, 0)
        if tag != 0x30:
            return ""
        tag, alg_start, alg_end = _tlv(der, start)
        if tag != 0x30:
            return ""
        tag, oid_start, oid_end = _tlv(der, alg_start)
        return _oid(der[oid_start:oid_end]) if tag == 0x06 else ""
    except _DERError:
        return ""


def _parse_mldsa_key(der: bytes, name: str, key_id: str) -> PublicKey:
    """Read an ML-DSA SubjectPublicKeyInfo, which a key-based signer takes for ML-DSA-87 alone.

    The encoding is checked in Podium code, so a runtime whose
    ``cryptography`` provides no ML-DSA-87 still loads the policy and refuses
    it at construction with ``config.signature_provider_unavailable``
    (§7.6.3) rather than as a key that does not decode.

    Spec: §4.7.11 (Key-based signers)
    """
    if name != ALGORITHM_MLDSA87:
        raise ValueError(f"the key is an {name} key; {_ACCEPTED_KEYS}")
    # SEQUENCE { SEQUENCE { OID id-ml-dsa-87 } BIT STRING { 0x00 || key } }
    # with no algorithm parameters (RFC 9881).
    try:
        tag, start, end = _tlv(der, 0)
        tag_alg, alg_start, alg_end = _tlv(der, start)
        _, _, oid_end = _tlv(der, alg_start)
        tag_bits, bits_start, bits_end = _tlv(der, alg_end)
    except _DERError as exc:
        raise ValueError("the PEM block holds no SubjectPublicKeyInfo that decodes") from exc
    if (
        tag != 0x30
        or end != len(der)
        or tag_alg != 0x30
        or oid_end != alg_end
        or tag_bits != 0x03
        or bits_end != end
        or bits_end - bits_start != _MLDSA87_PUBLIC_KEY_SIZE + 1
        or der[bits_start] != 0
    ):
        raise ValueError("the PEM block does not hold the DER encoding of an ML-DSA-87 key")
    raw = der[bits_start + 1 : bits_end]
    if not _delivery.mldsa_available():
        return PublicKey(None, key_id, ALGORITHM_MLDSA87)
    from cryptography.hazmat.primitives.asymmetric import mldsa

    try:
        key = mldsa.MLDSA87PublicKey.from_public_bytes(raw)
    except Exception as exc:  # pragma: no cover  # noqa: BLE001 - the length check above leaves no key the runtime refuses
        raise ValueError("the PEM block holds no ML-DSA-87 key that decodes") from exc
    return PublicKey(key, key_id, ALGORITHM_MLDSA87)


def _signed_time(st: Statement) -> datetime | None:
    names = [name for name, _ in st.subjects if name.startswith(SIGNED_AT_PREFIX)]
    layer = any(name == _LAYER_SUBJECT or name.startswith(_LAYER_SUBJECT + "/") for name, _ in st.subjects)
    if len(names) > 1:
        raise BundleRefusal("reserved_subject", "the statement lists more than one signed-time subject")
    if names:
        digits = names[0][len(SIGNED_AT_PREFIX) :]
        if not re.fullmatch(r"[1-9][0-9]{0,10}", digits):
            raise BundleRefusal("reserved_subject", "the signed-time subject is not .podium/signed-at/<seconds>")
        return datetime.fromtimestamp(int(digits), tz=timezone.utc)
    if layer:
        raise BundleRefusal("reserved_subject", "the key-signed statement lists a layer subject and no signed-time subject")
    return None


@dataclass
class Verified:
    """A bundle that verified under an instance or a key.

    ``key_id`` is set for a key-signed bundle, and ``fields`` for a
    certificate bundle. ``attested_time`` is the signed time of a key-signed
    bundle, when it lists one; the library reports no verified time.
    """

    statement: Statement
    instance: str = ""
    key_id: str = ""
    fields: CertificateFields | None = None
    attested_time: datetime | None = None

    def accepts(self, signer: Signer) -> None:
        """Raise ``BundleRefusal`` unless the signer accepts the verified bundle."""
        if signer.public_key:
            try:
                key = parse_public_key(signer.public_key)
            except ValueError as exc:
                raise BundleRefusal("signature", "the signer's public key does not parse") from exc
            if self.key_id != key.key_id:
                raise BundleRefusal("signature", "the bundle did not verify under the signer's public key")
            return
        if self.key_id or self.fields is None:
            raise BundleRefusal("issuer", "the bundle is key-signed, and the signer names an issuer and an identity")
        match_signer(self.fields, signer)

    @property
    def signer_issuer(self) -> str:
        """The issuer of the verified signer, empty for a key-signed bundle."""
        return "" if self.key_id or self.fields is None else self.fields.text(self.fields.issuer)

    @property
    def signer_identity(self) -> str:
        """The identity of the verified signer, the key identifier for a key."""
        if self.key_id or self.fields is None:
            return self.key_id
        return self.fields.text(self.fields.identity)


def verify_key_signed(raw: bytes, key: PublicKey) -> Verified:
    """Verify a key-signed bundle under the signer's key.

    The bundle carries a public key hint and no certificate, its statement
    lists at most one signed-time subject, and it carries no log entry. A
    timestamp the bundle carries is not read, and neither the envelope's
    ``keyid`` nor the hint selects the key: the signature is checked under
    the signer's key whatever they name.

    Spec: §4.7.11 (Key-based signers)
    """
    b = parse_bundle(raw)
    if _member(b.material, "publicKey") is None or _member(b.material, "certificate") is not None:
        raise BundleRefusal("signature", "the bundle is signed under a certificate, and a key-based signer accepts a key-signed bundle alone")
    st = parse_statement(b.payload)
    signed_at = _signed_time(st)
    entries = _member(b.material, "tlogEntries")
    if isinstance(entries, list) and entries:
        raise BundleRefusal("log_entry", "the key-signed bundle carries a log entry")
    _verify_key_signature(key, b.signature, _pae(b.payload_type, b.payload))
    return Verified(statement=st, key_id=key.key_id, attested_time=signed_at)


def _verify_key_signature(key: PublicKey, signature: bytes, pae: bytes) -> None:
    """Verify a DSSE signature under the algorithm of the signer's key.

    ECDSA over the SHA-256 digest of the pre-authentication encoding under a
    P-256 key and over its SHA-384 digest under a P-384 key, and pure
    ML-DSA-87 with the empty context. The bundle names no algorithm, so a
    signature of another digest or another context verifies under no key.

    Spec: §4.7.11 (Key-based signers)
    """
    ec, hashes, _, invalid_signature = _load_crypto()
    if key.key is None:
        # parse_public_key leaves an ML-DSA-87 key unloaded only on a runtime
        # without ML-DSA-87, which the client refuses at construction.
        raise BundleRefusal("signature", "this Python runtime does not verify ML-DSA-87 signatures")
    try:
        if key.algorithm == ALGORITHM_MLDSA87:
            key.key.verify(signature, pae)
        else:
            digest = hashes.SHA384() if key.algorithm == ALGORITHM_P384 else hashes.SHA256()
            key.key.verify(signature, pae, ec.ECDSA(digest))
    except (invalid_signature, ValueError) as exc:
        raise BundleRefusal("signature", "the signature does not verify under the signer's public key") from exc


# ---------------------------------------------------------------------------
# Trusted roots and certificate bundles.
# ---------------------------------------------------------------------------


def load_sigstore():
    """Import the ``sigstore`` library of the ``podium-sdk[attest]`` extra.

    Raises ``ImportError`` with the extra named when it is not installed.
    """
    try:
        from sigstore.errors import Error as SigstoreError
        from sigstore.models import Bundle, TrustedRoot
        from sigstore.verify import Verifier
        from sigstore_models.trustroot import v1 as trustroot_v1
    except ImportError as exc:
        raise ImportError(f"certificate signers need the sigstore library; {_EXTRA_HINT}") from exc
    return Bundle, TrustedRoot, Verifier, trustroot_v1, SigstoreError


def _parse_time(value: Any) -> datetime | None:
    if not isinstance(value, str):
        return None
    try:
        return datetime.fromisoformat(value.replace("Z", "+00:00"))
    except ValueError:
        return None


class Root:
    """A Sigstore trusted root of one instance, held for the library.

    ``doc`` is the trusted root document, which Podium code reads for the
    log entry checks, and ``library`` builds the library's trusted root once.
    """

    def __init__(self, raw: bytes) -> None:
        try:
            doc = json.loads(raw)
        except ValueError as exc:
            raise ValueError("the trusted root is not one JSON object; keep only the line of the instance") from exc
        if not isinstance(doc, dict):
            raise ValueError("the trusted root is not a JSON object")
        self.raw = bytes(raw)
        self.doc = doc
        self.digest = hashlib.sha256(raw).hexdigest()
        self._library = None
        self._check_timestamp_authorities()

    def lists_logs(self) -> tuple[bool, bool]:
        """Report whether the root lists a transparency log and a CT log."""
        return bool(self.doc.get("tlogs")), bool(self.doc.get("ctlogs"))

    def _check_timestamp_authorities(self) -> None:
        # The first certificate of a timestamp authority entry is the
        # authority's own certificate and is no CA certificate: a verifier
        # that takes the signing certificate from the root alone would
        # otherwise verify such an entry differently from sigstore-go.
        for tsa in self.doc.get("timestampAuthorities") or []:
            certs = ((tsa or {}).get("certChain") or {}).get("certificates") or []
            if not certs:
                continue
            der = _b64((certs[0] or {}).get("rawBytes"), "parse", "a timestamp authority certificate")
            try:
                from cryptography import x509

                bc = x509.load_der_x509_certificate(der).extensions.get_extension_for_class(x509.BasicConstraints)
            except ImportError:  # pragma: no cover - cryptography ships with the extra
                return
            except Exception:  # noqa: BLE001 - an absent or unreadable extension is no CA flag
                continue
            if bc.value.ca:
                raise ValueError("a timestamp authority entry does not begin with the authority's own certificate")

    def library(self):
        """Return the library's ``TrustedRoot`` for this root."""
        if self._library is None:
            _, trusted_root_cls, _, trustroot_v1, _ = load_sigstore()
            self._library = trusted_root_cls(trustroot_v1.TrustedRoot.from_json(self.raw))
        return self._library

    def tlog(self, log_id: bytes) -> dict[str, Any] | None:
        """Return the last transparency log entry of the root with log_id."""
        found = None
        for log in self.doc.get("tlogs") or []:
            key_id = ((log or {}).get("logId") or {}).get("keyId")
            try:
                if key_id is not None and _b64(key_id, "parse", "a log ID") == log_id:
                    found = log
            except BundleRefusal:
                continue
        return found


def _host(base_url: str) -> str:
    try:
        netloc = urllib.parse.urlsplit(base_url).netloc.rpartition("@")[2]
    except ValueError:
        return ""
    if netloc.startswith("["):
        return netloc[1 : netloc.find("]")] if "]" in netloc else ""
    return netloc.partition(":")[0]


_REKOR_V1_ORIGIN = re.compile(r"[^\t\n\f\r ]+ - [0-9]+")


def _check_log_entry(entry: dict[str, Any], root: Root) -> dict[str, Any]:
    """Bind the log entry to the verification path its signed body selects.

    The ``kindVersion`` label lies outside the signed bytes, so the kind and
    the version are read from the canonicalized body. A Rekor v1 body leads
    to a Rekor v1 checkpoint, and a Rekor v2 body is a hashedrekord 0.0.2
    body under a checkpoint whose origin is the host of the log's base URL.
    Returns the log of the trusted root that the entry names.

    Spec: §4.7.11 (Log entries)
    """
    body = _b64(_member(entry, "canonicalizedBody"), "log_entry", "the log entry body")
    try:
        members = _delivery.decode_json_text(body)
    except RegistryError as exc:
        raise BundleRefusal("log_entry", "the log entry body does not parse") from exc
    kind = members.get("kind") if isinstance(members, dict) else None
    api_version = members.get("apiVersion") if isinstance(members, dict) else None
    if not isinstance(kind, str) or not isinstance(api_version, str):
        raise BundleRefusal("log_entry", "the log entry body names no kind or apiVersion")
    label = _member(entry, "kindVersion") or {}
    if not isinstance(label, dict):
        raise BundleRefusal("log_entry", "the kindVersion member is not an object")
    if label.get("kind") != kind or label.get("version") != api_version:
        raise BundleRefusal("log_entry", "the kindVersion label differs from the signed body")
    proof = _member(entry, "inclusionProof") or {}
    checkpoint = _member(proof, "checkpoint") or {}
    if not isinstance(checkpoint, dict):
        raise BundleRefusal("log_entry", "the checkpoint member is not an object")
    envelope = checkpoint.get("envelope")
    if not isinstance(envelope, str) or not envelope:
        raise BundleRefusal("log_entry", "the entry carries no checkpoint")
    origin = envelope.split("\n", 1)[0]
    log_id = _b64(_member(_member(entry, "logId") or {}, "keyId"), "log_entry", "the log ID")
    log = root.tlog(log_id)
    if log is None:
        raise BundleRefusal("log_entry", "the entry names no log of the trusted root")
    if api_version != "0.0.2":
        if not _REKOR_V1_ORIGIN.fullmatch(origin):
            raise BundleRefusal("log_entry", "a Rekor v1 body under a checkpoint of another form")
        return log
    if kind != "hashedrekord":
        raise BundleRefusal("log_entry", "a Rekor v2 body other than hashedrekord 0.0.2")
    host = _host(str(log.get("baseUrl") or ""))
    if not host or origin != host:
        raise BundleRefusal("log_entry", "a Rekor v2 body under a checkpoint whose origin is not the log's host")
    return log


def _bundle_times(material: dict[str, Any], entry: dict[str, Any], integrated_time: bool = True) -> list[datetime]:
    """Return the times a bundle relies on: its RFC 3161 times and its integrated time.

    The integrated time counts when the entry carries an inclusion promise
    and ``integrated_time`` holds, which the timestamp option ``required``
    clears. A timestamp that does not parse is left to the library, which
    refuses it.
    """
    times: list[datetime] = []
    tvd = _member(material, "timestampVerificationData") or {}
    for ts in _member(tvd, "rfc3161Timestamps") or []:
        try:
            from rfc3161_client import decode_timestamp_response

            token = _b64(_member(ts, "signedTimestamp"), "parse", "a timestamp")
            times.append(decode_timestamp_response(token).tst_info.gen_time)
        except Exception:  # noqa: BLE001 - the library verifies each timestamp
            continue
    integrated = _member(entry, "integratedTime")
    if integrated_time and _member(entry, "inclusionPromise") and integrated not in (None, "", "0", 0):
        try:
            times.append(datetime.fromtimestamp(int(integrated), tz=timezone.utc))
        except (TypeError, ValueError, OverflowError) as exc:
            raise BundleRefusal("log_entry", "the integrated time does not parse") from exc
    return [t if t.tzinfo else t.replace(tzinfo=timezone.utc) for t in times]


def _without_inclusion_promise(raw: bytes) -> bytes:
    """Return the bundle with the inclusion promise of its log entry removed.

    The library counts the integrated time of an entry that carries an
    inclusion promise as a verified time, so under the timestamp option
    ``required`` it verifies a copy without one. The inclusion proof stays,
    and so does every signed byte.

    Spec: §4.7.11 (Timestamp option)
    """
    doc = json.loads(raw)
    material = doc.get("verificationMaterial") or doc.get("verification_material") or {}
    for entry in material.get("tlogEntries") or material.get("tlog_entries") or []:
        entry.pop("inclusionPromise", None)
        entry.pop("inclusion_promise", None)
    return json.dumps(doc).encode()


def _check_log_key_window(log: dict[str, Any], times: list[datetime]) -> None:
    """Refuse a time outside the validity window of the log's key.

    The library checks the window of a signed entry timestamp only, so an
    entry with an RFC 3161 time beside it needs the check.

    Spec: §4.7.11 (Log entries)
    """
    valid = ((log.get("publicKey") or {}).get("validFor")) or {}
    start, end = _parse_time(valid.get("start")), _parse_time(valid.get("end"))
    for t in times:
        if (start and t < start) or (end and t > end):
            raise BundleRefusal("time", "a verified time falls outside the log key's validity window")


class _RecordingPolicy:
    """The policy object the library calls with the leaf it verified.

    It makes no decision. Podium code compares the leaf's fields once
    ``verify_dsse`` returns, after the signature and the log entry verified.
    """

    def __init__(self) -> None:
        self.cert = None

    def verify(self, cert) -> None:
        self.cert = cert


# Library messages mapped to the §4.7.11 reason of the failed condition.
_LIBRARY_REASONS = (
    ("not enough sources of verified time", "time"),
    ("expired at time of signing", "time"),
    ("certificate chain", "chain"),
    ("key usage", "chain"),
    ("extended usage", "chain"),
    ("sct", "certificate_timestamp"),
    ("log entry", "log_entry"),
    ("integrated time", "log_entry"),
    ("inclusion", "log_entry"),
    ("checkpoint", "log_entry"),
    ("timestamp", "timestamp_condition"),
)


def _library_reason(exc: BaseException) -> str:
    name = type(exc).__name__
    if name in ("InvalidBundle", "ValidationError", "InvalidEnvelope"):
        return "parse"
    if name in ("CertValidationError", "ExtensionNotFound"):
        return "chain"
    text = str(exc).lower()
    for needle, reason in _LIBRARY_REASONS:
        if needle in text:
            return reason
    return "signature"


def verify_certificate_bundle(raw: bytes, instance: str, root: Root, timestamp_required: bool = False) -> Verified:
    """Verify a certificate bundle under a Sigstore instance with a transparency log.

    Podium code checks the bundle format, the statement, the count and the
    form of the log entry, and the window of the log key, then the library
    verifies the bundle under the instance's trusted root. The leaf's fields
    are read from the certificate the library verified.

    Under the timestamp option ``required`` a signed entry timestamp is no
    verified time: a bundle with no RFC 3161 timestamp is refused with the
    reason ``time``, and the library receives the bundle without its
    inclusion promise, so it counts no integrated time and needs a timestamp
    that verifies.

    Spec: §4.7.11 (Acceptance conditions, Log entries, Timestamp option)
    """
    b = parse_bundle(raw)
    st = parse_statement(b.payload)
    _refuse_signed_time_subjects(st)
    if _member(b.material, "certificate") is None:
        raise BundleRefusal("chain", "the bundle carries no leaf certificate")
    leaf_der = _b64(_member(_member(b.material, "certificate"), "rawBytes"), "parse", "the leaf certificate")
    try:
        certificate_extensions(leaf_der)
    except (_DERError, IndexError) as exc:
        raise BundleRefusal("parse", "the leaf certificate does not parse") from exc
    entries = _member(b.material, "tlogEntries")
    if not isinstance(entries, list) or len(entries) != 1 or not isinstance(entries[0], dict):
        raise BundleRefusal("log_entry", "the bundle does not carry exactly one log entry")
    if not _member(entries[0], "inclusionProof"):
        raise BundleRefusal("log_entry", "the log entry carries no inclusion proof")
    log = _check_log_entry(entries[0], root)
    if timestamp_required and not (_member(_member(b.material, "timestampVerificationData") or {}, "rfc3161Timestamps") or []):
        raise BundleRefusal("time", "the instance requires an RFC 3161 timestamp, and the bundle carries none")
    _check_log_key_window(log, _bundle_times(b.material, entries[0], not timestamp_required))
    bundle_cls, _, verifier_cls, _, _ = load_sigstore()
    library_raw = _without_inclusion_promise(raw) if timestamp_required else raw
    try:
        bundle = bundle_cls.from_json(library_raw)
    except Exception as exc:  # noqa: BLE001 - every library parse failure is a parse refusal
        raise BundleRefusal("parse", "the library does not parse the bundle") from exc
    recorder = _RecordingPolicy()
    try:
        payload_type, payload = verifier_cls(trusted_root=root.library()).verify_dsse(bundle, recorder)
    except Exception as exc:  # noqa: BLE001 - the library refuses with several types
        raise BundleRefusal(_library_reason(exc), "the library refused the bundle") from exc
    # The library decodes the envelope with its own reader. The statement
    # this module read must be the payload whose signature the library
    # verified, so a payload that two readers decode differently is refused.
    if payload_type != b.payload_type or bytes(payload) != b.payload:
        raise BundleRefusal("payload", "the payload the library verified differs from the payload read")
    from cryptography.hazmat.primitives.serialization import Encoding

    fields = read_certificate_fields(recorder.cert.public_bytes(Encoding.DER))
    return Verified(statement=st, instance=instance, fields=fields)
