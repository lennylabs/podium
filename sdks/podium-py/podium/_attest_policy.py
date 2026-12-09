"""The consumer trust policy of §4.7.11: policy files, sources, and resolution.

Spec: §4.7.11 (Consumer trust policy, Policy sources, Trusted roots of a
consumer, Policy load, Attestation check step 1)

A policy file is JSON, so the SDK needs no YAML parser for it. The functions
port ``pkg/attest`` (``policy.go``, ``policy_sources.go``), and
``test/vectors/attestation-consumer.json`` pins the pattern matching and the
resolution against Go.
"""

from __future__ import annotations

import json
import os
import re
from dataclasses import dataclass, field
from typing import Any, Callable

from . import _attest_bundle as bundles
from ._attest_failure import (
    C_NO_REQUIREMENTS,
    C_NO_RULE,
    C_USER_RULE,
    CODE_ATTESTATION_UNTRUSTED,
    AttestationFailure,
    fail,
    policy_unavailable,
)
from ._wellformed import segment_violation

NONE = "none"
WARN = "warn"
REQUIRE = "require"
_RANK = {"": 0, NONE: 1, WARN: 2, REQUIRE: 3}

PUBLIC_GOOD = "public-good"
GITHUB = "github"
# The nesting depth of a policy file that the parser reads.
MAX_JSON_DEPTH = 64
_JSON_TOKEN = re.compile(r'"[^"\\]*(?:\\.[^"\\]*)*"|[\[\]{}]', re.DOTALL)
_INSTANCE_NAME = re.compile(r"[a-z0-9][a-z0-9._-]{0,63}")

USER = "user"
REPOSITORY = "repository"


def parse_mode(value: str, where: str) -> str:
    """Read a mode value; ``""`` is unset. Another value refuses the policy."""
    if value not in _RANK:
        raise policy_unavailable(f"{where}: attestation mode {value!r} is not none, warn, or require")
    return value


def stricter(a: str, b: str) -> str:
    """Return the stricter of two modes; an unset mode yields the other."""
    return b if _RANK[b] > _RANK[a] else a


def above_none(mode: str) -> bool:
    """Report whether a mode is warn or require."""
    return _RANK[mode] > _RANK[NONE]


# ---------------------------------------------------------------------------
# The policy file.
# ---------------------------------------------------------------------------


@dataclass(frozen=True)
class PolicySigner:
    """A signer of a requirement with the instance it names.

    A certificate signer that names no instance names ``public-good``, and a
    key-based signer names none.
    """

    signer: bundles.Signer
    instance: str = ""


@dataclass(frozen=True)
class Requirement:
    """A requirement of a rule: its signers and the predicate type it names."""

    signers: tuple[PolicySigner, ...]
    predicate_type: str = ""


@dataclass(frozen=True)
class Rule:
    """A rule of a policy file; ``mode`` is ``""`` when the rule omits it."""

    ids: tuple[str, ...]
    mode: str = ""
    requirements: tuple[Requirement, ...] = ()


@dataclass(frozen=True)
class Instance:
    """An instance object of a policy file."""

    name: str
    trusted_root_file: str
    transparency_log: bool
    certificate_transparency: bool
    timestamp_required: bool = False


@dataclass
class PolicyDocument:
    """A parsed policy file: its instances and its rules in file order."""

    instances: list[Instance] = field(default_factory=list)
    rules: list[Rule] = field(default_factory=list)
    # public_good.timestamp set to required, which raises the timestamp
    # option of the public-good instance for every rule of every file.
    public_good_timestamp_required: bool = False

    def signers(self) -> list[PolicySigner]:
        """Return every signer of every rule of the document."""
        return [s for r in self.rules for req in r.requirements for s in req.signers]


class _Num:
    __slots__ = ("text",)

    def __init__(self, text: str) -> None:
        self.text = text


class _Obj(list):
    """The members of a JSON object, in order, duplicates kept."""


def _decode(raw: bytes) -> Any:
    try:
        text = raw.decode("utf-8")
    except UnicodeDecodeError as exc:
        raise policy_unavailable("the policy file is not valid UTF-8") from exc
    if text.startswith("﻿"):
        raise policy_unavailable("the policy file begins with a byte order mark")

    def constant(name: str) -> Any:
        raise ValueError(f"JSON constant {name}")

    # The nesting is bounded before the parse, as podium-ts bounds it, so a
    # deeply nested file is refused with the policy code rather than by the
    # interpreter's recursion limit.
    depth = 0
    for m in _JSON_TOKEN.finditer(text):
        tok = m.group(0)
        if tok in ("[", "{"):
            depth += 1
            if depth > MAX_JSON_DEPTH:
                raise policy_unavailable(f"the policy file nests deeper than {MAX_JSON_DEPTH} levels")
        elif tok in ("]", "}"):
            depth -= 1
    try:
        return json.loads(
            text,
            object_pairs_hook=_Obj,
            parse_int=_Num,
            parse_float=_Num,
            parse_constant=constant,
        )
    except (ValueError, RecursionError) as exc:
        raise policy_unavailable(f"the policy file does not parse: {exc}") from exc


def _object(value: Any, where: str, allowed: tuple[str, ...]) -> dict[str, Any]:
    if not isinstance(value, _Obj):
        raise policy_unavailable(f"{where} is not a JSON object")
    out: dict[str, Any] = {}
    for name, v in value:
        if name in out:
            raise policy_unavailable(f"{where} holds the member {name!r} twice")
        if name not in allowed:
            raise policy_unavailable(f"{where} holds the member {name!r}, which it does not admit")
        out[name] = v
    return out


def _array(value: Any, where: str) -> list[Any]:
    if not isinstance(value, list) or isinstance(value, _Obj):
        raise policy_unavailable(f"{where} is not a JSON array")
    return value


def _string(value: Any, where: str) -> str:
    if not isinstance(value, str):
        raise policy_unavailable(f"{where} is not a JSON string")
    return value


def _bool(value: Any, where: str) -> bool:
    if not isinstance(value, bool):
        raise policy_unavailable(f"{where} is not a JSON boolean")
    return value


def check_pattern(p: str) -> None:
    """Apply the §4.7.11 pattern rule; a refusal raises ``ValueError``.

    A pattern is a non-empty sequence of non-empty segments separated by
    ``/``, where a segment that holds ``*`` is ``*`` or ``**`` alone, and a
    literal segment can occur in a well-formed requested ID.
    """
    if p == "":
        raise ValueError("the pattern is empty")
    for seg in p.split("/"):
        if seg == "":
            raise ValueError(f"pattern {p!r} holds an empty segment")
        if seg in ("*", "**"):
            continue
        if "*" in seg:
            raise ValueError(f"pattern {p!r} holds the segment {seg!r}; * stands alone in a segment as * or **")
        why = segment_violation(seg)
        if why:
            raise ValueError(f"pattern {p!r}: the segment {seg!r} cannot occur in a well-formed requested ID")


def match_pattern(pattern: str, artifact_id: str) -> bool:
    """Report whether the §4.7.11 ID pattern matches the ID.

    ``*`` matches one ID segment, ``**`` matches zero or more, and every other
    segment matches the ID segment that equals it byte for byte. The match
    runs in time proportional to the product of the segment counts.

    Spec: §4.7.11 (Consumer trust policy)
    """
    pat: list[str] = []
    for seg in pattern.split("/"):
        if seg == "**" and pat and pat[-1] == "**":
            continue
        pat.append(seg)
    ids = artifact_id.split("/")
    # m[j] holds whether pat[i:] matches ids[j:] for the current i.
    m = [False] * len(ids) + [True]
    for i in range(len(pat) - 1, -1, -1):
        nxt = m
        m = [False] * (len(ids) + 1)
        for j in range(len(ids), -1, -1):
            if pat[i] == "**":
                m[j] = nxt[j] or (j < len(ids) and m[j + 1])
            elif j < len(ids) and pat[i] in ("*", ids[j]):
                m[j] = nxt[j + 1]
    return m[0]


def _timestamp_value(m: dict[str, Any], where: str) -> bool:
    """Read the §4.7.11 timestamp option, optional or required, absent meaning optional."""
    if "timestamp" not in m:
        return False
    s = _string(m["timestamp"], f"{where}.timestamp")
    if s not in ("optional", "required"):
        raise policy_unavailable(f"{where}.timestamp is {s!r}, not optional or required")
    return s == "required"


def _parse_instance(raw: Any, where: str) -> Instance:
    m = _object(raw, where, ("name", "trusted_root_file", "transparency_log", "certificate_transparency", "timestamp"))
    name = _required(m, "name", where)
    if name == PUBLIC_GOOD:
        raise policy_unavailable(f"{where}: the public-good instance is built in, and no file defines it")
    if not _INSTANCE_NAME.fullmatch(name):
        raise policy_unavailable(
            f"{where}: instance name {name!r} must be 1 to 64 characters from a-z, 0-9, '.', '_', "
            "and '-', beginning with a letter or a digit"
        )
    root_file = _required(m, "trusted_root_file", where)
    ts = _timestamp_value(m, where)
    tlog, tlog_set = _log_value(m, "transparency_log", where)
    ct, _ = _log_value(m, "certificate_transparency", where)
    if name == GITHUB:
        if tlog or ct:
            raise policy_unavailable(f"{where}: the github instance has no transparency log and no certificate transparency logs")
        return Instance(name, root_file, False, False, ts)
    if not tlog_set:
        raise policy_unavailable(f"{where}: instance {name!r} states no transparency_log")
    return Instance(name, root_file, tlog, ct, ts)


def _required(m: dict[str, Any], name: str, where: str) -> str:
    if name not in m:
        raise policy_unavailable(f"{where} has no {name}")
    s = _string(m[name], f"{where}.{name}")
    if not s.strip():
        raise policy_unavailable(f"{where}.{name} is empty")
    return s


def _log_value(m: dict[str, Any], name: str, where: str) -> tuple[bool, bool]:
    if name not in m:
        return False, False
    s = _string(m[name], f"{where}.{name}")
    if s not in ("required", "none"):
        raise policy_unavailable(f"{where}.{name} is {s!r}, not required or none")
    return s == "required", True


_SIGNER_STRINGS = (
    "issuer",
    "identity",
    "source_repository",
    "source_repository_owner",
    "source_repository_id",
    "source_repository_owner_id",
    "source_repository_ref",
    "public_key",
    "instance",
)


def _parse_signer(raw: Any, where: str, instances: set[str]) -> PolicySigner:
    m = _object(raw, where, _SIGNER_STRINGS + ("any_source", "any_ref"))
    values = {k: _string(m[k], f"{where}.{k}") for k in _SIGNER_STRINGS if k in m}
    flags = {k: _bool(m[k], f"{where}.{k}") for k in ("any_source", "any_ref") if k in m}
    instance = values.pop("instance", "")
    signer = bundles.Signer(**values, **flags)
    why = bundles.validate_signer(signer)
    if not why:
        if signer.any_source and signer.bound():
            why = "a signer that sets any_source names no source binding member"
        elif signer.any_ref and signer.source_repository_ref:
            why = "a signer that sets any_ref names no source_repository_ref"
        elif signer.public_key and instance:
            why = "a key-based signer names no instance"
        elif instance and instance != PUBLIC_GOOD and instance not in instances:
            why = f"instance {instance!r} is neither an instance of the file nor public-good"
    if why:
        raise policy_unavailable(f"{where}: {why}")
    if not signer.public_key and not instance:
        instance = PUBLIC_GOOD
    return PolicySigner(signer, instance)


def _parse_requirement(raw: Any, where: str, instances: set[str]) -> Requirement:
    m = _object(raw, where, ("signers", "predicate_type", "covers_layer", "optional"))
    for name in ("covers_layer", "optional"):
        if name in m:
            _bool(m[name], f"{where}.{name}")
    predicate_type = _string(m["predicate_type"], f"{where}.predicate_type") if "predicate_type" in m else ""
    if "signers" not in m:
        raise policy_unavailable(f"{where} has no signers")
    raw_signers = _array(m["signers"], f"{where}.signers")
    if not raw_signers:
        raise policy_unavailable(f"{where} has no signer")
    signers = tuple(_parse_signer(s, f"{where}.signers[{i}]", instances) for i, s in enumerate(raw_signers))
    return Requirement(signers, predicate_type)


def _parse_rule(raw: Any, where: str, instances: set[str]) -> Rule:
    m = _object(raw, where, ("ids", "mode", "requirements"))
    if "ids" not in m:
        raise policy_unavailable(f"{where} has no ids")
    raw_ids = _array(m["ids"], f"{where}.ids")
    if not raw_ids:
        raise policy_unavailable(f"{where}.ids is empty")
    ids = []
    for i, r in enumerate(raw_ids):
        p = _string(r, f"{where}.ids[{i}]")
        try:
            check_pattern(p)
        except ValueError as exc:
            raise policy_unavailable(f"{where}.ids[{i}]: {exc}") from exc
        ids.append(p)
    mode = ""
    if "mode" in m:
        mode = _string(m["mode"], f"{where}.mode")
        if mode not in (NONE, WARN, REQUIRE):
            raise policy_unavailable(f"{where}.mode {mode!r} is not none, warn, or require")
    reqs: tuple[Requirement, ...] = ()
    if "requirements" in m:
        raw_reqs = _array(m["requirements"], f"{where}.requirements")
        reqs = tuple(_parse_requirement(r, f"{where}.requirements[{i}]", instances) for i, r in enumerate(raw_reqs))
    if above_none(mode) and not reqs:
        raise policy_unavailable(f"{where} has mode {mode} and no requirement")
    return Rule(tuple(ids), mode, reqs)


def parse_policy_document(raw: bytes) -> PolicyDocument:
    """Parse and validate a consumer policy file with no file access.

    A refusal raises ``config.attestation_policy_unavailable``.

    Spec: §4.7.11 (Consumer trust policy)
    """
    top = _object(_decode(raw), "the policy file", ("version", "instances", "rules", "public_good"))
    version = top.get("version")
    if not isinstance(version, _Num) or version.text != "1":
        raise policy_unavailable("the policy file's version is not 1")
    doc = PolicyDocument()
    if "public_good" in top:
        doc.public_good_timestamp_required = _timestamp_value(_object(top["public_good"], "public_good", ("timestamp",)), "public_good")
    names: set[str] = set()
    for i, r in enumerate(_array(top["instances"], "instances") if "instances" in top else []):
        inst = _parse_instance(r, f"instances[{i}]")
        if inst.name in names:
            raise policy_unavailable(f"instances[{i}]: instance {inst.name!r} is defined twice")
        names.add(inst.name)
        doc.instances.append(inst)
    if "rules" not in top:
        raise policy_unavailable("the policy file has no rules member")
    for i, r in enumerate(_array(top["rules"], "rules")):
        doc.rules.append(_parse_rule(r, f"rules[{i}]", names))
    return doc


# ---------------------------------------------------------------------------
# Loaded files and roots.
# ---------------------------------------------------------------------------


class PublicGoodRoot:
    """The ``public-good`` root that the rules of one policy file verify under.

    ``path`` names a trusted root file. Without one the root is the
    library's own copy, which the library refreshes from the Sigstore TUF
    repository on first use and keeps in its cache, and ``load`` is the
    function that returns it. A root that cannot be obtained raises
    ``config.attestation_policy_unavailable`` when a check first needs it.
    """

    def __init__(self, path: str = "", load: Callable[[], bundles.Root] | None = None) -> None:
        self.path = path
        self._load = load
        self._root: bundles.Root | None = None

    def get(self) -> bundles.Root:
        if self._root is None:
            if self.path:
                self._root = load_root_file(self.path)
            elif self._load is not None:
                self._root = self._load()
            else:  # pragma: no cover - every built root has a path or a loader
                raise policy_unavailable("no public-good root is available")
        return self._root


def load_root_file(path: str) -> bundles.Root:
    """Read and check a trusted root file, refusing with the policy code."""
    try:
        with open(path, "rb") as fh:
            raw = fh.read()
        return bundles.Root(raw)
    except Exception as exc:  # noqa: BLE001 - no failure of a root file escapes without the policy code
        raise policy_unavailable(f"trusted root {path}: {exc}") from exc


@dataclass
class PolicyFile:
    """A loaded policy file and the roots its signers verify under."""

    path: str
    document: PolicyDocument
    roots: dict[str, bundles.Root]
    public_good: PublicGoodRoot | None = None
    # The timestamp option of public-good for this file's rules, which Policy
    # raises when any file it loads sets it.
    public_good_timestamp_required: bool = False

    def timestamp_required(self, instance: str) -> bool:
        """Return whether the timestamp option of an instance is required.

        Spec: §4.7.11 (Timestamp option, Policy sources)
        """
        if instance == PUBLIC_GOOD:
            return self.public_good_timestamp_required or self.document.public_good_timestamp_required
        return any(i.timestamp_required for i in self.document.instances if i.name == instance)

    def root(self, instance: str) -> bundles.Root:
        """Return the trusted root of an instance of the file or public-good."""
        if instance == PUBLIC_GOOD:
            if self.public_good is None:  # pragma: no cover - load_policy_file refuses it
                raise policy_unavailable("no public-good root is available")
            return self.public_good.get()
        return self.roots[instance]


def load_policy_file(path: str, public_good: PublicGoodRoot | None) -> PolicyFile:
    """Read, parse, and validate a policy file and load each instance's root.

    A relative ``trusted_root_file`` resolves against the directory of the
    file. An instance that requires a log of a kind holds a root that lists
    one. Every refusal raises ``config.attestation_policy_unavailable`` naming
    the file.

    Spec: §4.7.11 (Consumer trust policy, Policy load)
    """
    try:
        with open(path, "rb") as fh:
            raw = fh.read()
    except OSError as exc:
        raise policy_unavailable(f"policy file {path}: cannot read the file: {exc}") from exc
    try:
        doc = parse_policy_document(raw)
        roots: dict[str, bundles.Root] = {}
        for inst in doc.instances:
            root_path = inst.trusted_root_file
            if not os.path.isabs(root_path):
                root_path = os.path.join(os.path.dirname(os.path.abspath(path)), root_path)
            root = load_root_file(root_path)
            tlog, ct = root.lists_logs()
            if inst.transparency_log and not tlog:
                raise policy_unavailable(f"instance {inst.name!r} requires a transparency log, and its trusted root lists none")
            if inst.certificate_transparency and not ct:
                raise policy_unavailable(f"instance {inst.name!r} requires certificate transparency, and its trusted root lists no log")
            roots[inst.name] = root
    except AttestationFailure as exc:
        raise policy_unavailable(f"policy file {path}: {exc.message}") from exc
    return PolicyFile(path, doc, roots, public_good)


# ---------------------------------------------------------------------------
# Sources and resolution.
# ---------------------------------------------------------------------------


@dataclass
class Source:
    """One policy source: its class, a name, its default mode, and its files."""

    cls: str
    name: str
    default_mode: str = ""
    files: list[PolicyFile] = field(default_factory=list)


@dataclass(frozen=True)
class RuleMatch:
    """The rule one applying file resolves an ID to."""

    file: PolicyFile
    index: int
    cls: str
    mode: str
    user_mode: str = ""

    @property
    def rule(self) -> Rule:
        return self.file.document.rules[self.index]


@dataclass
class Resolution:
    """The policy of one requested ID."""

    id: str
    mode: str = NONE
    user_mode: str = NONE
    matches: list[RuleMatch] = field(default_factory=list)
    key: str = "default"

    def _of_mode(self, mode: str) -> list[RuleMatch]:
        return [m for m in self.matches if m.mode == mode and m.rule.requirements]

    def _user_rule_met(self) -> bool:
        return any(m.cls == USER and m.user_mode == self.user_mode and m.rule.requirements for m in self.matches)

    def plan(self) -> tuple[list[RuleMatch], list[RuleMatch], list[AttestationFailure]]:
        """Apply step 1 of the attestation check to an ID above none.

        Returns the rules the record meets (enforced), the rules whose
        failures are warnings (reported), and the step 1 warnings. An ID with
        no trusted signer raises ``materialize.attestation_untrusted`` with
        the constraint ``user_rule``, ``no_rule``, or ``no_requirements``,
        which refuses under require and is a warning under warn.

        Spec: §4.7.11 (Policy sources, Attestation check step 1)
        """
        warnings: list[AttestationFailure] = []
        if above_none(self.user_mode) and not self._user_rule_met():
            f = fail(CODE_ATTESTATION_UNTRUSTED, C_USER_RULE, "no rule of a user-source file with a requirement matches the ID")
            if self.user_mode == REQUIRE:
                raise _PlanFailure(f, warnings)
            warnings.append(f)
        if not self.matches:
            raise _PlanFailure(
                fail(CODE_ATTESTATION_UNTRUSTED, C_NO_RULE, "no rule matches the ID, and the default mode is above none"),
                warnings,
            )
        enforced = self._of_mode(REQUIRE) if self.mode == REQUIRE else []
        reported = self._of_mode(WARN)
        if not self._of_mode(self.mode):
            raise _PlanFailure(
                fail(CODE_ATTESTATION_UNTRUSTED, C_NO_REQUIREMENTS, "the rules of the ID's mode hold no requirement"),
                warnings,
            )
        return enforced, reported, warnings


class _PlanFailure(Exception):
    """A step 1 failure with the step 1 warnings found before it."""

    def __init__(self, failure: AttestationFailure, warnings: list[AttestationFailure]) -> None:
        super().__init__(failure.message)
        self.failure = failure
        self.warnings = warnings


class Policy:
    """The combined consumer trust policy of every source.

    Spec: §4.7.11 (Policy sources)
    """

    def __init__(self, sources: list[Source]) -> None:
        self.files: list[tuple[PolicyFile, str]] = []
        self.default_mode = ""
        self.user_default = ""
        for s in sources:
            parse_mode(s.default_mode, f"policy source {s.name}")
            self.default_mode = stricter(self.default_mode, s.default_mode)
            if s.cls == USER:
                self.user_default = stricter(self.user_default, s.default_mode)
            self.files.extend((f, s.cls) for f in s.files)
        # Spec: §4.7.11 (Policy sources) — required for public-good in any
        # file applies to the rules of every file.
        if any(f.document.public_good_timestamp_required for f, _ in self.files):
            for f, _ in self.files:
                f.public_good_timestamp_required = True

    def rule_modes(self) -> list[tuple[PolicyFile, Rule, str]]:
        """Return each rule with its mode: its own or the default, floored for a repository file.

        Spec: §4.7.11 (Policy sources)
        """
        out = []
        for f, cls in self.files:
            for r in f.document.rules:
                mode = r.mode or (self.default_mode or NONE)
                if cls == REPOSITORY:
                    mode = stricter(mode, self.user_default)
                out.append((f, r, mode))
        return out

    def above_none(self) -> bool:
        """Report whether the policy holds a rule or a default above none."""
        if above_none(self.default_mode):
            return True
        return any(above_none(r.mode) for f, _ in self.files for r in f.document.rules)

    def holds_require(self) -> bool:
        """Report whether the default mode or any rule is require."""
        if self.default_mode == REQUIRE:
            return True
        return any(r.mode == REQUIRE for f, _ in self.files for r in f.document.rules)

    def resolve(self, artifact_id: str) -> Resolution:
        """Resolve a requested ID under the policy.

        Spec: §4.7.11 (Consumer trust policy, Policy sources)
        """
        res = Resolution(artifact_id, mode="", user_mode="")
        keys: list[str] = []
        user_matched = False
        for f, cls in self.files:
            idx = next(
                (i for i, r in enumerate(f.document.rules) if any(match_pattern(p, artifact_id) for p in r.ids)),
                -1,
            )
            keys.append(str(idx) if idx >= 0 else "-")
            if idx < 0:
                continue
            own = f.document.rules[idx].mode
            mode = own or (self.default_mode or NONE)
            user_mode = ""
            if cls == REPOSITORY:
                mode = stricter(mode, self.user_default)
            else:
                user_matched = True
                user_mode = own or (self.user_default or NONE)
                res.user_mode = stricter(res.user_mode, user_mode)
            res.mode = stricter(res.mode, mode)
            res.matches.append(RuleMatch(f, idx, cls, mode, user_mode))
        if not res.matches:
            res.mode = self.default_mode or NONE
            res.key = "default"
        else:
            res.key = ",".join(keys)
        if not user_matched:
            res.user_mode = self.user_default or NONE
        return res


def no_policy() -> Policy:
    """Return the policy of a client that holds no source: every ID is none."""
    return Policy([])
