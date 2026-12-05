"""The §6.10 error types the SDK raises."""

from __future__ import annotations

import json
from typing import Any


class RegistryError(Exception):
    """Raised when the registry returns a structured error envelope (§6.10)."""

    def __init__(
        self,
        code: str,
        message: str,
        retryable: bool = False,
        *,
        details: dict[str, Any] | None = None,
        suggested_action: str = "",
    ) -> None:
        self.code = code
        self.message = message
        self.retryable = retryable
        # spec: §6.10 — the full envelope carries a machine-readable details map
        # (for example {"runtime_iss": ...}) and an operator remediation hint.
        # Callers read both off the exception; they default to an
        # empty map and empty string when the registry omits them.
        self.details: dict[str, Any] = details or {}
        self.suggested_action = suggested_action
        super().__init__(f"{code}: {message}")


# spec: §6.10, §7.2.3 — the client version floor's refusal code.
CODE_CLIENT_VERSION_UNSUPPORTED = "registry.client_version_unsupported"

# spec: §7.2.3 — the number of code points a client keeps of a rendered
# refusal message.
_MAX_RENDERED_CODE_POINTS = 1024


def _render_floor_message(message: Any) -> str:
    """Render a §7.2.3 refusal message for display.

    Invalid UTF-8 (a lone surrogate in a decoded str) is replaced with U+FFFD,
    every control character (Unicode general category Cc) is removed, and the
    first 1024 code points are kept, so the message cannot carry a terminal
    escape sequence. An empty result is replaced by the code.
    """
    if not isinstance(message, str):
        message = ""
    message = message.encode("utf-8", "surrogatepass").decode("utf-8", "replace")
    kept = "".join(ch for ch in message if not _is_control(ch))[:_MAX_RENDERED_CODE_POINTS]
    return kept or CODE_CLIENT_VERSION_UNSUPPORTED


def _is_control(ch: str) -> bool:
    """Report whether ch is in the Unicode general category Cc."""
    o = ord(ch)
    return o < 0x20 or 0x7F <= o <= 0x9F


class ClientVersionUnsupported(RegistryError):
    """Raised when the registry refuses this SDK release as older than its
    minimum version (the §6.10 ``registry.client_version_unsupported`` code,
    §7.2.3).

    It is a subclass of :class:`RegistryError`. ``message`` is the rendered
    refusal message, ``details`` carries ``client``, ``version``, and
    ``minimum``, and the string form is the message alone, so a program that
    prints the error shows the upgrade notice.
    """

    def __init__(
        self,
        message: str,
        retryable: bool = False,
        *,
        details: dict[str, Any] | None = None,
        suggested_action: str = "",
    ) -> None:
        super().__init__(
            CODE_CLIENT_VERSION_UNSUPPORTED,
            message,
            retryable,
            details=details,
            suggested_action=suggested_action,
        )
        self.args = (message,)

    def __str__(self) -> str:
        return self.message


# spec: §4.7.10, §6.10 — the code of a served record whose version is above
# the highest version this release implements, that version, and the highest
# version a consumer reports as one it does not implement.
CODE_RECORD_VERSION_UNSUPPORTED = "materialize.record_version_unsupported"
RECORD_VERSION_IMPLEMENTED = 3
RECORD_VERSION_MAX = 2147483647


class RecordVersionUnsupported(RegistryError):
    """Raised when the registry serves a delivery record of a version this SDK
    release does not implement (the §6.10
    ``materialize.record_version_unsupported`` code, §4.7.10).

    It is a subclass of :class:`RegistryError`. ``details`` carries ``served``,
    the served version, and ``implemented``, the highest version this release
    implements; ``retryable`` is false; and the string form is the message
    alone, so a program that prints the error shows the upgrade notice.
    """

    def __init__(self, served: int) -> None:
        message = (
            f"The registry served delivery record version {served}, which this "
            "release of the Podium client does not implement; update the client."
        )
        super().__init__(
            CODE_RECORD_VERSION_UNSUPPORTED,
            message,
            False,
            details={"served": served, "implemented": RECORD_VERSION_IMPLEMENTED},
            suggested_action=f"Update the client to a release that implements delivery record version {served}.",
        )
        self.served = served
        self.args = (message,)

    def __str__(self) -> str:
        return self.message


def _floor_refusal_from_body(body: bytes) -> ClientVersionUnsupported | None:
    """Return the ClientVersionUnsupported a response body carries, or None.

    A client identifies the §7.2.3 refusal by the code of the envelope, so a
    path that maps statuses to its own errors, such as the bundle fetch,
    checks the body of a 400 for it first.
    """
    try:
        envelope = json.loads(body.decode("utf-8", "replace"))
    except Exception:  # noqa: BLE001 - a body that is not JSON carries no refusal
        return None
    if not isinstance(envelope, dict) or envelope.get("code") != CODE_CLIENT_VERSION_UNSUPPORTED:
        return None
    details = envelope.get("details")
    suggested = envelope.get("suggested_action") or ""
    return ClientVersionUnsupported(
        _render_floor_message(envelope.get("message")),
        bool(envelope.get("retryable", False)),
        details=details if isinstance(details, dict) else {},
        suggested_action=_render_floor_message(suggested) if suggested else "",
    )
