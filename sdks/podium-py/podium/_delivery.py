"""The §4.7.10 delivery check and the §4.7.9 verifier for the Python SDK.

Spec: §4.7.9
Spec: §4.7.10
Spec: §7.6.3

This module ports the Go decoding steps (``pkg/version/served.go``), the
record framing (``pkg/version.DeliveryHash``), the manifest-body derivation
(``pkg/manifest.ManifestBodyOf``), and the registry-managed envelope and key
rules (``pkg/sign``). ``test/vectors/delivery-record.json`` pins every outcome
against the Go libraries.

The standard ``json`` module is not the §4.7.10 JSON rule on its own: it
accepts ``NaN``, keeps unpaired surrogate escapes, drops the earlier of two
same-named members before any check on the parsed value can see it, and raises
on an integer literal longer than 4300 digits. ``decode_json_text`` therefore
scans the decoded text before parsing and parses numbers into ``_JsonNumber``.

Hash recomputation needs only ``hashlib``. Signature verification imports
``cryptography`` lazily, because it is the optional ``podium-sdk[verify]``
extra that a client under the ``never`` policy does not need. A key is an
Ed25519 key or an ML-DSA-87 key, told apart by its length (§4.7.9 Key
formats), and ML-DSA-87 verification with a context string needs
``cryptography`` 48 or later built against OpenSSL 3.5 or later, which the
client checks before its first registry request when its key set holds an
ML-DSA-87 key (§7.6.3).
"""

from __future__ import annotations

import base64
import binascii
import hashlib
import json
import os
import re
import struct
import warnings
from dataclasses import dataclass, field
from functools import lru_cache
from typing import Any, Mapping

from . import _config
from ._errors import RECORD_VERSION_IMPLEMENTED, RECORD_VERSION_MAX, RecordVersionUnsupported, RegistryError

# Error codes the SDK raises for the delivery check (§6.10).
CODE_MISMATCH = "materialize.content_hash_mismatch"
CODE_SIGNATURE_INVALID = "materialize.signature_invalid"
CODE_SIGNATURE_MISSING = "materialize.signature_missing"
CODE_UNAVAILABLE = "config.signature_provider_unavailable"

# The §4.7.9 policy values.
POLICY_NEVER = "never"
POLICY_ALWAYS = "always"
_POLICIES = (POLICY_NEVER, POLICY_ALWAYS)

# The framed leading value of the delivery stream of each record version, and
# the record's scalar fields in framing order. Both mirror
# pkg/version.DeliveryHash, and each field name is the wire member §7.2 "Record
# fields" maps it to. A version 3 record frames the layer after the ID and the
# content digest after the content hash, frames a resource content digest after
# each resource content hash, and is hashed with SHA-384. A version 4 record
# holds the fields of version 3 under its own tag and carries an ML-DSA-87
# delivery signature where version 3 carries an Ed25519 one.
RECORD_V2 = 2
RECORD_V3 = 3
RECORD_V4 = 4
_RECORD_TAG = "podium/delivery-record/2"
_RECORD_TAG_V3 = "podium/delivery-record/3"
_RECORD_TAG_V4 = "podium/delivery-record/4"
_RECORD_FIELDS = (
    "id",
    "version",
    "type",
    "content_hash",
    "sensitivity",
    "artifact_revision",
    "frontmatter",
    "manifest_body",
    "skill_raw",
)

# The §4.7.10 step 1 nesting limit; the top-level container is level 1.
_MAX_JSON_DEPTH = 64

_SKILL_TYPE = "skill"
_STATUS_OK = "ok"

# The registry-managed key file's default location below the home directory.
_DEFAULT_KEY_PATH = (".podium", "standalone", "registry-signing.key")

# The §4.7.9 key algorithms and the raw lengths a reader tells them apart by.
ALGORITHM_ED25519 = "Ed25519"
ALGORITHM_MLDSA87 = "ML-DSA-87"
_ED25519_PUBLIC_KEY_SIZE = 32
_ED25519_PRIVATE_KEY_SIZE = 64
_MLDSA87_PUBLIC_KEY_SIZE = 2592
_MLDSA87_SEED_SIZE = 32

# The FIPS 204 context strings of §4.7.9. An Ed25519 signature carries none.
CONTEXT_ARTIFACT = b"podium/artifact/v1"
CONTEXT_DELIVERY = b"podium/delivery/v1"
CONTEXT_AUDIT_ANCHOR = b"podium/audit-anchor/v1"

_EXTRA_HINT = "install the podium-sdk[verify] extra (pip install 'podium-sdk[verify]')"

# The §7.6.3 runtime requirement of ML-DSA-87 verification. It names the
# requirement and no policy, because the remedy is a runtime that verifies.
_MLDSA_REQUIREMENT = (
    "ML-DSA-87 verification needs cryptography 48 or later built against OpenSSL 3.5 or later "
    "(pip install 'cryptography>=48')"
)


def _error(code: str, message: str) -> RegistryError:
    return RegistryError(code, message)


def _malformed(message: str) -> RegistryError:
    return _error(CODE_MISMATCH, message)


# ---------------------------------------------------------------------------
# Step 1: the JSON rule.
# ---------------------------------------------------------------------------


class _JsonNumber:
    """A JSON number kept as its literal text until the step-2 checks finish.

    It is neither a ``str`` nor a ``bool``, so a number fails a string or
    boolean type check, and no integer literal is converted while decoding.
    """

    __slots__ = ("text", "is_int")

    def __init__(self, text: str, is_int: bool) -> None:
        self.text = text
        self.is_int = is_int


def _refuse_constant(name: str) -> Any:
    raise ValueError(f"JSON constant {name} is not allowed")


# A JSON string with its escapes, or one structural bracket outside a string.
# The unrolled string pattern consumes each string whole, so a bracket inside
# a string is never counted.
_JSON_TOKEN = re.compile(r'"[^"\\]*(?:\\.[^"\\]*)*"|[\[\]{}]', re.DOTALL)
_JSON_ESCAPE = re.compile(r"\\(?:u([0-9A-Fa-f]{4})|.)", re.DOTALL)


def _check_surrogates(token: str) -> None:
    """Refuse a surrogate escape outside a high-low pair in one JSON string."""
    pending_high_end = -1
    for m in _JSON_ESCAPE.finditer(token):
        cp = int(m.group(1), 16) if m.group(1) else -1
        if pending_high_end >= 0:
            if m.start() != pending_high_end or not 0xDC00 <= cp <= 0xDFFF:
                raise _malformed("unpaired surrogate escape")
            pending_high_end = -1
            continue
        if 0xDC00 <= cp <= 0xDFFF:
            raise _malformed("unpaired surrogate escape")
        if 0xD800 <= cp <= 0xDBFF:
            pending_high_end = m.end()
    if pending_high_end >= 0:
        raise _malformed("unpaired surrogate escape")


def _scan_json_text(text: str) -> None:
    """Port of the Go checkJSONText byte scan over decoded text.

    The scan runs before ``json.loads``, so it covers a member that a later
    member of the same name replaces, which a check on the parsed value never
    sees. Malformed text the scan cannot tokenize is refused by the parse.
    """
    depth = 0
    for m in _JSON_TOKEN.finditer(text):
        tok = m.group(0)
        if tok[0] == '"':
            if "\\u" in tok:
                _check_surrogates(tok)
        elif tok in "[{":
            depth += 1
            if depth > _MAX_JSON_DEPTH:
                raise _malformed(f"body nests deeper than {_MAX_JSON_DEPTH} levels")
        else:
            depth -= 1


def decode_json_text(raw: bytes) -> Any:
    """Apply the §4.7.10 step 1 JSON rule to ``raw`` and return its value.

    Numbers come back as ``_JsonNumber``; ``plain_json`` converts them. When
    two members share a name the later one is kept. Every refusal raises
    ``RegistryError`` with ``materialize.content_hash_mismatch``.

    Spec: §4.7.10
    """
    try:
        text = bytes(raw).decode("utf-8")
    except UnicodeDecodeError as exc:
        raise _malformed("body is not valid UTF-8") from exc
    if text.startswith("\ufeff"):
        raise _malformed("body starts with a byte order mark")
    _scan_json_text(text)
    try:
        return json.loads(
            text,
            parse_constant=_refuse_constant,
            parse_int=lambda s: _JsonNumber(s, True),
            parse_float=lambda s: _JsonNumber(s, False),
        )
    except ValueError as exc:
        raise _malformed(f"body is not a JSON text: {exc}") from exc


def plain_json(value: Any) -> Any:
    """Return a copy of a decoded value with each ``_JsonNumber`` converted.

    An integer literal becomes an ``int`` and any other literal a ``float``.
    An integer literal too long for ``int`` stays its literal text.
    """
    if isinstance(value, _JsonNumber):
        if not value.is_int:
            return float(value.text)
        try:
            return int(value.text)
        except ValueError:
            return value.text
    if isinstance(value, dict):
        return {k: plain_json(v) for k, v in value.items()}
    if isinstance(value, list):
        return [plain_json(v) for v in value]
    return value


# ---------------------------------------------------------------------------
# Step 3: canonical base64.
# ---------------------------------------------------------------------------


def decode_base64(s: str) -> bytes:
    """Decode standard base64 accepted only in canonical form.

    A value is canonical when re-encoding its decoded bytes reproduces it,
    which refuses a line break, whitespace, missing padding, the URL-safe
    alphabet, and a non-zero pad bit.

    Spec: §4.7.10
    """
    try:
        b = base64.b64decode(s, validate=True)
    except (binascii.Error, ValueError) as exc:
        raise _malformed(f"base64: {exc}") from exc
    if base64.b64encode(b).decode("ascii") != s:
        raise _malformed("base64 value is not in canonical form")
    return b


# ---------------------------------------------------------------------------
# Step 2: exact members with typed values.
# ---------------------------------------------------------------------------


def _opt_str(obj: Mapping[str, Any], name: str, where: str = "") -> str:
    """Read a string member by exact name; absent or null is empty."""
    v = obj.get(name)
    if v is None:
        return ""
    if not isinstance(v, str):
        raise _malformed(f"{where}{name} is not a string")
    return v


def _opt_bool(obj: Mapping[str, Any], name: str, where: str = "") -> bool:
    """Read a boolean member by exact name; absent or null is false."""
    v = obj.get(name)
    if v is None:
        return False
    if not isinstance(v, bool):
        raise _malformed(f"{where}{name} is not a boolean")
    return v


def _opt_object(obj: Mapping[str, Any], name: str) -> dict[str, Any]:
    v = obj.get(name)
    if v is None:
        return {}
    if not isinstance(v, dict):
        raise _malformed(f"{name} is not an object")
    return v


def _opt_array(obj: Mapping[str, Any], name: str) -> list[Any]:
    v = obj.get(name)
    if v is None:
        return []
    if not isinstance(v, list):
        raise _malformed(f"{name} is not an array")
    return v


def _body_of(value: str, b64: bool) -> bytes:
    return decode_base64(value) if b64 else value.encode("utf-8")


# ---------------------------------------------------------------------------
# Steps 5 to 7: the record, the body checks, and the hash.
# ---------------------------------------------------------------------------


def resource_digest(body: bytes) -> str:
    """Return ``sha256:`` and the lowercase hex SHA-256 digest of ``body``.

    Spec: §4.7.10
    """
    return "sha256:" + hashlib.sha256(body).hexdigest()


def resource_content_digest(body: bytes) -> str:
    """Return ``sha384:`` and the lowercase hex SHA-384 digest of ``body``.

    Spec: §4.7.10
    """
    return "sha384:" + hashlib.sha384(body).hexdigest()


def check_linked(body: bytes, want: str, what: str, want_digest: str = "") -> None:
    """Apply the §4.7.10 step 6 check to one fetched or decoded body.

    ``want`` is the link's or reference's ``content_hash`` and
    ``want_digest`` its ``content_digest``, which only a version 3 response
    carries. An empty value is not checked on its own, because the record
    frames the empty value and the delivery-hash comparison refuses it.

    Spec: §4.7.10
    """
    if want:
        got = resource_digest(body)
        if got != want:
            raise _malformed(f"{what}: content hash {got} does not match {want}")
    if want_digest:
        got = resource_content_digest(body)
        if got != want_digest:
            raise _malformed(f"{what}: content digest {got} does not match {want_digest}")


def frames_layer(record_version: Any) -> bool:
    """Report whether a record of ``record_version`` frames the serving layer.

    Version 3 and version 4 frame the layer, the content digest, and the
    resource content digests, and version 2 frames none of them. Every rule
    that names a version 3 record applies to version 4, so code that branches
    on the record version tests this rather than equality with version 3.

    Spec: §4.7.10
    """
    return record_version in (RECORD_V3, RECORD_V4)


def _framed(value: str | bytes) -> bytes:
    data = value.encode("utf-8") if isinstance(value, str) else bytes(value)
    return struct.pack(">Q", len(data)) + data


def delivery_hash(record: Mapping[str, Any]) -> str:
    """Return the §4.7.10 delivery hash of ``record``.

    ``record`` maps each name in ``_RECORD_FIELDS`` to a ``str``, framed as
    its UTF-8 encoding, or ``bytes``, framed as is, and ``resources`` to a
    path-to-content-hash map. A ``record_version`` of 3 or 4 frames the tag
    of that version, ``layer`` after the ID, ``content_digest`` after the
    content hash, and each path's entry of ``resource_digests`` after its
    content hash, and the result is ``sha384:<hex>``; any other value frames
    version 2, which
    frames none of them, and the result is ``sha256:<hex>``. A path that only
    one of the two resource maps names frames an empty value for the other.
    ``sorted`` orders paths by code point, which is UTF-8 byte order for text
    that holds no unpaired surrogate, and the step 1 JSON rule refuses every
    body that would carry one.

    Spec: §4.7.10
    """
    resources = record.get("resources") or {}
    if not frames_layer(record.get("record_version")):
        h = hashlib.sha256()
        h.update(_framed(_RECORD_TAG))
        for name in _RECORD_FIELDS:
            h.update(_framed(record.get(name) or ""))
        for path in sorted(resources):
            h.update(_framed(path))
            h.update(_framed(resources[path]))
        return "sha256:" + h.hexdigest()
    digests = record.get("resource_digests") or {}
    h = hashlib.sha384()
    h.update(_framed(_RECORD_TAG_V4 if record.get("record_version") == RECORD_V4 else _RECORD_TAG_V3))
    for name in ("id", "layer", "version", "type", "content_hash", "content_digest"):
        h.update(_framed(record.get(name) or ""))
    for name in _RECORD_FIELDS[4:]:
        h.update(_framed(record.get(name) or ""))
    for path in sorted(set(resources) | set(digests)):
        h.update(_framed(path))
        h.update(_framed(resources.get(path) or ""))
        h.update(_framed(digests.get(path) or ""))
    return "sha384:" + h.hexdigest()


@dataclass
class Served:
    """One decoded ``load_artifact`` body or ``ok`` batch entry.

    ``record`` holds every delivery-record field. For a body that carries
    ``manifest_body_url``, the caller fetches, checks, and places the document
    with ``place_manifest_document`` before it recomputes the hash.
    """

    record: dict[str, Any]
    hash: str = ""
    signature: str = ""
    # load_artifact: each inline path's value, str for text and bytes for a
    # resources_base64 body.
    resources: dict[str, str | bytes] = field(default_factory=dict)
    # load_artifact: each linked path's link object, numbers converted.
    links: dict[str, dict[str, Any]] = field(default_factory=dict)
    # load_artifact: the manifest_body_url link, None when absent.
    manifest_link: dict[str, Any] | None = None
    # Batch entry: each reference holding only the members step 2 reads.
    references: list[dict[str, Any]] = field(default_factory=list)
    # spec: §7.2 (Deprecation members), §4.7.4 — the lifecycle signal outside
    # the delivery record, which §4.7.10 does not read.
    deprecated: bool = False
    replaced_by: str = ""
    deprecation_warning: str = ""
    # spec: §4.7.11 — every top-level member by exact name, numbers converted,
    # from which the attestation check reads deprecated, replaced_by, and
    # attestations.
    members: dict[str, Any] = field(default_factory=dict)


@dataclass
class BatchEntry:
    """One element of a §7.6.2 batch body.

    ``served`` is set for an ``ok`` entry that decoded. ``error`` is the step
    2 to 6 refusal of an ``ok`` entry. ``members`` is the entry's top-level
    object with numbers converted.
    """

    status: str
    members: dict[str, Any]
    served: Served | None = None
    error: Exception | None = None


def _record_version(m: Mapping[str, Any]) -> int:
    """Read ``delivery_record``, which §4.7.10 step 2 reads first.

    An absent or null member is a version 2 record, and the number 3 or 4 a
    record of that version. The number is compared by value, as
    ``pkg/version`` compares it, so ``3.0`` and ``4e0`` are 3 and 4. An
    integer above 4 and at most
    2147483647 is a record version this release does not implement and
    raises :class:`RecordVersionUnsupported`, the upgrade notice. Every other
    value, ``true`` and the string ``"4"`` included, is refused as malformed.

    Spec: §4.7.10 (Record version negotiation, Verification procedure step 2)
    """
    v = m.get("delivery_record")
    if v is None:
        return RECORD_V2
    # The JSON parser admitted v.text as a number, so float() reads it; a
    # literal beyond the double range reads as an infinity, which is not 3
    # and is no integer.
    if isinstance(v, _JsonNumber):
        f = float(v.text)
        if f in (RECORD_V3, RECORD_V4):
            return int(f)
        if f.is_integer() and RECORD_VERSION_IMPLEMENTED < f <= RECORD_VERSION_MAX:
            raise RecordVersionUnsupported(int(f))
    raise _malformed("delivery_record holds a value other than the number 3 or 4")


def _read_record_members(m: Mapping[str, Any]) -> Served:
    # Spec: §4.7.10 step 2 — delivery_record is read before every other
    # member, so a record of a later version raises the upgrade notice
    # whatever its other members hold.
    record_version = _record_version(m)
    record: dict[str, Any] = {name: _opt_str(m, name) for name in _RECORD_FIELDS}
    record["record_version"] = record_version
    # A version 2 record frames no layer and no digest, so its layer and
    # content_digest members stay outside the record whatever they hold.
    v3 = frames_layer(record["record_version"])
    record["layer"] = _opt_str(m, "layer") if v3 else ""
    record["content_digest"] = _opt_str(m, "content_digest") if v3 else ""
    record["resource_digests"] = {}
    return Served(
        record=record,
        members=plain_json(dict(m)),
        hash=_opt_str(m, "delivery_hash"),
        signature=_opt_str(m, "delivery_signature"),
        deprecated=_opt_bool(m, "deprecated"),
        replaced_by=_opt_str(m, "replaced_by"),
        deprecation_warning=_opt_str(m, "deprecation_warning"),
    )


def _parse_link(raw: Any, where: str, v3: bool) -> dict[str, Any]:
    """Decode one link object; ``v3`` reads its ``content_digest``.

    A version 2 link's ``content_digest`` lies outside the record, so it is
    dropped rather than type-checked, and no caller can check a body against
    it.
    """
    if not isinstance(raw, dict):
        raise _malformed(f"{where} is not an object")
    url = _opt_str(raw, "presigned_url", where + ".")
    _opt_str(raw, "content_hash", where + ".")
    if v3:
        _opt_str(raw, "content_digest", where + ".")
    if not url:
        raise _malformed(f"{where} has no presigned_url")
    link = plain_json(raw)
    if not v3:
        link.pop("content_digest", None)
    return link


def _read_load_resources(m: Mapping[str, Any], s: Served) -> None:
    b64 = _opt_bool(m, "resources_base64")
    v3 = frames_layer(s.record["record_version"])
    hashes: dict[str, str] = {}
    digests: dict[str, str] = {}
    for path, value in _opt_object(m, "resources").items():
        if value is None:
            continue
        if not isinstance(value, str):
            raise _malformed(f"resources[{path!r}] is not a string")
        body = _body_of(value, b64)
        s.resources[path] = body if b64 else value
        hashes[path] = resource_digest(body)
        if v3:
            digests[path] = resource_content_digest(body)
    for path, raw in _opt_object(m, "large_resources").items():
        if raw is None:
            continue
        link = _parse_link(raw, f"large_resources[{path!r}]", v3)
        if path in s.resources:
            raise _malformed(f"resource {path!r} is in both resources and large_resources")
        s.links[path] = link
        hashes[path] = link.get("content_hash") or ""
        if v3:
            digests[path] = link.get("content_digest") or ""
    s.record["resources"] = hashes
    s.record["resource_digests"] = digests


def parse_load_response(raw: bytes) -> Served:
    """Apply §4.7.10 steps 1 to 5 to a ``load_artifact`` body.

    The port of ``version.ParseLoadResponse``. A body that carries
    ``manifest_body_url`` returns with ``manifest_link`` set and the document
    unplaced. Every refusal raises ``RegistryError`` with
    ``materialize.content_hash_mismatch``.

    Spec: §4.7.10
    """
    m = decode_json_text(raw)
    if not isinstance(m, dict):
        raise _malformed("top-level value is not an object")
    s = _read_record_members(m)
    _read_load_resources(m, s)
    link = m.get("manifest_body_url")
    if link is not None:
        s.manifest_link = _parse_link(link, "manifest_body_url", frames_layer(s.record["record_version"]))
    return s


def place_manifest_document(served: Served, doc: bytes, body: bytes) -> None:
    """Complete the record with a fetched manifest document and its body.

    The port of ``Served.PlaceManifestDocument``: the document goes to
    ``skill_raw`` for a skill and to ``frontmatter`` otherwise, framed as the
    fetched bytes.

    Spec: §4.7.10
    """
    name = "skill_raw" if served.record.get("type") == _SKILL_TYPE else "frontmatter"
    served.record[name] = bytes(doc)
    served.record["manifest_body"] = bytes(body)


def _read_reference(ref: Any, i: int, seen: set[str], v3: bool) -> tuple[str, str, str, dict[str, Any]]:
    """Decode one batch reference and return its path, hash, digest, and public form.

    The digest is the reference's ``content_digest`` in a version 3 entry and
    empty in a version 2 entry, which ignores the member.
    """
    where = f"resources[{i}]."
    if not isinstance(ref, dict):
        raise _malformed(f"resources[{i}] is not an object")
    if ref.get("path") is None:
        raise _malformed(f"resources[{i}] has no path")
    path = _opt_str(ref, "path", where)
    if path in seen:
        raise _malformed(f"resource {path!r} is named more than once")
    content_hash = _opt_str(ref, "content_hash", where)
    url = _opt_str(ref, "presigned_url", where)
    inline = _opt_str(ref, "inline", where)
    b64 = _opt_bool(ref, "inline_base64", where)
    digest = _opt_str(ref, "content_digest", where) if v3 else ""
    if url:
        public: dict[str, Any] = {"path": path, "presigned_url": url, "content_hash": content_hash}
    else:
        check_linked(_body_of(inline, b64), content_hash, f"resource {path!r}", digest)
        public = {"path": path, "content_hash": content_hash, "inline": inline, "inline_base64": b64}
    if v3:
        public["content_digest"] = digest
    return path, content_hash, digest, public


def _parse_ok_entry(m: Mapping[str, Any]) -> Served:
    s = _read_record_members(m)
    v3 = frames_layer(s.record["record_version"])
    hashes: dict[str, str] = {}
    digests: dict[str, str] = {}
    for i, ref in enumerate(_opt_array(m, "resources")):
        path, content_hash, digest, public = _read_reference(ref, i, hashes.keys(), v3)
        hashes[path] = content_hash
        if v3:
            digests[path] = digest
        s.references.append(public)
    s.record["resources"] = hashes
    s.record["resource_digests"] = digests
    return s


def _parse_batch_entry(m: dict[str, Any]) -> BatchEntry:
    entry = BatchEntry(status="", members=plain_json(m))
    try:
        entry.status = _opt_str(m, "status")
        if entry.status == _STATUS_OK:
            entry.served = _parse_ok_entry(m)
    except RegistryError as exc:
        entry.error = exc
    return entry


def parse_batch_response(raw: bytes) -> list[BatchEntry]:
    """Apply step 1 to a whole batch body and steps 2 to 6 to each ok entry.

    The port of ``version.ParseBatchResponse``. A body that fails step 1, or
    whose top-level value is not an array of objects, raises; an ``ok`` entry
    that fails a later step carries its refusal in ``BatchEntry.error``.

    Spec: §4.7.10, §7.6.2
    """
    v = decode_json_text(raw)
    if not isinstance(v, list):
        raise _malformed("batch body is not an array")
    for i, m in enumerate(v):
        if not isinstance(m, dict):
            raise _malformed(f"batch entry {i} is not an object")
    return [_parse_batch_entry(m) for m in v]


# ---------------------------------------------------------------------------
# Manifest-body derivation.
# ---------------------------------------------------------------------------

# The port of pkg/manifest's frontmatter delimiter rule, over bytes; the
# delimiters are ASCII, so no decoding is needed.
_FRONTMATTER = re.compile(rb"\A---\r?\n.*?\r?\n---\r?\n?(.*)\Z", re.DOTALL)


def manifest_body_of(doc: bytes) -> bytes:
    """Derive the manifest body of a manifest document by the §4.7.10 rule.

    The body is every byte after the closing ``---`` with leading CR and LF
    characters removed. A document with no frontmatter block has an empty
    body.

    Spec: §4.7.10
    """
    m = _FRONTMATTER.match(bytes(doc))
    return m.group(1).lstrip(b"\r\n") if m else b""


# ---------------------------------------------------------------------------
# §4.7.9 keys and envelope.
# ---------------------------------------------------------------------------


class _MLDSARuntimeUnavailable(RegistryError):
    """The runtime cannot verify ML-DSA-87 under a context string (§7.6.3).

    Key resolution re-raises it with its source and without the suggestion to
    turn verification off that other key failures carry.
    """

    def __init__(self, message: str) -> None:
        super().__init__(CODE_UNAVAILABLE, message)


@lru_cache(maxsize=1)
def _mldsa_runtime() -> tuple[Any, Any] | None:
    """Return the ML-DSA-87 public key class and InvalidSignature, or None.

    The runtime qualifies when ``cryptography`` provides ML-DSA-87 and honours
    the context string: a signature made under one context verifies under it
    and not under another. The check exercises the primitive rather than a
    version number, because a ``cryptography`` wheel built against an OpenSSL
    before 3.5 imports the module and refuses the algorithm.

    Spec: §7.6.3
    """
    try:
        from cryptography.exceptions import InvalidSignature
        from cryptography.hazmat.primitives.asymmetric import mldsa

        private = mldsa.MLDSA87PrivateKey.generate()
        public = private.public_key()
        signature = private.sign(b"podium runtime check", CONTEXT_DELIVERY)
        public.verify(signature, b"podium runtime check", CONTEXT_DELIVERY)
    except Exception:  # noqa: BLE001 - any failure means the runtime lacks it
        return None
    try:
        public.verify(signature, b"podium runtime check", CONTEXT_ARTIFACT)
    except InvalidSignature:
        return mldsa.MLDSA87PublicKey, InvalidSignature
    # A signature that verifies under another context means the runtime
    # ignores the context string, so it cannot keep the purposes apart. No
    # released cryptography does this, so no test reaches this line.
    return None


def mldsa_available() -> bool:
    """Report whether the runtime verifies ML-DSA-87 under a context string.

    Spec: §7.6.3
    """
    return _mldsa_runtime() is not None


def _require_mldsa() -> tuple[Any, Any]:
    runtime = _mldsa_runtime()
    if runtime is None:
        raise _MLDSARuntimeUnavailable(
            "the verification key set holds an ML-DSA-87 key, and this Python runtime does not verify "
            f"ML-DSA-87 signatures under a context string; {_MLDSA_REQUIREMENT}"
        )
    return runtime


def key_algorithm(key: bytes) -> str:
    """Return the §4.7.9 algorithm of a raw public key, told by its length."""
    return ALGORITHM_MLDSA87 if len(key) == _MLDSA87_PUBLIC_KEY_SIZE else ALGORITHM_ED25519


def _decode_bytes(text: str, kind: str) -> bytes:
    # pkg/sign decodes key material with base64.StdEncoding, which skips CR
    # and LF; the strict canonical rule applies only to served values.
    cleaned = text.strip().replace("\r", "").replace("\n", "")
    try:
        return base64.b64decode(cleaned, validate=True)
    except (binascii.Error, ValueError) as exc:
        raise _error(CODE_UNAVAILABLE, f"decode {kind} key: {exc}") from exc


def _decode_public_key(text: str, kind: str) -> bytes:
    """Decode a public key of either algorithm, the port of pkg/sign.ParsePublicKey.

    Spec: §4.7.9 (Key formats)
    """
    raw = _decode_bytes(text, kind)
    if len(raw) not in (_ED25519_PUBLIC_KEY_SIZE, _MLDSA87_PUBLIC_KEY_SIZE):
        raise _error(
            CODE_UNAVAILABLE,
            f"{kind} key is {len(raw)} bytes, want {_ED25519_PUBLIC_KEY_SIZE} (Ed25519) or "
            f"{_MLDSA87_PUBLIC_KEY_SIZE} (ML-DSA-87)",
        )
    return raw


def parse_verify_key_list(value: str) -> list[bytes]:
    """Decode a ``PODIUM_SIGNATURE_VERIFY_KEY`` list of public keys.

    Each entry is an Ed25519 key of 32 bytes or an ML-DSA-87 key of 2592
    bytes. An empty entry, a trailing comma included, and an entry that does
    not decode to either refuse the whole list with
    ``config.signature_provider_unavailable``.

    Spec: §4.7.9
    """
    keys: list[bytes] = []
    for i, entry in enumerate(value.split(","), start=1):
        if not entry.strip():
            raise _error(CODE_UNAVAILABLE, f"entry {i} is empty")
        keys.append(_decode_public_key(entry, "public"))
    return keys


def _derives(private: bytes, public: bytes) -> bool:
    """Report whether a private value derives ``public``.

    An Ed25519 private key is the seed followed by its public half. An
    ML-DSA-87 seed derives its key pair by FIPS 204 key generation, which
    needs the ML-DSA-87 runtime.
    """
    if len(private) == _ED25519_PRIVATE_KEY_SIZE:
        return private[32:] == public
    from cryptography.hazmat.primitives import serialization
    from cryptography.hazmat.primitives.asymmetric import mldsa

    _require_mldsa()
    derived = mldsa.MLDSA87PrivateKey.from_seed_bytes(private).public_key()
    return derived.public_bytes(serialization.Encoding.Raw, serialization.PublicFormat.Raw) == public


def parse_key_file(text: str) -> list[bytes]:
    """Parse the registry-managed key file and return its verification key set.

    The set is the ``public:`` key followed by each ``verify:`` key, each of
    either algorithm. A missing or repeated ``public:`` line, a repeated
    ``private:`` line, a ``private:`` value that is neither a 64-byte Ed25519
    private key nor a 32-byte ML-DSA-87 seed, and a ``private:`` value that
    does not derive the ``public:`` key are refused; unknown prefixes are
    ignored, as ``pkg/sign.ParseKeyFile`` does.

    Spec: §4.7.9
    """
    private: bytes | None = None
    public: bytes | None = None
    verify: list[bytes] = []
    for line in text.split("\n"):
        line = line.strip()
        if line.startswith("private:"):
            if private is not None:
                raise _error(CODE_UNAVAILABLE, 'key file carries more than one "private:" line')
            private = _decode_bytes(line[len("private:"):], "private")
            if len(private) not in (_ED25519_PRIVATE_KEY_SIZE, _MLDSA87_SEED_SIZE):
                raise _error(
                    CODE_UNAVAILABLE,
                    f"private key is {len(private)} bytes, want {_ED25519_PRIVATE_KEY_SIZE} (Ed25519) or "
                    f"{_MLDSA87_SEED_SIZE} (ML-DSA-87 seed)",
                )
        elif line.startswith("public:"):
            if public is not None:
                raise _error(CODE_UNAVAILABLE, 'key file carries more than one "public:" line')
            public = _decode_public_key(line[len("public:"):], "public")
        elif line.startswith("verify:"):
            verify.append(_decode_public_key(line[len("verify:"):], "verify"))
    if public is None:
        raise _error(CODE_UNAVAILABLE, 'key file carries no "public:" line')
    if private is not None and not _derives(private, public):
        raise _error(CODE_UNAVAILABLE, 'the "public:" line is not the public key of the "private:" line')
    return [public] + verify


def key_id_of(public_key: bytes) -> str:
    """Return the §4.7.9 ``key_id`` of a raw public key of either algorithm."""
    return hashlib.sha256(public_key).digest()[:8].hex()


def _load_ed25519() -> tuple[Any, Any]:
    """Import the Ed25519 verifier from the optional ``cryptography`` extra."""
    try:
        from cryptography.exceptions import InvalidSignature
        from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PublicKey
    except ImportError as exc:
        raise _error(
            CODE_UNAVAILABLE,
            f"signature verification needs the cryptography package; {_EXTRA_HINT}",
        ) from exc
    return Ed25519PublicKey, InvalidSignature


def _envelope_members(envelope: str) -> tuple[str, bytes]:
    """Apply the §4.7.9 envelope rule and return the key_id and signature.

    No length check runs here: each algorithm's verification fails for a
    signature that is not its length (64 bytes for Ed25519, 4627 for
    ML-DSA-87), as ``pkg/sign`` decodes the envelope.
    """
    try:
        m = decode_json_text(envelope.encode("utf-8"))
        if not isinstance(m, dict):
            raise _malformed("envelope is not an object")
        if m.get("signature") is None:
            raise _malformed("envelope has no signature")
        sig_text = _opt_str(m, "signature", "envelope member ")
        key_id = _opt_str(m, "key_id", "envelope member ")
        sig = decode_base64(sig_text)
    except (RegistryError, UnicodeEncodeError) as exc:
        raise _error(CODE_SIGNATURE_INVALID, f"envelope: {exc}") from exc
    return key_id, sig


# The tags the registry-managed verifier accepts and the digit count of each.
_SIGNED_DIGEST_DIGITS = {"sha256:": 64, "sha384:": 96}
_LOWER_HEX = re.compile(r"[0-9a-f]*")


def _hash_bytes(signed_hash: str) -> bytes:
    """Return the message a registry-managed signature covers for ``signed_hash``.

    The port of ``pkg/sign.registryManagedMessage``: exactly ``sha256:`` with
    64 lowercase hexadecimal digits or ``sha384:`` with 96, decoded to 32 or
    48 bytes. Every other value, an unknown tag, an uppercase digit, and a
    digit count that does not match the tag included, is refused with
    ``materialize.signature_invalid``, so a signature over a value of one tag
    never verifies for the same digits under another.

    Spec: §4.7.9
    """
    for tag, digits in _SIGNED_DIGEST_DIGITS.items():
        if signed_hash.startswith(tag):
            hex_part = signed_hash[len(tag):]
            if len(hex_part) == digits and _LOWER_HEX.fullmatch(hex_part):
                return bytes.fromhex(hex_part)
            raise _error(
                CODE_SIGNATURE_INVALID,
                f"signed hash {signed_hash!r} is not {tag} followed by {digits} lowercase hexadecimal digits",
            )
    raise _error(CODE_SIGNATURE_INVALID, f"signed hash {signed_hash!r} does not start with sha256: or sha384:")


def _verifies(key: bytes, sig: bytes, digest: bytes, context: bytes) -> bool:
    """Verify ``sig`` over ``digest`` under ``key`` with the key's own algorithm.

    An ML-DSA-87 key verifies under ``context``; an Ed25519 key ignores it.
    """
    if key_algorithm(key) == ALGORITHM_MLDSA87:
        public_key_cls, invalid_signature = _require_mldsa()
        try:
            public_key_cls.from_public_bytes(key).verify(sig, digest, context)
        except (invalid_signature, ValueError):
            return False
        return True
    public_key_cls, invalid_signature = _load_ed25519()
    try:
        public_key_cls.from_public_bytes(key).verify(sig, digest)
    except (invalid_signature, ValueError):
        return False
    return True


def verify_envelope(envelope: str, signed_hash: str, keys: list[bytes], context: bytes = b"") -> str:
    """Verify a registry-managed envelope over ``signed_hash`` and return the
    ``key_id`` of the key that verified it.

    The signed message is the digest ``signed_hash`` encodes: the 32 bytes of
    a ``sha256:<hex>`` value or the 48 bytes of a ``sha384:<hex>`` value. Each
    key is tried under its own algorithm, an ML-DSA-87 key under the FIPS 204
    ``context`` of the signature's purpose. The key the envelope's ``key_id``
    names is tried first and then every other key, because the ``key_id`` is
    unauthenticated. Every refusal raises ``RegistryError`` with
    ``materialize.signature_invalid``; an empty key set raises
    ``config.signature_provider_unavailable``.

    Spec: §4.7.9
    """
    if not keys:
        raise _error(CODE_UNAVAILABLE, "registry-managed key not configured")
    key_id, sig = _envelope_members(envelope)
    digest = _hash_bytes(signed_hash)
    for key in sorted(keys, key=lambda k: key_id_of(k) != key_id):
        if _verifies(key, sig, digest, context):
            return key_id_of(key)
    raise _error(CODE_SIGNATURE_INVALID, "signature does not verify under any trusted key")


def delivery_algorithm(record_version: Any) -> str:
    """Return the algorithm of the delivery signature a record version carries.

    Version 4 carries an ML-DSA-87 signature, and versions 2 and 3 carry an
    Ed25519 signature.

    Spec: §4.7.10 (Delivery signature envelope)
    """
    return ALGORITHM_MLDSA87 if record_version == RECORD_V4 else ALGORITHM_ED25519


def verify_delivery_signature(envelope: str, served: Served, keys: list[bytes]) -> str:
    """Verify the delivery signature of a served record under its algorithm's keys.

    A version 4 envelope is tried only under the ML-DSA-87 keys of the set,
    under the delivery context, and a version 2 or version 3 envelope only
    under its Ed25519 keys, so a signature that a key of the other algorithm
    would verify is refused. A set that holds keys but none of the record's
    algorithm refuses with ``materialize.signature_invalid``; this is the
    version 4 floor, under which a set with no Ed25519 key refuses version 3.

    Spec: §4.7.10 (Delivery signature envelope, Record version changes)
    """
    record_version = served.record.get("record_version")
    alg = delivery_algorithm(record_version)
    narrowed = [k for k in keys if key_algorithm(k) == alg]
    if keys and not narrowed:
        raise _error(
            CODE_SIGNATURE_INVALID,
            f"a delivery record of version {record_version} carries an {alg} signature, and the "
            f"verification key set holds no {alg} key",
        )
    context = CONTEXT_DELIVERY if alg == ALGORITHM_MLDSA87 else b""
    return verify_envelope(envelope, served.hash, narrowed, context)


# ---------------------------------------------------------------------------
# §4.7.9 policy and key resolution for an SDK client.
# ---------------------------------------------------------------------------


@dataclass(frozen=True)
class Verification:
    """A client's resolved §4.7.9 policy and verification key set.

    Each key is the raw public key, 32 bytes for Ed25519 and 2592 bytes for
    ML-DSA-87.
    """

    policy: str
    keys: tuple[bytes, ...] = ()


def _default_key_path(home: str) -> str:
    return os.path.join(home, *_DEFAULT_KEY_PATH)


def key_configured(verify_keys: str | None, environ: Mapping[str, str], home: str) -> bool:
    """Report whether a verification key is configured for the SDK default.

    It fails closed: a key list, a non-empty ``PODIUM_SIGNATURE_VERIFY_KEY``,
    a non-empty ``PODIUM_SIGN_KEY_PATH``, or a file present at the default key
    path counts, whether or not the material decodes.

    Spec: §4.7.9
    """
    return bool(
        verify_keys
        or environ.get("PODIUM_SIGNATURE_VERIFY_KEY")
        or environ.get("PODIUM_SIGN_KEY_PATH")
        or os.path.lexists(_default_key_path(home))
    )


def _checked_policy(value: str, source: str) -> str:
    if value not in _POLICIES:
        raise ValueError(f"{source} must be never or always, got {value!r}")
    return value


def resolve_policy(
    explicit: str | None, verify_keys: str | None, environ: Mapping[str, str], cwd: str, home: str
) -> str:
    """Resolve the §4.7.9 policy in the SDK order.

    The order is the ``verify_signatures`` argument, ``PODIUM_VERIFY_SIGNATURES``,
    ``defaults.verify_signatures`` across the §7.5.2 scopes, and then the SDK
    default: ``always`` when a key is configured and ``never`` otherwise. An
    invalid value raises ``ValueError`` naming its source and is never treated
    as unset. A ``never`` from ``sync.yaml`` emits a ``RuntimeWarning``.

    Spec: §4.7.9, §7.6.3
    """
    if explicit is not None:
        return _checked_policy(explicit, "verify_signatures")
    env = environ.get("PODIUM_VERIFY_SIGNATURES") or ""
    if env:
        return _checked_policy(env, "PODIUM_VERIFY_SIGNATURES")
    value, path = _config.read_verify_signatures(cwd, home)
    if value:
        policy = _checked_policy(value, f"defaults.verify_signatures in {path}")
        if policy == POLICY_NEVER:
            warnings.warn(
                f"signature verification is off because defaults.verify_signatures is never in "
                f"{path}; remove defaults.verify_signatures from that file to verify under the "
                "SDK default",
                RuntimeWarning,
                stacklevel=4,
            )
        return policy
    return POLICY_ALWAYS if key_configured(verify_keys, environ, home) else POLICY_NEVER


def _resolve_keys(verify_keys: str | None, environ: Mapping[str, str], home: str) -> list[bytes]:
    """Resolve the §4.7.9 key set: the argument, the variable, then the file.

    A set that holds an ML-DSA-87 key on a runtime without ML-DSA-87
    verification is refused with the runtime requirement and its source, and
    without the suggestion to turn verification off that a key failure carries.
    """
    if verify_keys:
        source, load = "verify_keys", lambda: parse_verify_key_list(verify_keys)
    elif environ.get("PODIUM_SIGNATURE_VERIFY_KEY"):
        value = environ["PODIUM_SIGNATURE_VERIFY_KEY"]
        source, load = "PODIUM_SIGNATURE_VERIFY_KEY", lambda: parse_verify_key_list(value)
    else:
        path = environ.get("PODIUM_SIGN_KEY_PATH") or _default_key_path(home)
        source, load = f"key file {path} (PODIUM_SIGN_KEY_PATH)", lambda: _read_key_file(path)
    try:
        keys = load()
        # Spec: §7.6.3 — a key set that holds an ML-DSA-87 key needs a runtime
        # that verifies ML-DSA-87 under a context string.
        if any(key_algorithm(k) == ALGORITHM_MLDSA87 for k in keys):
            _require_mldsa()
        return keys
    except _MLDSARuntimeUnavailable as exc:
        raise _MLDSARuntimeUnavailable(f"{source}: {exc.message}") from exc
    except RegistryError as exc:
        raise _error(
            CODE_UNAVAILABLE,
            f"{source}: {exc.message}; supply the verification material or set "
            "PODIUM_VERIFY_SIGNATURES=never",
        ) from exc


def _read_key_file(path: str) -> list[bytes]:
    try:
        with open(path, encoding="utf-8") as fh:
            text = fh.read()
    except (OSError, UnicodeDecodeError) as exc:
        raise _error(CODE_UNAVAILABLE, f"read: {exc}") from exc
    return parse_key_file(text)


def resolve_verification(
    explicit: str | None,
    verify_keys: str | None,
    environ: Mapping[str, str],
    cwd: str,
    home: str,
) -> Verification:
    """Resolve a client's policy and, under ``always``, its key set.

    Under ``always`` it also confirms that the ``podium-sdk[verify]`` extra
    imports and, when the key set holds an ML-DSA-87 key, that the runtime
    verifies ML-DSA-87 under a context string. A key, extra, or runtime
    failure raises ``RegistryError`` with
    ``config.signature_provider_unavailable``; the runtime failure names the
    runtime requirement and does not offer the ``never`` policy as a remedy.
    Empty strings count as unset.

    Spec: §4.7.9, §7.6.3
    """
    policy = resolve_policy(explicit, verify_keys, environ, cwd, home)
    if policy == POLICY_NEVER:
        return Verification(POLICY_NEVER)
    keys = _resolve_keys(verify_keys, environ, home)
    _load_ed25519()
    return Verification(POLICY_ALWAYS, tuple(keys))


# The environment variable of the §4.7.10 layer verification setting.
LAYER_VERIFICATION_ENV = "PODIUM_REQUIRE_LAYER_VERIFICATION"


def resolve_layer_verification(explicit: bool | None, environ: Mapping[str, str], cwd: str, home: str) -> bool:
    """Resolve the §4.7.10 layer verification setting in the SDK order.

    The order is the ``require_layer_verification`` argument,
    ``PODIUM_REQUIRE_LAYER_VERIFICATION``, ``defaults.require_layer_verification``
    across the §7.5.2 scopes, and then ``False``. An argument that is not a
    ``bool`` raises ``ValueError``. The variable takes ``true`` or ``false``;
    the empty string counts as unset, and any other value raises
    ``ValueError`` naming it and its source rather than falling through to
    the next source.

    Spec: §4.7.10 (Layer verification setting), §7.6.3
    """
    if explicit is not None:
        if not isinstance(explicit, bool):
            raise ValueError(f"require_layer_verification must be a bool, got {explicit!r}")
        return explicit
    env = environ.get(LAYER_VERIFICATION_ENV) or ""
    if env:
        if env not in ("true", "false"):
            raise ValueError(
                f"the layer verification setting must be true | false, got {env!r} from {LAYER_VERIFICATION_ENV}"
            )
        return env == "true"
    value, _ = _config.read_layer_verification(cwd, home)
    return bool(value)


def check_delivery(served: Served, verification: Verification) -> None:
    """Run the §4.7.10 step 7 comparison and apply the §4.7.9 policy.

    The comparison runs first and under every policy, so a record whose bytes
    were altered reports ``materialize.content_hash_mismatch`` whatever its
    signature.

    Spec: §4.7.10
    """
    if not served.hash:
        raise _malformed("the response carries no delivery_hash")
    got = delivery_hash(served.record)
    if got != served.hash:
        raise _malformed(f"recomputed delivery hash {got} does not match served {served.hash}")
    if verification.policy == POLICY_NEVER:
        return
    if not served.signature:
        raise _error(CODE_SIGNATURE_MISSING, f'policy "{verification.policy}" requires a signature')
    verify_delivery_signature(served.signature, served, list(verification.keys))
