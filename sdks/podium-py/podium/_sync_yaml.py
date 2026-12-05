"""The ``defaults.attestation`` block of a ``sync.yaml``, read as Go reads it.

Spec: §7.5.2 (defaults.attestation), §4.7.11 (Known keys)

The block carries the protective policy of a user, so a form that the reader
does not follow must refuse rather than read as no block. The file is parsed
with PyYAML into a node graph, and the rules of ``pkg/sync``
(``ReadAttestationBlock``, ``CheckRepeatedKeys``, ``CheckKnownKeys``) apply
to it: a YAML anchor or alias anywhere in the document refuses the file
(``ANCHOR_REFUSAL``); a key repeated in any mapping of the document, a merge
key included, refuses the file; merge keys of inline mappings are followed as
YAML reads them; and a value must have the YAML type of its key. Plain scalars resolve by the
YAML 1.2 core schema, as Go's ``gopkg.in/yaml.v3`` resolves them, so ``yes``
is a string and not a boolean.
"""

from __future__ import annotations

import math
import os
import re
from dataclasses import dataclass, field
from typing import Any

from . import _sync_schema as _schema
from ._duration import parse_duration
from ._layer_id import LAYER_ID_RULE, valid_layer_id


KEYS = ("policy", "policy_file", "trusted_root_file", "root_max_age", "overlay", "layer_roots", "pin_signers")
USER_ONLY = ("trusted_root_file", "root_max_age", "overlay", "layer_roots")

# The keys of the sync.yaml schema at the top level and under defaults
# (pkg/sync.SyncConfig and pkg/sync.Defaults), which the user's own file is
# checked against.
TOP_KEYS = ("defaults", "listing_budgets", "profiles", "targets")
DEFAULTS_KEYS = (
    "registry",
    "harness",
    "target",
    "profile",
    "identity",
    "verify_signatures",
    "require_layer_verification",
    "on_unparseable",
    "min_server_version",
    "attestation",
)

_TAG = "tag:yaml.org,2002:"
_STR, _BOOL, _NULL, _MERGE = _TAG + "str", _TAG + "bool", _TAG + "null", _TAG + "merge"


# The byte order marks of the encodings yaml.v3 reads: UTF-8, UTF-16LE, and
# UTF-16BE.
_BOMS = (b"\xef\xbb\xbf", b"\xff\xfe", b"\xfe\xff")


class BlockError(ValueError):
    """A sync.yaml whose ``defaults.attestation`` block does not load."""


@dataclass
class Block:
    """The keys of one ``defaults.attestation`` block that the file sets."""

    path: str
    values: dict[str, object] = field(default_factory=dict)

    def get(self, key: str, default: object = None) -> object:
        return self.values.get(key, default)

    def __contains__(self, key: str) -> bool:
        return key in self.values


# The first character of a plain scalar that yaml.v3 tries to resolve.
_HINTS = {**{c: "S" for c in "+-"}, **{c: "D" for c in "0123456789"}, **{c: "M" for c in "yYnNtTfFoO~"}, ".": "."}
_RESOLVE_MAP = {
    **{v: _BOOL for v in ("true", "True", "TRUE", "false", "False", "FALSE")},
    **{v: _NULL for v in ("", "~", "null", "Null", "NULL")},
    **{v: _TAG + "float" for v in (".nan", ".NaN", ".NAN", ".inf", ".Inf", ".INF", "+.inf", "+.Inf", "+.INF", "-.inf", "-.Inf", "-.INF")},
    "<<": _MERGE,
}
_YAML_FLOAT = re.compile(r"^[-+]?(\.[0-9]+|[0-9]+(\.[0-9]*)?)([eE][-+]?[0-9]+)?$")
_INT64 = (-(2**63), 2**63 - 1)
_TIMESTAMPS = (
    re.compile(r"^([0-9]{4})-([0-9]{1,2})-([0-9]{1,2})[Tt]([0-9]{1,2}):([0-9]{1,2}):([0-9]{1,2})(\.[0-9]+)?(Z|[-+][0-9]{2}:[0-9]{2})$"),
    re.compile(r"^([0-9]{4})-([0-9]{1,2})-([0-9]{1,2}) ([0-9]{1,2}):([0-9]{1,2}):([0-9]{1,2})(\.[0-9]+)?$"),
    re.compile(r"^([0-9]{4})-([0-9]{1,2})-([0-9]{1,2})$"),
)


def _go_int(s: str, base: int = 0, signed: bool = True) -> bool:
    """Report whether Go's strconv.ParseInt (or ParseUint) accepts s."""
    neg = False
    # "" in "+-" is true, so the test reads the first character itself: a
    # plain "0b" or "0o" leaves nothing after its prefix.
    if s and s[0] in "+-":
        if not signed:
            return False
        neg = s[0] == "-"
        s = s[1:]
    if base == 0:
        low = s[:2].lower()
        if low in ("0x", "0b", "0o"):
            base, s = {"0x": 16, "0b": 2, "0o": 8}[low], s[2:]
        elif s.startswith("0") and len(s) > 1:
            base, s = 8, s[1:]
        else:
            base = 10
    if not s or not all(ch in "0123456789abcdefABCDEF"[: base if base <= 10 else 10 + 2 * (base - 10)] for ch in s):
        return False
    n = int(s, base) * (-1 if neg else 1)
    return _INT64[0] <= n <= (_INT64[1] if signed else 2**64 - 1)


def _go_float(s: str) -> bool:
    """Report whether Go's strconv.ParseFloat accepts s within range."""
    try:
        # Python's float also reads digits of other scripts, which Go does not.
        return s.isascii() and math.isfinite(float(s)) and "_" not in s
    except ValueError:
        return False


def _underscore_ok(s: str) -> bool:
    """Port of strconv's underscoreOK for a scalar with no sign or base prefix."""
    saw = "^"
    for ch in s:
        if ch.isascii() and ch.isdigit():
            saw = "0"
        elif ch == "_":
            if saw != "0":
                return False
            saw = "_"
        elif saw == "_":
            return False
        else:
            saw = "!"
    return saw != "_"


def _go_float_dot(s: str) -> bool:
    """Report whether strconv.ParseFloat takes s, a scalar that begins with ".".

    ParseFloat reads an underscore between two digits, so ".1_0" is a float.
    """
    return _underscore_ok(s) and bool(_YAML_FLOAT.match(s.replace("_", ""))) and _go_float(s.replace("_", ""))


def _valid_date(y: int, m: int, d: int) -> bool:
    """Report whether a date is a day of the proleptic Gregorian calendar, year 0 included.

    Go's time.Parse takes the year 0000, which Python's datetime refuses.
    """
    leap = y % 4 == 0 and (y % 100 != 0 or y % 400 == 0)
    days = (31, 29 if leap else 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31)
    return 1 <= m <= 12 and 1 <= d <= days[m - 1]


def _timestamp(s: str) -> bool:
    for pattern in _TIMESTAMPS:
        m = pattern.match(s)
        if m is None:
            continue
        nums = [int(g) for g in m.groups()[:6] if g is not None and g[0].isdigit()]
        if not _valid_date(*nums[:3]):
            continue
        if len(nums) > 3 and not (nums[3] < 24 and nums[4] < 60 and nums[5] < 60):
            continue
        return True
    return False


def go_tag(value: str, timestamps: bool = True) -> str:
    """Return the tag yaml.v3 resolves a plain scalar to (``resolve`` in resolve.go).

    ``timestamps`` is false for a value with an explicit tag other than
    ``!!timestamp``, which yaml.v3 does not read as a timestamp.
    """
    hint = _HINTS.get(value[0], "") if value else "N"
    if not hint:
        return _STR
    if value in _RESOLVE_MAP:
        return _RESOLVE_MAP[value]
    if hint == ".":
        return _TAG + "float" if _go_float_dot(value) else _STR
    if hint in "DS":
        if timestamps and _timestamp(value):
            return _TAG + "timestamp"
        plain = value.replace("_", "")
        if _go_int(plain) or _go_int(plain, signed=False):
            return _TAG + "int"
        if _YAML_FLOAT.match(plain) and _go_float(plain):
            return _TAG + "float"
        for prefix, base in (("0b", 2), ("-0b", 2), ("0o", 8), ("-0o", 8)):
            if plain.startswith(prefix):
                rest = ("-" if prefix[0] == "-" else "") + plain[len(prefix):]
                if _go_int(rest, base) or _go_int(rest, base, signed=False):
                    return _TAG + "int"
                break
    return _STR


# The nesting depth of a sync.yaml that the reader follows, as podium-ts
# bounds it; a deeper document is refused rather than read recursively.
MAX_DEPTH = 256

# The refusal of a sync.yaml that holds a YAML anchor or alias, worded as Go's
# pkg/sync.ErrYAMLAnchor.
ANCHOR_REFUSAL = "YAML anchors and aliases are not accepted; write each value out in full"


def _loader():
    try:
        import yaml
        from yaml.events import AliasEvent, MappingStartEvent, ScalarEvent, SequenceStartEvent
        from yaml.nodes import ScalarNode
    except ImportError as exc:  # pragma: no cover - PyYAML is a dependency of the package
        raise BlockError("the PyYAML package is not installed") from exc

    from ._yaml_v3_scanner import Parser, Scanner

    class Loader(Scanner, Parser, yaml.SafeLoader):
        """A loader that builds the node graph that gopkg.in/yaml.v3 builds.

        It scans the text by yaml.v3's rules where PyYAML's differ
        (``_yaml_v3_scanner.Scanner``), so a text that nests no deeper than
        ``MAX_DEPTH`` loads here exactly when it loads in Go.

        A plain scalar takes the tag that yaml.v3 resolves it to, a quoted or
        block scalar is a string, and an explicit tag stays as written. The
        first anchor or alias refuses the file before any node is built from
        it (refuseAnchors), the double-quoted escapes are yaml.v3's (no slash
        escape), a %YAML directive must name 1.1, and nesting deeper than
        ``MAX_DEPTH`` refuses.

        Spec: §7.5.2 (YAML anchors and aliases)
        """

        ESCAPE_REPLACEMENTS = {k: v for k, v in yaml.SafeLoader.ESCAPE_REPLACEMENTS.items() if k != "/"} | {"'": "'"}
        depth = 0

        def process_directives(self):
            result = super().process_directives()
            if self.yaml_version is not None and tuple(self.yaml_version) != (1, 1):
                raise yaml.parser.ParserError(None, None, "found incompatible YAML document", None)
            return result

        def compose_node(self, parent, index):
            event = self.peek_event()
            line = event.start_mark.line + 1
            # An alias names an anchor that precedes it, so the anchor is
            # refused first; an alias of no anchor reaches this arm alone.
            if isinstance(event, AliasEvent):
                raise BlockError(f"line {line}: alias *{event.anchor}: {ANCHOR_REFUSAL}")
            if event.anchor is not None:
                raise BlockError(f"line {line}: anchor &{event.anchor}: {ANCHOR_REFUSAL}")
            self.depth += 1
            if self.depth > MAX_DEPTH:
                raise yaml.composer.ComposerError(None, None, f"the document nests deeper than {MAX_DEPTH} levels", None)
            try:
                if self.check_event(ScalarEvent):
                    return self.compose_scalar_node(None)
                if self.check_event(SequenceStartEvent):
                    return self.compose_sequence_node(None)
                if self.check_event(MappingStartEvent):
                    return self.compose_mapping_node(None)
                raise yaml.composer.ComposerError(None, None, "unexpected event", None)  # pragma: no cover
            finally:
                self.depth -= 1

        def compose_scalar_node(self, anchor):
            event = self.get_event()
            tag = event.tag
            explicit = tag not in (None, "!")
            if not explicit:
                if event.style is not None:
                    tag = _STR
                elif event.value == "<<":
                    tag = _MERGE
                else:
                    tag = go_tag(event.value)
            node = ScalarNode(tag, event.value, event.start_mark, event.end_mark, style=event.style)
            node.explicit = explicit
            return node

    Loader.yaml_implicit_resolvers = {}
    return yaml, Loader


def _compose(raw: bytes, stream_check: bool = True):
    """Return the root node of the first document, as yaml.v3 Unmarshal reads it.

    An anchor or alias in a later document refuses the file as well
    (``_check_later_documents``). ``stream_check`` adds the refusal of content
    that follows the first document with no ``---`` (checkStream), which the
    block reader runs and the plain config reader does not.
    """
    yaml, loader = _loader()
    try:
        reader = loader(raw)
        try:
            root = reader.get_node() if reader.check_node() else None
            if stream_check:
                _check_next_document(yaml, reader)
            _check_later_documents(yaml, reader)
            return root
        finally:
            reader.dispose()
    except yaml.YAMLError as exc:
        raise BlockError(f"the file does not parse: {exc}") from exc


def _check_next_document(yaml, reader) -> None:
    """Refuse content that follows the first document with no ``---`` (checkStream).

    yaml.v3 reads the first document alone, so in ``{}\ndefaults: ...`` the
    defaults would be dropped; the Go reader refuses such a file because the
    next document does not begin with a document start marker. Any other
    failure of the next document is no failure of the file, as in Go.
    """
    try:
        reader.check_event()
    except yaml.parser.ParserError as exc:
        # PyYAML exports no error type for it, so the problem text is
        # matched; the vectors document-root-then-text,
        # document-root-then-key, and document-after-end-marker fail if the
        # match stops refusing them.
        if str(exc.problem).startswith("expected '<document start>'"):
            raise BlockError("content follows the first document with no document start marker (---)") from exc
    except yaml.YAMLError:
        pass


def _check_later_documents(yaml, reader) -> None:
    """Refuse an anchor or alias in a document after the first (refuseLaterAnchors).

    yaml.v3 reads the documents in turn and stops at the first that does not
    parse, so a document is checked when it parses to its end, and a
    document that does not parse, an alias of an unknown anchor included,
    ends the check without refusing the file. The events are read rather
    than composed, so the check builds no node; a document nested deeper
    than ``MAX_DEPTH`` refuses as the first document does.

    Spec: §7.5.2 (YAML anchors and aliases)
    """
    from yaml.events import (
        AliasEvent,
        CollectionEndEvent,
        CollectionStartEvent,
        DocumentEndEvent,
        NodeEvent,
        StreamEndEvent,
    )

    anchors: set[str] = set()
    found = None
    depth = 0
    try:
        while not reader.check_event(StreamEndEvent):
            ev = reader.get_event()
            if isinstance(ev, DocumentEndEvent):
                if found is not None:
                    raise BlockError(found)
                depth = 0
                continue
            if not isinstance(ev, NodeEvent):
                if isinstance(ev, CollectionEndEvent):
                    depth -= 1
                continue
            line = ev.start_mark.line + 1
            if isinstance(ev, AliasEvent):
                if ev.anchor not in anchors:
                    return
                found = found or f"line {line}: alias *{ev.anchor}: {ANCHOR_REFUSAL}"
            elif ev.anchor is not None:
                anchors.add(ev.anchor)
                found = found or f"line {line}: anchor &{ev.anchor}: {ANCHOR_REFUSAL}"
            node_depth = depth + 1
            if isinstance(ev, CollectionStartEvent):
                depth += 1
            if node_depth > MAX_DEPTH:
                raise BlockError(f"the document nests deeper than {MAX_DEPTH} levels")
    except yaml.YAMLError:
        return


def config_loads(raw: bytes) -> bool:
    """Report whether Go's config reader (``ReadConfigFile``) loads the file.

    The reader parses the first document, refuses an anchor or alias in any
    document, and runs yaml.v3's schema decode. A consumer that reads a
    single key of the file, such as ``defaults.registry``, skips a file for
    which this is false, as Go's readers of those keys skip it.

    Spec: §7.5.2 (YAML anchors and aliases)
    """
    try:
        _schema.decode(_compose(raw, stream_check=False))
    except Exception:  # noqa: BLE001 - every failure of the reader is a file that does not load
        return False
    return True


def _is_mapping(n) -> bool:
    return type(n).__name__ == "MappingNode"


def _is_scalar(n) -> bool:
    return type(n).__name__ == "ScalarNode"


def _is_sequence(n) -> bool:
    return type(n).__name__ == "SequenceNode"


def _children(n) -> list:
    if _is_mapping(n):
        return [c for pair in n.value for c in pair]
    if _is_sequence(n):
        return list(n.value)
    return []


def _key_form(root) -> None:
    """Refuse a key tagged !!binary in any mapping (keyForm).

    The Go reader that walks the node graph reads such a key as written and
    the one that decodes the schema reads it as its base64 decoding, so the
    Go readers refuse it, and so does this one.
    """
    stack = [root]
    while stack:
        n = stack.pop()
        if n is None:
            continue
        if _is_mapping(n):
            for k, _ in n.value:
                if _is_scalar(k) and k.tag == _TAG + "binary":
                    raise BlockError(f"key {k.value!r} is tagged !!binary")
        stack.extend(reversed(_children(n)))


def _repeated_key(root) -> str | None:
    """Return a scalar key that a mapping of the document gives twice (repeatedKey)."""
    stack = [root]
    while stack:
        n = stack.pop()
        if n is None:
            continue
        if _is_mapping(n):
            keys: set[str] = set()
            for k, _ in n.value:
                if _is_scalar(k):
                    if k.value in keys:
                        return k.value
                    keys.add(k.value)
        stack.extend(reversed(_children(n)))
    return None


def _find(m, key: str):
    """Return the value of key in mapping m as YAML reads it (lookupMerged).

    A merge source is an inline mapping, because the loader refuses an
    alias, so the sources form a tree and the search ends.
    """
    for k, v in m.value:
        if k.value == key:
            return v
    for k, v in m.value:
        if not (_is_scalar(k) and k.value == "<<" and k.tag == _MERGE):
            continue
        for src in v.value if _is_sequence(v) else [v]:
            if _is_mapping(src):
                found = _find(src, key)
                if found is not None:
                    return found
    return None


def _is_null(n) -> bool:
    return n is None or (_is_scalar(n) and n.tag == _NULL)


def _check_known(top) -> None:
    """Refuse a key of the user's file that the schema does not name (CheckKnownKeys)."""
    if not _is_mapping(top):
        return
    for k, _ in top.value:
        if not _is_scalar(k) or k.value not in TOP_KEYS:
            raise BlockError(f"unknown key {getattr(k, 'value', '?')!r} at the top level; the keys are {', '.join(TOP_KEYS)}")
    for k, v in top.value:
        if k.value != "defaults":
            continue
        if _is_mapping(v):
            for dk, _ in v.value:
                if not _is_scalar(dk) or dk.value not in DEFAULTS_KEYS:
                    raise BlockError(
                        f"unknown key 'defaults.{getattr(dk, 'value', '?')}'; the keys under defaults are {', '.join(DEFAULTS_KEYS)}"
                    )


def check_layer_root(root: str) -> str:
    """Return why a layer root breaks the §4.7.6 root rule, or ``""``."""
    trimmed = root.strip("/")
    if not trimmed:
        return ""
    for seg in trimmed.split("/"):
        if seg in ("", ".", ".."):
            return f"the root holds the segment {seg!r}"
    if any(ord(ch) <= 0x20 or 0x7F <= ord(ch) <= 0xA0 or ch == "\\" or 0x2000 <= ord(ch) <= 0x200A
           or ord(ch) in (0x1680, 0x2028, 0x2029, 0x202F, 0x205F, 0x3000, 0xFEFF) for ch in trimmed):
        return "the root holds a character a subject name excludes"
    return ""


def _string(v, where: str) -> str:
    if not _is_scalar(v) or v.tag != _STR:
        raise BlockError(f"{where}: want a string")
    return v.value


def _decode(path: str, node) -> Block:
    """Decode the block's mapping (decodeAttestationBlock)."""
    if not _is_mapping(node):
        raise BlockError("defaults.attestation is not a mapping")
    b = Block(path)
    seen: set[str] = set()
    for k, v in node.value:
        key = k.value if _is_scalar(k) else ""
        if key not in KEYS or key in seen:
            raise BlockError(f"defaults.attestation: key {key!r} is unknown or given twice")
        seen.add(key)
        if _is_null(v):
            continue
        where = f"defaults.attestation.{key}"
        if key == "pin_signers":
            # An explicit !!bool on another value, such as !!bool yes, fails
            # yaml.v3's decode of the value, so it refuses rather than read false.
            if not _is_scalar(v) or v.tag != _BOOL or go_tag(v.value) != _BOOL:
                raise BlockError(f"{where}: want a boolean")
            b.values[key] = v.value in ("true", "True", "TRUE")
        elif key == "layer_roots":
            b.values[key] = _layer_roots(v, where)
        else:
            value = _string(v, where)
            if key == "policy" and value not in ("none", "warn", "require"):
                raise BlockError(f"{where}: want none, warn, or require, got {value!r}")
            # An empty defaults.attestation value is never unset, so an empty
            # path refuses rather than reading as no file (§4.7.11 Keys).
            if key in ("policy_file", "trusted_root_file") and value == "":
                raise BlockError(f"{where}: want a path, got an empty string")
            if key == "overlay" and value not in ("allow", "deny"):
                raise BlockError(f"{where}: want allow or deny, got {value!r}")
            if key == "root_max_age":
                try:
                    if parse_duration(value) < 0:
                        raise ValueError(value)
                except ValueError as exc:
                    raise BlockError(f"{where}: want a duration of zero or more, got {value!r}") from exc
            b.values[key] = value
    return b


def _layer_roots(v, where: str) -> dict[str, str]:
    if not _is_mapping(v):
        raise BlockError(f"{where}: want a mapping of layer IDs to roots")
    out: dict[str, str] = {}
    for k, r in v.value:
        # A layer ID is a string, so a key that YAML reads as another type,
        # such as 123, true, or ~, is a value of another type (§7.5).
        if not _is_scalar(k) or k.tag != _STR or not _is_scalar(r) or r.tag != _STR:
            raise BlockError(f"{where}: want a mapping of layer IDs to root strings")
        # A key that breaks the §4.6 layer ID rule names no layer, so the
        # policy does not load.
        if not valid_layer_id(k.value):
            raise BlockError(f"{where}: layer {k.value!r}: {LAYER_ID_RULE}")
        if k.value in out:
            raise BlockError(f"{where}: layer {k.value!r} is given twice")
        why = check_layer_root(r.value)
        if why:
            raise BlockError(f"{where}: layer {k.value!r}: {why}")
        out[k.value] = r.value
    return out


def _read(path: str, user: bool) -> Block | None:
    try:
        with open(path, "rb") as fh:
            raw = fh.read()
    except FileNotFoundError:
        return None
    except OSError as exc:
        raise BlockError(f"cannot read the file: {exc}") from exc
    # yaml.v3 skips a second byte order mark at the start of the stream and
    # then misreads the columns after it, so the Go reader refuses such a
    # file (checkLeadingMarks), and so does this one.
    if any(raw.startswith(m * 2) for m in _BOMS):
        raise BlockError("the file begins with a second byte order mark")
    doc = _compose(raw)
    _schema.decode(doc)
    key = _repeated_key(doc)
    if key is not None:
        raise BlockError(f"key {key!r} is given twice in one mapping")
    _key_form(doc)
    if user:
        _check_known(doc)
    if not _is_mapping(doc):
        return None
    defaults = _find(doc, "defaults")
    if defaults is None or not _is_mapping(defaults):
        return None
    node = _find(defaults, "attestation")
    if _is_null(node):
        return None
    return _decode(os.path.abspath(path), node)


def read_attestation_block(path: str, user: bool = False) -> Block | None:
    """Return the ``defaults.attestation`` block of one sync.yaml, or None.

    The file is read as Go's ``ReadAttestationBlock`` reads it: a YAML
    anchor or alias anywhere in the file refuses it before any value is
    read, and yaml.v3's schema decode of the whole file runs next
    (``_sync_schema``), so a scalar ``defaults`` and a top-level sequence
    refuse; then a key repeated in any mapping of the document, a block that is not a mapping, a key of the
    block of another name, and a value of another YAML type refuse. For the
    user's own file (``user``), a key the schema does not name at the top
    level or under ``defaults`` refuses as well. Every failure of the reader,
    whatever its kind, is a ``BlockError``. A file that does not exist or
    sets no block returns None.

    Spec: §7.5.2 (defaults.attestation), §4.7.11 (Known keys)
    """
    try:
        return _read(path, user)
    except BlockError:
        raise
    except Exception as exc:  # noqa: BLE001 - no failure of the reader escapes without a code
        raise BlockError(f"the file cannot be read as a sync.yaml: {type(exc).__name__}") from exc


def layer_verification_node(raw: bytes) -> tuple[bool, Any]:
    """Return ``defaults.require_layer_verification`` of one sync.yaml.

    The first member reports whether Go's config reader loads the file
    (``ReadConfigFile``), and the second is the key's node, ``None`` when the
    file does not set it. A file that does not load contributes nothing, as
    it contributes nothing to ``defaults.verify_signatures``.

    Spec: §4.7.10 (Layer verification setting), §7.5.2
    """
    try:
        doc = _compose(raw, stream_check=False)
        _schema.decode(doc)
    except Exception:  # noqa: BLE001 - every failure of the reader is a file that does not load
        return False, None
    if doc is None or not _is_mapping(doc):
        return True, None
    defaults = _find(doc, "defaults")
    if defaults is None or not _is_mapping(defaults):
        return True, None
    return True, _find(defaults, "require_layer_verification")


def layer_verification_value(node: Any, source: str) -> bool | None:
    """Read the node of ``defaults.require_layer_verification``.

    The port of ``pkg/sync.layerVerificationNode``. An untagged null and an
    untagged empty string are unset (``None``). An untagged YAML boolean is its
    value, and an untagged string is ``true`` or ``false`` exactly. A scalar
    with an explicit tag is accepted only as ``!!bool`` with a core spelling.
    Every other scalar, a sequence, and a mapping raise ``ValueError`` naming
    the value and ``source``.

    Spec: §4.7.10 (Layer verification setting)
    """
    prefix = "the layer verification setting must be true | false"
    if node is None:
        return None
    if _is_sequence(node) or _is_mapping(node):
        kind = "sequence" if _is_sequence(node) else "mapping"
        raise ValueError(f"{prefix}, got a YAML {kind} from {source}")
    core = _CORE_BOOLEANS.get(node.value)
    if getattr(node, "explicit", False):
        if node.tag == _BOOL and core is not None:
            return core
    elif node.tag == _NULL:
        return None
    elif node.tag == _BOOL and core is not None:
        return core
    elif node.tag == _STR:
        if node.value == "":
            return None
        if node.value in ("true", "false"):
            return node.value == "true"
    raise ValueError(f"{prefix}, got {node.value!r} from {source}")


# The YAML 1.2 core spellings of a boolean, which yaml.v3 decodes.
_CORE_BOOLEANS = {
    **{v: True for v in ("true", "True", "TRUE")},
    **{v: False for v in ("false", "False", "FALSE")},
}
