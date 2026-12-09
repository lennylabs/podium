"""The §4.7.11 consumer procedure of the Python SDK.

Spec: §4.7.11 (Well-formed requests and records, Request binding,
Attestation check)

``Checker.verify`` runs, on a record the §4.7.10 procedure verified, the
well-formed rule and the request binding under every mode, and the
attestation check when the requested ID resolves to a mode above ``none``.
Under ``require`` a failure raises; under ``warn`` it is returned as a
warning. It ports ``attest.Checker`` of the Go consumers, and
``test/vectors/attestation-consumer.json`` pins the fetch outcomes and the
code of a failed requirement.
"""

from __future__ import annotations

import hashlib
import http.client
import socket
import threading
import urllib.error
import urllib.parse
import urllib.request
from collections.abc import Callable, Mapping
from dataclasses import dataclass, field
from typing import Any

from . import _attest_bundle as bundles
from . import _attest_policy as policy
from . import _attest_record as record
from . import _crypto_profile
from . import _delivery, _wellformed
from ._attest_failure import (
    C_FETCH,
    C_LIMITS,
    C_PREDICATE_TYPE,
    C_SIGNER,
    C_SUBJECT,
    CODE_ATTESTATION_INVALID,
    CODE_ATTESTATION_MISMATCH,
    CODE_ATTESTATION_MISSING,
    CODE_ATTESTATION_ROOT_STALE,
    CODE_ATTESTATION_UNTRUSTED,
    CODE_POLICY_UNAVAILABLE,
    CODE_REGISTRY_UNREACHABLE,
    AttestationFailure,
    fail,
    policy_unavailable,
)
from ._errors import ClientVersionUnsupported, RegistryError, _floor_refusal_from_body

DEFAULT_MAX_BYTES = 1 << 20

# _REFUSAL_BODY_MAX is how much of a 400 body the bundle fetch reads to look
# for a §7.2.3 client version refusal, as the Go consumer does.
_REFUSAL_BODY_MAX = 64 << 10
MAX_BYTES_LIMIT = 1 << 30
DEFAULT_FETCH_TIMEOUT = 30.0
_RESPONSE_SLACK = 1024


class BundleNotFound(Exception):
    """The registry holds no bundle under the digest (a 404 answer)."""


class BundleUnavailable(Exception):
    """The registry could not serve the bundle (a 5xx answer)."""


@dataclass
class Accepted:
    """A bundle that met a requirement, with the signer the client verified."""

    digest: str
    predicate_type: str
    instance: str
    issuer: str
    identity: str


@dataclass
class Result:
    """The outcome of a record that the procedure did not refuse."""

    resolution: policy.Resolution
    checked: bool = False
    candidates: list[str] = field(default_factory=list)
    # candidates2 maps each candidate to its /2 form, empty when the record
    # yields none (§4.7.11 step 5).
    candidates2: dict[str, str] = field(default_factory=dict)
    subject_name: str = ""
    package_digest: str = ""
    accepted: list[Accepted] = field(default_factory=list)
    warnings: list[AttestationFailure] = field(default_factory=list)


@dataclass
class Observation:
    """What one bundle showed for one signer of a requirement in step 10."""

    verified: bool = False
    reason: str = ""
    accepted: bool = False
    predicate_type: bool = False
    subject: bool = False
    # Why the cryptography profile kept a bundle that met the requirement
    # otherwise from meeting it, "" when it did not.
    profile: str = ""


def requirement_failure(observations: list[Observation]) -> AttestationFailure | None:
    """Choose the outcome of a requirement from its step 10 observations.

    The failure follows the observation that came closest: no subject, then
    another predicate type, then a signer the requirement does not list, and
    otherwise an invalid bundle with the latest refusal reason.

    Spec: §4.7.11 (Attestation check step 10)
    """
    best = 0
    reason = ""
    for o in observations:
        if o.subject:
            return None
        if o.predicate_type:
            best = max(best, 3)
        elif o.accepted:
            best = max(best, 2)
        elif o.verified:
            best = max(best, 1)
        else:
            reason = bundles.later_reason(reason, o.reason)
    if best == 3:
        return fail(CODE_ATTESTATION_MISMATCH, C_SUBJECT, "no accepted bundle lists the expected subject with a candidate package digest")
    if best == 2:
        return fail(CODE_ATTESTATION_MISMATCH, C_PREDICATE_TYPE, "an accepted bundle carries another predicate type")
    if best == 1:
        return fail(CODE_ATTESTATION_UNTRUSTED, C_SIGNER, "no bundle is accepted for a signer of the requirement")
    return fail(CODE_ATTESTATION_INVALID, reason or "signature", "no bundle verifies for a signer of the requirement")


def profile_failure(detail: str) -> AttestationFailure:
    """Build the failure of a check that the cnsa2 profile kept a bundle from meeting.

    It carries ``materialize.crypto_profile_violation`` with
    ``details.surface`` ``attestation``, and it is a warning under ``warn``
    as every failure of the check is.

    Spec: §4.7.11 (Cryptography profile), §6.10
    """
    f = fail(
        _crypto_profile.CODE_USE_VIOLATION,
        "",
        detail + "; add attestation to PODIUM_CRYPTO_EXCEPTIONS, or sign with an ML-DSA-87 key and sha384 subject digests",
    )
    f.details["surface"] = _crypto_profile.ATTESTATION
    return f


def attestation_digest(raw: bytes) -> str:
    """Return the §4.7.11 attestation digest of a bundle's bytes."""
    return "sha256:" + hashlib.sha256(raw).hexdigest()


def decode_bundle_response(body: bytes) -> bytes:
    """Decode a ``GET /v1/attestations/{digest}`` body to the bundle bytes.

    Spec: §4.7.11 (Serving bundles), §7.3.5
    """
    try:
        m = _delivery.decode_json_text(body)
    except RegistryError as exc:
        raise fail(CODE_ATTESTATION_INVALID, C_FETCH, "the bundle response is not a JSON object") from exc
    if not isinstance(m, dict) or not isinstance(m.get("bundle"), str):
        raise fail(CODE_ATTESTATION_INVALID, C_FETCH, "the bundle response has no bundle string")
    try:
        return _delivery.decode_base64(m["bundle"])
    except RegistryError as exc:
        raise fail(CODE_ATTESTATION_INVALID, C_FETCH, "the bundle is not in canonical base64") from exc


def _opener(held: dict[str, object], settings: _crypto_profile.Settings | None = None) -> urllib.request.OpenerDirector:
    """Return an opener whose connections record their socket in held once connected.

    The fetch deadline shuts that socket down, which wakes a worker that a
    registry holds before it sends its headers as well as after. Proxy
    handling and the other handlers stay urllib's own, apart from the
    redirect handling of the cnsa2 profile.
    """

    def recording(base):
        class Connection(base):
            def connect(self):
                super().connect()
                held["sock"] = self.sock

        return Connection

    class HTTP(urllib.request.HTTPHandler):
        def http_open(self, req):
            return self.do_open(recording(http.client.HTTPConnection), req)

    class HTTPS(urllib.request.HTTPSHandler):
        def https_open(self, req):
            return self.do_open(recording(http.client.HTTPSConnection), req, context=self._context)

    if settings is not None and settings.cnsa2:
        return _crypto_profile.build_opener(settings, _crypto_profile.REGISTRY_CLIENT, HTTP, HTTPS)
    return urllib.request.build_opener(HTTP, HTTPS)


def http_bundle_fetcher(
    base_url: str,
    headers: Callable[[], dict[str, str]],
    max_bytes: int,
    timeout: float,
    crypto: _crypto_profile.Settings | None = None,
) -> Callable[[str], bytes]:
    """Return a fetcher of bundles from the registry's attestation endpoint.

    A 404 is ``BundleNotFound`` and a 5xx ``BundleUnavailable``; another
    status and a malformed body are ``materialize.attestation_invalid``
    (``fetch``), a body beyond the base64 length of a bundle at the size
    limit by more than 1 KiB is ``limits``, and a transport failure is
    ``network.registry_unreachable``. ``timeout`` is a deadline on the whole
    fetch, the connection, the headers, and every read of the body, so a
    registry that sends its answer a byte at a time cannot hold the fetch
    past it; a fetch that reaches it is ``network.registry_unreachable``.

    Under the cnsa2 profile the fetch is the registry-client surface: an
    https URL or an ``https://`` proxy without an entry is refused before the
    request, and the client follows redirects itself (§7.6.3).

    Spec: §4.7.11 (Attestation check step 8), §7.6.3
    """
    limit = (max_bytes + 2) // 3 * 4 + _RESPONSE_SLACK
    settings = crypto or _crypto_profile.Settings()

    def fetch(digest: str, credential: str | None = None) -> bytes:
        url = base_url.rstrip("/") + "/v1/attestations/" + urllib.parse.quote(digest, safe=":")
        h = headers()
        if credential is not None:
            # The checker names the credential it keeps the bundle under, so
            # the request sends exactly that one and no other.
            h.pop("Authorization", None)
            if credential:
                h["Authorization"] = f"Bearer {credential}"
        req = urllib.request.Request(url, headers=h)
        settings.check_url(_crypto_profile.REGISTRY_CLIENT, url)
        held: dict[str, object] = {}

        def run() -> None:
            try:
                with _opener(held, settings).open(req, timeout=timeout) as resp:  # noqa: S310 - the configured registry
                    held["body"] = _read_bounded(resp, limit + 1)
            except urllib.error.HTTPError as exc:
                # spec: §7.2.3 — the body of a 400, which can carry a client
                # version refusal, is read here, inside the deadline, and up
                # to the size the Go consumer reads.
                # A 400 body that cannot be read in full carries no readable
                # refusal, so the answer stays the 4xx that step 8 makes
                # invalid (fetch), as in the Go and TypeScript consumers.
                if exc.code == 400:
                    # The status is known before the body is read, so a
                    # deadline that passes during the read still finds it.
                    held["refused_status"] = exc.code
                    try:
                        held["error_body"] = _read_bounded(exc, _REFUSAL_BODY_MAX + 1)
                    except BaseException:  # noqa: BLE001 - an unreadable body carries no refusal
                        pass
                held["error"] = exc
            except BaseException as exc:  # noqa: BLE001 - handed to the caller below
                held["error"] = exc

        worker = threading.Thread(target=run, name="podium-bundle-fetch", daemon=True)
        worker.start()
        worker.join(timeout)
        if worker.is_alive():
            # Shutting the socket down wakes the worker wherever it blocks,
            # before or after the headers; closing the response would wait
            # for the lock that a blocked read holds. The connect itself runs
            # under a socket timeout of the whole deadline, so it ends by then.
            sock = held.get("sock")
            if sock is not None:
                try:
                    sock.shutdown(socket.SHUT_RDWR)  # type: ignore[attr-defined]
                except OSError:
                    pass
            # spec: §4.7.11 step 8 — the status of a 4xx answer other than 404
            # decides the outcome, so a 400 whose body is still being read for
            # a refusal at the deadline carries no refusal and is invalid.
            if "refused_status" in held:
                raise fail(
                    CODE_ATTESTATION_INVALID, C_FETCH, f"the registry answered the bundle fetch with {held['refused_status']}"
                )
            raise fail(CODE_REGISTRY_UNREACHABLE, "", "the bundle fetch reached its deadline")
        try:
            if "error" in held:
                raise held["error"]  # type: ignore[misc]
            body = held["body"]  # type: ignore[assignment]
        except urllib.error.HTTPError as exc:
            # spec: §7.2.3 — a bundle fetch the client version floor refuses
            # raises ClientVersionUnsupported, which the check passes on.
            body_400 = held.get("error_body", b"")
            if exc.code == 400 and isinstance(body_400, bytes) and len(body_400) <= _REFUSAL_BODY_MAX:
                refusal = _floor_refusal_from_body(body_400)
                if refusal is not None:
                    raise refusal from exc
            if exc.code == 404:
                raise BundleNotFound(digest) from exc
            if exc.code >= 500:
                raise BundleUnavailable(digest) from exc
            raise fail(CODE_ATTESTATION_INVALID, C_FETCH, f"the registry answered the bundle fetch with {exc.code}") from exc
        except (urllib.error.URLError, OSError, http.client.HTTPException) as exc:
            # A body the connection cut short, an IncompleteRead, is a
            # transport failure as a connection that never opened is.
            raise fail(CODE_REGISTRY_UNREACHABLE, "", "the bundle fetch did not reach the registry") from exc
        assert isinstance(body, bytes)
        if len(body) > limit:
            raise fail(CODE_ATTESTATION_INVALID, C_LIMITS, "the bundle response exceeds the size limit")
        return decode_bundle_response(body)

    return fetch


def _read_bounded(resp: Any, n: int) -> bytes:
    """Read at most n bytes of a response body, refusing a body cut short.

    ``HTTPResponse.read(amt)`` returns a short read without an error when the
    connection closes before the length the ``Content-Length`` header names,
    and raises ``IncompleteRead`` only for a chunked body. A short read of a
    body whose length the header names is raised as ``IncompleteRead`` here,
    so every truncated body is the same transport failure.
    """
    body = resp.read(n)
    length = resp.headers.get("Content-Length") if resp.headers is not None else None
    try:
        expected = int(length) if length is not None else None
    except ValueError:
        expected = None
    if expected is not None and len(body) < min(expected, n):
        raise http.client.IncompleteRead(body, min(expected, n) - len(body))
    return body


class Checker:
    """Runs the §4.7.11 consumer procedure on registry-served records.

    ``fetch`` returns a bundle's bytes by digest. Verification results are
    memoized by the bundle's digest and the root digest or key identifier,
    and bundles by digest and credential, for the life of the client. When
    ``credential`` is set, it returns the client's current token, and
    ``fetch`` takes that token as a second argument and sends it: a bundle is
    kept under the token that fetched it and read only under that token,
    because the registry decides per caller whether it serves a bundle
    (§7.3.5). It is safe for concurrent use.
    """

    _MAX_MEMO = 1024

    def __init__(
        self,
        pol: policy.Policy,
        fetch: Callable[..., bytes] | None,
        max_bytes: int = DEFAULT_MAX_BYTES,
        credential: Callable[[], str] | None = None,
        crypto: _crypto_profile.Settings | None = None,
    ) -> None:
        self.policy = pol
        self._crypto = crypto or _crypto_profile.Settings()
        self.fetch_bundle = fetch
        self.max_bytes = max_bytes
        self._credential = credential
        # _lock guards _memo and _bundles.
        self._lock = threading.Lock()
        self._memo: dict[str, tuple[bundles.Verified | None, bundles.BundleRefusal | None]] = {}
        # _bundles keys each bundle by the SHA-256 digest of the credential
        # that fetched it and by its own digest (§4.7.11 step 8).
        self._bundles: dict[tuple[str, str], bytes] = {}

    def verify(
        self,
        requested_id: str,
        pin: str,
        rec: Mapping[str, Any],
        members: Mapping[str, Any],
        layer: str = "",
    ) -> Result:
        """Run the procedure on one record and return its result.

        ``rec`` is the delivery record with ``resources`` mapping each path to
        its content hash, and ``members`` the response's members by exact
        name. ``layer`` is the layer the request named, empty when it named
        none. Every refusal raises ``AttestationFailure``.

        Spec: §4.7.11 (Well-formed requests and records, Request binding,
        Attestation check)
        """
        _wellformed.check_requested_id(requested_id)
        _wellformed.check_record_paths((rec.get("resources") or {}).keys())
        _wellformed.bind_request(requested_id, pin, rec, layer)
        res = Result(self.policy.resolve(requested_id))
        if not policy.above_none(res.resolution.mode):
            return res
        res.checked = True
        try:
            try:
                self._check(requested_id, rec, members, res)
            except (AttestationFailure, ClientVersionUnsupported):
                # spec: §7.2.3 — a client version refusal of a bundle fetch is
                # raised as it is under every mode, never turned into an
                # attestation code or a warning.
                raise
            except Exception as exc:  # noqa: BLE001 - no error leaves the check without a code
                raise fail(CODE_ATTESTATION_INVALID, "", "the attestation check failed") from exc
        except AttestationFailure as exc:
            if res.resolution.mode == policy.REQUIRE:
                raise
            res.warnings.append(exc)
        return res

    def _check(self, requested_id: str, rec: Mapping[str, Any], members: Mapping[str, Any], res: Result) -> None:
        try:
            enforced, reported, warnings = res.resolution.plan()
        except policy._PlanFailure as pf:
            res.warnings.extend(pf.warnings)
            raise pf.failure from None
        res.warnings.extend(warnings)
        record.check_document_slots(rec)
        record.check_manifest_body(rec)
        deprecated, replaced_by = record.read_lifecycle(members)
        pairs = record.package_digest_pairs(rec, deprecated, replaced_by)
        res.candidates = [d for d, _ in pairs]
        res.candidates2 = dict(pairs)
        res.subject_name = record.expected_subject_name(requested_id, rec)
        fetched = self._fetch(members)
        for m in enforced:
            self._apply_rule(m, fetched, res)
        for m in reported:
            try:
                self._apply_rule(m, fetched, res)
            except AttestationFailure as exc:
                res.warnings.append(exc)

    def _fetch(self, members: Mapping[str, Any]) -> list[tuple[str, bytes]]:
        """Apply steps 7 and 8: read the usable references and fetch each bundle."""
        refs = record.read_references(members)
        if not refs:
            raise fail(CODE_ATTESTATION_MISSING, "", "the record carries no usable attestation reference")
        if self.fetch_bundle is None:
            raise fail(CODE_ATTESTATION_MISSING, "", "the client has no bundle source")
        out: list[tuple[str, bytes]] = []
        unreachable = False
        for digest in refs:
            try:
                raw = self._bundle(digest)
            except (BundleNotFound, BundleUnavailable):
                continue
            except OSError:
                unreachable = True
                continue
            except AttestationFailure as exc:
                if exc.code == CODE_REGISTRY_UNREACHABLE:
                    unreachable = True
                    continue
                if exc.code == CODE_ATTESTATION_MISSING:
                    continue
                raise
            if len(raw) > self.max_bytes:
                raise fail(CODE_ATTESTATION_INVALID, C_LIMITS, "a bundle exceeds the size limit")
            if attestation_digest(raw) != digest:
                raise fail(CODE_ATTESTATION_INVALID, C_FETCH, "a fetched bundle's digest differs from its reference")
            out.append((digest, raw))
        if out:
            return out
        if unreachable:
            raise fail(CODE_REGISTRY_UNREACHABLE, "", "no referenced bundle could be fetched, and the registry could not be reached")
        raise fail(CODE_ATTESTATION_MISSING, "", "no referenced bundle can be read")

    def _bundle(self, digest: str) -> bytes:
        """Return the bundle of digest under the client's current credential.

        The credential is read once, the lookup and the fetch both use it, and
        a fetched bundle is kept under it, so a token that changes during the
        fetch does not move one identity's bundle to another.

        Spec: §4.7.11 (Attestation check step 8), §7.3.5
        """
        # A falsy token, None included, is no credential, as the client
        # sends no Authorization for it.
        cred = (self._credential() if self._credential is not None else "") or ""
        # The key holds the token's SHA-256 digest rather than the token, so
        # the cache keeps no copy of a credential.
        key = (hashlib.sha256(cred.encode("utf-8")).hexdigest(), digest)
        with self._lock:
            cached = self._bundles.get(key)
        if cached is not None:
            return cached
        if self._credential is not None:
            raw = self.fetch_bundle(digest, cred)  # type: ignore[misc]
        else:
            raw = self.fetch_bundle(digest)  # type: ignore[misc]
        if attestation_digest(raw) == digest and len(raw) <= self.max_bytes:
            with self._lock:
                # The cache holds at most 256 bundles and 16 bundles of the
                # size limit in bytes, and empties when either bound is met.
                total = sum(len(b) for b in self._bundles.values())
                if len(self._bundles) >= 256 or total + len(raw) > 16 * self.max_bytes:
                    self._bundles.clear()
                self._bundles[key] = raw
        return raw

    def _apply_rule(self, m: policy.RuleMatch, fetched: list[tuple[str, bytes]], res: Result) -> None:
        """Apply step 10 to each requirement of one rule.

        Every bundle that met a requirement is recorded, and the package digest
        is the first candidate, in candidate order, that a bundle meeting the
        first requirement lists, so neither depends on the order of the
        references, as in the Go consumer.

        Spec: §4.7.11 (Attestation check, step 10), §7.5.3 (Attestation members)
        """
        self._check_root_age(m)
        for req in m.rule.requirements:
            met = self._meet_requirement(m.file, req, fetched, res.subject_name, res.candidates, res.candidates2)
            if not res.package_digest:
                listed = {digest for digest, _ in met}
                res.package_digest = next((c for c in res.candidates if c in listed), "")
            res.accepted.extend(acc for _, acc in met)

    def _check_root_age(self, m: policy.RuleMatch) -> None:
        """Apply step 9 to one rule before its requirements.

        When a signer of the rule names ``public-good`` and that root is past
        its maximum age, the rule fails with
        ``materialize.attestation_root_stale`` whatever the requirements'
        bundles show, as the Go and TypeScript consumers check it before step
        10. Another failure to obtain the root is left to step 10, where it
        fails a requirement only when no bundle meets it.

        Spec: §4.7.11 (Attestation check, step 9)
        """
        names_public_good = any(
            not ps.signer.public_key and ps.instance == policy.PUBLIC_GOOD for req in m.rule.requirements for ps in req.signers
        )
        if not names_public_good:
            return
        try:
            m.file.root(policy.PUBLIC_GOOD)
        except AttestationFailure as exc:
            if exc.code == CODE_ATTESTATION_ROOT_STALE:
                raise

    def _meet_requirement(
        self,
        f: policy.PolicyFile,
        req: policy.Requirement,
        fetched: list[tuple[str, bytes]],
        name: str,
        candidates: list[str],
        candidates2: Mapping[str, str] | None = None,
    ) -> list[tuple[str, Accepted]]:
        """Apply step 10 to one requirement.

        Each pair of a fetched bundle and a signer gives an observation. The
        requirement is met when an observation meets it, and every bundle
        that meets it is returned once, with the candidate it lists and the
        first signer in policy order that accepts it, sorted by bundle digest.
        A failure other than a refusal reason, such as a trusted root that
        cannot be loaded, fails the requirement only when no bundle meets it,
        so the outcome does not depend on the order of the references. A
        missing verification dependency still stops the check, because no
        bundle can be verified without it.

        Spec: §4.7.11 (Attestation check, step 10), §7.5.3 (Attestation members)
        """
        observations: list[Observation] = []
        met: list[tuple[str, Accepted]] = []
        hard: AttestationFailure | None = None
        for digest, raw in fetched:
            for ps in req.signers:
                try:
                    o, acc = self._observe(f, req, ps, digest, raw, name, candidates, candidates2 or {})
                except AttestationFailure as exc:
                    if exc.code == CODE_POLICY_UNAVAILABLE:
                        raise
                    hard = hard or exc
                    continue
                if acc is not None:
                    met.append(acc)
                    break
                observations.append(o)
        if met:
            return sorted(met, key=lambda m: m[1].digest)
        if hard is not None:
            raise hard
        # Spec: §4.7.11 (Cryptography profile) — a failure the profile caused
        # carries materialize.crypto_profile_violation with the surface.
        for o in observations:
            if o.profile:
                raise profile_failure(o.profile)
        failure = requirement_failure(observations)
        assert failure is not None  # no observation met the requirement
        raise failure

    def _observe(
        self,
        f: policy.PolicyFile,
        req: policy.Requirement,
        ps: policy.PolicySigner,
        digest: str,
        raw: bytes,
        name: str,
        candidates: list[str],
        candidates2: Mapping[str, str],
    ) -> tuple[Observation, tuple[str, Accepted] | None]:
        """Verify one bundle for one signer of a requirement.

        Returns the observation, with the listed candidate and the accepted
        bundle when the observation meets the requirement. A failure other
        than a refusal reason is raised.
        """
        try:
            v = self._verify_for(f, ps, digest, raw)
        except bundles.BundleRefusal as exc:
            return Observation(reason=exc.reason), None
        except (AttestationFailure, ImportError):
            raise
        except Exception:  # noqa: BLE001 - a bundle no reader handles is a bundle that does not parse
            return Observation(reason="parse"), None
        o = Observation(verified=True)
        try:
            v.accepts(ps.signer)
            o.accepted = True
        except bundles.BundleRefusal:
            pass
        o.predicate_type = o.accepted and (not req.predicate_type or v.statement.predicate_type == req.predicate_type)
        # Spec: §4.7.11 (Subject digest) — the sha256 member is compared with
        # the /1 form and a sha384 member with the /2 form.
        listed = next(
            (c for c in candidates if v.statement.lists(name, c[len("sha256:") :], candidates2.get(c, "")[len("sha384:") :])),
            "",
        )
        o.subject = o.predicate_type and bool(listed)
        # Spec: §4.7.11 (Cryptography profile) — under cnsa2 a bundle of a
        # signer the profile refuses, or of a CNSA key-based signer whose
        # statement lists a subject without sha384, meets nothing.
        if o.subject:
            why = _crypto_profile.profile_refusal(self._crypto, ps.signer, v.statement)
            if why:
                o.subject, o.profile = False, why
        if not o.subject:
            return o, None
        return o, (listed, Accepted(digest, v.statement.predicate_type, v.instance, v.signer_issuer, v.signer_identity))

    def _verify_for(self, f: policy.PolicyFile, ps: policy.PolicySigner, digest: str, raw: bytes) -> bundles.Verified:
        """Verify a bundle for one signer, under its key or its instance's root."""
        if ps.signer.public_key:
            key = bundles.parse_public_key(ps.signer.public_key)
            return self._memoized(f"{digest}|key|{key.key_id}", lambda: bundles.verify_key_signed(raw, key))
        try:
            root = f.root(ps.instance)
        except AttestationFailure as exc:
            if exc.code == CODE_ATTESTATION_ROOT_STALE:
                raise
            raise fail(CODE_ATTESTATION_INVALID, "", f"the trusted root of instance {ps.instance} is not available: {exc.message}") from exc
        required = f.timestamp_required(ps.instance)
        try:
            return self._memoized(
                f"{digest}|{ps.instance}|{root.digest}|{required}",
                lambda: bundles.verify_certificate_bundle(raw, ps.instance, root, required),
            )
        except ImportError as exc:
            raise policy_unavailable(str(exc)) from exc

    def _memoized(self, key: str, run: Callable[[], bundles.Verified]) -> bundles.Verified:
        with self._lock:
            hit = self._memo.get(key)
        if hit is None:
            try:
                hit = (run(), None)
            except bundles.BundleRefusal as exc:
                hit = (None, exc)
            with self._lock:
                if len(self._memo) >= self._MAX_MEMO:
                    self._memo.clear()
                self._memo[key] = hit
        if hit[1] is not None:
            raise hit[1]
        assert hit[0] is not None
        return hit[0]

