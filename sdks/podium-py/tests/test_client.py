"""Tests for the Podium Python SDK."""

from __future__ import annotations

import base64
import json
import urllib.error
import urllib.parse
import urllib.request

import pytest
from conftest import served

from podium import Client, MaterializeError, RegistryError, _skill_document
from podium.client import BatchResult, LoadedArtifact


# Spec: §7.6 SDK surface — search_artifacts forwards to GET /v1/search_artifacts
# and decodes the SearchResult envelope.
def test_search_artifacts_forwards_query(stub_server):
    stub_server.next_response = {
        "query": "variance",
        "total_matched": 1,
        "results": [
            {
                "id": "finance/run-variance",
                "type": "skill",
                "version": "1.0.0",
                "description": "Variance analysis",
            },
        ],
    }
    client = Client(registry=f"http://127.0.0.1:{stub_server.server_port}")
    out = client.search_artifacts("variance", top_k=5)

    assert "search_artifacts" in stub_server.last_path
    assert "query=variance" in stub_server.last_path
    assert out.total_matched == 1
    assert out.results[0].id == "finance/run-variance"


# Spec: §7.6.1 — a search_artifacts result carries the artifact's frontmatter
# (the documented {id, type, version, score, frontmatter} schema), mapping 1:1
# with `podium search --json`.
def test_search_artifacts_surfaces_frontmatter(stub_server):
    stub_server.next_response = {
        "query": "variance",
        "total_matched": 1,
        "results": [
            {
                "id": "finance/run-variance",
                "type": "skill",
                "version": "1.0.0",
                "description": "Variance analysis",
                "frontmatter": "---\ntype: skill\nname: run-variance\n---\n",
            },
        ],
    }
    client = Client(registry=f"http://127.0.0.1:{stub_server.server_port}")
    out = client.search_artifacts("variance", top_k=5)

    assert out.results[0].frontmatter == "---\ntype: skill\nname: run-variance\n---\n"


# Spec: §7.2 (Attestation outcome of a listed artifact) — a search result
# carries the outcome the registry serves for its version, and a result the
# registry sends without one, which is not_evaluated, carries None.
def test_search_artifacts_surfaces_attestation_outcome(stub_server):
    failed = {
        "outcome": "failed",
        "failure": {
            "code": "ingest.attestation_missing",
            "scope": "artifact",
            "constraint": "no_accepted_bundle",
            "requirement": 0,
        },
        "evaluated_at": "2026-11-20T10:05:00Z",
    }
    stub_server.next_response = {
        "query": "invoice",
        "total_matched": 2,
        "results": [
            {"id": "finance/ap/rotate-keys", "type": "hook", "attestation_outcome": failed},
            {"id": "finance/ap/archive", "type": "rule"},
        ],
    }
    client = Client(registry=f"http://127.0.0.1:{stub_server.server_port}")
    out = client.search_artifacts("invoice")

    assert out.results[0].attestation_outcome == failed
    assert out.results[1].attestation_outcome is None


# Spec: §7.6 SDK surface — load_artifact returns a LoadedArtifact with
# manifest body and bundled resources.
def test_load_artifact_returns_manifest_and_resources(stub_server):
    stub_server.next_response = served({
        "id": "finance/run",
        "type": "skill",
        "version": "1.0.0",
        "manifest_body": "Body.",
        "frontmatter": "---\ntype: skill\n---\n",
        "resources": {"scripts/run.py": "print('run')\n"},
    })
    client = Client(registry=f"http://127.0.0.1:{stub_server.server_port}")
    art = client.load_artifact("finance/run")

    assert art.id == "finance/run"
    assert art.manifest_body == "Body."
    assert art.resources == {"scripts/run.py": "print('run')\n"}


# Spec: §6.6 — a manifest above the 256 KB inline cutoff arrives as a presigned
# manifest_body_url; load_artifact fetches it and restores the inline fields. For
# a context the canonical document is the full ARTIFACT.md (frontmatter).
def test_load_artifact_resolves_manifest_body_url_context(stub_server):
    doc = b"---\ntype: context\n---\n\nThe big body.\n"
    stub_server.next_response = served(
        {
            "id": "big/ctx",
            "type": "context",
            "version": "1.0.0",
            "manifest_body": "",
            "frontmatter": "",
            "manifest_body_url": {"presigned_url": "http://store/mb"},
        },
        fetched={"http://store/mb": doc},
    )
    client = Client(registry=f"http://127.0.0.1:{stub_server.server_port}")
    art = client.load_artifact("big/ctx", fetch=lambda url: doc)

    assert art.frontmatter == doc.decode()
    assert art.manifest_body == "The big body.\n"


# Spec: §6.6 — for a skill the manifest_body_url delivers the verbatim SKILL.md
# (skill_raw); the small inline ARTIFACT.md frontmatter is preserved, and
# materialize writes both files.
def test_load_artifact_resolves_manifest_body_url_skill(stub_server, tmp_path):
    skill_md = b"---\nname: big-skill\n---\n\nBig skill body.\n"
    stub_server.next_response = served(
        {
            "id": "eng/big-skill",
            "type": "skill",
            "version": "1.0.0",
            "manifest_body": "",
            "skill_raw": "",
            "frontmatter": "---\ntype: skill\n---\n",
            "manifest_body_url": {"presigned_url": "http://store/skill"},
        },
        fetched={"http://store/skill": skill_md},
    )
    client = Client(registry=f"http://127.0.0.1:{stub_server.server_port}")
    art = client.load_artifact("eng/big-skill", fetch=lambda url: skill_md)

    assert art.skill_raw == skill_md.decode()
    assert art.manifest_body == "Big skill body.\n"
    assert art.frontmatter == "---\ntype: skill\n---\n"

    written = art.materialize(str(tmp_path))
    root = tmp_path / "eng" / "big-skill"
    assert (root / "SKILL.md").read_text() == skill_md.decode()
    assert (root / "ARTIFACT.md").read_text() == "---\ntype: skill\n---\n"
    assert str(root / "SKILL.md") in written


def _serve_manifest_body_url(stub_server, object_server, query=""):
    url = f"http://127.0.0.1:{object_server.server_port}/objects/abc{query}"
    stub_server.next_response = served(
        {
            "id": "big/ctx",
            "type": "context",
            "version": "1.0.0",
            "manifest_body": "",
            "frontmatter": "",
            "manifest_body_url": {"presigned_url": url},
        },
        fetched={url: object_server.doc},
    )


# Spec: §13.12 — the default manifest-body follower sends the client's token to
# a URL that is not SigV4 presigned, which the filesystem backend's /objects
# route requires to authorize the read.
def test_load_artifact_manifest_body_url_sends_token_to_objects_route(stub_server, object_server):
    object_server.required_auth = "Bearer tok-9"
    _serve_manifest_body_url(stub_server, object_server)
    client = Client(registry=f"http://127.0.0.1:{stub_server.server_port}", token="tok-9")
    art = client.load_artifact("big/ctx")

    assert art.frontmatter == object_server.doc.decode()
    assert art.manifest_body == "The big body.\n"


# Spec: §13.12 — the follower sends no credential to a SigV4 presigned URL.
def test_load_artifact_manifest_body_url_sigv4_sends_no_credential(stub_server, object_server):
    _serve_manifest_body_url(stub_server, object_server, "?X-Amz-Signature=deadbeef")
    client = Client(registry=f"http://127.0.0.1:{stub_server.server_port}", token="tok-9")
    art = client.load_artifact("big/ctx")

    assert object_server.auths == [None]
    assert art.frontmatter == object_server.doc.decode()


# Spec: §13.12 — a client with no token sends no Authorization header to the
# non-SigV4 URL either.
def test_load_artifact_manifest_body_url_without_token_sends_no_header(stub_server, object_server):
    _serve_manifest_body_url(stub_server, object_server)
    client = Client(registry=f"http://127.0.0.1:{stub_server.server_port}")
    art = client.load_artifact("big/ctx")

    assert object_server.auths == [None]
    assert art.manifest_body == "The big body.\n"


# Spec: §7.2 — a single-load large resource arrives with its URL under
# presigned_url; materialize resolves it (the SDK reads presigned_url) and
# writes the fetched bytes.
def test_load_artifact_large_resource_presigned_materializes(stub_server, tmp_path):
    stub_server.next_response = served(
        {
            "id": "big/res",
            "type": "context",
            "version": "1.0.0",
            "manifest_body": "B",
            "frontmatter": "---\ntype: context\n---\nB",
            "large_resources": {"data/big.bin": {"presigned_url": "http://store/big"}},
        },
        fetched={"http://store/big": b"BIGDATA"},
    )
    client = Client(registry=f"http://127.0.0.1:{stub_server.server_port}")
    art = client.load_artifact("big/res")

    art.materialize(str(tmp_path), fetch=lambda url: b"BIGDATA")
    assert (tmp_path / "big" / "res" / "data" / "big.bin").read_bytes() == b"BIGDATA"


# Spec: §6.6 — a manifest_body_url without a presigned URL is a malformed
# response; load_artifact raises rather than returning an empty manifest.
def test_load_artifact_manifest_body_url_without_url_raises(stub_server):
    stub_server.next_response = {
        "id": "big/ctx",
        "type": "context",
        "version": "1.0.0",
        "manifest_body": "",
        "frontmatter": "",
        "manifest_body_url": {"content_hash": "sha256:abc"},
    }
    client = Client(registry=f"http://127.0.0.1:{stub_server.server_port}")
    with pytest.raises(RegistryError):
        client.load_artifact("big/ctx")


# Spec: §6.6 — a canonical document the registry could not split (no frontmatter)
# yields an empty manifest_body, matching the registry's own fallback.
def test_manifest_body_from_without_frontmatter_is_empty(stub_server):
    stub_server.next_response = served(
        {
            "id": "big/ctx",
            "type": "context",
            "version": "1.0.0",
            "manifest_body": "",
            "frontmatter": "",
            "manifest_body_url": {"presigned_url": "http://store/mb"},
        },
        fetched={"http://store/mb": b"no frontmatter here"},
    )
    client = Client(registry=f"http://127.0.0.1:{stub_server.server_port}")
    art = client.load_artifact("big/ctx", fetch=lambda url: b"no frontmatter here")
    assert art.frontmatter == "no frontmatter here"
    assert art.manifest_body == ""


# Spec: §11 (Search browse mode test) — top_k > 50 is rejected client-side with
# a structured registry.invalid_argument error before any request is sent.
def test_search_artifacts_rejects_top_k_over_50(stub_server):
    client = Client(registry=f"http://127.0.0.1:{stub_server.server_port}")
    with pytest.raises(RegistryError) as exc:
        client.search_artifacts("variance", top_k=51)
    assert exc.value.code == "registry.invalid_argument"
    # The bound check fires before the HTTP call, so the stub records no path.
    assert stub_server.last_path == ""


# Spec: §11 — the boundary value top_k == 50 is accepted (cap is strictly > 50).
def test_search_artifacts_allows_top_k_at_50(stub_server):
    stub_server.next_response = {"query": "q", "total_matched": 0, "results": []}
    client = Client(registry=f"http://127.0.0.1:{stub_server.server_port}")
    client.search_artifacts("q", top_k=50)
    assert "top_k=50" in stub_server.last_path


# Spec: §11 — search_domains enforces the same client-side top_k cap.
def test_search_domains_rejects_top_k_over_50(stub_server):
    client = Client(registry=f"http://127.0.0.1:{stub_server.server_port}")
    with pytest.raises(RegistryError) as exc:
        client.search_domains("q", top_k=200)
    assert exc.value.code == "registry.invalid_argument"
    assert stub_server.last_path == ""


# Spec: §6.10 — error envelopes from the registry surface as RegistryError
# with the namespaced code preserved.
def test_registry_error_envelope_translates_to_exception(stub_server):
    stub_server.next_status = 404
    stub_server.next_response = {
        "code": "registry.not_found",
        "message": "artifact not found",
        "retryable": False,
    }
    client = Client(registry=f"http://127.0.0.1:{stub_server.server_port}")
    with pytest.raises(RegistryError) as exc:
        client.load_artifact("does/not/exist")
    assert exc.value.code == "registry.not_found"
    assert "artifact not found" in exc.value.message


# Spec: §6.2 — Client.from_env reads PODIUM_REGISTRY and provider env vars.
def test_from_env_reads_registry(monkeypatch):
    monkeypatch.setenv("PODIUM_REGISTRY", "http://127.0.0.1:9999")
    monkeypatch.setenv("PODIUM_OVERLAY_PATH", "/tmp/overlay")
    client = Client.from_env()
    assert client.registry == "http://127.0.0.1:9999"
    assert client.overlay_path == "/tmp/overlay"


# Spec: §7.6 — search_artifacts forwards the session_id filter.
def test_search_artifacts_forwards_session_id(stub_server):
    stub_server.next_response = {"query": "q", "total_matched": 0, "results": []}
    client = Client(registry=f"http://127.0.0.1:{stub_server.server_port}")
    client.search_artifacts("variance", session_id="sess-7")
    assert "session_id=sess-7" in stub_server.last_path


# Spec: §7.6.1 — load_artifact forwards --session-id for consistent latest
# resolution within a session.
def test_load_artifact_forwards_session_id(stub_server):
    stub_server.next_response = served({
        "id": "finance/run", "type": "skill", "version": "1.0.0",
        "manifest_body": "b", "frontmatter": "f",
    })
    client = Client(registry=f"http://127.0.0.1:{stub_server.server_port}")
    client.load_artifact("finance/run", session_id="sess-9")
    assert "session_id=sess-9" in stub_server.last_path


# Spec: §7.6 / §4.7.6 — dependents_of reads the server's {"edges": [...]}
# envelope (matching the TypeScript SDK and the /v1/dependents handler) and
# returns DependencyEdge objects with from/to/kind.
def test_dependents_of_decodes_edges(stub_server):
    stub_server.next_response = {
        "edges": [
            {"from": "finance/run", "to": "finance/glossary", "kind": "delegates_to"},
        ],
    }
    client = Client(registry=f"http://127.0.0.1:{stub_server.server_port}")
    deps = client.dependents_of("finance/glossary")
    assert "/v1/dependents" in stub_server.last_path
    assert len(deps) == 1
    assert deps[0].from_ == "finance/run"
    assert deps[0].to == "finance/glossary"
    assert deps[0].kind == "delegates_to"


# Spec: §3.5 — preview_scope takes no arguments and sends no query
# constraints (the spec shows preview_scope() with no args and the server
# reads no query parameters). It GETs /v1/scope/preview and passes the
# aggregate-count response through unchanged.
def test_preview_scope_sends_no_constraints(stub_server):
    stub_server.next_response = {
        "layers": ["alice-personal"],
        "artifact_count": 12,
        "by_type": {"skill": 12},
        "by_sensitivity": {"low": 12},
    }
    client = Client(registry=f"http://127.0.0.1:{stub_server.server_port}")
    out = client.preview_scope()
    assert "/v1/scope/preview" in stub_server.last_path
    # No constraint query params are appended: the path is bare.
    assert "?" not in stub_server.last_path
    assert out["artifact_count"] == 12
    assert out["by_sensitivity"] == {"low": 12}


# Spec: §4.5.5 / §5.1 — load_domain omits the depth query parameter
# by default so the registry applies its configured default max_depth (3)
# instead of the SDK forcing a single rendered level.
def test_load_domain_omits_depth_by_default(stub_server):
    stub_server.next_response = {"path": "finance", "subdomains": [], "notable": []}
    client = Client(registry=f"http://127.0.0.1:{stub_server.server_port}")
    client.load_domain("finance")
    assert "/v1/load_domain" in stub_server.last_path
    assert "path=finance" in stub_server.last_path
    assert "depth" not in stub_server.last_path


# Spec: §4.5.5 / §5.1 — an explicit depth is forwarded so a caller
# can still override the configured default.
def test_load_domain_forwards_explicit_depth(stub_server):
    stub_server.next_response = {"path": "finance", "subdomains": [], "notable": []}
    client = Client(registry=f"http://127.0.0.1:{stub_server.server_port}")
    client.load_domain("finance", depth=2)
    assert "depth=2" in stub_server.last_path


# Spec: §7.6.2 — load_artifacts POSTs to /v1/artifacts:batchLoad
# and returns per-item envelopes; partial failures do not raise. The
# body carries ids, session_id, and delivery_record and selects no harness.
def test_load_artifacts_returns_envelopes(stub_server):
    stub_server.next_response = [
        served({"id": "a", "status": "ok", "version": "1.0.0", "content_hash": "sha256:a"}),
        {"id": "b", "status": "error", "error": {"code": "registry.not_found", "message": "missing"}},
    ]
    client = Client(registry=f"http://127.0.0.1:{stub_server.server_port}")
    out = client.load_artifacts(["a", "b"], session_id="s")

    assert "/v1/artifacts:batchLoad" in stub_server.last_path
    body = json.loads(stub_server.last_body)
    assert body["ids"] == ["a", "b"]
    assert set(body) == {"ids", "session_id", "delivery_record"} and body["session_id"] == "s"
    assert len(out) == 2
    assert out[0].status == "ok"
    assert out[1].status == "error"
    assert out[1].error is not None and out[1].error.code == "registry.not_found"


# Spec: §4.7.10 — load_artifact returns the delivery attestation it verified;
# an absent delivery_signature reads as "" under the never policy.
def test_load_artifact_returns_verified_delivery_attestation(stub_server):
    stub_server.next_response = served(
        {"id": "finance/run", "type": "prompt", "version": "1.0.0", "content_hash": "sha256:c"}
    )
    client = Client(registry=f"http://127.0.0.1:{stub_server.server_port}")
    art = client.load_artifact("finance/run")
    assert art.delivery_hash == stub_server.next_response["delivery_hash"]
    assert art.delivery_signature == ""


# Spec: §4.7.10 — each ok batchLoad entry carries the delivery attestation it
# verified; an error item carries none.
def test_load_artifacts_return_verified_delivery_attestation(stub_server):
    a = served({"id": "a", "status": "ok", "type": "rule"})
    stub_server.next_response = [
        a,
        {"id": "c", "status": "error", "error": {"code": "registry.not_found", "message": "x"}},
    ]
    client = Client(registry=f"http://127.0.0.1:{stub_server.server_port}")
    out = client.load_artifacts(["a", "c"])
    assert [(r.delivery_hash, r.delivery_signature) for r in out] == [
        (a["delivery_hash"], ""),
        ("", ""),
    ]


# Spec: §7.6.2 — empty ids list short-circuits to an empty
# response without a network call.
def test_load_artifacts_empty_short_circuits(stub_server):
    client = Client(registry=f"http://127.0.0.1:{stub_server.server_port}")
    out = client.load_artifacts([])
    assert out == []
    assert stub_server.last_path == ""


# Spec: §7.6 / §2.2 — materialize writes the canonical layout; harness accepts only "none".
def test_materialize_context_writes_artifact_md(tmp_path):
    art = LoadedArtifact(
        id="finance/close/run-variance",
        type="context",
        version="1.0.0",
        manifest_body="# body\n",
        frontmatter="---\ntype: context\n---\n\n# body\n",
    )
    written = art.materialize(str(tmp_path), harness="none")
    art_md = tmp_path / "finance" / "close" / "run-variance" / "ARTIFACT.md"
    assert art_md.read_text() == "---\ntype: context\n---\n\n# body\n"
    assert str(art_md) in written
    # A non-skill writes no SKILL.md.
    assert not (tmp_path / "finance" / "close" / "run-variance" / "SKILL.md").exists()


# Spec: §6.7 — a skill additionally materializes SKILL.md reconstructed as
# frontmatter + manifest_body (the registry's server-source delivery).
def test_materialize_skill_writes_skill_md(tmp_path):
    art = LoadedArtifact(
        id="eng/lint",
        type="skill",
        version="2.0.0",
        manifest_body="Run the linter.\n",
        frontmatter="---\ntype: skill\n---\n",
    )
    art.materialize(str(tmp_path))
    root = tmp_path / "eng" / "lint"
    assert (root / "ARTIFACT.md").read_text() == "---\ntype: skill\n---\n"
    assert (root / "SKILL.md").read_text() == "---\ntype: skill\n---\nRun the linter.\n"


# Spec: §4.3.4 / §11 — when the registry delivers skill_raw, SKILL.md is the
# verbatim authored file (its own frontmatter preserved), not a reconstruction.
def test_materialize_skill_uses_verbatim_skill_raw(tmp_path):
    skill_md = "---\nname: lint\ndescription: Run the project linter.\n---\n\nRun the linter.\n"
    art = LoadedArtifact(
        id="eng/lint",
        type="skill",
        version="2.0.0",
        manifest_body="Run the linter.\n",
        frontmatter="---\ntype: skill\nversion: 2.0.0\n---\n",
        skill_raw=skill_md,
    )
    art.materialize(str(tmp_path))
    root = tmp_path / "eng" / "lint"
    # ARTIFACT.md is the manifest frontmatter; SKILL.md is the authored file.
    assert (root / "ARTIFACT.md").read_text() == "---\ntype: skill\nversion: 2.0.0\n---\n"
    assert (root / "SKILL.md").read_text() == skill_md


# The §4.3.4 synthesized document at 1.0.0, copied from the spec.
_SYNTHESIZED_100 = (
    "---\ntype: skill\nversion: 1.0.0\n---\n"
    "<!-- Synthesized by Podium: this skill has no ARTIFACT.md. -->\n"
)
_GREET_SKILL = "---\nname: greet\ndescription: Greet the user.\n---\nGreet the user by name.\n"


# Spec: §6.7, §7.6 — the canonical layout omits an ARTIFACT.md whose bytes
# equal the §4.3.4 synthesized document for the version it names, and writes
# every other document.
@pytest.mark.parametrize(
    ("frontmatter", "written"),
    [
        (_SYNTHESIZED_100, False),
        (_SYNTHESIZED_100.replace("1.0.0", "0.0.0-auto.3"), False),
        ("---\ntype: skill\nversion: 1.0.0\ntags: [greeting]\n---\n<!-- overlay -->\n", True),
        (_SYNTHESIZED_100 + "\n", True),
        (_SYNTHESIZED_100.replace("Podium:", "Podium;"), True),
        ("---\ntype: skill\nversion: 1.0.0\n---\n", True),
        (_SYNTHESIZED_100.replace("1.0.0", "1.0.0\ntags: [x]"), True),
    ],
    ids=[
        "synthesized",
        "synthesized-assigned",
        "authored",
        "one-byte-longer",
        "different-comment",
        "no-pointer-comment",
        "injected-key",
    ],
)
def test_materialize_omits_only_the_synthesized_artifact_md(tmp_path, frontmatter, written):
    art = LoadedArtifact(
        id="team/greet",
        type="skill",
        version="1.0.0",
        manifest_body="Greet the user by name.\n",
        frontmatter=frontmatter,
        skill_raw=_GREET_SKILL,
    )
    out = art.materialize(str(tmp_path))
    root = tmp_path / "team" / "greet"
    assert (root / "SKILL.md").read_text() == _GREET_SKILL
    if written:
        assert (root / "ARTIFACT.md").read_text() == frontmatter
    else:
        assert sorted(p.name for p in root.iterdir()) == ["SKILL.md"]
        assert out == [str(root / "SKILL.md")]


# Spec: §6.4, §6.7, §7.6 — a SKILL.md-only overlay package round-trips through
# load_artifact and materialize as a plain Agent Skills directory.
def test_materialize_round_trips_a_skill_md_only_overlay_package(tmp_path):
    pkg = tmp_path / "overlay" / "team" / "greet"
    (pkg / "scripts").mkdir(parents=True)
    (pkg / "SKILL.md").write_bytes(_GREET_SKILL.encode())
    (pkg / "scripts" / "run.sh").write_bytes(b"echo hi\n")
    client = Client(registry="http://127.0.0.1:1", overlay_path=str(tmp_path / "overlay"))
    art = client.load_artifact("team/greet")
    out = tmp_path / "out"
    art.materialize(str(out))
    root = out / "team" / "greet"
    assert sorted(p.name for p in root.iterdir()) == ["SKILL.md", "scripts"]
    assert (root / "SKILL.md").read_bytes() == _GREET_SKILL.encode()
    assert (root / "scripts" / "run.sh").read_bytes() == b"echo hi\n"


# Spec: §4.3.4 — the helper produces the fixed bytes and refuses a version
# that is neither major.minor.patch nor the reserved form.
def test_synthesized_skill_document_builds_fixed_bytes_and_refuses_other_versions():
    assert _skill_document.synthesized_skill_document("1.0.0") == _SYNTHESIZED_100
    assert _skill_document.is_synthesized_skill_document(_SYNTHESIZED_100)
    for version in ("1.0", "0.0.0-auto.01", "1.0.0\ntags: [x]", "", "\u0661.0.0"):
        with pytest.raises(ValueError, match="invalid version"):
            _skill_document.synthesized_skill_document(version)
    assert not _skill_document.is_synthesized_skill_document("---\ntype: skill\n")


# Spec: §4.3.4, §4.7.6 — N must fit a Go int, as manifest.IsAutoVersion
# requires, so an overflowing N is neither synthesized nor recognized and
# materialize() keeps such a document as the none adapter does.
def test_synthesized_skill_document_refuses_an_overflowing_auto_version():
    def doc(version: str) -> str:
        return (
            f"---\ntype: skill\nversion: {version}\n---\n"
            "<!-- Synthesized by Podium: this skill has no ARTIFACT.md. -->\n"
        )

    top = "0.0.0-auto.9223372036854775807"
    assert _skill_document.synthesized_skill_document(top) == doc(top)
    assert _skill_document.is_synthesized_skill_document(doc(top))
    for version in ("0.0.0-auto.9223372036854775808", "0.0.0-auto.99999999999999999999"):
        with pytest.raises(ValueError, match="invalid version"):
            _skill_document.synthesized_skill_document(version)
        assert not _skill_document.is_synthesized_skill_document(doc(version))


# Spec: §4.4 — inline bundled resources land at their package-relative path.
def test_materialize_writes_inline_resources(tmp_path):
    art = LoadedArtifact(
        id="a/b",
        type="context",
        version="1",
        manifest_body="x",
        frontmatter="---\ntype: context\n---\n",
        resources={"data/table.csv": "1,2,3\n"},
    )
    art.materialize(str(tmp_path))
    assert (tmp_path / "a" / "b" / "data" / "table.csv").read_text() == "1,2,3\n"


# Spec: §7.2 — large resources are fetched from their presigned URLs. Only the
# exact-name presigned_url member names the URL, so a link keyed url raises
# before any fetch or write.
def test_materialize_fetches_large_resources(tmp_path):
    calls = []

    def fake_fetch(url):
        calls.append(url)
        return b"BIGDATA"

    def artifact(link):
        return LoadedArtifact(
            id="a/b",
            type="context",
            version="1",
            manifest_body="x",
            frontmatter="---\ntype: context\n---\n",
            large_resources={"big.bin": link},
        )

    out = tmp_path / "ok"
    artifact({"presigned_url": "https://store/presigned"}).materialize(str(out), fetch=fake_fetch)
    assert (out / "a" / "b" / "big.bin").read_bytes() == b"BIGDATA"
    assert calls == ["https://store/presigned"]

    calls.clear()
    refused = tmp_path / "refused"
    with pytest.raises(MaterializeError, match="no presigned URL"):
        artifact({"url": "https://store/presigned"}).materialize(str(refused), fetch=fake_fetch)
    assert calls == []
    assert not refused.exists()


# Spec: §6.6 — a resource path that escapes the destination root is rejected
# (sandbox contract), not written through the traversal.
def test_materialize_rejects_path_traversal(tmp_path):
    art = LoadedArtifact(
        id="a/b",
        type="context",
        version="1",
        manifest_body="x",
        frontmatter="---\ntype: context\n---\n",
        resources={"../../escape.txt": "nope"},
    )
    with pytest.raises(MaterializeError):
        art.materialize(str(tmp_path))


# Spec: §7.6.2 / §7.6 — a batch result materializes ok items and fetches its
# presigned resources; an error item refuses to materialize.
def test_batch_result_materialize_ok_and_error(tmp_path):
    ok = BatchResult(
        id="a/b",
        status="ok",
        type="context",
        manifest_body="x",
        frontmatter="---\ntype: context\n---\n",
        resources=[{"path": "r.bin", "presigned_url": "https://store/r"}],
    )
    ok.materialize(str(tmp_path), fetch=lambda url: b"R")
    assert (tmp_path / "a" / "b" / "r.bin").read_bytes() == b"R"

    bad = BatchResult(id="x/y", status="error", error=RegistryError("visibility.denied", "no"))
    with pytest.raises(RegistryError):
        bad.materialize(str(tmp_path))
    # §7.6: harness is checked before status, so an invalid harness on an
    # error item raises ValueError rather than the item's RegistryError.
    with pytest.raises(ValueError):
        bad.materialize(str(tmp_path), harness="claude-code")


def _refusing_fetch(url):
    raise AssertionError(f"materialize fetched {url} before validating harness")


@pytest.mark.parametrize(
    "item",
    [
        LoadedArtifact(
            id="a/b",
            type="context",
            version="1",
            manifest_body="x",
            frontmatter="---\ntype: context\n---\n",
            large_resources={"big.bin": {"presigned_url": "https://store/presigned"}},
        ),
        BatchResult(
            id="a/b",
            status="ok",
            type="context",
            manifest_body="x",
            frontmatter="---\ntype: context\n---\n",
            resources=[{"path": "r.bin", "presigned_url": "https://store/r"}],
        ),
    ],
    ids=["loaded-artifact", "batch-result"],
)
# Spec: §2.2 / §7.6 — a harness other than "none" raises before any fetch or write.
def test_materialize_rejects_non_none_harness(item, tmp_path):
    with pytest.raises(ValueError, match="canonical layout only"):
        item.materialize(str(tmp_path), harness="claude-code", fetch=_refusing_fetch)
    assert list(tmp_path.iterdir()) == []


# Spec: §4.1/§7.2 — load_artifact decodes a base64-flagged inline set
# (resources_base64) back to raw bytes, so a binary resource materializes
# uncorrupted instead of as a U+FFFD-mangled string.
def test_load_artifact_decodes_base64_binary_resources(stub_server, tmp_path):
    blob = bytes([0xFF, 0xFE, 0x00, 0x01, 0x02, 0xFD])
    stub_server.next_response = served({
        "id": "a/b",
        "type": "context",
        "version": "1.0.0",
        "manifest_body": "x",
        "frontmatter": "---\ntype: context\n---\n",
        "resources": {"data/blob.bin": base64.b64encode(blob).decode()},
        "resources_base64": True,
    })
    client = Client(registry=f"http://127.0.0.1:{stub_server.server_port}")
    art = client.load_artifact("a/b")
    assert art.resources["data/blob.bin"] == blob
    art.materialize(str(tmp_path))
    assert (tmp_path / "a" / "b" / "data" / "blob.bin").read_bytes() == blob


# Spec: §7.6.2 — a batch item materializes inline resources delivered
# without an object store: a text resource as a literal string, a binary one
# decoded from inline_base64. No presigned URL is fetched.
def test_batch_result_materializes_inline_resources(tmp_path):
    blob = bytes([0xFF, 0xFE, 0x10, 0x20])
    item = BatchResult(
        id="a/b",
        status="ok",
        type="context",
        manifest_body="x",
        frontmatter="---\ntype: context\n---\n",
        resources=[
            {"path": "scripts/run.py", "inline": "print('hi')\n"},
            {"path": "data/blob.bin", "inline": base64.b64encode(blob).decode(), "inline_base64": True},
        ],
    )

    def fail_fetch(url):  # a presigned fetch must not happen in this mode
        raise AssertionError(f"unexpected fetch of {url}")

    item.materialize(str(tmp_path), fetch=fail_fetch)
    root = tmp_path / "a" / "b"
    assert (root / "scripts" / "run.py").read_text() == "print('hi')\n"
    assert (root / "data" / "blob.bin").read_bytes() == blob


# Spec: §2.2 — materialize on an empty destination is rejected.
def test_materialize_empty_destination(tmp_path):
    art = LoadedArtifact(id="a", type="context", version="1", manifest_body="", frontmatter="x")
    with pytest.raises(MaterializeError):
        art.materialize("")


# Spec: §7.6 — subscribe takes the event-type list positionally (the
# documented call form) and sends one repeated `type` query parameter per
# event type, matching the server's /v1/events handler and the TypeScript SDK.
# A comma-joined `types` parameter the server never reads must not be emitted.
# Spec: §7.2.2, §7.6 — the /v1/events subscription names the SDK in
# X-Podium-Client.
def test_subscribe_sends_repeated_type_params(stub_server):
    stub_server.next_response = {"event": "artifact.published"}
    client = Client(registry=f"http://127.0.0.1:{stub_server.server_port}")
    it = client.subscribe(["artifact.published", "artifact.deprecated"])
    next(it)  # consume one event so the request is made
    path = stub_server.last_path
    assert "/v1/events" in path
    assert "type=artifact.published" in path
    assert "type=artifact.deprecated" in path
    assert "types=" not in path
    assert len(stub_server.clients) == 1
    _assert_sdk_client(stub_server.clients[0])


# Spec: §7.6 (Resume) — subscribe sends `after` as a query parameter so the
# stream resumes after that event, and yields each event with its `id`.
def test_subscribe_sends_after_and_yields_id(stub_server):
    event_id = "0123456789abcdef0123456789abcdef"
    stub_server.next_response = {"event": "artifact.published", "id": event_id}
    client = Client(registry=f"http://127.0.0.1:{stub_server.server_port}")
    ev = next(client.subscribe(["artifact.published"], after="fedcba9876543210fedcba9876543210"))
    assert "after=fedcba9876543210fedcba9876543210" in stub_server.last_path
    assert ev["id"] == event_id
    next(client.subscribe(["artifact.published"]))
    assert "after=" not in stub_server.last_path


# Spec: §7.6 — the client attaches its session/access token as the
# Bearer credential so it reaches the registry with the same identity as the
# MCP path; visibility filtering then applies server-side.
def test_requests_attach_bearer_token(stub_server):
    stub_server.next_response = {"query": "q", "total_matched": 0, "results": []}
    client = Client(registry=f"http://127.0.0.1:{stub_server.server_port}", token="tok-7")
    client.search_artifacts("q")
    # The stub records the last Authorization header on GET.
    assert getattr(stub_server, "last_auth", "") == "Bearer tok-7"


# Spec: §7.6 — with no token configured no Authorization header is
# sent, so an anonymous client still reaches an open registry.
def test_no_token_sends_no_auth_header(stub_server):
    stub_server.next_response = {"query": "q", "total_matched": 0, "results": []}
    stub_server.last_auth = "unset"
    client = Client(registry=f"http://127.0.0.1:{stub_server.server_port}")
    client.search_artifacts("q")
    assert getattr(stub_server, "last_auth", "") == ""


# Spec: §7.2.2, §7.6 — the SDK names itself sdk with its release, omits the
# version member when the release is unknown, and reports a program's own
# client name and harness when the program configures them.
def test_client_header_members():
    from podium.client import _client_header

    assert urllib.parse.parse_qs(_client_header("1.2.3")) == {"name": ["sdk"], "version": ["1.2.3"]}
    assert urllib.parse.parse_qs(_client_header("")) == {"name": ["sdk"]}
    assert urllib.parse.parse_qs(_client_header("1.2.3", "acme-evals", "claude-code")) == {
        "name": ["acme-evals"],
        "version": ["1.2.3"],
        "harness": ["claude-code"],
    }


def _assert_sdk_client(value):
    """Assert that ``value`` names podium-py and its installed release."""
    from podium._version import __version__

    assert value is not None
    assert urllib.parse.parse_qs(value) == {"name": ["sdk"], "version": [__version__]}


# Spec: §7.2.2, §7.6 — search_artifacts, load_artifact, and the batch-load
# POST each send X-Podium-Client with name=sdk and the installed release.
def test_control_plane_requests_send_client_header(stub_server):
    client = Client(registry=f"http://127.0.0.1:{stub_server.server_port}")

    stub_server.next_response = {"query": "q", "total_matched": 0, "results": []}
    client.search_artifacts("q")
    stub_server.next_response = served({"id": "finance/run", "type": "prompt", "version": "1.0.0"})
    client.load_artifact("finance/run")
    stub_server.next_response = [served({"id": "a", "status": "ok", "type": "rule"})]
    client.load_artifacts(["a"])

    paths = [path.split("?", 1)[0] for path in stub_server.requests]
    assert paths == ["/v1/search_artifacts", "/v1/load_artifact", "/v1/artifacts:batchLoad"]
    assert len(stub_server.clients) == 3
    for value in stub_server.clients:
        _assert_sdk_client(value)


# Spec: §7.2.2, §7.6 — neither manifest_body_url link carries X-Podium-Client.
# The /objects link still receives the Bearer credential, so the link fetch
# and the control-plane request build their headers separately.
def test_manifest_body_links_send_no_client_header(stub_server, object_server):
    client = Client(registry=f"http://127.0.0.1:{stub_server.server_port}", token="tok-9")

    _serve_manifest_body_url(stub_server, object_server)
    client.load_artifact("big/ctx")
    _serve_manifest_body_url(stub_server, object_server, "?X-Amz-Signature=deadbeef")
    client.load_artifact("big/ctx")

    assert object_server.paths == ["/objects/abc", "/objects/abc?X-Amz-Signature=deadbeef"]
    assert object_server.clients == [None, None]
    assert object_server.auths == ["Bearer tok-9", None]
    assert len(stub_server.clients) == 2
    for value in stub_server.clients:
        _assert_sdk_client(value)


# Spec: §7.2.2, §7.6 — a large-resource fetch carries no X-Podium-Client. The
# default fetcher reaches the object store without it, and a caller-supplied
# fetch= hook receives only the URL.
def test_large_resource_fetch_sends_no_client_header(stub_server, object_server, tmp_path):
    url = f"{object_server.base}/objects/big"
    object_server.objects["/objects/big"] = b"BIGDATA"
    stub_server.next_response = served(
        {
            "id": "big/res",
            "type": "context",
            "version": "1.0.0",
            "manifest_body": "B",
            "frontmatter": "---\ntype: context\n---\nB",
            "large_resources": {"data/big.bin": {"presigned_url": url}},
        },
        fetched={url: b"BIGDATA"},
    )
    client = Client(registry=f"http://127.0.0.1:{stub_server.server_port}", token="tok-9")
    art = client.load_artifact("big/res")

    art.materialize(str(tmp_path / "default"))
    assert object_server.paths == ["/objects/big"]
    assert object_server.clients == [None]

    calls = []

    def hook(*args, **kwargs):
        calls.append((args, kwargs))
        return b"BIGDATA"

    art.materialize(str(tmp_path / "hook"), fetch=hook)
    assert calls == [((url,), {})]
    assert (tmp_path / "hook" / "big" / "res" / "data" / "big.bin").read_bytes() == b"BIGDATA"
    _assert_sdk_client(stub_server.clients[0])


# Spec: §7.2.2, §7.6 — control-plane headers carry X-Podium-Client beside the
# Bearer credential, and the link-fetch headers carry no client value.
def test_api_headers_add_client_value_only_on_control_plane():
    from podium.client import _SDK_VERSION, _client_header

    client = Client(registry="http://127.0.0.1:9999", token="tok-7")
    api = client._api_headers({"Content-Type": "application/json"})
    assert api["X-Podium-Client"] == _client_header(_SDK_VERSION)
    assert api["Authorization"] == "Bearer tok-7"
    assert api["Content-Type"] == "application/json"
    assert "X-Podium-Client" not in client._headers()


# Spec: §6.2 / §6.3.2 — from_env reads the injected session token from
# PODIUM_SESSION_TOKEN so the SDK and MCP path resolve the same credential.
def test_from_env_reads_session_token(monkeypatch):
    monkeypatch.setenv("PODIUM_REGISTRY", "http://127.0.0.1:9999")
    monkeypatch.setenv("PODIUM_SESSION_TOKEN", "env-tok")
    client = Client.from_env()
    assert client.token == "env-tok"


# Spec: §7.4 — "podium sync and the SDKs apply the same cache modes."
# offline-only "never contact the registry": every meta-tool call raises the
# structured network.offline_cache_miss error before a request is issued. The
# registry points at the stub, but no request reaches it.
def test_offline_only_never_contacts_registry(stub_server):
    stub_server.last_path = "untouched"
    client = Client(
        registry=f"http://127.0.0.1:{stub_server.server_port}",
        cache_mode="offline-only",
    )
    with pytest.raises(RegistryError) as exc:
        client.search_artifacts("variance")
    assert exc.value.code == "network.offline_cache_miss"
    # No request was sent: the stub's recorded path is unchanged.
    assert stub_server.last_path == "untouched"


# Spec: §7.4 — offline-first and always-revalidate keep no persistent cache in
# the SDK, so both fetch on every call. offline-first must reach the registry.
def test_offline_first_still_fetches(stub_server):
    stub_server.next_response = {"query": "q", "total_matched": 0, "results": []}
    stub_server.last_path = "untouched"
    client = Client(
        registry=f"http://127.0.0.1:{stub_server.server_port}",
        cache_mode="offline-first",
    )
    client.search_artifacts("q")
    assert "search_artifacts" in stub_server.last_path


# Spec: §7.4 — offline-only also gates the batch-load and subscribe paths,
# which do not route through _get.
def test_offline_only_gates_batch_load(stub_server):
    client = Client(
        registry=f"http://127.0.0.1:{stub_server.server_port}",
        cache_mode="offline-only",
    )
    with pytest.raises(RegistryError) as exc:
        client.load_artifacts(["finance/run"])
    assert exc.value.code == "network.offline_cache_miss"


# Spec: §6.2 / §7.4 — from_env reads PODIUM_CACHE_MODE; an unset value defaults
# to always-revalidate and an unrecognized value is rejected.
def test_from_env_reads_cache_mode(monkeypatch):
    monkeypatch.setenv("PODIUM_REGISTRY", "http://127.0.0.1:9999")
    monkeypatch.setenv("PODIUM_CACHE_MODE", "offline-only")
    assert Client.from_env().cache_mode == "offline-only"
    monkeypatch.delenv("PODIUM_CACHE_MODE")
    assert Client.from_env().cache_mode == "always-revalidate"


def test_rejects_unknown_cache_mode():
    with pytest.raises(ValueError):
        Client(registry="http://127.0.0.1:9999", cache_mode="bogus")


# Spec: §7.4 / §6.10 — a transport-level failure (connection refused,
# DNS, timeout) raises urllib.error.URLError, which the SDK converts to the
# structured network.registry_unreachable error rather than leaking the raw
# exception. The SDK keeps no cache, so this is the always-revalidate no-cache
# miss. The error carries the §6.10 retryable flag and a remediation hint.
def test_get_transport_error_maps_to_unreachable(monkeypatch):
    def boom(*_a, **_k):
        raise urllib.error.URLError("Connection refused")

    monkeypatch.setattr(urllib.request, "urlopen", boom)
    client = Client(registry="http://127.0.0.1:9", cache_mode="always-revalidate")
    with pytest.raises(RegistryError) as exc:
        client.load_domain("finance")
    assert exc.value.code == "network.registry_unreachable"
    assert exc.value.retryable is True
    assert exc.value.suggested_action


# Spec: §7.4 — offline-first keeps no cache either, so an unreachable registry
# is the same no-cache miss.
def test_get_transport_error_offline_first_also_unreachable(monkeypatch):
    def boom(*_a, **_k):
        raise urllib.error.URLError("name resolution failed")

    monkeypatch.setattr(urllib.request, "urlopen", boom)
    client = Client(registry="http://127.0.0.1:9", cache_mode="offline-first")
    with pytest.raises(RegistryError) as exc:
        client.search_artifacts("x")
    assert exc.value.code == "network.registry_unreachable"


# Spec: §7.4 — the batch path wraps transport errors too.
def test_batch_transport_error_maps_to_unreachable(monkeypatch):
    def boom(*_a, **_k):
        raise urllib.error.URLError("Connection refused")

    monkeypatch.setattr(urllib.request, "urlopen", boom)
    client = Client(registry="http://127.0.0.1:9")
    with pytest.raises(RegistryError) as exc:
        client.load_artifacts(["finance/x"])
    assert exc.value.code == "network.registry_unreachable"


# Spec: §7.4 — the event stream wraps transport errors too. urlopen is opened
# lazily on the first iteration, so the structured error surfaces from next().
def test_subscribe_transport_error_maps_to_unreachable(monkeypatch):
    def boom(*_a, **_k):
        raise urllib.error.URLError("Connection refused")

    monkeypatch.setattr(urllib.request, "urlopen", boom)
    client = Client(registry="http://127.0.0.1:9")
    gen = client.subscribe(["artifact.published"])
    with pytest.raises(RegistryError) as exc:
        next(gen)
    assert exc.value.code == "network.registry_unreachable"


# Spec: §7.4 / §6.10 — a reachable server returning a structured
# error envelope is NOT a transport failure; the envelope's code is preserved
# rather than rewritten to network.registry_unreachable.
def test_reachable_error_not_rewritten_to_unreachable(stub_server):
    stub_server.next_status = 404
    stub_server.next_response = {"code": "registry.not_found", "message": "nope"}
    client = Client(registry=f"http://127.0.0.1:{stub_server.server_port}")
    with pytest.raises(RegistryError) as exc:
        client.load_artifact("missing/x")
    assert exc.value.code == "registry.not_found"


# Spec: §6.10 — the SDK surfaces the full envelope: a reachable
# server's structured error carries details and suggested_action through to the
# RegistryError the caller catches.
def test_error_envelope_carries_details_and_suggested_action(stub_server):
    stub_server.next_status = 403
    stub_server.next_response = {
        "code": "auth.untrusted_runtime",
        "message": "Runtime is not registered.",
        "details": {"runtime_iss": "managed-runtime-x"},
        "retryable": False,
        "suggested_action": "Register the runtime's signing key.",
    }
    client = Client(registry=f"http://127.0.0.1:{stub_server.server_port}")
    with pytest.raises(RegistryError) as exc:
        client.load_artifact("finance/x")
    assert exc.value.details == {"runtime_iss": "managed-runtime-x"}
    assert exc.value.suggested_action == "Register the runtime's signing key."


def _ok_entry(artifact_id: str) -> dict:
    return served({"id": artifact_id, "status": "ok", "type": "rule", "version": "1.0.0"})


# Spec: §7.6.3 — a batch body that fails the §4.7.10 JSON rule makes
# load_artifacts raise materialize.content_hash_mismatch and return no entries.
def test_load_artifacts_refuses_a_body_that_is_not_utf8(stub_server):
    stub_server.next_response = b'[{"id":"a","status":"ok","frontmatter":"\xff"}]'
    client = Client(registry=f"http://127.0.0.1:{stub_server.server_port}")
    with pytest.raises(RegistryError) as exc:
        client.load_artifacts(["a"])
    assert exc.value.code == "materialize.content_hash_mismatch"


# Spec: §7.6.3 — a refused chunk discards the entries of a chunk the same call
# already decoded: 51 ids take two requests, and the second body is not UTF-8.
def test_load_artifacts_refused_second_chunk_returns_no_entries(stub_server):
    ids = [f"acme/a{i}" for i in range(51)]
    replies = iter([json.dumps([_ok_entry(i) for i in ids[:50]]).encode(), b"\xff"])
    stub_server.routes["/v1/artifacts:batchLoad"] = (200, lambda: next(replies))
    client = Client(registry=f"http://127.0.0.1:{stub_server.server_port}")
    with pytest.raises(RegistryError) as exc:
        client.load_artifacts(ids)
    assert exc.value.code == "materialize.content_hash_mismatch"
    assert len(stub_server.bodies) == 2


# Spec: §7.6.3 — an entry that fails §4.7.10 step 2 is an error result and the
# call does not raise: a numeric sensitivity, and a reference with no path.
def test_load_artifacts_step_2_refusals_are_per_entry(stub_server):
    numeric = _ok_entry("acme/b")
    numeric["sensitivity"] = 5
    pathless = served({"id": "acme/c", "status": "ok", "resources": [{"path": "a.md", "inline": "A"}]})
    del pathless["resources"][0]["path"]
    stub_server.next_response = [_ok_entry("acme/a"), numeric, pathless]
    client = Client(registry=f"http://127.0.0.1:{stub_server.server_port}")
    out = client.load_artifacts(["acme/a", "acme/b", "acme/c"])
    assert out[0].status == "ok"
    for result in out[1:]:
        assert result.status == "error"
        assert isinstance(result.error, RegistryError)
        assert result.error.code == "materialize.content_hash_mismatch"


# Spec: §7.6.3 — a link's size stays a JSON-serializable int after the
# decoder kept every number as its literal text through the step-2 checks.
def test_load_artifact_large_resource_size_is_an_int(stub_server):
    stub_server.next_response = served(
        {
            "id": "big/res",
            "type": "context",
            "version": "1.0.0",
            "large_resources": {
                "big.bin": {
                    "presigned_url": "http://store/big", "content_hash": "sha256:00", "content_digest": "sha384:00",
                    "size": 5242880,
                },
            },
        }
    )
    client = Client(registry=f"http://127.0.0.1:{stub_server.server_port}")
    link = client.load_artifact("big/res").large_resources["big.bin"]
    assert isinstance(link["size"], int) and link["size"] == 5242880
    assert json.loads(json.dumps(link))["size"] == 5242880


# Spec: §7.2 (Deprecation members), §4.7.4 — load_artifact and each ok batch
# entry return the registry's deprecated, replaced_by, and deprecation_warning
# members, which sit outside the delivery record, and a mistyped member is
# refused as a member read beyond the record.
def test_load_artifact_returns_deprecation_members(stub_server):
    warning = "version 2.0.0 of finance/run is deprecated; replaced_by finance/run-v2; this load serves version 1.0.0"
    stub_server.next_response = served({
        "id": "finance/run", "type": "prompt", "version": "1.0.0", "content_hash": "sha256:c",
        "replaced_by": "finance/run-v2", "deprecation_warning": warning,
    })
    client = Client(registry=f"http://127.0.0.1:{stub_server.server_port}")
    art = client.load_artifact("finance/run")
    assert (art.deprecated, art.replaced_by, art.deprecation_warning) == (False, "finance/run-v2", warning)

    stub_server.next_response = [
        served({"id": "a", "status": "ok", "version": "2.0.0", "content_hash": "sha256:a",
                "deprecated": True, "deprecation_warning": "artifact is deprecated"}),
    ]
    out = client.load_artifacts(["a"])
    assert out[0].status == "ok"
    assert (out[0].deprecated, out[0].deprecation_warning) == (True, "artifact is deprecated")

    stub_server.next_response = served({
        "id": "finance/run", "type": "prompt", "version": "1.0.0", "content_hash": "sha256:c",
        "deprecated": "yes",
    })
    with pytest.raises(RegistryError):
        client.load_artifact("finance/run")


# Spec: §7.2.2, §8.7 — a Client configured with a client name and a harness
# sends them on every control-plane request.
def test_client_name_and_harness_reach_the_header(stub_server):
    from podium._version import __version__

    client = Client(
        registry=f"http://127.0.0.1:{stub_server.server_port}",
        client_name="acme-evals",
        harness="cursor",
    )
    stub_server.next_response = {"query": "q", "total_matched": 0, "results": []}
    client.search_artifacts("q")
    assert urllib.parse.parse_qs(stub_server.clients[-1]) == {
        "name": ["acme-evals"],
        "version": [__version__],
        "harness": ["cursor"],
    }
