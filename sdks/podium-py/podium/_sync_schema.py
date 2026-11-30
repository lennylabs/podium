"""yaml.v3's decode of a sync.yaml into the schema, for its refusals alone.

Spec: §7.5.2 (defaults.attestation)

Go's block reader decodes the whole file into ``pkg/sync.SyncConfig`` with
``yaml.Unmarshal`` before it reads the block, and a file that decode refuses
loads for no consumer. This module walks the node graph as yaml.v3's
``decoder.unmarshal`` walks it (gopkg.in/yaml.v3 v3.0.1, decode.go) and
raises ``BlockError`` where that decode fails:

- the excessive-aliasing rule: every ``unmarshal`` call counts, a call made
  below an alias counts as aliased, and once more than 100 calls are aliased
  and more than 1,000 made, an aliased share above ``allowed_alias_ratio``
  refuses the file, so a billion-laughs file and a long merge chain refuse;
- a type error, such as a scalar ``defaults``, a top-level sequence, a
  sequence where a string goes, or a key repeated in a decoded mapping;
- an explicit tag on a scalar that its value does not resolve to, such as
  ``!!int abc``, and a ``!!binary`` scalar that is not base64;
- a merge of a value that is not a mapping.

Values are not built; the walk keeps only what the counts and the merge
bookkeeping need. It runs iteratively, each ``unmarshal`` call a generator
on an explicit stack, so a chain of thousands of aliases cannot exhaust the
interpreter's stack.
"""

from __future__ import annotations

import base64
import binascii

# Decode targets: a type is one of these names, or a tuple
# ("struct", fields), ("map", key, elem), or ("slice", elem).
STRING, BOOL, NODE, DURATION, IFACE = "string", "bool", "node", "duration", "iface"

_GIT = ("struct", {"remote": STRING, "branch": STRING})
_PLUGIN = ("struct", {"name": STRING, "description": STRING, "include": ("slice", STRING),
                      "exclude": ("slice", STRING), "type": ("slice", STRING)})
_COMMAND = ("struct", {"run": ("slice", STRING), "sh": STRING, "skip_if_no_changes": BOOL,
                       "continue_on_error": BOOL, "timeout": DURATION})
_WORKFLOW = ("struct", {k: ("slice", _COMMAND) for k in ("prepare", "publish", "prepare_on_error", "publish_on_error")})
_TARGET = ("struct", {
    "id": STRING, "kind": STRING, "harness": STRING, "target": STRING, "profile": STRING,
    "include": ("slice", STRING), "exclude": ("slice", STRING), "type": ("slice", STRING),
    "harnesses": ("slice", STRING), "git": _GIT, "commit_message": STRING, "identity": STRING,
    "plugins": ("slice", _PLUGIN), "workflow": _WORKFLOW,
})
_PROFILE = ("struct", {"include": ("slice", STRING), "exclude": ("slice", STRING), "type": ("slice", STRING),
                       "target": STRING, "harness": STRING, "min_server_version": STRING})
_DEFAULTS = ("struct", {**{k: STRING for k in ("registry", "harness", "target", "profile", "identity",
                                               "verify_signatures", "on_unparseable", "min_server_version")},
                        "attestation": NODE})
SYNC_CONFIG = ("struct", {"defaults": _DEFAULTS, "listing_budgets": NODE,
                          "profiles": ("map", STRING, _PROFILE), "targets": ("slice", _TARGET)})

_RATIO_LOW, _RATIO_HIGH = 400_000, 4_000_000
_TRUE_11 = ("y", "Y", "yes", "Yes", "YES", "on", "On", "ON")
_FALSE_11 = ("n", "N", "no", "No", "NO", "off", "Off", "OFF")
_RESOLVABLE = ("", "str", "bool", "int", "float", "null", "timestamp")


def allowed_alias_ratio(decode_count: int) -> float:
    """Port of yaml.v3's allowedAliasRatio."""
    if decode_count <= _RATIO_LOW:
        return 0.99
    if decode_count >= _RATIO_HIGH:
        return 0.10
    return 0.99 - 0.89 * ((decode_count - _RATIO_LOW) / float(_RATIO_HIGH - _RATIO_LOW))


class _TypeError(Exception):
    pass


def _short(tag: str) -> str:
    from ._sync_yaml import _TAG

    return tag[len(_TAG):] if tag and tag.startswith(_TAG) else (tag or "")


class _Decoder:
    def __init__(self) -> None:
        from . import _sync_yaml as y

        self.y = y
        self.decode_count = 0
        self.alias_count = 0
        self.alias_depth = 0
        self.aliases: set[int] = set()
        self.merged: set | None = None
        self.terror = False

    def fail(self, why: str) -> None:
        raise self.y.BlockError(f"the sync.yaml schema decode refuses the file: {why}")

    # Each method is a generator: it yields (node, type) to have that
    # unmarshal call run, receives (good, token), and returns (good, token).

    def unmarshal(self, n, t):
        self.decode_count += 1
        if self.alias_depth > 0:
            self.alias_count += 1
        if (
            self.alias_count > 100
            and self.decode_count > 1000
            and self.alias_count / self.decode_count > allowed_alias_ratio(self.decode_count)
        ):
            self.fail("document contains excessive aliasing")
        if t == NODE:
            return True, None
        if isinstance(n, self.y.AliasRef):
            if id(n) in self.aliases:
                self.fail(f"anchor {n.value!r} value contains itself")
            self.aliases.add(id(n))
            self.alias_depth += 1
            result = yield (n.target, t)
            self.alias_depth -= 1
            self.aliases.discard(id(n))
            return result
        null = self.y._is_scalar(n) and n.tag == self.y._NULL
        if t == DURATION and not null:
            return self._duration(n)
        if self.y._is_scalar(n):
            return self._scalar(n, t)
        if self.y._is_mapping(n):
            return (yield from self._mapping(n, t))
        return (yield from self._sequence(n, t))

    def _resolve(self, n) -> tuple[str, str]:
        """Port of yaml.v3's resolve for a scalar's tag and value: (short tag, value)."""
        # indicatedString: the tag is !!str, which an untagged quoted or
        # block scalar takes from the loader.
        if _short(n.tag) == "str":
            return "str", n.value
        tag = _short(n.tag)
        if not getattr(n, "explicit", False):
            return tag, n.value
        if tag not in _RESOLVABLE:
            if tag == "binary":
                # yaml.v3 decodes a !!binary scalar into a string field as
                # its decoded bytes, so "timeout: !!binary MzBz" is "30s".
                try:
                    data = base64.b64decode("".join(n.value.split("\n")).replace("\r", ""), validate=True)
                except (binascii.Error, ValueError):
                    self.fail("!!binary value contains invalid base64 data")
                return tag, data.decode("utf-8", "surrogateescape")
            return tag, n.value
        rtag = _short(self.y.go_tag(n.value, timestamps=tag in ("", "timestamp")))
        if rtag != tag and not (tag == "float" and rtag == "int"):
            self.fail(f"cannot decode {rtag} {n.value!r} as a {tag}")
        return rtag, n.value

    def _scalar(self, n, t):
        tag, value = self._resolve(n)
        if tag == "null":
            return t in (IFACE,) or isinstance(t, tuple) and t[0] in ("map", "slice"), ("null", None)
        if t in (STRING, IFACE):
            return True, (tag, value)
        if t == BOOL:
            if tag == "bool" or (tag not in _RESOLVABLE or tag == "str") and value in _TRUE_11 + _FALSE_11:
                return True, (tag, value)
        self.terror = True
        return False, None

    def _duration(self, n):
        # Duration.UnmarshalYAML decodes the node into a string with a decoder
        # of its own and parses it; no call of this decoder is made.
        from ._duration import parse_duration

        n = self.y.deref(n)
        if not self.y._is_scalar(n):
            self.fail("timeout: expected a duration string")
        try:
            parse_duration(self._resolve(n)[1])
        except ValueError:
            self.fail("timeout: invalid duration")
        return True, None

    def _sequence(self, n, t):
        if t == IFACE:
            elem = IFACE
        elif isinstance(t, tuple) and t[0] == "slice":
            elem = t[1]
        else:
            self.terror = True
            return False, None
        for c in n.value:
            yield (c, elem)
        return True, ("seq", None)

    def _is_merge(self, k) -> bool:
        # isMerge in decode.go: a plain << or one tagged !!merge; a quoted
        # "<<" is a string key, which the loader tags !!str.
        return self.y._is_scalar(k) and k.value == "<<" and _short(k.tag) == "merge"

    def _unique(self, n) -> bool:
        seen: set[tuple[str, str]] = set()
        for k, _ in n.value:
            kind = type(k).__name__
            ident = (kind, k.value if isinstance(k.value, str) else "")
            if ident in seen:
                self.terror = True
                return False
            seen.add(ident)
        return True

    def _mapping(self, n, t):
        if not self._unique(n):
            return False, None
        if isinstance(t, tuple) and t[0] == "struct":
            return (yield from self._mapping_struct(n, t[1]))
        if t == IFACE:
            key_t, elem_t = IFACE, IFACE
        elif isinstance(t, tuple) and t[0] == "map":
            key_t, elem_t = t[1], t[2]
        else:
            self.terror = True
            return False, None
        merged, self.merged = self.merged, None
        merge_node = None
        for k, v in n.value:
            if self._is_merge(k):
                merge_node = v
                continue
            good, token = yield (k, key_t)
            if not good:
                continue
            if merged is not None:
                if token in merged:
                    continue
                merged.add(token)
            # A collection key is invalid; a scalar key tagged !!seq or !!map,
            # whose token carries its value, decodes as the scalar it is.
            if token is not None and token[1] is None and token[0] in ("map", "seq"):
                self.fail("invalid map key")
            yield (v, elem_t)
        self.merged = merged
        if merge_node is not None:
            yield from self._merge(n, merge_node, t)
        return True, ("map", None)

    def _mapping_struct(self, n, fields: dict):
        merged, self.merged = self.merged, None
        merge_node = None
        done: set[str] = set()
        for k, v in n.value:
            if self._is_merge(k):
                merge_node = v
                continue
            good, token = yield (k, STRING)
            if not good:
                continue
            name = token[1]
            if merged is not None:
                if ("str", name) in merged:
                    continue
                merged.add(("str", name))
            if name in fields:
                if name in done:
                    self.terror = True
                    continue
                done.add(name)
                yield (v, fields[name])
        self.merged = merged
        if merge_node is not None:
            yield from self._merge(n, merge_node, ("struct", fields))
        return True, ("map", None)

    def _merge(self, parent, merge, t):
        merged = self.merged
        if merged is None:
            self.merged = set()
            for k, _ in parent.value:
                good, token = yield (k, IFACE)
                if good:
                    self.merged.add(token)
        y = self.y
        if y._is_mapping(merge):
            yield (merge, t)
        elif isinstance(merge, y.AliasRef):
            if not y._is_mapping(merge.target):
                self.fail("map merge requires map or sequence of maps as the value")
            yield (merge, t)
        elif y._is_sequence(merge):
            for item in merge.value:
                target = item.target if isinstance(item, y.AliasRef) else item
                if not y._is_mapping(target):
                    self.fail("map merge requires map or sequence of maps as the value")
                yield (item, t)
        else:
            self.fail("map merge requires map or sequence of maps as the value")
        self.merged = merged


def decode(doc) -> None:
    """Run yaml.v3's decode of a document into ``SyncConfig``; raise ``BlockError`` where it fails.

    Spec: §7.5.2 (defaults.attestation)
    """
    if doc is None:
        return
    d = _Decoder()
    d.decode_count = 1  # the document node
    stack = [d.unmarshal(doc, SYNC_CONFIG)]
    sent = None
    while stack:
        try:
            node, typ = stack[-1].send(sent)
        except StopIteration as stop:
            stack.pop()
            sent = stop.value
            continue
        stack.append(d.unmarshal(node, typ))
        sent = None
    if d.terror:
        d.fail("a value does not have the type its key takes")
