"""The SHA-384 digests a version 3 delivery record frames, through the client.

Every client case reaches the client through HTTP against a stub registry, so
it covers the decode, the step 6 checks, and the recompute as a caller sees
them.
"""

from __future__ import annotations

import pytest
from conftest import digest, digest384, served

from podium import Client, RegistryError, _delivery

MISMATCH = "materialize.content_hash_mismatch"
SIGNATURE_INVALID = "materialize.signature_invalid"
LAYER = "team-finance"


def _v3(name: str, **extra) -> dict:
    body = {
        "id": name,
        "type": "rule",
        "version": "1.0.0",
        "content_hash": digest(b"stored " + name.encode()),
        "content_digest": digest384(b"stored " + name.encode()),
        "sensitivity": "internal",
        "artifact_revision": "2025-06-01T12:34:56.789012Z",
        "frontmatter": f"---\nname: {name}\n---\nBody.\n",
        "manifest_body": "Body.\n",
        "delivery_record": 3,
        "layer": LAYER,
    }
    body.update(extra)
    return body


def _client(stub) -> Client:
    return Client(registry=f"http://127.0.0.1:{stub.server_port}")


def _raises(code: str, call) -> RegistryError:
    with pytest.raises(RegistryError) as exc:
        call()
    assert exc.value.code == code, exc.value
    return exc.value


# Spec: §4.7.10 — a fixed version 3 record hashes to the recorded sha384:
# digest and the version 2 record of the same served version to the recorded
# sha256: digest, the values pkg/version pins.
def test_delivery_hash_pinned_digests():
    record = {
        "record_version": _delivery.RECORD_V3,
        "id": "team/review",
        "layer": "team-finance",
        "version": "1.2.0",
        "type": "skill",
        "content_hash": "sha256:abc",
        "content_digest": "sha384:abc",
        "sensitivity": "internal",
        "artifact_revision": "2025-01-01T00:00:00.000000Z",
        "frontmatter": "---\nname: review\n---\n",
        "manifest_body": "body\n",
        "skill_raw": "---\nname: review\n---\nskill\n",
        "resources": {"ref.md": "sha256:rrr", "a.md": "sha256:aaa"},
        "resource_digests": {"ref.md": "sha384:rrr", "a.md": "sha384:aaa"},
    }
    assert _delivery.delivery_hash(record) == (
        "sha384:e51eae57f0df7fc72f31e40ae52a7a63de81c705cbaf96d43885a15aab596b7bfaf34e2d647274da54a9061b7bcefab6"
    )
    record["record_version"] = _delivery.RECORD_V2
    assert _delivery.delivery_hash(record) == "sha256:15123656698d8ee1362a0e09ba521eb37bf4bb5dc7fcde3deb887e8c24c5c26f"


# Spec: §4.7.10 — step 6 compares both digests and skips an empty one.
def test_check_linked_compares_the_content_digest():
    body = b"payload"
    _delivery.check_linked(body, digest(body), "x", digest384(body))
    _delivery.check_linked(body, "", "x", "")
    _raises(MISMATCH, lambda: _delivery.check_linked(body, digest(body), "x", digest384(b"other")))
    assert _delivery.resource_content_digest(b"") == digest384(b"")


# Spec: §4.7.10, §7.2 — a version 3 load with a large resource link verifies
# and returns the served content digest's record; the hash is sha384:.
def test_version3_load_with_a_large_link_verifies(stub_server, object_server, tmp_path):
    url = object_server.base + "/objects/big.bin"
    object_server.objects["/objects/big.bin"] = b"BIG"
    body = served(_v3("acme/v3", large_resources={"big.bin": {"presigned_url": url}}), fetched={url: b"BIG"})
    assert body["large_resources"]["big.bin"]["content_digest"] == digest384(b"BIG")
    assert body["delivery_hash"].startswith("sha384:")
    stub_server.next_response = body
    art = _client(stub_server).load_artifact("acme/v3")
    assert art.delivery_hash == body["delivery_hash"]
    art.materialize(str(tmp_path))
    assert (tmp_path / "acme" / "v3" / "big.bin").read_bytes() == b"BIG"


# Spec: §4.7.10 step 6 — a fetched body that matches its content_hash and
# differs from its content_digest is refused, and nothing is written.
def test_version3_large_body_failing_its_content_digest_is_refused(stub_server, object_server, tmp_path):
    url = object_server.base + "/objects/big.bin"
    object_server.objects["/objects/big.bin"] = b"BIG"
    link = {"presigned_url": url, "content_hash": digest(b"BIG"), "content_digest": digest384(b"other")}
    stub_server.next_response = served(_v3("acme/v3", large_resources={"big.bin": link}), fetched={url: b"BIG"})
    art = _client(stub_server).load_artifact("acme/v3")
    err = _raises(MISMATCH, lambda: art.materialize(str(tmp_path / "out")))
    assert "content digest" in err.message
    assert not (tmp_path / "out").exists()


# Spec: §4.7.10 step 7 — the registry framed the true digest and the link
# serves none, so the recompute differs from the served hash.
def test_version3_link_with_an_emptied_content_digest_is_refused(stub_server, object_server):
    url = object_server.base + "/objects/big.bin"
    object_server.objects["/objects/big.bin"] = b"BIG"
    body = served(_v3("acme/v3", large_resources={"big.bin": {"presigned_url": url}}), fetched={url: b"BIG"})
    del body["large_resources"]["big.bin"]["content_digest"]
    stub_server.next_response = body
    err = _raises(MISMATCH, lambda: _client(stub_server).load_artifact("acme/v3"))
    assert "recomputed delivery hash" in err.message


# Spec: §4.7.10 step 7 — a version 3 record whose delivery_hash is a sha256:
# value is refused with materialize.content_hash_mismatch.
def test_version3_record_under_a_sha256_hash_is_refused(stub_server):
    body = served(_v3("acme/v3"))
    body["delivery_hash"] = "sha256:" + "0" * 64
    stub_server.next_response = body
    _raises(MISMATCH, lambda: _client(stub_server).load_artifact("acme/v3"))


# Spec: §4.7.10, §7.6.2 — a version 3 batch entry frames each reference's
# content_digest: an inline body that matches its content_hash and fails its
# content_digest is an error entry, and a presigned reference keeps its digest
# for the check at materialize time.
def test_version3_batch_checks_the_reference_digests(stub_server, tmp_path):
    bad = served(_v3("acme/b", status="ok", resources=[{"path": "a.md", "inline": "A", "content_digest": digest384(b"x")}]))
    good = served(
        _v3("acme/a", status="ok", resources=[{"path": "big.bin", "presigned_url": "http://store/big"}]),
        fetched={"http://store/big": b"BIG"},
    )
    stub_server.next_response = [good, bad]
    out = _client(stub_server).load_artifacts(["acme/a", "acme/b"])
    assert out[0].status == "ok" and out[1].error.code == MISMATCH
    assert out[0].resources[0]["content_digest"] == digest384(b"BIG")
    # The reference's content_hash is set to the forged body's digest, so only
    # the content_digest check can refuse the forged body.
    out[0].resources[0]["content_hash"] = digest(b"forged")
    _raises(MISMATCH, lambda: out[0].materialize(str(tmp_path / "bad"), fetch=lambda url: b"forged"))
    out[0].resources[0]["content_hash"] = digest(b"BIG")
    out[0].materialize(str(tmp_path / "ok"), fetch=lambda url: b"BIG")
    assert (tmp_path / "ok" / "acme" / "a" / "big.bin").read_bytes() == b"BIG"


# Spec: §4.7.10 step 2 — a version 2 body ignores content_digest members,
# a mistyped one included, and its hash stays sha256:.
def test_version2_body_ignores_content_digest_members(stub_server):
    body = _v3("acme/v2")
    del body["delivery_record"], body["layer"]
    sealed = served(body)
    sealed["content_digest"] = 5
    assert sealed["delivery_hash"].startswith("sha256:")
    stub_server.next_response = sealed
    assert _client(stub_server).load_artifact("acme/v2").delivery_hash == sealed["delivery_hash"]


# Spec: §4.7.9 — the verifier refuses every signed value other than sha256:
# with 64 lowercase hexadecimal digits and sha384: with 96, before it checks
# a signature.
@pytest.mark.parametrize(
    "value",
    ["md5:" + "ab" * 16, "sha3-256:" + "ab" * 32, "sha256:" + "AB" * 32, "sha256:" + "ab" * 48, "sha384:" + "ab" * 32, ""],
)
def test_verifier_refuses_other_signed_values(value):
    _raises(SIGNATURE_INVALID, lambda: _delivery._hash_bytes(value))


def test_verifier_accepts_both_digest_forms():
    assert len(_delivery._hash_bytes("sha256:" + "ab" * 32)) == 32
    assert len(_delivery._hash_bytes("sha384:" + "ab" * 48)) == 48


def _manifest_link_body(object_server, doc: bytes, record: dict, **link) -> dict:
    url = object_server.base + "/objects/doc.md"
    object_server.objects["/objects/doc.md"] = doc
    record.update(frontmatter="", manifest_body="", manifest_body_url=dict({"presigned_url": url}, **link))
    return served(record, fetched={url: doc})


# Spec: §4.7.10 step 6 — load_artifact checks a version 3 manifest_body_url
# document against the link's content_digest: a document that matches the
# link's content_hash and not its content_digest is refused.
def test_version3_manifest_document_failing_its_content_digest_is_refused(stub_server, object_server):
    doc = b"---\nname: big\n---\nBig body.\n"
    stub_server.next_response = _manifest_link_body(
        object_server, doc, _v3("acme/v3"), content_hash=digest(doc), content_digest=digest384(b"other")
    )
    err = _raises(MISMATCH, lambda: _client(stub_server).load_artifact("acme/v3"))
    assert "manifest_body_url document: content digest" in err.message


# Spec: §4.7.10 step 2 — a version 2 manifest_body_url link's content_digest
# lies outside the record, so a bogus one is ignored and the load verifies.
def test_version2_manifest_link_ignores_a_bogus_content_digest(stub_server, object_server):
    doc = b"---\nname: big\n---\nBig body.\n"
    body = _v3("acme/v2")
    del body["delivery_record"], body["layer"], body["content_digest"]
    stub_server.next_response = _manifest_link_body(
        object_server, doc, body, content_hash=digest(doc), content_digest=digest384(b"other")
    )
    art = _client(stub_server).load_artifact("acme/v2")
    assert (art.frontmatter, art.manifest_body) == (doc.decode(), "Big body.\n")


# Spec: §4.7.11 (Request binding) — a single load and a batch entry at a
# sha384: pin are bound to the served content digest of a version 3 record,
# in either case of the pin's digits; another digest and a version 2 record
# are refused with the constraint content_digest.
def test_sha384_pin_binds_the_served_content_digest(stub_server):
    body = _v3("acme/pinned")
    pin = body["content_digest"]
    upper = "sha384:" + pin[len("sha384:") :].upper()
    stub_server.next_response = served(body)
    assert _client(stub_server).load_artifact("acme/pinned", version=upper).version == "1.0.0"

    other = "sha384:" + "e" * 96
    stub_server.next_response = served(body)
    err = _raises("materialize.request_mismatch", lambda: _client(stub_server).load_artifact("acme/pinned", version=other))
    assert err.details["constraint"] == "content_digest"

    v2 = {k: v for k, v in body.items() if k not in ("delivery_record", "layer", "content_digest")}
    stub_server.next_response = served(v2)
    err = _raises("materialize.request_mismatch", lambda: _client(stub_server).load_artifact("acme/pinned", version=pin))
    assert err.details["constraint"] == "content_digest"

    entry = served(_v3("acme/pinned", status="ok", resources=[]))
    stub_server.next_response = [entry]
    out = _client(stub_server).load_artifacts(["acme/pinned"], version_pins={"acme/pinned": other})
    assert out[0].status == "error" and out[0].error.details["constraint"] == "content_digest"
    stub_server.next_response = [entry]
    out = _client(stub_server).load_artifacts(["acme/pinned"], version_pins={"acme/pinned": upper})
    assert out[0].status == "ok"
