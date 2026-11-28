"""The ``defaults.attestation`` block of a ``sync.yaml``, read as Go reads it.

Spec: §7.5.2 (defaults.attestation), §4.7.11 (Known keys)

The block carries the protective policy of a user, so a form that the reader
does not follow must refuse rather than read as no block. The file is parsed
with PyYAML into a node graph, and the rules of ``pkg/sync``
(``ReadAttestationBlock``, ``CheckRepeatedKeys``, ``CheckKnownKeys``) apply
to it: a key repeated in any mapping of the document, a merge key included,
refuses the file; merge keys and anchors are followed as YAML reads them;
and a value must have the YAML type of its key. Plain scalars resolve by the
YAML 1.2 core schema, as Go's ``gopkg.in/yaml.v3`` resolves them, so ``yes``
is a string and not a boolean.
"""

from __future__ import annotations

import os
import re
from dataclasses import dataclass, field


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
    "on_unparseable",
    "min_server_version",
    "attestation",
)

_TAG = "tag:yaml.org,2002:"
_STR, _BOOL, _NULL, _MERGE = _TAG + "str", _TAG + "bool", _TAG + "null", _TAG + "merge"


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


def _loader():
    try:
        import yaml
    except ImportError as exc:  # pragma: no cover - PyYAML is a dependency of the package
        raise BlockError("the PyYAML package is not installed") from exc

    class Loader(yaml.SafeLoader):
        """A loader whose plain scalars resolve by the YAML 1.2 core schema."""

    Loader.yaml_implicit_resolvers = {}
    rules = [
        (_BOOL, r"^(?:true|True|TRUE|false|False|FALSE)$", "tTfF"),
        (_NULL, r"^(?:~|null|Null|NULL|)$", ["~", "n", "N", ""]),
        (_TAG + "int", r"^(?:[-+]?[0-9]+|0o[0-7]+|0x[0-9a-fA-F]+)$", "-+0123456789"),
        (
            _TAG + "float",
            r"^(?:[-+]?(?:\.[0-9]+|[0-9]+(?:\.[0-9]*)?)(?:[eE][-+]?[0-9]+)?|[-+]?\.(?:inf|Inf|INF)|\.(?:nan|NaN|NAN))$",
            "-+0123456789.",
        ),
        (_MERGE, r"^<<$", "<"),
    ]
    for tag, pattern, first in rules:
        Loader.add_implicit_resolver(tag, re.compile(pattern), list(first))
    return yaml, Loader


def _compose(raw: bytes):
    yaml, loader = _loader()
    try:
        return yaml.compose(raw, Loader=loader)
    except yaml.YAMLError as exc:
        raise BlockError(f"the file does not parse: {exc}") from exc


def _is_mapping(n) -> bool:
    return type(n).__name__ == "MappingNode"


def _is_scalar(n) -> bool:
    return type(n).__name__ == "ScalarNode"


def _is_sequence(n) -> bool:
    return type(n).__name__ == "SequenceNode"


def _repeated_key(n, seen: set[int]) -> str | None:
    """Return a scalar key that a mapping of the document gives twice."""
    if n is None or id(n) in seen:
        return None
    seen.add(id(n))
    if _is_mapping(n):
        keys: set[str] = set()
        for k, _ in n.value:
            if _is_scalar(k):
                if k.value in keys:
                    return k.value
                keys.add(k.value)
    if _is_mapping(n):
        children = [c for pair in n.value for c in pair]
    elif _is_sequence(n):
        children = list(n.value)
    else:
        children = []
    for c in children:
        key = _repeated_key(c, seen)
        if key is not None:
            return key
    return None


def _find(m, key: str):
    """Return the value of key in mapping m, following merge keys as YAML does."""
    for k, v in m.value:
        if _is_scalar(k) and k.value == key and k.tag != _MERGE:
            return v
    for k, v in m.value:
        if not (_is_scalar(k) and k.value == "<<" and k.tag == _MERGE):
            continue
        sources = v.value if _is_sequence(v) else [v]
        for src in sources:
            if _is_mapping(src):
                found = _find(src, key)
                if found is not None:
                    return found
    return None


def _is_null(n) -> bool:
    return n is None or (_is_scalar(n) and n.tag == _NULL)


def _check_known(top) -> None:
    for k, v in top.value:
        if not _is_scalar(k) or k.value not in TOP_KEYS:
            raise BlockError(f"unknown key {getattr(k, 'value', '?')!r} at the top level; the keys are {', '.join(TOP_KEYS)}")
    for k, v in top.value:
        if k.value == "defaults" and _is_mapping(v):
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
            if not _is_scalar(v) or v.tag != _BOOL:
                raise BlockError(f"{where}: want a boolean")
            b.values[key] = v.value in ("true", "True", "TRUE")
        elif key == "layer_roots":
            b.values[key] = _layer_roots(v, where)
        else:
            value = _string(v, where)
            if key == "policy" and value not in ("none", "warn", "require"):
                raise BlockError(f"{where}: want none, warn, or require, got {value!r}")
            if key == "overlay" and value not in ("allow", "deny"):
                raise BlockError(f"{where}: want allow or deny, got {value!r}")
            b.values[key] = value
    return b


def _layer_roots(v, where: str) -> dict[str, str]:
    if not _is_mapping(v):
        raise BlockError(f"{where}: want a mapping of layer IDs to roots")
    out: dict[str, str] = {}
    for k, r in v.value:
        if not _is_scalar(k) or not _is_scalar(r) or r.tag != _STR:
            raise BlockError(f"{where}: want a mapping of layer IDs to root strings")
        if k.value in out:
            raise BlockError(f"{where}: layer {k.value!r} is given twice")
        why = check_layer_root(r.value)
        if why:
            raise BlockError(f"{where}: layer {k.value!r}: {why}")
        out[k.value] = r.value
    return out


def read_attestation_block(path: str, user: bool = False) -> Block | None:
    """Return the ``defaults.attestation`` block of one sync.yaml, or None.

    A file that does not exist or sets no block returns None. A file that
    does not parse, a key repeated in any mapping of the document, a block
    that is not a mapping, a key of the block of another name, and a value
    of another YAML type raise ``BlockError``. For the user's own file
    (``user``), a top-level key or a key under ``defaults`` that the schema
    does not name raises as well, so a block written as a top-level
    ``attestation:``, as ``defaults.attestations:``, or under a merge key is
    refused rather than dropped.

    Spec: §7.5.2 (defaults.attestation), §4.7.11 (Known keys)
    """
    try:
        with open(path, "rb") as fh:
            raw = fh.read()
    except FileNotFoundError:
        return None
    except OSError as exc:
        raise BlockError(f"cannot read the file: {exc}") from exc
    doc = _compose(raw)
    key = _repeated_key(doc, set())
    if key is not None:
        raise BlockError(f"key {key!r} is given twice in one mapping")
    if not _is_mapping(doc):
        return None
    if user:
        _check_known(doc)
    defaults = _find(doc, "defaults")
    if defaults is None or not _is_mapping(defaults):
        return None
    node = _find(defaults, "attestation")
    if _is_null(node):
        return None
    return _decode(os.path.abspath(path), node)
