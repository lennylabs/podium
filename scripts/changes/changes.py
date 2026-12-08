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
import bisect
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
DATE = re.compile(r"^\d{4}-\d{2}-\d{2}$")
# Link destinations: an inline link `[t](dest)`, `[t](<dest>)`, or
# `[t](dest "title")`, and a reference definition `[r]: dest`. Group 2 is the
# destination as written, angle brackets included.
INLINE_LINK = re.compile(r"""(\]\()(<[^<>\n]*>|[^<)\s\]][^)\s\]]*)((?:\s+(?:"[^"\n]*"|'[^'\n]*'|\([^()\n]*\)))?\s*\))""")
REF_DEF = re.compile(r"(?m)^( {0,3}\[(?!\^)[^\]\n]+\]:[ \t]*)(<[^<>\n]*>|\S+)")
SCHEME = re.compile(r"^[A-Za-z][A-Za-z0-9+.-]*:")
CODE = re.compile(r"```.*?```|`[^`\n]*`", re.S)
# A Markdown table separator row, matched against the stripped line: cells of
# dashes with optional alignment colons, with or without a closing pipe. The
# line is stripped first so no two adjacent whitespace runs can backtrack
# against each other, which made a long line take quadratic time.
TABLE_SEPARATOR = re.compile(r"^\|(?:\s*:?-+:?\s*\|)*\s*:?-+:?\s*\|?$")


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


def is_separator(line: str) -> bool:
    return bool(TABLE_SEPARATOR.match(line.strip()))


def count_open_decisions(text: str) -> int:
    """Count the open decisions in the body of an "Open decisions" section.

    A section whose text starts with the word "None" holds none. Otherwise a
    decision is a line, outside a fenced code block, that starts in the first
    column with `- ` or `<digits>. `, or that starts in the first column with
    `|` and is a table data row: neither a separator row nor the row directly
    above one. An indented line, such as a nested bullet under an item, is not
    a decision."""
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
        elif line.startswith("|") and not is_separator(line):
            if not (i + 1 < len(lines) and is_separator(lines[i + 1])):
                n += 1
    return n


def open_decisions_problem(text: str) -> str | None:
    """Return a problem when the "Open decisions" section holds text that the
    counting rule would read wrongly: a heading, or text with no decision in
    the first column, which would count as none."""
    body = text.strip()
    if not body or re.match(r"(?i)^none\b", body):
        return None
    unfenced, fenced = [], False
    for line in body.split("\n"):
        if line.lstrip().startswith("```"):
            fenced = not fenced
        elif not fenced:
            unfenced.append(line)
    if re.search(r"(?m)^#{3,6} ", "\n".join(unfenced)):
        return "Open decisions holds a heading; write each open decision as one first-column list item or table row"
    if count_open_decisions(body) == 0:
        return "Open decisions holds text but no first-column list item or table row; write each open decision as one"
    return None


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
        problem = open_decisions_problem(open_text)
        if problem:
            errors.append(f"{d}/decisions.md: {problem}")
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
    elif all(x in LANES for x in lanes) and lanes != sorted(lanes, key=LANES.index):
        out.append(f"{sid}: lanes are not in the order {', '.join(LANES)}")
    closes = parse_list(fields.get("closes", ("",))[0]) or []
    for ref in closes:
        if not ISSUE_REF.match(base(ref)):
            out.append(f"{sid}: closes entry {ref!r} is not a GitHub issue written `#<number>`")
    issues = [base(r) for r in closes]
    for issue in sorted({x for x in issues if issues.count(x) > 1}):
        out.append(f"{sid}: closes lists {issue} more than once")
    return out


# ---------------------------------------------------------------- checking


def status_problem(status: str, step_states: list[str], n_open: int = 0) -> str | None:
    """Why a change status disagrees with its open decisions and its steps'
    statuses, or None when it agrees."""
    started = any(s in ("Building", "Landed") for s in step_states)
    if status in ("Draft", "Decided") and started:
        return f"status {status} but a step has started"
    if status == "Decided" and n_open:
        return f"status Decided but {n_open} open decisions remain"
    if status == "In progress" and not started:
        return "status In progress but no step has started"
    if status == "Implemented" and any(s not in DONE for s in step_states):
        return "status Implemented but a step is open"
    if status == "Implemented" and "Landed" not in step_states:
        return "status Implemented but no step has landed"
    if status == "Implemented" and n_open:
        return f"status Implemented but {n_open} open decisions remain; settle them, or cancel the change"
    return None


def change_problem(change: dict, steps: dict, states: dict[str, str], status: str | None = None) -> str | None:
    """status_problem for a change whose steps have the given states, under its
    own status or the given one. A `Draft` change may build the steps the owner
    ruled ready."""
    sids = change["steps"]
    status = status or change["status"]
    p = status_problem(status, [states[s] for s in sids], change["open"])
    if p and status == "Draft":
        others = [states[s] for s in sids if not steps[s]["ruled_ready"]]
        if not status_problem("Draft", others):
            return None
    return p


def open_whole_deps(sid: str, steps: dict) -> list[str]:
    """The whole-step dependencies of a step that have neither landed nor been
    cancelled, a dependency that names no step included."""
    return [d for d in steps[sid]["deps"] if not d.endswith(PART) and steps.get(d, {}).get("status") not in DONE]


def check(changes: dict, steps: dict, errors: list[str], progs: list[dict] | None = None) -> list[str]:
    """Every problem of the records: the format problems load found, then
    numbering, statuses, archive placement, dependencies, cycles, and the
    programs."""
    errors = list(errors)
    states = {sid: s["status"] for sid, s in steps.items()}
    for c in changes.values():
        ns = [int(s.split(".S")[1]) for s in c["steps"]]
        if ns != list(range(1, len(ns) + 1)):
            errors.append(f"{c['dir']}: steps are not numbered S1 to S{len(ns)} in order: {ns}")
        p = change_problem(c, steps, states)
        if p:
            errors.append(f"{c['dir']}: {p}")
        closed = c["status"] in ("Implemented", "Cancelled")
        if closed and not c["archived"]:
            errors.append(f"{c['dir']}: status {c['status']} but the change is not archived; run `archive`")
        if c["archived"] and not closed:
            errors.append(f"{c['dir']}: archived but status {c['status']}; only an Implemented or Cancelled change is archived")
    for sid, s in steps.items():
        for dep in s["deps"]:
            d = base(dep)
            if not STEP_REF.match(d):
                errors.append(f"{sid}: dependency {dep!r} is not a step identifier")
            elif d not in steps:
                errors.append(f"{sid}: dependency {d} does not exist")
            elif d == sid:
                errors.append(f"{sid}: depends on itself")
        if s["status"] == "Landed":
            for d in open_whole_deps(sid, steps):
                if d in steps:
                    errors.append(f"{sid}: Landed but its dependency {d} is {steps[d]['status']}")
    for comp in components(steps, partial=False):
        if len(comp) > 1:
            errors.append("dependency cycle among: " + ", ".join(comp))
    for prog in progs or []:
        errors += program_problems(prog, changes, steps)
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


def warnings(steps: dict, changes: dict | None = None) -> list[str]:
    """Cycles that close only through partial dependencies, which are allowed
    because the waiting parts can land after the rest, and Building steps that
    carry no ruled-ready mark while their change has open decisions, which are
    allowed when the step started before the decision arose. Both are worth a
    look."""
    whole = {tuple(c) for c in components(steps, partial=False)}
    out = [
        "steps that wait on each other through partial dependencies: " + ", ".join(c)
        for c in components(steps, partial=True)
        if tuple(c) not in whole and len(c) > 1
    ]
    for num, ch in sorted((changes or {}).items()):
        if ch["open"] and not ch["archived"]:
            building = [s for s in ch["steps"] if steps[s]["status"] == "Building" and not steps[s]["ruled_ready"]]
            if building:
                out.append(f"{ch['dir']}: {', '.join(building)} building with {ch['open']} open decisions and no ruled-ready mark; confirm the step started before the decisions arose, or that they do not touch it")
    return out


# ---------------------------------------------------------------- programs
#
# A program's front matter is read by a reader of the YAML subset that
# changes/README.md shows, so the script needs no YAML library. A form outside
# that subset is refused with its line number rather than dropped.

PROGRAM_KEYS = ("program", "goal", "members", "milestones", "current")
MILESTONE_KEYS = ("id", "title", "steps", "exit")
LIST_KEYS = ("members", "steps")
BLOCK_SCALAR = (">", ">-", "|", "|-")


def strip_comment(v: str) -> str:
    """v without a trailing YAML comment: a `#` at the start or after
    whitespace."""
    i = v.find("#")
    while i >= 0:
        if i == 0 or v[i - 1] in " \t":
            return v[:i].strip()
        i = v.find("#", i + 1)
    return v.strip()


def unquote(v: str) -> str:
    """An inline YAML scalar: a quoted value without its quotes, so a `#`
    inside the quotes stays, or a plain value without a trailing comment."""
    v = v.strip()
    if v[:1] not in ("'", '"'):
        return strip_comment(v)
    end = v.find(v[0], 1)
    if end < 0:
        raise Error(f"unterminated quote in {v!r}")
    if strip_comment(v[end + 1 :]):
        raise Error(f"text after the closing quote in {v!r}")
    return v[1:end]


def indent_of(line: str) -> int:
    n = len(line) - len(line.lstrip(" "))
    if line[n : n + 1] == "\t":
        raise Error(f"tab indentation in {line.strip()!r}; indent with spaces")
    return n


def skippable(line: str) -> bool:
    s = line.strip()
    return not s or s.startswith("#")


def split_key(s: str, n: int) -> tuple[str, str]:
    """The key and the inline value of a `key: value` line."""
    m = re.match(r"^([a-z]+):(\s.*)?$", s)
    if not m:
        raise Error(f"line {n}: expected `key: value`, found {s!r}")
    return m.group(1), (m.group(2) or "").strip()


def scalar_value(body: list[str], i: int, indent: int, v: str) -> tuple[str, int]:
    """The text value of the key on body[i]: inline, or a folded (`>`, `>-`)
    or literal (`|`, `|-`) block indented deeper than `indent`. Returns the
    value and the index of the next line to read."""
    if v not in BLOCK_SCALAR:
        if not v or v.startswith(("[", "{")):
            raise Error(f"line {i + 2}: expected text, found {v!r}")
        return unquote(v), i + 1
    j, lines = i + 1, []
    while j < len(body) and (not body[j].strip() or indent_of(body[j]) > indent):
        lines.append(body[j].strip())
        j += 1
    sep = " " if v.startswith(">") else "\n"
    return sep.join(x for x in lines if x), j


def list_value(body: list[str], i: int, indent: int, v: str) -> tuple[list[str], int]:
    """The list value of the key on body[i]: a flow list `[a, b]`, or a block
    list of `- a` lines indented deeper than `indent`."""
    if v:
        items = parse_list(strip_comment(v))
        if items is None:
            raise Error(f"line {i + 2}: expected a list, found {v!r}")
        return [unquote(x) for x in items], i + 1
    j, items = i + 1, []
    while j < len(body) and (skippable(body[j]) or indent_of(body[j]) > indent):
        s = body[j].strip()
        if not skippable(body[j]):
            if not s.startswith("- "):
                raise Error(f"line {j + 2}: expected a list item `- <value>`, found {s!r}")
            items.append(unquote(s[2:]))
        j += 1
    return items, j


def key_value(body: list[str], i: int, s: str, indent: int, target: dict, keys: tuple, seen: set) -> int:
    """Read the `key: value` text s, which starts on body[i], into target."""
    if s.startswith("{"):
        raise Error(f"line {i + 2}: a flow mapping is not supported; write one key per line")
    key, v = split_key(s, i + 2)
    if key not in keys:
        raise Error(f"line {i + 2}: unknown key {key!r}; expected one of {', '.join(keys)}")
    if key in seen:
        raise Error(f"line {i + 2}: key {key!r} given twice")
    seen.add(key)
    if key in LIST_KEYS:
        target[key], i = list_value(body, i, indent, v)
    else:
        target[key], i = scalar_value(body, i, indent, v)
    return i


def read_milestones(body: list[str], i: int, prog: dict) -> int:
    """Read the block list under `milestones:`, starting at body[i]."""
    item_indent = None
    while i < len(body):
        if skippable(body[i]):
            i += 1
            continue
        ind, s = indent_of(body[i]), body[i].strip()
        if ind == 0:
            break
        if not s.startswith("- ") or (item_indent is not None and ind != item_indent):
            raise Error(f"line {i + 2}: expected a milestone item `- id: <id>` at the indentation of the others")
        item_indent = ind
        m, seen, line = {"id": "", "title": "", "steps": [], "exit": ""}, set(), i + 2
        i = key_value(body, i, s[2:], ind + 2, m, MILESTONE_KEYS, seen)
        while i < len(body) and (skippable(body[i]) or indent_of(body[i]) > ind):
            if skippable(body[i]):
                i += 1
                continue
            if indent_of(body[i]) != ind + 2:
                raise Error(f"line {i + 2}: unexpected indentation")
            i = key_value(body, i, body[i].strip(), ind + 2, m, MILESTONE_KEYS, seen)
        if not m["id"]:
            raise Error(f"line {line}: a milestone has no id")
        prog["milestones"].append(m)
    return i


def read_front_matter(text: str, prog: dict) -> None:
    lines = text.split("\n")
    if lines[0].strip() != "---":
        raise Error("the file does not open with a `---` front matter block")
    end = next((k for k in range(1, len(lines)) if lines[k].strip() == "---"), None)
    if end is None:
        raise Error("the front matter is not closed with `---`")
    body, i, seen = lines[1:end], 0, set()
    while i < len(body):
        if skippable(body[i]):
            i += 1
            continue
        if indent_of(body[i]):
            raise Error(f"line {i + 2}: unexpected indentation")
        s = body[i].strip()
        key, v = split_key(s, i + 2)
        if key != "milestones":
            i = key_value(body, i, s, 0, prog, PROGRAM_KEYS, seen)
            continue
        if key in seen or v:
            raise Error(f"line {i + 2}: milestones must be given once, as a block list of `- id: <id>` items")
        seen.add(key)
        i = read_milestones(body, i + 1, prog)


def parse_program(text: str, fn: str) -> dict:
    """A program file's front matter. A form the reader cannot parse is
    recorded in `errors`, which check reports and board refuses."""
    prog = {"program": fn[:-3], "file": fn, "goal": "", "members": [], "milestones": [], "current": None, "errors": []}
    try:
        read_front_matter(text, prog)
    except Error as e:
        prog["errors"].append(f"programs/{fn}: {e}")
    return prog


def programs(tree: Tree) -> list[dict]:
    pd = tree.path("programs")
    if not os.path.isdir(pd):
        return []
    return [parse_program(read(os.path.join(pd, fn)), fn) for fn in sorted(os.listdir(pd)) if fn.endswith(".md")]


def program_problems(prog: dict, changes: dict, steps: dict) -> list[str]:
    """The problems of a program: what the reader refused, members that name
    no change, step references that name no step, a duplicate milestone id,
    and a current milestone that names none."""
    where = f"programs/{prog['file']}"
    out = list(prog["errors"])
    for member in prog["members"]:
        if member not in changes:
            out.append(f"{where}: member {member!r} names no change")
    ids = [m["id"] for m in prog["milestones"]]
    for mid in sorted({x for x in ids if ids.count(x) > 1}):
        out.append(f"{where}: milestone id {mid} is used more than once")
    for m in prog["milestones"]:
        for ref in m["steps"]:
            if ref not in steps:
                out.append(f"{where}: milestone {m['id']} lists {ref!r}, which names no step")
    if prog["current"] and prog["current"] not in ids:
        out.append(f"{where}: current milestone {prog['current']!r} names no milestone")
    return out


# ---------------------------------------------------------------- board

BOARD_ORDER = ["Building", "Ready", "Waiting on decisions", "Blocked", "Landed", "Cancelled"]


def slug(text: str) -> str:
    """The anchor GitHub gives a heading. The link pattern stops at the next
    bracket or parenthesis, so a line of unmatched brackets stays linear."""
    t = text.strip().lower().replace("`", "")
    t = re.sub(r"\[([^\[\]]*)\]\([^()]*\)", r"\1", t)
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


def cell(text: str) -> str:
    """Text for a Markdown table cell, with its pipes escaped."""
    return text.replace("|", "\\|")


def step_table(sids: list[str], changes: dict, steps: dict) -> list[str]:
    out = ["| Step | Title | State | Waiting on |", "| :-- | :-- | :-- | :-- |"]
    states = {sid: classify(sid, changes, steps) for sid in sids}
    for sid in sorted(sids, key=lambda x: (BOARD_ORDER.index(states[x]), x)):
        s, st = steps[sid], states[sid]
        anchor = slug(f"{sid} {s['title']}")
        link = f"[{sid}]({changes[s['change']]['dir']}/steps.md#{anchor})"
        out.append(f"| {link} | {cell(s['title'])} | {st} | {waiting_on(sid, st, steps)} |")
    return out


def milestone_section(m: dict, current: str | None, active: list[str], placed: set, changes: dict, steps: dict) -> list[str]:
    """One milestone of a program. A step appears under the first milestone
    that names it, and a reference that names no step is listed, which check
    also reports."""
    unresolved = [r for r in m["steps"] if r not in steps]
    sids = [s for s in dict.fromkeys(m["steps"]) if s in active and s not in placed]
    placed.update(sids)
    out = [f"### {m['id']}: {m['title']}" + (" (current)" if m["id"] == current else ""), ""]
    if m["exit"]:
        out += [f"Exit: {m['exit']}", ""]
    if unresolved:
        out += ["References that name no step: " + "; ".join(unresolved) + ".", ""]
    if sids:
        out += step_table(sids, changes, steps) + [""]
    elif not unresolved:
        out += ["No open step is assigned to this milestone.", ""]
    return out


def render_board(tree: Tree, changes: dict, steps: dict) -> str:
    progs = programs(tree)
    for prog in progs:
        if prog["errors"]:
            raise Error(prog["errors"][0] + "; fix the program, then run `check`")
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
    for prog in progs:
        out += [f"## Program {prog['program']}", ""]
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
            f"| [{num}]({c['dir']}/change.md) | {cell(c['title'])} | `{c['status']}` | "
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

None.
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
    p = change_problem(c, steps, {s: steps[s]["status"] for s in c["steps"]}, status)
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
    """Set a step's status. A step lands only after each step it wholly
    depends on has landed or been cancelled. Returns a note when the change's
    status no longer agrees with its steps."""
    if status not in STEP_STATUS:
        raise Error(f"status {status!r} is not one of {STEP_STATUS}")
    changes, steps, _ = load(tree)
    if sid not in steps:
        raise Error(f"no step {sid}")
    s = steps[sid]
    if s["status_line"] is None:
        raise Error(f"{sid} has no status field to set")
    waiting = open_whole_deps(sid, steps)
    if status == "Landed" and waiting:
        raise Error(f"{sid} cannot land before {', '.join(waiting)} has landed or been cancelled")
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
    explicit `{#id}` and `<a id>` anchors. The heading is split with string
    operations, so a long heading line stays linear."""
    seen, out, fence = {}, set(), False
    for line in text.split("\n"):
        if line.lstrip().startswith("```"):
            fence = not fence
            continue
        m = None if fence else re.match(r"^#{1,6} (.*)$", line.rstrip())
        if not m:
            continue
        heading = m.group(1)
        j = heading.rfind("{#")
        if heading.endswith("}") and j >= 0 and "}" not in heading[j + 2 : -1]:
            out.add(heading[j + 2 : -1])
            heading = heading[:j]
        s = slug(heading)
        n = seen.get(s, 0)
        out.add(s if n == 0 else f"{s}-{n}")
        seen[s] = n + 1
    out.update(re.findall(r'<a id="([^"]+)"', text))
    return out


def md_files(tree: Tree, top: str = "changes") -> list[str]:
    out = []
    for d, dirs, fs in os.walk(os.path.join(tree.root, top)):
        dirs[:] = sorted(x for x in dirs if x not in (".git", "node_modules"))
        out += [os.path.join(d, f) for f in sorted(fs) if f.endswith(".md")]
    return out


def link_matches(text: str) -> list[re.Match]:
    """Every inline link and reference definition outside code spans and
    fenced blocks, in order."""
    code = [(m.start(), m.end()) for m in CODE.finditer(text)]
    starts = [a for a, _ in code]

    def in_code(pos: int) -> bool:
        k = bisect.bisect_right(starts, pos) - 1
        return k >= 0 and pos < code[k][1]

    found = list(INLINE_LINK.finditer(text)) + list(REF_DEF.finditer(text))
    return sorted((m for m in found if not in_code(m.start())), key=lambda m: m.start())


def link_target(m: re.Match) -> str:
    raw = m.group(2)
    return raw[1:-1] if raw.startswith("<") else raw


def is_relative(target: str) -> bool:
    """A link to a file of the tree by relative path: not a URL, not rooted
    at `/`, and not an anchor in the same file."""
    return bool(target) and not (SCHEME.match(target) or target.startswith(("/", "#")))


def broken_links(tree: Tree, files: list[str]) -> list[tuple[str, str, str]]:
    """Each relative link or same-file anchor whose file or anchor does not
    exist, as (file, target, "file" or "anchor")."""
    out, cache = [], {}
    for f in files:
        for m in link_matches(read(f)):
            target = link_target(m)
            if not (is_relative(target) or target.startswith("#")):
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
    """Replace the target of every link outside code with fix(target), keeping
    angle brackets and titles; fix returns None to leave a link alone."""
    out, last = [], 0
    for m in link_matches(text):
        new = fix(link_target(m))
        if new is None:
            continue
        if m.group(2).startswith("<"):
            new = f"<{new}>"
        out += [text[last : m.start(2)], new]
        last = m.end(2)
    out.append(text[last:])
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


def plan_move(tree: Tree, old_abs: str, new_abs: str) -> tuple[list, list]:
    """The link rewrites a move of old_abs to new_abs needs, computed before
    anything is written: (path, text) for each file that stays, and (path,
    text) for each moved file at its new path."""

    def mapped(p: str) -> str:
        if p == old_abs or p.startswith(old_abs + os.sep):
            return new_abs + p[len(old_abs) :]
        return p

    def fixer(src_old: str, src_new: str):
        def fix(target: str) -> str | None:
            if not is_relative(target):
                return None
            path, sep, frag = target.partition("#")
            dest = os.path.normpath(os.path.join(os.path.dirname(src_old), path))
            new_dest = mapped(dest)
            if new_dest == dest and src_old == src_new:
                return None
            rel = os.path.relpath(new_dest, os.path.dirname(src_new))
            if path.endswith("/") and not rel.endswith("/"):
                rel += "/"
            return f"{rel}{sep}{frag}"

        return fix

    staying, moving = [], []
    for f in repo_md(tree):
        if not os.path.exists(f):
            continue
        nf = mapped(f)
        text = read(f)
        out = rewrite_links(text, fixer(f, nf))
        if nf != f:
            moving.append((f, nf, out if out != text else None))
        elif out != text:
            staying.append((f, out))
    return staying, moving


def move_folder(tree: Tree, old_rel: str, new_rel: str) -> None:
    """Move a folder under changes/ and rewrite every relative link into it,
    out of it, and within it. Every write is planned and checked before the
    first one, so a refusal leaves the tree untouched."""
    old_abs = os.path.normpath(tree.path(old_rel))
    new_abs = os.path.normpath(tree.path(new_rel))
    staying, moving = plan_move(tree, old_abs, new_abs)
    tree.checked(old_abs)
    tree.checked(new_abs)
    if os.path.lexists(new_abs):
        raise Error(f"{os.path.relpath(new_abs, tree.root)} already exists")
    for f, _ in staying:
        tree.checked(f)
    for f, nf, _ in moving:
        tree.checked(f)
        tree.checked(nf)
    for f, text in staying:
        write(f, text)
    os.makedirs(os.path.dirname(new_abs), exist_ok=True)
    moved = subprocess.run(["git", "mv", old_abs, new_abs], cwd=tree.root, capture_output=True)
    if moved.returncode:
        os.rename(old_abs, new_abs)
    for _, nf, text in moving:
        if text is not None:
            write(nf, text)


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
    arch = os.path.realpath(tree.path("archive"))
    if os.path.dirname(os.path.realpath(tree.path(new_rel))) != arch or arch != os.path.join(
        os.path.realpath(tree.changes_dir), "archive"
    ):
        raise Error(f"the destination {new_rel} resolves outside changes/archive/; refusing to archive")
    move_folder(tree, c["dir"], new_rel)
    return new_rel


# ---------------------------------------------------------------- main


def run_check(tree: Tree) -> int:
    changes, steps, errors = load(tree)
    errors = check(changes, steps, errors, programs(tree))
    for e in errors:
        print(e)
    for w in warnings(steps, changes):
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


def valid_date(v: str) -> None:
    """Refuse a --today that is not a calendar date written YYYY-MM-DD, since
    it becomes part of a status line and an archive folder name."""
    try:
        if not DATE.match(v):
            raise ValueError
        datetime.date.fromisoformat(v)
    except ValueError:
        raise Error(f"--today {v!r} is not a date written YYYY-MM-DD") from None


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
        valid_date(a.today)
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
