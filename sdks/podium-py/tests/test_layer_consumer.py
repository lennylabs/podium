"""Layer-qualified loads, delivery record version 3, and the refusal of version 2.

Spec: §4.6 (Same-ID copies), §4.7.10 (Record version negotiation,
Verification procedure step 2), §4.7.11 (Request binding), §7.2, §7.6.2,
§7.6.3
"""

from __future__ import annotations

import json
import os
import urllib.parse

import pytest
from conftest import served

from podium import Client, RegistryError, _sync_yaml

_REVISION = "2025-06-01T12:34:56.789012Z"


def _body(artifact_id: str = "finance/ap/pay-invoice", **extra) -> dict:
    body = {
        "id": artifact_id,
        "type": "rule",
        "version": "1.2.0",
        "content_hash": "sha256:" + "a" * 64,
        "sensitivity": "internal",
        "artifact_revision": _REVISION,
        "frontmatter": "---\nname: pay-invoice\n---\nPay.\n",
        "manifest_body": "Pay.\n",
    }
    body.update(extra)
    return served(body)


def _v3(layer: str, artifact_id: str = "finance/ap/pay-invoice") -> dict:
    return _body(artifact_id, delivery_record=3, layer=layer)


def _client(stub, **kwargs) -> Client:
    return Client(registry=f"http://127.0.0.1:{stub.server_port}", **kwargs)


def _query(stub) -> dict[str, list[str]]:
    return urllib.parse.parse_qs(urllib.parse.urlsplit(stub.last_path).query)


def _header(stub, name: str) -> str | None:
    for k, v in stub.last_headers.items():
        if k.lower() == name.lower():
            return v
    return None


# ---------------------------------------------------------------------------
# Requests.
# ---------------------------------------------------------------------------


# Spec: §7.2 (Load request, Delivery record version), §7.6 — a load that
# names a layer sends it in the layer parameter, every load asks for version
# 4, the highest version the client implements, and the result reports the
# attested serving layer.
def test_load_names_the_layer_and_asks_for_version_4(stub_server):
    stub_server.next_response = _v3("acme.legal_2")
    art = _client(stub_server).load_artifact("finance/ap/pay-invoice", layer="acme.legal_2")
    assert _query(stub_server)["layer"] == ["acme.legal_2"]
    assert _header(stub_server, "X-Podium-Delivery-Record") == "4"
    assert art.layer == "acme.legal_2"
    assert art.delivery_record == 3


# Spec: §7.2 (Load request) — an empty layer is absent from the request.
def test_load_without_a_layer_sends_none(stub_server):
    stub_server.next_response = _v3("org-defaults")
    art = _client(stub_server).load_artifact("finance/ap/pay-invoice")
    assert "layer" not in _query(stub_server)
    assert _header(stub_server, "X-Podium-Delivery-Record") == "4"
    assert art.layer == "org-defaults"


# Spec: §4.7.10 (Record version negotiation, Verification procedure step 2) —
# a registry before 0.8.0 ignores the header and serves version 2, which a load
# that names no layer refuses with materialize.request_mismatch, the
# constraint delivery_record, and served 2 and required 3.
# Matrix: §6.10 (materialize.request_mismatch)
def test_a_release_before_0_8_0_is_refused(stub_server):
    stub_server.next_response = _body(layer="team-finance", delivery_record=None)
    with pytest.raises(RegistryError) as exc:
        _client(stub_server).load_artifact("finance/ap/pay-invoice")
    assert exc.value.code == "materialize.request_mismatch"
    assert exc.value.details == {"constraint": "delivery_record", "served": 2, "required": 3}


# Spec: §4.7.11 (Request binding) — a load that names a layer refuses a
# version 2 record, and the details name both versions.
# Matrix: §6.10 (materialize.request_mismatch)
def test_named_layer_refuses_version_2(stub_server):
    stub_server.next_response = _body(layer="team-finance", delivery_record=None)
    with pytest.raises(RegistryError) as exc:
        _client(stub_server).load_artifact("finance/ap/pay-invoice", layer="team-finance")
    err = exc.value
    assert err.code == "materialize.request_mismatch"
    assert err.details == {"constraint": "delivery_record", "served": 2, "required": 3}
    # §6.10 — the message names both causes of a version 2 record.
    assert "release before 0.8.0" in err.message
    assert "removed the request header" in err.message


# Spec: §6.4 (Collisions with registry-side artifacts), §7.6 — with the
# workspace overlay holding the ID, a bare load is answered by the overlay, and
# a load that names a registry layer is answered by that layer's copy.
def test_named_layer_bypasses_the_overlay(stub_server, tmp_path):
    pkg = tmp_path / "overlay" / "finance" / "ap" / "pay-invoice"
    pkg.mkdir(parents=True)
    (pkg / "ARTIFACT.md").write_text(
        "---\ntype: rule\nversion: 9.0.0\nrule_mode: always\n---\n\nOverlay.\n", encoding="utf-8"
    )
    client = _client(stub_server, overlay_path=str(tmp_path / "overlay"))
    bare = client.load_artifact("finance/ap/pay-invoice")
    assert bare.version == "9.0.0"
    assert bare.delivery_record == 0 and stub_server.requests == []
    stub_server.next_response = _v3("team-finance")
    named = client.load_artifact("finance/ap/pay-invoice", layer="team-finance")
    assert named.layer == "team-finance"
    assert named.version == "1.2.0"
    assert _query(stub_server)["layer"] == ["team-finance"]


# Spec: §6.4 (Overlay layer label) — a load that the workspace overlay serves
# carries the layer `overlay`, whatever the overlay directory is called, and
# no overridden layers, record version, or registry request. An overlay
# directory named like a registry layer lends that name to nothing.
def test_overlay_load_carries_the_overlay_label(stub_server, tmp_path):
    root = tmp_path / "team-finance"
    pkg = root / "finance" / "ap" / "pay-invoice"
    pkg.mkdir(parents=True)
    (pkg / "ARTIFACT.md").write_text(
        "---\ntype: rule\nversion: 9.0.0\nrule_mode: always\n---\n\nOverlay.\n", encoding="utf-8"
    )
    art = _client(stub_server, overlay_path=str(root)).load_artifact("finance/ap/pay-invoice")
    assert art.version == "9.0.0" and stub_server.requests == []
    assert art.layer == "overlay"
    assert art.overrides == [] and art.delivery_record == 0


# Spec: §4.7.11 (Request binding) — a version 3 record of another layer than
# the one the request names is refused with the constraint layer.
# Matrix: §6.10 (materialize.request_mismatch)
def test_named_layer_refuses_another_layer(stub_server):
    stub_server.next_response = _v3("alice-personal")
    with pytest.raises(RegistryError) as exc:
        _client(stub_server).load_artifact("finance/ap/pay-invoice", layer="team-finance")
    assert exc.value.code == "materialize.request_mismatch"
    assert exc.value.details == {"constraint": "layer"}


# Spec: §4.7.10, §7.6.3 — the client takes no layer verification argument,
# and PODIUM_REQUIRE_LAYER_VERIFICATION, which it does not read, changes
# nothing: a version 2 record is refused whatever the variable holds.
def test_the_layer_verification_setting_is_removed(stub_server, monkeypatch):
    with pytest.raises(TypeError):
        _client(stub_server, require_layer_verification=False)
    monkeypatch.setenv("PODIUM_REQUIRE_LAYER_VERIFICATION", "false")
    stub_server.next_response = _body(delivery_record=None)
    with pytest.raises(RegistryError) as exc:
        _client(stub_server).load_artifact("finance/ap/pay-invoice")
    assert exc.value.details["constraint"] == "delivery_record"


# Spec: §7.6.2, §4.7.11 (Batch entries) — the batch body carries layer_pins
# and delivery_record 4, and each entry is bound to the layer of its ID.
# Matrix: §6.10 (materialize.request_mismatch)
def test_batch_binds_each_entry_to_its_layer_pin(stub_server):
    stub_server.next_response = [
        served({"id": "a", "status": "ok", "type": "rule", "version": "1.0.0", "artifact_revision": _REVISION,
                "delivery_record": 3}),
        served({"id": "b", "status": "ok", "type": "rule", "version": "1.0.0", "artifact_revision": _REVISION,
                "delivery_record": 3, "layer": "team-finance"}),
        served({"id": "c", "status": "ok", "type": "rule", "version": "1.0.0", "artifact_revision": _REVISION,
                "layer": "team-finance", "delivery_record": None}),
        served({"id": "d", "status": "ok", "type": "rule", "version": "1.0.0", "artifact_revision": _REVISION,
                "delivery_record": 3, "layer": "org-defaults"}),
    ]
    pins = {"b": "team-finance", "c": "team-finance", "d": "team-finance"}
    out = _client(stub_server).load_artifacts(["a", "b", "c", "d"], layer_pins=pins)
    body = json.loads(stub_server.last_body)
    assert body["layer_pins"] == {"b": "team-finance", "c": "team-finance", "d": "team-finance"}
    assert body["delivery_record"] == 4
    assert [r.status for r in out] == ["ok", "ok", "error", "error"]
    assert out[1].layer == "team-finance" and out[1].delivery_record == 3
    assert out[2].error.details["constraint"] == "delivery_record"
    assert out[3].error.details["constraint"] == "layer"


# Spec: §7.6.2 (Wire format) — a layer_pins or version_pins key that ids does
# not list raises registry.invalid_argument naming the member and the key
# before any request, layer_pins first; a key whose ID falls in another chunk
# of the call is valid.
# Matrix: §6.10 (registry.invalid_argument)
@pytest.mark.parametrize(
    "kwargs, want",
    [
        ({"layer_pins": {"a": "team-finance", "zz": "unused"}}, 'layer_pins key "zz"'),
        ({"version_pins": {"b": "1.0.0"}}, 'version_pins key "b"'),
        ({"layer_pins": {"y": "L", "x": "L"}, "version_pins": {"v": "1.0.0"}}, 'layer_pins key "x"'),
    ],
)
def test_batch_refuses_stray_pin_keys(stub_server, kwargs, want):
    with pytest.raises(RegistryError) as exc:
        _client(stub_server).load_artifacts(["a"], **kwargs)
    assert exc.value.code == "registry.invalid_argument"
    assert want in str(exc.value) and "names no ID that ids lists" in str(exc.value)
    assert stub_server.requests == []


# Spec: §7.6.2 (Wire format) — a call with no IDs refuses every pin key before
# it returns, and an empty pin map still returns no result.
def test_batch_with_no_ids_refuses_pins(stub_server):
    for kwargs in ({"layer_pins": {"x": "L"}}, {"version_pins": {"x": "1.0.0"}}):
        with pytest.raises(RegistryError) as exc:
            _client(stub_server).load_artifacts([], **kwargs)
        assert exc.value.code == "registry.invalid_argument"
    assert _client(stub_server).load_artifacts([], layer_pins={}) == []
    assert stub_server.requests == []


def test_batch_pin_key_in_another_chunk_is_valid(stub_server):
    ids = [f"team/a{i}" for i in range(51)]
    stub_server.next_response = []
    _client(stub_server).load_artifacts(ids, layer_pins={"team/a50": "team-finance"})
    bodies = [json.loads(b) for b in stub_server.bodies]
    assert len(bodies) == 2 and "layer_pins" not in bodies[0]
    assert bodies[1]["layer_pins"] == {"team/a50": "team-finance"}


# Spec: §7.6.2 — a batch with no layer pin sends no layer_pins member.
def test_batch_without_layer_pins_sends_none(stub_server):
    stub_server.next_response = [
        served({"id": "a", "status": "ok", "type": "rule", "version": "1.0.0", "artifact_revision": _REVISION,
                "delivery_record": 3}),
    ]
    out = _client(stub_server).load_artifacts(["a"], layer_pins={"a": ""})
    assert "layer_pins" not in json.loads(stub_server.last_body)
    assert out[0].status == "ok" and out[0].delivery_record == 3 and out[0].layer == ""


# Spec: §4.7.10 (Verification procedure step 2), §7.6.2 — every version 2
# entry is refused, and the other entries decode.
# Matrix: §6.10 (materialize.request_mismatch)
def test_batch_refuses_version_2_entries(stub_server):
    stub_server.next_response = [
        served({"id": "a", "status": "ok", "type": "rule", "version": "1.0.0", "artifact_revision": _REVISION,
                "delivery_record": None}),
        served({"id": "b", "status": "ok", "type": "rule", "version": "1.0.0", "artifact_revision": _REVISION,
                "delivery_record": 3}),
    ]
    out = _client(stub_server).load_artifacts(["a", "b"])
    assert out[0].status == "error" and out[0].error.code == "materialize.request_mismatch"
    assert out[0].error.details == {"constraint": "delivery_record", "served": 2, "required": 3}
    assert out[1].status == "ok"


# Spec: §4.7.11 (Known keys), §7.5.2 — defaults.require_layer_verification,
# which an earlier release read, is an unknown key of the user's own file,
# and the refusal tells the user to delete it.
def test_removed_key_is_unknown(tmp_path):
    path = tmp_path / "sync.yaml"
    path.write_text("defaults:\n  require_layer_verification: true\n  attestation:\n    policy: warn\n")
    with pytest.raises(_sync_yaml.BlockError, match="defaults.require_layer_verification.*delete the key"):
        _sync_yaml.read_attestation_block(str(path), user=True)


# Spec: §4.6 (Same-ID copies), §7.2 (Other response members) — the result
# carries the overridden layers the response names, outside the record.
def test_load_reports_overrides(stub_server):
    stub_server.next_response = _body(delivery_record=3, layer="alice-personal",
                                      overrides=["team-finance", "org-defaults"])
    art = _client(stub_server).load_artifact("finance/ap/pay-invoice")
    assert art.overrides == ["team-finance", "org-defaults"]


# Spec: §7.2 (Other response members) — an absent member, and one that is not
# an array of strings, read as no overridden layer.
@pytest.mark.parametrize("value", [None, "team-finance", ["team-finance", 5], {"a": "b"}])
def test_load_reads_absent_or_mistyped_overrides_as_empty(stub_server, value):
    extra = {} if value is None else {"overrides": value}
    stub_server.next_response = _body(delivery_record=3, **extra)
    art = _client(stub_server).load_artifact("finance/ap/pay-invoice")
    assert art.overrides == [] and art.layer == ""


# Spec: §7.6.2 — an ok batch entry carries its overrides as well.
def test_batch_reports_overrides(stub_server):
    stub_server.next_response = [
        served({"id": "a", "status": "ok", "type": "rule", "version": "1.0.0", "artifact_revision": _REVISION,
                "delivery_record": 3, "layer": "alice-personal", "overrides": ["team-finance"]}),
        served({"id": "b", "status": "ok", "type": "rule", "version": "1.0.0", "artifact_revision": _REVISION,
                "delivery_record": 3}),
    ]
    out = _client(stub_server).load_artifacts(["a", "b"])
    assert out[0].overrides == ["team-finance"] and out[1].overrides == []
