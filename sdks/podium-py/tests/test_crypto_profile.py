"""The §13.12 cryptography profile in the Python SDK (§7.6.3).

Spec: §7.6.3 (Cryptography profile in the SDKs), §13.12 (Cryptography profile)
"""

from __future__ import annotations

import datetime
import http.server
import io
import ipaddress
import json
import ssl
import threading
import urllib.request

import pytest
from attest_helpers import SigningKey, key_bundle, key_policy_text, statement
from conftest import VECTOR_PUBLIC_KEY, VECTOR_SEED, served

from podium import RegistryError, _crypto_profile
from podium import _attest_check as ac
from podium import _attest_policy as ap
from podium import _attest_record as ar
from podium import _public_good
from podium.client import Client

CNSA2 = {"PODIUM_CRYPTO_PROFILE": "cnsa2"}


def _profile(monkeypatch, entries: str = "") -> None:
    monkeypatch.setenv("PODIUM_CRYPTO_PROFILE", "cnsa2")
    monkeypatch.setenv("PODIUM_CRYPTO_EXCEPTIONS", entries)


def _code(exc: pytest.ExceptionInfo) -> tuple[str, dict]:
    return exc.value.code, exc.value.details


# ---------------------------------------------------------------------------
# Settings.
# ---------------------------------------------------------------------------


# Spec: §7.6.3, §13.12 — an empty, white-space, or unknown profile is refused
# with config.invalid; the SDK ignores an unknown name and a name outside its
# surfaces, refuses registry-client:cnsa1, and accepts attestation:cnsa1.
def test_settings_from_env():
    for value in ("", " ", "CNSA2"):
        with pytest.raises(RegistryError) as exc:
            _crypto_profile.from_env({"PODIUM_CRYPTO_PROFILE": value})
        assert exc.value.code == "config.invalid" and "PODIUM_CRYPTO_PROFILE" in exc.value.message
    assert not _crypto_profile.from_env({}).cnsa2
    s = _crypto_profile.from_env({**CNSA2, "PODIUM_CRYPTO_EXCEPTIONS": " webhooks, , bogus:cnsa1, attestation:cnsa1 ,identity"})
    assert s.cnsa2 and dict(s.levels) == {"attestation": "cnsa1", "identity": "bare"}
    assert s.strict("registry-client") and not s.strict("identity") and s.strict("attestation")
    for entry, want in (
        ("registry-client:cnsa1", "no CNSA 1.0 transport"),
        ("objectstore:cnsa1", "no CNSA 1.0 transport"),
        ("signing:cnsa1", "takes no cnsa1 level"),
        ("attestation:cnsa2", "the only level is cnsa1"),
        ("signing,signing", "twice"),
    ):
        with pytest.raises(RegistryError) as exc:
            _crypto_profile.from_env({**CNSA2, "PODIUM_CRYPTO_EXCEPTIONS": entry})
        assert exc.value.code == "config.invalid" and want in exc.value.message, entry
    # Under default the entries are read and have no effect.
    d = _crypto_profile.from_env({"PODIUM_CRYPTO_EXCEPTIONS": "signing"})
    assert not d.strict("registry-client") and d.admits("attestation", _crypto_profile.CLASS_OTHER)
    assert s.admits("attestation", _crypto_profile.CLASS_CNSA1) and not s.admits("attestation", _crypto_profile.CLASS_OTHER)
    assert s.admits("signing", _crypto_profile.CLASS_CNSA2)


# Spec: §13.12 — space, tab, line feed, vertical tab, form feed, and carriage
# return around an entry are trimmed and no other character is, so an entry
# with U+001F, a BOM, or U+00A0 around it names no surface, which the SDK
# ignores.
def test_entry_trim_set():
    trimmed = _crypto_profile.from_env({**CNSA2, "PODIUM_CRYPTO_EXCEPTIONS": " \t\n\vsigning\f\r, identity "})
    assert dict(trimmed.levels) == {"signing": "bare", "identity": "bare"}
    for entry in ("\x1fsigning", "\ufeffsigning", "signing\u00a0", "\u0085signing"):
        s = _crypto_profile.from_env({**CNSA2, "PODIUM_CRYPTO_EXCEPTIONS": entry})
        assert dict(s.levels) == {}, repr(entry)


# Spec: §7.6.3 — construction with an https registry URL is refused without
# registry-client and succeeds with it and with an http URL; an invalid
# profile fails construction with config.invalid.
def test_construction(monkeypatch):
    _profile(monkeypatch)
    with pytest.raises(RegistryError) as exc:
        Client("https://podium.acme.com")
    assert _code(exc) == ("config.crypto_profile_violation", {"surfaces": ["registry-client"]})
    Client("http://127.0.0.1:1")
    _profile(monkeypatch, "registry-client")
    Client("https://podium.acme.com")
    monkeypatch.setenv("PODIUM_CRYPTO_PROFILE", " ")
    with pytest.raises(RegistryError) as exc:
        Client("http://127.0.0.1:1")
    assert exc.value.code == "config.invalid"


# ---------------------------------------------------------------------------
# Requests, redirects, and proxies.
# ---------------------------------------------------------------------------


class _Hop(http.server.BaseHTTPRequestHandler):
    """A server whose routes answer with a status and headers, recording each request."""

    def log_message(self, format, *args):  # noqa: A002 - signature inherited
        pass

    def _answer(self) -> None:
        length = int(self.headers.get("Content-Length") or 0)
        body = self.rfile.read(length) if length else b""
        self.server.seen.append((self.command, self.path, dict(self.headers), body))  # type: ignore[attr-defined]
        status, headers = self.server.routes.get(self.path, (200, {}))  # type: ignore[attr-defined]
        payload = json.dumps({"ok": True}).encode()
        self.send_response(status)
        for k, v in headers.items():
            self.send_header(k, v)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(payload)))
        self.end_headers()
        self.wfile.write(payload)

    do_GET = do_POST = do_PUT = _answer  # noqa: N815 - handler names


def _serve(context: ssl.SSLContext | None = None) -> http.server.HTTPServer:
    server = http.server.HTTPServer(("127.0.0.1", 0), _Hop)
    if context is not None:
        server.socket = context.wrap_socket(server.socket, server_side=True)
    server.routes = {}  # type: ignore[attr-defined]
    server.seen = []  # type: ignore[attr-defined]
    threading.Thread(target=server.serve_forever, kwargs={"poll_interval": 0.01}, daemon=True).start()
    return server


@pytest.fixture()
def hop():
    servers: list[http.server.HTTPServer] = []

    def make(context: ssl.SSLContext | None = None) -> http.server.HTTPServer:
        s = _serve(context)
        servers.append(s)
        return s

    yield make
    for s in servers:
        s.shutdown()
        s.server_close()


def _base(s: http.server.HTTPServer, scheme: str = "http") -> str:
    return f"{scheme}://127.0.0.1:{s.server_address[1]}"


@pytest.fixture()
def tls(tmp_path, monkeypatch):
    """A server context for 127.0.0.1 whose certificate the client trusts through SSL_CERT_FILE."""
    from cryptography import x509
    from cryptography.hazmat.primitives import hashes, serialization
    from cryptography.hazmat.primitives.asymmetric import ec
    from cryptography.x509.oid import NameOID

    key = ec.generate_private_key(ec.SECP384R1())
    name = x509.Name([x509.NameAttribute(NameOID.COMMON_NAME, "127.0.0.1")])
    now = datetime.datetime.now(datetime.timezone.utc)
    cert = (
        x509.CertificateBuilder()
        .subject_name(name)
        .issuer_name(name)
        .public_key(key.public_key())
        .serial_number(1)
        .not_valid_before(now - datetime.timedelta(minutes=1))
        .not_valid_after(now + datetime.timedelta(hours=1))
        .add_extension(x509.SubjectAlternativeName([x509.IPAddress(ipaddress.ip_address("127.0.0.1"))]), critical=False)
        .add_extension(x509.BasicConstraints(ca=True, path_length=None), critical=True)
        .sign(key, hashes.SHA384())
    )
    cert_file, key_file = tmp_path / "cert.pem", tmp_path / "key.pem"
    cert_file.write_bytes(cert.public_bytes(serialization.Encoding.PEM))
    key_file.write_bytes(
        key.private_bytes(serialization.Encoding.PEM, serialization.PrivateFormat.PKCS8, serialization.NoEncryption())
    )
    monkeypatch.setenv("SSL_CERT_FILE", str(cert_file))
    ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    ctx.load_cert_chain(cert_file, key_file)
    return ctx


def _settings(entries: str = "") -> _crypto_profile.Settings:
    return _crypto_profile.from_env({**CNSA2, "PODIUM_CRYPTO_EXCEPTIONS": entries})


def _open(settings, url: str, *, data: bytes | None = None, method: str = "GET", headers: dict | None = None):
    req = urllib.request.Request(url, data=data, method=method, headers=headers or {})
    with _crypto_profile.urlopen(settings, "registry-client", req) as resp:
        return resp.read()


# Spec: §7.6.3 (Redirects) — the 303 rewrite, the 301 and 302 rewrites of a
# POST, and the method and body of a 307 and a 308 on the same origin.
def test_redirect_methods(hop):
    s = hop()
    s.routes.update({f"/{c}": (c, {"Location": "/to"}) for c in (301, 302, 303, 307, 308)})
    for code, want in ((303, ("GET", b"")), (301, ("GET", b"")), (302, ("GET", b"")), (307, ("POST", b"body")), (308, ("POST", b"body"))):
        s.seen.clear()
        _open(_settings(), f"{_base(s)}/{code}", data=b"body", method="POST", headers={"Content-Type": "text/plain"})
        method, path, headers, body = s.seen[-1]
        assert (path, method, body) == ("/to", *want), code
        assert ("Content-Type" in headers) == (want[1] == b"body"), code
    # A 303 to a PUT also becomes a GET; a 301 to a PUT keeps its method.
    s.seen.clear()
    _open(_settings(), f"{_base(s)}/303", data=b"x", method="PUT")
    assert s.seen[-1][0] == "GET"
    _open(_settings(), f"{_base(s)}/301", data=b"x", method="PUT")
    assert s.seen[-1][0] == "PUT"


# Spec: §7.6.3 (Redirects) — credentials and cookies are dropped on a change
# of origin and kept on the same origin; a cross-origin 307 or 308 of a
# request with a body is refused; the chain stops after 20 redirects.
def test_redirect_origin_rules(hop):
    a, b = hop(), hop()
    a.routes["/same"] = (302, {"Location": "/to"})
    a.routes["/away"] = (302, {"Location": f"{_base(b)}/to"})
    creds = {"Authorization": "Bearer t", "Cookie": "c=1"}
    _open(_settings(), f"{_base(a)}/same", headers=creds)
    assert a.seen[-1][2].get("Authorization") == "Bearer t" and a.seen[-1][2].get("Cookie") == "c=1"
    _open(_settings(), f"{_base(a)}/away", headers=creds)
    assert "Authorization" not in b.seen[-1][2] and "Cookie" not in b.seen[-1][2]
    for code in (307, 308):
        a.routes[f"/body{code}"] = (code, {"Location": f"{_base(b)}/to"})
        with pytest.raises(RegistryError) as exc:
            _open(_settings(), f"{_base(a)}/body{code}", data=b"device_code=x", method="POST")
        assert _code(exc) == ("materialize.crypto_profile_violation", {"surface": "registry-client"})
    # A cross-origin 307 of a GET without a body is followed.
    a.routes["/get307"] = (307, {"Location": f"{_base(b)}/to"})
    _open(_settings(), f"{_base(a)}/get307")
    for i in range(25):
        a.routes[f"/loop{i}"] = (302, {"Location": f"/loop{i + 1}"})
    a.routes["/loop21"] = (200, {})
    with pytest.raises(RegistryError) as exc:
        _open(_settings(), f"{_base(a)}/loop0")
    assert exc.value.code == "materialize.crypto_profile_violation" and "20 redirects" in exc.value.message
    a.routes["/loop20"] = (200, {})
    _open(_settings(), f"{_base(a)}/loop0")


# Spec: §7.6.3 (Redirects) — a redirect target gets the Host header and the
# body headers of its own hop rather than those urllib derived for the first
# hop, so a cross-origin target sees its own virtual host.
def test_redirect_derives_host_per_hop(hop):
    a, b = hop(), hop()
    a.routes["/away"] = (302, {"Location": f"{_base(b)}/to"})
    a.routes["/body"] = (307, {"Location": "/to"})
    _open(_settings(), f"{_base(a)}/away")
    assert b.seen[-1][2].get("Host") == f"127.0.0.1:{b.server_address[1]}"
    # A body without a caller's Content-Type takes urllib's default on each
    # hop, and the Content-Length of the body it carries.
    _open(_settings(), f"{_base(a)}/body", data=b"abc", method="POST")
    headers = a.seen[-1][2]
    assert (a.seen[-1][1], headers.get("Content-Length"), headers.get("Content-Type")) == (
        "/to",
        "3",
        "application/x-www-form-urlencoded",
    )


# Spec: §7.6.3 (Redirects, TLS) — an https redirect target of an http request
# is refused on a surface without an entry; with the entry the client follows
# it and drops credentials on the change of scheme; a redirect from https to
# http is refused.
def test_redirect_schemes(hop, tls):
    plain, secure = hop(), hop(tls)
    plain.routes["/up"] = (302, {"Location": f"{_base(secure, 'https')}/to"})
    with pytest.raises(RegistryError) as exc:
        _open(_settings(), f"{_base(plain)}/up")
    assert _code(exc) == ("materialize.crypto_profile_violation", {"surface": "registry-client"})
    _open(_settings("registry-client"), f"{_base(plain)}/up", headers={"Authorization": "Bearer t"})
    assert secure.seen[-1][1] == "/to" and "Authorization" not in secure.seen[-1][2]
    secure.routes["/down"] = (302, {"Location": f"{_base(plain)}/to"})
    with pytest.raises(RegistryError) as exc:
        _open(_settings("registry-client"), f"{_base(secure, 'https')}/down")
    assert exc.value.code == "materialize.crypto_profile_violation" and "redirect from https" in exc.value.message


# Spec: §7.6.3 (Redirects) — under default the client keeps urllib's own
# redirect handling, which does not follow a 307 of a POST.
def test_default_keeps_the_library_redirects(hop):
    s = hop()
    s.routes["/307"] = (307, {"Location": "/to"})
    with pytest.raises(urllib.error.HTTPError):
        _open(_crypto_profile.Settings(), f"{_base(s)}/307", data=b"x", method="POST")
    _open(_settings(), f"{_base(s)}/307", data=b"x", method="POST")
    assert s.seen[-1][1] == "/to"


# Spec: §7.6.3 (TLS) — a request through an https:// proxy is refused, and so
# is an https URL, before the request is sent; a plain-HTTP URL needs no entry.
def test_https_proxy_and_url(monkeypatch, hop):
    s = hop()
    monkeypatch.setenv("HTTP_PROXY", "https://proxy.acme.com:3128")
    monkeypatch.setenv("http_proxy", "https://proxy.acme.com:3128")
    monkeypatch.delenv("NO_PROXY", raising=False)
    monkeypatch.delenv("no_proxy", raising=False)
    with pytest.raises(RegistryError) as exc:
        _open(_settings(), "http://podium.acme.com/x")
    assert exc.value.code == "materialize.crypto_profile_violation" and "https:// proxy" in exc.value.message
    _settings("registry-client").check_url("registry-client", "http://podium.acme.com/x")
    monkeypatch.setenv("HTTP_PROXY", "")
    monkeypatch.setenv("http_proxy", "")
    with pytest.raises(RegistryError) as exc:
        _open(_settings(), "https://podium.acme.com/x")
    assert _code(exc) == ("materialize.crypto_profile_violation", {"surface": "registry-client"})
    assert _open(_settings(), f"{_base(s)}/plain")


# Spec: §7.6.3 (Caller-supplied fetch functions) — under cnsa2 the client
# sends every request through its own opener, so an opener installed with
# install_opener does not apply.
def test_install_opener_is_ignored(monkeypatch, stub_server):
    used = []

    class Recording(urllib.request.BaseHandler):
        def http_request(self, req):
            used.append(req.full_url)
            return req

    urllib.request.install_opener(urllib.request.build_opener(Recording()))
    try:
        stub_server.next_response = {"domains": [], "notable": []}
        Client(f"http://127.0.0.1:{stub_server.server_address[1]}", cache_mode="offline-first").load_domain()
        assert used, "under default the installed opener applies"
        used.clear()
        _profile(monkeypatch)
        Client(f"http://127.0.0.1:{stub_server.server_address[1]}", cache_mode="offline-first").load_domain()
        assert used == []
    finally:
        urllib.request.install_opener(None)


# Spec: §7.6.3 (TLS, Caller-supplied fetch functions) — a discovered https
# identity endpoint is refused before the request with the identity surface;
# a caller-supplied opener is refused unless registry-client and identity
# have entries; a caller-supplied fetch function is refused unless
# objectstore has one.
def test_identity_endpoint_and_openers(monkeypatch, stub_server):
    base = f"http://127.0.0.1:{stub_server.server_address[1]}"
    stub_server.routes["/.well-known/oauth-authorization-server"] = (
        200,
        {"device_authorization_endpoint": "https://idp.acme.com/device", "token_endpoint": "https://idp.acme.com/token"},
    )
    _profile(monkeypatch)
    client = Client(base)
    with pytest.raises(RegistryError) as exc:
        client.start_login()
    assert _code(exc) == ("materialize.crypto_profile_violation", {"surface": "identity"})
    with pytest.raises(RegistryError) as exc:
        client.start_login(opener=urllib.request.urlopen)
    assert _code(exc) == ("config.crypto_profile_violation", {"surfaces": ["registry-client"]})
    _profile(monkeypatch, "registry-client")
    with pytest.raises(RegistryError) as exc:
        Client(base).start_login(opener=urllib.request.urlopen)
    assert _code(exc) == ("config.crypto_profile_violation", {"surfaces": ["identity"]})
    _profile(monkeypatch)
    with pytest.raises(RegistryError) as exc:
        Client(base)._owner.fetcher(lambda u: b"")
    assert _code(exc) == ("config.crypto_profile_violation", {"surfaces": ["objectstore"]})


# Spec: §7.6.3 (TLS) — an https presigned URL is refused before the request
# with the objectstore surface.
def test_presigned_url(monkeypatch):
    _profile(monkeypatch)
    with pytest.raises(RegistryError) as exc:
        Client("http://127.0.0.1:1")._owner.fetcher(None)("https://bucket.acme.com/obj?X-Amz-Signature=s")
    assert _code(exc) == ("materialize.crypto_profile_violation", {"surface": "objectstore"})


# Spec: §13.12 (Surfaces), §7.6.3 — a presigned fetch to the registry's
# origin is the registry-client surface and a fetch to any other origin the
# objectstore surface, so a registry-client entry admits the filesystem
# backend's /objects route on the registry while objectstore stays refused.
def test_presigned_url_routes_by_origin(monkeypatch):
    _profile(monkeypatch, "registry-client")
    seen = []

    def record(settings, surface, req, timeout=None):
        settings.check_url(surface, req.full_url)
        seen.append(surface)
        return io.BytesIO(b"doc")

    monkeypatch.setattr(_crypto_profile, "urlopen", record)
    fetch = Client("https://Registry.acme.com:443/")._owner.fetcher(None)
    assert fetch("https://registry.acme.com/objects/abc") == b"doc"
    with pytest.raises(RegistryError) as exc:
        fetch("https://registry.acme.com:8443/objects/abc")
    assert _code(exc) == ("materialize.crypto_profile_violation", {"surface": "objectstore"})
    assert seen == ["registry-client"]
    assert _crypto_profile.fetch_surface("", "https://registry.acme.com/x") == "objectstore"


# Spec: §7.6.3 (TLS), §13.12 (Surfaces) — load_artifact fetches a
# manifest_body_url document by origin: one on the registry's own origin goes
# to registry-client, and one on another origin is refused on objectstore.
def test_manifest_body_url_routes_by_origin(monkeypatch):
    _profile(monkeypatch, "registry-client")
    doc = b"---\nname: big\n---\nBig body.\n"
    surfaces = []

    def body_for(url):
        return served(
            {"id": "team/x", "type": "rule", "version": "1.0.0", "frontmatter": "", "manifest_body": "",
             "manifest_body_url": {"presigned_url": url}},
            fetched={url: doc},
        )

    state = {"body": body_for("https://registry.acme.com/objects/doc.md")}

    def record(settings, surface, req, timeout=None):
        settings.check_url(surface, req.full_url)
        if "/v1/load_artifact" in req.full_url:
            return io.BytesIO(json.dumps(state["body"]).encode())
        surfaces.append(surface)
        return io.BytesIO(doc)

    monkeypatch.setattr(_crypto_profile, "urlopen", record)
    client = Client("https://registry.acme.com", verify_signatures="never")
    assert client.load_artifact("team/x").manifest_body == "Big body.\n"
    assert surfaces == ["registry-client"]
    state["body"] = body_for("https://store.acme.com/objects/doc.md")
    with pytest.raises(RegistryError) as exc:
        client.load_artifact("team/x")
    assert _code(exc) == ("materialize.crypto_profile_violation", {"surface": "objectstore"})


# Spec: §7.6.3 (TLS), §4.7.11 — the trusted root refresh of the sigstore
# surface is refused before it is sent, and the cached copy serves.
def test_public_good_refresh_refused(monkeypatch):
    calls = []

    class Config:
        @staticmethod
        def production(offline: bool = False):
            calls.append(offline)
            raise RuntimeError("no root")

    import sigstore.models

    monkeypatch.setattr(sigstore.models, "ClientTrustConfig", Config)
    with pytest.raises(RegistryError):
        _public_good.loader(0, crypto=_settings())()
    assert calls == [True]


# ---------------------------------------------------------------------------
# Signatures, pins, and attestation.
# ---------------------------------------------------------------------------


# Spec: §4.7.9, §7.6.3 — under cnsa2 a client whose policy is above never
# refuses an Ed25519 key in its set, and with signing it refuses nothing.
def test_ed25519_key_set(monkeypatch):
    _profile(monkeypatch)
    with pytest.raises(RegistryError) as exc:
        Client("http://127.0.0.1:1", verify_signatures="always", verify_keys=VECTOR_PUBLIC_KEY)
    assert _code(exc) == ("config.crypto_profile_violation", {"surfaces": ["signing"]})
    Client("http://127.0.0.1:1", verify_signatures="never", verify_keys=VECTOR_PUBLIC_KEY)
    _profile(monkeypatch, "signing")
    Client("http://127.0.0.1:1", verify_signatures="always", verify_keys=VECTOR_PUBLIC_KEY)


_SKILL = {"id": "team/x", "type": "agent", "version": "1.0.0", "manifest_body": "body\n", "frontmatter": "---\ntype: agent\n---\n"}


# Spec: §4.7.9, §7.6.3 — a version 3 record is refused with
# materialize.crypto_profile_violation and the surface signing, before the
# signature check.
def test_version3_record(monkeypatch, stub_server):
    from podium import _delivery

    stub_server.next_response = served(_SKILL, sign_with=VECTOR_SEED)
    base = f"http://127.0.0.1:{stub_server.server_address[1]}"
    _profile(monkeypatch, "signing")
    assert Client(base, verify_signatures="always", verify_keys=VECTOR_PUBLIC_KEY).load_artifact("team/x").version == "1.0.0"
    strict = _delivery.Verification("always", (), require_v4=True)
    parsed = _delivery.parse_load_response(json.dumps(served(_SKILL, sign_with=VECTOR_SEED)).encode())
    with pytest.raises(RegistryError) as exc:
        _delivery.check_delivery(parsed, strict)
    assert _code(exc) == ("materialize.crypto_profile_violation", {"surface": "signing"})


# Spec: §4.7.6, §7.6.3 — a sha256: content pin is refused before the request
# unless content-pin has an entry, and a sha384: pin is sent.
def test_content_pin(monkeypatch, stub_server):
    base = f"http://127.0.0.1:{stub_server.server_address[1]}"
    _profile(monkeypatch)
    pin = "sha256:" + "a" * 64
    with pytest.raises(RegistryError) as exc:
        Client(base).load_artifact("team/x", version=pin)
    assert _code(exc) == ("materialize.crypto_profile_violation", {"surface": "content-pin"})
    with pytest.raises(RegistryError) as exc:
        Client(base).load_artifacts(["team/x"], version_pins={"team/x": pin})
    assert exc.value.code == "materialize.crypto_profile_violation"
    assert stub_server.requests == []
    stub_server.next_response = served(_SKILL)
    with pytest.raises(RegistryError):
        Client(base).load_artifact("team/x", version="sha384:" + "b" * 96)
    assert stub_server.requests, "the sha384 pin was sent"
    _crypto_profile.check_pin(_settings("content-pin"), pin)
    _crypto_profile.check_pin(_settings(), "sha256:zz")


# Spec: §4.7.11 (Cryptography profile), §7.6.3 — a policy source that names
# a signer the profile refuses fails construction with
# config.crypto_profile_violation.
def test_policy_signer(monkeypatch, tmp_path, signing_key):
    path = tmp_path / "policy.json"
    path.write_text(key_policy_text(signing_key.pem))
    _profile(monkeypatch)
    with pytest.raises(RegistryError) as exc:
        Client("http://127.0.0.1:1", attestation_policy_file=str(path))
    assert _code(exc) == ("config.crypto_profile_violation", {"surfaces": ["attestation"]})
    assert "ECDSA P-256 key-based signer" in exc.value.message
    _profile(monkeypatch, "attestation")
    Client("http://127.0.0.1:1", attestation_policy_file=str(path))


class _P384Key(SigningKey):
    """An ECDSA P-384 key that signs with SHA-384."""

    def __init__(self) -> None:
        from cryptography.hazmat.primitives import serialization
        from cryptography.hazmat.primitives.asymmetric import ec

        self.key = ec.generate_private_key(ec.SECP384R1())
        self.pem = (
            self.key.public_key()
            .public_bytes(serialization.Encoding.PEM, serialization.PublicFormat.SubjectPublicKeyInfo)
            .decode()
        )

    def sign(self, data: bytes) -> bytes:
        from cryptography.hazmat.primitives import hashes
        from cryptography.hazmat.primitives.asymmetric import ec

        return self.key.sign(data, ec.ECDSA(hashes.SHA384()))


# Spec: §4.7.11 (Cryptography profile) — the check does not count a bundle
# of a signer the profile refuses, or of a P-384 signer whose subject lacks
# sha384, and fails with materialize.crypto_profile_violation (attestation);
# a bare entry admits both.
def test_attestation_rule():
    rec = {"id": "team/apply", "version": "1.0.0", "type": "rule", "frontmatter": "", "manifest_body": "", "resources": {}}
    candidate = ar.package_digest_candidates(rec, False, "")[0]
    for key, entries, refused in (
        (SigningKey(), "", "refuses the ECDSA P-256"),
        (SigningKey(), "attestation", ""),
        (_P384Key(), "attestation:cnsa1", "without a sha384 digest"),
        (_P384Key(), "attestation", ""),
    ):
        raw = key_bundle(key, statement([("team/apply@1.0.0", candidate)]))
        f = ap.PolicyFile("p", ap.parse_policy_document(key_policy_text(key.pem).encode()), {})
        checker = ac.Checker(ap.Policy([ap.Source(ap.USER, "s", "", [f])]), lambda d, raw=raw: raw, crypto=_settings(entries))
        members = {"attestations": [{"digest": ac.attestation_digest(raw)}]}
        if not refused:
            checker.verify("team/apply", "", rec, members)
            continue
        with pytest.raises(RegistryError) as exc:
            checker.verify("team/apply", "", rec, members)
        assert exc.value.code == "materialize.crypto_profile_violation" and exc.value.details["surface"] == "attestation"
        assert refused in exc.value.message
