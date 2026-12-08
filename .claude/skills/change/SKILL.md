---
name: change
description: Create, update, and archive the change records under changes/. It creates a numbered change folder, sets a change's or a step's status, archives a change with link rewriting, checks the step entries, regenerates BOARD.md, and lists broken links. Bound to the layout in changes/README.md. Use whenever a change is created, a step starts or lands, or the board needs regenerating.
argument-hint: new <slug> [title] | status <number> <status> | step <step> <status> | archive <number> | check | board | links
---

# Change

Run the change records commands. `scripts/changes/changes.py` does the work, and this skill says when to use each command and what to do around it. [`changes/README.md`](../../../changes/README.md) defines the records.

## Commands

Run from the repository root.

| Command | Use |
| :-- | :-- |
| `python3 scripts/changes/changes.py new <slug> [title]` | Create the next numbered change folder with `change.md`, `decisions.md`, `steps.md`, and `review-history.md`. Then fill in the problem and the scope, and add the change to a program's `members` if it belongs to one. |
| `python3 scripts/changes/changes.py status <number> <status>` | Set a change's status. It refuses a status the steps contradict, such as `Implemented` with a step open. Bump the revision on the status line by hand when the design text changed, and add an entry to `review-history.md`. |
| `python3 scripts/changes/changes.py step <step> <status>` | Set a step's status: `Building` when work starts, `Landed` in the last commit of its pull request, so the record reaches `main` with the merge, and `Cancelled` when it is dropped. When the change's status no longer agrees with its steps, set the change's status next. |
| `python3 scripts/changes/changes.py archive <number>` | Move an `Implemented` or `Cancelled` change to `changes/archive/<date>-<folder>/` and rewrite every link into and out of it. Then grep for the old folder path in prose and code spans outside the archive, which the command does not rewrite, and fix each one that names it as a current location. |
| `python3 scripts/changes/changes.py check` | Check every step entry: format, identifiers, dependencies, cycles, and statuses. When two steps wait on each other through `(part)` dependencies, read their descriptions to confirm that the parts are distinct. |
| `python3 scripts/changes/changes.py board` | Regenerate `changes/BOARD.md`. Run it after any status, dependency, or program edit, and commit it with that edit. CI runs `board --check`, which fails when the board is stale. |
| `python3 scripts/changes/changes.py links` | List broken links under `changes/`. Run it before and after any edit that moves or renames sections, and fix each link the edit broke. |

## Rules

- "Programs" in [`changes/README.md`](../../../changes/README.md#programs) states how `BOARD.md` is written. The board is never edited by hand.
- Run `check` and `board` before committing an edit to any `steps.md`, status line, or program.
- When a step becomes `Landed`, confirm with `gh issue view <number>` that each issue in its `closes` field is closed. An issue listed with `(part)` stays open until the step that lands its last part, and that step closes it.
- An archived change is not edited again, as the introduction of [`changes/README.md`](../../../changes/README.md) states. A later change that revisits it cites it by number.
