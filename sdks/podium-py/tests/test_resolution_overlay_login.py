"""SDK registry resolution, overlay merge, and login."""

from __future__ import annotations

import http.server
import json
import os
import socket
import threading
import time
import urllib.error
import warnings

import pytest
from conftest import VECTOR_PUBLIC_KEY

from podium import Client, DeviceCodeError, RegistryError
from podium import _config, _overlay


# ---------------------------------------------------------------------------
# from_env resolves the registry from sync.yaml scopes
# and reports config.no_registry when unset everywhere (spec §7.5.2, §13.10).
# ---------------------------------------------------------------------------


def _write(path: str, body: str) -> None:
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "w", encoding="utf-8") as fh:
        fh.write(body)


def test_resolve_registry_env_wins(tmp_path):
    # spec §7.5.2 — PODIUM_REGISTRY beats every sync.yaml scope.
    ws = tmp_path / "ws"
    _write(str(ws / ".podium" / "sync.yaml"), "defaults:\n  registry: https://from-file\n")
    got = _config.resolve_registry("https://from-env", str(ws), str(tmp_path / "home"))
    assert got == "https://from-env"


def test_resolve_registry_scope_precedence(tmp_path):
    # spec §7.5.2 — project-local > project-shared > user-global.
    home = tmp_path / "home"
    ws = tmp_path / "home" / "proj"
    _write(str(home / ".podium" / "sync.yaml"), "defaults:\n  registry: https://global\n")
    _write(str(ws / ".podium" / "sync.yaml"), "defaults:\n  registry: https://shared\n")
    _write(str(ws / ".podium" / "sync.local.yaml"), "defaults:\n  registry: https://local\n")
    assert _config.resolve_registry(None, str(ws), str(home)) == "https://local"

    os.remove(str(ws / ".podium" / "sync.local.yaml"))
    assert _config.resolve_registry(None, str(ws), str(home)) == "https://shared"

    os.remove(str(ws / ".podium" / "sync.yaml"))
    # The empty .podium/ still marks the workspace; falls through to global.
    assert _config.resolve_registry(None, str(ws), str(home)) == "https://global"


def test_resolve_registry_ignores_inline_comment(tmp_path):
    ws = tmp_path / "ws"
    _write(
        str(ws / ".podium" / "sync.yaml"),
        "defaults:\n  registry: https://podium.acme.com   # the prod registry\n  harness: claude-code\n",
    )
    assert _config.resolve_registry(None, str(ws), None) == "https://podium.acme.com"


def test_from_env_reads_sync_yaml(tmp_path, monkeypatch):
    # spec §14.4 — from_env "picks up registry URL from sync.yaml" with no
    # PODIUM_REGISTRY exported.
    home = tmp_path / "home"
    ws = tmp_path / "home" / "proj"
    _write(str(ws / ".podium" / "sync.yaml"), "defaults:\n  registry: http://127.0.0.1:8080\n")
    monkeypatch.delenv("PODIUM_REGISTRY", raising=False)
    monkeypatch.delenv("PODIUM_OVERLAY_PATH", raising=False)
    monkeypatch.setenv("HOME", str(home))
    monkeypatch.chdir(ws)
    client = Client.from_env()
    assert client.registry == "http://127.0.0.1:8080"


def test_from_env_no_registry_raises_config_no_registry(tmp_path, monkeypatch):
    # spec §6.10 / §7.5.2 — unset across all scopes is config.no_registry.
    monkeypatch.delenv("PODIUM_REGISTRY", raising=False)
    monkeypatch.setenv("HOME", str(tmp_path / "empty-home"))
    monkeypatch.chdir(tmp_path)
    with pytest.raises(RegistryError) as exc:
        Client.from_env()
    assert exc.value.code == "config.no_registry"
    assert "podium init" in exc.value.message


# ---------------------------------------------------------------------------
# workspace overlay merge in search_artifacts / load_artifact
# (spec §6.4, §6.4.1).
# ---------------------------------------------------------------------------


def _overlay_artifact(root, art_id: str, *, type_="prompt", desc="", tags=None, body="body"):
    pkg = os.path.join(root, *art_id.split("/"))
    os.makedirs(pkg, exist_ok=True)
    tag_line = f"tags: [{', '.join(tags)}]\n" if tags else ""
    fm = f"---\ntype: {type_}\nversion: 0.1.0\ndescription: {desc}\n{tag_line}---\n{body}\n"
    with open(os.path.join(pkg, "ARTIFACT.md"), "w", encoding="utf-8") as fh:
        fh.write(fm)


class _ArtifactsHandler(http.server.BaseHTTPRequestHandler):
    def log_message(self, *a):  # noqa: D401
        pass

    def do_GET(self):  # noqa: N802
        body = json.dumps(self.server.next_response).encode()  # type: ignore[attr-defined]
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)


@pytest.fixture()
def artifacts_server():
    sock = socket.socket()
    sock.bind(("127.0.0.1", 0))
    port = sock.getsockname()[1]
    sock.close()
    server = http.server.HTTPServer(("127.0.0.1", port), _ArtifactsHandler)
    server.next_response = {}
    t = threading.Thread(target=server.serve_forever, daemon=True)
    t.start()
    yield server
    server.shutdown()


def test_search_artifacts_fuses_overlay(artifacts_server, tmp_path):
    overlay = tmp_path / "overlay"
    _overlay_artifact(str(overlay), "drafts/routing-helper", desc="validate routing numbers")
    artifacts_server.next_response = {
        "query": "routing",
        "total_matched": 1,
        "results": [{"id": "shared/legacy-router", "type": "prompt", "description": "old router"}],
    }
    base = f"http://127.0.0.1:{artifacts_server.server_address[1]}"
    client = Client(registry=base, overlay_path=str(overlay))
    res = client.search_artifacts("routing")
    ids = [r.id for r in res.results]
    assert "drafts/routing-helper" in ids  # overlay hit surfaces
    assert "shared/legacy-router" in ids  # registry hit retained
    assert res.total_matched == 2  # overlay-only id enlarges the count


# Spec: §5, §6.4 (Overlay layer label) — every result the overlay serves
# carries the layer `overlay`, both an overlay-only hit and a hit whose ID the
# registry also returns, whatever the overlay directory is called, and a
# registry-only hit keeps the layer the registry names.
def test_search_artifacts_labels_overlay_hits(artifacts_server, tmp_path):
    overlay = tmp_path / "team"
    _overlay_artifact(str(overlay), "drafts/routing-helper", desc="validate routing numbers")
    _overlay_artifact(str(overlay), "shared/router", desc="local routing draft")
    artifacts_server.next_response = {
        "query": "routing",
        "total_matched": 2,
        "results": [
            {"id": "shared/router", "type": "prompt", "description": "routing", "layer": "team"},
            {"id": "shared/legacy-router", "type": "prompt", "description": "old routing", "layer": "team"},
        ],
    }
    base = f"http://127.0.0.1:{artifacts_server.server_address[1]}"
    res = Client(registry=base, overlay_path=str(overlay)).search_artifacts("routing")
    layers = {r.id: r.layer for r in res.results}
    assert layers == {"drafts/routing-helper": "overlay", "shared/router": "overlay", "shared/legacy-router": "team"}


# Spec: §5, §6.4 (Collisions with registry-side artifacts, Overlay layer
# label) — a registry result whose ID the overlay holds describes the
# overlay's copy, as load_artifact does, whether or not the overlay's text
# matches the query, and a result whose overlay copy fails the type filter is
# dropped.
@pytest.mark.parametrize("overlay_desc", ["an unrelated local draft text", "local budget draft"])
def test_search_artifacts_overlay_copy_replaces_the_registry_result(artifacts_server, tmp_path, overlay_desc):
    overlay = tmp_path / "team"
    _overlay_artifact(str(overlay), "shared/variance", type_="skill", desc=overlay_desc)
    artifacts_server.next_response = {
        "query": "budget",
        "total_matched": 2,
        "results": [
            {"id": "shared/variance", "type": "skill", "version": "1.0.0", "description": "budget helper",
             "layer": "team", "attestation_outcome": {"outcome": "verified"}},
            {"id": "shared/other", "type": "skill", "version": "1.0.0", "description": "budget other", "layer": "team"},
        ],
    }
    base = f"http://127.0.0.1:{artifacts_server.server_address[1]}"
    client = Client(registry=base, overlay_path=str(overlay))
    by_id = {r.id: r for r in client.search_artifacts("budget").results}
    got = by_id["shared/variance"]
    assert (got.layer, got.version, got.description, got.attestation_outcome) == ("overlay", "0.1.0", overlay_desc, None)
    assert by_id["shared/other"].layer == "team"
    assert client.load_artifact("shared/variance").layer == "overlay"
    typed = client.search_artifacts("budget", type="agent")
    assert "shared/variance" not in [r.id for r in typed.results]


# Spec: §7.2 (Attestation outcome of a listed artifact), §6.4 — fusing the
# overlay keeps the outcome the registry serves on a registry hit, and an
# overlay hit carries none.
def test_search_artifacts_fused_keeps_registry_outcome(artifacts_server, tmp_path):
    overlay = tmp_path / "overlay"
    _overlay_artifact(str(overlay), "drafts/routing-helper", desc="validate routing numbers")
    verified = {"outcome": "verified", "evaluated_at": "2026-11-20T10:05:00Z"}
    artifacts_server.next_response = {
        "query": "routing",
        "total_matched": 1,
        "results": [
            {
                "id": "shared/legacy-router",
                "type": "skill",
                "description": "old router",
                "attestation_outcome": verified,
            }
        ],
    }
    base = f"http://127.0.0.1:{artifacts_server.server_address[1]}"
    client = Client(registry=base, overlay_path=str(overlay))
    res = client.search_artifacts("routing")
    by_id = {r.id: r for r in res.results}
    assert by_id["shared/legacy-router"].attestation_outcome == verified
    assert by_id["drafts/routing-helper"].attestation_outcome is None


# the SDK overlay search honors the `scope` prefix filter so a
# scoped query excludes out-of-scope overlay artifacts (spec §6.4).
def test_overlay_search_scope_filters_out_of_scope(tmp_path):
    overlay = tmp_path / "overlay"
    _overlay_artifact(str(overlay), "finance/budget", desc="budget helper")
    _overlay_artifact(str(overlay), "drafts/routing-helper", desc="routing helper")
    index = _overlay.LocalOverlay(str(overlay))

    in_scope = {a.id for a in index.search("helper", scope="finance")}
    assert in_scope == {"finance/budget"}

    # Empty query (browse mode) is scoped too.
    browse = {a.id for a in index.search("", scope="finance")}
    assert browse == {"finance/budget"}

    # No scope leaves both visible.
    all_ids = {a.id for a in index.search("helper")}
    assert all_ids == {"finance/budget", "drafts/routing-helper"}


def test_search_artifacts_scope_excludes_out_of_scope_overlay(artifacts_server, tmp_path):
    overlay = tmp_path / "overlay"
    _overlay_artifact(str(overlay), "finance/budget", desc="quarterly budget")
    _overlay_artifact(str(overlay), "drafts/routing-helper", desc="quarterly routing")
    artifacts_server.next_response = {"query": "quarterly", "total_matched": 0, "results": []}
    base = f"http://127.0.0.1:{artifacts_server.server_address[1]}"
    client = Client(registry=base, overlay_path=str(overlay))

    res = client.search_artifacts("quarterly", scope="finance")
    ids = [r.id for r in res.results]
    assert "finance/budget" in ids
    assert "drafts/routing-helper" not in ids  # out-of-scope overlay hit excluded


def test_search_artifacts_no_overlay_passthrough(artifacts_server, tmp_path, monkeypatch):
    monkeypatch.delenv("PODIUM_OVERLAY_PATH", raising=False)
    monkeypatch.chdir(tmp_path)  # no .podium/overlay/ here
    artifacts_server.next_response = {
        "total_matched": 1,
        "results": [{"id": "a/b", "type": "prompt"}],
    }
    base = f"http://127.0.0.1:{artifacts_server.server_address[1]}"
    client = Client(registry=base)
    res = client.search_artifacts("x")
    assert [r.id for r in res.results] == ["a/b"]


# Spec: §6.4
# Spec: §7.6.3
def test_load_artifact_resolves_overlay_first(tmp_path):
    overlay = tmp_path / "overlay"
    _overlay_artifact(str(overlay), "drafts/my-prompt", desc="draft", body="overlay body")
    # Registry URL is unreachable; an overlay hit must not touch the network.
    # The client resolves always, so a check on the overlay record would refuse
    # it for its missing delivery_hash.
    client = Client(
        registry="http://127.0.0.1:1",
        overlay_path=str(overlay),
        verify_keys=VECTOR_PUBLIC_KEY,
    )
    assert client.verify_signatures == "always"
    art = client.load_artifact("drafts/my-prompt")
    assert art.id == "drafts/my-prompt"
    assert "overlay body" in art.manifest_body
    # Spec: §4.7.10 — no registry served an overlay record, so it carries no
    # delivery attestation and §6.4 exempts it from the delivery check.
    assert (art.delivery_hash, art.delivery_signature) == ("", "")


# Spec: §6.4 — the workspace overlay applies no ingest rule, so an overlay
# ARTIFACT.md that declares a top-level extends: key is served as authored. It
# replaces the registry artifact of the same ID, and no warning is raised.
def test_load_artifact_overlay_extends_key_served_as_authored(artifacts_server, tmp_path):
    authored = (
        "---\ntype: context\nversion: 2.0.0\ndescription: child\n"
        "extends: acme/base@1.0.0\n---\noverlay child body\n"
    )
    overlay = tmp_path / "overlay"
    _write(str(overlay / "team" / "child" / "ARTIFACT.md"), authored)
    # The registry holds a different team/child; the overlay hit replaces it
    # without a request, so the registry record is never served.
    artifacts_server.next_response = {
        "id": "team/child",
        "type": "context",
        "version": "1.0.0",
        "manifest_body": "registry body",
        "frontmatter": "---\ntype: context\nversion: 1.0.0\n---\nregistry body\n",
    }
    base = f"http://127.0.0.1:{artifacts_server.server_address[1]}"
    client = Client(registry=base, overlay_path=str(overlay))
    with warnings.catch_warnings(record=True) as caught:
        warnings.simplefilter("always")
        art = client.load_artifact("team/child")
    assert caught == []
    assert art.id == "team/child"
    assert art.frontmatter == authored
    assert art.version == "2.0.0"
    assert "overlay child body" in art.manifest_body
    assert "registry body" not in art.manifest_body


# Spec: §4.4, §6.4 — the overlay carries the registry-side layers' format, so
# the SDK loader's resource set is every file under the package root,
# dot-prefixed names included, other than the root ARTIFACT.md, a skill's root
# SKILL.md, and the files of a nested package; and discovery skips a
# dot-prefixed directory below the overlay root. The overlay root itself sits
# under .podium/, so the root exemption is exercised here too.
def test_overlay_resource_set_matches_the_registry_walk(tmp_path):
    overlay = tmp_path / ".podium" / "overlay"
    _write(str(overlay / "outer" / "ARTIFACT.md"), "---\ntype: skill\nversion: 0.1.0\n---\nouter\n")
    _write(str(overlay / "outer" / "SKILL.md"), "outer skill body\n")
    _write(str(overlay / "outer" / "notes.md"), "line one\r\nline two\r\n")
    _write(str(overlay / "outer" / ".hidden-note"), "hidden note body\n")
    _write(str(overlay / "outer" / ".tooling" / "config.json"), '{"tool":"config"}\n')
    _write(str(overlay / "outer" / "references" / "SKILL.md"), "reference skill body\n")
    _write(
        str(overlay / "outer" / "inner" / "ARTIFACT.md"),
        "---\ntype: context\nversion: 0.1.0\n---\ninner\n",
    )
    _write(str(overlay / "outer" / "inner" / "data.txt"), "inner data\n")
    _write(
        str(overlay / "outer" / ".nested" / "ARTIFACT.md"),
        "---\ntype: context\nversion: 0.1.0\n---\nnested\n",
    )
    _write(str(overlay / "outer" / ".nested" / "note.txt"), "nested note\n")

    index = _overlay.LocalOverlay(str(overlay))

    assert set(index.artifacts) == {"outer", "outer/inner"}
    assert set(index.artifacts["outer"].resources) == {
        "notes.md",
        ".hidden-note",
        ".tooling/config.json",
        "references/SKILL.md",
        ".nested/ARTIFACT.md",
        ".nested/note.txt",
    }
    assert set(index.artifacts["outer/inner"].resources) == {"data.txt"}


def _skill_md(metadata: str = "") -> str:
    """Return a SKILL.md with an optional metadata block."""
    return (
        "---\nname: greet\ndescription: Greet the user politely.\n"
        f"{metadata}---\nGreet the user by name.\n"
    )


# The §4.3.4 synthesized documents, copied from the spec rather than built by
# the SDK helper.
_SYNTHESIZED_AUTO = (
    "---\ntype: skill\nversion: 0.0.0-auto.0\n---\n"
    "<!-- Synthesized by Podium: this skill has no ARTIFACT.md. -->\n"
)
_SYNTHESIZED_100 = (
    "---\ntype: skill\nversion: 1.0.0\n---\n"
    "<!-- Synthesized by Podium: this skill has no ARTIFACT.md. -->\n"
)


# Spec: §4.3.4, §6.4 — a SKILL.md-only overlay package loads as a skill whose
# frontmatter is the synthesized document for its resolved version, and whose
# manifest_body is the SKILL.md body rather than the document's pointer
# comment. A sequence or a mapping under a metadata key keeps its bytes in
# skill_raw and is not read, and one under version declares no usable
# version.
@pytest.mark.parametrize(
    ("metadata", "version", "doc"),
    [
        ("", "0.0.0-auto.0", _SYNTHESIZED_AUTO),
        ('metadata:\n  version: "1.0.0"\n', "1.0.0", _SYNTHESIZED_100),
        ("metadata:\n  version: 1.0.0\n", "1.0.0", _SYNTHESIZED_100),
        ('metadata:\n  version: "1.0"\n', "0.0.0-auto.0", _SYNTHESIZED_AUTO),
        (
            "metadata:\n  build:\n    version: 9.9.9\n  owner: alice\n",
            "0.0.0-auto.0",
            _SYNTHESIZED_AUTO,
        ),
        ("metadata:\n  owner: alice\nversion: 3.0.0\n", "0.0.0-auto.0", _SYNTHESIZED_AUTO),
        ("compatibility:\n  version: 4.0.0\n", "0.0.0-auto.0", _SYNTHESIZED_AUTO),
        ('metadata: {version: "1.0.0"}\n', "1.0.0", _SYNTHESIZED_100),
        (
            'metadata: {owner: "alice, bob", version: 1.0.0} # pinned\n',
            "1.0.0",
            _SYNTHESIZED_100,
        ),
        ('metadata: {note: "say \\"hi\\", bob", version: 1.0.0}\n', "1.0.0", _SYNTHESIZED_100),
        ('metadata: {version: "1.0"}\n', "0.0.0-auto.0", _SYNTHESIZED_AUTO),
        ("metadata: # build info\n  version: 1.0.0\n", "1.0.0", _SYNTHESIZED_100),
        (
            'metadata:\n  requires:\n    bins: ["lark-cli"]\n  version: "1.0.0"\n',
            "1.0.0",
            _SYNTHESIZED_100,
        ),
        (
            'metadata: {"openclaw": {"requires": {"bins": ["uv"]}}, "version": "1.0.0"}\n',
            "1.0.0",
            _SYNTHESIZED_100,
        ),
        (
            "metadata:\n  version:\n    major: 1\n  credits:\n    - alice\n",
            "0.0.0-auto.0",
            _SYNTHESIZED_AUTO,
        ),
        ("metadata:\n  version: [1, 0, 0]\n", "0.0.0-auto.0", _SYNTHESIZED_AUTO),
        ("metadata: {version: {major: 1}}\n", "0.0.0-auto.0", _SYNTHESIZED_AUTO),
    ],
    ids=[
        "no-metadata",
        "quoted",
        "unquoted",
        "non-semver",
        "nested-deeper",
        "top-level-after",
        "other-mapping",
        "flow-form",
        "flow-form-quoted-comma",
        "flow-form-escaped-quote",
        "flow-form-non-semver",
        "commented-metadata-line",
        "nested-mapping-beside-version",
        "flow-form-nested-mapping-beside-version",
        "mapping-under-version",
        "sequence-under-version",
        "flow-form-mapping-under-version",
    ],
)
def test_overlay_loads_a_skill_md_only_package(tmp_path, metadata, version, doc):
    overlay = tmp_path / "overlay"
    _write(str(overlay / "team" / "greet" / "SKILL.md"), _skill_md(metadata))
    index = _overlay.LocalOverlay(str(overlay))
    rec = index.get("team/greet")
    assert rec is not None
    assert (rec.type, rec.version) == ("skill", version)
    assert rec.frontmatter == doc
    assert rec.skill_raw == _skill_md(metadata)
    assert rec.resources == {}

    client = Client(registry="http://127.0.0.1:1", overlay_path=str(overlay))
    art = client.load_artifact("team/greet")
    assert (art.type, art.version) == ("skill", version)
    assert art.frontmatter == doc
    assert art.manifest_body == "Greet the user by name."
    assert "Synthesized by Podium" not in art.manifest_body


# Spec: §4.3.4 — only a single-line flow mapping that closes on its line, with
# at most a comment after the closing brace, yields entries; a nested
# mapping's commas stay inside its entry.
@pytest.mark.parametrize(
    ("val", "entries"),
    [
        ("{version: 1.0.0}", ["version: 1.0.0"]),
        ("{build: {a: 1, b: 2}, version: 1.0.0}", ["build: {a: 1, b: 2}", " version: 1.0.0"]),
        ("{version: 1.0.0", None),
        ("{version: 1.0.0} trailing", None),
        ("none", None),
    ],
    ids=["single", "nested", "unclosed", "trailing-text", "scalar"],
)
def test_flow_mapping_entries(val, entries):
    assert _overlay._flow_mapping_entries(val) == entries


# Spec: §4.3.4, §6.4 — the ARTIFACT.md version wins, a major.minor.patch
# metadata.version fills an ARTIFACT.md without one, and a skill with no
# usable version reports 0.0.0-auto.0. The authored ARTIFACT.md is served
# as-is.
@pytest.mark.parametrize(
    ("art_version", "metadata", "version"),
    [
        ("", "metadata:\n  version: 2.1.0\n", "2.1.0"),
        ("version: 2.1.0\n", "metadata:\n  version: 2.1.0\n", "2.1.0"),
        ("version: 3.0.0\n", "", "3.0.0"),
        ("", "", "0.0.0-auto.0"),
        ("", 'metadata:\n  version: "1.0"\n', "0.0.0-auto.0"),
    ],
    ids=["metadata-fills", "both-equal", "artifact-wins", "neither", "non-semver"],
)
def test_overlay_resolves_a_both_files_skill_version(tmp_path, art_version, metadata, version):
    overlay = tmp_path / "overlay"
    authored = f"---\ntype: skill\n{art_version}tags: [greeting]\n---\n<!-- overlay -->\n"
    _write(str(overlay / "team" / "greet" / "ARTIFACT.md"), authored)
    _write(str(overlay / "team" / "greet" / "SKILL.md"), _skill_md(metadata))
    rec = _overlay.LocalOverlay(str(overlay)).get("team/greet")
    assert rec is not None
    assert (rec.type, rec.version) == ("skill", version)
    assert rec.frontmatter == authored
    assert rec.tags == ["greeting"]
    assert rec.skill_raw == _skill_md(metadata)


# Spec: §4.2, §4.4, §6.4 — a SKILL.md below a package's root stays a bundled
# resource: a plain skill with a nested SKILL.md is one package, and so is a
# non-skill ARTIFACT.md package beside a root SKILL.md.
def test_overlay_keeps_nested_and_non_skill_skill_md_as_resources(tmp_path):
    overlay = tmp_path / "overlay"
    _write(str(overlay / "team" / "greet" / "SKILL.md"), _skill_md())
    _write(str(overlay / "team" / "greet" / "references" / "SKILL.md"), _skill_md())
    _write(str(overlay / "team" / "greet" / "references" / "guide.md"), "guide\n")
    _write(
        str(overlay / "team" / "notes" / "ARTIFACT.md"),
        "---\ntype: context\nversion: 1.0.0\n---\nnotes\n",
    )
    _write(str(overlay / "team" / "notes" / "SKILL.md"), _skill_md())
    index = _overlay.LocalOverlay(str(overlay))
    assert set(index.artifacts) == {"team/greet", "team/notes"}
    assert set(index.artifacts["team/greet"].resources) == {
        "references/SKILL.md",
        "references/guide.md",
    }
    notes = index.artifacts["team/notes"]
    assert (notes.type, notes.version, notes.skill_raw) == ("context", "1.0.0", "")
    assert set(notes.resources) == {"SKILL.md"}


# Spec: §4.2, §4.4, §6.4 — manifest detection follows a symbolic link, as
# filesystem.PackageManifests does with fs.Stat: a SKILL.md linked to a shared
# regular file makes a plain skill, a linked nested ARTIFACT.md bounds the
# enclosing package, and a dangling SKILL.md link reads as absent.
def test_overlay_follows_symlinked_manifests_and_ignores_dangling(tmp_path):
    overlay = tmp_path / "overlay"
    shared = tmp_path / "shared"
    _write(str(shared / "SKILL.md"), _skill_md())
    _write(str(shared / "ARTIFACT.md"), "---\ntype: context\nversion: 1.0.0\n---\nnested\n")
    greet = overlay / "team" / "greet"
    _write(str(greet / "scripts" / "run.sh"), "echo hi\n")
    _write(str(greet / "nested" / "notes.md"), "notes\n")
    _write(str(overlay / "team" / "broken" / "readme.md"), "readme\n")
    os.symlink(shared / "SKILL.md", greet / "SKILL.md")
    os.symlink(shared / "ARTIFACT.md", greet / "nested" / "ARTIFACT.md")
    os.symlink(shared / "missing.md", overlay / "team" / "broken" / "SKILL.md")
    index = _overlay.LocalOverlay(str(overlay))
    assert set(index.artifacts) == {"team/greet", "team/greet/nested"}
    rec = index.artifacts["team/greet"]
    assert (rec.type, rec.skill_raw) == ("skill", _skill_md())
    assert set(rec.resources) == {"scripts/run.sh"}
    assert index.artifacts["team/greet/nested"].type == "context"


# Spec: §4.3.4, §6.4 — a plain skill's description comes from SKILL.md, and
# overlay search ranks the skill by it.
def test_overlay_finds_a_skill_md_only_package_by_description(tmp_path):
    overlay = tmp_path / "overlay"
    _write(str(overlay / "team" / "greet" / "SKILL.md"), _skill_md())
    _overlay_artifact(str(overlay), "team/other", desc="unrelated helper")
    index = _overlay.LocalOverlay(str(overlay))
    assert index.artifacts["team/greet"].description == "Greet the user politely."
    assert [a.id for a in index.search("politely")] == ["team/greet"]
    assert [a.id for a in index.search("", type_filter="skill")] == ["team/greet"]


# Spec: §6.4, §4.3.4 — a plain skill's metadata.tags in the readable form
# reaches the overlay tag filter and the search descriptor.
def test_overlay_filters_a_skill_md_only_package_by_metadata_tags(artifacts_server, tmp_path):
    overlay = tmp_path / "overlay"
    _write(str(overlay / "team" / "greet" / "SKILL.md"), _skill_md('metadata:\n  tags: "finance, close"\n'))
    _overlay_artifact(str(overlay), "team/other", desc="unrelated helper")
    artifacts_server.next_response = {"total_matched": 0, "results": []}
    base = f"http://127.0.0.1:{artifacts_server.server_address[1]}"
    res = Client(registry=base, overlay_path=str(overlay)).search_artifacts("", tags=["close"])
    assert [(r.id, r.tags) for r in res.results] == [("team/greet", ["finance", "close"])]


# Spec: §6.4, §4.3.4 — the overlay takes no tag from SKILL.md metadata for a
# skill that has an ARTIFACT.md, so a both-files skill whose ARTIFACT.md states
# no tags has none.
def test_overlay_takes_no_metadata_tags_for_a_both_files_skill(artifacts_server, tmp_path):
    overlay = tmp_path / "overlay"
    _write(
        str(overlay / "team" / "greet" / "ARTIFACT.md"),
        "---\ntype: skill\nversion: 1.0.0\n---\n<!-- overlay -->\n",
    )
    _write(str(overlay / "team" / "greet" / "SKILL.md"), _skill_md('metadata:\n  tags: "a, b"\n'))
    assert _overlay.LocalOverlay(str(overlay)).artifacts["team/greet"].tags == []
    artifacts_server.next_response = {"total_matched": 0, "results": []}
    base = f"http://127.0.0.1:{artifacts_server.server_address[1]}"
    res = Client(registry=base, overlay_path=str(overlay)).search_artifacts("", tags=["a"])
    assert "team/greet" not in [r.id for r in res.results]


# Spec: §6.4, §4.3.4 — the overlay reads a plain skill's SKILL.md with its line
# ends unchanged, so skill_raw and the materialized SKILL.md keep CR LF.
def test_overlay_plain_skill_keeps_crlf_skill_raw(tmp_path):
    overlay = tmp_path / "overlay"
    raw = _skill_md('metadata:\n  version: "1.0.0"\n').replace("\n", "\r\n").encode("utf-8")
    pkg = overlay / "team" / "greet"
    pkg.mkdir(parents=True)
    (pkg / "SKILL.md").write_bytes(raw)
    rec = _overlay.LocalOverlay(str(overlay)).artifacts["team/greet"]
    assert rec.skill_raw == raw.decode("utf-8")

    client = Client(registry="http://127.0.0.1:1", overlay_path=str(overlay))
    out = tmp_path / "out"
    client.load_artifact("team/greet").materialize(to=str(out))
    assert (out / "team" / "greet" / "SKILL.md").read_bytes() == raw


def test_overlay_path_cwd_fallback(tmp_path, monkeypatch):
    # spec §6.4 step 3 — <CWD>/.podium/overlay/ fallback when no env/explicit.
    monkeypatch.delenv("PODIUM_OVERLAY_PATH", raising=False)
    monkeypatch.chdir(tmp_path)
    os.makedirs(tmp_path / ".podium" / "overlay")
    client = Client(registry="http://127.0.0.1:1")
    assert client.overlay_path == os.path.join(str(tmp_path), ".podium", "overlay")


def test_rrf_fuse_orders_by_reciprocal_rank():
    fused = _overlay.rrf_fuse([["a", "b"], ["b", "c"]])
    # b appears in both lists, so it outranks a and c.
    assert max(fused, key=fused.get) == "b"



# ---------------------------------------------------------------------------
# The device-code login pair (start_login / finish_login) and login(), which
# composes it, against a stub IdP (spec §6.3, §7.7).
# ---------------------------------------------------------------------------

_DEVICE_CODE = "dev-123"
_USER_CODE = "WXYZ-1234"
_VERIFICATION_URI = "https://idp.example.com/activate"
_COMPLETE_URI = "https://idp.example.com/activate?code=WXYZ-1234"
_ACCESS_TOKEN = "tok-abc"
_REFRESH_TOKEN = "ref-xyz"

# Scripted /token replies by name. "ok" is the only success.
_TOKEN_REPLIES: dict[str, tuple[int, dict[str, str]]] = {
    "pending": (400, {"error": "authorization_pending"}),
    "slow_down": (400, {"error": "slow_down"}),
    "expired_token": (400, {"error": "expired_token"}),
    "access_denied": (400, {"error": "access_denied"}),
    "unknown": (400, {"error": "server_meltdown"}),
    "ok": (
        200,
        {
            "access_token": _ACCESS_TOKEN,
            "refresh_token": _REFRESH_TOKEN,
            "id_token": "",
            "token_type": "Bearer",
        },
    ),
}


class _OAuthHandler(http.server.BaseHTTPRequestHandler):
    """Stub IdP and registry whose replies a test scripts on the server.

    ``discovery_mode`` is ``ok``, ``404``, or ``no_device``. ``device_mode`` is
    ``ok``, ``404`` (non-JSON body), ``non_json`` (200 with a non-JSON body),
    or ``no_device_code``. ``token_script`` lists the /token replies in order,
    and its last entry repeats once the list is exhausted.
    """

    def log_message(self, *a):
        pass

    def _send_raw(self, body: bytes, status: int, content_type: str) -> None:
        self.send_response(status)
        self.send_header("Content-Type", content_type)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def _send(self, obj, status=200):
        self._send_raw(json.dumps(obj).encode(), status, "application/json")

    def _record(self, body: str) -> None:
        auth = self.headers.get("Authorization", "")
        self.server.requests.append(f"{self.command} {self.path} {auth} {body}")  # type: ignore[attr-defined]

    def do_GET(self):  # noqa: N802
        self._record("")
        srv = self.server
        if self.path == "/.well-known/oauth-authorization-server":
            if srv.discovery_mode == "404":  # type: ignore[attr-defined]
                self._send_raw(b"not found", 404, "text/plain")
                return
            base = f"http://127.0.0.1:{srv.server_address[1]}"
            meta = {"token_endpoint": base + "/token"}
            if srv.discovery_mode != "no_device":  # type: ignore[attr-defined]
                meta["device_authorization_endpoint"] = base + "/device"
            self._send(meta)
            return
        # Authenticated catalog call: record whether a Bearer arrived.
        srv.last_auth = self.headers.get("Authorization", "")  # type: ignore[attr-defined]
        self._send({"total_matched": 0, "results": []})

    def do_POST(self):  # noqa: N802
        length = int(self.headers.get("Content-Length", "0"))
        self._record(self.rfile.read(length).decode())
        if self.path == "/device":
            self._device()
            return
        if self.path in ("/token", "/oauth2/token"):
            self._token()
            return
        self._send({"error": "not_found"}, status=404)

    def _device(self) -> None:
        srv = self.server
        mode = srv.device_mode  # type: ignore[attr-defined]
        if mode == "404":
            self._send_raw(b"no such endpoint", 404, "text/plain")
            return
        if mode == "non_json":
            self._send_raw(b"<html>ok</html>", 200, "text/html")
            return
        body = {
            "user_code": _USER_CODE,
            "verification_uri": _VERIFICATION_URI,
            "interval": srv.interval,  # type: ignore[attr-defined]
            "expires_in": srv.expires_in,  # type: ignore[attr-defined]
        }
        if mode != "no_device_code":
            body["device_code"] = _DEVICE_CODE
        if srv.complete_uri:  # type: ignore[attr-defined]
            body["verification_uri_complete"] = srv.complete_uri  # type: ignore[attr-defined]
        self._send(body)

    def _token(self) -> None:
        srv = self.server
        script = srv.token_script  # type: ignore[attr-defined]
        name = script[min(srv.token_polls, len(script) - 1)]  # type: ignore[attr-defined]
        srv.token_polls += 1  # type: ignore[attr-defined]
        status, body = _TOKEN_REPLIES[name]
        self._send(body, status=status)


@pytest.fixture()
def no_oauth_env(monkeypatch):
    # An operator shell's PODIUM_OAUTH_* must not redirect the stub flow to a
    # real IdP.
    for name in (
        "PODIUM_OAUTH_CLIENT_ID",
        "PODIUM_OAUTH_AUDIENCE",
        "PODIUM_OAUTH_AUTHORIZATION_ENDPOINT",
        "PODIUM_OAUTH_TOKEN_URL",
    ):
        monkeypatch.delenv(name, raising=False)


def _free_port() -> int:
    sock = socket.socket()
    sock.bind(("127.0.0.1", 0))
    port = sock.getsockname()[1]
    sock.close()
    return port


@pytest.fixture()
def oauth_server(no_oauth_env):
    # Requesting no_oauth_env here applies it to every device-flow test.
    server = http.server.HTTPServer(("127.0.0.1", _free_port()), _OAuthHandler)
    server.token_polls = 0
    server.token_script = ["pending", "ok"]
    server.discovery_mode = "ok"
    server.device_mode = "ok"
    server.complete_uri = ""
    server.interval = 0
    server.expires_in = 600
    server.last_auth = ""
    server.requests = []
    t = threading.Thread(target=server.serve_forever, daemon=True)
    t.start()
    yield server
    server.shutdown()


def _base(server) -> str:
    return f"http://127.0.0.1:{server.server_address[1]}"


class _FakeClock:
    """A mutable clock with a sleep that advances it and records each wait.

    ``step`` fixes how far each wait advances the clock, which keeps a loop
    that the fixture's interval of 0 would otherwise spin in place moving.
    ``on_wait`` runs after each recorded wait with the wait count.
    """

    def __init__(self, step: float | None = None, on_wait=None) -> None:
        self.now = 1000.0
        self.waits: list[float] = []
        self._step = step
        self._on_wait = on_wait

    def __call__(self) -> float:
        return self.now

    def sleep(self, seconds: float) -> None:
        self.waits.append(seconds)
        self.now += seconds if self._step is None else self._step
        if self._on_wait is not None:
            self._on_wait(len(self.waits))


def _start(server, clock: _FakeClock | None = None):
    client = Client(registry=_base(server))
    pending = client.start_login(clock=clock) if clock else client.start_login()
    return client, pending


# Spec: §6.3
def test_start_login_returns_handle_silently(oauth_server, capsys):
    oauth_server.complete_uri = _COMPLETE_URI
    _, pending = _start(oauth_server)
    assert pending.verification_uri == _VERIFICATION_URI
    assert pending.verification_uri_complete == _COMPLETE_URI
    assert pending.user_code == _USER_CODE
    assert pending.expires_in == 600
    assert pending.interval == 0
    assert capsys.readouterr().err == ""
    assert oauth_server.token_polls == 0
    assert "device_code" not in repr(pending)
    assert _DEVICE_CODE not in repr(pending)


# Spec: §6.3
def test_start_login_complete_uri_absent_is_none(oauth_server):
    _, pending = _start(oauth_server)
    assert pending.verification_uri_complete is None


# Spec: §6.3
def test_finish_login_installs_token(oauth_server):
    client, pending = _start(oauth_server)
    tokens = client.finish_login(pending, timeout=10.0)
    assert tokens.access_token == _ACCESS_TOKEN
    assert client.token == tokens.access_token
    assert tokens.refresh_token == _REFRESH_TOKEN
    client.search_artifacts("anything")
    assert oauth_server.last_auth == f"Bearer {_ACCESS_TOKEN}"
    # The SDK neither refreshes nor otherwise sends the refresh token.
    assert not any(_REFRESH_TOKEN in r for r in oauth_server.requests)


# Spec: §6.3
def test_finish_login_slow_down_grows_interval(oauth_server):
    oauth_server.token_script = ["slow_down", "ok"]
    clock = _FakeClock()
    client, pending = _start(oauth_server, clock)
    client.finish_login(pending, sleep=clock.sleep)
    assert clock.waits == [0, 5]


# Spec: §6.3
def test_finish_login_denied(oauth_server):
    oauth_server.token_script = ["access_denied"]
    client, pending = _start(oauth_server)
    with pytest.raises(DeviceCodeError) as err:
        client.finish_login(pending)
    assert err.value.reason == "denied"
    assert client.token == ""


# Spec: §6.3
def test_finish_login_idp_expired_token(oauth_server):
    oauth_server.token_script = ["expired_token"]
    client, pending = _start(oauth_server)
    with pytest.raises(DeviceCodeError) as err:
        client.finish_login(pending)
    assert err.value.reason == "expired"


# Spec: §6.3
def test_finish_login_after_local_expiry_sends_nothing(oauth_server):
    clock = _FakeClock()
    client, pending = _start(oauth_server, clock)
    clock.now += pending.expires_in + 1
    with pytest.raises(DeviceCodeError) as err:
        client.finish_login(pending, sleep=clock.sleep)
    assert err.value.reason == "expired"
    assert oauth_server.token_polls == 0


# Spec: §6.3
def test_finish_login_expires_in_loop_before_timeout(oauth_server):
    oauth_server.expires_in = 30
    oauth_server.token_script = ["pending"]
    clock = _FakeClock(step=10)
    client, pending = _start(oauth_server, clock)
    with pytest.raises(DeviceCodeError) as err:
        client.finish_login(pending, timeout=600, sleep=clock.sleep)
    assert err.value.reason == "expired"
    assert oauth_server.token_polls >= 1


# Spec: §6.3
def test_finish_login_timeout_runs_from_finish_call(oauth_server):
    oauth_server.token_script = ["pending"]
    clock = _FakeClock(step=10)
    client, pending = _start(oauth_server, clock)
    clock.now += 100
    with pytest.raises(DeviceCodeError) as err:
        client.finish_login(pending, timeout=50, sleep=clock.sleep)
    # A timeout measured from the start call would end before any request.
    assert oauth_server.token_polls >= 1
    assert err.value.reason == "timeout"


# Spec: §6.3
def test_finish_login_cancel_before_call(oauth_server):
    client, pending = _start(oauth_server)
    cancel = threading.Event()
    cancel.set()
    with pytest.raises(DeviceCodeError) as err:
        client.finish_login(pending, cancel=cancel)
    assert err.value.reason == "cancelled"
    assert oauth_server.token_polls == 0
    with pytest.raises(DeviceCodeError) as again:
        client.finish_login(pending)
    assert again.value.reason == "consumed"


# Spec: §6.3
def test_finish_login_cancel_between_polls(oauth_server):
    oauth_server.token_script = ["pending"]
    cancel = threading.Event()

    def on_wait(count: int) -> None:
        if count == 2:
            cancel.set()

    clock = _FakeClock(step=1, on_wait=on_wait)
    client, pending = _start(oauth_server, clock)
    with pytest.raises(DeviceCodeError) as err:
        client.finish_login(pending, cancel=cancel, sleep=clock.sleep)
    assert err.value.reason == "cancelled"
    assert oauth_server.token_polls == 1


# Spec: §6.3
def test_finish_login_cancel_wait_real_thread(oauth_server):
    # No injected sleep: the wait is the cancel event's own wait, which
    # returns when another thread sets it.
    oauth_server.interval = 1
    oauth_server.token_script = ["pending"]
    client, pending = _start(oauth_server)
    cancel = threading.Event()
    timer = threading.Timer(0.2, cancel.set)
    timer.start()
    try:
        with pytest.raises(DeviceCodeError) as err:
            client.finish_login(pending, timeout=30, cancel=cancel)
    finally:
        timer.cancel()
    assert err.value.reason == "cancelled"


# Spec: §6.3
def test_finish_login_concurrent_single_winner(oauth_server):
    oauth_server.token_script = ["ok"]
    client, pending = _start(oauth_server)
    barrier = threading.Barrier(2)
    results: list[object] = []
    lock = threading.Lock()

    def finish() -> None:
        barrier.wait()
        try:
            outcome: object = client.finish_login(pending, timeout=10.0)
        except DeviceCodeError as exc:
            outcome = exc
        with lock:
            results.append(outcome)

    threads = [threading.Thread(target=finish) for _ in range(2)]
    for t in threads:
        t.start()
    for t in threads:
        t.join(timeout=10)
    errors = [r for r in results if isinstance(r, DeviceCodeError)]
    tokens = [r for r in results if not isinstance(r, DeviceCodeError)]
    assert len(tokens) == 1
    assert [e.reason for e in errors] == ["consumed"]
    assert oauth_server.token_polls == 1


# Spec: §6.3
def test_finish_login_reuse_after_failure(oauth_server):
    oauth_server.token_script = ["access_denied"]
    client, pending = _start(oauth_server)
    with pytest.raises(DeviceCodeError):
        client.finish_login(pending)
    polls = oauth_server.token_polls
    with pytest.raises(DeviceCodeError) as err:
        client.finish_login(pending)
    assert err.value.reason == "consumed"
    assert oauth_server.token_polls == polls


@pytest.mark.parametrize(
    ("discovery_mode", "device_mode", "http_cause"),
    [
        ("404", "ok", True),
        ("no_device", "ok", False),
        ("ok", "404", True),
        ("ok", "no_device_code", False),
    ],
)
# Spec: §6.3
def test_start_login_failed_reasons(oauth_server, discovery_mode, device_mode, http_cause):
    oauth_server.discovery_mode = discovery_mode
    oauth_server.device_mode = device_mode
    client = Client(registry=_base(oauth_server))
    with pytest.raises(DeviceCodeError) as err:
        client.start_login()
    assert err.value.reason == "failed"
    if http_cause:
        assert isinstance(err.value.__cause__, urllib.error.HTTPError)


# Spec: §6.3
def test_finish_login_unknown_error_is_failed(oauth_server):
    oauth_server.token_script = ["unknown"]
    client, pending = _start(oauth_server)
    with pytest.raises(DeviceCodeError) as err:
        client.finish_login(pending)
    assert err.value.reason == "failed"


# Spec: §6.3
def test_login_composes_pair(oauth_server, monkeypatch, capsys):
    from podium import client as client_mod

    opened: list[str] = []
    monkeypatch.setattr(client_mod, "_open_browser", opened.append)
    client = Client(registry=_base(oauth_server))
    tokens = client.login(open_browser=True, timeout=10.0)
    assert tokens.access_token == _ACCESS_TOKEN
    assert client.token == _ACCESS_TOKEN
    client.search_artifacts("anything")
    assert oauth_server.last_auth == f"Bearer {_ACCESS_TOKEN}"
    err = capsys.readouterr().err
    assert f"Visit: {_VERIFICATION_URI}" in err
    assert f"User code: {_USER_CODE}" in err
    # The IdP omitted the complete URI, so no browser opens.
    assert opened == []


# Spec: §6.3
def test_login_opens_complete_uri_with_explicit_endpoints(oauth_server, monkeypatch):
    from podium import client as client_mod

    oauth_server.complete_uri = _COMPLETE_URI
    opened: list[str] = []
    monkeypatch.setattr(client_mod, "_open_browser", opened.append)
    base = _base(oauth_server)
    # The registry URL is unreachable, so the explicit endpoints must be used.
    client = Client(registry="http://127.0.0.1:1")
    tokens = client.login(
        open_browser=True,
        timeout=10.0,
        device_authorization_endpoint=base + "/device",
        token_endpoint=base + "/token",
    )
    assert tokens.access_token == _ACCESS_TOKEN
    assert opened == [_COMPLETE_URI]


# Spec: §6.3
def test_login_expired_before_timeout(oauth_server):
    oauth_server.expires_in = 0.2
    oauth_server.token_script = ["pending"]
    client = Client(registry=_base(oauth_server))
    with pytest.raises(DeviceCodeError) as err:
        client.login(timeout=10.0, sleep=lambda _s: time.sleep(0.05))
    assert err.value.reason == "expired"
    assert str(err.value) == "device code expired before the flow completed"


# Spec: §6.3 / §7.7 — polling is bounded; an IdP that never completes must not
# block forever.
def test_login_times_out_when_always_pending(oauth_server):
    oauth_server.token_script = ["pending"]
    client = Client(registry=_base(oauth_server))
    with pytest.raises(DeviceCodeError) as err:
        client.login(timeout=0.5, sleep=lambda _s: time.sleep(0.05))
    assert err.value.reason == "timeout"


# Spec: §6.3 / §7.7 — with no token endpoint configured or discovered, the
# registry's /oauth2/token is the fallback.
def test_start_login_token_endpoint_falls_back_to_registry(oauth_server):
    base = _base(oauth_server)
    client = Client(registry=base)
    pending = client.start_login(device_authorization_endpoint=base + "/device")
    client.finish_login(pending, timeout=10.0)
    assert any(r.startswith("POST /oauth2/token ") for r in oauth_server.requests)


# Spec: §6.3
def test_import_surface():
    import podium
    from podium import DeviceCodeError as _E, PendingLogin as _P, Tokens as _T

    assert (_E, _P, _T) == (podium.DeviceCodeError, podium.PendingLogin, podium.Tokens)
    assert not hasattr(podium, "DeviceCodeRequired")


# Spec: §6.3
def test_finish_login_unreachable_token_endpoint_is_failed(oauth_server):
    client = Client(registry=_base(oauth_server))
    pending = client.start_login(token_endpoint=f"http://127.0.0.1:{_free_port()}/token")
    with pytest.raises(DeviceCodeError) as err:
        client.finish_login(pending, timeout=10.0)
    assert err.value.reason == "failed"
    assert isinstance(err.value.__cause__, (urllib.error.URLError, OSError))


# Spec: §6.3
def test_start_login_device_non_json_200_is_failed(oauth_server):
    oauth_server.device_mode = "non_json"
    client = Client(registry=_base(oauth_server))
    with pytest.raises(DeviceCodeError) as err:
        client.start_login()
    assert err.value.reason == "failed"
    assert isinstance(err.value.__cause__, json.JSONDecodeError)
