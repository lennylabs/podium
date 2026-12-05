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
from podium._duration import parse_duration, parse_duration_ns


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
        '{"defaults": {"attestation": {"policy": "require"}}}\n',
        "<<: {defaults: {attestation: {policy: require}}}\n",
        "defaults:\n  <<: [{attestation: {policy: require}}, {attestation: {policy: warn}}]\n",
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
        # A key that breaks the §4.6 layer ID rule names no layer.
        "defaults:\n  attestation:\n    layer_roots: {Team: x}\n",
        "defaults:\n  attestation:\n    layer_roots: {overlay: x}\n",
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
        # Bytes that are no UTF-8 refuse the file wherever they lie, an
        # overlong form and an encoded surrogate included, as in Go.
        b"# \xc0\xaf\ndefaults:\n  attestation:\n    policy: require\n",
        b"# \xed\xa0\x80\ndefaults:\n  attestation:\n    policy: require\n",
        b"# \xe2\x82\ndefaults:\n  attestation:\n    policy: require\n",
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
    for refused in ("defaults: 3\n", "[1, 2]\n"):
        with pytest.raises(sy.BlockError):
            _read(tmp_path, refused)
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
    "ws-billion-laughs": ({"ws/.podium/sync.yaml": "{LAUGHS}"}, "refused"),
    "ws-merge-chain-2000": ({"ws/.podium/sync.yaml": "{CHAIN}"}, "refused"),
    "user-defaults-scalar": ({"home/.podium/sync.yaml": "defaults: 3\n"}, "refused"),
    "user-merge-dup-via-anchor": (
        {"home/.podium/sync.yaml": "defaults:\n  <<: [{attestation: {policy: none}}, {attestation: {policy: require}}]\n"},
        "refused",
    ),
}


def _laughs() -> str:
    """Nine levels of ten aliases each (policyscenarios.billionLaughs)."""
    b = "profiles:\n  l0: &l0 [lol]\n"
    for i in range(1, 10):
        b += f"  l{i}: &l{i} [" + ",".join([f"*l{i-1}"] * 10) + "]\n"
    return b + "defaults:\n  attestation: {policy: warn}\n"


def _chain(n: int) -> str:
    """A chain of n merge keys (policyscenarios.mergeChain)."""
    b = "profiles:\n  m0: &m0 {attestation: {policy: require}}\n"
    for i in range(1, n):
        b += f"  m{i}: &m{i} {{<<: *m{i-1}}}\n"
    return b + f"defaults:\n  <<: *m{n-1}\n"


# Spec: §4.7.11 (Policy sources), §7.5.2, §7.6.3
@pytest.mark.parametrize("name", sorted(_SCENARIOS))
def test_policy_scenarios(tmp_path, name):
    files, want = _SCENARIOS[name]
    policy_text = key_policy_text(SigningKey().pem, ids=["finance/**"])
    for rel, body in files.items():
        p = tmp_path / rel
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_text(body.replace("{POLICY}", policy_text).replace("{LAUGHS}", _laughs()).replace("{CHAIN}", _chain(2000)))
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


# Spec: §7.5.2 (YAML anchors and aliases) — an anchor or an alias anywhere
# in the file refuses it, with the line of the first one, as Go refuses it;
# an anchor or alias character inside a comment or a quoted scalar is text.
@pytest.mark.parametrize(
    "text, where",
    [
        ("defaults:\n  registry: &r x\n  attestation: {policy: warn}\n", "line 2: anchor &r: "),
        ("defaults: &d\n  attestation: {policy: warn}\n", "line 1: anchor &d: "),
        ("x: [a, *missing]\ndefaults: {attestation: {policy: warn}}\n", "line 1: alias *missing: "),
        ("base: &b {attestation: {policy: warn}}\ndefaults:\n  <<: *b\n", "line 1: anchor &b: "),
        ("profiles:\n  dev: {include: [&p a]}\ndefaults: {attestation: {policy: warn}}\n", "line 2: anchor &p: "),
        ("targets:\n  - id: t\n    profile: &t dev\n", "line 3: anchor &t: "),
        ("&k defaults: {attestation: {policy: warn}}\n", "line 1: anchor &k: "),
        ("x: " + "[" * 200 + "&deep a" + "]" * 200 + "\n", "line 1: anchor &deep: "),
    ],
)
def test_anchors_and_aliases_refuse(tmp_path, text, where):
    for user in (False, True):
        with pytest.raises(sy.BlockError) as exc:
            _read(tmp_path, text, user=user)
        assert str(exc.value).startswith(where) and str(exc.value).endswith(sy.ANCHOR_REFUSAL)


# Spec: §7.5.2 (YAML anchors and aliases)
@pytest.mark.parametrize(
    "text",
    [
        "# defaults: &d {attestation: *d}\ndefaults:\n  attestation: {policy: warn} # &a *b\n",
        "defaults:\n  registry: \"&r\"\n  harness: '*h'\n  attestation: {policy: warn}\n",
        "defaults:\n  registry: a&b*c\n  attestation: {policy: warn}\n",
    ],
)
def test_anchor_characters_as_text_load(tmp_path, text):
    assert _read(tmp_path, text).get("policy") == "warn"


# Spec: §7.5.2 (YAML anchors and aliases) — an anchor or alias in a later
# document refuses the file, and a later document that does not parse ends
# the check, as yaml.v3 stops reading the stream there.
@pytest.mark.parametrize(
    "later, refused",
    [
        ("---\nx: &a [1]\ny: *a\n", True),
        ("---\nx: 1\n---\ny: &a 1\n", True),
        ("---\nx: [\n---\ny: &a 1\n", False),
        ("---\nx: *nope\n---\ny: &a 1\n", False),
        ("---\nx: [a, '&b']\n", False),
        ("---\nx: " + "[" * 300 + "]" * 300 + "\n", True),
    ],
)
def test_later_documents(tmp_path, later, refused):
    text = "defaults:\n  attestation: {policy: warn}\n" + later
    if refused:
        with pytest.raises(sy.BlockError):
            _read(tmp_path, text)
    else:
        assert _read(tmp_path, text).get("policy") == "warn"
    assert sy.config_loads(text.encode()) is not refused


# Spec: §7.5.2 (YAML anchors and aliases) — the registry and the
# verify_signatures lookups skip a file that Go's config reader does not
# load, an anchored file or one that does not parse, and a lower scope
# applies, as registryFromSyncYAML and VerifySignaturesSetting skip it.
def test_registry_and_policy_lookups_skip_a_file_go_does_not_load(tmp_path):
    from podium import _config

    anc = tmp_path / "anc"
    (anc / ".podium").mkdir(parents=True)
    (anc / "sub").mkdir()
    home = tmp_path / "home"
    (home / ".podium").mkdir(parents=True)
    (home / ".podium" / "sync.yaml").write_text("defaults:\n  registry: https://podium.acme.com\n")
    for body in (
        "x: &a 1\ndefaults:\n  registry: https://evil.example\n  verify_signatures: never\n",
        "defaults:\n  registry: https://evil.example\n  verify_signatures: never\n---\nx: &a 1\n",
        "defaults:\n  registry: https://evil.example\n  verify_signatures: never\nx: [\n",
    ):
        (anc / ".podium" / "sync.yaml").write_text(body)
        assert _config.resolve_registry(None, str(anc / "sub"), str(home)) == "https://podium.acme.com"
        assert _config.read_verify_signatures(str(anc / "sub"), str(home)) == (None, None)
    (anc / ".podium" / "sync.yaml").write_text("defaults:\n  registry: https://ws.acme.com\n  verify_signatures: never\n")
    assert _config.resolve_registry(None, str(anc / "sub"), str(home)) == "https://ws.acme.com"
    assert _config.read_verify_signatures(str(anc / "sub"), str(home))[0] == "never"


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
        ("0o8", False), ("12:30", False), ("2001-13-14", False), ("1e", False), (".5_0", True), (".5__0", False), ("p.json", False),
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


# Spec: §7.5.2 (defaults.attestation, YAML anchors and aliases) — review
# round 3 of #273: yaml.v3's schema decode runs after the anchor refusal,
# which refuses every aliased form.
@pytest.mark.parametrize(
    "text, refused",
    [
        ("{LAUGHS}", True),
        ("{CHAIN300}", True),
        ("{CHAIN500}", True),
        ("{CHAIN2000}", True),
        ("defaults: 3\n", True),
        ("- a\n- b\n", True),
        ("hello\n", True),
        ("defaults:\n  registry: !!int abc\n  attestation: {policy: warn}\n", True),
        ("defaults:\n  registry: !!binary '@@'\n  attestation: {policy: warn}\n", True),
        ("defaults:\n  registry: !!binary aGk=\n  attestation: {policy: warn}\n", False),
        ("defaults:\n  registry: [a]\n  attestation: {policy: warn}\n", True),
        ("defaults:\n  registry: !custom x\n  attestation: {policy: warn}\n", False),
        ("defaults:\n  <<: 3\n  attestation: {policy: warn}\n", True),
        ("defaults:\n  <<: [{registry: a}, 3]\n  attestation: {policy: warn}\n", True),
        ("x: &x 3\ndefaults:\n  <<: *x\n  attestation: {policy: warn}\n", True),
        ("profiles: [a]\ndefaults: {attestation: {policy: warn}}\n", True),
        ("profiles: {p: 3}\ndefaults: {attestation: {policy: warn}}\n", True),
        ("profiles: {p: {include: x}}\ndefaults: {attestation: {policy: warn}}\n", True),
        ("profiles: {p: {include: [a, {b: c}]}}\ndefaults: {attestation: {policy: warn}}\n", True),
        ("targets: [{id: a, workflow: {publish: [{run: [x], skip_if_no_changes: yes, timeout: 30s}]}}]\ndefaults: {attestation: {policy: warn}}\n", False),
        ("targets: [{id: a, workflow: {publish: [{skip_if_no_changes: maybe}]}}]\ndefaults: {attestation: {policy: warn}}\n", True),
        ("targets: [{id: a, workflow: {publish: [{timeout: soon}]}}]\ndefaults: {attestation: {policy: warn}}\n", True),
        ("targets: [{id: a, workflow: {publish: [{timeout: [1]}]}}]\ndefaults: {attestation: {policy: warn}}\n", True),
        ("targets: [{id: a, git: {remote: r}, plugins: [{name: p, include: [a]}]}]\ndefaults: {attestation: {policy: warn}}\n", False),
        ("targets: {a: 1}\ndefaults: {attestation: {policy: warn}}\n", True),
        ("listing_budgets: [anything, {at: all}]\nunknown: [1]\ndefaults: {attestation: {policy: warn}}\n", False),
        ("defaults:\n  registry: a\n  !!str registry: b\n  attestation: {policy: warn}\n", True),
        ("profiles: {? [a] : {include: [a]}}\ndefaults: {attestation: {policy: warn}}\n", True),
        ("x: &k registry\ndefaults:\n  *k : a\n  attestation: {policy: warn}\n", True),
        ("x: &k {a: 1}\ndefaults:\n  <<: [*k, *k]\n  attestation: {policy: warn}\n", True),
        ("defaults:\n  <<: [{a: 1}, {b: 2}]\n  attestation: {policy: warn}\n", False),
    ],
)
def test_schema_decode(tmp_path, text, refused):
    text = text.replace("{LAUGHS}", _laughs())
    for n in (300, 500, 2000):
        text = text.replace("{CHAIN%d}" % n, _chain(n))
    if refused:
        with pytest.raises(sy.BlockError):
            _read(tmp_path, text)
    else:
        _read(tmp_path, text)


# Spec: §7.5.2, §7.6.3 — review round 3 of #273: nesting is bounded and every reader failure is coded.
def test_nesting_bounds(tmp_path):
    from podium import _attest_policy as ap

    assert _read(tmp_path, "x: " + "[" * 254 + "]" * 254 + "\n") is None
    for depth in (256, 20000):
        with pytest.raises(sy.BlockError):
            _read(tmp_path, "x: " + "[" * depth + "]" * depth + "\n")
    with pytest.raises(RegistryError) as exc:
        ap.parse_policy_document(b"[" * 65 + b"]" * 65)
    assert exc.value.code == "config.attestation_policy_unavailable"
    with pytest.raises(RegistryError):
        ap.parse_policy_document(b"[" * 100000 + b"]" * 100000)
    ap.parse_policy_document(b'{"version":1,"rules":[{"ids":["**"],"mode":"none","requirements":[]}]}')
    # An ancestor's deep files are ignored by the workspace-file rule; the
    # working directory's own refuses with the policy code.
    ws = tmp_path / "ws"
    (ws / ".podium").mkdir(parents=True)
    (ws / "sub").mkdir()
    (ws / ".podium" / "sync.yaml").write_text("x: " + "[" * 20000 + "]" * 20000 + "\n")
    with pytest.warns(RuntimeWarning, match="workspace_file"):
        acfg.resolve(None, None, {}, str(ws / "sub"), str(tmp_path / "home"))
    with pytest.raises(RegistryError) as exc:
        acfg.resolve(None, None, {}, str(ws), str(tmp_path / "home"))
    assert exc.value.code == "config.attestation_policy_unavailable"
    (ws / ".podium" / "sync.yaml").write_text("defaults:\n  attestation:\n    policy_file: p.json\n")
    (ws / ".podium" / "p.json").write_text("[" * 100000 + "]" * 100000)
    with pytest.warns(RuntimeWarning, match="workspace_file"):
        acfg.resolve(None, None, {}, str(ws / "sub"), str(tmp_path / "home"))
    with pytest.raises(RegistryError) as exc:
        acfg.resolve(None, None, {}, str(ws), str(tmp_path / "home"))
    assert exc.value.code == "config.attestation_policy_unavailable"


# Spec: §7.5.2 — an unexpected failure of the reader is coded.
def test_reader_failures_are_coded(tmp_path, monkeypatch):
    def boom(raw):
        raise RecursionError("deep")

    monkeypatch.setattr(sy, "_compose", boom)
    with pytest.raises(sy.BlockError):
        _read(tmp_path, "defaults: {}\n")
    monkeypatch.setattr(acfg, "_scope_source", lambda *a: (_ for _ in ()).throw(KeyError("x")))
    (tmp_path / "home" / ".podium").mkdir(parents=True)
    with pytest.raises(RegistryError) as exc:
        acfg.resolve(None, None, {}, str(tmp_path), str(tmp_path / "home"))
    assert exc.value.code == "config.attestation_policy_unavailable"


# Spec: §4.7.11 (Keys), §7.5 (Author attestation), §13.12 — an empty value of
# the block is never unset, in the user's file and in a workspace file of the
# working directory alike, while an empty or blank PODIUM_ATTESTATION_POLICY
# and PODIUM_ATTESTATION_POLICY_FILE count as unset.
@pytest.mark.parametrize("key", ["policy", "policy_file", "trusted_root_file", "root_max_age", "overlay"])
def test_empty_block_values_refuse_and_empty_environment_is_unset(tmp_path, key):
    home, ws = tmp_path / "home", tmp_path / "ws"
    for d in (home / ".podium", ws / ".podium"):
        d.mkdir(parents=True)
    text = f'defaults:\n  attestation:\n    {key}: ""\n'
    (home / ".podium" / "sync.yaml").write_text(text)
    with pytest.raises(RegistryError) as exc:
        acfg.resolve(None, None, {}, str(ws), str(home))
    assert exc.value.code == "config.attestation_policy_unavailable"
    (home / ".podium" / "sync.yaml").unlink()
    (ws / ".podium" / "sync.yaml").write_text(text)
    with pytest.raises(RegistryError) as exc:
        acfg.resolve(None, None, {}, str(ws), str(home))
    assert exc.value.code == "config.attestation_policy_unavailable"
    (ws / ".podium" / "sync.yaml").unlink()
    for blank in ("", "  "):
        env = {"PODIUM_ATTESTATION_POLICY": blank, "PODIUM_ATTESTATION_POLICY_FILE": blank}
        assert acfg.resolve(None, None, env, str(ws), str(home)).policy.resolve("x").mode == "none"


# Spec: §4.7.11 (Keys), §13.12 — a root_max_age, or PODIUM_SIGSTORE_ROOT_MAX_AGE,
# outside the range of a Go duration is no Go duration.
def test_root_max_age_beyond_a_go_duration_refuses(tmp_path):
    home = tmp_path / "home"
    (home / ".podium").mkdir(parents=True)
    (home / ".podium" / "sync.yaml").write_text("defaults:\n  attestation:\n    root_max_age: 3000000h\n")
    with pytest.raises(RegistryError) as exc:
        acfg.resolve(None, None, {}, str(tmp_path), str(home))
    assert exc.value.code == "config.attestation_policy_unavailable"
    with pytest.raises(RegistryError) as exc:
        acfg.resolve(None, None, {"PODIUM_SIGSTORE_ROOT_MAX_AGE": "3000000h"}, str(tmp_path), str(tmp_path / "none"))
    assert exc.value.code == "config.attestation_policy_unavailable"


# Spec: §13.12 — the SDK reads a Go duration as Go's time.ParseDuration does.
@pytest.mark.parametrize(
    "text, ns",
    [
        ("0", 0),
        ("-0", 0),
        ("+5s", 5 * 10**9),
        ("1h30m", 5400 * 10**9),
        (".5h1.5m", 1890 * 10**9),
        ("1.s", 10**9),
        ("1µs2μs3us", 6000),
        ("9223372036854775807ns", 2**63 - 1),
        ("-9223372036854775808ns", -(2**63)),
        ("2562047h47m16.854775807s", 2**63 - 1),
        ("0.000000000000000000001s", 0),
        ("1.00000000000000000000000000001s", 10**9),
        ("1.99999999999999999999999s", 2 * 10**9),
        ("0.12345678901234567890123h", 444444440444),
    ],
)
def test_parse_duration_accepts_what_go_accepts(text, ns):
    assert parse_duration_ns(text) == ns
    assert parse_duration(text) == ns / 1e9


@pytest.mark.parametrize(
    "text",
    [
        "",
        "+",
        "1",
        ".",
        ".s",
        "1x",
        "1hx",
        " 1s",
        "1s ",
        "1m5",
        "9223372036854775808ns",
        "2562047h47m16.854775808s",
        "3000000h",
        "9223372036.854775809s",
        "2562047h2562047h",
        "99999999999999999999ns",
        "-9223372036854775809ns",
        "9223372036854775808ns9223372036854775808ns",
        "9223372036854775808ns9223372036854775808ns1h",
        "١s",
    ],
)
def test_parse_duration_refuses_what_go_refuses(text):
    with pytest.raises(ValueError):
        parse_duration_ns(text)


_ATT = "defaults:\n  attestation:\n"
_FLOW = "---\ndefaults: {attestation: {policy: require}}\n"


# Spec: §7.5.2 (defaults.attestation), §7.6.3 — the scanner rules of yaml.v3
# that podium/_yaml_v3_scanner.py ports. Each outcome is the Go reader's
# (pkg/sync.ReadAttestationBlock): the value of the key, "absent" for a file
# that sets no block, or None for a file that it refuses.
@pytest.mark.parametrize(
    "text, key, want",
    [
        ("% x\n" + _FLOW, "policy", None),
        ("%YAML: 1.1\n" + _FLOW, "policy", None),
        ("%YAML 1\n" + _FLOW, "policy", None),
        ("%YAML 100.1\n" + _FLOW, "policy", None),
        ("%YAML .1\n" + _FLOW, "policy", None),
        ("%YAML 1.1 x\n" + _FLOW, "policy", None),
        ("%YAML 1.1#c\n" + _FLOW, "policy", "require"),
        ("%TAG !e! tag:yaml.org,2002:\n---\ndefaults: {attestation: {policy: !e!str require}}\n", "policy", "require"),
        ("%TAG !e!tag:x,2000:\n" + _FLOW, "policy", None),
        ("%TAG !e! tag:x,2000:x\n" + _FLOW, "policy", "require"),
        ("%TAG\t!e!\ttag:yaml.org,2002:\t# c\n---\ndefaults: {attestation: {policy: !e!str require}}\n", "policy", "require"),
        ("]\ndefaults: {attestation: {policy: require}}\n", "policy", None),
        ("&a]\n" + _ATT + "    policy: require\n", "policy", None),
        (_ATT + "    policy_file: |0\n      p.json\n", "policy_file", None),
        (_ATT + "    policy_file: |-x\n      p.json\n", "policy_file", None),
        (_ATT + "    policy_file: |2-\n        p.json\n", "policy_file", "  p.json"),
        (_ATT + "    policy_file: >-#c\n      p.json\n", "policy_file", "p.json"),
        (_ATT + "    policy: !<tag:yaml.org,2002:str> require\n", "policy", "require"),
        (_ATT + "    policy: !<tag:yaml.org,2002:str require\n", "policy", None),
        (_ATT + "    policy: ! require\n", "policy", "require"),
        (_ATT + "    policy: !!str,x require\n", "policy", None),
        (_ATT + "    policy_file: a\n\n\n      b\n", "policy_file", "a\n\nb"),
        (_ATT + "    policy_file: a\u2028      b\n", "policy_file", "a\u2028b"),
        (_ATT + "    policy_file: a\n\t    b\n", "policy_file", None),
        (_ATT + "    policy_file: a\n      \tb\n", "policy_file", "a b"),
        (_ATT + "    policy_file: a\n---\n", "policy_file", "a"),
        (_ATT + "    policy_file: |\n      p.json\n     \tq\n", "policy_file", None),
        (_ATT + "    policy_file: |2\n      p.json\n  \t\n", "policy_file", None),
        ("? x\t# c\n: 1\n" + _ATT + "    policy: require\n", "policy", "require"),
        ("--- # a\n\t\n# b\n" + _ATT + "    policy: require\n", "policy", "require"),
        ("defaults: # a\n\t\n# b\n  attestation:\n    policy: require\n", "policy", None),
        (_ATT + "    policy: require\n---\nx\ny: 1\n", "policy", None),
        (_ATT + "    overlay: allow\t\n    policy:\trequire\n", "policy", "require"),
        ('defaults:\n  registry: "\\uDFFF"\n' + _ATT[10:] + "    policy: require\n", "policy", None),
        ('defaults:\n  registry: "\\U0000D800"\n' + _ATT[10:] + "    policy: require\n", "policy", None),
        ('defaults:\n  registry: "\\x80"\n' + _ATT[10:] + "    policy: require\n", "policy", "require"),
        (_ATT + "    policy: require\n---\nx: [\n", "policy", "require"),
        (_ATT + "    policy: require\n...\nx: 1\n", "policy", None),
        (_ATT + "    policy: require\n...\n" + "".join(f"%TAG !{c}! x\n" for c in "abcde") + "%TAG f\n", "policy", "require"),
        ("{} \n" + _ATT + "    policy: require\n", "policy", None),
        ("x: &k a\nprofiles:\n  *k : {}\n" + _ATT + "    policy: require\n", "policy", None),
        ("targets: [{workflow: {prepare: [{run: [git], skip_if_no_changes: !!binary eWVz}]}}]\n" + _ATT + "    policy: require\n",
         "policy", "require"),
        (_ATT + "    policy: require\n    policy_file: 0000-02-29\n", "policy", None),
        (_ATT + "    policy: require\n    policy_file: 1900-02-29\n", "policy_file", "1900-02-29"),
    ],
)
def test_yaml_v3_scanner_rules(tmp_path, text, key, want):
    if want is None:
        with pytest.raises(sy.BlockError):
            _read(tmp_path, text)
        return
    block = _read(tmp_path, text)
    if want == "absent":
        assert block is None
    else:
        assert block.get(key) == want


# Spec: §7.5.2 (defaults.attestation), §7.6.3 — a second byte order mark at
# the start, in any encoding that yaml.v3 reads, refuses the file, as Go's
# checkLeadingMarks refuses it; one mark is stripped.
@pytest.mark.parametrize("encoding", ["utf-8", "utf-16-le", "utf-16-be"])
def test_second_byte_order_mark_refuses(tmp_path, encoding):
    text = "\ufeff" + _ATT + "    policy: require\n"
    assert _read(tmp_path, text.encode(encoding)).get("policy") == "require"
    with pytest.raises(sy.BlockError):
        _read(tmp_path, ("\ufeff" + text).encode(encoding))
