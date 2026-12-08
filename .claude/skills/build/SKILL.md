---
name: build
description: Carry out one step of a change, or several small steps that share a branch, on its own branch. The specification edits land first, then the code, its tests, and its manual-validation scenarios, then the documentation, iterating with go test and the cross-package coverage profile. It opens the step's pull request with the step's digest as its description, stops on any choice the change does not settle, and gives the merging session the landing commit to make before the merge. Bound to the layout in changes/README.md. Use when the owner asks to build a step.
argument-hint: <step> [<step> ...]
---

# Build

Build the named steps of a change on one branch, open the pull request the owner reviews, and land it once the review is resolved.

The records commands are in "Records commands" of [`changes/README.md`](../../../changes/README.md#records-commands), and the `change` skill says when to run each one. Commits, branches, and staging follow "Commits and branches" in [`.claude/rules/working-practices.md`](../../rules/working-practices.md#commits-and-branches), and every test command follows "Local test runs" in the same file.

## Before starting

1. Fetch `main` (`git fetch origin main`) and read the change as merged there: `change.md`, `decisions.md`, and the step entries in `steps.md`, read with `git show origin/main:<path>`. Only merged entries count, as "Owner decisions" in [`.claude/rules/working-practices.md`](../../rules/working-practices.md#owner-decisions) states. Read the program's "Reading the program" section under `changes/programs/` if the change belongs to one.
2. Confirm on `origin/main` that the step is ready: the change is `Decided`, or `In progress` with no open decisions, or the step carries a `ruled-ready` mark that a merged pull request added. Confirm as well that every step in `depends-on` without `(part)` is `Landed` or `Cancelled`, and that no open decision touches the step. If any check fails, stop and report what blocks it. For a `(part)` dependency that has not landed, leave out the part that waits, which `depends-on` under "`steps.md`" in [`changes/README.md`](../../../changes/README.md#stepsmd) defines, and say so.
3. Confirm that nobody else is building the step. A step being built stays `Planned` on `main`, so the evidence is its branch and its pull request: `git ls-remote --heads origin 'change/<step>-*'` prints nothing, and `gh pr list --state open --search "<step>"` lists no pull request that builds it. If either finds one, stop and report it.
4. Cut the branch from `origin/main`: `git checkout -b change/<step>-<slug> origin/main`, such as `change/0072.S2-registry-read-path`. When several steps share the branch, name it with the first step's identifier.
5. Set each step to `Building` with `python3 scripts/changes/changes.py step <step> Building`, and set the change to `In progress` if it is not, quoting the status: `python3 scripts/changes/changes.py status <number> "In progress"`. Run `check` and `board`, commit the records, and push the branch right away with `git push -u origin <branch>`, so the branch shows the step as being built. Then run `git ls-remote --heads origin 'change/<step>-*'` again, and stop and report when more than one branch matches. These records stay on the branch until the merge.

## Owner decisions during the build

When a choice comes up that neither the specification nor the merged Decisions settle, do not pick one silently. Add it to "Open decisions" in `decisions.md` with its options and a recommendation, commit, and continue with the work the choice does not touch. When the owner answers during the build, record the answer with the `ask` skill. Report every open decision at the end, and list every default applied where the records are silent, as "Owner decisions" requires.

## Building

Work through the step's lanes in the order that `lanes` under "`steps.md`" in [`changes/README.md`](../../../changes/README.md#stepsmd) fixes.

1. **Specification.** Edit `spec/` as the change's "Specification changes" section states, following "When the spec is silent, wrong, or contradictory" and "Mirrored surfaces" in [`.claude/rules/spec-driven-development.md`](../../rules/spec-driven-development.md) and [`.claude/rules/doc-style.md`](../../rules/doc-style.md). Commit the specification before the code that depends on it, with a message that names the sections and the reason. `make speccov-drift` runs on the head after the tests that cite the changed sections have landed, as part of the checks before finishing, because it can fail between the spec commit and those tests.
2. **Code.** Implement against the specification as it now stands, following [`.claude/rules/code-best-practices.md`](../../rules/code-best-practices.md) and [`.claude/rules/test-coverage.md`](../../rules/test-coverage.md).
   - Write the tests at the levels that `test-coverage.md` assigns, with an end-to-end test under `test/e2e/` for a change to the boot path, configuration validation, or the CLI. For a fix, apply "Tests for fixed behavior" and keep the pre-fix failure for the pull request.
   - Iterate with `go test` on the touched packages until they pass, then measure the new lines with the cross-package coverage profile that "Coverage threshold" describes, and add tests until they meet it.
   - Then do the manual-validation work of the `code` lane: decide under [`.claude/rules/manual-validation.md`](../../rules/manual-validation.md) whether the step adds, modifies, or removes a user surface, edit `test/manual-validation.md` as that rule requires, run each new or changed scenario against the branch's build, and keep the result for the pull request.
   - Commit in coherent pieces.
3. **Documentation.** Update the pages that [`.claude/rules/documentation-updates.md`](../../rules/documentation-updates.md) requires, including each page the change's "Documentation" section names for this step, and write them under [`.claude/rules/doc-style.md`](../../rules/doc-style.md). Add a `CHANGELOG.md` entry or an upgrade note only when `documentation-updates.md` and [`.claude/rules/release-process.md`](../../rules/release-process.md) call for one. Run the checks that rule lists. Commit.

## Checks before finishing

Run `make coverage-gate` and the tests of every level the step reaches on the committed head with a clean tree. When `main` has moved, merge it into the branch as "Pull requests that touch `changes/`" in [`.claude/rules/merging-pull-requests.md`](../../rules/merging-pull-requests.md#pull-requests-that-touch-changes) describes. Resolve a conflict in a change's status line by keeping the line from `main`, and run `status` again when the branch's steps call for another status. Then regenerate the board and run the checks again. A failure is fixed on the branch. A failure that also occurs on `main` is reported to the owner as a failure on `main`, with the test and the run that shows it there, and filed as a GitHub issue.

## Opening the pull request

1. Run `check` and `board --check`, and push the branch.
2. Open the pull request against `main` with `gh pr create --base main`. Its description is the step's digest, which "The step's pull request" in [`changes/README.md`](../../../changes/README.md#the-steps-pull-request) lists. Scrub the description as "Scrubbing written text" in the `review` skill states.
3. Report to the owner: the branch, the pull request, the checks and their results, the coverage of the new lines, the manual-validation results, and the open decisions raised. The steps stay `Building`. The pull request then gets the adversarial review that the merge rule requires, which an agent runs with the `review` skill.

## Landing

The merging session runs this section right before the merge, once every review finding is fixed and re-reviewed or accepted by the owner.

1. Confirm that the branch contains the current `main`, and bring it in when it does not, as "Pull requests that touch `changes/`" in the merge rule states, resolving a status-line conflict as "Checks before finishing" describes. That merge commit is reviewed with the `review` skill and `--since` before the landing commit, as the merge rule requires for every merge of the base branch.
2. Make one records-only commit: set each step the pull request builds to `Landed`, and when it is the change's last step, set the change to `Implemented` and archive it with the `change` skill. Regenerate the board, run `check` and `board --check`, commit, and push. The records exemption in "Adversarial review before the merge" covers this commit, and the merging session confirms that its diff stays within it with the commands that exemption names.
3. Wait for CI and for `codecov/patch` on the new head, as "Codecov on a pull request" in [`.claude/rules/test-coverage.md`](../../rules/test-coverage.md#codecov-on-a-pull-request) states. Check the review comment as the merge rule's "Adversarial review before the merge" states, and confirm that it names a head the new head extends only by exempt commits. Stop when a not-run check or a flag from the review lacks the acceptance that the merge rule requires, which the owner gives in the merging session itself, unless the owner performs the merge personally.
4. Repeat the `main` check immediately before `gh pr merge`, and merge that head as the merge rule states. When `main` has moved, return to step 1.
5. After the merge, confirm that the issues the step closes are closed, as the `change` skill states, and delete the branch as "Delete a branch once merged" in the merge rule states.
