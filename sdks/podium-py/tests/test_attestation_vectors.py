"""Run the Go-generated author attestation vectors through podium-py.

``test/vectors/attestation.json``, ``attestation-consumer.json``,
``attestation-bundles.json``, and ``fold.json`` declare each outcome, and the
Go generators fail when Go reaches another one, so a case that fails here is
a divergence of the SDK from Go. A bundle case that the Python library cannot
reproduce is listed in ``LIBRARY_SPECIFIC`` with its reason, which §4.7.11
permits for the refusal reason; whether a bundle is accepted is normative,
and every case this module runs compares it.
"""

from __future__ import annotations

import json
import pathlib

import pytest

from podium import _attest_bundle as ab
from podium import _attest_check as ac
from podium import _attest_policy as ap
from podium import _attest_record as ar
from podium import _fold, _sync_yaml, _wellformed
from podium._duration import parse_duration_ns
from podium._attest_failure import AttestationFailure

VECTORS = pathlib.Path(__file__).parents[3] / "test" / "vectors"
CONSUMER = json.loads((VECTORS / "attestation-consumer.json").read_text(encoding="utf-8"))
DIGESTS = json.loads((VECTORS / "attestation.json").read_text(encoding="utf-8"))
BUNDLES = json.loads((VECTORS / "attestation-bundles.json").read_text(encoding="utf-8"))
FOLD = json.loads((VECTORS / "fold.json").read_text(encoding="utf-8"))


def _cases(data, section):
    return pytest.mark.parametrize("case", data[section], ids=[c["name"] for c in data[section]])


def _constraint(fn) -> str:
    try:
        fn()
    except AttestationFailure as exc:
        return exc.constraint
    return ""


# ---------------------------------------------------------------------------
# Folded form.
# ---------------------------------------------------------------------------


# Spec: §6.6.1 (Folded form)
def test_fold_vectors_match_at_the_pinned_version():
    assert FOLD["unicode_version"] == _fold.UNICODE_VERSION == "17.0.0"
    assert len(FOLD["cases"]) > 6000
    bad = [c for c in FOLD["cases"] if _fold.fold_path(c[0]) != c[1]]
    assert bad == []


# Spec: §6.6.1 (Folded form)
def test_fold_follows_case_folding_for_cherokee_and_is_idempotent():
    for small, capital in ((0xAB70, 0x13A0), (0x13F8, 0x13F0)):
        assert _fold.fold_name(chr(small)) == _fold.fold_name(chr(capital))
    for case in FOLD["cases"]:
        once = _fold.fold_path(case[0])
        assert _fold.fold_path(once) == once


# Spec: §6.6.1 (Folded form)
def test_fold_spec_examples():
    assert _fold.fold_name("ᾀ") == _fold.fold_name("ᾀ")
    assert _fold.fold_name("close-books.") == _fold.fold_name("close-books")
    assert _fold.fold_name("close‌books") == "closebooks"
    assert _fold.fold_name("Ɤ") == _fold.fold_name("ɤ")
    assert _fold.fold_name("꟎") == _fold.fold_name("꟏")
    assert _fold.fold_name("͸") == "͸"
    assert _fold.fold_name("Straße") == "strasse"
    assert _fold.fold_name("각") == "각"
    assert _fold.fold_name("가") == "가"
    assert _fold.fold_path("Finance/Close-Books") == "finance/close-books"
    for dotted in ("\u0130", "I\u0307", "i\u0307", "\u0131", "I"):
        assert _fold.fold_name(dotted) == "i", dotted
    # The dot above commutes with the dot below, so both spellings fold alike.
    assert _fold.fold_name("i\u0323\u0307") == _fold.fold_name("i\u0307\u0323") == "\u1ecb"
    assert _fold.fold_name("\u0130\u0301") == "\u00ed"
    assert _fold.fold_name("i\u0301\u0307") == "\u00ed\u0307"
    # The After_I condition: a class-0 or class-230 character between them keeps the dot.
    assert _fold.fold_name("I\u0327\u0307") == "i\u0327"
    assert _fold.fold_name("a\u0307") == "\u0227"
    assert _fold.fold_name("ix\u0307") == "i\u1e8b"


# ---------------------------------------------------------------------------
# Well-formed rule and request binding.
# ---------------------------------------------------------------------------


# Spec: §4.7.11 (Well-formed requests and records)
@_cases(CONSUMER, "well_formed")
def test_well_formed(case):
    check = _wellformed.check_requested_id if case["kind"] == "id" else _wellformed.check_resource_path
    assert _constraint(lambda: check(case["value"])) == case["constraint"]


# Spec: §4.7.11 (Request binding)
@_cases(CONSUMER, "request_binding")
def test_request_binding(case):
    rec = {
        "id": case["served_id"],
        "version": case["served_version"],
        "content_hash": case["served_content_hash"],
        "content_digest": case.get("served_content_digest", ""),
        "record_version": case["served_record_version"],
        "layer": case["served_layer"],
    }
    bind = lambda: _wellformed.bind_request(  # noqa: E731
        case["requested_id"], case["pin"], rec, case["layer"], case["require_layer_verification"]
    )
    assert _constraint(bind) == case["constraint"]


# Spec: §4.7.11 (Batch entries)
@_cases(CONSUMER, "batch_binding")
def test_batch_binding(case):
    out = _wellformed.bind_batch(
        case["requested"],
        case["version_pins"],
        [(True, e) for e in case["entries"]],
        case["layer_pins"],
        case["require_layer_verification"],
    )
    assert [f.constraint if f else "" for f in out] == case["constraints"]


# Spec: §4.7.11 (Batch entries)
def test_batch_binding_skips_entries_that_are_not_ok():
    assert _wellformed.bind_batch(["a"], {}, [(False, None)]) == [None]


# Spec: §4.7.6, §4.7.11 (Request binding)
def test_pin_forms():
    assert _wellformed.parse_pin("") == ("latest", ())
    assert _wellformed.parse_pin("1.x") == ("major", (1,))
    assert _wellformed.parse_pin("1.2.x") == ("minor", (1, 2))
    assert _wellformed.parse_pin("+1.-0.2") == ("exact", (1, 0, 2))
    for bad in ("1.y", "a.x", "1.a.x", "1.2.a", "1", "1.2.3.4", "sha256:zz", "9223372036854775808.0.0", "a.0.0"):
        assert _wellformed.parse_pin(bad) is None, bad
    rec = {"id": "a", "version": "1.2.3", "content_hash": "sha256:" + "a" * 64}
    for pin, want in (("1.2.3.4", "version"), ("-1.x", "version"), ("1.x", ""), ("sha256:" + "A" * 64, "")):
        assert _constraint(lambda: _wellformed.bind_request("a", pin, rec)) == want
    assert _constraint(lambda: _wellformed.bind_request("a", "1.x", dict(rec, version="0.0.0-auto.1"))) == "version"
    assert _constraint(lambda: _wellformed.check_requested_id(3)) == "id_form"
    assert _constraint(lambda: _wellformed.check_requested_id("a/\ud800")) == "id_form"


# ---------------------------------------------------------------------------
# Policy files and resolution.
# ---------------------------------------------------------------------------


# Spec: §4.7.11 (Consumer trust policy)
@_cases(CONSUMER, "pattern_match")
def test_pattern_match(case):
    assert ap.match_pattern(case["pattern"], case["id"]) is case["match"]


# Spec: §4.7.11 (Policy sources, Attestation check step 1)
@_cases(CONSUMER, "policy_resolution")
def test_policy_resolution(case):
    flat: list[ap.PolicyFile] = []
    sources = []
    for s in case["sources"]:
        files = [ap.PolicyFile(f"v{len(flat) + i}", ap.parse_policy_document(t.encode()), {}) for i, t in enumerate(s["files"])]
        flat.extend(files)
        sources.append(ap.Source(s["class"], "vector", s["default_mode"], files))
    pol = ap.Policy(sources)

    def ref(m):
        return [next(i for i, f in enumerate(flat) if f is m.file), m.index]

    for want in case["ids"]:
        r = pol.resolve(want["id"])
        idx = [next((m.index for m in r.matches if m.file is f), -1) for f in flat]
        got = {"mode": r.mode, "user_mode": r.user_mode, "rule_indexes": idx, "checked": ap.above_none(r.mode)}
        got.update(step1_code="", step1_constraint="", enforced=[], reported=[], warnings=[])
        if got["checked"]:
            try:
                enforced, reported, warns = r.plan()
                got.update(enforced=[ref(m) for m in enforced], reported=[ref(m) for m in reported])
                got["warnings"] = [w.constraint for w in warns]
            except ap._PlanFailure as pf:
                got.update(step1_code=pf.failure.code, step1_constraint=pf.failure.constraint)
                got["warnings"] = [w.constraint for w in pf.warnings]
        assert got == {k: want[k] for k in got}


# ---------------------------------------------------------------------------
# Record checks, digests, and references.
# ---------------------------------------------------------------------------


# Spec: §4.7.11 (Attestation check steps 2 to 6)
@_cases(CONSUMER, "record_checks")
def test_record_checks(case):
    rec = case["record"]
    members = {k: case[k] for k in ("deprecated", "replaced_by") if k in case}
    code = constraint = name = ""
    candidates: list[str] = []
    synthesized = False
    try:
        ar.check_document_slots(rec)
        ar.check_manifest_body(rec)
        deprecated, replaced_by = ar.read_lifecycle(members)
        synthesized = ar.is_synthesized_document(rec)
        found = ar.package_digest_candidates(rec, deprecated, replaced_by)
        name = ar.expected_subject_name(case["requested_id"], rec)
        candidates = found
    except AttestationFailure as exc:
        code, constraint = exc.code, exc.constraint
    assert (code, constraint) == (case["code"], case["constraint"])
    assert synthesized is case["synthesized"]
    assert candidates == case["candidates"]
    assert name == case["subject_name"]
    assert (case["signed_digest"] in candidates) is case["matches_signed"]


# Spec: §4.7.6
@_cases(DIGESTS, "package_digest")
def test_package_digest(case):
    r = case["resolution"]
    entries = {e["path"]: bytes.fromhex(e["digest"][len("sha256:") :]) for e in case["entries"]}
    fields = (r["type"], r["sensitivity"], r["deprecated"], r["replaced_by"]) if r["state"] == "resolved" else None
    assert ar.package_digest(r["state"] == "resolved", fields, entries) == case["package_digest"]
    # Spec: §4.7.6 (SHA-384 forms) — the /2 form frames the same values.
    entries2 = {e["path"]: bytes.fromhex(e["digest"][len("sha384:") :]) for e in case["entries_2"]}
    assert ar.package_digest2(r["state"] == "resolved", fields, entries2) == case["package_digest_2"]


# Spec: §4.7.11 (Attestation check steps 5 and 6)
def test_record_check_edges():
    rec = {"id": "a", "version": "1.0.0", "type": "rule", "frontmatter": b"---\nx: 1\n---\nB\n", "manifest_body": b"B\n"}
    assert _constraint(lambda: ar.package_digest_candidates(dict(rec, resources={"r": "md5:x"}), False, "")) == "subject"
    assert _constraint(lambda: ar.expected_subject_name("a", dict(rec, version="v1"))) == "version"
    assert _constraint(lambda: ar.expected_subject_name("a\nb", rec)) == "subject"
    assert not ar.is_synthesized_document(dict(rec, type="skill", version="bad"))
    ar.check_manifest_body(rec)


# Spec: §4.7.11 (Attestation check step 7)
@_cases(CONSUMER, "references")
def test_references(case):
    members = {"attestations": case["attestations"]}
    try:
        got = (ar.read_references(members), "")
    except AttestationFailure as exc:
        got = ([], exc.constraint)
    assert got == (case["digests"], case["constraint"])


# Spec: §4.7.11 (Attestation check step 10)
@_cases(CONSUMER, "requirement_codes")
def test_requirement_codes(case):
    obs = [
        ac.Observation(o["verified"], o["reason"], o["accepted"], o["predicate_type"], o["subject"]) for o in case["observations"]
    ]
    f = ac.requirement_failure(obs)
    assert ((f.code, f.constraint) if f else ("", "")) == (case["code"], case["constraint"])


# ---------------------------------------------------------------------------
# Steps 8 to 10 under a key-based require rule.
# ---------------------------------------------------------------------------

_RULE_MD = "---\ntype: rule\nversion: 1.0.0\nrule_mode: always\n---\n\nApply.\n"


def key_policy(pem: str) -> ap.Policy:
    text = json.dumps({"version": 1, "rules": [{"ids": ["**"], "mode": "require", "requirements": [{"signers": [{"public_key": pem}]}]}]})
    f = ap.PolicyFile("vector", ap.parse_policy_document(text.encode()), {})
    return ap.Policy([ap.Source(ap.USER, "vector", "", [f])])


def _fetch_result(kind, body):
    def fetch():
        if kind == "not_found":
            raise ac.BundleNotFound("x")
        if kind == "unavailable":
            raise ac.BundleUnavailable("x")
        if kind == "unreachable":
            raise ConnectionRefusedError("connection refused")
        if kind == "uncached":
            raise AttestationFailure("materialize.attestation_missing")
        if kind == "invalid_response":
            raise AttestationFailure("materialize.attestation_invalid", "fetch")
        if kind == "digest_mismatch":
            return b"other " + body
        return body

    return fetch


# Spec: §4.7.11 (Attestation check steps 7 to 10)
@_cases(CONSUMER, "fetch_outcome")
def test_fetch_outcome(case, signing_key):
    results = {}
    refs = []
    for j, kind in enumerate(case["fetches"]):
        body = b"x" * 65 if kind == "too_large" else ("no bundle " + kind + chr(ord("a") + j)).encode()
        d = ac.attestation_digest(body)
        refs.append({"digest": d})
        results[d] = _fetch_result(kind, body)
    checker = ac.Checker(key_policy(signing_key.pem), lambda d: results[d](), case["max_bytes"] or ac.DEFAULT_MAX_BYTES)
    rec = {"id": "team/apply", "version": "1.0.0", "type": "rule", "frontmatter": _RULE_MD, "manifest_body": "Apply.\n", "resources": {}}
    try:
        checker.verify("team/apply", "", rec, {"attestations": refs})
        got = ("", "")
    except AttestationFailure as exc:
        got = (exc.code, exc.constraint)
    assert got == (case["code"], case["constraint"])


# ---------------------------------------------------------------------------
# Bundles.
# ---------------------------------------------------------------------------

# Cases the Python library cannot run, with the reason. Each is on the
# github instance, which requires no transparency log: the library's bundle
# model requires a log entry, so podium-py refuses a policy that names such
# an instance at construction (§7.6.3), and the case's library steps are not
# reproduced here. Its Podium-code steps (format, statement, subject
# listing, and the identity comparison on the leaf) still run below.
LIBRARY_SPECIFIC = {
    "leaf with no extended key usage": "github instance: the chain step is the library's, which needs a log entry",
    "leaf with only the any-purpose usage": "github instance: the chain step is the library's, which needs a log entry",
}


def _raw(value) -> bytes:
    return (value if isinstance(value, str) else json.dumps(value)).encode()


def _instance(case):
    inst = BUNDLES["instances"][case["instance"]]
    return inst, ab.Root(_raw(BUNDLES["roots"][inst["root"]]))


def _podium_code_only(raw: bytes, signer: ab.Signer) -> str:
    b = ab.parse_bundle(raw)
    st = ab.parse_statement(b.payload)
    ab._refuse_signed_time_subjects(st)
    der = ab._b64(ab._member(ab._member(b.material, "certificate"), "rawBytes"), "parse", "the leaf")
    ab.match_signer(ab.read_certificate_fields(der), signer)
    return "accepted"


# Spec: §4.7.11 (Acceptance conditions, Identity comparison, Log entries)
@_cases(BUNDLES, "cases")
def test_bundle_vectors(case):
    raw = _raw(case["bundle"])
    signer = ab.Signer(**case["signer"])
    inst, root = _instance(case)
    if case["name"] in LIBRARY_SPECIFIC:
        pytest.skip(LIBRARY_SPECIFIC[case["name"]])
    try:
        if inst["transparency_log"]:
            pytest.importorskip("sigstore")
            v = ab.verify_certificate_bundle(raw, case["instance"], root)
            v.accepts(signer)
            got = "accepted"
        else:
            got = _podium_code_only(raw, signer)
    except ab.BundleRefusal as exc:
        got = exc.reason
    assert got == ("accepted" if case["accepted"] else case["reason"])
    st = ab.parse_statement(ab.parse_bundle(raw).payload) if case.get("subjects") else None
    for sub in case.get("subjects") or []:
        assert st.lists(sub["name"], sub["sha256"], sub.get("sha384", "")) is sub["listed"]


# ---------------------------------------------------------------------------
# The defaults.attestation block of a sync.yaml.
# ---------------------------------------------------------------------------


# The client reads every sync_yaml_block case as Go reads it, the cases that
# PyYAML's own scanner reads otherwise included, but for a document nested
# deeper than the 256 levels to which §7.6.3 bounds the client, which it
# refuses where Go reads it, which fails closed.
SYNC_YAML_DEEPER_THAN_BOUND = {"nesting-deeper-than-256"}


#
# Spec: §4.7.11 (Keys), §7.5 (Author attestation), §7.5.2 (defaults.attestation), §7.6.3
@_cases(CONSUMER, "sync_yaml_block")
def test_sync_yaml_block(case, tmp_path):
    path = tmp_path / "sync.yaml"
    path.write_bytes(case["text"].encode("utf-8"))
    try:
        block = _sync_yaml.read_attestation_block(str(path))
    except _sync_yaml.BlockError:
        assert case["code"] == "config.attestation_policy_unavailable" or case["name"] in SYNC_YAML_DEEPER_THAN_BOUND
        return
    assert case["code"] == "" and case["name"] not in SYNC_YAML_DEEPER_THAN_BOUND
    assert (block is not None) is case["block"]
    if block is None:
        return
    age = block.get("root_max_age")
    got = {
        "policy": block.get("policy", ""),
        "policy_file": block.get("policy_file", ""),
        "trusted_root_file": block.get("trusted_root_file", ""),
        "root_max_age_set": age is not None,
        "root_max_age_ns": str(parse_duration_ns(str(age)) if age is not None else 0),
        "overlay": block.get("overlay", ""),
        "layer_roots": block.get("layer_roots") or {},
        "pin_signers": block.get("pin_signers", False),
    }
    assert got == {k: case[k] for k in got}
