"""Tests for the §7.2.3 client version floor in the Python SDK."""

from __future__ import annotations

import pytest

from podium import Client, ClientVersionUnsupported, RegistryError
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
