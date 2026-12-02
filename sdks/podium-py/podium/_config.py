"""Client-side ``sync.yaml`` registry resolution (spec §7.5.2, §13.10).

This module reads the single ``defaults:`` mapping the client needs from
each file that Go's config reader loads (``_sync_yaml.config_loads``); a
file that it refuses, such as one that does not parse or holds a YAML
anchor, contributes nothing, as in Go. It mirrors the Go client's
merged-config lookup: the registry resolves from ``PODIUM_REGISTRY``
first, then the project-local, project-shared, and user-global
``sync.yaml`` scopes in descending precedence.
"""

from __future__ import annotations

import os

_PODIUM_DIR = ".podium"


def discover_workspace(start: str) -> str | None:
    """Walk up from ``start`` to the first directory holding ``.podium/``.

    spec §7.5.2 — the workspace is the nearest ancestor with a
    ``.podium/`` directory. Returns ``None`` when none is found.
    """
    if not start:
        return None
    cur = os.path.abspath(start)
    while True:
        if os.path.isdir(os.path.join(cur, _PODIUM_DIR)):
            return cur
        parent = os.path.dirname(cur)
        if parent == cur:
            return None
        cur = parent


def _scalar(value: str) -> str:
    """Decode a YAML scalar value: strip quotes and any inline comment."""
    v = value.strip()
    if v and v[0] in "\"'":
        quote = v[0]
        end = v.find(quote, 1)
        return v[1:end] if end != -1 else v[1:]
    # An unquoted inline comment starts at " #" per YAML; a registry URL
    # never contains a bare " #", so this is safe for the defaults block.
    idx = v.find(" #")
    if idx != -1:
        v = v[:idx]
    return v.strip()


def _parse_defaults(text: str) -> dict[str, str]:
    """Parse the top-level ``defaults:`` mapping from a sync.yaml document."""
    defaults: dict[str, str] = {}
    in_defaults = False
    base_indent: int | None = None
    for raw in text.splitlines():
        if not raw.strip() or raw.lstrip().startswith("#"):
            continue
        indent = len(raw) - len(raw.lstrip(" "))
        stripped = raw.strip()
        if indent == 0:
            in_defaults = stripped.startswith("defaults:")
            base_indent = None
            continue
        if not in_defaults:
            continue
        if base_indent is None:
            base_indent = indent
        if indent < base_indent:
            in_defaults = False
            continue
        key, sep, val = stripped.partition(":")
        if sep:
            defaults[key.strip()] = _scalar(val)
    return defaults


def read_registry(path: str) -> str:
    """Return ``defaults.registry`` from one sync.yaml file, or ``""``."""
    return _read_defaults(path).get("registry", "")


def resolve_registry(env_registry: str | None, cwd: str, home: str | None) -> str:
    """Resolve the registry across all §7.5.2 scopes.

    Precedence (highest first): ``PODIUM_REGISTRY``, the workspace
    ``.podium/sync.local.yaml``, the workspace ``.podium/sync.yaml``, and
    the user-global ``~/.podium/sync.yaml``. Returns ``""`` when unset
    across every scope, which the caller surfaces as ``config.no_registry``.
    """
    if env_registry:
        return env_registry
    for path in _scope_paths(cwd, home):
        registry = read_registry(path)
        if registry:
            return registry
    return ""


def _read_defaults(path: str) -> dict[str, str]:
    """Return the ``defaults:`` mapping of one sync.yaml file, or ``{}``.

    A file that cannot be read, and a file that Go's config reader does not
    load, return ``{}``, as ``registryFromSyncYAML`` and
    ``VerifySignaturesSetting`` skip such a file (§7.5.2).
    """
    from . import _sync_yaml

    try:
        with open(path, "rb") as fh:
            raw = fh.read()
        text = raw.decode("utf-8")
    except (OSError, UnicodeDecodeError):
        return {}
    if not _sync_yaml.config_loads(raw):
        return {}
    return _parse_defaults(text)


def _scope_paths(cwd: str, home: str | None) -> list[str]:
    """List the §7.5.2 sync.yaml files, highest precedence first."""
    paths: list[str] = []
    workspace = discover_workspace(cwd)
    if workspace:
        paths.append(os.path.join(workspace, _PODIUM_DIR, "sync.local.yaml"))
        paths.append(os.path.join(workspace, _PODIUM_DIR, "sync.yaml"))
    if home:
        paths.append(os.path.join(home, _PODIUM_DIR, "sync.yaml"))
    return paths


def read_verify_signatures(cwd: str, home: str | None) -> tuple[str | None, str | None]:
    """Resolve ``defaults.verify_signatures`` across the §7.5.2 scopes.

    Spec: §4.7.9, §7.5.2

    Returns the first non-empty value with the path of the file that carried
    it, or ``(None, None)`` when no scope sets it. The precedence is the
    workspace ``sync.local.yaml``, the workspace ``sync.yaml``, and then the
    user-global file, as in ``pkg/sync.VerifySignaturesSetting``. The caller
    validates the value and names the path in its error or warning.
    """
    for path in _scope_paths(cwd, home):
        value = _read_defaults(path).get("verify_signatures", "")
        if value:
            return value, path
    return None, None


def read_layer_verification(cwd: str, home: str | None) -> tuple[bool | None, str | None]:
    """Resolve ``defaults.require_layer_verification`` across the §7.5.2 scopes.

    Spec: §4.7.10 (Layer verification setting), §7.5.2

    The scopes are those of ``defaults.verify_signatures``, and the first file
    that sets the key decides, as in ``pkg/sync.LayerVerificationSetting``. A
    file that cannot be read or that Go's config reader does not load
    contributes nothing. Returns the value with the path of the file that set
    it, or ``(None, None)`` when no scope sets it. An invalid value raises
    ``ValueError`` naming the value and the file.
    """
    from . import _sync_yaml

    for path in _scope_paths(cwd, home):
        try:
            with open(path, "rb") as fh:
                raw = fh.read()
        except OSError:
            continue
        loads, node = _sync_yaml.layer_verification_node(raw)
        if not loads:
            continue
        value = _sync_yaml.layer_verification_value(node, f"defaults.require_layer_verification in {path}")
        if value is not None:
            return value, path
    return None, None
