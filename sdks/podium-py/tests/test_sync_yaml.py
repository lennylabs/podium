"""The defaults.attestation block of a sync.yaml, read as Go reads it.

The scenarios mirror ``internal/testharness/policyscenarios`` (the table that
podium sync and podium-mcp both check), for the files a podium-py client
reads, and the forms of review round 1 of #273, each of which Go
(``pkg/sync.ReadAttestationBlock``) reads as ``require`` or refuses.
"""

from __future__ import annotations

import json
import os
import pathlib

import pytest
from attest_helpers import SigningKey, key_policy_text

from podium import RegistryError
from podium import _attest_config as acfg
from podium import _sync_yaml as sy


def _read(tmp_path, text: str | bytes, user: bool = False):
    p = tmp_path / "sync.yaml"
    (p.write_bytes if isinstance(text, bytes) else p.write_text)(text)
    return sy.read_attestation_block(str(p), user=user)


# Spec: §7.5.2 (defaults.attestation)
@pytest.mark.parametrize(
    "text",
    [
        "defaults:\n  attestation:\n    policy: require\n",
        "defaults: {attestation: {policy: require}}\n",
        "\ufeffdefaults:\n  attestation:\n    policy: require\n",
        '"defaults":\n  attestation:\n    policy: require\n',
        "base: &b\n  attestation:\n    policy: require\ndefaults: *b\n",
        "base: &b\n  attestation:\n    policy: require\ndefaults:\n  <<: *b\n",
        '{"defaults": {"attestation": {"policy": "require"}}}\n',
        "<<: {defaults: {attestation: {policy: require}}}\n",
        "defaults:\n  <<: [{attestation: {policy: require}}, {attestation: {policy: warn}}]\n",
        "defaults:\n  attestation: &a\n    policy: require\nprofiles:\n  p: {x: *a}\n",
    ],
)
def test_forms_go_reads_as_require(tmp_path, text):
    b = _read(tmp_path, text.encode("utf-8"))
    assert b is not None and b.get("policy") == "require"


# Spec: §7.5.2 (defaults.attestation)
@pytest.mark.parametrize(
    "text",
    [
        "defaults:\n  attestation:\n    policy: none\n      require\n",
        "defaults:\n  attestation: require\n",
        "defaults:\n  attestation:\n    policy: require\n    policy: warn\n",
        "defaults:\n  attestation:\n    polcy: require\n",
        "defaults:\n  attestation:\n    pin_signers: maybe\n",
        "defaults:\n  attestation:\n    pin_signers: yes\n",
        "defaults:\n  attestation:\n    policy: true\n",
        "defaults:\n  attestation:\n    policy: 1.5\n",
        "defaults:\n  attestation:\n    policy: !custom require\n",
        "defaults:\n  attestation:\n    policy: \"re\\qquire\"\n",
        "defaults:\n  attestation:\n    policy: 'require\n",
        "defaults:\n  attestation:\n    layer_roots: x\n",
        "defaults:\n  attestation:\n    layer_roots:\n      a: true\n",
        "defaults:\n  attestation:\n    layer_roots: {a: x, a: y}\n",
        "defaults:\n  attestation:\n    layer_roots: {team: '../x'}\n",
        "defaults:\n  attestation:\n    layer_roots: {team: 'a b'}\n",
        "defaults:\n  attestation:\n    overlay: sometimes\n",
        "defaults:\n  attestation:\n    root_max_age: forever\n",
        "defaults:\n  x: 1\ndefaults:\n  y: 2\n",
        "defaults:\n  attestation:\n      policy: warn\n    overlay: deny\n",
        "defaults:\n  attestation:\n    policy: none\n  attestation:\n    policy: warn\n",
        "defaults:\n\tattestation:\n",
        "defaults:\n  <<: {attestation: {policy: none}}\n  <<: {attestation: {policy: require}}\n",
        "profiles:\n  p:\n    x: {k: 1, k: 2}\ndefaults:\n  attestation: {policy: warn}\n",
        "profiles:\n  p: {x: &b {policy: none, policy: require}}\ndefaults:\n  attestation: *b\n",
        "defaults:\n  attestation: {policy: warn}\n  \"attestation\": {policy: none}\n",
        "a: 1\n---\nb: 2\n",
        b"defaults:\n  attestation:\n    policy: \xff\n",
    ],
)
def test_forms_that_refuse(tmp_path, text):
    p = tmp_path / "home" / ".podium" / "sync.yaml"
    p.parent.mkdir(parents=True)
    (p.write_bytes if isinstance(text, bytes) else p.write_text)(text)
    with pytest.raises(RegistryError) as exc:
        acfg.resolve(None, None, {}, str(tmp_path), str(tmp_path / "home"))
    assert exc.value.code == "config.attestation_policy_unavailable"


# Spec: §4.7.11 (Known keys)
@pytest.mark.parametrize(
    "text",
    [
        "defaults:\n  attestations:\n    policy: require\n",
        "attestation:\n  policy: require\n",
        "defaults:\n  <<: {attestation: {policy: require}}\n",
        "<<: {defaults: {attestation: {policy: require}}}\n",
        "default:\n  attestation:\n    policy: require\n",
    ],
)
def test_user_file_known_keys(tmp_path, text):
    with pytest.raises(sy.BlockError):
        _read(tmp_path, text, user=True)
    if text.startswith("defaults:\n  <<"):
        assert _read(tmp_path, text, user=False).get("policy") == "require"


# Spec: §7.5.2 (defaults.attestation)
def test_block_values(tmp_path):
    b = _read(
        tmp_path,
        "# c\ndefaults:\n  registry: x\n  attestation:\n    policy: \"\\x72equire\"\n    overlay: ~\n    layer_roots: {t: /a/b/}\n"
        "    pin_signers: FALSE\n    policy_file: p.json\nprofiles: {}\nlisting_budgets: {}\ntargets: []\n",
        user=True,
    )
    assert b.values == {"policy": "require", "layer_roots": {"t": "/a/b/"}, "pin_signers": False, "policy_file": "p.json"}
    assert "policy" in b and "overlay" not in b
    assert _read(tmp_path, "defaults:\n  registry: x\n") is None
    assert _read(tmp_path, "defaults: 3\n") is None
    assert _read(tmp_path, "[1, 2]\n") is None
    assert _read(tmp_path, "") is None
    assert _read(tmp_path, "defaults:\n  attestation: ~\n") is None
    assert sy.read_attestation_block(str(tmp_path / "none.yaml")) is None
    assert sy.check_layer_root("") == "" and sy.check_layer_root("a/./b")
    with pytest.raises(sy.BlockError):
        sy.read_attestation_block(str(tmp_path))


# The scenarios of internal/testharness/policyscenarios that a podium-py
# client reads: the user's own file and a workspace file in the working
# directory. The Go table's policy names a log-less instance, which podium-py
# refuses at construction, so the mirror uses a key-based signer; the outcome
# line has the Go format.
_SCENARIOS = {
    "user-require-ws-none": (
        {
            "home/.podium/sync.yaml": "defaults:\n  attestation:\n    policy: require\n    policy_file: user.json\n",
            "home/.podium/user.json": "{POLICY}",
            "ws/.podium/sync.yaml": "defaults:\n  attestation:\n    policy: none\n    overlay: allow\n    pin_signers: false\n    layer_roots: {team: a}\n",
        },
        'overlay="" finance/x=require/require/1 ops/x=require/require/0',
    ),
    "user-typo-defaults-attestations": ({"home/.podium/sync.yaml": "defaults:\n  attestations:\n    policy: require\n"}, "refused"),
    "user-top-level-attestation": ({"home/.podium/sync.yaml": "attestation:\n  policy: require\n"}, "refused"),
    "user-merge-key-defaults": ({"home/.podium/sync.yaml": "defaults:\n  <<: {attestation: {policy: require}}\n"}, "refused"),
    "ws-merge-key-defaults": (
        {"ws/.podium/sync.yaml": "defaults:\n  <<: {attestation: {policy: require}}\n"},
        'overlay="" finance/x=require/none/0 ops/x=require/none/0',
    ),
    "user-pin-signers-only": (
        {"home/.podium/sync.yaml": "defaults:\n  attestation:\n    pin_signers: true\n"},
        'overlay="" finance/x=none/none/0 ops/x=none/none/0',
    ),
    "user-bad-layer-root": ({"home/.podium/sync.yaml": "defaults:\n  attestation:\n    layer_roots: {team: '../x'}\n"}, "refused"),
    "user-dup-defaults": (
        {"home/.podium/sync.yaml": "defaults:\n  attestation:\n    policy: none\ndefaults:\n  attestation:\n    policy: require\n"},
        "refused",
    ),
    "user-dup-attestation": (
        {"home/.podium/sync.yaml": "defaults:\n  attestation:\n    policy: none\n  attestation:\n    policy: require\n"},
        "refused",
    ),
    "ws-dup-attestation": (
        {"ws/.podium/sync.yaml": "defaults:\n  attestation:\n    policy: none\n  attestation:\n    policy: require\n"},
        "refused",
    ),
    "top-level-merge-ws": (
        {"ws/.podium/sync.yaml": "<<: {defaults: {attestation: {policy: require}}}\n"},
        'overlay="" finance/x=require/none/0 ops/x=require/none/0',
    ),
    "merge-seq-ws": (
        {"ws/.podium/sync.yaml": "defaults:\n  <<: [{attestation: {policy: warn}}, {attestation: {policy: require}}]\n"},
        'overlay="" finance/x=warn/none/0 ops/x=warn/none/0',
    ),
    "merge-explicit-wins-ws": (
        {"ws/.podium/sync.yaml": "defaults:\n  <<: {attestation: {policy: require}}\n  attestation: {policy: warn}\n"},
        'overlay="" finance/x=warn/none/0 ops/x=warn/none/0',
    ),
    "user-two-merges": (
        {"home/.podium/sync.yaml": "defaults:\n  <<: {attestation: {policy: none}}\n  <<: {attestation: {policy: require}}\n"},
        "refused",
    ),
    "ws-two-merges": (
        {"ws/.podium/sync.yaml": "defaults:\n  <<: {attestation: {policy: none}}\n  <<: {attestation: {policy: require}}\n"},
        "refused",
    ),
    "ws-anchor-dup-inside": (
        {"ws/.podium/sync.yaml": "profiles:\n  p: &a {attestation: {policy: none, policy: require}}\ndefaults:\n  attestation: {policy: warn}\n"},
        "refused",
    ),
    "ws-dup-in-unrelated": (
        {"ws/.podium/sync.yaml": "profiles:\n  p:\n    include: [a]\n    x: {k: 1, k: 2}\ndefaults:\n  attestation: {policy: warn}\n"},
        "refused",
    ),
    "ws-alias-block-dup": (
        {"ws/.podium/sync.yaml": "profiles:\n  p: {x: &b {policy: none, policy: require}}\ndefaults:\n  attestation: *b\n"},
        "refused",
    ),
    "ws-quoted-dup": (
        {"ws/.podium/sync.yaml": "defaults:\n  attestation: {policy: warn}\n  \"attestation\": {policy: none}\n"},
        "refused",
    ),
    "ws-self-merge": ({"ws/.podium/sync.yaml": "defaults: &d\n  <<: *d\n"}, "refused"),
    "ws-nested-merge-cycle": ({"ws/.podium/sync.yaml": "a: &a {x: &b {<<: *a}}\ndefaults: *b\n"}, "refused"),
    "user-alias-cycle": ({"home/.podium/sync.yaml": "defaults: &d {attestation: *d}\n"}, "refused"),
    "user-merge-dup-via-anchor": (
        {"home/.podium/sync.yaml": "defaults:\n  <<: [{attestation: {policy: none}}, {attestation: {policy: require}}]\n"},
        "refused",
    ),
}


# Spec: §4.7.11 (Policy sources), §7.5.2, §7.6.3
@pytest.mark.parametrize("name", sorted(_SCENARIOS))
def test_policy_scenarios(tmp_path, name):
    files, want = _SCENARIOS[name]
    policy_text = key_policy_text(SigningKey().pem, ids=["finance/**"])
    for rel, body in files.items():
        p = tmp_path / rel
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_text(body.replace("{POLICY}", policy_text))
    (tmp_path / "ws").mkdir(exist_ok=True)
    try:
        s = acfg.resolve(None, None, {}, str(tmp_path / "ws"), str(tmp_path / "home"))
    except RegistryError:
        got = "refused"
    else:
        parts = [f'overlay="{s.overlay}"']
        for i in ("finance/x", "ops/x"):
            r = s.policy.resolve(i)
            parts.append(f"{i}={r.mode}/{r.user_mode}/{len(r.matches)}")
        got = " ".join(parts)
    assert got == want


# Spec: §4.7.11 (Keys), §7.6.3 — the workspace-file rule of podium-mcp.
def test_workspace_file_rule(tmp_path, monkeypatch):
    ws = tmp_path / "ws"
    (ws / ".podium").mkdir(parents=True)
    (ws / "sub").mkdir()
    home = tmp_path / "home"
    home.mkdir()
    sync = ws / ".podium" / "sync.yaml"
    # A broken ancestor file is ignored with a warning; a valid one counts.
    sync.write_text("defaults:\n  attestation: [oops]\n")
    with pytest.warns(RuntimeWarning, match="constraint workspace_file"):
        s = acfg.resolve(None, None, {}, str(ws / "sub"), str(home))
    assert s.policy.resolve("x").mode == "none"
    sync.write_text("defaults:\n  attestation:\n    policy: warn\n")
    assert acfg.resolve(None, None, {}, str(ws / "sub"), str(home)).policy.resolve("x").mode == "warn"
    # A broken file of the user's own in the working directory refuses.
    sync.write_text("defaults:\n  attestation: [oops]\n")
    with pytest.raises(RegistryError):
        acfg.resolve(None, None, {}, str(ws), str(home))
    sync.write_text("defaults:\n  attestation:\n    policy_file: missing.json\n")
    with pytest.raises(RegistryError):
        acfg.resolve(None, None, {}, str(ws), str(home))
    # A linked file in the working directory: ignored when broken, read when valid.
    real = tmp_path / "real.yaml"
    sync.unlink()
    sync.symlink_to(real)
    real.write_text("defaults:\n  attestation: [oops]\n")
    with pytest.warns(RuntimeWarning, match="workspace_file"):
        assert acfg.resolve(None, None, {}, str(ws), str(home)).policy.resolve("x").mode == "none"
    real.write_text("defaults:\n  attestation:\n    policy: require\n")
    assert acfg.resolve(None, None, {}, str(ws), str(home)).policy.resolve("x").mode == "require"
    assert not acfg._own_workspace_file(str(sync))
    assert acfg._own_workspace_file(str(ws / ".podium" / "sync.local.yaml"))
    # A broken file another user owns is ignored.
    sync.unlink()
    sync.write_text("defaults:\n  attestation: [oops]\n")
    if hasattr(os, "getuid"):
        uid = os.getuid()
        monkeypatch.setattr(os, "getuid", lambda: uid + 1)
        with pytest.warns(RuntimeWarning, match="workspace_file"):
            acfg.resolve(None, None, {}, str(ws), str(home))


# Spec: §4.7.11 (Maximum age), §7.6.3
def test_root_max_age_settings(tmp_path):
    with pytest.raises(RegistryError):
        acfg.resolve(None, None, {"PODIUM_SIGSTORE_ROOT_MAX_AGE": "-1h"}, str(tmp_path), None)
    home = tmp_path / "home"
    (home / ".podium").mkdir(parents=True)
    (home / ".podium" / "sync.yaml").write_text("defaults:\n  attestation:\n    root_max_age: forever\n")
    with pytest.raises(RegistryError):
        acfg.resolve(None, None, {}, str(tmp_path), str(home))
    (home / ".podium" / "sync.yaml").write_text("defaults:\n  attestation:\n    root_max_age: 1h\n    policy_file: p.json\n")
    (home / ".podium" / "p.json").write_text(json.dumps({"version": 1, "rules": []}))
    acfg.resolve(None, None, {"PODIUM_SIGSTORE_ROOT_MAX_AGE": "0"}, str(tmp_path), str(home))
    acfg.resolve(None, None, {}, str(tmp_path), str(home))
    assert pathlib.Path(home).exists()


# Spec: §7.5.2 (defaults.attestation) — review round 2 of #273: alias cycles refuse.
@pytest.mark.parametrize(
    "text",
    [
        "defaults: &d\n  <<: *d\n",
        "a: &a [*a]\n",
        "x: &x\n  attestation:\n    <<: *x\ndefaults: *x\n",
        "a: &a {b: &b {a: *a}}\ndefaults: *b\n",
        "defaults: &d\n  attestation: *d\n",
    ],
)
def test_alias_cycles_refuse(tmp_path, text):
    for user in (False, True):
        with pytest.raises(sy.BlockError):
            _read(tmp_path, text, user=user)


# Spec: §7.5.2 (defaults.attestation) — the merge lookup ends on a cycle by itself.
def test_merge_lookup_guards_cycles():
    import yaml

    m = yaml.compose("x: 1\n")
    merge = yaml.ScalarNode(sy._MERGE, "<<")
    m.value.append((merge, m))
    assert sy._find(m, "absent") is None


# Spec: §7.5.2 (defaults.attestation) — review round 2 of #273: yaml.v3 resolution.
@pytest.mark.parametrize(
    "value",
    ["!!bool yes", "!!bool on", "!!bool 1", "!!bool no", "yes", "on", "1", '"true"'],
)
def test_pin_signers_takes_a_yaml_12_boolean(tmp_path, value):
    with pytest.raises(sy.BlockError):
        _read(tmp_path, f"defaults:\n  attestation:\n    pin_signers: {value}\n")


# Spec: §7.5.2 (defaults.attestation)
@pytest.mark.parametrize(
    "value, refused",
    [
        ("0b11", True), ("1_000", True), ("0X1F", True), ("0x_1", True), ("1__0", True), ("+0b1", True), ("0B1", True),
        ("2001-12-14", True), ("2001-12-14t21:59:43.10Z", True), ("2001-12-14 21:59:43.10", True), ("1_0.5", True),
        ("017", True), ("08", True), (".5", True), ("+.5", True), ("1e3", True), (".NaN", True), ("-0", True),
        ("0o8", False), ("12:30", False), ("2001-13-14", False), ("1e", False), (".5_0", False), ("p.json", False),
        ("0xFFFFFFFFFFFFFFFFFF", False), ("yes", False), ("'0b11'", False), ("!!str 0b11", False), ("! 0b11", True),
    ],
)
def test_plain_scalars_resolve_as_yaml_v3(tmp_path, value, refused):
    text = f"defaults:\n  attestation:\n    policy_file: {value}\n"
    if refused:
        with pytest.raises(sy.BlockError):
            _read(tmp_path, text)
    else:
        assert _read(tmp_path, text).get("policy_file")


# Spec: §7.5.2 (defaults.attestation)
def test_escapes_documents_and_directives(tmp_path):
    with pytest.raises(sy.BlockError):
        _read(tmp_path, 'defaults:\n  attestation:\n    policy_file: "p\\/x.json"\n')
    assert _read(tmp_path, "defaults:\n  attestation:\n    policy_file: \"p\\'x\"\n").get("policy_file") == "p'x"
    assert _read(tmp_path, "---\ndefaults:\n  attestation:\n    policy: require\n---\nx: [\n").get("policy") == "require"
    assert _read(tmp_path, "%YAML 1.1\n---\ndefaults:\n  attestation:\n    policy: warn\n").get("policy") == "warn"
    with pytest.raises(sy.BlockError):
        _read(tmp_path, "%YAML 1.2\n---\ndefaults:\n  attestation:\n    policy: warn\n")
    with pytest.raises(sy.BlockError):
        _read(tmp_path, "defaults:\n  attestation:\n    root_max_age: 1_0h\n")
    assert sy.go_tag("<<") == sy._STR and sy.go_tag("") == sy._NULL and sy.go_tag("~") == sy._NULL
