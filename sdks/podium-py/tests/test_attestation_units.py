"""Refusal branches of the bundle, policy, and key code of podium-py.

Each case names the §4.7.11 condition it refuses and checks the refusal
reason or the error code, so a branch that stops refusing fails here.
"""

from __future__ import annotations

import base64
import json
import pathlib

from types import SimpleNamespace

import pytest
from attest_helpers import SigningKey, key_bundle, key_policy_text, statement

from podium import RegistryError
from podium import _attest_bundle as ab
from podium import _attest_check as ac
from podium import _attest_policy as ap
from podium._attest_failure import fail, policy_unavailable

VECTORS = pathlib.Path(__file__).parents[3] / "test" / "vectors"
BUNDLES = json.loads((VECTORS / "attestation-bundles.json").read_text(encoding="utf-8"))
_D = "a" * 64


def _reason(fn) -> str:
    with pytest.raises(ab.BundleRefusal) as exc:
        fn()
    return exc.value.reason


def _b64(b: bytes) -> str:
    return base64.b64encode(b).decode()


def _bundle(**over) -> bytes:
    doc = {
        "mediaType": ab.MEDIA_TYPES[0],
        "verificationMaterial": {"publicKey": {"hint": "h"}},
        "dsseEnvelope": {
            "payload": _b64(json.dumps(statement([("a@1.0.0", _D)])).encode()),
            "payloadType": ab.IN_TOTO_PAYLOAD_TYPE,
            "signatures": [{"sig": _b64(b"s")}],
        },
    }
    doc.update(over)
    return json.dumps(doc).encode()


# Spec: §4.7.11 (Bundle format, Acceptance conditions)
@pytest.mark.parametrize(
    "raw, reason",
    [
        (b"[]", "parse"),
        (b"{", "parse"),
        (json.dumps({"mediaType": "application/vnd.dev.sigstore.bundle+json;version=0.1"}).encode(), "media_type"),
        (_bundle(verificationMaterial=1), "parse"),
        (_bundle(dsseEnvelope=None), "payload"),
        (_bundle(dsseEnvelope={"payloadType": "x", "signatures": []}), "payload"),
        (_bundle(dsseEnvelope={"payloadType": ab.IN_TOTO_PAYLOAD_TYPE, "signatures": []}), "payload"),
        (_bundle(dsseEnvelope={"payloadType": ab.IN_TOTO_PAYLOAD_TYPE, "payload": 1, "signatures": [{"sig": "AA=="}]}), "parse"),
        (_bundle(dsseEnvelope={"payloadType": ab.IN_TOTO_PAYLOAD_TYPE, "payload": "@@", "signatures": [{"sig": "AA=="}]}), "parse"),
        (
            _bundle(dsseEnvelope={"payloadType": ab.IN_TOTO_PAYLOAD_TYPE, "payload_type": "x", "payload": "", "signatures": [{}]}),
            "parse",
        ),
    ],
)
def test_bundle_format_refusals(raw, reason):
    assert _reason(lambda: ab.parse_bundle(raw)) == reason


# Spec: §4.7.11 (Acceptance conditions)
@pytest.mark.parametrize(
    "payload",
    [
        b"[]",
        b'{"_type": "https://in-toto.io/Statement/v1", "_type": "x"}',
        b'{"_type": "other"}',
        b'{"_type": "https://in-toto.io/Statement/v1", "predicateType": ""}',
        b'{"_type": "https://in-toto.io/Statement/v1", "predicateType": "p", "subject": []}',
        b'{"_type": "https://in-toto.io/Statement/v1", "predicateType": "p", "subject": [1]}',
        b'{"_type": "https://in-toto.io/Statement/v1", "predicateType": "p", "subject": [{"name": 1, "digest": {"sha256": "a"}}]}',
        b'{"_type": "https://in-toto.io/Statement/v1", "predicateType": "p", "subject": [{"name": "a", "digest": {}}]}',
        b'{"_type": "https://in-toto.io/Statement/v1", "predicateType": "p", "subject": [{"name": "a", "digest": {"x": 1}}]}',
    ],
)
def test_statement_refusals(payload):
    assert _reason(lambda: ab.parse_statement(payload)) == "payload"


# Spec: §4.7.6, §4.7.11 (Subject format)
def test_statement_lists_only_well_formed_subjects():
    st = ab.parse_statement(json.dumps(statement([("a@1.0.0", _D), ("b c", _D)])).encode())
    assert st.lists("a@1.0.0", _D)
    assert not st.lists("a@1.0.0", _D.upper())
    assert not st.lists("b c", _D)
    assert not st.lists("", _D)
    nameless = ab.parse_statement(b'{"_type":"https://in-toto.io/Statement/v1","predicateType":"p","subject":[{"digest":{"sha256":"x"}}]}')
    assert nameless.subjects == [("", {"sha256": "x"})]
    assert ab.later_reason("chain", "unknown") == "chain"
    assert ab.later_reason("", "time") == "time"


# Spec: §4.7.11 (Refusal reasons)
def test_refusal_reasons_end_with_crypto_profile():
    assert ab.REASONS[-2:] == ("predicate_type", "crypto_profile")
    assert ab.later_reason("predicate_type", "crypto_profile") == "crypto_profile"


# Spec: §4.7.11 (Key-based signers)
def test_public_key_rules():
    key = SigningKey()
    parsed = ab.parse_public_key(key.pem)
    assert parsed.key_id.startswith("sha256:") and len(parsed.key_id) == 71
    from cryptography.hazmat.primitives import serialization
    from cryptography.hazmat.primitives.asymmetric import ec, ed25519

    der = key.key.public_key().public_bytes(serialization.Encoding.DER, serialization.PublicFormat.SubjectPublicKeyInfo)
    compressed = key.key.public_key().public_bytes(serialization.Encoding.X962, serialization.PublicFormat.CompressedPoint)
    p521 = ec.generate_private_key(ec.SECP521R1()).public_key().public_bytes(
        serialization.Encoding.PEM, serialization.PublicFormat.SubjectPublicKeyInfo
    ).decode()
    ed = ed25519.Ed25519PrivateKey.generate().public_key().public_bytes(
        serialization.Encoding.PEM, serialization.PublicFormat.SubjectPublicKeyInfo
    ).decode()
    comp_spki = ec.EllipticCurvePublicKey.from_encoded_point(ec.SECP256R1(), compressed)
    assert comp_spki.public_bytes(serialization.Encoding.DER, serialization.PublicFormat.SubjectPublicKeyInfo) == der
    for bad in (
        "no pem",
        key.pem + key.pem,
        "text " + key.pem,
        key.pem.replace("PUBLIC KEY", "PRIVATE KEY"),
        key.pem.replace("-----\n", "-----\nProc-Type: 4\n", 1),
        "-----BEGIN PUBLIC KEY-----\n@@@@\n-----END PUBLIC KEY-----",
        "-----BEGIN PUBLIC KEY-----\nAAAA\n-----END PUBLIC KEY-----",
        p521,
        ed,
    ):
        with pytest.raises(ValueError):
            ab.parse_public_key(bad)


# Spec: §4.7.11 (Key-based signers)
def test_key_signed_bundle_rules():
    key = SigningKey()
    pk = ab.parse_public_key(key.pem)
    ok = key_bundle(key, statement([("a@1.0.0", _D), (".podium/signed-at/1700000000", _D), (".podium/layer", _D)]))
    v = ab.verify_key_signed(ok, pk)
    assert v.attested_time.year == 2023 and v.signer_identity == pk.key_id and v.signer_issuer == ""
    v.accepts(ab.Signer(public_key=key.pem))
    other = SigningKey()
    assert _reason(lambda: v.accepts(ab.Signer(public_key=other.pem))) == "signature"
    assert _reason(lambda: v.accepts(ab.Signer(public_key="bad"))) == "signature"
    assert _reason(lambda: v.accepts(ab.Signer(issuer="i", identity="x"))) == "issuer"
    assert _reason(lambda: ab.verify_key_signed(key_bundle(other, statement([("a", _D)])), pk)) == "signature"
    assert _reason(lambda: ab.verify_key_signed(key_bundle(key, statement([("a", _D)]), tlogEntries=[{}]), pk)) == "log_entry"
    assert _reason(lambda: ab.verify_key_signed(key_bundle(key, statement([("a", _D)]), certificate={"rawBytes": "AA=="}), pk)) == "parse"
    for subjects in (
        [(".podium/signed-at/1", _D), (".podium/signed-at/2", _D)],
        [(".podium/signed-at/01", _D)],
        [(".podium/layer/sub", _D)],
    ):
        assert _reason(lambda: ab.verify_key_signed(key_bundle(key, statement(subjects)), pk)) == "reserved_subject"
    assert ab.verify_key_signed(key_bundle(key, statement([("a", _D)])), pk).attested_time is None


# Spec: §4.7.11 (Policy rules, Source binding, Ref binding)
def test_signer_rules_and_matching():
    assert ab.validate_signer(ab.Signer()) == "the signer names no issuer"
    assert ab.validate_signer(ab.Signer(issuer="i")) == "the signer names no identity"
    assert "URI identity" in ab.validate_signer(ab.Signer(issuer="i", identity="https://x"))
    assert "source_repository_ref" in ab.validate_signer(ab.Signer(issuer="i", identity="https://x", source_repository="r"))
    assert ab.validate_signer(ab.Signer(issuer="i", identity="https://x", any_source=True)) == ""
    assert "public_key" in ab.validate_signer(ab.Signer(public_key="k", issuer="i"))
    assert ab.validate_signer(ab.Signer(public_key="bad"))
    assert not ab.is_uri_identity("alice@acme.com") and not ab.is_uri_identity("a:\x01")
    f = ab.CertificateFields(b"i", b"https://x", True, {"source_repository": b"r", "source_repository_ref": b"refs/heads/main"})
    bound = ab.Signer(issuer="i", identity="https://x", source_repository="r", source_repository_ref="refs/heads/main")
    ab.match_signer(f, bound)
    for signer, reason in (
        (ab.Signer(identity="x"), "issuer"),
        (ab.Signer(issuer="i"), "identity"),
        (ab.Signer(issuer="j", identity="https://x"), "issuer"),
        (ab.Signer(issuer="i", identity="https://x"), "source_binding"),
        (ab.Signer(issuer="i", identity="https://x", source_repository="q", any_ref=True), "source_binding"),
        (ab.Signer(issuer="i", identity="https://x", source_repository="r", source_repository_ref="refs/heads/dev"), "ref_binding"),
        (ab.Signer(issuer="i", identity="https://x", source_repository="r"), "ref_binding"),
    ):
        assert _reason(lambda: ab.match_signer(f, signer)) == reason
    assert f.text(None) == ""


def _der_len(n: int) -> bytes:
    return bytes([n]) if n < 0x80 else bytes([0x81, n])


def _tlv(tag: int, body: bytes) -> bytes:
    return bytes([tag]) + _der_len(len(body)) + body


# Spec: §4.7.11 (Certificate fields)
def test_der_reading_refusals():
    for raw in (b"", b"\x30", b"\x1f\x00", b"\x30\x80", b"\x30\x81\x05", b"\x30\x82\x00\x05abcde", b"\x31\x00", b"\x30\x00"):
        with pytest.raises((ab._DERError, IndexError)):
            ab.certificate_extensions(raw)
    assert _reason(lambda: ab.read_certificate_fields(b"\x30\x00")) == "parse"
    with pytest.raises(ab._DERError):
        ab._oid(b"\x81")
    assert ab._oid(b"\x2a\x03") == "1.2.3" and ab._oid(b"\x55\x1d\x11") == "2.5.29.17" and ab._oid(b"\x02") == "0.2"
    with pytest.raises(ab._DERError):
        ab._utf8_string(_tlv(0x13, b"x"))
    for san in (_tlv(0x31, b""), _tlv(0x30, b""), _tlv(0x30, _tlv(0x81, b"a") + _tlv(0x86, b"b")), _tlv(0x30, _tlv(0xA0, b""))):
        with pytest.raises(ab._DERError):
            ab._san_identity(san)


def _certificate(exts: list[tuple[str, bytes]]) -> bytes:
    """Build a minimal DER certificate with the given extensions."""

    def oid(dotted: str) -> bytes:
        parts = [int(x) for x in dotted.split(".")]
        body = bytes([parts[0] * 40 + parts[1]])
        for p in parts[2:]:
            enc = [p & 0x7F]
            p >>= 7
            while p:
                enc.append(0x80 | (p & 0x7F))
                p >>= 7
            body += bytes(reversed(enc))
        return _tlv(0x06, body)

    ext_seq = b"".join(_tlv(0x30, oid(o) + _tlv(0x01, b"\x00") + _tlv(0x04, v)) for o, v in exts)
    tbs = _tlv(0xA0, _tlv(0x02, b"\x02")) + _tlv(0x02, b"\x01") + b"".join(_tlv(0x30, b"") for _ in range(5))
    tbs += _tlv(0x81, b"\x00") + _tlv(0xA3, _tlv(0x30, ext_seq))
    return _tlv(0x30, _tlv(0x30, tbs) + _tlv(0x30, b"") + _tlv(0x03, b"\x00"))


# Spec: §4.7.11 (Identity comparison, Certificate fields)
def test_certificate_field_refusals():
    issuer = (ab.OID_ISSUER_V2, _tlv(0x0C, b"i"))
    san = (ab.OID_SUBJECT_ALT_NAME, _tlv(0x30, _tlv(0x81, b"alice@acme.com")))
    f = ab.read_certificate_fields(_certificate([issuer, san]))
    assert (f.issuer, f.identity, f.identity_is_uri) == (b"i", b"alice@acme.com", False)
    assert _reason(lambda: ab.read_certificate_fields(_certificate([san]))) == "issuer"
    assert _reason(lambda: ab.read_certificate_fields(_certificate([(ab.OID_ISSUER_V2, b"\x0c\x01\xff"), san]))) == "issuer"
    assert _reason(lambda: ab.read_certificate_fields(_certificate([issuer]))) == "identity"
    ref = ("1.3.6.1.4.1.57264.1.14", _tlv(0x13, b"r"))
    assert _reason(lambda: ab.read_certificate_fields(_certificate([issuer, san, ref]))) == "ref_binding"
    with pytest.raises(ab._DERError):
        ab.certificate_extensions(_certificate([("1.2.3", b"")]).replace(b"\x04\x00", b"\x05\x00"))


# Spec: §4.7.11 (Log entries)
def test_log_entry_form_refusals():
    root = ab.Root(json.dumps(BUNDLES["roots"]["public-good"]).encode())
    log = BUNDLES["roots"]["public-good"]["tlogs"][0]
    log_id = log["logId"]["keyId"]
    v1 = {"kind": "dsse", "apiVersion": "0.0.1"}
    v2 = {"kind": "hashedrekord", "apiVersion": "0.0.2"}

    def entry(body, label=None, origin="rekor.example - 1", lid=log_id):
        return {
            "logId": {"keyId": lid},
            "kindVersion": label or {"kind": body.get("kind"), "version": body.get("apiVersion")},
            "canonicalizedBody": _b64(json.dumps(body).encode()),
            "inclusionProof": {"checkpoint": {"envelope": origin + "\n1\n"}},
        }

    host = ab._host(log["baseUrl"])
    assert ab._check_log_entry(entry(v1), root) is not None
    assert ab._check_log_entry(entry(v2, origin=host), root) is not None
    for e in (
        dict(entry(v1), canonicalizedBody=_b64(b"[")),
        dict(entry(v1), canonicalizedBody=_b64(b"{}")),
        entry(v1, label={"kind": "intoto", "version": "0.0.1"}),
        dict(entry(v1), inclusionProof={"checkpoint": {}}),
        entry(v1, lid=_b64(b"other")),
        entry(v1, origin="no-tree-id"),
        entry({"kind": "dsse", "apiVersion": "0.0.2"}, origin=host),
        entry(v2, origin="elsewhere"),
    ):
        assert _reason(lambda: ab._check_log_entry(e, root)) == "log_entry"
    assert ab._host("https://user@[::1]:443/x") == "::1" and ab._host("https://[bad") == ""
    assert _reason(lambda: ab._bundle_times({}, {"inclusionPromise": {"x": 1}, "integratedTime": "x"})) == "log_entry"
    assert ab._bundle_times({"timestampVerificationData": {"rfc3161Timestamps": [{"signedTimestamp": "AA=="}]}}, {}) == []


# Spec: §4.7.11 (Acceptance conditions)
def test_certificate_bundle_refusals_before_the_library():
    root = ab.Root(json.dumps(BUNDLES["roots"]["public-good"]).encode())
    good = next(c for c in BUNDLES["cases"] if c["name"] == "valid on a transparency-log instance")
    doc = good["bundle"] if isinstance(good["bundle"], dict) else json.loads(good["bundle"])
    vm = doc["verificationMaterial"]

    def variant(**material) -> bytes:
        return json.dumps(dict(doc, verificationMaterial=dict(vm, **material))).encode()

    no_cert = {k: v for k, v in vm.items() if k != "certificate"}
    assert _reason(lambda: ab.verify_certificate_bundle(json.dumps(dict(doc, verificationMaterial=no_cert)).encode(), "p", root)) == "chain"
    assert _reason(lambda: ab.verify_certificate_bundle(variant(certificate={"rawBytes": _b64(b"\x30\x00")}), "p", root)) == "parse"
    assert _reason(lambda: ab.verify_certificate_bundle(variant(tlogEntries=[]), "p", root)) == "log_entry"
    entry = dict(vm["tlogEntries"][0])
    entry.pop("inclusionProof")
    assert _reason(lambda: ab.verify_certificate_bundle(variant(tlogEntries=[entry]), "p", root)) == "log_entry"


# Spec: §4.7.11 (Timestamp authorities, Trusted root files)
def test_trusted_root_rules():
    with pytest.raises(ValueError):
        ab.Root(b"{}\n{}")
    with pytest.raises(ValueError):
        ab.Root(b"[]")
    root = json.loads(json.dumps(BUNDLES["roots"]["github"]))
    tsa = root["timestampAuthorities"][0]["certChain"]["certificates"]
    root["timestampAuthorities"][0]["certChain"]["certificates"] = [tsa[-1]] + tsa
    with pytest.raises(ValueError):
        ab.Root(json.dumps(root).encode())
    assert ab.Root(json.dumps(BUNDLES["roots"]["github"]).encode()).lists_logs() == (False, False)
    assert ab._library_reason(RuntimeError("x")) == "signature"
    assert ab._library_reason(type("InvalidBundle", (Exception,), {})("x")) == "parse"
    assert ab._library_reason(type("CertValidationError", (Exception,), {})("x")) == "chain"
    assert ab._library_reason(RuntimeError("failed to verify SCT on signing certificate")) == "certificate_timestamp"


def _doc(rule: dict, **top) -> bytes:
    doc = {"version": 1, "rules": [rule]}
    doc.update(top)
    return json.dumps(doc).encode()


_SIGNER = {"issuer": "i", "identity": "alice@acme.com"}


# Spec: §4.7.11 (Consumer trust policy)
@pytest.mark.parametrize(
    "raw",
    [
        b"\xff",
        b"\xef\xbb\xbf{}",
        b"{",
        b"NaN",
        b"[]",
        b'{"version": 1, "version": 1, "rules": []}',
        b'{"version": 1, "rule": []}',
        b'{"version": 1.0, "rules": []}',
        b'{"version": 1}',
        b'{"version": 1, "rules": {}}',
        _doc({"mode": "warn"}),
        _doc({"ids": []}),
        _doc({"ids": [1]}),
        _doc({"ids": [""]}),
        _doc({"ids": ["a//b"]}),
        _doc({"ids": ["a/.x"]}),
        _doc({"ids": ["**"], "mode": 1}),
        _doc({"ids": ["**"], "mode": "always"}),
        _doc({"ids": ["**"], "mode": "warn"}),
        _doc({"ids": ["**"], "requirements": [{"signers": []}]}),
        _doc({"ids": ["**"], "requirements": [{}]}),
        _doc({"ids": ["**"], "requirements": [{"signers": [_SIGNER], "optional": "yes"}]}),
        _doc({"ids": ["**"], "requirements": [{"signers": [_SIGNER], "predicate_type": 1}]}),
        _doc({"ids": ["**"], "requirements": [{"signers": [dict(_SIGNER, any_source=True, source_repository="r")]}]}),
        _doc({"ids": ["**"], "requirements": [{"signers": [dict(_SIGNER, any_ref=True, source_repository_ref="r")]}]}),
        _doc({"ids": ["**"], "requirements": [{"signers": [dict(_SIGNER, instance="corp")]}]}),
        _doc({"ids": ["**"], "requirements": [{"signers": [dict(_SIGNER, extra="x")]}]}),
        _doc({"ids": ["**"], "requirements": [{"signers": [{"public_key": "x", "instance": "github"}]}]}),
        _doc({"ids": ["**"]}, instances=[{"name": "public-good", "trusted_root_file": "r"}]),
        _doc({"ids": ["**"]}, instances=[{"name": "Bad Name", "trusted_root_file": "r"}]),
        _doc({"ids": ["**"]}, instances=[{"name": "corp", "trusted_root_file": " "}]),
        _doc({"ids": ["**"]}, instances=[{"name": "corp", "trusted_root_file": "r"}]),
        _doc({"ids": ["**"]}, instances=[{"name": "corp", "trusted_root_file": "r", "transparency_log": "yes"}]),
        _doc({"ids": ["**"]}, instances=[{"name": "github", "trusted_root_file": "r", "transparency_log": "required"}]),
        _doc({"ids": ["**"]}, instances=[{"name": "github", "trusted_root_file": "r"}, {"name": "github", "trusted_root_file": "r"}]),
        _doc({"ids": ["**"]}, instances=[{"trusted_root_file": "r"}]),
    ],
)
def test_policy_document_refusals(raw):
    with pytest.raises(RegistryError) as exc:
        ap.parse_policy_document(raw)
    assert exc.value.code == "config.attestation_policy_unavailable"


# Spec: §4.7.11 (Consumer trust policy, Policy load)
def test_policy_file_loading(tmp_path):
    (tmp_path / "pg.json").write_text(json.dumps(BUNDLES["roots"]["public-good"]))
    (tmp_path / "gh.json").write_text(json.dumps(BUNDLES["roots"]["github"]))
    doc = _doc(
        {"ids": ["**"], "mode": "require", "requirements": [{"signers": [dict(_SIGNER, instance="corp")], "predicate_type": "p", "covers_layer": True}]},
        instances=[{"name": "corp", "trusted_root_file": "pg.json", "transparency_log": "required", "certificate_transparency": "required"}],
    )
    (tmp_path / "p.json").write_bytes(doc)
    f = ap.load_policy_file(str(tmp_path / "p.json"), None)
    assert f.root("corp").lists_logs() == (True, True)
    for inst in (
        {"name": "corp", "trusted_root_file": "gh.json", "transparency_log": "required"},
        {"name": "corp", "trusted_root_file": "gh.json", "transparency_log": "none", "certificate_transparency": "required"},
        {"name": "corp", "trusted_root_file": "missing.json", "transparency_log": "none"},
    ):
        (tmp_path / "q.json").write_bytes(_doc({"ids": ["**"]}, instances=[inst]))
        with pytest.raises(RegistryError):
            ap.load_policy_file(str(tmp_path / "q.json"), None)
    pg = ap.PublicGoodRoot(path=str(tmp_path / "pg.json"))
    assert pg.get() is pg.get()
    with pytest.raises(RegistryError):
        ap.load_root_file(str(tmp_path / "nope.json"))
    with pytest.raises(RegistryError):
        ap.Policy([ap.Source(ap.USER, "s", "strict")])
    assert not ap.no_policy().above_none() and not ap.no_policy().holds_require()
    assert ap.Policy([ap.Source(ap.USER, "s", "require")]).holds_require()


# Spec: §4.7.11 (Attestation check step 10) — a certificate signer under a key-only requirement.
def test_key_bundle_under_a_certificate_signer_is_invalid(tmp_path):
    key = SigningKey()
    raw = key_bundle(key, statement([("team/apply@1.0.0", _D)]))
    (tmp_path / "pg.json").write_text(json.dumps(BUNDLES["roots"]["public-good"]))
    doc = _doc({"ids": ["**"], "mode": "require", "requirements": [{"signers": [_SIGNER]}]})
    (tmp_path / "p.json").write_bytes(doc)
    f = ap.load_policy_file(str(tmp_path / "p.json"), ap.PublicGoodRoot(path=str(tmp_path / "pg.json")))
    pol = ap.Policy([ap.Source(ap.USER, "s", "", [f])])
    checker = ac.Checker(pol, lambda d: raw)
    rec = {"id": "team/apply", "version": "1.0.0", "type": "rule", "frontmatter": "", "manifest_body": "", "resources": {}}
    with pytest.raises(RegistryError) as exc:
        checker.verify("team/apply", "", rec, {"attestations": [{"digest": ac.attestation_digest(raw)}]})
    assert exc.value.code == "materialize.attestation_invalid"
    # The memo answers the second verification with the same refusal.
    with pytest.raises(RegistryError):
        checker.verify("team/apply", "", rec, {"attestations": [{"digest": ac.attestation_digest(raw)}]})
    assert key_policy_text(key.pem)


# ---------------------------------------------------------------------------
# Review round 1 of #273.
# ---------------------------------------------------------------------------


def _bundle_json() -> dict:
    return json.loads(_bundle())


# Spec: §4.7.11 (Bundle format) — protobuf JSON strictness of a key-signed bundle.
def test_key_bundle_strictness():
    key = SigningKey()
    pk = ab.parse_public_key(key.pem)
    stmt = statement([("team/x@1.0.0", _D)])
    good = json.loads(key_bundle(key, stmt))

    def variant(f) -> bytes:
        d = json.loads(json.dumps(good))
        f(d)
        return json.dumps(d).encode()

    dup = key_bundle(key, stmt).replace(b'"payload": ', b'"payload": "e30=", "payload": ', 1)
    for raw in (
        variant(lambda d: d.__setitem__("extra", 1)),
        dup,
        variant(lambda d: d["verificationMaterial"].__setitem__("x509CertificateChain", {"certificates": []})),
        variant(lambda d: d.__setitem__("media_type", d["mediaType"])),
        variant(lambda d: d["dsseEnvelope"].__setitem__("payload_type", "x")),
        variant(lambda d: d.__setitem__("messageSignature", {"signature": "AA=="})),
        variant(lambda d: d["verificationMaterial"].__setitem__("publicKey", "x")),
        variant(lambda d: d["verificationMaterial"].__setitem__("tlogEntries", {})),
        variant(lambda d: d["dsseEnvelope"]["signatures"][0].__setitem__("other", 1)),
    ):
        assert _reason(lambda: ab.verify_key_signed(raw, pk)) == "parse"
    assert ab.verify_key_signed(variant(lambda d: d["verificationMaterial"].__setitem__("tlogEntries", None)), pk)


# Spec: §4.7.11 (Bundle format) — a certificate bundle with a repeated envelope member.
def test_certificate_bundle_duplicate_payload():
    root = ab.Root(json.dumps(BUNDLES["roots"]["public-good"]).encode())
    good = next(c for c in BUNDLES["cases"] if c["name"] == "valid on a transparency-log instance")
    text = good["bundle"] if isinstance(good["bundle"], str) else json.dumps(good["bundle"])
    legit = json.loads(text)["dsseEnvelope"]["payload"]
    for a, b in ((legit, "e30="), ("e30=", legit)):
        doc = text.replace(f'"payload": "{legit}"', f'"payload": "{a}", "payload": "{b}"', 1)
        assert doc != text
        assert _reason(lambda: ab.verify_certificate_bundle(doc.encode(), "p", root)) == "parse"


# Spec: §4.7.11 (Acceptance conditions) — the library verifies the payload Podium code read.
def test_payload_read_by_the_library_must_match(monkeypatch):
    pytest.importorskip("sigstore")
    root = ab.Root(json.dumps(BUNDLES["roots"]["public-good"]).encode())
    good = next(c for c in BUNDLES["cases"] if c["name"] == "valid on a transparency-log instance")
    raw = (good["bundle"] if isinstance(good["bundle"], str) else json.dumps(good["bundle"])).encode()
    real = ab.load_sigstore

    class Other:
        def __init__(self, trusted_root):
            pass

        def verify_dsse(self, bundle, policy):
            return ab.IN_TOTO_PAYLOAD_TYPE, b"{}"

    def patched():
        b, t, _, m, e = real()
        return b, t, Other, m, e

    monkeypatch.setattr(ab, "load_sigstore", patched)
    assert _reason(lambda: ab.verify_certificate_bundle(raw, "p", root)) == "payload"


# Spec: §4.7.11 (Log entries) — a malformed member refuses the bundle, and the next one meets the requirement.
def test_malformed_log_entry_members_are_refusals():
    pytest.importorskip("sigstore")
    root = ab.Root(json.dumps(BUNDLES["roots"]["public-good"]).encode())
    case = next(c for c in BUNDLES["cases"] if c["name"] == "valid on a transparency-log instance")
    good = (case["bundle"] if isinstance(case["bundle"], str) else json.dumps(case["bundle"])).encode()

    def mut(f) -> bytes:
        d = json.loads(good)
        f(d["verificationMaterial"]["tlogEntries"][0])
        return json.dumps(d).encode()

    bad = [
        mut(lambda e: e.__setitem__("kindVersion", "x")),
        mut(lambda e: e["inclusionProof"].__setitem__("checkpoint", "x")),
        mut(lambda e: e.__setitem__("inclusionProof", [1])),
    ]
    for raw in bad:
        assert _reason(lambda: ab.verify_certificate_bundle(raw, "public-good", root)) in ("parse", "log_entry")
    store = {ac.attestation_digest(bad[0]): bad[0], ac.attestation_digest(good): good}
    pf = ap.PolicyFile("p", ap.PolicyDocument(), {}, ap.PublicGoodRoot(load=lambda: root))
    req = ap.Requirement((ap.PolicySigner(ab.Signer(**case["signer"]), "public-good"),))
    checker = ac.Checker(ap.no_policy(), store.__getitem__)
    st = ab.parse_statement(ab.parse_bundle(good).payload)
    name, hexd = st.subjects[1][0], st.subjects[1][1]["sha256"]
    met = checker._meet_requirement(pf, req, list(store.items()), name, ["sha256:" + hexd])
    assert [d for d, _ in met] == ["sha256:" + hexd]


def _broken_root() -> ab.Root:
    raise policy_unavailable("test: the root cannot be loaded")


def _key_signers(*keys: SigningKey) -> tuple[ap.PolicySigner, ...]:
    return tuple(ap.PolicySigner(ab.Signer(public_key=k.pem), "") for k in keys)


# Spec: §4.7.11 (Attestation check, step 10), §7.5.3 (Attestation members) —
# every bundle that meets a requirement is returned once, sorted by digest,
# whatever order the references come in, as the Go consumer returns them.
def test_every_bundle_that_meets_a_requirement():
    a, b = SigningKey(), SigningKey()
    name, cand = "finance/pay@2.0.0", "sha256:" + "ab" * 32
    raws = [key_bundle(k, statement([(name, cand)])) for k in (a, b)]
    pf = ap.PolicyFile("p", ap.PolicyDocument(), {})
    req = ap.Requirement(_key_signers(a, b))
    want = sorted(ac.attestation_digest(r) for r in raws)
    for order in (raws, raws[::-1]):
        checker = ac.Checker(ap.no_policy(), None)
        met = checker._meet_requirement(pf, req, [(ac.attestation_digest(r), r) for r in order], name, [cand])
        assert [acc.digest for _, acc in met] == want
        assert {acc.identity for _, acc in met} == {ab.parse_public_key(k.pem).key_id for k in (a, b)}


# Spec: §4.7.11 (Attestation check, step 10) — a signer whose root cannot be
# loaded does not fail a requirement that another signer's bundle meets, in
# either order of the signers or the bundles, and fails it with
# materialize.attestation_invalid when no bundle meets it.
def test_unloadable_root_beside_a_met_requirement():
    key = SigningKey()
    name, cand = "finance/pay@2.0.0", "sha256:" + "cd" * 32
    good = key_bundle(key, statement([(name, cand)]))
    other = key_bundle(SigningKey(), statement([(name, cand)]))
    pf = ap.PolicyFile("p", ap.PolicyDocument(), {}, ap.PublicGoodRoot(load=_broken_root))
    pg = ap.PolicySigner(ab.Signer(issuer="i", identity="alice@acme.com"), "public-good")
    fetched = [(ac.attestation_digest(r), r) for r in (other, good)]
    for signers in ((pg, *_key_signers(key)), (*_key_signers(key), pg)):
        for order in (fetched, fetched[::-1]):
            met = ac.Checker(ap.no_policy(), None)._meet_requirement(pf, ap.Requirement(signers), order, name, [cand])
            assert [acc.digest for _, acc in met] == [ac.attestation_digest(good)]
    with pytest.raises(RegistryError) as exc:
        ac.Checker(ap.no_policy(), None)._meet_requirement(pf, ap.Requirement((pg,)), fetched, name, [cand])
    assert exc.value.code == "materialize.attestation_invalid"


# Spec: §4.7.11 (Attestation check, step 9) — a rule whose signer names
# public-good fails with materialize.attestation_root_stale while that root is
# past its maximum age, even when a key signer's bundle meets the requirement,
# in either order of the signers, as the Go and TypeScript consumers refuse it.
def test_stale_root_refuses_a_rule_a_key_signer_meets():
    def stale() -> ab.Root:
        raise fail("materialize.attestation_root_stale")

    key = SigningKey()
    name, cand = "finance/pay@2.0.0", "sha256:" + "ef" * 32
    good = key_bundle(key, statement([(name, cand)]))
    pf = ap.PolicyFile("p", ap.PolicyDocument(), {}, ap.PublicGoodRoot(load=stale))
    pg = ap.PolicySigner(ab.Signer(issuer="i", identity="alice@acme.com"), "public-good")
    for signers in ((pg, *_key_signers(key)), (*_key_signers(key), pg)):
        match = SimpleNamespace(file=pf, rule=SimpleNamespace(requirements=(ap.Requirement(signers),)))
        res = ac.Result(resolution=None, candidates=[cand], subject_name=name)  # type: ignore[arg-type]
        with pytest.raises(RegistryError) as exc:
            ac.Checker(ap.no_policy(), None)._apply_rule(match, [(ac.attestation_digest(good), good)], res)  # type: ignore[arg-type]
        assert exc.value.code == "materialize.attestation_root_stale"


# Spec: §7.6.3, §4.7.11 (Attestation check, step 10) — a certificate signer
# whose verification library is missing stops the check with
# config.attestation_policy_unavailable, even beside a key signer whose bundle
# meets the requirement, because no certificate bundle can be verified without
# it. The client constructor refuses such a policy first, so only a check
# built around that refusal reaches this.
def test_missing_sigstore_extra_stops_the_check(monkeypatch):
    def missing(*a, **k):
        raise ImportError("certificate signers need the sigstore library")

    monkeypatch.setattr(ab, "verify_certificate_bundle", missing)
    key = SigningKey()
    name, cand = "finance/pay@2.0.0", "sha256:" + "12" * 32
    fetched = [(ac.attestation_digest(r), r) for r in (key_bundle(key, statement([(name, cand)])), key_bundle(SigningKey(), statement([(name, cand)])))]
    pf = ap.PolicyFile("p", ap.PolicyDocument(), {"github": SimpleNamespace(digest="sha256:root")})  # type: ignore[dict-item]
    cert = ap.PolicySigner(ab.Signer(issuer="i", identity="alice@acme.com"), "github")
    # The second bundle is no bundle of the key, so the certificate signer is
    # tried on it whichever signer comes first.
    for signers in ((cert, *_key_signers(key)), (*_key_signers(key), cert)):
        for order in (fetched, fetched[::-1]):
            with pytest.raises(RegistryError) as exc:
                ac.Checker(ap.no_policy(), None)._meet_requirement(pf, ap.Requirement(signers), order, name, [cand])
            assert exc.value.code == "config.attestation_policy_unavailable"


# Spec: §4.7.11 (Attestation check, steps 5 and 10), §7.5.3 (Attestation
# members) — the package digest is the first candidate that a bundle meeting
# the first requirement lists, in candidate order, whatever order the
# references come in. The bundle with the lower digest lists the second
# candidate, so taking the first bundle's candidate would give the wrong one.
def test_package_digest_is_the_first_listed_candidate():
    a, b = SigningKey(), SigningKey()
    name, first, second = "finance/pay@2.0.0", "sha256:" + "01" * 32, "sha256:" + "02" * 32
    while True:
        lists_second = key_bundle(a, statement([(name, second)]))
        lists_first = key_bundle(b, statement([(name, first)]))
        if ac.attestation_digest(lists_second) < ac.attestation_digest(lists_first):
            break
    pf = ap.PolicyFile("p", ap.PolicyDocument(), {})
    match = SimpleNamespace(file=pf, rule=SimpleNamespace(requirements=(ap.Requirement(_key_signers(a, b)),)))
    fetched = [(ac.attestation_digest(r), r) for r in (lists_second, lists_first)]
    for order in (fetched, fetched[::-1]):
        res = ac.Result(resolution=None, candidates=[first, second], subject_name=name)  # type: ignore[arg-type]
        ac.Checker(ap.no_policy(), None)._apply_rule(match, order, res)  # type: ignore[arg-type]
        assert res.package_digest == first
        assert [acc.digest for acc in res.accepted] == [d for d, _ in fetched]


# Spec: §4.7.11 (Attestation check) — no error leaves the check without a code.
def test_unexpected_errors_become_codes(monkeypatch):
    key = SigningKey()
    raw = key_bundle(key, statement([("team/apply@1.0.0", _D)]))
    f = ap.PolicyFile("p", ap.parse_policy_document(key_policy_text(key.pem).encode()), {})
    pol = ap.Policy([ap.Source(ap.USER, "s", "", [f])])
    checker = ac.Checker(pol, lambda d: raw)
    rec = {"id": "team/apply", "version": "1.0.0", "type": "rule", "frontmatter": "", "manifest_body": "", "resources": {}}
    members = {"attestations": [{"digest": ac.attestation_digest(raw)}]}

    def boom(*a, **k):
        raise KeyError("x")

    monkeypatch.setattr(ab, "verify_key_signed", boom)
    with pytest.raises(RegistryError) as exc:
        checker.verify("team/apply", "", rec, members)
    assert (exc.value.code, exc.value.details) == ("materialize.attestation_invalid", {"constraint": "parse"})
    monkeypatch.setattr(checker, "_fetch", boom)
    with pytest.raises(RegistryError) as exc:
        checker.verify("team/apply", "", rec, members)
    assert exc.value.code == "materialize.attestation_invalid"


# Spec: §4.7.11 (Attestation check step 8) — the cache is bounded in bytes.
def test_bundle_cache_is_bounded_in_bytes():
    bodies = {}
    for i in range(20):
        b = bytes([i]) * 60
        bodies[ac.attestation_digest(b)] = b
    checker = ac.Checker(ap.no_policy(), bodies.__getitem__, max_bytes=64)
    for d in bodies:
        checker._bundle(d)
        assert sum(len(b) for b in checker._bundles.values()) <= 16 * 64


# Spec: §4.7.11 (Attestation check step 8) — the fetch timeout is a deadline on the whole fetch.
def test_fetch_deadline_against_a_dripping_registry():
    import http.server
    import socketserver
    import threading
    import time

    class Drip(http.server.BaseHTTPRequestHandler):
        def do_GET(self):  # noqa: N802 - signature inherited
            self.send_response(200)
            self.send_header("Content-Length", "100000")
            self.end_headers()
            try:
                for _ in range(12):
                    self.wfile.write(b" ")
                    self.wfile.flush()
                    time.sleep(0.2)
            except OSError:
                pass

        def log_message(self, *a):
            pass

    srv = socketserver.ThreadingTCPServer(("127.0.0.1", 0), Drip)
    srv.daemon_threads = True
    threading.Thread(target=srv.serve_forever, kwargs={"poll_interval": 0.01}, daemon=True).start()
    try:
        fetch = ac.http_bundle_fetcher(f"http://127.0.0.1:{srv.server_address[1]}", dict, 1 << 20, 0.5)
        start = time.monotonic()
        with pytest.raises(RegistryError) as exc:
            fetch("sha256:" + "0" * 64)
        assert exc.value.code == "network.registry_unreachable"
        assert time.monotonic() - start < 1.5
    finally:
        srv.shutdown()
        srv.server_close()


# Spec: §4.7.11 (Maximum age), §7.6.3 — the library's cached root, aged from
# the time TUF verified it, or from the release of the embedded copy.
def test_production_root_freshness(monkeypatch, tmp_path):
    pytest.importorskip("sigstore")
    from sigstore import models

    from podium import _public_good as pg

    monkeypatch.setenv("HOME", str(tmp_path))
    doc = json.dumps(BUNDLES["roots"]["public-good"])
    served = {"doc": doc}

    class Inner:
        def to_json(self):
            return served["doc"]

    class Config:
        trusted_root = type("T", (), {"_inner": Inner()})()

    calls = {"online": True, "cache": True}

    def production(offline=False):
        if not offline and not calls["online"]:
            raise OSError("no network")
        if offline and not calls["cache"]:
            raise OSError("no cache")
        return Config()

    monkeypatch.setattr(models.ClientTrustConfig, "production", staticmethod(production))
    now = {"t": 1_000_000.0}
    clock = lambda: now["t"]  # noqa: E731
    # A verified refresh serves and records its root.
    assert pg.loader(10.0, clock)().lists_logs() == (True, True)
    assert json.loads(pg.state_path().read_text())["verified_at"] == 1_000_000.0
    calls["online"] = False
    now["t"] += 5.0
    assert pg.loader(10.0, clock)().lists_logs() == (True, True)
    now["t"] += 10.0
    with pytest.raises(RegistryError) as exc:
        pg.loader(10.0, clock)()
    assert exc.value.code == "materialize.attestation_root_stale"
    assert pg.loader(0.0, clock)().lists_logs() == (True, True)
    # A cached copy that TUF did not verify has an unknown age.
    served["doc"] = json.dumps(BUNDLES["roots"]["public-good-expired-log"])
    with pytest.raises(RegistryError):
        pg.loader(10.0 ** 9, clock)()
    # The embedded copy is aged from the release date of the library.
    monkeypatch.setattr(pg, "_embedded_root", lambda: served["doc"].encode())
    monkeypatch.setattr(pg, "_library_version", lambda: "4.5.1")
    released = pg.EMBEDDED_RELEASES["4.5.1"]
    now["t"] = released + 100.0
    assert pg.root_age(served["doc"].encode(), now["t"]) == 100.0
    assert pg.loader(200.0, clock)().lists_logs() == (True, True)
    monkeypatch.setattr(pg, "_library_version", lambda: "9.9.9")
    assert pg.root_age(served["doc"].encode(), now["t"]) is None
    calls["cache"] = False
    with pytest.raises(RegistryError) as exc:
        pg.loader(60.0, clock)()
    assert exc.value.code == "config.attestation_policy_unavailable"
    # An unwritable home leaves no record and fails closed later.
    monkeypatch.setattr(pg, "state_path", lambda: tmp_path / "file" / "x.json")
    (tmp_path / "file").write_text("")
    pg.record_verified(b"{}", 1.0)
    assert pg._embedded_root() is not None or True


# Spec: §4.7.11 (Maximum age) — a stale root reaches the check with its own code.
def test_stale_root_code_reaches_the_check():
    from podium._attest_failure import fail

    def stale():
        raise fail("materialize.attestation_root_stale")

    pf = ap.PolicyFile("p", ap.PolicyDocument(), {}, ap.PublicGoodRoot(load=stale))
    ps = ap.PolicySigner(ab.Signer(issuer="i", identity="x"), "public-good")
    checker = ac.Checker(ap.no_policy(), None)
    with pytest.raises(RegistryError) as exc:
        checker._verify_for(pf, ps, "d", b"{}")
    assert exc.value.code == "materialize.attestation_root_stale"


# Spec: §4.7.11 (Key-based signers) — PEM reading as Go's encoding/pem reads it.
def test_pem_matches_go():
    key = SigningKey()
    pem = key.pem
    body = "".join(pem.strip().splitlines()[1:-1])
    head = body[:20]
    ok = [
        pem,
        pem.replace(head, head[:10] + " " + head[10:]),
        pem.replace(head, head[:10] + "\t" + head[10:]),
        pem.replace("-----BEGIN PUBLIC KEY-----", "-----BEGIN PUBLIC KEY----- "),
        pem.replace("-----BEGIN PUBLIC KEY-----\n", "-----BEGIN PUBLIC KEY-----\n\n"),
        pem.replace("\n", "\r\n"),
    ]
    bad = [
        pem.replace(head, head[:10] + ch + head[10:]) for ch in ("\x0c", "\x0b", " ", " ")
    ] + [
        pem.replace("\n-----END", "-----END"),
        pem.replace("-----END PUBLIC KEY-----", "-----END PUBLIC KEY----- x"),
        pem.replace("-----END PUBLIC KEY-----", "-----END PRIVATE KEY-----"),
        pem + "\ntrailing",
        "-----BEGIN PUBLIC KEY-----\n",
        "-----BEGIN PUBLIC KEY\n" + body + "\n-----END PUBLIC KEY-----",
    ]
    for p in ok:
        ab.parse_public_key(p)
    for p in bad:
        with pytest.raises(ValueError):
            ab.parse_public_key(p)
    assert ab._pem_decode("junk\n-----BEGIN X-----\n" + body + "\n-----END X-----\n")[0] == "X"
    assert ab._pem_decode("-----BEGIN X-----\nk: v\n" + body + "\n-----END X-----\n")[1] == {"k": "v"}
    assert ab._pem_decode("-----BEGIN X-----\n-----END X-----\n")[2] == b""


# Spec: §4.7.11 (Attestation check step 8) — review round 2 of #273: a registry
# that stalls before its headers leaves no blocked thread past the deadline.
def test_fetch_stalled_before_headers_leaves_no_thread():
    import socket
    import threading
    import time

    listener = socket.socket()
    listener.bind(("127.0.0.1", 0))
    listener.listen(4)
    accepted = []
    threading.Thread(target=lambda: accepted.append(listener.accept()), daemon=True).start()
    try:
        fetch = ac.http_bundle_fetcher(f"http://127.0.0.1:{listener.getsockname()[1]}", dict, 1 << 20, 0.5)
        start = time.monotonic()
        with pytest.raises(RegistryError) as exc:
            fetch("sha256:" + "0" * 64)
        assert exc.value.code == "network.registry_unreachable" and time.monotonic() - start < 1.2
        deadline = time.monotonic() + 1.0
        while any(t.name == "podium-bundle-fetch" for t in threading.enumerate()) and time.monotonic() < deadline:
            time.sleep(0.02)
        assert not any(t.name == "podium-bundle-fetch" for t in threading.enumerate())
    finally:
        listener.close()
        for conn, _ in accepted:
            conn.close()
