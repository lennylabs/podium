"""The §13.12 cryptography profile of an SDK client.

The client reads ``PODIUM_CRYPTO_PROFILE`` and ``PODIUM_CRYPTO_EXCEPTIONS``
from the process environment when it is constructed. It reads the entries of
its own surfaces and ignores every other entry. Under ``cnsa2`` it refuses
each TLS connection on a surface without an entry, because Python cannot
restrict the TLS of one connection; it follows redirects itself so that it
checks each hop; and it sends every request without a caller-supplied opener
through an opener of its own, so an opener installed with
``urllib.request.install_opener`` does not apply.

Spec: §7.6.3 (Cryptography profile in the SDKs), §13.12 (Cryptography profile)
"""

from __future__ import annotations

import urllib.parse
import urllib.request
from collections.abc import Mapping
from dataclasses import dataclass, field
from typing import Any

from ._errors import RegistryError

ENV_PROFILE = "PODIUM_CRYPTO_PROFILE"
ENV_EXCEPTIONS = "PODIUM_CRYPTO_EXCEPTIONS"

CODE_INVALID = "config.invalid"
CODE_CONFIG_VIOLATION = "config.crypto_profile_violation"
CODE_USE_VIOLATION = "materialize.crypto_profile_violation"

# The surfaces an SDK reads; every other entry is ignored.
REGISTRY_CLIENT = "registry-client"
IDENTITY = "identity"
OBJECTSTORE = "objectstore"
SIGSTORE = "sigstore"
SIGNING = "signing"
CONTENT_PIN = "content-pin"
ATTESTATION = "attestation"
SURFACES = (REGISTRY_CLIENT, IDENTITY, OBJECTSTORE, SIGSTORE, SIGNING, CONTENT_PIN, ATTESTATION)

# The TLS surfaces, which take no :cnsa1 entry in an SDK because it has no
# CNSA 1.0 transport.
_TLS_SURFACES = frozenset((REGISTRY_CLIENT, IDENTITY, OBJECTSTORE, SIGSTORE))
# The surfaces that take :cnsa1.
_CNSA1_SURFACES = frozenset((ATTESTATION,))

BARE = "bare"
CNSA1 = "cnsa1"

# The classes an algorithm meets, from the weakest.
CLASS_OTHER = 0
CLASS_CNSA1 = 1
CLASS_CNSA2 = 2

# The longest redirect chain a cnsa2 client follows.
MAX_REDIRECTS = 20

_REMEDY = "add the surface to PODIUM_CRYPTO_EXCEPTIONS"


def use_violation(surface: str, detail: str) -> RegistryError:
    """Build the ``materialize.crypto_profile_violation`` refusal of a use."""
    return RegistryError(
        CODE_USE_VIOLATION,
        f"{detail}; {_REMEDY}",
        details={"surface": surface},
        suggested_action="Bring the peer, the record, or the reference to CNSA 2.0, or add the surface to PODIUM_CRYPTO_EXCEPTIONS.",
    )


def config_violation(surface: str, detail: str) -> RegistryError:
    """Build the ``config.crypto_profile_violation`` refusal of a configuration."""
    return RegistryError(
        CODE_CONFIG_VIOLATION,
        f"the cnsa2 profile refuses this configuration: {surface}: {detail}; change it to a CNSA 2.0 algorithm, or add {surface} to PODIUM_CRYPTO_EXCEPTIONS",
        details={"surfaces": [surface]},
    )


@dataclass(frozen=True)
class Settings:
    """The profile and the exception entries of the SDK's own surfaces."""

    cnsa2: bool = False
    levels: Mapping[str, str] = field(default_factory=dict)

    def strict(self, surface: str) -> bool:
        """Report whether the profile constrains surface: cnsa2 without a bare entry."""
        return self.cnsa2 and self.levels.get(surface) != BARE

    def admits(self, surface: str, cls: int) -> bool:
        """Report whether the settings admit an algorithm of class cls on surface.

        Spec: §13.12 (Exception levels)
        """
        if not self.cnsa2 or cls == CLASS_CNSA2:
            return True
        level = self.levels.get(surface)
        if cls == CLASS_CNSA1:
            return level in (BARE, CNSA1)
        return level == BARE

    def check_url(self, surface: str, url: str) -> None:
        """Refuse a request whose URL uses https on a surface without an entry.

        A plain-HTTP URL needs no entry. Under cnsa2 a request through an
        ``https://`` proxy on such a surface is refused as well, whatever the
        scheme of its URL, because the client reaches the proxy over TLS that
        it cannot restrict.

        Spec: §7.6.3 (Cryptography profile in the SDKs)
        """
        if not self.strict(surface):
            return
        parts = urllib.parse.urlsplit(url)
        if parts.scheme.lower() == "https":
            raise use_violation(surface, f"the cnsa2 profile refuses the TLS connection to {_origin(parts)} on the {surface} surface")
        proxy = _proxy_for(parts)
        if proxy.lower().startswith("https://"):
            raise use_violation(surface, f"the cnsa2 profile refuses the request through the https:// proxy {proxy} on the {surface} surface")

    def check_fetcher(self, surfaces: tuple[str, ...], what: str) -> None:
        """Refuse a caller-supplied fetch function unless every surface it serves has an entry.

        Spec: §7.6.3 (Caller-supplied fetch functions)
        """
        for surface in surfaces:
            if self.strict(surface):
                raise config_violation(surface, f"{what} can follow redirects the client does not see")


def _origin(parts: urllib.parse.SplitResult) -> str:
    return f"{parts.scheme}://{parts.hostname or ''}" + (f":{parts.port}" if parts.port else "")


def _proxy_for(parts: urllib.parse.SplitResult) -> str:
    """Return the proxy urllib would use for a URL, or "" for none."""
    proxy = urllib.request.getproxies().get(parts.scheme.lower(), "")
    if not proxy or (parts.hostname and urllib.request.proxy_bypass(parts.hostname)):
        return ""
    return proxy


# The characters trimmed around an exception entry (§13.12).
_ENTRY_SPACE = " \t\n\v\f\r"


def from_env(environ: Mapping[str, str]) -> Settings:
    """Read the settings from the environment.

    A ``PODIUM_CRYPTO_PROFILE`` other than ``default`` and ``cnsa2``, the
    empty string included, and an entry of an SDK surface whose level is not
    ``:cnsa1``, that takes ``:cnsa1`` where the surface takes none, or that
    names a surface a second time, raise ``config.invalid``. An entry that
    names another surface or no known surface is ignored.

    Spec: §7.6.3 (Cryptography profile in the SDKs), §13.12
    """
    profile = environ.get(ENV_PROFILE)
    if profile is not None and profile not in ("default", "cnsa2"):
        raise RegistryError(CODE_INVALID, f'{ENV_PROFILE}="{profile}" is not default or cnsa2')
    levels: dict[str, str] = {}
    for raw in (environ.get(ENV_EXCEPTIONS) or "").split(","):
        # §13.12 trims these ASCII characters alone, as Go and the
        # TypeScript SDK do; str.strip() would also trim characters such as
        # U+001F and U+00A0, which Go reads as part of the entry.
        entry = raw.strip(_ENTRY_SPACE)
        if not entry:
            continue
        name, sep, level = entry.partition(":")
        if name not in SURFACES:
            continue
        if sep and level != CNSA1:
            raise RegistryError(CODE_INVALID, f'{ENV_EXCEPTIONS} entry "{entry}" has the level "{level}"; the only level is cnsa1')
        if sep and name not in _CNSA1_SURFACES:
            why = "an SDK has no CNSA 1.0 transport" if name in _TLS_SURFACES else "the surface takes no cnsa1 level"
            raise RegistryError(CODE_INVALID, f'{ENV_EXCEPTIONS} entry "{entry}" is refused: {why}')
        if name in levels:
            raise RegistryError(CODE_INVALID, f'{ENV_EXCEPTIONS} names the surface "{name}" twice')
        levels[name] = CNSA1 if sep else BARE
    return Settings(cnsa2=profile == "cnsa2", levels=levels)


class _RedirectHandler(urllib.request.HTTPRedirectHandler):
    """Follow redirects under the cnsa2 rules of §7.6.3.

    The target keeps the surface of the request. Credentials and cookies are
    dropped on a change of origin or scheme. A 303, and a 301 or 302 to a
    POST, become a GET without a body; a 307 or 308 keeps the method and the
    body. A redirect from https to http, a cross-origin 307 or 308 of a
    request with a body, and a chain past 20 redirects are refused.
    """

    # The chain bound is checked here, so urllib's own limits never fire first.
    max_redirections = MAX_REDIRECTS + 1
    max_repeats = MAX_REDIRECTS + 1

    def __init__(self, settings: Settings, surface: str) -> None:
        super().__init__()
        self._settings = settings
        self._surface = surface

    def redirect_request(self, req: Any, fp: Any, code: int, msg: str, headers: Any, newurl: str) -> Any:
        hops = getattr(req, "podium_redirects", 0) + 1
        surface = self._surface
        if hops > MAX_REDIRECTS:
            raise use_violation(surface, f"the redirect chain passes {MAX_REDIRECTS} redirects")
        old, new = urllib.parse.urlsplit(req.full_url), urllib.parse.urlsplit(newurl)
        if old.scheme.lower() == "https" and new.scheme.lower() == "http":
            raise use_violation(surface, f"the cnsa2 profile refuses the redirect from {_origin(old)} to {_origin(new)}")
        same_origin = _origin_key(old) == _origin_key(new)
        method, data = req.get_method(), req.data
        if code in (307, 308) and data is not None and not same_origin:
            raise use_violation(surface, f"the cnsa2 profile refuses the {code} redirect of a request with a body to {_origin(new)}")
        self._settings.check_url(surface, newurl)
        if code == 303 and method not in ("GET", "HEAD") or code in (301, 302) and method == "POST":
            method, data = "GET", None
        # The headers the request was given, without the unredirected ones
        # that urllib derives for each hop, such as Host and the body's
        # Content-Length, so the target gets its own. A Host of the first hop
        # would send the target the wrong virtual host and break a presigned
        # URL's signature.
        hdrs = {k: v for k, v in req.headers.items() if k.lower() != "host"}
        if data is None:
            hdrs = {k: v for k, v in hdrs.items() if k.lower() not in ("content-type", "content-length")}
        if not same_origin:
            hdrs = {k: v for k, v in hdrs.items() if k.lower() not in ("authorization", "cookie", "proxy-authorization")}
        out = urllib.request.Request(newurl, data=data, headers=hdrs, method=method, origin_req_host=req.origin_req_host, unverifiable=True)
        out.podium_redirects = hops  # type: ignore[attr-defined]
        return out


def _origin_key(parts: urllib.parse.SplitResult) -> tuple[str, str, int]:
    scheme = parts.scheme.lower()
    return scheme, (parts.hostname or "").lower(), parts.port or (443 if scheme == "https" else 80)


def origin_key(url: str) -> tuple[str, str, int]:
    """Return the scheme, host, and port that name the origin of url."""
    return _origin_key(urllib.parse.urlsplit(url))


def fetch_surface(registry: str, url: str) -> str:
    """Return the surface of a consumer's fetch of url, such as a presigned URL.

    A request to the registry's origin, such as the filesystem backend's
    ``/objects`` route, is the registry-client surface, and a request to any
    other origin is the objectstore surface, as the Go consumers route it. An
    empty registry routes every fetch to objectstore.

    Spec: §13.12 (Surfaces), §7.6.3 (Cryptography profile in the SDKs)
    """
    if registry and origin_key(url) == origin_key(registry):
        return REGISTRY_CLIENT
    return OBJECTSTORE


def check_pin(settings: Settings, pin: str) -> None:
    """Refuse a sha256: content pin under cnsa2 unless content-pin has an entry.

    A sha384: pin needs no entry, and a value that is no content pin is left
    to the registry's pin rules.

    Spec: §4.7.6, §7.6.3 (Cryptography profile in the SDKs)
    """
    if not settings.strict(CONTENT_PIN) or not pin.startswith("sha256:"):
        return
    digits = pin[len("sha256:") :]
    if len(digits) == 64 and all(ch in "0123456789abcdef" for ch in digits):
        raise use_violation(
            CONTENT_PIN, f"the cnsa2 profile refuses the sha256: content pin {pin}; pin the version with its sha384: content digest"
        )


def build_opener(settings: Settings, surface: str, *handlers: Any) -> urllib.request.OpenerDirector:
    """Return the client's own opener for surface, with its redirect handling."""
    return urllib.request.build_opener(_RedirectHandler(settings, surface), *handlers)


def urlopen(settings: Settings, surface: str, req: urllib.request.Request, timeout: float | None = None) -> Any:
    """Open req on surface.

    Under ``default`` it is ``urllib.request.urlopen``, with urllib's own
    redirect handling. Under ``cnsa2`` the URL and its proxy are checked
    before the request is sent, and it goes through the client's own opener,
    whose redirect handler checks each hop.

    Spec: §7.6.3 (Cryptography profile in the SDKs)
    """
    if not settings.cnsa2:
        if timeout is None:
            return urllib.request.urlopen(req)  # noqa: S310 - the caller's URL
        return urllib.request.urlopen(req, timeout=timeout)  # noqa: S310 - the caller's URL
    settings.check_url(surface, req.full_url)
    opener = build_opener(settings, surface)
    if timeout is None:
        return opener.open(req)
    return opener.open(req, timeout=timeout)


def signer_class(signer: Any) -> int:
    """Return the class of a §4.7.11 signer.

    A certificate signer, whose Sigstore certificates are ECDSA P-256, and a
    P-256 key-based signer meet neither suite, a P-384 key-based signer
    meets CNSA 1.0, and an ML-DSA-87 key-based signer meets CNSA 2.0. A key
    that does not parse meets neither suite; the policy load refuses it
    first.

    Spec: §4.7.11 (Cryptography profile)
    """
    if not signer.public_key:
        return CLASS_OTHER
    from . import _attest_bundle

    try:
        algorithm = _attest_bundle.parse_public_key(signer.public_key).algorithm
    except Exception:  # noqa: BLE001 - a key that does not parse meets neither suite
        return CLASS_OTHER
    if algorithm == _attest_bundle.ALGORITHM_MLDSA87:
        return CLASS_CNSA2
    if algorithm == _attest_bundle.ALGORITHM_P384:
        return CLASS_CNSA1
    return CLASS_OTHER


def signer_name(signer: Any) -> str:
    """Name a signer in a profile message."""
    if not signer.public_key:
        return f'the certificate signer "{signer.identity}" of issuer "{signer.issuer}"'
    from . import _attest_bundle

    try:
        key = _attest_bundle.parse_public_key(signer.public_key)
    except Exception:  # noqa: BLE001 - named without its key
        return "a key-based signer whose key does not parse"
    return f"the {key.algorithm} key-based signer {key.key_id}"


def profile_refusal(settings: Settings, signer: Any, statement: Any) -> str:
    """Return why the settings keep a bundle accepted for signer from meeting a requirement, or "".

    The signer's class needs an entry the settings lack, or the signer is an
    ML-DSA-87 or P-384 key-based signer, attestation has no bare entry, and
    a subject of the statement carries no sha384 member.

    Spec: §4.7.11 (Cryptography profile)
    """
    if not settings.cnsa2:
        return ""
    cls = signer_class(signer)
    if not settings.admits(ATTESTATION, cls):
        return f"the cnsa2 profile refuses {signer_name(signer)}"
    if cls == CLASS_OTHER or settings.levels.get(ATTESTATION) == BARE:
        return ""
    for _name, digest in statement.subjects:
        if not digest.get("sha384"):
            return f"the cnsa2 profile refuses a bundle of {signer_name(signer)} whose statement lists a subject without a sha384 digest"
    return ""


def policy_violations(settings: Settings, pol: Any) -> None:
    """Refuse a policy whose files name a signer the profile refuses.

    Spec: §4.7.11 (Cryptography profile), §7.6.3
    """
    if not settings.cnsa2:
        return
    for f, _cls in pol.files:
        for ps in f.document.signers():
            if not settings.admits(ATTESTATION, signer_class(ps.signer)):
                raise config_violation(ATTESTATION, f"the policy file {f.path} names {signer_name(ps.signer)}")
