"""The well-formed rule, the request binding, and the batch rule of §4.7.11.

Spec: §4.2, §4.7.6, §4.7.11 (Well-formed requests and records, Request
binding, Batch entries)

Each check runs in every client, under every attestation mode, ``none``
included, and in a client that holds no policy file or has not installed the
``podium-sdk[attest]`` extra. A failure is ``materialize.request_mismatch``,
which no mode reduces to a warning. The functions port ``pkg/attest``
(``request.go``, ``portable.go``) and the pin parser of ``pkg/version``, and
``test/vectors/attestation-consumer.json`` pins them against Go.
"""

from __future__ import annotations

import ntpath
import os
import re
from collections import Counter
from collections.abc import Iterable, Mapping
from typing import Any

from . import _skill_document
from ._attest_failure import (
    C_BATCH_ENTRY,
    C_CONTENT_DIGEST,
    C_CONTENT_HASH,
    C_DELIVERY_RECORD,
    C_ID,
    C_LAYER,
    C_ID_FORM,
    C_RESOURCE_PATH,
    C_VERSION,
    CODE_REQUEST_MISMATCH,
    AttestationFailure,
    fail,
)

# The Windows device names a segment must not take, in upper case. COM and
# LPT followed by a superscript digit are devices as well.
_WINDOWS_DEVICES = frozenset(
    ["CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$"]
    + [f"COM{i}" for i in range(10)]
    + [f"LPT{i}" for i in range(10)]
    + [f"{p}{s}" for p in ("COM", "LPT") for s in "¹²³"]
)
_FORBIDDEN_CHARS = frozenset('<>:"|?*')
_HFS_IGNORED = frozenset(
    [*range(0x200C, 0x2010), *range(0x202A, 0x202F), *range(0x206A, 0x2070), 0xFEFF]
)

# The largest value Go's strconv.Atoi reads on the 64-bit targets; a pin
# number above it names no version.
_MAX_GO_INT = 2**63 - 1
_PIN_NUMBER = re.compile(r"[+-]?[0-9]+")
_HEX = frozenset("0123456789abcdefABCDEF")


def _is_control(ch: str) -> bool:
    cp = ord(ch)
    return cp <= 0x1F or 0x7F <= cp <= 0x9F


def _simple_upper(s: str) -> str:
    # Go's strings.ToUpper applies the simple mapping, one code point to one,
    # so a character whose full mapping is longer keeps its value here.
    return "".join(u if len(u := ch.upper()) == 1 else ch for ch in s)


def _is_windows_device(seg: str) -> bool:
    """Report whether seg is a Windows device name in any letter case.

    The name counts alone and followed by zero or more spaces and then a
    ``.`` or a ``:`` and any further text, as in ``CON .txt``.
    """
    base = re.split(r"[.:]", seg, maxsplit=1)[0].rstrip(" ")
    return _simple_upper(base) in _WINDOWS_DEVICES


def _is_short_name(seg: str) -> bool:
    """Report whether seg has the 8.3 short-name form, such as ``GIT~1``."""
    base, dot, ext = seg.partition(".")
    if dot and ("." in ext or len(ext) > 3):
        return False
    if len(base) > 8:
        return False
    stem = base.rstrip("0123456789")
    return len(stem) < len(base) and stem.endswith("~")


def is_portable_name(seg: str) -> bool:
    """Report whether seg is a §4.2 portable name.

    Spec: §4.2, §4.7.11 (Well-formed requests and records)
    """
    if seg.endswith(".") or seg.endswith(" "):
        return False
    if any(ch in _FORBIDDEN_CHARS for ch in seg):
        return False
    if any(ord(ch) in _HFS_IGNORED for ch in seg):
        return False
    return not (_is_windows_device(seg) or _is_short_name(seg))


def non_portable_segment(path: str) -> str | None:
    """Return the first segment of path that is not a portable name, or None."""
    for seg in path.split("/"):
        if not is_portable_name(seg):
            return seg
    return None


def _valid_text(s: str) -> bool:
    return not any(0xD800 <= ord(ch) <= 0xDFFF for ch in s)


def _segment_violation(seg: str, is_id: bool) -> str:
    """Return why one segment breaks the well-formed rule, or ``""``."""
    if seg == "":
        return "holds an empty segment"
    if not _valid_text(seg):
        return "is not valid UTF-8"
    if "\\" in seg:
        return "holds a backslash"
    if any(_is_control(ch) for ch in seg):
        return "holds a control character"
    if seg in (".", ".."):
        return f"holds the segment {seg!r}"
    if is_id and seg.startswith("."):
        return "holds a segment that begins with ."
    if is_id and "@" in seg:
        return "holds @"
    if not is_portable_name(seg):
        return "holds a segment that is not a portable name"
    return ""


def segment_violation(seg: str) -> str:
    """Return why seg cannot occur in a well-formed requested ID, or ``""``."""
    return _segment_violation(seg, True)


def _path_violation(path: str, is_id: bool) -> str:
    if path == "":
        return "is empty"
    if path.startswith("/"):
        return "begins with /"
    if not is_id and os.name == "nt" and ntpath.splitdrive(path)[0]:
        return "begins with a volume name"
    for seg in path.split("/"):
        why = _segment_violation(seg, is_id)
        if why:
            return why
    return ""


def check_requested_id(artifact_id: Any) -> None:
    """Apply the well-formed rule to a requested ID before it is sent.

    A non-string ID and an ID that breaks the rule raise
    ``materialize.request_mismatch`` with the constraint ``id_form``.

    Spec: §4.7.11 (Well-formed requests and records)
    """
    why = _path_violation(artifact_id, True) if isinstance(artifact_id, str) else "is not a string"
    if why:
        raise fail(CODE_REQUEST_MISMATCH, C_ID_FORM, "the requested ID " + why)


def check_resource_path(path: str) -> None:
    """Apply the well-formed rule to one resource path of a served record.

    Spec: §4.7.11 (Well-formed requests and records)
    """
    why = _path_violation(path, False)
    if why:
        raise fail(CODE_REQUEST_MISMATCH, C_RESOURCE_PATH, "a resource path " + why)


def check_record_paths(paths: Iterable[str]) -> None:
    """Apply check_resource_path to every path, in ascending path order.

    Spec: §4.7.11 (Well-formed requests and records)
    """
    for path in sorted(paths):
        check_resource_path(path)


# ---------------------------------------------------------------------------
# The pin rule of the registry (§4.7.6), ported from version.ParsePin.
# ---------------------------------------------------------------------------


def _atoi(s: str) -> int | None:
    """Port of Go's strconv.Atoi on a 64-bit target: None when it fails."""
    if not _PIN_NUMBER.fullmatch(s):
        return None
    n = int(s)
    return n if -_MAX_GO_INT - 1 <= n <= _MAX_GO_INT else None


def parse_pin(pin: str) -> tuple[str, tuple[int, ...] | str] | None:
    """Read a pin as the registry reads it, or return None for no version.

    The result is ``("latest", ())``, ``("auto", ())``, ``("content", hex)``
    for a ``sha256:`` pin, ``("digest", hex)`` for a ``sha384:`` pin,
    ``("exact", (major, minor, patch))``, ``("minor", (major, minor))``, or
    ``("major", (major,))``.

    Spec: §4.2, §4.7.6
    """
    if pin == "":
        return ("latest", ())
    if _skill_document._is_auto_version(pin):
        return ("auto", ())
    if pin.startswith("sha256:"):
        digits = pin[len("sha256:") :]
        if len(digits) != 64 or any(ch not in _HEX for ch in digits):
            return None
        return ("content", digits)
    if pin.startswith("sha384:"):
        digits = pin[len("sha384:") :]
        if len(digits) != 96 or any(ch not in _HEX for ch in digits):
            return None
        return ("digest", digits)
    parts = pin.split(".")
    if len(parts) == 2:
        if parts[1] != "x":
            return None
        major = _atoi(parts[0])
        return None if major is None else ("major", (major,))
    if len(parts) == 3:
        major, minor = _atoi(parts[0]), _atoi(parts[1])
        if major is None or minor is None:
            return None
        if parts[2] == "x":
            return ("minor", (major, minor))
        patch = _atoi(parts[2])
        return None if patch is None else ("exact", (major, minor, patch))
    return None


def _served_numbers(version: str) -> list[str] | None:
    if not _skill_document.is_semver(version):
        return None
    return [part.lstrip("0") or "0" for part in version.split(".")]


def _bind_numbers(served: str, want: tuple[int, ...]) -> None:
    def refuse(detail: str) -> AttestationFailure:
        return fail(CODE_REQUEST_MISMATCH, C_VERSION, detail)

    if any(n < 0 for n in want):
        raise refuse("the pin holds a negative number and names no version")
    got = _served_numbers(served)
    if got is None:
        raise refuse("the served version does not have the major.minor.patch form")
    if any(got[i] != str(n) for i, n in enumerate(want)):
        raise refuse("the served version does not meet the pin")


# The record versions of §4.7.10, as ``_delivery`` reads them. Version 3 and
# version 4 frame the serving layer, and every rule that names a version 3
# record applies to version 4.
_RECORD_V2 = 2
_RECORD_V3 = 3
_RECORDS_WITH_LAYER = (3, 4)


def bind_request(
    requested_id: str,
    pin: str,
    record: Mapping[str, Any],
    layer: str = "",
    require_layer_verification: bool = False,
) -> None:
    """Apply the request binding to a record the §4.7.10 procedure verified.

    The served ID equals the requested ID byte for byte, the served version or
    content hash meets the pin as the registry's own pin rule reads it, the
    record is of version 3 or 4 where the request names a ``layer`` or the
    client requires layer verification, and the layer such a record frames
    equals a ``layer`` the request names. A failure raises
    ``materialize.request_mismatch`` with the constraint ``id``, ``version``,
    ``content_hash``, ``content_digest``, ``delivery_record``, or ``layer``.

    Spec: §4.7.11 (Request binding), §4.7.10 (Layer verification setting)
    """
    if record.get("id") != requested_id:
        raise fail(CODE_REQUEST_MISMATCH, C_ID, "the served ID differs from the requested ID")
    _bind_pin(pin, record)
    _bind_layer(record, layer, require_layer_verification)


def _bind_pin(pin: str, record: Mapping[str, Any]) -> None:
    parsed = parse_pin(pin)
    served_version = record.get("version") or ""
    if parsed is None:
        raise fail(CODE_REQUEST_MISMATCH, C_VERSION, "the pin names no version a registry can serve")
    kind, value = parsed
    if kind == "latest":
        return
    if kind == "content":
        if record.get("content_hash") != "sha256:" + str(value).lower():
            raise fail(CODE_REQUEST_MISMATCH, C_CONTENT_HASH, "the served content hash differs from the content pin")
        return
    if kind == "digest":
        # Spec: §4.7.11 (Request binding) — a version 2 record carries no
        # content digest, so it answers no sha384: pin.
        if record.get("record_version") not in _RECORDS_WITH_LAYER:
            raise fail(
                CODE_REQUEST_MISMATCH,
                C_CONTENT_DIGEST,
                "a sha384: content pin needs a delivery record of version 3 or later, and the registry served a "
                "version 2 record, which carries no content digest",
            )
        if record.get("content_digest") != "sha384:" + str(value).lower():
            raise fail(CODE_REQUEST_MISMATCH, C_CONTENT_DIGEST, "the served content digest differs from the content pin")
        return
    if kind == "auto":
        if served_version != pin:
            raise fail(CODE_REQUEST_MISMATCH, C_VERSION, "the served version differs from the registry-assigned pin")
        return
    _bind_numbers(served_version, value)  # type: ignore[arg-type]


def _bind_layer(record: Mapping[str, Any], layer: str, require_layer_verification: bool) -> None:
    """Apply the two layer conditions of the binding.

    A version 2 record attests no layer, so a request that needs one refuses
    it with ``details.served`` 2 and ``details.required`` 3, and the message
    names both causes §6.10 gives: a registry that runs a release before
    0.8.0, and a party on the network path that removed the request header.

    Spec: §4.7.10 (Record version negotiation), §4.7.11 (Request binding)
    """
    if (layer or require_layer_verification) and record.get("record_version") not in _RECORDS_WITH_LAYER:
        failure = fail(
            CODE_REQUEST_MISMATCH,
            C_DELIVERY_RECORD,
            "the registry served a version 2 delivery record, which attests no layer; a registry "
            "serves no version 3 record when it runs a release before 0.8.0 or when a party on the "
            "network path removed the request header",
        )
        failure.details.update({"served": _RECORD_V2, "required": _RECORD_V3})
        raise failure
    if layer and (record.get("layer") or "") != layer:
        raise fail(CODE_REQUEST_MISMATCH, C_LAYER, "the served layer differs from the requested layer")


def bind_batch(
    requested: list[str],
    pins: Mapping[str, str],
    entries: list[tuple[bool, Mapping[str, Any] | None]],
    layer_pins: Mapping[str, str] | None = None,
    require_layer_verification: bool = False,
) -> list[AttestationFailure | None]:
    """Apply the batch rule to the entries of one batch response.

    ``requested`` lists the IDs of the request, an ID once for each time the
    request lists it, and ``entries`` gives, for each entry, whether it is an
    ``ok`` entry that decoded and its delivery record. An ``ok`` entry whose
    ``id`` the request does not list, and each ``ok`` entry whose ``id``
    occurs in more ``ok`` entries than the request lists it, fail with the
    constraint ``batch_entry``; every other ``ok`` entry is bound by
    bind_request under the pin of its ID and its ``layer_pins`` value.

    Spec: §4.7.11 (Batch entries), §7.6.2
    """
    want = Counter(requested)
    got = Counter(rec.get("id") for ok, rec in entries if ok and rec is not None)
    out: list[AttestationFailure | None] = []
    for ok, rec in entries:
        if not ok or rec is None:
            out.append(None)
            continue
        entry_id = rec.get("id")
        if want[entry_id] == 0 or got[entry_id] > want[entry_id]:
            out.append(fail(CODE_REQUEST_MISMATCH, C_BATCH_ENTRY, "the entry answers no requested ID, or repeats one"))
            continue
        try:
            bind_request(
                entry_id,
                pins.get(entry_id, ""),
                rec,
                (layer_pins or {}).get(entry_id, ""),
                require_layer_verification,
            )
        except AttestationFailure as exc:
            out.append(exc)
            continue
        out.append(None)
    return out
