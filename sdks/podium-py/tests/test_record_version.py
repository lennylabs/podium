"""A delivery record of a version this release does not implement.

Spec: §4.7.10 (Record version changes, Verification procedure step 2),
§6.10, §7.6 (Unsupported record version), §7.6.2
"""

from __future__ import annotations

import hashlib
import os

import pytest
from conftest import public_key_of, served

from podium import Client, RecordVersionUnsupported, RegistryError

_REVISION = "2025-06-01T12:34:56.789012Z"
_NOTICE = (
    "The registry served delivery record version 4, which this release of the "
    "Podium client does not implement; update the client."
)


def _other_serialization(artifact_id: str) -> tuple[str, str]:
    """A content_hash and content digest of a serialization other than §4.7.6."""
    joined = ("podium/other-serialization\0" + artifact_id).encode()
    return "sha256:" + hashlib.sha256(joined).hexdigest(), "sha384:" + hashlib.sha384(joined).hexdigest()


def _v3_body(artifact_id: str = "team/x", **extra) -> dict:
    content_hash, content_digest = _other_serialization(artifact_id)
    body = {
        "id": artifact_id,
        "type": "rule",
        "version": "1.0.0",
        "content_hash": content_hash,
        "content_digest": content_digest,
        "artifact_revision": _REVISION,
        "frontmatter": "---\nname: x\n---\nbody\n",
        "manifest_body": "body\n",
        "delivery_record": 3,
        "layer": "team-finance",
    }
    body.update(extra)
    return body


def _later(body: dict) -> dict:
    """Rewrite a sealed body as a registry of a later release serves it."""
    out = dict(body)
    out["delivery_record"] = 4
    out["delivery_hash"] = "sha512:" + "ab" * 64
    out["record_extensions"] = {"signature_algorithm": "ml-dsa-87"}
    return out


def _client(stub, **kwargs) -> Client:
    return Client(registry=f"http://127.0.0.1:{stub.server_port}", **kwargs)


def _assert_notice(err: BaseException) -> None:
    assert isinstance(err, RecordVersionUnsupported)
    assert isinstance(err, RegistryError)
    assert err.code == "materialize.record_version_unsupported"
    assert err.details == {"served": 4, "implemented": 3}
    assert err.retryable is False
    assert str(err) == _NOTICE
    assert "delivery record version 4" in err.suggested_action


# Spec: §4.7.10 step 2, §6.10, §7.6 — a single load of a version 4 record
# raises RecordVersionUnsupported, which a caller that catches RegistryError
# also catches, under every signature policy and either layer verification
# setting, for a bare and a layer-qualified load.
# Matrix: §6.10 (materialize.record_version_unsupported)
@pytest.mark.parametrize("policy", ["never", "always"])
@pytest.mark.parametrize("strict", [False, True])
def test_load_of_a_later_record_version_raises_the_upgrade_notice(stub_server, policy, strict):
    seed = os.urandom(32)
    stub_server.next_response = _later(served(_v3_body(), sign_with=seed))
    kwargs = {"verify_signatures": policy, "require_layer_verification": strict}
    if policy == "always":
        kwargs["verify_keys"] = public_key_of(seed)
    client = _client(stub_server, **kwargs)
    for layer in ("", "team-finance"):
        with pytest.raises(RegistryError) as exc:
            client.load_artifact("team/x", layer=layer)
        _assert_notice(exc.value)


# Spec: §7.6.2, §7.6 — a batch entry of a version 4 record becomes an error
# result carrying the refusal, and the other entries are verified as before.
def test_batch_entry_of_a_later_record_version_is_an_error_result(stub_server):
    stub_server.next_response = [
        _later(served({**_v3_body("a"), "status": "ok"})),
        served({**_v3_body("b"), "status": "ok"}),
    ]
    out = _client(stub_server).load_artifacts(["a", "b"])
    assert [r.status for r in out] == ["error", "ok"]
    _assert_notice(out[0].error)
    assert out[1].delivery_record == 3


# Spec: §4.7.10 (Record version changes) — a version 3 record whose
# content_hash and content digest another serialization produced is
# accepted, because the SDK recomputes neither value from a response.
def test_content_hash_of_another_serialization_is_accepted(stub_server):
    stub_server.next_response = served(_v3_body())
    art = _client(stub_server).load_artifact("team/x", layer="team-finance")
    assert art.manifest_body == "body\n"
    assert art.delivery_record == 3
    assert art.layer == "team-finance"
