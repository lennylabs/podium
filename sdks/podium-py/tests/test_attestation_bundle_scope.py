"""The client keeps attestation bundles per credential.

Spec: §4.7.11 (Attestation check step 8), §7.3.5
"""

from __future__ import annotations

import base64
import hashlib
import http.server
import json
import threading

import pytest
from attest_helpers import digest, key_bundle, key_policy_text, statement
from conftest import served
from test_attestation_client import _body, _signed_digest

from podium import Client, RegistryError
from podium import _attest_check as ac

_TOKEN_B = "token-B"


class _Registry(http.server.BaseHTTPRequestHandler):
    """A stub registry and IdP.

    It serves ``load_artifact`` to every caller and the bundle only to a
    request that carries ``Bearer token-A``, answering any other bundle
    request as a registry that withholds the bundle. Its IdP completes a
    device-code login at once with the access token ``token-B``. Every
    bundle request's Authorization value is appended to ``bundle_auth``.
    """

    def log_message(self, *a):  # noqa: D102
        pass

    def _send(self, obj, status=200):
        body = json.dumps(obj).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):  # noqa: N802
        srv = self.server
        path = self.path.split("?", 1)[0]
        if path == "/.well-known/oauth-authorization-server":
            base = f"http://127.0.0.1:{srv.server_address[1]}"
            self._send({"token_endpoint": base + "/token", "device_authorization_endpoint": base + "/device"})
            return
        if path.startswith("/v1/attestations/"):
            auth = self.headers.get("Authorization", "")
            srv.bundle_auth.append(auth)  # type: ignore[attr-defined]
            if auth != "Bearer token-A":
                self._send({"code": "registry.not_found", "message": "not found"}, status=404)
                return
            self._send({"bundle": base64.b64encode(srv.bundle).decode()})  # type: ignore[attr-defined]
            return
        self._send(srv.load_body)  # type: ignore[attr-defined]

    def do_POST(self):  # noqa: N802
        length = int(self.headers.get("Content-Length", "0"))
        self.rfile.read(length)
        if self.path == "/device":
            self._send(
                {"device_code": "dev-1", "user_code": "WXYZ-1234", "verification_uri": "http://idp/activate", "interval": 0, "expires_in": 600}
            )
            return
        self._send({"access_token": _TOKEN_B, "token_type": "Bearer"})


@pytest.fixture()
def registry(monkeypatch, signing_key):
    for name in ("PODIUM_OAUTH_CLIENT_ID", "PODIUM_OAUTH_AUDIENCE", "PODIUM_OAUTH_AUTHORIZATION_ENDPOINT", "PODIUM_OAUTH_TOKEN_URL"):
        monkeypatch.delenv(name, raising=False)
    server = http.server.HTTPServer(("127.0.0.1", 0), _Registry)
    body = _body()
    server.bundle = key_bundle(signing_key, statement([("team/apply@1.0.0", _signed_digest(body))]))
    server.load_body = served(dict(body, attestations=[{"digest": digest(server.bundle)}]))
    server.bundle_auth = []
    t = threading.Thread(target=server.serve_forever, daemon=True)
    t.start()
    yield server
    server.shutdown()


def _client(server, policy_file: str, token: str) -> Client:
    return Client(
        registry=f"http://127.0.0.1:{server.server_address[1]}",
        verify_signatures="never",
        token=token,
        attestation_policy_file=policy_file,
    )


def _code(fn) -> str:
    try:
        fn()
    except RegistryError as exc:
        return exc.code
    return "accepted"


# Spec: §4.7.11 (Attestation check step 8), §7.3.5 — a bundle fetched under
# one token does not answer a check after finish_login() installs another:
# the client fetches it again under the new token, the registry withholds it,
# and the load is refused as a fresh client under that token is.
def test_a_new_token_does_not_verify_from_the_previous_tokens_bundle(registry, signing_key, tmp_path):
    policy = tmp_path / "policy.json"
    policy.write_text(key_policy_text(signing_key.pem), encoding="utf-8")
    client = _client(registry, str(policy), "token-A")
    assert _code(lambda: client.load_artifact("team/apply")) == "accepted"
    assert registry.bundle_auth == ["Bearer token-A"]

    client.finish_login(client.start_login(), timeout=10.0)
    assert client.token == _TOKEN_B
    assert _code(lambda: client.load_artifact("team/apply")) == "materialize.attestation_missing"
    assert registry.bundle_auth == ["Bearer token-A", "Bearer token-B"]

    fresh = _client(registry, str(policy), _TOKEN_B)
    assert _code(lambda: fresh.load_artifact("team/apply")) == "materialize.attestation_missing"

    # The first token's bundle is still kept under it.
    client.token = "token-A"
    fetches = len(registry.bundle_auth)
    assert _code(lambda: client.load_artifact("team/apply")) == "accepted"
    assert len(registry.bundle_auth) == fetches


# Spec: §4.7.11 (Attestation check step 8) — the checker reads the credential
# once, sends exactly that credential on the fetch, and keeps the bundle under
# it, so a token that changes during the fetch does not move the bundle to the
# new token.
def test_the_checker_keeps_a_bundle_under_the_credential_it_sent():
    raw = b"bundle bytes"
    d = digest(raw)
    current = {"token": "token-A"}
    sent: list[str | None] = []

    def fetch(dg: str, credential: str | None = None) -> bytes:
        sent.append(credential)
        current["token"] = "token-B"
        return raw

    checker = ac.Checker(None, fetch, credential=lambda: current["token"])  # type: ignore[arg-type]
    assert checker._bundle(d) == raw
    assert sent == ["token-A"]
    assert set(checker._bundles) == {(hashlib.sha256(b"token-A").hexdigest(), d)}
    # token-B has no bundle and fetches its own.
    assert checker._bundle(d) == raw
    assert sent == ["token-A", "token-B"]


# Spec: §4.7.11 (Attestation check step 8) — the HTTP fetcher sends the
# credential the checker names in place of the client's header, and sends no
# Authorization for the empty credential.
def test_the_http_fetcher_sends_the_named_credential():
    seen: list[str] = []

    class _H(http.server.BaseHTTPRequestHandler):
        def log_message(self, *a):
            pass

        def do_GET(self):  # noqa: N802
            seen.append(self.headers.get("Authorization", ""))
            self.send_response(404)
            self.send_header("Content-Length", "0")
            self.end_headers()

    server = http.server.HTTPServer(("127.0.0.1", 0), _H)
    t = threading.Thread(target=server.serve_forever, daemon=True)
    t.start()
    try:
        fetch = ac.http_bundle_fetcher(
            f"http://127.0.0.1:{server.server_address[1]}", lambda: {"Authorization": "Bearer token-A"}, 1 << 20, 5.0
        )
        for cred in (None, "token-B", ""):
            with pytest.raises(ac.BundleNotFound):
                fetch("sha256:" + "a" * 64, cred)
    finally:
        server.shutdown()
    assert seen == ["Bearer token-A", "Bearer token-B", ""]


# Spec: §4.7.11 (Attestation check step 8) — the token "X" and the token
# "Bearer X" are different credentials and keep different bundles, and no
# cache key holds a token.
def test_bundle_keys_hold_no_token_and_keep_bearer_prefixed_tokens_apart():
    raw = b"bundle bytes"
    d = digest(raw)
    current = {"token": "X"}
    sent: list[str | None] = []

    def fetch(dg: str, credential: str | None = None) -> bytes:
        sent.append(credential)
        return raw

    checker = ac.Checker(None, fetch, credential=lambda: current["token"])  # type: ignore[arg-type]
    checker._bundle(d)
    current["token"] = "Bearer X"
    checker._bundle(d)
    assert sent == ["X", "Bearer X"]
    assert len(checker._bundles) == 2
    for token_key, _ in checker._bundles:
        assert "X" not in token_key


# Spec: §4.7.11 (Attestation check step 8) — a token set to None is no
# credential, as the client treats any falsy token: the check fetches the
# bundle without an Authorization header, the registry withholds it, and the
# load is refused rather than raising AttributeError.
def test_a_none_token_is_no_credential(registry, signing_key, tmp_path):
    policy = tmp_path / "policy.json"
    policy.write_text(key_policy_text(signing_key.pem), encoding="utf-8")
    client = _client(registry, str(policy), "token-A")
    client.token = None  # type: ignore[assignment]
    assert _code(lambda: client.load_artifact("team/apply")) == "materialize.attestation_missing"
    assert registry.bundle_auth == [""]

    sent: list[str | None] = []

    def fetch(dg: str, credential: str | None = None) -> bytes:
        sent.append(credential)
        return b"raw"

    checker = ac.Checker(None, fetch, credential=lambda: None)  # type: ignore[arg-type,return-value]
    checker._bundle(digest(b"raw"))
    assert sent == [""]
