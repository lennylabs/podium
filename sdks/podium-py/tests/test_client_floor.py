"""Tests for the §7.2.3 client version floor in the Python SDK."""

from __future__ import annotations

import base64
import http.server
import json
import socket
import struct
import threading
import time
import warnings

import pytest
from attest_helpers import digest, key_bundle, key_policy_text, statement
from conftest import _start, _stop, served

from podium import Client, ClientVersionUnsupported, RegistryError
from podium import _attest_check as ac
from podium.client import _registry_error_from_envelope, _render_floor_message

_REFUSAL = {
    "code": "registry.client_version_unsupported",
    "message": "Your current version (0.7.0) is no longer supported. Please update podium.",
    "details": {"client": "sdk", "version": "0.7.0", "minimum": "0.8.0"},
    "retryable": False,
    "suggested_action": "Update the client to version 0.8.0 or later.",
}


# spec: §7.2.3, §7.6 — a refused request raises ClientVersionUnsupported, a
# RegistryError, carrying the message, the details, and the suggested action;
# its string form is the message alone.
def test_refusal_raises_client_version_unsupported(stub_server):
    stub_server.next_status = 400
    stub_server.next_response = _REFUSAL
    client = Client(registry=f"http://127.0.0.1:{stub_server.server_port}")
    with pytest.raises(ClientVersionUnsupported) as info:
        client.search_artifacts("variance")
    err = info.value
    assert isinstance(err, RegistryError)
    assert err.code == "registry.client_version_unsupported"
    assert err.message == _REFUSAL["message"]
    assert str(err) == _REFUSAL["message"]
    assert err.details == {"client": "sdk", "version": "0.7.0", "minimum": "0.8.0"}
    assert err.suggested_action == "Update the client to version 0.8.0 or later."
    assert err.retryable is False


# spec: §7.2.3, §7.6, §4.6 (Layer-qualified reads) — a refused load that
# names one layer's copy, and a refused batch load with a layer pin, raise
# ClientVersionUnsupported, and each request carried its layer.
def test_layer_qualified_loads_raise_client_version_unsupported(stub_server):
    stub_server.next_status = 400
    stub_server.next_response = _REFUSAL
    client = Client(registry=f"http://127.0.0.1:{stub_server.server_port}")
    with pytest.raises(ClientVersionUnsupported):
        client.load_artifact("team/x", layer="team-finance")
    assert "layer=team-finance" in stub_server.last_path
    with pytest.raises(ClientVersionUnsupported):
        client.load_artifacts(["team/x"], layer_pins={"team/x": "team-finance"})
    assert stub_server.last_path == "/v1/artifacts:batchLoad"


# spec: §7.2.3 — the message is rendered whatever the registry sends: control
# characters removed, invalid UTF-8 replaced, and at most 1024 code points.
def test_refusal_message_is_rendered(stub_server):
    stub_server.next_status = 400
    stub_server.next_response = (
        b'{"code":"registry.client_version_unsupported","message":"\\u001b[2JUpdate\\u009b31m \xff podium.\\r\\n"}'
    )
    client = Client(registry=f"http://127.0.0.1:{stub_server.server_port}")
    with pytest.raises(ClientVersionUnsupported) as info:
        client.load_domain("finance")
    assert str(info.value) == "[2JUpdate31m \uFFFD podium."


# spec: §7.2.3 — an empty result becomes the code, and the rendered message
# keeps 1024 code points.
def test_render_floor_message_bounds():
    assert _render_floor_message("\x1b\x00\x7f") == "registry.client_version_unsupported"
    assert _render_floor_message(None) == "registry.client_version_unsupported"
    # A lone surrogate, what a JSON escape of invalid UTF-16 decodes to, is
    # replaced rather than passed to the terminal.
    assert _render_floor_message("a\ud800b") == "a\ufffd\ufffd\ufffdb"
    long = "é" * 2000
    assert len(_render_floor_message(long)) == 1024
    assert _render_floor_message("café «ok» {version}") == "café «ok» {version}"


# spec: §6.10 — another code keeps mapping to the base error.
def test_other_code_is_not_client_version_unsupported():
    err = _registry_error_from_envelope({"code": "registry.invalid_argument", "message": "x"})
    assert not isinstance(err, ClientVersionUnsupported)
    err = _registry_error_from_envelope({"code": "registry.client_version_unsupported"})
    assert isinstance(err, ClientVersionUnsupported)
    assert err.message == "registry.client_version_unsupported"
    assert err.suggested_action == ""


# spec: §7.2.3 — a bundle fetch the client version floor refuses raises
# ClientVersionUnsupported under warn and under require, rather than an
# attestation code or a warning.
def test_refused_bundle_fetch_raises_client_version_unsupported(stub_server, signing_key, tmp_path):
    d = "sha256:" + "b" * 64
    stub_server.routes[f"/v1/attestations/{d}"] = (400, _REFUSAL)
    body = {
        "id": "team/apply",
        "type": "rule",
        "version": "1.0.0",
        "content_hash": "sha256:" + "1" * 64,
        "frontmatter": "---\ntype: rule\nversion: 1.0.0\nrule_mode: always\n---\n\nApply.\n",
        "manifest_body": "Apply.\n",
        "attestations": [{"digest": d}],
    }
    for mode in ("warn", "require"):
        stub_server.next_response = served(body)
        policy = tmp_path / f"policy-{mode}.json"
        policy.write_text(key_policy_text(signing_key.pem, mode), encoding="utf-8")
        client = Client(
            registry=f"http://127.0.0.1:{stub_server.server_port}",
            verify_signatures="never",
            attestation_policy_file=str(policy),
        )
        with warnings.catch_warnings():
            warnings.simplefilter("error")
            with pytest.raises(ClientVersionUnsupported) as info:
                client.load_artifact("team/apply")
        assert str(info.value) == _REFUSAL["message"], mode


# spec: §7.2.3, §7.6 — the event stream raises the same error.
def test_subscribe_raises_client_version_unsupported(stub_server):
    stub_server.next_status = 400
    stub_server.next_response = _REFUSAL
    client = Client(registry=f"http://127.0.0.1:{stub_server.server_port}")
    with pytest.raises(ClientVersionUnsupported) as info:
        next(iter(client.subscribe(["artifact.published"])))
    assert str(info.value) == _REFUSAL["message"]


def _raw_server(response: bytes, hold: float):
    """Serve one connection: send response, then hold it open for hold seconds."""
    srv = socket.socket()
    srv.bind(("127.0.0.1", 0))
    srv.listen(1)

    def serve() -> None:
        conn, _ = srv.accept()
        conn.recv(65536)
        conn.sendall(response)
        time.sleep(hold)
        conn.close()
        srv.close()

    threading.Thread(target=serve, daemon=True).start()
    return srv.getsockname()[1]


# spec: §7.2.3, §4.7.11 (Attestation check step 8) — the body of a 400 is read
# inside the bundle fetch's deadline: a registry that sends the headers of a
# 400 and then stalls cannot hold the fetch past the deadline. The status of
# the answer decides its outcome, so the stalled 400 is
# materialize.attestation_invalid with the constraint fetch, as in the Go and
# TypeScript consumers.
def test_refusal_body_is_read_inside_the_fetch_deadline():
    port = _raw_server(b"HTTP/1.1 400 Bad Request\r\nContent-Type: application/json\r\nContent-Length: 100000\r\n\r\n{", 3.0)
    fetch = ac.http_bundle_fetcher(f"http://127.0.0.1:{port}", dict, 1 << 20, 0.5)
    start = time.monotonic()
    with pytest.raises(RegistryError) as info:
        fetch("sha256:" + "c" * 64)
    assert info.value.code == "materialize.attestation_invalid"
    assert info.value.details.get("constraint") == "fetch"
    assert not isinstance(info.value, ClientVersionUnsupported)
    assert time.monotonic() - start < 2.5


# spec: §7.2.3 — the refusal body is read up to 64 KiB, as the Go consumer
# reads it; a longer body is no refusal.
def test_refusal_body_is_capped(stub_server):
    padded = dict(_REFUSAL, padding="x" * (70 * 1024))
    d = "sha256:" + "d" * 64
    stub_server.routes[f"/v1/attestations/{d}"] = (400, padded)
    fetch = ac.http_bundle_fetcher(f"http://127.0.0.1:{stub_server.server_port}", dict, 1 << 20, 5.0)
    with pytest.raises(RegistryError) as info:
        fetch(d)
    assert not isinstance(info.value, ClientVersionUnsupported)
    assert info.value.code == "materialize.attestation_invalid"


# spec: §4.7.11 (Attestation check step 8), §7.2.3 — a 400 whose body the
# connection cuts short, under its Content-Length or mid-chunk, carries no
# readable refusal, so it is the 4xx answer step 8 names:
# materialize.attestation_invalid with the constraint fetch, as in the Go
# and TypeScript consumers.
@pytest.mark.parametrize(
    "response",
    [
        b"HTTP/1.1 400 Bad Request\r\nContent-Type: application/json\r\nContent-Length: 1000\r\n\r\n{\"code\":",
        b"HTTP/1.1 400 Bad Request\r\nContent-Type: application/json\r\nTransfer-Encoding: chunked\r\n\r\n40\r\n{\"code\":",
    ],
    ids=["content-length", "chunked"],
)
def test_truncated_refusal_body_is_invalid(response):
    port = _raw_server(response, 0.0)
    fetch = ac.http_bundle_fetcher(f"http://127.0.0.1:{port}", dict, 1 << 20, 5.0)
    with pytest.raises(RegistryError) as info:
        fetch("sha256:" + "e" * 64)
    assert info.value.code == "materialize.attestation_invalid"
    assert info.value.details.get("constraint") == "fetch"


# spec: §4.7.11 (Attestation check step 8) — a 200 bundle body cut short,
# mid-chunk or before the length its Content-Length names, is also a
# transport failure, so the reference is unusable rather than invalid.
@pytest.mark.parametrize(
    "response",
    [
        b"HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nTransfer-Encoding: chunked\r\n\r\n40\r\n{\"bundle\":",
        b"HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 500\r\n\r\n{\"bundle\":",
    ],
    ids=["chunked", "content-length"],
)
def test_truncated_bundle_body_is_a_transport_failure(response):
    port = _raw_server(response, 0.0)
    fetch = ac.http_bundle_fetcher(f"http://127.0.0.1:{port}", dict, 1 << 20, 5.0)
    with pytest.raises(RegistryError) as info:
        fetch("sha256:" + "f" * 64)
    assert info.value.code == "network.registry_unreachable"


def _resetting_server(head: bytes):
    """Serve one connection: send head, then reset the connection."""
    srv = socket.socket()
    srv.bind(("127.0.0.1", 0))
    srv.listen(1)

    def serve() -> None:
        conn, _ = srv.accept()
        conn.recv(65536)
        conn.sendall(head)
        time.sleep(0.05)
        # SO_LINGER with a zero timeout makes close() send a reset.
        conn.setsockopt(socket.SOL_SOCKET, socket.SO_LINGER, struct.pack("ii", 1, 0))
        conn.close()
        srv.close()

    threading.Thread(target=serve, daemon=True).start()
    return srv.getsockname()[1]


# spec: §4.7.11 (Attestation check step 8) — a connection the registry resets
# while the body is read: the status of a 400 decides it, so it is invalid
# (fetch), and a 200 whose body cannot be read in full is a transport failure.
@pytest.mark.parametrize(
    ("head", "code"),
    [
        (b"HTTP/1.1 400 Bad Request\r\nContent-Type: application/json\r\nContent-Length: 1000\r\n\r\n{", "materialize.attestation_invalid"),
        (b"HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 1000\r\n\r\n{", "network.registry_unreachable"),
    ],
    ids=["400", "200"],
)
def test_reset_bundle_fetch(head, code):
    port = _resetting_server(head)
    fetch = ac.http_bundle_fetcher(f"http://127.0.0.1:{port}", dict, 1 << 20, 5.0)
    with pytest.raises(RegistryError) as info:
        fetch("sha256:" + "9" * 64)
    assert info.value.code == code


class _TwoReferenceRegistry(http.server.BaseHTTPRequestHandler):
    """Serve a load whose record references two bundles: one 400 whose body
    the connection cuts short, and one bundle that verifies."""

    def log_message(self, format, *args):  # noqa: A002 - signature inherited
        pass

    def do_GET(self):  # noqa: N802 - signature inherited
        path = self.path.split("?", 1)[0]
        if path == self.server.truncated:  # type: ignore[attr-defined]
            self.send_response(400)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", "1000")
            self.end_headers()
            self.wfile.write(b'{"code":')
            self.close_connection = True
            return
        body = self.server.routes[path]  # type: ignore[attr-defined]
        data = json.dumps(body).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)


# spec: §4.7.11 (Attestation check step 8) — under require, a record with two
# references, one of whose bundle fetches answers a 400 the connection cuts
# short, is refused with materialize.attestation_invalid (fetch) although the
# other reference verifies: the truncated 4xx stops the check, as in the Go
# and TypeScript consumers.
def test_truncated_400_stops_the_check_under_require(signing_key, tmp_path):
    from test_attestation_client import _body, _signed_digest

    body = _body()
    good = key_bundle(signing_key, statement([("team/apply@1.0.0", _signed_digest(body))]))
    good_digest = digest(good)
    bad_digest = "sha256:" + "9" * 64
    record = served(dict(body, attestations=[{"digest": bad_digest}, {"digest": good_digest}]))
    server = _start(_TwoReferenceRegistry)
    try:
        server.truncated = f"/v1/attestations/{bad_digest}"
        server.routes = {
            "/v1/load_artifact": record,
            f"/v1/attestations/{good_digest}": {"bundle": base64.b64encode(good).decode()},
        }
        policy = tmp_path / "policy.json"
        policy.write_text(key_policy_text(signing_key.pem), encoding="utf-8")
        client = Client(registry=f"http://127.0.0.1:{server.server_port}", verify_signatures="never", attestation_policy_file=str(policy))
        with pytest.raises(RegistryError) as info:
            client.load_artifact("team/apply")
        assert info.value.code == "materialize.attestation_invalid"
        assert info.value.details.get("constraint") == "fetch"
    finally:
        _stop(server)
