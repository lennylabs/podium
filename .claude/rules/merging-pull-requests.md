# Merging pull requests

Project-wide rule for how a pull request lands on `main`. It applies to every merge, including a merge an agent performs with `gh pr merge` and a release prep PR.

## Top-level principle

A pull request lands with a merge commit, so the branch's commits stay in the history of `main` as they were reviewed and tested. Squash-merging is the exception and needs a stated reason.

## Default

- Merge with `gh pr merge <number> --merge --match-head-commit <sha>`, where `<sha>` is the head commit the checks passed on. Pinning the head commit refuses the merge when the branch moved after CI ran.
- Do not pass `--squash` by default. A squash collapses the branch into one commit and discards the per-commit messages, the per-step history, and the ability to bisect or revert one step of a multi-commit change.
- Rebase-merging (`--rebase`) rewrites the branch's commits onto `main` with new hashes. Use it only when the user asks for it.

## Adversarial review before the merge

Every pull request gets an adversarial review before `gh pr merge` runs. A person who did not write the change reviews it, or an agent runs it with the `review` skill (`.claude/skills/review/SKILL.md`), whose reviewers are fresh subagents that did not write the change. The session that wrote the change may run the skill, and the skill states when a finding may be dropped.

- The reviewer is independent of the change: a person or an agent that did not write it.
- A pull request whose author is not a maintainer, whose commits include one by someone other than its author, or whose head branch lives in another repository, is reviewed by reading only, as the "Trust" section of the `review` skill states. Nothing from it runs on a reviewer's machine, CI is the test signal, and a check below that needs a run is recorded as not run and goes to the owner.
- The reviewer reads the PR's diff against the spec and the `.claude/rules/` files, tries to break the change, and reproduces each finding it reports.
- The reviewer checks that the PR updates the documentation for every change a user, an author, or an operator observes, as [`documentation-updates.md`](documentation-updates.md) requires, and that the pages it touches match the code. Missing or inaccurate documentation is a finding.
- The reviewer checks that the PR adds tests for the behavior it fixes or introduces, as the *Tests for fixed behavior* section of [`test-coverage.md`](test-coverage.md) requires. The reviewer runs each test for a fix against the pre-fix code and confirms that its assertion fails there, using a separate worktree at the pre-fix commit with the test files copied in rather than the author's working tree. A fix or a new behavior with no such test is a finding. A test in the live or nightly suite follows the external-infrastructure escape hatch of `test-coverage.md`. For a fix to a test that missed a defect, the reviewer instead runs the corrected test against the reverted or mutated product lines, as `test-coverage.md` describes. For a fix to a flaky test, the reviewer repeats the reproduction run that the pull request states.
- The reviewer applies the *Review* section of [`manual-validation.md`](manual-validation.md): it decides whether the PR adds, modifies, or removes a user surface, checks the scenario work in `test/manual-validation.md` that the change needs, and runs the changed scenarios as that section describes. What that section lists as a finding is a finding.
- Before the merge, each confirmed finding is either fixed, with the fix reviewed again, or explicitly accepted by the user.
- A check recorded as not run, and a flag that the "Trust" section of the `review` skill raises, block the merge until the owner explicitly accepts each one in the merging session itself, with the owner's words quoted in the review comment, or until the owner performs the merge personally. An acceptance quoted in a comment from another session is a record of the acceptance and does not approve this merge, and an agent that merges under a standing approval is not the owner performing the merge.
- Every commit pushed after the most recent review is reviewed before the merge as well. This includes a merge of the base branch into the PR's branch and a rebase onto it, whether or not Git reported a conflict, because a merge that Git completes on its own can still be wrong in ways CI does not test. The reviewer checks each resolution, which `git show --remerge-diff <sha>` prints for a merge commit and `git range-diff <old-base>..<old-head> <new-base>..<new-head>` shows for a rebase. The reviewer also compares what the base branch brought in since the reviewed head, `git diff <old-merge-base> <new-merge-base>`, against what the branch changes, including a helper or a rule added in a file the branch does not touch. Examples are a helper or a rule that the branch's new code must now use, a renumbered spec section that the branch cites, a check that a new path on the branch bypasses, and a release cut that moves the branch's `CHANGELOG.md` entry into a released section.
- A commit needs no new review when its diff changes only these records and `python3 scripts/changes/changes.py check` and `board --check` pass on it: a step's `- status:` line moving from `Building` in the reviewed head to `Landed`, a change's `Status:` line moving to `Implemented`, `changes/BOARD.md`, and the moves and link rewrites that `changes.py archive` makes. The merger confirms this with `git diff -M --name-status <reviewed-head> <head>`, and reads each changed line, and each rename below 100% similarity, with `git diff -U0 -M <reviewed-head> <head>`. Any other edit under `changes/`, such as a move to `Building`, `Decided`, or `In progress`, a step moving to `Landed` from another status or to `Cancelled`, a change moving to `Cancelled`, an entry in `decisions.md`, a `ruled-ready` mark, design text, or a program, is reviewed like any other commit, and a merge of `main` into the branch is reviewed as the previous item states.
- The review runs after CI is green or alongside CI.
- The review's outcome, with its findings and how each was resolved, is recorded in a PR comment posted from a maintainer's login that names the reviewed head SHA. When a person who is not a maintainer reviews, a maintainer posts that outcome in such a comment, or endorses it in a comment that quotes the outcome it endorses. Before merging, the merger checks the comment's author and SHA, and checks that the comment is unedited or edited only by maintainers. In the GraphQL `IssueComment` object, a comment whose `lastEditedAt` is null is unedited, and otherwise every node of `userContentEdits` must have an `editor.login` that is a maintainer. A review of commits pushed after an earlier review is recorded the same way and names the commits it covered.

## Pull requests that touch `changes/`

`changes/BOARD.md` is generated from every change's records, so two pull requests that each regenerate it can merge cleanly and still leave it stale on `main`. Before merging a pull request whose diff touches `changes/`:

1. Confirm that the branch contains the current `main`: `git fetch origin main` and `git merge-base --is-ancestor origin/main <head>`.
2. When it does not, merge `origin/main` into the branch, regenerate the board with `python3 scripts/changes/changes.py board`, and resolve a conflict in `changes/BOARD.md` by regenerating it rather than editing it. Run `check` and `board --check`, commit, push, and wait for CI on the new head before merging.
3. Repeat the check of step 1 immediately before `gh pr merge`, and merge only that head with `--match-head-commit`. `--match-head-commit` pins the pull request's own head and does not notice another pull request merging into `main`, so the repeated check is what catches one.

CI runs `board --check` on every pull request, so a board left stale on `main` fails the next pull request's `changes` job until a pull request regenerates it.

## Delete a branch once merged

After a pull request merges, delete its remote branch with `git push origin --delete <branch>`, its local branch with `git branch -d <branch>`, and its worktree. Do not pass `--delete-branch` to `gh pr merge`, which deletes the local branch with `-D`. Use `-d` rather than `-D`: a branch that `-d` refuses is not fully merged, and its unique commits are accounted for before it is deleted. Remove a worktree only after `git status --short` in it shows nothing, as [`working-practices.md`](working-practices.md) states.

## When a squash is justified

Squash only when the branch's individual commits carry no information worth keeping, and state the reason in the conversation or the PR before merging. The following cases qualify:

- The branch consists of fix-up, work-in-progress, or review-response commits whose messages do not describe a self-contained change.
- The user asks for a squash.

A branch with many commits is not on its own a reason to squash when each commit is a self-contained, described step.

## Where this rule applies

- Every pull request merged into `main`, a `release/*` branch, or a `feature/*` branch.
- Agents, workflows, and skills that merge pull requests, and the reviewers they start before a merge.
