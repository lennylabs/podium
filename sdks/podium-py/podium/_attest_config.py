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
from . import _config, _crypto_profile, _delivery, _public_good, _sync_yaml
from ._duration import parse_duration
from ._attest_failure import (
    CODE_CONFIG_INVALID,
    CODE_POLICY_UNAVAILABLE,
    AttestationFailure,
    fail,
    policy_unavailable,
)

DEFAULT_ROOT_MAX_AGE = 2160 * 3600.0

DEFAULT_STALE_AFTER = 10.0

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


def production_root(max_age: float, crypto: _crypto_profile.Settings | None = None):
    """Return the loader of the library's public-good root under max_age seconds."""
    return _public_good.loader(max_age, crypto=crypto)


def _duration_setting(value: str, name: str) -> float:
    """Read a Go duration of zero or more, refusing another value."""
    try:
        d = parse_duration(value)
    except ValueError:
        d = -1.0
    if d < 0:
        raise policy_unavailable(f"{name} must be a duration of zero or more, such as 2160h, got {value!r}")
    return d


def _own_workspace_file(path: str) -> bool:
    """Report whether a workspace file is this user's own, by lstat.

    Neither the file nor its ``.podium`` directory is a symbolic link, and on
    POSIX the user of the process owns the file. A file that does not exist
    counts as the user's own. This is ``ownWorkspaceFile`` of podium-mcp.
    """
    if os.path.islink(os.path.dirname(path)):
        return False
    try:
        st = os.lstat(path)
    except OSError:
        return True
    if os.path.islink(path):
        return False
    return not hasattr(os, "getuid") or st.st_uid == os.getuid()


def _workspace_file_failed(path: str, workspace: str, cwd: str, exc: AttestationFailure) -> None:
    """Apply the workspace-file rule of podium-mcp to a file that did not load.

    The failure refuses construction only when the workspace is the working
    directory and the file is the user's own; a file of an ancestor
    workspace, such as ``/tmp/.podium/sync.yaml`` above a directory under
    ``/tmp``, a linked file, and a file another user owns can be placed by
    another local user, so they are ignored with a warning. A workspace
    file that loads counts wherever it lies.

    Spec: §4.7.11 (Keys), §7.6.3
    """
    if os.path.realpath(workspace) == os.path.realpath(cwd) and _own_workspace_file(path):
        raise exc
    warnings.warn(
        f"{CODE_POLICY_UNAVAILABLE} (constraint workspace_file): ignoring the workspace file {path}, "
        f"which is not this user's own file in the working directory: {exc.message}",
        RuntimeWarning,
        stacklevel=5,
    )


def _files(value: object) -> list[str]:
    if value is None:
        return []
    if isinstance(value, str):
        return [value] if value else []
    if isinstance(value, (list, tuple)) and all(isinstance(v, str) and v for v in value):
        return list(value)
    raise policy_unavailable("attestation_policy_file must be a path or a list of paths")


def _scope_source(cls, path, s, shared, env_root, env_age, max_age, load) -> policy.Source | None:
    """Read one sync.yaml's block and load its policy file as a source."""
    try:
        block = _sync_yaml.read_attestation_block(path, user=cls == policy.USER)
    except _sync_yaml.BlockError as exc:
        raise policy_unavailable(f"{path}: {exc}") from exc
    if not block:
        return None
    base = os.path.dirname(path)
    pg = shared
    if cls == policy.USER:
        if not env_root:
            if block.get("trusted_root_file"):
                pg = policy.PublicGoodRoot(path=os.path.join(base, str(block.get("trusted_root_file"))))
            elif not env_age and block.get("root_max_age") is not None:
                age = _duration_setting(str(block.get("root_max_age")), f"{path}: defaults.attestation.root_max_age")
                pg = policy.PublicGoodRoot(load=production_root(age))
        s.overlay = str(block.get("overlay") or "")
    else:
        for key in _sync_yaml.USER_ONLY:
            if key in block:
                warnings.warn(
                    f"defaults.attestation.{key} in {path} takes effect only from ~/.podium/sync.yaml; ignored",
                    RuntimeWarning,
                    stacklevel=5,
                )
    return policy.Source(
        cls,
        path,
        policy.parse_mode(str(block.get("policy") or ""), f"{path}: defaults.attestation.policy"),
        load(_files(block.get("policy_file")), base, pg),
    )


def resolve(
    arg_files: object,
    arg_mode: str | None,
    environ: Mapping[str, str],
    cwd: str,
    home: str | None,
    crypto: _crypto_profile.Settings | None = None,
) -> Settings:
    """Resolve the client's attestation settings and load its policy.

    Every policy file that a source names loads, whatever the modes, and a
    file that cannot be read or that breaks a rule raises
    ``config.attestation_policy_unavailable``. Under a policy above
    ``none``, a certificate signer needs the ``podium-sdk[attest]`` extra,
    and a signer on an instance that requires no transparency log is refused
    with the instance named, because the library requires a log entry in
    every bundle. Under the cnsa2 profile a signer that a policy file names
    and the profile refuses raises ``config.crypto_profile_violation``.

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
    production = policy.PublicGoodRoot(load=production_root(max_age, crypto))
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
            try:
                source = _scope_source(cls, path, s, shared, env_root, env_age, max_age, load)
            except AttestationFailure:
                raise
            except Exception as exc:  # noqa: BLE001 - every reader failure carries the policy code
                raise policy_unavailable(f"{path}: {type(exc).__name__}") from exc
        except AttestationFailure as exc:
            if cls == policy.USER or exc.code != CODE_POLICY_UNAVAILABLE:
                raise
            _workspace_file_failed(path, workspace or "", cwd, exc)
            continue
        if source is not None:
            sources.append(source)
    s.policy = policy.Policy(sources)
    # Spec: §4.7.11 (Cryptography profile), §7.6.3 — a policy source that
    # names a signer the profile refuses fails the client where it loads.
    _crypto_profile.policy_violations(crypto or _crypto_profile.Settings(), s.policy)
    if s.policy.above_none():
        _check_mldsa(s.policy)
        _check_library(s.policy)
    return s


def _check_mldsa(pol: policy.Policy) -> None:
    """Refuse an ML-DSA-87 signer of a rule above none on a runtime without ML-DSA-87.

    A rule under none checks nothing, so its signers need no verifier.

    Spec: §7.6.3, §4.7.11 (Key-based signers)
    """
    if _delivery.mldsa_available():
        return
    for f, rule, mode in pol.rule_modes():
        if not policy.above_none(mode):
            continue
        for req in rule.requirements:
            for ps in req.signers:
                if ps.signer.public_key and bundles.parse_public_key(ps.signer.public_key).algorithm == bundles.ALGORITHM_MLDSA87:
                    raise fail(
                        _delivery.CODE_UNAVAILABLE,
                        "",
                        f"policy file {f.path} names an ML-DSA-87 key-based signer, and this Python runtime does not "
                        f"verify ML-DSA-87 signatures; {_delivery.MLDSA_REQUIREMENT}",
                    )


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
