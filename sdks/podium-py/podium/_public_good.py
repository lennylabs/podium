"""The public-good trusted root that the sigstore library keeps, and its age.

Spec: §4.7.11 (Trusted root refresh, Maximum age), §7.6.3

The library refreshes the root from the Sigstore TUF repository and caches
it under the platform home. The client records the time of each refresh
that TUF verified, with the digest of the root it verified, in
``~/.podium/sigstore/podium-py-public-good.json``. When a refresh fails, the
client verifies under the library's cached copy while it is younger than the
maximum age: its age counts from the recorded time when the copy is the one
TUF last verified, and from the release date of the installed library when
it is the copy that library embeds. Any other copy has an unknown age, which,
as in the Go consumers, exceeds every maximum age but zero. The file
modification time of the cache is never read, because a copy can be written
without TUF verifying it.
"""

from __future__ import annotations

import hashlib
import json
import os
import secrets
import time
from datetime import datetime, timezone
from pathlib import Path
from typing import Callable

from . import _attest_bundle as bundles
from . import _crypto_profile
from ._attest_failure import CODE_ATTESTATION_ROOT_STALE, fail, policy_unavailable

# The release dates of the sigstore versions the extra admits, which date the
# root each one embeds.
EMBEDDED_RELEASES = {
    "4.5.1": datetime(2026, 10, 20, 15, 12, 48, tzinfo=timezone.utc).timestamp(),
    "4.6.0": datetime(2026, 11, 22, 20, 19, 34, tzinfo=timezone.utc).timestamp(),
}


def _canonical_digest(raw: bytes) -> str:
    return hashlib.sha256(json.dumps(json.loads(raw), sort_keys=True, separators=(",", ":")).encode()).hexdigest()


def state_path() -> Path:
    """Return the file that records the last root TUF verified."""
    return Path.home() / ".podium" / "sigstore" / "podium-py-public-good.json"


def record_verified(raw: bytes, now: float) -> None:
    """Record that TUF verified the root raw at now, by a temporary file and a rename."""
    path = state_path()
    try:
        path.parent.mkdir(parents=True, exist_ok=True)
        tmp = path.with_name(path.name + ".tmp-" + secrets.token_hex(8))
        tmp.write_text(json.dumps({"digest": _canonical_digest(raw), "verified_at": now}), encoding="utf-8")
        os.replace(tmp, path)
    except OSError:
        # The record is a cache: a home that cannot be written leaves the
        # next failed refresh with an unknown age, which fails closed.
        pass


def _library_version() -> str:
    from importlib.metadata import PackageNotFoundError, version

    try:
        return version("sigstore")
    except PackageNotFoundError:  # pragma: no cover - the library imported
        return ""


def _embedded_root() -> bytes | None:
    try:
        from sigstore._internal.tuf import DEFAULT_TUF_URL
        from sigstore._utils import read_embedded

        return read_embedded("trusted_root.json", DEFAULT_TUF_URL)
    except Exception:  # noqa: BLE001 - a library without the file embeds no root
        return None


def root_age(raw: bytes, now: float) -> float | None:
    """Return the age in seconds of a cached root, or None when it is unknown."""
    digest = _canonical_digest(raw)
    try:
        state = json.loads(state_path().read_text(encoding="utf-8"))
        if state.get("digest") == digest and isinstance(state.get("verified_at"), (int, float)):
            return now - float(state["verified_at"])
    except (OSError, ValueError, AttributeError):
        pass
    embedded = _embedded_root()
    if embedded is not None and _canonical_digest(embedded) == digest:
        released = EMBEDDED_RELEASES.get(_library_version())
        return None if released is None else now - released
    return None


def loader(
    max_age: float, clock: Callable[[], float] = time.time, crypto: _crypto_profile.Settings | None = None
) -> Callable[[], bundles.Root]:
    """Return the loader of the public-good root under a maximum age in seconds.

    A refresh that TUF verifies serves its root and records it. When the
    refresh fails, the cached copy serves while its age is at most
    ``max_age`` (zero removes the limit); an older copy, or one of unknown
    age, fails the check with ``materialize.attestation_root_stale``. A root
    that cannot be obtained at all raises
    ``config.attestation_policy_unavailable``. Under the cnsa2 profile
    without a ``sigstore`` entry the refresh, whose TUF repository is an
    https URL, is refused before it is sent, so the cached copy serves under
    the same maximum age as after a failed refresh.

    Spec: §4.7.11 (Maximum age), §7.6.3
    """
    refuse_refresh = (crypto or _crypto_profile.Settings()).strict(_crypto_profile.SIGSTORE)

    def load() -> bundles.Root:
        try:
            from sigstore.models import ClientTrustConfig
        except ImportError as exc:
            raise policy_unavailable(str(exc)) from exc
        try:
            if refuse_refresh:
                raise _crypto_profile.use_violation(_crypto_profile.SIGSTORE, "the cnsa2 profile refuses the TLS connection of the trusted root refresh")
            raw = ClientTrustConfig.production().trusted_root._inner.to_json().encode("utf-8")
        except Exception:  # noqa: BLE001 - a failed refresh falls back to the cached copy
            try:
                raw = ClientTrustConfig.production(offline=True).trusted_root._inner.to_json().encode("utf-8")
            except Exception as exc:  # noqa: BLE001 - no copy at all leaves no root
                raise policy_unavailable(f"the public-good trusted root cannot be obtained: {exc}") from exc
            age = root_age(raw, clock())
            if max_age > 0 and (age is None or age > max_age):
                raise fail(CODE_ATTESTATION_ROOT_STALE, "", "the cached public-good root is past its maximum age, or its age is unknown")
            return bundles.Root(raw)
        record_verified(raw, clock())
        return bundles.Root(raw)

    return load
