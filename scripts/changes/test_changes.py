#!/usr/bin/env python3
"""Tests for scripts/changes/changes.py.

Run from the repository root with the standard library only:

  python3 -m unittest discover -s scripts/changes
"""

from __future__ import annotations

import io
import os
import shutil
import sys
import tempfile
import time
import unittest
from contextlib import redirect_stderr, redirect_stdout

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import changes as C  # noqa: E402

PROGRAM = """---
program: "1.0"
goal: >-
  The 1.0 surface is implemented,
  and the specification states the result.
members: [0100, 0101]  # a comment
milestones:
  - id: M1
    title: Registry read path
    steps: [0100.S1]
    exit: The read path applies every rule, and the integration tests pass.
  - id: M2
    title: Nothing yet
    steps: []
    exit: >-
      Folded exit
      criteria.
current: M1
---

# Program 1.0
"""


def step(sid, title, status="Planned", deps=None, closes=None, lanes="specification, code", extra=None):
    out = [f"### {sid} {title}", f"- status: {status}", f"- lanes: [{lanes}]"]
    if deps:
        out.append(f"- depends-on: [{', '.join(deps)}]")
    if closes:
        out.append(f"- closes: [{', '.join(closes)}]")
    out += extra or []
    return "\n".join(out) + "\n\nDescription.\n"


class Fixture(unittest.TestCase):
    """A tree with two changes, a program, and proposals up to 0099."""

    def setUp(self):
        self.root = tempfile.mkdtemp()
        self.tree = C.Tree(self.root)
        os.makedirs(os.path.join(self.root, "changes", "programs"))
        os.makedirs(os.path.join(self.root, "proposals"))
        C.write(os.path.join(self.root, "proposals", "0099-old.md"), "# Old\n")
        C.write(os.path.join(self.root, "changes", "programs", "1.0.md"), PROGRAM)
        self.change(
            "0100-alpha",
            "Alpha",
            "Decided",
            [step("0100.S1", "One", closes=["#470"]), step("0100.S2", "Two", deps=["0100.S1"])],
        )
        self.change(
            "0101-beta",
            "Beta",
            "Draft",
            [step("0101.S1", "Uno", deps=["0100.S2 (part)"])],
            open_decisions="1. **A question.** Options.\n",
        )

    def tearDown(self):
        shutil.rmtree(self.root)

    def change(self, d, title, status, steps, open_decisions="None.\n"):
        p = os.path.join(self.root, "changes", d)
        os.makedirs(p, exist_ok=True)
        C.write(os.path.join(p, "change.md"), f"# {title}\n\nStatus: `{status}`, revision 1, 2026-01-01.\n\n## Problem\n\nText.\n")
        C.write(os.path.join(p, "decisions.md"), f"# Decisions\n\n## Open decisions\n\n{open_decisions}\n## Decisions\n")
        C.write(os.path.join(p, "steps.md"), "# Steps\n\n## Steps\n\n" + "\n".join(steps))

    def edit(self, rel, old, new):
        p = os.path.join(self.root, "changes", rel)
        text = C.read(p)
        self.assertIn(old, text)
        C.write(p, text.replace(old, new))

    def run_cli(self, *args):
        out, err = io.StringIO(), io.StringIO()
        with redirect_stdout(out), redirect_stderr(err):
            rc = C.main(["--root", self.root, "--today", "2026-02-03", *args])
        return rc, out.getvalue(), err.getvalue()

    def problems(self):
        changes, steps, errors = C.load(self.tree)
        return C.check(changes, steps, errors, C.programs(self.tree)), C.warnings(steps, changes)

    def board(self):
        self.assertEqual(self.run_cli("board")[0], 0)
        return C.read(os.path.join(self.root, "changes", "BOARD.md"))


class CheckTest(Fixture):
    def test_valid_tree_has_no_problems(self):
        self.assertEqual(self.problems(), ([], []))
        rc, out, _ = self.run_cli("check")
        self.assertEqual(rc, 0)
        self.assertIn("3 steps in 2 changes; 0 problems", out)

    def test_tree_without_changes_has_no_problems(self):
        shutil.rmtree(os.path.join(self.root, "changes"))
        rc, out, _ = self.run_cli("check")
        self.assertEqual(rc, 0)
        self.assertIn("0 steps in 0 changes; 0 problems", out)

    def test_unknown_statuses_lanes_and_fields_are_problems(self):
        self.change(
            "0102-gamma",
            "Gamma",
            "Started",
            [step("0102.S1", "X", status="Done", lanes="code, non-specification, code", extra=["- aliases: [G-1]"])],
        )
        text = "\n".join(self.problems()[0])
        self.assertIn("status 'Started' unknown", text)
        self.assertIn("0102.S1: status 'Done' unknown", text)
        self.assertIn("lane 'non-specification' unknown", text)
        self.assertIn("a lane is listed twice", text)
        self.assertIn("field 'aliases' unknown", text)

    def test_lanes_and_lists_are_required_in_list_form(self):
        self.change("0102-gamma", "Gamma", "Draft", [step("0102.S1", "X", lanes="")])
        self.edit("0102-gamma/steps.md", "- lanes: []", "- lanes: code")
        text = "\n".join(self.problems()[0])
        self.assertIn("field lanes is not a [list]", text)
        self.assertIn("lanes missing", text)

    def test_closes_lists_github_issues(self):
        self.change(
            "0102-gamma",
            "Gamma",
            "Draft",
            [step("0102.S1", "X", closes=["#12", "#13 (part)", "470", "F-26.2.11", "#x", "#0"])],
        )
        text = "\n".join(self.problems()[0])
        for bad in ("'470'", "'F-26.2.11'", "'#x'", "'#0'"):
            self.assertIn(f"closes entry {bad} is not a GitHub issue", text)
        self.assertNotIn("'#12'", text)
        self.assertNotIn("#13 (part)", text)

    def test_missing_dependency_self_dependency_and_numbering(self):
        self.change("0102-gamma", "Gamma", "Draft", [step("0102.S2", "X", deps=["0100.S9", "0102.S2", "nope"])])
        text = "\n".join(self.problems()[0])
        self.assertIn("dependency 0100.S9 does not exist", text)
        self.assertIn("0102.S2: depends on itself", text)
        self.assertIn("dependency 'nope' is not a step identifier", text)
        self.assertIn("not numbered S1 to S1", text)

    def test_whole_step_cycle_is_an_error_and_partial_cycle_a_warning(self):
        self.change("0102-gamma", "Gamma", "Draft", [step("0102.S1", "X", deps=["0102.S2"]), step("0102.S2", "Y", deps=["0102.S1"])])
        self.change(
            "0103-delta", "Delta", "Draft", [step("0103.S1", "X", deps=["0103.S2 (part)"]), step("0103.S2", "Y", deps=["0103.S1"])]
        )
        errors, warnings = self.problems()
        self.assertIn("dependency cycle among: 0102.S1, 0102.S2", errors)
        self.assertFalse(any("0103" in e for e in errors))
        self.assertEqual(warnings, ["steps that wait on each other through partial dependencies: 0103.S1, 0103.S2"])

    def test_a_long_chain_neither_cycles_nor_overflows(self):
        n = 3000
        self.change("0102-gamma", "Gamma", "Draft", [step(f"0102.S{i}", "X", deps=[f"0102.S{i + 1}"] if i < n else None) for i in range(1, n + 1)])
        self.assertEqual(self.problems(), ([], []))

    def test_change_status_must_agree_with_steps_and_decisions(self):
        self.change("0102-gamma", "Gamma", "Implemented", [step("0102.S1", "X", status="Landed"), step("0102.S2", "Y")])
        self.change("0103-delta", "Delta", "Decided", [step("0103.S1", "X", status="Building")])
        self.change("0104-eps", "Eps", "In progress", [step("0104.S1", "X")])
        self.change("0105-zeta", "Zeta", "Decided", [step("0105.S1", "X")], open_decisions="- **Open.** Options.\n")
        text = "\n".join(self.problems()[0])
        self.assertIn("0102-gamma: status Implemented but a step is open", text)
        self.assertIn("0103-delta: status Decided but a step has started", text)
        self.assertIn("0104-eps: status In progress but no step has started", text)
        self.assertIn("0105-zeta: status Decided but 1 open decisions remain", text)

    def test_step_entries_belong_in_the_steps_section_of_steps_md(self):
        self.edit("0100-alpha/change.md", "## Problem", "### 0100.S3 Stray\n\n## Problem")
        self.edit("0101-beta/steps.md", "## Steps", "## Validation owed\n\n### 0101.S2 Early\n- status: Planned\n- lanes: [code]\n\n## Steps")
        text = "\n".join(self.problems()[0])
        self.assertIn("belong in steps.md", text)
        self.assertIn("step 0101.S2 sits outside the Steps section", text)

    def test_ruled_ready_needs_a_date_and_a_reason(self):
        self.edit("0101-beta/steps.md", "- lanes: [specification, code]", "- lanes: [specification, code]\n- ruled-ready: soon")
        self.assertTrue(any("ruled-ready must read" in e for e in self.problems()[0]))

    def test_check_exits_nonzero_on_a_problem(self):
        self.change("0102-gamma", "Gamma", "Draft", [step("0102.S1", "X", deps=["nope"])])
        rc, out, _ = self.run_cli("check")
        self.assertEqual(rc, 1)
        self.assertIn("1 problems", out)


class BoardTest(Fixture):
    def test_board_classifies_steps_and_places_milestones(self):
        board = self.board()
        self.assertIn("## Program 1.0\n\nGoal: The 1.0 surface is implemented, and the specification states the result.\n", board)
        self.assertIn("### M1: Registry read path (current)\n\nExit: The read path applies every rule", board)
        self.assertIn("### M2: Nothing yet\n\nExit: Folded exit criteria.\n\nNo open step is assigned to this milestone.", board)
        self.assertIn("| [0100.S1](0100-alpha/steps.md#0100s1-one) | One | Ready |  |", board)
        self.assertIn("## Not yet in a milestone", board)
        self.assertIn("| [0100.S2](0100-alpha/steps.md#0100s2-two) | Two | Blocked | 0100.S1 |", board)
        self.assertIn(
            "| [0101.S1](0101-beta/steps.md#0101s1-uno) | Uno | Waiting on decisions | 0101 is `Draft`; a part waits on 0100.S2 |",
            board,
        )
        self.assertIn("| [0101](0101-beta/change.md) | Beta | `Draft` | 0 of 1 | 1 |", board)
        self.assertIn("| Ready | 1 |\n| Waiting on decisions | 1 |\n| Blocked | 1 |\n| Landed | 0 |", board)

    def test_a_partial_dependency_does_not_block(self):
        self.edit("0101-beta/change.md", "`Draft`", "`Decided`")
        self.edit("0101-beta/decisions.md", "1. **A question.** Options.", "None.")
        self.assertIn("| Uno | Ready | a part waits on 0100.S2 |", self.board())
        self.run_cli("step", "0100.S1", "Landed")
        self.run_cli("step", "0100.S2", "Landed")
        self.assertIn("| Uno | Ready |  |", self.board())

    def test_a_ruled_ready_step_of_a_draft_change_is_ready(self):
        self.edit("0101-beta/steps.md", "- lanes: [specification, code]", "- lanes: [specification, code]\n- ruled-ready: 2026-02-03, names only")
        self.assertEqual(self.problems()[0], [])
        self.assertIn("| Uno | Ready | a part waits on 0100.S2 |", self.board())

    def test_a_draft_change_may_build_only_its_ruled_ready_steps(self):
        self.edit("0101-beta/steps.md", "- status: Planned", "- status: Building")
        self.edit("0101-beta/steps.md", "- lanes: [specification, code]", "- lanes: [specification, code]\n- ruled-ready: 2026-02-03, names only")
        self.assertEqual(self.problems()[0], [])
        self.edit("0101-beta/steps.md", "- ruled-ready: 2026-02-03, names only\n", "")
        self.assertTrue(any("status Draft but a step has started" in e for e in self.problems()[0]))

    def test_board_counts_open_decisions_written_as_table_rows(self):
        C.write(
            os.path.join(self.root, "changes", "0101-beta", "decisions.md"),
            "# Decisions\n\n## Open decisions\n\nThe owner settles these.\n\n"
            "| ID | Question | Recommendation |\n| :-- | :-- | --: |\n| D1 | First? | (a) |\n| D2 | Second? | (b) |\n\n"
            "- **A list item beside the table.** Options.\n\n"
            "## Decisions\n\n| # | Question | Answer |\n| :-- | :-- | :-- |\n| 1 | Settled? | Yes |\n",
        )
        self.assertIn("| [0101](0101-beta/change.md) | Beta | `Draft` | 0 of 1 | 3 |", self.board())
        self.assertEqual(C.count_open_decisions("None.\n\n| ID | Q |\n| :-- | :-- |\n| D1 | x |\n"), 0)
        self.assertEqual(C.count_open_decisions("| ID | Q |\n|---|---|\n"), 0)
        self.assertEqual(C.count_open_decisions("1. **Q.** Options.\n\n```\n- not a decision\n| a | b |\n```\n"), 1)

    def test_board_check_detects_a_stale_board(self):
        self.assertEqual(self.run_cli("board", "--check")[0], 1)
        self.board()
        self.assertEqual(self.run_cli("board", "--check")[0], 0)
        self.run_cli("step", "0100.S1", "Landed")
        rc, out, _ = self.run_cli("board", "--check")
        self.assertEqual(rc, 1)
        self.assertIn("out of date", out)

    def test_board_is_deterministic(self):
        first = self.board()
        self.assertEqual(self.board(), first)

    def test_empty_board_without_changes_or_programs(self):
        shutil.rmtree(os.path.join(self.root, "changes"))
        os.makedirs(os.path.join(self.root, "changes"))
        board = self.board()
        for state in C.BOARD_ORDER:
            self.assertIn(f"| {state} | 0 |", board)
        self.assertTrue(board.endswith("## Changes\n\nNo change is open.\n"))
        self.assertNotIn("## Program", board)
        self.assertEqual(self.run_cli("board", "--check")[0], 0)

    def test_program_reader_handles_quotes_comments_and_folded_values(self):
        prog = C.parse_program(PROGRAM, "1.0.md")
        self.assertEqual(prog["errors"], [])
        self.assertEqual(prog["program"], "1.0")
        self.assertEqual(prog["members"], ["0100", "0101"])
        self.assertEqual(prog["current"], "M1")
        self.assertEqual([m["id"] for m in prog["milestones"]], ["M1", "M2"])
        self.assertEqual(prog["milestones"][0]["steps"], ["0100.S1"])
        self.assertEqual(prog["milestones"][1]["exit"], "Folded exit criteria.")
        other = C.parse_program("---\nprogram: 'next'  # a comment\ncurrent: M9\n---\n", "x.md")
        self.assertEqual((other["program"], other["current"], other["errors"]), ("next", "M9", []))
        self.assertIn("does not open with", C.parse_program("# No front matter\n", "y.md")["errors"][0])


class EditTest(Fixture):
    def test_new_takes_the_number_after_changes_archive_and_proposals(self):
        rc, out, _ = self.run_cli("new", "zeta-work", "Zeta work")
        self.assertEqual((rc, out.strip()), (0, "0102-zeta-work"))
        os.makedirs(os.path.join(self.root, "changes", "archive", "2026-01-05-0110-old"))
        self.assertEqual(self.run_cli("new", "eta")[1].strip(), "0111-eta")
        C.write(os.path.join(self.root, "proposals", "0200-later.md"), "# Later\n")
        C.write(os.path.join(self.root, "proposals", "0300-notes.txt"), "not a proposal\n")
        self.assertEqual(self.run_cli("new", "theta")[1].strip(), "0201-theta")
        self.assertEqual(self.problems()[0], [])

    def test_the_first_change_follows_the_last_proposal(self):
        shutil.rmtree(os.path.join(self.root, "changes"))
        os.remove(os.path.join(self.root, "proposals", "0099-old.md"))
        for name in ("0001-first.md", "0071-last.md"):
            C.write(os.path.join(self.root, "proposals", name), "# P\n")
        self.assertEqual(self.run_cli("new", "example-change")[1].strip(), "0072-example-change")

    def test_new_writes_the_templates(self):
        self.run_cli("new", "zeta-work", "Zeta work")
        d = os.path.join(self.root, "changes", "0102-zeta-work")
        self.assertEqual(sorted(os.listdir(d)), ["change.md", "decisions.md", "review-history.md", "steps.md"])
        change = C.read(os.path.join(d, "change.md"))
        self.assertTrue(change.startswith("# Zeta work\n\nStatus: `Draft`, revision 1, 2026-02-03.\n"))
        headings = [line[3:] for line in change.split("\n") if line.startswith("## ")]
        self.assertEqual(
            headings,
            [
                "Problem",
                "Scope",
                "Terms",
                "High-level design",
                "Current state",
                "Detailed design",
                "Worked example",
                "Limits, and alternatives rejected",
                "Specification changes",
                "Documentation",
                "Tests",
            ],
        )
        self.assertEqual(list(C.sections(C.read(os.path.join(d, "decisions.md")))), ["Open decisions", "Decisions"])
        self.assertEqual(list(C.sections(C.read(os.path.join(d, "steps.md")))), ["Validation owed", "Steps"])
        self.assertIn("- 2026-02-03, revision 1. Created.", C.read(os.path.join(d, "review-history.md")))
        self.assertEqual(self.run_cli("status", "0102", "Decided")[0], 0)

    def test_new_refuses_a_bad_slug(self):
        rc, _, err = self.run_cli("new", "Bad Slug")
        self.assertEqual(rc, 2)
        self.assertIn("not lowercase words", err)

    def test_step_sets_the_status_and_notes_a_disagreeing_change(self):
        rc, out, _ = self.run_cli("step", "0100.S1", "Building")
        self.assertEqual(rc, 0)
        self.assertIn("disagrees with its steps", out)
        self.assertIn("- status: Building", C.read(os.path.join(self.root, "changes", "0100-alpha", "steps.md")))
        self.assertEqual(self.run_cli("step", "0100.S1", "Gone")[0], 2)
        self.assertEqual(self.run_cli("step", "0100.S7", "Landed")[0], 2)

    def test_status_refuses_a_status_the_steps_or_decisions_contradict(self):
        rc, _, err = self.run_cli("status", "0100", "Implemented")
        self.assertEqual(rc, 2)
        self.assertIn("a step is open", err)
        rc, _, err = self.run_cli("status", "0101", "Decided")
        self.assertEqual(rc, 2)
        self.assertIn("1 open decisions remain", err)
        self.run_cli("step", "0100.S1", "Landed")
        self.assertEqual(self.run_cli("status", "0100", "In progress")[0], 0)
        self.assertIn("Status: `In progress`, revision 1, 2026-02-03.", C.read(os.path.join(self.root, "changes", "0100-alpha", "change.md")))
        self.assertEqual(self.run_cli("status", "0100", "Finished")[0], 2)
        self.assertEqual(self.run_cli("status", "0999", "Draft")[0], 2)

    def test_status_keeps_the_text_after_the_status_sentence(self):
        self.edit("0100-alpha/change.md", "2026-01-01.", "2026-01-01. Programs: [1.0](../programs/1.0.md).")
        self.run_cli("step", "0100.S1", "Building")
        self.run_cli("status", "0100", "In progress")
        self.assertIn(
            "Status: `In progress`, revision 1, 2026-02-03. Programs: [1.0](../programs/1.0.md).",
            C.read(os.path.join(self.root, "changes", "0100-alpha", "change.md")),
        )

    def test_archive_moves_the_folder_and_rewrites_links_both_ways(self):
        self.edit(
            "0100-alpha/change.md",
            "Text.\n",
            "Text.\n\nSee [beta](../0101-beta/change.md#problem), [steps](steps.md#steps), and [readme](../README.md).\n",
        )
        C.write(os.path.join(self.root, "changes", "README.md"), "# Changes\n")
        self.edit("0101-beta/change.md", "Text.\n", "Text.\n\nSee [alpha](../0100-alpha/change.md#problem) and `[code](../0100-alpha/change.md)`.\n")
        self.assertEqual(self.run_cli("archive", "0100")[0], 2)  # still Decided
        self.run_cli("step", "0100.S1", "Landed")
        self.run_cli("step", "0100.S2", "Landed")
        self.run_cli("status", "0100", "Implemented")
        rc, out, _ = self.run_cli("archive", "0100")
        self.assertEqual((rc, out.strip()), (0, "archive/2026-02-03-0100-alpha"))
        moved = C.read(os.path.join(self.root, "changes", "archive", "2026-02-03-0100-alpha", "change.md"))
        self.assertIn("[beta](../../0101-beta/change.md#problem)", moved)
        self.assertIn("[steps](steps.md#steps)", moved)
        self.assertIn("[readme](../../README.md)", moved)
        beta = C.read(os.path.join(self.root, "changes", "0101-beta", "change.md"))
        self.assertIn("[alpha](../archive/2026-02-03-0100-alpha/change.md#problem)", beta)
        self.assertIn("`[code](../0100-alpha/change.md)`", beta)
        self.assertEqual(C.broken_links(self.tree, C.md_files(self.tree)), [])
        self.assertEqual(self.problems()[0], [])
        self.assertEqual(self.run_cli("archive", "0100")[0], 2)
        self.assertNotIn("0100-alpha", self.board())
        self.assertEqual(self.run_cli("new", "next")[1].strip(), "0102-next")


class LinksTest(Fixture):
    def test_broken_files_and_anchors_are_reported_against_a_baseline(self):
        self.edit("0101-beta/change.md", "Text.\n", "Text.\n\n[gone](../nowhere.md) [bad](../0100-alpha/change.md#nope) [ok](#problem)\n")
        found = C.broken_links(self.tree, C.md_files(self.tree))
        self.assertEqual(sorted(k for _, _, k in found), ["anchor", "file"])
        base = os.path.join(self.root, "base.json")
        self.assertEqual(self.run_cli("links", "--write-baseline", base)[0], 0)
        self.assertEqual(self.run_cli("links", "--baseline", base)[0], 0)
        self.edit("0101-beta/change.md", "[ok](#problem)", "[ok](#problem) [new](../0100-alpha/steps.md#missing)")
        rc, out, _ = self.run_cli("links", "--baseline", base)
        self.assertEqual(rc, 1)
        self.assertIn("1 not in the baseline", out)

    def test_anchors_follow_duplicate_numbering_and_explicit_ids(self):
        got = C.anchors('# A\n## Notes\n## Notes\n## X {#custom}\n```\n## Not a heading\n```\n<a id="raw"></a>\n')
        self.assertEqual(got, {"a", "notes", "notes-1", "x", "custom", "raw"})


class LinearTimeTest(Fixture):
    """Each reader handles a 1 MB pathological line in well under a second.
    The table-separator and comment patterns took quadratic time on such a
    line before they were rewritten."""

    N = 1_000_000

    def fast(self, fn, *args):
        start = time.monotonic()
        result = fn(*args)
        self.assertLess(time.monotonic() - start, 1.0, fn.__name__)
        return result

    def test_pathological_lines_are_linear(self):
        spaces = " " * self.N
        self.assertEqual(self.fast(C.count_open_decisions, f"|-{spaces}x\n| a |\n"), 2)
        self.assertFalse(self.fast(C.is_separator, f"| --{spaces}x"))
        self.assertEqual(self.fast(C.unquote, f"a{spaces}b"), f"a{spaces}b")
        self.assertEqual(self.fast(C.strip_comment, f"a{spaces}# c"), "a")
        self.fast(C.anchors, f"# a{spaces}b\n# {'{#' * (self.N // 2)}\n")
        self.fast(C.slug, "[" * self.N)
        self.assertEqual(self.fast(C.link_matches, f"](a{spaces}x\n[r]:{spaces}\n"), [])
        self.assertEqual(self.fast(C.rewrite_links, f"[t](a{spaces}x", lambda t: "z"), f"[t](a{spaces}x")
        self.fast(C.link_matches, "](a" * (self.N // 3))


class RulesTest(Fixture):
    def test_a_step_lands_only_after_its_whole_step_dependencies(self):
        rc, _, err = self.run_cli("step", "0100.S2", "Landed")
        self.assertEqual(rc, 2)
        self.assertIn("0100.S2 cannot land before 0100.S1", err)
        self.assertIn("- status: Planned\n- lanes: [specification, code]\n- depends-on: [0100.S1]",
                      C.read(os.path.join(self.root, "changes", "0100-alpha", "steps.md")))
        self.assertEqual(self.run_cli("step", "0100.S2", "Building")[0], 0)
        self.assertEqual(self.run_cli("step", "0100.S1", "Cancelled")[0], 0)
        self.assertEqual(self.run_cli("step", "0100.S2", "Landed")[0], 0)

    def test_a_partial_dependency_does_not_hold_a_step_back_from_landing(self):
        self.edit("0101-beta/steps.md", "- lanes: [specification, code]", "- lanes: [specification, code]\n- ruled-ready: 2026-02-03, names only")
        self.assertEqual(self.run_cli("step", "0101.S1", "Landed")[0], 0)

    def test_check_reports_a_landed_step_whose_dependency_is_open(self):
        self.edit("0100-alpha/steps.md", "- status: Planned\n- lanes: [specification, code]\n- depends-on", "- status: Landed\n- lanes: [specification, code]\n- depends-on")
        self.edit("0100-alpha/change.md", "`Decided`", "`In progress`")
        self.assertEqual(self.problems()[0], ["0100.S2: Landed but its dependency 0100.S1 is Planned"])

    def test_check_reports_archive_placement(self):
        self.change("0102-gamma", "Gamma", "Implemented", [step("0102.S1", "X", status="Landed")])
        self.change("0103-delta", "Delta", "Cancelled", [step("0103.S1", "X", status="Cancelled")])
        self.change(os.path.join("archive", "2026-01-02-0104-eps"), "Eps", "Decided", [step("0104.S1", "X")])
        text = "\n".join(self.problems()[0])
        self.assertIn("0102-gamma: status Implemented but the change is not archived", text)
        self.assertIn("0103-delta: status Cancelled but the change is not archived", text)
        self.assertIn("archive/2026-01-02-0104-eps: archived but status Decided", text)

    def test_duplicate_closes_and_lanes_out_of_order(self):
        self.change(
            "0102-gamma", "Gamma", "Draft",
            [step("0102.S1", "X", closes=["#5", "#5 (part)", "#6"], lanes="documentation, code"),
             step("0102.S2", "Y", lanes="specification, documentation")],
        )
        self.assertEqual(
            sorted(self.problems()[0]),
            ["0102.S1: closes lists #5 more than once",
             "0102.S1: lanes are not in the order specification, code, documentation"],
        )

    def test_implemented_needs_a_landed_step(self):
        self.change("0102-gamma", "Gamma", "Decided", [])
        rc, _, err = self.run_cli("status", "0102", "Implemented")
        self.assertEqual(rc, 2)
        self.assertIn("status Implemented but no step has landed", err)
        self.change("0103-delta", "Delta", "Decided", [step("0103.S1", "X", status="Cancelled")])
        self.assertIn("no step has landed", self.run_cli("status", "0103", "Implemented")[2])
        self.assertEqual(self.run_cli("status", "0103", "Cancelled")[0], 0)

    def test_status_accepts_a_draft_change_building_a_ruled_ready_step(self):
        self.edit("0101-beta/steps.md", "- status: Planned", "- status: Building")
        self.edit("0101-beta/steps.md", "- lanes: [specification, code]", "- lanes: [specification, code]\n- ruled-ready: 2026-02-03, names only")
        self.edit("0101-beta/change.md", "`Draft`", "`In progress`")
        self.assertEqual(self.run_cli("status", "0101", "Draft")[0], 0)
        self.assertIn("Status: `Draft`", C.read(os.path.join(self.root, "changes", "0101-beta", "change.md")))

    def test_today_must_be_a_date(self):
        for bad in ("2026-13-01", "20260203", "tomorrow", "2026-02-03/../x"):
            out, err = io.StringIO(), io.StringIO()
            with redirect_stdout(out), redirect_stderr(err):
                rc = C.main(["--root", self.root, "--today", bad, "new", "zeta"])
            self.assertEqual(rc, 2, bad)
            self.assertIn("is not a date", err.getvalue())
        self.assertFalse(os.path.exists(os.path.join(self.root, "changes", "0102-zeta")))

    def test_a_building_step_past_open_decisions_is_a_warning(self):
        self.edit("0101-beta/steps.md", "- status: Planned", "- status: Building")
        self.edit("0101-beta/change.md", "Status: `Draft`", "Status: `In progress`")
        found, warned = self.problems()
        self.assertFalse(any("0101-beta" in p for p in found), found)
        self.assertTrue(any("0101.S1 building with 1 open decisions" in w for w in warned), warned)
        self.edit("0101-beta/steps.md", "- status: Building", "- status: Building\n- ruled-ready: 2026-02-03, names only")
        _, warned = self.problems()
        self.assertFalse(any("0101.S1 building" in w for w in warned), warned)

    def test_an_open_decision_holds_implemented_back(self):
        self.edit("0101-beta/steps.md", "- status: Planned", "- status: Landed")
        self.edit("0101-beta/change.md", "Status: `Draft`", "Status: `Implemented`")
        found, _ = self.problems()
        self.assertTrue(any("status Implemented but 1 open decisions remain" in p for p in found), found)

    def test_a_fenced_heading_is_not_an_open_decision_heading(self):
        self.assertIsNone(C.open_decisions_problem("- **O1.** Which layout.\n\n```\n### example\n```\n"))

    def test_open_decisions_in_another_form_are_reported(self):
        self.assertIn("holds a heading", C.open_decisions_problem("### O1 Which framework\n- (a) one\n- (b) two\n"))
        self.assertIn("no first-column", C.open_decisions_problem("Which framework do we use? Options are one or two."))
        self.assertIsNone(C.open_decisions_problem("None."))
        self.assertIsNone(C.open_decisions_problem("- **O1.** Which framework.\n  - (a) one\n"))

    def test_footnote_definitions_are_not_links(self):
        self.assertEqual(C.link_matches("[^1]: See the note.\n"), [])

    def test_open_decisions_ignore_nested_bullets(self):
        text = "1. **First.** Options:\n   - (a) one\n   - (b) two\n  1. nested\n- **Second.**\n    | not | a row |\n"
        self.assertEqual(C.count_open_decisions(text), 2)


class ProgramTest(Fixture):
    def program(self, text):
        C.write(os.path.join(self.root, "changes", "programs", "1.0.md"), text)
        return C.programs(self.tree)[0]

    def test_quotes_keep_a_hash_and_block_lists_are_read(self):
        prog = self.program(
            '---\nprogram: "1.0"\ngoal: "Ship #1 thing"  # comment\nmembers:\n  - 0100\n  - "0101"\n'
            "milestones:\n  - id: M1\n    title: 'A | B'\n    steps:\n      - 0100.S1\n      # a comment\n      - 0100.S2\n"
            "  - id: M2\n    exit: |\n      Line one.\n      Line two.\ncurrent: M2\n---\n"
        )
        self.assertEqual(prog["errors"], [])
        self.assertEqual(prog["goal"], "Ship #1 thing")
        self.assertEqual(prog["members"], ["0100", "0101"])
        self.assertEqual(prog["milestones"][0]["steps"], ["0100.S1", "0100.S2"])
        self.assertEqual(prog["milestones"][1]["exit"], "Line one.\nLine two.")
        self.assertEqual(self.problems()[0], [])
        board = self.board()
        self.assertIn("### M1: A | B\n", board)
        self.assertIn("### M2:  (current)", board)

    def test_forms_the_reader_cannot_parse_are_refused(self):
        cases = {
            "---\nprogram: x\nmilestones:\n  - {id: M1, title: T}\n---\n": "flow mapping",
            "---\nprogram: x\nmilestones:\n  - id: M1\n    owner: alice\n---\n": "unknown key 'owner'",
            "---\nprogram: x\nmilestones:\n  - title: No id\n---\n": "has no id",
            "---\nprogram: x\nmilestones:\n  - id: M1\n      title: deep\n---\n": "unexpected indentation",
            "---\nprogram: x\nmilestones: [M1]\n---\n": "block list",
            "---\nprogram: x\nmilestones:\n  - id: M1\n    steps: 0100.S1\n---\n": "expected a list",
            "---\nprogram: x\nmilestones:\n  - id: M1\n    steps:\n      0100.S1\n---\n": "expected a list item",
            "---\nprogram: x\nmilestones:\n  - id: M1\n\t  title: T\n---\n": "tab indentation",
            "---\nprogram: x\nowner: alice\n---\n": "unknown key 'owner'",
            "---\nprogram: x\nprogram: y\n---\n": "given twice",
            '---\nprogram: "x\n---\n': "unterminated quote",
            "---\nprogram: x\n": "not closed",
        }
        for text, message in cases.items():
            errors = self.program(text)["errors"]
            self.assertEqual(len(errors), 1, text)
            self.assertIn(message, errors[0], text)
            self.assertIn(message, "\n".join(self.problems()[0]), text)
            rc, _, err = self.run_cli("board")
            self.assertEqual(rc, 2, text)
            self.assertIn("fix the program", err)

    def test_check_validates_members_steps_and_milestones(self):
        self.program(
            "---\nprogram: x\nmembers: [0100, 0177]\nmilestones:\n  - id: M1\n    steps: [0100.S1, 0100.S9, 0100]\n"
            "  - id: M1\n    title: Again\ncurrent: M7\n---\n"
        )
        self.assertEqual(
            self.problems()[0],
            [
                "programs/1.0.md: member '0177' names no change",
                "programs/1.0.md: milestone id M1 is used more than once",
                "programs/1.0.md: milestone M1 lists '0100.S9', which names no step",
                "programs/1.0.md: milestone M1 lists '0100', which names no step",
                "programs/1.0.md: current milestone 'M7' names no milestone",
            ],
        )

    def test_board_escapes_pipes_in_table_cells(self):
        self.change("0102-gamma", "Gamma | the sequel", "Draft", [step("0102.S1", "Read | write")])
        board = self.board()
        self.assertIn("| Read \\| write | Waiting on decisions |", board)
        self.assertIn("| Gamma \\| the sequel | `Draft` |", board)


class LinkFormsTest(Fixture):
    BODY = (
        'Titled [a](../0100-alpha/change.md "Alpha") and [b](<../0100-alpha/steps.md#steps> \'t\'), '
        "a definition below, [root](/changes/0100-alpha/change.md), [web](https://example.com/0100-alpha/x.md), "
        "and [here](#problem).\n\n[ref]: ../0100-alpha/change.md#problem \"Ref\"\n   [ref2]: <../0100-alpha/decisions.md>\n"
    )

    def setUp(self):
        super().setUp()
        self.edit("0101-beta/change.md", "Text.\n", "Text.\n\n" + self.BODY)

    def test_links_reads_titled_angle_and_reference_links(self):
        self.assertEqual(C.broken_links(self.tree, C.md_files(self.tree)), [])
        self.edit("0101-beta/change.md", "#problem \"Ref\"", "#nope \"Ref\"")
        self.edit("0101-beta/change.md", "steps.md#steps>", "gone.md>")
        self.edit("0101-beta/change.md", '"Alpha")', '"Alpha") [c](../x.md "T")')
        found = sorted(C.broken_links(self.tree, C.md_files(self.tree)))
        self.assertEqual(
            found,
            [
                ("changes/0101-beta/change.md", "../0100-alpha/change.md#nope", "anchor"),
                ("changes/0101-beta/change.md", "../0100-alpha/gone.md", "file"),
                ("changes/0101-beta/change.md", "../x.md", "file"),
            ],
        )

    def test_archive_rewrites_every_link_form_and_leaves_rooted_links_and_urls(self):
        self.run_cli("step", "0100.S1", "Landed")
        self.run_cli("step", "0100.S2", "Landed")
        self.run_cli("status", "0100", "Implemented")
        self.assertEqual(self.run_cli("archive", "0100")[0], 0)
        beta = C.read(os.path.join(self.root, "changes", "0101-beta", "change.md"))
        new = "../archive/2026-02-03-0100-alpha"
        self.assertIn(f'[a]({new}/change.md "Alpha")', beta)
        self.assertIn(f"[b](<{new}/steps.md#steps> 't')", beta)
        self.assertIn(f'[ref]: {new}/change.md#problem "Ref"', beta)
        self.assertIn(f"   [ref2]: <{new}/decisions.md>", beta)
        self.assertIn("[root](/changes/0100-alpha/change.md)", beta)
        self.assertIn("[web](https://example.com/0100-alpha/x.md)", beta)
        self.assertIn("[here](#problem)", beta)
        self.assertEqual(C.broken_links(self.tree, C.md_files(self.tree)), [])


class AtomicArchiveTest(Fixture):
    """archive plans every write and checks each target before the first
    write, so a refusal leaves the tree as it was."""

    def setUp(self):
        super().setUp()
        self.run_cli("step", "0100.S1", "Landed")
        self.run_cli("step", "0100.S2", "Landed")
        self.run_cli("status", "0100", "Implemented")
        self.readme = os.path.join(self.root, "changes", "README.md")
        C.write(self.readme, "[alpha](0100-alpha/change.md)\n")
        self.outside = tempfile.mkdtemp()

    def tearDown(self):
        shutil.rmtree(self.outside)
        super().tearDown()

    def assert_untouched(self, victim, victim_text):
        self.assertEqual(C.read(self.readme), "[alpha](0100-alpha/change.md)\n")
        self.assertTrue(os.path.isdir(os.path.join(self.root, "changes", "0100-alpha")))
        self.assertFalse(os.path.exists(os.path.join(self.root, "changes", "archive")))
        self.assertEqual(C.read(victim), victim_text)

    def test_a_symlinked_file_that_needs_a_rewrite_refuses_the_whole_archive(self):
        victim = os.path.join(self.outside, "page.md")
        C.write(victim, "[alpha](../changes/0100-alpha/change.md)\n")
        os.makedirs(os.path.join(self.root, "zz"))
        os.symlink(victim, os.path.join(self.root, "zz", "page.md"))
        rc, _, err = self.run_cli("archive", "0100")
        self.assertEqual(rc, 2)
        self.assertIn("symbolic link", err)
        self.assert_untouched(victim, "[alpha](../changes/0100-alpha/change.md)\n")

    def test_a_symlinked_file_inside_the_change_refuses_the_whole_archive(self):
        victim = os.path.join(self.outside, "notes.md")
        C.write(victim, "[readme](../README.md)\n")
        os.symlink(victim, os.path.join(self.root, "changes", "0100-alpha", "notes.md"))
        rc, _, err = self.run_cli("archive", "0100")
        self.assertEqual(rc, 2)
        self.assertIn("symbolic link", err)
        self.assert_untouched(victim, "[readme](../README.md)\n")

    def test_an_archive_folder_that_resolves_elsewhere_in_the_repository_is_refused(self):
        os.makedirs(os.path.join(self.root, "elsewhere"))
        os.symlink(os.path.join(self.root, "elsewhere"), os.path.join(self.root, "changes", "archive"))
        rc, _, err = self.run_cli("archive", "0100")
        self.assertEqual(rc, 2)
        self.assertIn("outside changes/archive/", err)
        self.assertEqual(os.listdir(os.path.join(self.root, "elsewhere")), [])
        self.assertEqual(C.read(self.readme), "[alpha](0100-alpha/change.md)\n")


class SymlinkTest(Fixture):
    """The commands refuse to write through a symbolic link or into a directory
    that resolves outside the repository."""

    def setUp(self):
        super().setUp()
        self.outside = tempfile.mkdtemp()
        self.victim = os.path.join(self.outside, "victim.txt")
        C.write(self.victim, "untouched\n")

    def tearDown(self):
        shutil.rmtree(self.outside)
        super().tearDown()

    def test_board_refuses_a_symlinked_board(self):
        os.symlink(self.victim, os.path.join(self.root, "changes", "BOARD.md"))
        rc, _, err = self.run_cli("board")
        self.assertEqual(rc, 2)
        self.assertIn("symbolic link", err)
        self.assertEqual(C.read(self.victim), "untouched\n")

    def test_new_refuses_a_changes_folder_outside_the_repository(self):
        shutil.rmtree(os.path.join(self.root, "changes"))
        os.symlink(self.outside, os.path.join(self.root, "changes"))
        rc, _, err = self.run_cli("new", "zeta")
        self.assertEqual(rc, 2)
        self.assertIn("outside the repository", err)
        self.assertEqual(sorted(os.listdir(self.outside)), ["victim.txt"])

    def test_archive_refuses_an_archive_directory_outside_the_repository(self):
        self.run_cli("step", "0100.S1", "Landed")
        self.run_cli("step", "0100.S2", "Landed")
        self.run_cli("status", "0100", "Implemented")
        os.symlink(self.outside, os.path.join(self.root, "changes", "archive"))
        rc, _, err = self.run_cli("archive", "0100")
        self.assertEqual(rc, 2)
        self.assertIn("outside", err)
        self.assertTrue(os.path.isdir(os.path.join(self.root, "changes", "0100-alpha")))
        self.assertEqual(sorted(os.listdir(self.outside)), ["victim.txt"])

    def test_step_refuses_a_symlinked_steps_file(self):
        steps = os.path.join(self.root, "changes", "0100-alpha", "steps.md")
        C.write(self.victim, C.read(steps))
        os.remove(steps)
        os.symlink(self.victim, steps)
        before = C.read(self.victim)
        rc, _, err = self.run_cli("step", "0100.S1", "Building")
        self.assertEqual(rc, 2)
        self.assertIn("symbolic link", err)
        self.assertEqual(C.read(self.victim), before)


if __name__ == "__main__":
    unittest.main()
