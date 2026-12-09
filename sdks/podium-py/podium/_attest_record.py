"""Steps 2 to 7 of the §4.7.11 attestation check, and the package digest.

Spec: §4.7.6 (package digest), §4.7.11 (Attestation check steps 2 to 7)

The steps read the verified delivery record and the served ``deprecated``,
``replaced_by``, and ``attestations`` members by exact name. They parse JSON
and the bytes of the synthesized document and parse no YAML. The functions
port ``pkg/attest`` (``record.go``, ``digest.go``, ``subject.go``, and
``bundles.go``), and ``test/vectors/attestation.json`` and
``test/vectors/attestation-consumer.json`` pin them against Go.
"""

from __future__ import annotations

import hashlib
import re
import struct
from collections.abc import Mapping
from typing import Any

from . import _delivery, _skill_document
from ._attest_failure import (
    C_ASSIGNED_VERSION,
    C_DERIVED_FIELD,
    C_DOCUMENT_SLOT,
    C_REFERENCES,
    C_SUBJECT,
    C_VERSION,
    CODE_ATTESTATION_INVALID,
    CODE_ATTESTATION_MISMATCH,
    fail,
)

PACKAGE_DIGEST_TAG = "podium/package-digest/1"
# The /2 form frames the same values under SHA-384 (§4.7.6 SHA-384 forms).
PACKAGE_DIGEST_TAG_2 = "podium/package-digest/2"
ARTIFACT_FILE = "ARTIFACT.md"
SKILL_FILE = "SKILL.md"
SKILL_TYPE = "skill"
MAX_REFERENCES = 16

_DIGEST = re.compile(r"sha256:[0-9a-f]{64}")
_DIGEST_384 = re.compile(r"sha384:[0-9a-f]{96}")


def as_bytes(value: Any) -> bytes:
    """Return a record field as the bytes the delivery record frames."""
    if isinstance(value, (bytes, bytearray)):
        return bytes(value)
    return (value or "").encode("utf-8")


def _framed(data: bytes) -> bytes:
    return struct.pack(">Q", len(data)) + data


def package_digest(resolved: bool, fields: tuple[str, str, bool, str] | None, entries: Mapping[str, bytes]) -> str:
    """Return the §4.7.6 package digest as ``sha256:<hex>``.

    ``fields`` is the resolved ``(type, sensitivity, deprecated, replaced_by)``
    of a resolved package, and ``entries`` maps each entry path to the raw
    32-byte SHA-256 of its file, framed in ascending byte-wise UTF-8 order.

    Spec: §4.7.6
    """
    return _package_digest(hashlib.sha256(), PACKAGE_DIGEST_TAG, "sha256:", resolved, fields, entries)


def package_digest2(resolved: bool, fields: tuple[str, str, bool, str] | None, entries384: Mapping[str, bytes]) -> str:
    """Return the /2 form of the §4.7.6 package digest as ``sha384:<hex>``.

    ``entries384`` maps each entry path to the raw 48-byte SHA-384 of its
    file; the serialization is that of ``package_digest`` under the tag
    ``podium/package-digest/2`` with each file digest in its ``sha384:`` form.

    Spec: §4.7.6 (SHA-384 forms)
    """
    return _package_digest(hashlib.sha384(), PACKAGE_DIGEST_TAG_2, "sha384:", resolved, fields, entries384)


def _package_digest(h: Any, tag: str, prefix: str, resolved: bool, fields: tuple[str, str, bool, str] | None, entries: Mapping[str, bytes]) -> str:
    h.update(_framed(tag.encode()))
    if resolved and fields is not None:
        ptype, sensitivity, deprecated, replaced_by = fields
        h.update(_framed(b"resolved"))
        h.update(_framed(ptype.encode("utf-8")))
        h.update(_framed(sensitivity.encode("utf-8")))
        h.update(_framed(b"true" if deprecated else b"false"))
        h.update(_framed(replaced_by.encode("utf-8")))
    else:
        h.update(_framed(b"unresolved"))
    for path in sorted(entries, key=lambda p: p.encode("utf-8")):
        h.update(_framed(path.encode("utf-8")))
        h.update(_framed(prefix.encode() + entries[path].hex().encode()))
    return prefix + h.hexdigest()


def read_lifecycle(members: Mapping[str, Any]) -> tuple[bool, str]:
    """Read ``deprecated`` and ``replaced_by`` under the step 2 member rules.

    A null member is absent, an absent ``deprecated`` is false, and an absent
    ``replaced_by`` is empty. Another JSON type is
    ``materialize.attestation_mismatch`` with the constraint ``derived_field``.

    Spec: §4.7.11 (Attestation check step 3)
    """
    deprecated = members.get("deprecated")
    replaced_by = members.get("replaced_by")
    if deprecated is not None and not isinstance(deprecated, bool):
        raise fail(CODE_ATTESTATION_MISMATCH, C_DERIVED_FIELD, "the deprecated member is not a boolean")
    if replaced_by is not None and not isinstance(replaced_by, str):
        raise fail(CODE_ATTESTATION_MISMATCH, C_DERIVED_FIELD, "the replaced_by member is not a string")
    return bool(deprecated), replaced_by or ""


def check_document_slots(record: Mapping[str, Any]) -> None:
    """Apply step 2: refuse a document served in a slot the registry never uses.

    Spec: §4.7.11 (Attestation check step 2)
    """
    resources = record.get("resources") or {}
    if ARTIFACT_FILE in resources:
        raise fail(CODE_ATTESTATION_MISMATCH, C_DOCUMENT_SLOT, "the record carries a resource at the path ARTIFACT.md")
    if record.get("type") == SKILL_TYPE:
        if SKILL_FILE in resources:
            raise fail(CODE_ATTESTATION_MISMATCH, C_DOCUMENT_SLOT, "the skill carries a resource at the path SKILL.md")
        return
    if as_bytes(record.get("skill_raw")):
        raise fail(CODE_ATTESTATION_MISMATCH, C_DOCUMENT_SLOT, "a record of a type other than skill carries a SKILL.md document")


def check_manifest_body(record: Mapping[str, Any]) -> None:
    """Apply the body rule of step 3.

    The served body is the §4.7.10 derivation of the served ``SKILL.md`` for
    a skill and of the served ``ARTIFACT.md`` document otherwise; a skill
    whose ``SKILL.md`` is empty may also carry an empty body.

    Spec: §4.7.11 (Attestation check step 3)
    """
    skill_raw = as_bytes(record.get("skill_raw"))
    is_skill = record.get("type") == SKILL_TYPE
    doc = skill_raw if is_skill and skill_raw else as_bytes(record.get("frontmatter"))
    body = as_bytes(record.get("manifest_body"))
    empty_skill = is_skill and not skill_raw and not body
    if body != _delivery.manifest_body_of(doc) and not empty_skill:
        raise fail(CODE_ATTESTATION_MISMATCH, C_DERIVED_FIELD, "the manifest body differs from its derivation")


def is_synthesized_document(record: Mapping[str, Any]) -> bool:
    """Apply step 4: whether a skill's served ARTIFACT.md is the synthesized one.

    Spec: §4.7.11 (Attestation check step 4), §4.3.4
    """
    if record.get("type") != SKILL_TYPE:
        return False
    try:
        want = _skill_document.synthesized_skill_document(record.get("version") or "")
    except ValueError:
        return False
    return want.encode("utf-8") == as_bytes(record.get("frontmatter"))


def package_digest_candidates(record: Mapping[str, Any], deprecated: bool, replaced_by: str) -> list[str]:
    """Apply step 5 and return the /1 forms of the candidates, sorted.

    Spec: §4.7.11 (Attestation check step 5), §4.7.6
    """
    return [d for d, _ in package_digest_pairs(record, deprecated, replaced_by)]


def _record_entries384(record: Mapping[str, Any]) -> dict[str, bytes] | None:
    """Return the SHA-384 of each file a version 3 or version 4 record frames.

    Each resource path takes its resource content digest, and the served
    ``SKILL.md`` when it is not empty takes the SHA-384 of its bytes. A
    version 2 record frames no resource content digest, and a record with a
    path whose resource content digest is absent or not ``sha384:`` and 96
    lowercase hexadecimal digits yields none, so no /2 form is computed.

    Spec: §4.7.11 (Attestation check step 5)
    """
    if record.get("record_version") not in (3, 4):
        return None
    digests = record.get("resource_digests") or {}
    out: dict[str, bytes] = {}
    for path in record.get("resources") or {}:
        d = digests.get(path)
        if not isinstance(d, str) or not _DIGEST_384.fullmatch(d):
            return None
        out[path] = bytes.fromhex(d[len("sha384:") :])
    skill_raw = as_bytes(record.get("skill_raw"))
    if skill_raw:
        out[SKILL_FILE] = hashlib.sha384(skill_raw).digest()
    return out


def package_digest_pairs(record: Mapping[str, Any], deprecated: bool, replaced_by: str) -> list[tuple[str, str]]:
    """Apply step 5: the package digests the record can carry, sorted.

    The entries are the served ``ARTIFACT.md`` document, the served
    ``SKILL.md`` when it is not empty, and each resource under the content
    hash the record frames. Candidates that omit ``ARTIFACT.md`` are added
    when step 4 finds the synthesized document, and candidates with an empty
    ``replaced_by`` when the served one is not empty. A resource content hash
    of another form is ``materialize.attestation_mismatch`` (``subject``).

    Each candidate is paired with its /2 form, computed from the same members
    with the SHA-384 file digests and the resource content digests a version
    3 or version 4 record frames, or ``""`` when the record yields none, so
    the subject digest rule matches no subject that carries a ``sha384``
    member to it.

    Spec: §4.7.11 (Attestation check step 5), §4.7.6 (SHA-384 forms)
    """
    entries: dict[str, bytes] = {}
    for path, content_hash in (record.get("resources") or {}).items():
        if not isinstance(content_hash, str) or not _DIGEST.fullmatch(content_hash):
            raise fail(CODE_ATTESTATION_MISMATCH, C_SUBJECT, "a resource content hash is not sha256: and 64 lowercase hexadecimal digits")
        entries[path] = bytes.fromhex(content_hash[len("sha256:") :])
    skill_raw = as_bytes(record.get("skill_raw"))
    if skill_raw:
        entries[SKILL_FILE] = hashlib.sha256(skill_raw).digest()
    second = _record_entries384(record)
    with_doc = dict(entries)
    with_doc[ARTIFACT_FILE] = hashlib.sha256(as_bytes(record.get("frontmatter"))).digest()
    with_doc384 = None
    if second is not None:
        with_doc384 = dict(second)
        with_doc384[ARTIFACT_FILE] = hashlib.sha384(as_bytes(record.get("frontmatter"))).digest()
    entry_sets = [(with_doc, with_doc384)] + ([(entries, second)] if is_synthesized_document(record) else [])
    replacements = [replaced_by] + ([""] if replaced_by else [])
    out: dict[str, str] = {}
    for es, es384 in entry_sets:
        for rb in replacements:
            fields = (record.get("type") or "", record.get("sensitivity") or "", deprecated, rb)
            d = package_digest(True, fields, es)
            if d not in out:
                out[d] = package_digest2(True, fields, es384) if es384 is not None else ""
    return sorted(out.items())


def _subject_name_violation(name: str) -> bool:
    for ch in name:
        cp = ord(ch)
        if cp <= 0x1F or 0x7F <= cp <= 0x9F or 0x2000 <= cp <= 0x200A or 0xD800 <= cp <= 0xDFFF:
            return True
        if ch in " \\" or cp in (0x00A0, 0x1680, 0x2028, 0x2029, 0x202F, 0x205F, 0x3000, 0xFEFF):
            return True
    return False


def expected_subject_name(requested_id: str, record: Mapping[str, Any]) -> str:
    """Apply step 6: the subject name a statement lists for the record.

    It is ``<id>@<version>`` for a served ``major.minor.patch`` version and
    the bare ID for a skill served under ``0.0.0-auto.<N>``. A
    registry-assigned version on another type is ``assigned_version``, a
    version of any other form ``version``, and an ID with no subject name
    ``subject``, each ``materialize.attestation_mismatch``.

    Spec: §4.7.11 (Attestation check step 6), §4.7.6
    """
    version = record.get("version") or ""
    if _skill_document.is_semver(version):
        suffix = "@" + version
    elif _skill_document._is_auto_version(version):
        if record.get("type") != SKILL_TYPE:
            raise fail(CODE_ATTESTATION_MISMATCH, C_ASSIGNED_VERSION, "a registry-assigned version is served on a type other than skill")
        suffix = ""
    else:
        raise fail(CODE_ATTESTATION_MISMATCH, C_VERSION, "the served version has no subject name form")
    if _subject_name_violation(requested_id) or requested_id.startswith(".podium/") or "@" in requested_id:
        raise fail(CODE_ATTESTATION_MISMATCH, C_SUBJECT, "the requested ID has no subject name")
    return requested_id + suffix


def read_references(members: Mapping[str, Any]) -> list[str]:
    """Apply step 7: the usable attestation digests of the record, in order.

    A reference is usable when its ``digest`` is ``sha256:`` and 64 lowercase
    hexadecimal digits, and a repeated digest is read once. An
    ``attestations`` member that is no array, or of more than 16 elements,
    is ``materialize.attestation_invalid`` with the constraint ``references``.

    Spec: §4.7.11 (Attestation check step 7)
    """
    raw = members.get("attestations")
    if raw is None:
        return []
    if not isinstance(raw, list):
        raise fail(CODE_ATTESTATION_INVALID, C_REFERENCES, "the attestations member is not an array")
    if len(raw) > MAX_REFERENCES:
        raise fail(CODE_ATTESTATION_INVALID, C_REFERENCES, f"the record carries more than {MAX_REFERENCES} attestation references")
    out: list[str] = []
    for ref in raw:
        digest = ref.get("digest") if isinstance(ref, dict) else None
        if isinstance(digest, str) and _DIGEST.fullmatch(digest) and digest not in out:
            out.append(digest)
    return out
