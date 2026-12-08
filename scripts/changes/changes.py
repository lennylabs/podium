#!/usr/bin/env python3
"""Commands over the change records under changes/.

changes/README.md defines the records these commands read and write. Run from
the repository root:

  python3 scripts/changes/changes.py new <slug> [<title>]
  python3 scripts/changes/changes.py status <number> <status>
  python3 scripts/changes/changes.py step <step> <status>
  python3 scripts/changes/changes.py archive <number>
  python3 scripts/changes/changes.py check
  python3 scripts/changes/changes.py board [--check]
  python3 scripts/changes/changes.py links [--baseline <file>] [--write-baseline <file>]

Every command takes --root <dir> to run against another tree and --today
<YYYY-MM-DD> to fix the date it writes, which the tests use. The script uses
only the standard library, so CI runs it with the stock python3.
"""

from __future__ import annotations

import argparse
import datetime
import json
import os
import re
import subprocess
import sys

STEP_STATUS = ["Planned", "Building", "Landed", "Cancelled"]
CHANGE_STATUS = ["Draft", "Decided", "In progress", "Implemented", "Cancelled"]
DONE = ("Landed", "Cancelled")
LANES = ("specification", "code", "documentation")
FIELDS = ("status", "lanes", "depends-on", "closes", "ruled-ready")
LIST_FIELDS = ("lanes", "depends-on", "closes")
PART = " (part)"

HEAD = re.compile(r"^### (\d{4})\.S(\d+) (.+)$")
FIELD = re.compile(r"^- ([a-z-]+): (.*)$")
STEP_REF = re.compile(r"^\d{4}\.S\d+$")
ISSUE_REF = re.compile(r"^#[1-9]\d*$")
STATUS_LINE = re.compile(r"(?m)^Status: `([^`]+)`, revision (\d+), (\d{4}-\d{2}-\d{2})\.")
ACTIVE_DIR = re.compile(r"^(\d{4})-[a-z0-9]")
ARCHIVED_DIR = re.compile(r"^\d{4}-\d{2}-\d{2}-((\d{4})-[a-z0-9].*)$")
PROPOSAL_FILE = re.compile(r"^(\d{4})-.+\.md$")
LINK = re.compile(r"(\]\()([^)\s]+)(\))")
CODE = re.compile(r"```.*?```|`[^`\n]*`", re.S)
# A Markdown table separator row: cells of dashes with optional alignment
# colons, with or without a closing pipe.
TABLE_SEPARATOR = re.compile(r"^\|(\s*:?-+:?\s*\|)*\s*:?-+:?\s*\|?\s*$")


class Error(Exception):
    """A refusal the command reports on stderr with exit status 2."""


def base(ref: str) -> str:
    """The reference without its ` (part)` suffix."""
    return ref[: -len(PART)] if ref.endswith(PART) else ref


def read(p: str) -> str:
    with open(p, encoding="utf-8") as f:
        return f.read()


def write(p: str, text: str) -> None:
    with open(p, "w", encoding="utf-8") as f:
        f.write(text)


# ---------------------------------------------------------------- loading


class Tree:
    """The repository the commands read and write."""

    def __init__(self, root: str = "."):
        self.root = os.path.abspath(root)
        self.changes_dir = os.path.join(self.root, "changes")

    def path(self, *p: str) -> str:
        return os.path.join(self.changes_dir, *p)

    def checked(self, p: str) -> str:
        """Return p when a write to it stays inside the repository: p is not a
        symbolic link, and its parent directory resolves inside the root. Every
        write and move goes through this check, so a link planted in the tree
        cannot redirect a write outside it."""
        shown = os.path.relpath(p, self.root)
        if os.path.islink(p):
            raise Error(f"{shown} is a symbolic link; refusing to write through it")
        root = os.path.realpath(self.root)
        parent = os.path.realpath(os.path.dirname(os.path.abspath(p)))
        if parent != root and not parent.startswith(root + os.sep):
            raise Error(f"the directory of {shown} resolves to {parent}, outside the repository; refusing to write")
        return p

    def write(self, p: str, text: str) -> None:
        write(self.checked(p), text)

    def change_dirs(self) -> list[str]:
        """Every change folder relative to changes/, active ones first, then
        archived ones, each group sorted."""
        out = []
        if os.path.isdir(self.changes_dir):
            for d in sorted(os.listdir(self.changes_dir)):
                if ACTIVE_DIR.match(d) and os.path.isfile(self.path(d, "change.md")):
                    out.append(d)
        arch = self.path("archive")
        if os.path.isdir(arch):
            for d in sorted(os.listdir(arch)):
                if ARCHIVED_DIR.match(d) and os.path.isfile(os.path.join(arch, d, "change.md")):
                    out.append(os.path.join("archive", d))
        return out


def number_of(d: str) -> str:
    """The change number of a folder, active or archived."""
    name = os.path.basename(d)
    m = ARCHIVED_DIR.match(name)
    return m.group(2) if m else name[:4]


def parse_list(v: str) -> list[str] | None:
    v = v.strip()
    if not (v.startswith("[") and v.endswith("]")):
        return None
    return [x.strip() for x in v[1:-1].split(",") if x.strip()]


def sections(text: str) -> dict[str, str]:
    """The body of each `## ` section of a Markdown file, by heading."""
    out, cur, buf = {}, None, []
    for line in text.split("\n"):
        if line.startswith("## "):
            if cur:
                out[cur] = "\n".join(buf)
            cur, buf = line[3:].strip(), []
        elif cur:
            buf.append(line)
    if cur:
        out[cur] = "\n".join(buf)
    return out


def count_open_decisions(text: str) -> int:
    """Count the open decisions in the body of an "Open decisions" section. A
    decision is a list item at the start of a line or a data row of a Markdown
    table. A table's header row, its separator row, and lines inside a fenced
    code block are not decisions. A section that opens with "None" holds none."""
    text = text.strip()
    if not text or re.match(r"(?i)^none\b", text):
        return 0
    lines, fenced = [], False
    for line in text.split("\n"):
        if line.lstrip().startswith("```"):
            fenced = not fenced
        elif not fenced:
            lines.append(line)
    n = 0
    for i, line in enumerate(lines):
        if re.match(r"^(\d+\.|-) ", line):
            n += 1
        elif line.startswith("|") and not TABLE_SEPARATOR.match(line):
            if not (i + 1 < len(lines) and TABLE_SEPARATOR.match(lines[i + 1])):
                n += 1
    return n


def load(tree: Tree) -> tuple[dict, dict, list[str]]:
    """Read every change and its steps. Returns the changes by number, the
    steps by identifier, and the format problems found while reading."""
    changes, steps, errors = {}, {}, []
    for d in tree.change_dirs():
        num = number_of(d)
        text = read(tree.path(d, "change.md"))
        tm = re.search(r"^# (.*)$", text, re.M)
        m = STATUS_LINE.search(text)
        status = m.group(1) if m else None
        if status not in CHANGE_STATUS:
            errors.append(f"{d}: status line missing or status {status!r} unknown")
        if re.search(r"(?m)^### \d{4}\.S", text):
            errors.append(f"{d}: change.md holds step entries; they belong in steps.md")
        if num in changes:
            errors.append(f"{d}: number {num} is also used by {changes[num]['dir']}")
        dp = tree.path(d, "decisions.md")
        open_text = sections(read(dp)).get("Open decisions", "") if os.path.exists(dp) else ""
        changes[num] = {
            "dir": d,
            "title": tm.group(1).strip() if tm else os.path.basename(d),
            "status": status,
            "open": count_open_decisions(open_text),
            "steps": [],
            "archived": d.startswith("archive"),
        }
        sp = tree.path(d, "steps.md")
        if os.path.exists(sp):
            load_steps(d, num, sp, changes[num], steps, errors)
    return changes, steps, errors


def load_steps(d: str, num: str, sp: str, change: dict, steps: dict, errors: list[str]) -> None:
    lines = read(sp).split("\n")
    in_steps = False
    for i, line in enumerate(lines):
        if line.startswith("## "):
            in_steps = line.strip() == "## Steps"
        hm = HEAD.match(line)
        if not hm:
            if re.match(r"^### \d{4}\.S", line):
                errors.append(f"{d}: malformed step heading: {line}")
            continue
        sid = f"{hm.group(1)}.S{hm.group(2)}"
        if not in_steps:
            errors.append(f"{d}: step {sid} sits outside the Steps section")
        if hm.group(1) != num:
            errors.append(f"{d}: step {sid} is numbered for another change")
        fields, j = {}, i + 1
        while j < len(lines) and FIELD.match(lines[j]):
            k, v = FIELD.match(lines[j]).groups()
            fields[k] = (v, j)
            j += 1
        errors.extend(field_problems(sid, fields))
        if sid in steps:
            errors.append(f"{sid}: defined twice")

        def items(k):
            return parse_list(fields.get(k, ("",))[0]) or []

        steps[sid] = {
            "change": num,
            "title": hm.group(3).strip(),
            "status": fields.get("status", (None,))[0],
            "status_line": fields.get("status", (None, None))[1],
            "file": sp,
            "deps": items("depends-on"),
            "closes": items("closes"),
            "ruled_ready": fields.get("ruled-ready", (None,))[0],
        }
        change["steps"].append(sid)


def field_problems(sid: str, fields: dict) -> list[str]:
    """The format problems of one step entry's fields."""
    out = []
    for k in fields:
        if k not in FIELDS:
            out.append(f"{sid}: field {k!r} unknown")
    st = fields.get("status", (None,))[0]
    if st not in STEP_STATUS:
        out.append(f"{sid}: status {st!r} unknown")
    if "ruled-ready" in fields and not re.match(r"^\d{4}-\d{2}-\d{2}, \S", fields["ruled-ready"][0]):
        out.append(f"{sid}: ruled-ready must read `<date>, <reason>`, starting with the date of the owner's ruling")
    for k in LIST_FIELDS:
        if k in fields and parse_list(fields[k][0]) is None:
            out.append(f"{sid}: field {k} is not a [list]")
    lanes = parse_list(fields.get("lanes", ("",))[0]) or []
    if not lanes:
        out.append(f"{sid}: lanes missing")
    for lane in lanes:
        if lane not in LANES:
            out.append(f"{sid}: lane {lane!r} unknown")
    if len(set(lanes)) != len(lanes):
        out.append(f"{sid}: a lane is listed twice")
    for ref in parse_list(fields.get("closes", ("",))[0]) or []:
        if not ISSUE_REF.match(base(ref)):
            out.append(f"{sid}: closes entry {ref!r} is not a GitHub issue written `#<number>`")
    return out


# ---------------------------------------------------------------- checking


def status_problem(status: str, step_states: list[str], n_open: int = 0) -> str | None:
    """Why a change status disagrees with its open decisions and its steps'
    statuses, or None when it agrees."""
    started = any(s in ("Building", "Landed") for s in step_states)
    done = bool(step_states) and all(s in DONE for s in step_states)
    if status in ("Draft", "Decided") and started:
        return f"status {status} but a step has started"
    if status == "Decided" and n_open:
        return f"status Decided but {n_open} open decisions remain"
    if status == "In progress" and not started:
        return "status In progress but no step has started"
    if status == "Implemented" and not done:
        return "status Implemented but a step is open"
    return None


def change_problem(change: dict, steps: dict, states: dict[str, str]) -> str | None:
    """status_problem for a change whose steps have the given states. A `Draft`
    change may build the steps the owner ruled ready."""
    sids = change["steps"]
    p = status_problem(change["status"], [states[s] for s in sids], change["open"])
    if p and change["status"] == "Draft":
        others = [states[s] for s in sids if not steps[s]["ruled_ready"]]
        if not status_problem("Draft", others):
            return None
    return p


def check(changes: dict, steps: dict, errors: list[str]) -> list[str]:
    """Every problem of the records: the format problems load found, then
    numbering, statuses, dependencies, and cycles."""
    errors = list(errors)
    states = {sid: s["status"] for sid, s in steps.items()}
    for c in changes.values():
        ns = [int(s.split(".S")[1]) for s in c["steps"]]
        if ns != list(range(1, len(ns) + 1)):
            errors.append(f"{c['dir']}: steps are not numbered S1 to S{len(ns)} in order: {ns}")
        p = change_problem(c, steps, states)
        if p:
            errors.append(f"{c['dir']}: {p}")
    for sid, s in steps.items():
        for dep in s["deps"]:
            d = base(dep)
            if not STEP_REF.match(d):
                errors.append(f"{sid}: dependency {dep!r} is not a step identifier")
            elif d not in steps:
                errors.append(f"{sid}: dependency {d} does not exist")
            elif d == sid:
                errors.append(f"{sid}: depends on itself")
    for comp in components(steps, partial=False):
        if len(comp) > 1:
            errors.append("dependency cycle among: " + ", ".join(comp))
    return errors


def components(steps: dict, partial: bool) -> list[list[str]]:
    """The strongly connected components of the dependency graph that hold a
    cycle. With partial=False only whole-step edges count; with partial=True
    every edge does. Iterative Tarjan, so a long chain cannot overflow the
    stack."""
    graph = {
        n: sorted({base(d) for d in s["deps"] if base(d) in steps and (partial or not d.endswith(PART))})
        for n, s in steps.items()
    }
    index, low, on, stack, out = {}, {}, set(), [], []
    for root in sorted(graph):
        if root in index:
            continue
        work = [(root, 0)]
        while work:
            v, i = work.pop()
            if i == 0:
                index[v] = low[v] = len(index)
                stack.append(v)
                on.add(v)
            if i < len(graph[v]):
                work.append((v, i + 1))
                w = graph[v][i]
                if w not in index:
                    work.append((w, 0))
                elif w in on:
                    low[v] = min(low[v], index[w])
                continue
            if low[v] == index[v]:
                comp = []
                while True:
                    w = stack.pop()
                    on.discard(w)
                    comp.append(w)
                    if w == v:
                        break
                if len(comp) > 1 or v in graph[v]:
                    out.append(sorted(comp))
            if work:
                parent = work[-1][0]
                low[parent] = min(low[parent], low[v])
    return sorted(out)


def warnings(steps: dict) -> list[str]:
    """Cycles that close only through partial dependencies. They are allowed,
    because the waiting parts can land after the rest, but worth a look."""
    whole = {tuple(c) for c in components(steps, partial=False)}
    return [
        "steps that wait on each other through partial dependencies: " + ", ".join(c)
        for c in components(steps, partial=True)
        if tuple(c) not in whole and len(c) > 1
    ]


# ---------------------------------------------------------------- programs


def unquote(v: str) -> str:
    """An inline YAML scalar without a trailing comment or its quotes."""
    v = re.sub(r"\s+#.*$", "", v).strip()
    if len(v) >= 2 and v[0] == v[-1] and v[0] in "\"'":
        v = v[1:-1]
    return v.strip()


def scalar(lines: list[str], i: int, indent: int) -> tuple[str, int]:
    """The value of the key on lines[i]: an inline value, or a folded (`>`,
    `>-`) or literal (`|`, `|-`) block whose lines are indented deeper than
    `indent`. Returns the value and the index of the next line to read."""
    v = lines[i].split(":", 1)[1].strip()
    if v not in (">", ">-", "|", "|-"):
        return unquote(v), i + 1
    j, body = i + 1, []
    while j < len(lines) and (not lines[j].strip() or len(lines[j]) - len(lines[j].lstrip()) > indent):
        body.append(lines[j].strip())
        j += 1
    sep = " " if v.startswith(">") else "\n"
    return sep.join(x for x in body if x), j


def parse_program(text: str, fn: str) -> dict:
    """The front matter of a program file. This reads the subset of YAML that
    changes/README.md shows, so the script needs no YAML library."""
    prog = {"name": fn[:-3], "file": fn, "goal": "", "members": [], "milestones": [], "current": None}
    lines = text.split("\n")
    if not lines or lines[0].strip() != "---":
        return prog
    end = next((k for k in range(1, len(lines)) if lines[k].strip() == "---"), len(lines))
    lines, cur, i = lines[1:end], None, 0
    while i < len(lines):
        line = lines[i]
        top = re.match(r"^(program|goal|members|current):", line)
        item = re.match(r"^\s+- id:(.*)$", line)
        key = re.match(r"^\s+(title|steps|exit):", line)
        if top:
            v, i = scalar(lines, i, 0)
            k = top.group(1)
            if k == "program":
                prog["name"] = v
            elif k == "goal":
                prog["goal"] = v
            elif k == "members":
                prog["members"] = [unquote(x) for x in parse_list(v) or []]
            else:
                prog["current"] = v
            continue
        if item:
            cur = {"id": unquote(item.group(1)), "title": "", "refs": [], "exit": ""}
            prog["milestones"].append(cur)
        elif cur is not None and key:
            v, i = scalar(lines, i, len(line) - len(line.lstrip()))
            if key.group(1) == "steps":
                cur["refs"] = [unquote(x) for x in parse_list(v) or []]
            else:
                cur[key.group(1)] = v
            continue
        i += 1
    return prog


def programs(tree: Tree) -> list[dict]:
    pd = tree.path("programs")
    if not os.path.isdir(pd):
        return []
    return [parse_program(read(os.path.join(pd, fn)), fn) for fn in sorted(os.listdir(pd)) if fn.endswith(".md")]


# ---------------------------------------------------------------- board

BOARD_ORDER = ["Building", "Ready", "Waiting on decisions", "Blocked", "Landed", "Cancelled"]


def slug(text: str) -> str:
    """The anchor GitHub gives a heading."""
    t = text.strip().lower().replace("`", "")
    t = re.sub(r"\[([^\]]*)\]\([^)]*\)", r"\1", t)
    t = re.sub(r"[^\w\- ]", "", t)
    return t.replace(" ", "-")


def classify(sid: str, changes: dict, steps: dict) -> str:
    """A step's state on the board. A partial dependency does not block."""
    s = steps[sid]
    if s["status"] in DONE or s["status"] == "Building":
        return s["status"]
    if any(d in steps and steps[d]["status"] not in DONE for d in s["deps"]):
        return "Blocked"
    if changes[s["change"]]["status"] == "Draft" and not s["ruled_ready"]:
        return "Waiting on decisions"
    return "Ready"


def waiting_on(sid: str, state: str, steps: dict) -> str:
    s = steps[sid]
    parts = []
    if state == "Blocked":
        parts.append(", ".join(d for d in s["deps"] if d in steps and steps[d]["status"] not in DONE))
    elif state == "Waiting on decisions":
        parts.append(f"{s['change']} is `Draft`")
    if state not in DONE:
        partial = [base(d) for d in s["deps"] if d.endswith(PART) and steps.get(base(d), {}).get("status") not in DONE]
        if partial:
            parts.append("a part waits on " + ", ".join(partial))
    return "; ".join(parts)


def step_table(sids: list[str], changes: dict, steps: dict) -> list[str]:
    out = ["| Step | Title | State | Waiting on |", "| :-- | :-- | :-- | :-- |"]
    states = {sid: classify(sid, changes, steps) for sid in sids}
    for sid in sorted(sids, key=lambda x: (BOARD_ORDER.index(states[x]), x)):
        s, st = steps[sid], states[sid]
        anchor = slug(f"{sid} {s['title']}")
        link = f"[{sid}]({changes[s['change']]['dir']}/steps.md#{anchor})"
        out.append(f"| {link} | {s['title']} | {st} | {waiting_on(sid, st, steps)} |")
    return out


def milestone_section(m: dict, current: str | None, active: list[str], placed: set, changes: dict, steps: dict) -> list[str]:
    """One milestone of a program. A step appears under the first milestone
    that names it; a change number in `steps` stands for all its steps."""
    sids, unresolved = [], []
    for r in m["refs"]:
        if r in steps:
            sids.append(r)
        elif r in changes and changes[r]["steps"]:
            sids += changes[r]["steps"]
        else:
            unresolved.append(r)
    sids = [s for s in dict.fromkeys(sids) if s in active and s not in placed]
    placed.update(sids)
    out = [f"### {m['id']}: {m['title']}" + (" (current)" if m["id"] == current else ""), ""]
    if m["exit"]:
        out += [f"Exit: {m['exit']}", ""]
    if unresolved:
        out += ["Not yet resolved to steps: " + "; ".join(unresolved) + ".", ""]
    if sids:
        out += step_table(sids, changes, steps) + [""]
    elif not unresolved:
        out += ["No open step is assigned to this milestone.", ""]
    return out


def render_board(tree: Tree, changes: dict, steps: dict) -> str:
    active = [s for s in steps if not changes[steps[s]["change"]]["archived"]]
    counts = {k: 0 for k in BOARD_ORDER}
    for sid in active:
        counts[classify(sid, changes, steps)] += 1
    out = [
        "# Board",
        "",
        "Generated by `python3 scripts/changes/changes.py board` from the step entries of every change "
        "and from the programs under `programs/`. Do not edit it by hand.",
        "",
        "A step is ready when every step it depends on has landed or been cancelled and its change is not "
        "`Draft`. A step of a `Draft` change waits on that change's open decisions, unless the owner rules "
        "that none of them touches it. A dependency of part of a step does not block the step, and the "
        "step's row names the step that the waiting part follows. Archived changes are left out.",
        "",
        "## Summary",
        "",
        "| State | Steps |",
        "| :-- | --: |",
    ]
    out += [f"| {k} | {counts[k]} |" for k in BOARD_ORDER] + [""]
    placed: set = set()
    for prog in programs(tree):
        out += [f"## Program {prog['name']}", ""]
        if prog["goal"]:
            out += [f"Goal: {prog['goal']}", ""]
        for m in prog["milestones"]:
            out += milestone_section(m, prog["current"], active, placed, changes, steps)
    rest = [s for s in active if s not in placed]
    if rest:
        out += ["## Not yet in a milestone", ""] + step_table(rest, changes, steps) + [""]
    out += ["## Changes", ""]
    open_changes = [(n, c) for n, c in sorted(changes.items()) if not c["archived"]]
    if not open_changes:
        out += ["No change is open.", ""]
        return "\n".join(out)
    out += ["| Change | Title | Status | Steps landed | Open decisions |", "| :-- | :-- | :-- | :-- | --: |"]
    for num, c in open_changes:
        landed = sum(1 for s in c["steps"] if steps[s]["status"] == "Landed")
        out.append(
            f"| [{num}]({c['dir']}/change.md) | {c['title']} | `{c['status']}` | "
            f"{landed} of {len(c['steps'])} | {c['open']} |"
        )
    out.append("")
    return "\n".join(out)


# ---------------------------------------------------------------- edits

TEMPLATE = {
    "change.md": """# {title}

Status: `Draft`, revision 1, {date}.

## Problem

## Scope

## Terms

| Term | Meaning |
| :-- | :-- |

## High-level design

## Current state

## Detailed design

## Worked example

## Limits, and alternatives rejected

## Specification changes

## Documentation

## Tests
""",
    "decisions.md": """# Decisions: {number} {title}

## Open decisions

None.

## Decisions
""",
    "steps.md": """# Steps: {number} {title}

## Validation owed

## Steps
""",
    "review-history.md": """# Review history: {number} {title}

- {date}, revision 1. Created.
""",
}


def next_number(tree: Tree) -> str:
    """The number after the highest change folder, active or archived, and the
    highest proposal under proposals/. Numbers are never reused."""
    nums = [0]
    if os.path.isdir(tree.changes_dir):
        nums += [int(m.group(1)) for d in os.listdir(tree.changes_dir) if (m := ACTIVE_DIR.match(d))]
    arch = tree.path("archive")
    if os.path.isdir(arch):
        nums += [int(m.group(2)) for d in os.listdir(arch) if (m := ARCHIVED_DIR.match(d))]
    pdir = os.path.join(tree.root, "proposals")
    if os.path.isdir(pdir):
        nums += [int(m.group(1)) for f in os.listdir(pdir) if (m := PROPOSAL_FILE.match(f))]
    return f"{max(nums) + 1:04d}"


def cmd_new(tree: Tree, slug_: str, title: str | None, today: str) -> str:
    if not re.fullmatch(r"[a-z0-9]+(-[a-z0-9]+)*", slug_):
        raise Error(f"slug {slug_!r} is not lowercase words joined by hyphens")
    number = next_number(tree)
    d = tree.checked(tree.path(f"{number}-{slug_}"))
    os.makedirs(d)
    title = title or slug_.replace("-", " ").capitalize()
    for fn, t in TEMPLATE.items():
        tree.write(os.path.join(d, fn), t.format(title=title, number=number, date=today))
    return f"{number}-{slug_}"


def cmd_status(tree: Tree, number: str, status: str, today: str) -> None:
    if status not in CHANGE_STATUS:
        raise Error(f"status {status!r} is not one of {CHANGE_STATUS}")
    changes, steps, _ = load(tree)
    if number not in changes:
        raise Error(f"no change numbered {number}")
    c = changes[number]
    p = status_problem(status, [steps[s]["status"] for s in c["steps"]], c["open"])
    if p:
        raise Error(f"{number}: {p}")
    path = tree.path(c["dir"], "change.md")
    text = read(path)
    m = STATUS_LINE.search(text)
    if not m:
        raise Error(f"{c['dir']}/change.md has no status line to set")
    text = text[: m.start()] + f"Status: `{status}`, revision {m.group(2)}, {today}." + text[m.end() :]
    tree.write(path, text)


def cmd_step(tree: Tree, sid: str, status: str) -> str | None:
    """Set a step's status. Returns a note when the change's status no longer
    agrees with its steps."""
    if status not in STEP_STATUS:
        raise Error(f"status {status!r} is not one of {STEP_STATUS}")
    changes, steps, _ = load(tree)
    if sid not in steps:
        raise Error(f"no step {sid}")
    s = steps[sid]
    if s["status_line"] is None:
        raise Error(f"{sid} has no status field to set")
    lines = read(s["file"]).split("\n")
    lines[s["status_line"]] = f"- status: {status}"
    tree.write(s["file"], "\n".join(lines))
    c = changes[s["change"]]
    states = {x: steps[x]["status"] for x in c["steps"]}
    states[sid] = status
    p = change_problem(c, steps, states)
    if not p:
        return None
    return f"{c['dir']}: change status `{c['status']}` now disagrees with its steps ({p}); set it with `status`"


# ---------------------------------------------------------------- links


def anchors(text: str) -> set[str]:
    """The anchors GitHub generates for a Markdown file's headings, with
    explicit `{#id}` and `<a id>` anchors."""
    seen, out, fence = {}, set(), False
    for line in text.split("\n"):
        if line.lstrip().startswith("```"):
            fence = not fence
            continue
        if fence:
            continue
        m = re.match(r"^#{1,6} (.*?)\s*(\{#([^}]*)\})?\s*$", line)
        if m:
            s = slug(m.group(1))
            n = seen.get(s, 0)
            out.add(s if n == 0 else f"{s}-{n}")
            seen[s] = n + 1
            if m.group(3):
                out.add(m.group(3))
    out.update(re.findall(r'<a id="([^"]+)"', text))
    return out


def md_files(tree: Tree, top: str = "changes") -> list[str]:
    out = []
    for d, dirs, fs in os.walk(os.path.join(tree.root, top)):
        dirs[:] = sorted(x for x in dirs if x not in (".git", "node_modules"))
        out += [os.path.join(d, f) for f in sorted(fs) if f.endswith(".md")]
    return out


def broken_links(tree: Tree, files: list[str]) -> list[tuple[str, str, str]]:
    """Each relative link whose file or anchor does not exist, as (file,
    target, "file" or "anchor")."""
    out, cache = [], {}
    for f in files:
        for m in LINK.finditer(CODE.sub("", read(f))):
            target = m.group(2)
            if re.match(r"^[a-z]+:", target):
                continue
            path, _, frag = target.partition("#")
            dest = os.path.normpath(os.path.join(os.path.dirname(f), path)) if path else f
            if not os.path.exists(dest):
                out.append((os.path.relpath(f, tree.root), target, "file"))
                continue
            if frag and dest.endswith(".md"):
                if dest not in cache:
                    cache[dest] = anchors(read(dest))
                if frag not in cache[dest]:
                    out.append((os.path.relpath(f, tree.root), target, "anchor"))
    return out


def rewrite_links(text: str, fix) -> str:
    """Apply fix to every link outside code spans and fenced blocks."""
    out, last = [], 0
    for c in CODE.finditer(text):
        out.append(LINK.sub(fix, text[last : c.start()]))
        out.append(c.group(0))
        last = c.end()
    out.append(LINK.sub(fix, text[last:]))
    return "".join(out)


def repo_md(tree: Tree) -> list[str]:
    """The Markdown files whose links an archive move may rewrite: every file
    git tracks, and every file under changes/, tracked or not."""
    files = set(md_files(tree))
    try:
        r = subprocess.run(["git", "ls-files", "*.md"], cwd=tree.root, capture_output=True, text=True, check=True)
        files.update(os.path.join(tree.root, p) for p in r.stdout.split("\n") if p)
    except (OSError, subprocess.CalledProcessError):
        files.update(md_files(tree, "."))
    return sorted({os.path.normpath(f) for f in files})


def move_folder(tree: Tree, old_rel: str, new_rel: str) -> None:
    """Move a folder under changes/ and rewrite every relative link into it,
    out of it, and within it."""
    old_abs = os.path.normpath(tree.path(old_rel))
    new_abs = os.path.normpath(tree.path(new_rel))

    def mapped(p: str) -> str:
        p = os.path.normpath(p)
        if p == old_abs or p.startswith(old_abs + os.sep):
            return new_abs + p[len(old_abs) :]
        return p

    files = repo_md(tree)
    moving = [f for f in files if f.startswith(old_abs + os.sep)]
    staying = [f for f in files if f not in moving and os.path.exists(f)]

    def fixer(src_old: str, src_new: str):
        def fix(m):
            target = m.group(2)
            if re.match(r"^[a-z]+:", target) or target.startswith("#"):
                return m.group(0)
            path, sep, frag = target.partition("#")
            dest = os.path.normpath(os.path.join(os.path.dirname(src_old), path))
            new_dest = mapped(dest)
            if new_dest == dest and src_old == src_new:
                return m.group(0)
            rel = os.path.relpath(new_dest, os.path.dirname(src_new))
            if path.endswith("/") and not rel.endswith("/"):
                rel += "/"
            return f"{m.group(1)}{rel}{sep}{frag}{m.group(3)}"

        return fix

    tree.checked(old_abs)
    tree.checked(new_abs)
    for f in staying:
        text = read(f)
        out = rewrite_links(text, fixer(f, f))
        if out != text:
            tree.write(f, out)
    os.makedirs(os.path.dirname(new_abs), exist_ok=True)
    tree.checked(new_abs)
    moved = subprocess.run(["git", "mv", old_abs, new_abs], cwd=tree.root, capture_output=True)
    if moved.returncode:
        os.rename(old_abs, new_abs)
    for f in moving:
        nf = mapped(f)
        text = read(nf)
        out = rewrite_links(text, fixer(f, nf))
        if out != text:
            tree.write(nf, out)


def cmd_archive(tree: Tree, number: str, today: str) -> str:
    changes, _, _ = load(tree)
    if number not in changes:
        raise Error(f"no change numbered {number}")
    c = changes[number]
    if c["archived"]:
        raise Error(f"{number} is already archived")
    if c["status"] not in ("Implemented", "Cancelled"):
        raise Error(f"{number} is `{c['status']}`; only an Implemented or Cancelled change is archived")
    new_rel = os.path.join("archive", f"{today}-{c['dir']}")
    move_folder(tree, c["dir"], new_rel)
    return new_rel


# ---------------------------------------------------------------- main


def run_check(tree: Tree) -> int:
    changes, steps, errors = load(tree)
    errors = check(changes, steps, errors)
    for e in errors:
        print(e)
    for w in warnings(steps):
        print("warning: " + w)
    print(f"{len(steps)} steps in {len(changes)} changes; {len(errors)} problems")
    return 1 if errors else 0


def run_board(tree: Tree, check_only: bool) -> int:
    changes, steps, _ = load(tree)
    text = render_board(tree, changes, steps)
    target = tree.path("BOARD.md")
    if check_only:
        current = read(target) if os.path.exists(target) else ""
        if current != text:
            print("changes/BOARD.md is out of date; run `python3 scripts/changes/changes.py board`")
            return 1
        return 0
    os.makedirs(tree.changes_dir, exist_ok=True)
    tree.write(target, text)
    return 0


def run_links(tree: Tree, baseline: str | None, write_baseline: str | None) -> int:
    def key(f: str, t: str) -> tuple[str, str]:
        # A change's files keyed by folder, so a baseline survives moving a
        # link between the change's own files.
        return re.sub(r"/(change|decisions|steps|review-history)\.md$", "/", f), t

    found = broken_links(tree, md_files(tree))
    if write_baseline:
        with open(write_baseline, "w", encoding="utf-8") as f:
            json.dump(sorted({key(f_, t) for f_, t, _ in found}), f, indent=1)
    if baseline:
        with open(baseline, encoding="utf-8") as f:
            known = {tuple(x) for x in json.load(f)}
        new = [x for x in found if key(x[0], x[1]) not in known]
        for x in new:
            print(*x, sep=" | ")
        print(f"{len(found)} broken links; {len(new)} not in the baseline")
        return 1 if new else 0
    for x in found:
        print(*x, sep=" | ")
    print(f"{len(found)} broken links")
    return 0


def main(argv: list[str] | None = None) -> int:
    ap = argparse.ArgumentParser(prog="changes.py", description="Commands over the change records under changes/.")
    ap.add_argument("--root", default=".")
    ap.add_argument("--today", default=datetime.date.today().isoformat())
    sub = ap.add_subparsers(dest="cmd", required=True)
    p = sub.add_parser("new")
    p.add_argument("slug")
    p.add_argument("title", nargs="?")
    p = sub.add_parser("status")
    p.add_argument("number")
    p.add_argument("status")
    p = sub.add_parser("step")
    p.add_argument("step")
    p.add_argument("status")
    p = sub.add_parser("archive")
    p.add_argument("number")
    sub.add_parser("check")
    p = sub.add_parser("board")
    p.add_argument("--check", action="store_true")
    p = sub.add_parser("links")
    p.add_argument("--baseline")
    p.add_argument("--write-baseline")
    a = ap.parse_args(argv)
    tree = Tree(a.root)
    try:
        if a.cmd == "new":
            print(cmd_new(tree, a.slug, a.title, a.today))
        elif a.cmd == "status":
            cmd_status(tree, a.number, a.status, a.today)
        elif a.cmd == "step":
            note = cmd_step(tree, a.step, a.status)
            if note:
                print(note)
        elif a.cmd == "archive":
            print(cmd_archive(tree, a.number, a.today))
        elif a.cmd == "check":
            return run_check(tree)
        elif a.cmd == "board":
            return run_board(tree, a.check)
        elif a.cmd == "links":
            return run_links(tree, a.baseline, a.write_baseline)
    except Error as e:
        print(f"error: {e}", file=sys.stderr)
        return 2
    return 0


if __name__ == "__main__":
    sys.exit(main())
