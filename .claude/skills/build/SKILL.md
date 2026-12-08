---
name: build
description: Carry out one step of a change, or several small steps that share a branch, on its own branch. The specification edits land first, then the code and the tests, then the documentation and the manual-validation scenarios, iterating with go test and the cross-package coverage profile. It opens the step's pull request with the step's digest as its description, and it stops on any choice the change does not settle. Bound to the layout in changes/README.md. Use when the owner asks to build a step.
argument-hint: <step> [<step> ...]
---

# Build

Build the named steps of a change on one branch, and open the pull request the owner reviews and merges.

## Before starting

1. Read the change: `change.md`, `decisions.md`, and the step entries in `steps.md`. Read the program's "Reading the program" section under `changes/programs/` if the change belongs to one.
2. Check that every step in `depends-on` without `(part)` is `Landed`, and that no open decision in `decisions.md` touches the step. If either fails, stop and report what blocks it. For a `(part)` dependency that has not landed, leave out the part that waits, which `depends-on` under "`steps.md`" in [`changes/README.md`](../../../changes/README.md#stepsmd) defines, and say so.
3. Cut the branch from an up-to-date `main`: `git fetch origin main`, then `git checkout -b change/<step>-<slug> origin/main`, such as `change/0072.S2-registry-read-path`. When several steps share the branch, name it with the first step's identifier.
4. Set each step to `Building` with `python3 scripts/changes/changes.py step <step> Building`, and set the change to `In progress` with `python3 scripts/changes/changes.py status <number> "In progress"` if it is not. Run `check` and `board`, and commit the records.

## Local test hygiene

Every test command in this skill runs under these settings:

- Point `HOME` at a scratch directory on the test command itself, such as `HOME="$SCRATCH/home" PODIUM_TEST_ENV_FILE=/nonexistent go test ./pkg/registry/...`. The end-to-end tests and the CLI otherwise write the real `~/.podium`. Never set `HOME` for `git commit` or in the shell that runs it: git reads the user's identity from `HOME`, so the sign-off comes out empty and the commit records the host name.
- Set `PODIUM_TEST_ENV_FILE=/nonexistent`. Without it, `internal/testenv` loads `test.env` from the module root, which points some tests at live services and makes the result depend on that file.
- Never read `test.env`. It holds credentials.
- Parts of `test/e2e` skip on macOS. Before calling a local run green, search its `-v` output for `--- SKIP`, and confirm each skipped test that the step depends on in the Linux CI lane.

## Building

Work through the step's lanes in order, committing with `git commit -s` and staging files by path.

1. **Specification.** Edit `spec/` as the change's "Specification changes" section states: the sections it adds, modifies, or retires, and the values it sets. Follow "When the spec is silent, wrong, or contradictory" in [`.claude/rules/spec-driven-development.md`](../../rules/spec-driven-development.md) and [`.claude/rules/doc-style.md`](../../rules/doc-style.md). The commit touches only `spec/`, and its message names the sections it changes and the reason. Before writing code, verify the edit: the changed sections agree with the sections that cite them and with the §6.10 error codes and the matrices they touch, and `make speccov-drift` passes. A step that changes a surface listed under "Mirrored surfaces" in that rule changes the code side of the mirror in the same commit as the spec side, as that section requires.
2. **Code and tests.** Implement against the specification as it now stands. Follow [`.claude/rules/code-best-practices.md`](../../rules/code-best-practices.md) and [`.claude/rules/test-coverage.md`](../../rules/test-coverage.md):
   - Cite spec-derived logic with `// Spec: §X.Y`, and each matrix cell a test verifies with `// Matrix: §X.Y (<cell>)`.
   - Add tests at the highest level the step reaches: unit tests for pure logic and error mapping, integration tests for a component wired to its collaborators, and end-to-end tests under `test/e2e/` for a change to the boot path, configuration validation, or the CLI. Cover the empty, error, concurrent, boundary, and spec-named failure paths.
   - For a fix, write the test that reproduces the defect first, and confirm under "Tests for fixed behavior" that it reports `--- FAIL` against the pre-fix code and `--- PASS` with the fix. Keep the failure message for the pull request.
   - Iterate with `go test` on the touched packages, adding `-race` for code that runs concurrently, until they pass. Then run the cross-package profile over the touched packages, `go test -coverpkg=./... -coverprofile=cover.out <packages>`, read it with `go tool cover -func=cover.out`, and add tests until the new lines reach 85%. Measure the code that runs in a spawned binary as "Code that runs in a spawned process" describes.
   - Run `gofmt` and `goimports` on the changed files. Regenerate golden files with `UPDATE_GOLDEN=1 go test ./test/materialization/` rather than editing them, and confirm that the diff is exactly the intended change.
   - Commit in coherent pieces.
3. **Documentation.** Follow [`.claude/rules/documentation-updates.md`](../../rules/documentation-updates.md) and [`.claude/rules/doc-style.md`](../../rules/doc-style.md). Edit each page the change's "Documentation" section names for this step, the fixed-home page for each setting, command, route, error code, audit event, metric, or chart value the step adds, changes, or removes, and every page a search of `docs/` shows the step makes inaccurate. Write the upgrade note when an operator must act or will notice the change, and add the `CHANGELOG.md` entry under `[Unreleased]`. Update a diagram the step makes wrong under [`.claude/rules/doc-diagram-style.md`](../../rules/doc-diagram-style.md). Run `cd site && npm run check` and `make doccov-check`. Commit.
4. **Manual validation.** Decide under [`.claude/rules/manual-validation.md`](../../rules/manual-validation.md) whether the step adds, modifies, or removes a user surface. When it does, add, update, or remove the scenarios in `test/manual-validation.md` that cover it, following that document's "How to use this document" section. Run each scenario with a new or changed step against the branch's build, and keep the result for the pull request. Mark a scenario that needs credentials or infrastructure you lack, and name the steps you ran. This work belongs to the step's `code` lane. Commit.

## Checks before finishing

Run `make coverage-gate`, which runs `lint`, `speccov-drift`, `matrix-audit`, `doccov-check`, and `coverage-budget`, and the tests of every level the step reaches, on the committed head with a clean tree. When `main` has moved, merge it into the branch and run them again; never rebase the branch. A failure is fixed on the branch. A failure that also occurs on `main` is reported to the owner as a failure on `main`, with the test and the run that shows it there.

## Stopping on a choice

When a choice comes up that neither the specification nor `decisions.md` settles, do not pick one silently. Add it to "Open decisions" in `decisions.md` with its options and a recommendation, commit, and continue with the work the choice does not touch. Report every such decision at the end.

## Finishing

1. Run `python3 scripts/changes/changes.py check`, `board`, and `board --check`, and commit the records they change.
2. Push the branch with `git push -u origin <branch>`. Never amend, rebase, or force-push a pushed branch.
3. Open the pull request against `main` with `gh pr create --base main`. Its description is the step's digest, which "The step's pull request" in [`changes/README.md`](../../../changes/README.md#the-steps-pull-request) lists: the steps it builds, the spec sections added, modified, or retired, the code and the tests by package and test name with the section each test cites, the documentation pages edited with their readers or the reason none needed an edit, the checks run on the head with their results, the review outcome, and every default applied without asking the owner. It also names the manual-validation scenarios and steps added or changed with their run results, or states in one sentence why none were needed, as [`.claude/rules/manual-validation.md`](../../rules/manual-validation.md) requires. For a fix, it quotes the failure message of the pre-fix run and names the platform of each run. Add a `Closes #<number>` line for each issue in `closes` that the step closes in full, so GitHub closes it on merge.
4. Report to the owner: the branch, the pull request, the checks and their results, the coverage of the new lines, the manual-validation results, and the open decisions raised. The pull request then needs the adversarial review that [`.claude/rules/merging-pull-requests.md`](../../rules/merging-pull-requests.md) requires, run with the `review` skill.
5. Leave the steps `Building`. When the owner merges the pull request, set each step to `Landed`, set the change to `Implemented` when its last step lands, run `check` and `board`, and commit the records on a branch from `main` for a pull request. Archive an implemented change with the `change` skill.
