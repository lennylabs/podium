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
import time
import warnings
from collections.abc import Mapping
from dataclasses import dataclass, field

from . import _attest_bundle as bundles
from . import _attest_policy as policy
from . import _config, _sync_yaml
from ._attest_failure import (
    CODE_ATTESTATION_ROOT_STALE,
    CODE_CONFIG_INVALID,
    CODE_POLICY_UNAVAILABLE,
    AttestationFailure,
    fail,
    policy_unavailable,
)

DEFAULT_ROOT_MAX_AGE = 2160 * 3600.0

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


@dataclass
class Settings:
    """The resolved attestation settings of a client."""

    policy: policy.Policy
    overlay: str = ""
    max_bytes: int = 1 << 20
    fetch_timeout: float = 30.0
    stale_after: float = DEFAULT_STALE_AFTER
    notes: list[str] = field(default_factory=list)


def _cached_root_age() -> float:
    """Return the age in seconds of the library's cached public-good root."""
    from sigstore._internal.tuf import DEFAULT_TUF_URL, TrustUpdater

    path = TrustUpdater(DEFAULT_TUF_URL, True).get_trusted_root_path()
    return time.time() - os.path.getmtime(path)


def production_root(max_age: float):
    """Return the loader of the public-good root that the library keeps.

    The library refreshes the root from the Sigstore TUF repository and
    caches it under the platform home. When the refresh fails, the cached
    copy serves while it is younger than ``max_age`` seconds (zero removes
    the limit), counted from the time the library last wrote it; an older
    copy fails each check with ``materialize.attestation_root_stale``, as the
    Go consumers fail on a root past ``PODIUM_SIGSTORE_ROOT_MAX_AGE``, because
    such a root can list a key the Sigstore project has withdrawn. A root
    that cannot be obtained at all raises
    ``config.attestation_policy_unavailable``.

    Spec: §4.7.11 (Maximum age), §7.6.3
    """

    def load() -> bundles.Root:
        try:
            from sigstore.models import ClientTrustConfig
        except ImportError as exc:
            raise policy_unavailable(str(exc)) from exc
        try:
            inner = ClientTrustConfig.production().trusted_root._inner
        except Exception:  # noqa: BLE001 - a failed refresh falls back to the cached copy
            try:
                inner = ClientTrustConfig.production(offline=True).trusted_root._inner
                age = _cached_root_age()
            except Exception as exc:  # noqa: BLE001 - no copy at all leaves no root
                raise policy_unavailable(f"the public-good trusted root cannot be obtained: {exc}") from exc
            if max_age > 0 and age > max_age:
                raise fail(CODE_ATTESTATION_ROOT_STALE, "", "the cached public-good root is past its maximum age")
        return bundles.Root(inner.to_json().encode("utf-8"))

    return load


def _duration_setting(value: str, name: str) -> float:
    """Read a Go duration of zero or more, refusing another value."""
    try:
        d = parse_duration(value)
    except ValueError:
        d = -1.0
    if d < 0:
        raise policy_unavailable(f"{name} must be a duration of zero or more, such as 2160h, got {value!r}")
    return d


def _workspace_file_counts(path: str, workspace: str, cwd: str) -> bool:
    """Apply the workspace-file rule: the file counts only where its owner wrote it.

    A workspace file counts when its workspace is the working directory,
    neither the file nor its ``.podium`` directory is a symbolic link, and
    the user of the process owns the file by its own lstat. Any other file,
    such as an ancestor's ``/tmp/.podium/sync.yaml`` that another local user
    placed, is ignored with a warning.

    Spec: §7.6.3
    """
    if not os.path.lexists(path):
        return False
    reason = ""
    if os.path.realpath(workspace) != os.path.realpath(cwd):
        reason = "it lies in an ancestor of the working directory"
    elif os.path.islink(os.path.dirname(path)) or os.path.islink(path):
        reason = "it or its .podium directory is a symbolic link"
    elif hasattr(os, "getuid") and os.lstat(path).st_uid != os.getuid():
        reason = "another user owns it"
    if reason:
        warnings.warn(
            f"{CODE_POLICY_UNAVAILABLE} (constraint workspace_file): {path} is ignored, because {reason}",
            RuntimeWarning,
            stacklevel=5,
        )
        return False
    return True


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
    env_age = (environ.get("PODIUM_SIGSTORE_ROOT_MAX_AGE") or "").strip()
    max_age = _duration_setting(env_age, "PODIUM_SIGSTORE_ROOT_MAX_AGE") if env_age else DEFAULT_ROOT_MAX_AGE
    production = policy.PublicGoodRoot(load=production_root(max_age))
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
            path = os.path.join(workspace, ".podium", name)
            if _workspace_file_counts(path, workspace, cwd):
                scopes.append((policy.REPOSITORY, path))
    for cls, path in scopes:
        try:
            block = _sync_yaml.read_attestation_block(path, user=cls == policy.USER)
        except _sync_yaml.BlockError as exc:
            raise policy_unavailable(f"{path}: {exc}") from exc
        if not block:
            continue
        base = os.path.dirname(path)
        pg = shared
        if cls == policy.USER:
            file_age = max_age
            if block.get("root_max_age") is not None:
                file_age = _duration_setting(str(block.get("root_max_age")), f"{path}: defaults.attestation.root_max_age")
            if not env_root:
                if block.get("trusted_root_file"):
                    pg = policy.PublicGoodRoot(path=os.path.join(base, str(block.get("trusted_root_file"))))
                elif not env_age and block.get("root_max_age") is not None:
                    pg = policy.PublicGoodRoot(load=production_root(file_age))
            overlay = str(block.get("overlay") or "")
            if overlay not in ("", "allow", "deny"):
                raise policy_unavailable(f"{path}: defaults.attestation.overlay is {overlay!r}, not allow or deny")
            s.overlay = overlay
        else:
            for key in _sync_yaml.USER_ONLY:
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
