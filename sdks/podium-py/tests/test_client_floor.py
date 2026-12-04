"""Tests for the §7.2.3 client version floor in the Python SDK."""

from __future__ import annotations

import socket
import threading
import time
import warnings

import pytest
from attest_helpers import key_policy_text
from conftest import served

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


# spec: §7.2.3, §4.7.11 — the body of a 400 is read inside the bundle fetch's
# deadline: a registry that sends the headers of a 400 and then stalls ends
# the fetch at the deadline as network.registry_unreachable.
def test_refusal_body_is_read_inside_the_fetch_deadline():
    port = _raw_server(b"HTTP/1.1 400 Bad Request\r\nContent-Type: application/json\r\nContent-Length: 100000\r\n\r\n{", 3.0)
    fetch = ac.http_bundle_fetcher(f"http://127.0.0.1:{port}", dict, 1 << 20, 0.5)
    start = time.monotonic()
    with pytest.raises(RegistryError) as info:
        fetch("sha256:" + "c" * 64)
    assert info.value.code == "network.registry_unreachable"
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


# spec: §7.2.3, §4.7.11 — a 400 whose body the connection cuts short is a
# transport failure: the fetch reports network.registry_unreachable rather
# than letting http.client's IncompleteRead escape.
def test_truncated_refusal_body_is_a_transport_failure():
    port = _raw_server(b"HTTP/1.1 400 Bad Request\r\nContent-Type: application/json\r\nContent-Length: 1000\r\n\r\n{\"code\":", 0.0)
    fetch = ac.http_bundle_fetcher(f"http://127.0.0.1:{port}", dict, 1 << 20, 5.0)
    with pytest.raises(RegistryError) as info:
        fetch("sha256:" + "e" * 64)
    assert info.value.code == "network.registry_unreachable"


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
