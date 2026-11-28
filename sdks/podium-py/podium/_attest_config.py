"""The attestation settings of an SDK client and the sources of its policy.

Spec: §4.7.11 (Policy sources, Trusted roots of a consumer, Policy load),
§6.6.2 (Locking), §7.5.2, §7.6.3, §13.12

The client reads its policy from every source that sets one. Its user
sources are the ``attestation_policy_file`` and ``attestation_policy``
arguments, the environment (``PODIUM_ATTESTATION_POLICY_FILE`` and
``PODIUM_ATTESTATION_POLICY``), and the ``defaults.attestation`` block of
``~/.podium/sync.yaml``. Its repository sources are the ``defaults.attestation``
block of the workspace ``.podium/sync.yaml`` and ``.podium/sync.local.yaml``.
The SDK reads no machine file. The settings resolve once, when the client is
constructed, as the §4.7.9 policy does.
"""

from __future__ import annotations

import os
import re
import warnings
from collections.abc import Mapping
from dataclasses import dataclass, field

from . import _attest_bundle as bundles
from . import _attest_policy as policy
from . import _config
from ._attest_failure import CODE_CONFIG_INVALID, AttestationFailure, policy_unavailable

_KEYS = ("policy", "policy_file", "trusted_root_file", "root_max_age", "overlay", "layer_roots", "pin_signers")
_USER_ONLY = ("trusted_root_file", "root_max_age", "overlay", "layer_roots")

DEFAULT_STALE_AFTER = 10.0

# Go's time.ParseDuration units in seconds.
_UNITS = {"ns": 1e-9, "us": 1e-6, "µs": 1e-6, "μs": 1e-6, "ms": 1e-3, "s": 1.0, "m": 60.0, "h": 3600.0}
_DURATION_PART = re.compile(r"([0-9]*(?:\.[0-9]*)?)(ns|us|µs|μs|ms|s|m|h)")


def parse_duration(text: str) -> float:
    """Parse a Go duration such as ``1m30s`` and return seconds.

    Raises ``ValueError`` for a value Go's ``time.ParseDuration`` refuses.
    """
    s = text
    sign = 1.0
    if s and s[0] in "+-":
        sign = -1.0 if s[0] == "-" else 1.0
        s = s[1:]
    if s == "0":
        return 0.0
    if not s:
        raise ValueError(f"invalid duration {text!r}")
    total = 0.0
    pos = 0
    while pos < len(s):
        m = _DURATION_PART.match(s, pos)
        if m is None or m.group(1) in ("", "."):
            raise ValueError(f"invalid duration {text!r}")
        total += float(m.group(1)) * _UNITS[m.group(2)]
        pos = m.end()
    return sign * total


def read_stale_after(environ: Mapping[str, str]) -> float:
    """Read ``PODIUM_LOCK_STALE_AFTER`` in seconds, validated at construction.

    Surrounding white space is removed, an empty value is the default of 10
    seconds, and a value that is not a duration of at least 10 seconds raises
    ``config.invalid`` naming the variable. Every client validates it, also
    one whose policy takes no lock.

    Spec: §6.6.2 (Locking), §13.12
    """
    raw = (environ.get("PODIUM_LOCK_STALE_AFTER") or "").strip()
    if not raw:
        return DEFAULT_STALE_AFTER
    try:
        value = parse_duration(raw)
    except ValueError:
        value = -1.0
    if value < DEFAULT_STALE_AFTER:
        raise AttestationFailure(
            CODE_CONFIG_INVALID, "", f"PODIUM_LOCK_STALE_AFTER must be a duration of at least 10s, got {raw!r}"
        )
    return value


def _bounded(environ: Mapping[str, str], name: str, default: int, most: int) -> int:
    raw = (environ.get(name) or "").strip()
    if not raw:
        return default
    if not re.fullmatch(r"[1-9][0-9]*", raw) or int(raw) > most:
        raise policy_unavailable(f"{name} must be a decimal integer from 1 to {most}, written in digits with no sign or leading zero, got {raw!r}")
    return int(raw)


# ---------------------------------------------------------------------------
# The defaults.attestation block of a sync.yaml.
# ---------------------------------------------------------------------------


class BlockError(ValueError):
    """A ``defaults.attestation`` block that the client cannot read."""


def _scalar(text: str, where: str) -> str | bool | None:
    """Read one plain or quoted YAML scalar of a block line."""
    v = text.strip()
    if v.startswith("'"):
        end = v.rfind("'")
        if end == 0 or v[end + 1 :].strip()[:1] not in ("", "#"):
            raise BlockError(f"{where}: an unterminated quoted value")
        return v[1:end].replace("''", "'")
    if v.startswith('"'):
        m = re.match(r'"((?:[^"\\]|\\.)*)"\s*(?:#.*)?$', v)
        if m is None:
            raise BlockError(f"{where}: an unterminated quoted value")
        return _unescape(m.group(1), where)
    v = re.split(r"\s#", v, maxsplit=1)[0].strip()
    if v[:1] in ("&", "*", "!", "|", ">", "{", "[", "%", "@", "`"):
        raise BlockError(f"{where}: a value in a form the client does not read")
    if v in ("", "~", "null", "Null", "NULL"):
        return None
    if v in ("true", "True", "TRUE"):
        return True
    if v in ("false", "False", "FALSE"):
        return False
    return v


_ESCAPES = {'"': '"', "\\": "\\", "/": "/", "n": "\n", "t": "\t", "r": "\r", "0": "\0", " ": " "}


def _unescape(body: str, where: str) -> str:
    out = []
    i = 0
    while i < len(body):
        ch = body[i]
        if ch == "\\":
            nxt = body[i + 1 : i + 2]
            if nxt not in _ESCAPES:
                raise BlockError(f"{where}: an escape the client does not read")
            out.append(_ESCAPES[nxt])
            i += 2
            continue
        out.append(ch)
        i += 1
    return "".join(out)


def _indent(line: str) -> int:
    return len(line) - len(line.lstrip(" "))


def _content_lines(text: str) -> list[str]:
    out = []
    for raw in text.splitlines():
        if "\t" in raw[: _indent(raw) + 1]:
            raise BlockError("a tab in the indentation")
        if raw.strip() and not raw.lstrip().startswith("#"):
            out.append(raw.rstrip())
    return out


def _children(lines: list[str], start: int, parent_indent: int) -> tuple[list[tuple[str, str, int]], int]:
    """Return the ``key: rest`` children of the block at start, and the index after it."""
    out: list[tuple[str, str, int]] = []
    i = start
    child = None
    while i < len(lines) and _indent(lines[i]) > parent_indent:
        line = lines[i]
        ind = _indent(line)
        if child is None:
            child = ind
        if ind == child:
            key, sep, rest = line.strip().partition(":")
            if not sep or rest[:1] not in ("", " "):
                raise BlockError(f"the line {line.strip()!r} is not a key and a value")
            out.append((_scalar_key(key), rest, i))
        elif ind < child:
            raise BlockError("an indentation that matches no key")
        i += 1
    return out, i


def _scalar_key(key: str) -> str:
    key = key.strip()
    if key[:1] in ("'", '"'):
        return key[1:-1]
    return key


def read_attestation_block(path: str) -> dict[str, object] | None:
    """Return the ``defaults.attestation`` block of one sync.yaml, or None.

    The client carries no YAML parser, so it reads the block mapping form
    that §7.5.2 shows: scalar keys, plain or quoted scalar values, and the
    ``layer_roots`` mapping. A block that is not a mapping, a key of another
    name, a key twice, a value of another type, and a form the client does
    not read raise ``BlockError``. A file that holds no block returns None.

    Spec: §7.5.2 (defaults.attestation)
    """
    try:
        with open(path, encoding="utf-8") as fh:
            text = fh.read()
    except FileNotFoundError:
        return None
    except (OSError, UnicodeDecodeError) as exc:
        raise BlockError(f"cannot read the file: {exc}") from exc
    lines = _content_lines(text)
    top = [(i, line) for i, line in enumerate(lines) if _indent(line) == 0]
    defaults = [i for i, line in top if re.match(r"defaults\s*:", line)]
    if not defaults:
        return None
    if len(defaults) > 1:
        raise BlockError("the file holds defaults twice")
    keys, _ = _children(lines, defaults[0] + 1, 0)
    found = [(rest, i) for key, rest, i in keys if key == "attestation"]
    if not found:
        return None
    if len(found) > 1:
        raise BlockError("defaults holds attestation twice")
    rest, at = found[0]
    head = _scalar(rest, "defaults.attestation")
    entries, _ = _children(lines, at + 1, _indent(lines[at]))
    if head is not None or (not entries and rest.strip()):
        raise BlockError("defaults.attestation is not a mapping")
    out: dict[str, object] = {}
    for key, value, i in entries:
        where = f"defaults.attestation.{key}"
        if key not in _KEYS:
            raise BlockError(f"defaults.attestation holds the unknown key {key!r}")
        if key in out:
            raise BlockError(f"defaults.attestation holds {key!r} twice")
        if key == "layer_roots":
            out[key] = _layer_roots(lines, i, value, where)
            continue
        v = _scalar(value, where)
        if key == "pin_signers":
            if not isinstance(v, bool) and v is not None:
                raise BlockError(f"{where} is not a boolean")
        elif v is not None and not isinstance(v, str):
            raise BlockError(f"{where} is not a string")
        if v is not None:
            out[key] = v
    return out


def _layer_roots(lines: list[str], at: int, rest: str, where: str) -> dict[str, str]:
    if rest.strip() == "{}":
        return {}
    if _scalar(rest, where) is not None:
        raise BlockError(f"{where} is not a mapping")
    entries, _ = _children(lines, at + 1, _indent(lines[at]))
    out: dict[str, str] = {}
    for key, value, _ in entries:
        v = _scalar(value, f"{where}.{key}")
        if not isinstance(v, str) or key in out:
            raise BlockError(f"{where}.{key} is not a string, or is given twice")
        out[key] = v
    return out


# ---------------------------------------------------------------------------
# The policy of a client.
# ---------------------------------------------------------------------------


@dataclass
class Settings:
    """The resolved attestation settings of a client."""

    policy: policy.Policy
    overlay: str = ""
    max_bytes: int = 1 << 20
    fetch_timeout: float = 30.0
    stale_after: float = DEFAULT_STALE_AFTER
    notes: list[str] = field(default_factory=list)


def _production_root() -> bundles.Root:
    """Return the public-good root that the library keeps and refreshes.

    The library refreshes it from the Sigstore TUF repository and caches it
    in its own directory under the platform home.
    """
    try:
        from sigstore.models import ClientTrustConfig

        inner = ClientTrustConfig.production().trusted_root._inner
        return bundles.Root(inner.to_json().encode("utf-8"))
    except Exception as exc:  # noqa: BLE001 - every failure leaves no root
        raise policy_unavailable(f"the public-good trusted root cannot be obtained: {exc}") from exc


def _files(value: object) -> list[str]:
    if value is None:
        return []
    if isinstance(value, str):
        return [value] if value else []
    if isinstance(value, (list, tuple)) and all(isinstance(v, str) and v for v in value):
        return list(value)
    raise policy_unavailable("attestation_policy_file must be a path or a list of paths")


def resolve(
    arg_files: object,
    arg_mode: str | None,
    environ: Mapping[str, str],
    cwd: str,
    home: str | None,
) -> Settings:
    """Resolve the client's attestation settings and load its policy.

    Every policy file that a source names loads, whatever the modes, and a
    file that cannot be read or that breaks a rule raises
    ``config.attestation_policy_unavailable``. Under a policy above
    ``none``, a certificate signer needs the ``podium-sdk[attest]`` extra,
    and a signer on an instance that requires no transparency log is refused
    with the instance named, because the library requires a log entry in
    every bundle.

    Spec: §4.7.11 (Policy sources, Policy load), §7.6.3
    """
    s = Settings(policy=policy.no_policy())
    s.max_bytes = _bounded(environ, "PODIUM_ATTESTATION_MAX_BYTES", 1 << 20, 1 << 30)
    raw_timeout = (environ.get("PODIUM_ATTESTATION_FETCH_TIMEOUT") or "").strip()
    if raw_timeout:
        try:
            s.fetch_timeout = parse_duration(raw_timeout)
        except ValueError:
            s.fetch_timeout = 0.0
        if s.fetch_timeout <= 0:
            raise policy_unavailable(f"PODIUM_ATTESTATION_FETCH_TIMEOUT must be a duration above zero, such as 30s, got {raw_timeout!r}")
    s.stale_after = read_stale_after(environ)

    env_root = (environ.get("PODIUM_ATTESTATION_TRUSTED_ROOT_FILE") or "").strip()
    production = policy.PublicGoodRoot(load=_production_root)
    shared = policy.PublicGoodRoot(path=os.path.join(cwd, env_root)) if env_root else production

    def load(paths: list[str], base: str, pg: policy.PublicGoodRoot) -> list[policy.PolicyFile]:
        return [policy.load_policy_file(p if os.path.isabs(p) else os.path.join(base, p), pg) for p in paths]

    sources: list[policy.Source] = []
    sources.append(
        policy.Source(
            policy.USER,
            "the client argument",
            policy.parse_mode(arg_mode or "", "attestation_policy"),
            load(_files(arg_files), cwd, shared),
        )
    )
    sources.append(
        policy.Source(
            policy.USER,
            "the environment",
            policy.parse_mode((environ.get("PODIUM_ATTESTATION_POLICY") or "").strip(), "PODIUM_ATTESTATION_POLICY"),
            load(_files((environ.get("PODIUM_ATTESTATION_POLICY_FILE") or "").strip()), cwd, shared),
        )
    )
    user_file = os.path.join(home, ".podium", "sync.yaml") if home else ""
    workspace = _config.discover_workspace(cwd)
    scopes: list[tuple[str, str]] = []
    if user_file:
        scopes.append((policy.USER, user_file))
    if workspace and (not home or os.path.abspath(workspace) != os.path.abspath(home)):
        for name in ("sync.yaml", "sync.local.yaml"):
            scopes.append((policy.REPOSITORY, os.path.join(workspace, ".podium", name)))
    for cls, path in scopes:
        try:
            block = read_attestation_block(path)
        except BlockError as exc:
            raise policy_unavailable(f"{path}: {exc}") from exc
        if not block:
            continue
        base = os.path.dirname(path)
        pg = shared
        if cls == policy.USER:
            if block.get("trusted_root_file") and not env_root:
                pg = policy.PublicGoodRoot(path=os.path.join(base, str(block["trusted_root_file"])))
            overlay = str(block.get("overlay") or "")
            if overlay not in ("", "allow", "deny"):
                raise policy_unavailable(f"{path}: defaults.attestation.overlay is {overlay!r}, not allow or deny")
            s.overlay = overlay
            if block.get("root_max_age"):
                try:
                    parse_duration(str(block["root_max_age"]))
                except ValueError as exc:
                    raise policy_unavailable(f"{path}: defaults.attestation.root_max_age is not a duration") from exc
        else:
            for key in _USER_ONLY:
                if key in block:
                    warnings.warn(
                        f"defaults.attestation.{key} in {path} takes effect only from ~/.podium/sync.yaml; ignored",
                        RuntimeWarning,
                        stacklevel=4,
                    )
        sources.append(
            policy.Source(
                cls,
                path,
                policy.parse_mode(str(block.get("policy") or ""), f"{path}: defaults.attestation.policy"),
                load(_files(block.get("policy_file")), base, pg),
            )
        )
    s.policy = policy.Policy(sources)
    if s.policy.above_none():
        _check_library(s.policy)
    return s


def _check_library(pol: policy.Policy) -> None:
    """Refuse a policy the Python library cannot verify (§7.6.3).

    Spec: §7.6.3
    """
    certificate = False
    for f, _ in pol.files:
        for ps in f.document.signers():
            if ps.signer.public_key:
                continue
            certificate = True
            inst = next((i for i in f.document.instances if i.name == ps.instance), None)
            if inst is not None and not inst.transparency_log:
                raise policy_unavailable(
                    f"policy file {f.path}: instance {inst.name!r} requires no transparency log, and the Python "
                    "library verifies only bundles that carry a log entry"
                )
            if ps.instance == policy.PUBLIC_GOOD and f.public_good is not None and f.public_good.path:
                f.public_good.get()
    if certificate:
        try:
            bundles.load_sigstore()
        except ImportError as exc:
            raise policy_unavailable(str(exc)) from exc
