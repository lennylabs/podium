---
name: review
description: Review a change, a document, a diff, a branch, or a pull request with two subagents run in parallel, one for a general review and cross-reference (the target itself, the tree, the documentation, and the other changes of the same program) and one for security. It is the adversarial review that .claude/rules/merging-pull-requests.md requires before every merge. Use when the owner asks for a review, before asking the owner to decide or land something, and before merging any pull request. It runs one round and never reruns itself.
argument-hint: <target> [--since <rev>] [--fix] [--record <file>]
---

# Review

Run one review round over a target and report verified findings. The owner decides whether to run another round.

## Before a merge

Every pull request gets the review that "Adversarial review before the merge" in [`.claude/rules/merging-pull-requests.md`](../../rules/merging-pull-requests.md) requires, and this skill runs it. For that review:

- The target is the pull request's diff against its merge base with the base branch (`gh pr diff <number>`, or `git diff $(git merge-base origin/main HEAD) HEAD`).
- The reviewers are independent of the change. The subagents did not write it, and their brief carries the target, the spec, and the rules, and leaves out the author's reasoning and conclusions. Run the skill from a session that did not write the change when one is available. When the authoring session runs it, the report lists each dropped finding with its evidence, so the owner can overrule the drop.
- The general reviewer also checks the points the rule lists: the documentation under the "Review" section of [`.claude/rules/documentation-updates.md`](../../rules/documentation-updates.md), the tests for fixed or new behavior under "Tests for fixed behavior" in [`.claude/rules/test-coverage.md`](../../rules/test-coverage.md), and the scenario work under the "Review" section of [`.claude/rules/manual-validation.md`](../../rules/manual-validation.md), which includes running each new or changed scenario against the branch's build.
- The general reviewer checks each Decisions entry and `ruled-ready` mark the pull request adds or edits, as "Owner decisions" in [`.claude/rules/working-practices.md`](../../rules/working-practices.md#owner-decisions) states: the owner's words, the date, and a source that answers this decision on this change. An entry whose source cannot be traced is a finding.
- For commits pushed after an earlier review, run with `--since <reviewed head>`. A commit that the records exemption in the merge rule covers needs no new run. When those commits include a merge of the base branch or a rebase onto it, the general reviewer checks each resolution with `git show --remerge-diff <sha>` or `git range-diff`, and compares what the base branch brought in, `git diff <old-merge-base> <new-merge-base>`, against what the branch changes.
- Record the outcome in the pull request as a comment (`gh pr comment <number> --body-file <file>`) or in its description: the commits covered, each finding, and how it was resolved. Strip email addresses, such as those in quoted `Signed-off-by` lines, and local filesystem paths from the text before posting it.
- Before the merge, each confirmed finding is fixed, or the user accepts it explicitly. A fix is reviewed again with a new invocation of this skill using `--since`, started by the owner or by the session that merges. This skill does not start it itself.

## Arguments

- `<target>`: a change folder such as `changes/0072-example-change`, other paths, a diff range such as `main..HEAD`, a branch, or a pull request number.
- `--since <rev>`: review only what changed since that commit. Give the subagents the diff, and the full files for context.
- `--fix`: apply the findings that need no decision after checking them.
- `--record <file>`: append a summary entry to that file, such as the change's `review-history.md`.

## Before starting

1. Resolve the target to a list of files, or a diff. For a change folder, the files are `change.md`, `decisions.md`, and `steps.md`. For a pull request, check out its head in a separate worktree so the review does not disturb the author's tree.
2. Find the program the target belongs to: the programs named on the change's status line, or the change whose step a branch builds, which the branch name `change/<step>-<slug>` gives. Read that program's "Reading the program" section under `changes/programs/`, and list its member changes. If the target belongs to no program, there is no program context.

## The two subagents

Start both with the Agent tool in one message, so they run in parallel. Give each the target, the program's reading guidance, the list of member changes, and the finding format below. Tell each to read the tree itself and to edit no tracked file. A subagent may run read-only commands and tests, in a separate worktree when a test needs other code, such as the pre-fix commit. Each test command it runs points `HOME` at a scratch directory on that command and sets `PODIUM_TEST_ENV_FILE=/nonexistent`, and no subagent reads `test.env`.

**General reviewer.** Its brief:

- Review the target itself: what is ambiguous, contradictory, missing, or would fail when built or run, and whether its decisions, steps, code, tests, and documentation agree with each other.
- Check every claim about the code and the specification against the tree, by reading the files named. Check code against [`.claude/rules/spec-driven-development.md`](../../rules/spec-driven-development.md), [`.claude/rules/code-best-practices.md`](../../rules/code-best-practices.md), and [`.claude/rules/test-coverage.md`](../../rules/test-coverage.md), including the `// Spec: §X.Y` and `// Matrix: §X.Y (<cell>)` citations and the mirrored surfaces.
- Check every documentation page the target edits or names against the specification, the code, and [`.claude/rules/documentation-updates.md`](../../rules/documentation-updates.md), and check prose against [`.claude/rules/doc-style.md`](../../rules/doc-style.md).
- For a pull request, check the points that "Before a merge" lists, and try to break the change: drive it with the inputs, orderings, and failures the spec names, and report what breaks.
- Cross-reference the target against the other changes of the same program, staged or planned, read together as the program's reading guidance states: a mechanism two changes define differently, a step that another change's step needs and does not list, or a spec section one change retires that another relies on.

**Security reviewer.** Its brief:

- Review the target for security: trust boundaries, authentication and authorization, tenant isolation, layer visibility, signatures and attestations, secrets and credentials, input that crosses a boundary, resource exhaustion, and the failure paths an attacker can drive. Security-relevant paths fail closed under [`.claude/rules/code-best-practices.md`](../../rules/code-best-practices.md).
- Check each concern against the tree and against the other changes of the same program, because a control one change assumes may be removed or weakened by another.
- Report only concerns with a concrete attack or failure path, and name it.

## Finding format

Each subagent returns a list. Each finding states:

- the location (file and section, or file and line in code);
- the claim, in one sentence;
- the evidence: a file and section, or a quoted line, that shows the problem;
- the reproduction: the command, test, or input that shows the problem, with the output it produced, or the reason a reading of the tree is the whole evidence;
- the severity: High, Medium, or Low;
- a proposed fix;
- whether the fix needs a decision by the owner.

## After the subagents return

1. Check each finding's evidence yourself by reading what it cites, and rerun its reproduction. Drop a finding whose evidence does not show the problem or whose reproduction does not reproduce, and say so in the report.
2. With `--fix`, apply the remaining findings that need no decision. Keep each fix to what the finding names. For a fix to code, add the test that pins it under "Tests for fixed behavior".
3. Report, most severe first: the findings fixed, the findings that need a decision (each with options and a recommendation, ready to add to `decisions.md`), the findings to file as GitHub issues, and the findings dropped with the reason.
4. With `--record`, append one entry: the date, "review", the target and `--since` range, the counts of findings by outcome, and one line per finding that needs a decision.
5. For a pull request, record the outcome in it as "Before a merge" states.

Do not start a second round. The owner asks for one if needed.
