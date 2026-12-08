---
name: change
description: Run the change records commands of scripts/changes/changes.py at the right moments. It creates a numbered change folder, sets a change's or a step's status, archives a change with link rewriting, checks the records, regenerates BOARD.md, and lists broken links. Bound to the layout in changes/README.md. Use whenever a change is created, a step starts or lands, or the board needs regenerating.
argument-hint: new <slug> [title] | status <number> <status> | step <step> <status> | archive <number> | check | board [--check] | links
---

# Change

Run the change records commands. "Records commands" in [`changes/README.md`](../../../changes/README.md#records-commands) lists each command and what it does. This skill says when to run each one and what to do around it. Run them from the repository root as `python3 scripts/changes/changes.py <command>`.

## When to run each command

- Run `new` when a topic needs a change of its own, as "Changes in step" in [`.claude/rules/working-practices.md`](../../rules/working-practices.md#changes-in-step) decides. Then fill in the problem and the scope, and add the change to a program's `members` if it belongs to one.
- Run `status` when the change's decisions or steps move it to another status in "Status" of [`changes/README.md`](../../../changes/README.md#status). Quote a status with a space in it, as in `status 0072 "In progress"`. Bump the revision on the status line by hand when the design text changed, and add an entry to `review-history.md`. A move to `Decided` needs every Decisions entry to meet "Owner decisions" in [`.claude/rules/working-practices.md`](../../rules/working-practices.md#owner-decisions).
- Run `step` with `Building` on the step's branch when its build starts, and with `Landed` in the records-only commit that "Landing" in the `build` skill makes right before the merge. Run it with `Cancelled` when the step is dropped. When the change's status no longer agrees with its steps, set the change's status next.
- Run `archive` when a change becomes `Implemented`, in the landing commit of its last step, or `Cancelled`, in a pull request of its own. Then grep for the old folder path in prose and code spans outside the archive, which the command does not rewrite, and fix each one that names it as a current location.
- Run `check` and `board` before committing any edit to a `steps.md`, a `decisions.md`, a status line, or a program, and commit the board with the edit. `board --check` confirms that the committed board is current.
- Run `links` before and after an edit that moves or renames sections, and fix each link the edit broke.

## Rules

- A pull request whose diff touches `changes/` merges as "Pull requests that touch `changes/`" in [`.claude/rules/merging-pull-requests.md`](../../rules/merging-pull-requests.md#pull-requests-that-touch-changes) states, including how a conflict in `changes/BOARD.md` is resolved.
- After the pull request that lands a step merges, confirm with `gh issue view <number>` that each issue in the step's `closes` is closed. An issue listed with `(part)` stays open until the step that lands its last part merges.
- An archived change and a proposal under `proposals/` are not edited, as "A finished record is not edited" in [`.claude/rules/spec-driven-development.md`](../../rules/spec-driven-development.md#a-finished-record-is-not-edited) states.
