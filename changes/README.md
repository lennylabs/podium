# Changes

This folder holds every change to Podium that is planned or in progress: what is wrong or missing, the decisions taken, the design, the steps, and the record of how it was reviewed and built. The specification under `spec/` states the current system. A change states how the system will differ and how to get there. A finished or cancelled change moves to `archive/` and is not edited again.

## Layout

```text
changes/
  README.md                          this file
  BOARD.md                           generated: steps ready, waiting, and blocked, by milestone
  0072-example-change/
    change.md                        the design, in the template below
    decisions.md                     open decisions, then settled decisions
    steps.md                         validation owed, then the steps
    review-history.md                one entry per review or revision, and the history of the status
    evidence/                        spikes and test runs the change cites, with a README
  programs/
    1.0.md
  archive/
    2026-12-20-0072-example-change/
```

A change folder is named `<number>-<slug>`. A new change takes the next number after the highest number under `changes/`, its archive included, and `proposals/`, so the first change is 0072, and numbers are never reused. When two branches create the same number, the branch that merges second renumbers its change before it merges. A change moves to `archive/` with a date prefix when its status becomes `Implemented` or `Cancelled`.

`proposals/` holds the proposals written before this folder existed. They stay as written, and a later change that revisits one cites it as "proposal NNNN".

## `change.md`

A change is split by how often each part changes. `change.md` holds the design, which changes only in a revision. `decisions.md` changes while the owner decides, and `steps.md` changes while the change is built. Together these files read standalone: terms come first in `change.md`, a label from another change is linked and glossed, and interfaces are named.

The template fixes the order of the sections of `change.md`, and a change keeps only the sections it needs:

| Section | Holds | Small change |
| :-- | :-- | :-- |
| Status line | Status, revision, date, and the programs the change belongs to, and nothing else, in the form ``Status: `Draft`, revision 1, 2026-12-08. Programs: 1.0.`` What a revision changed goes in `review-history.md`. | Yes |
| Problem | What is wrong or missing, with evidence from the tree | Yes |
| Scope | What the change covers and what it leaves out | When it is not obvious |
| Terms | Every term the change uses, defined or glossed with a link | When it adds terms |
| High-level design | A plain-language description a reader can follow without the rest of the file | No |
| Current state | What the tree does today, with file references | When it differs from the specification |
| Detailed design | One subsection per mechanism | No |
| Worked example | One scenario traced through the change | No |
| Limits, and alternatives rejected | What the change does not guarantee, and the options it turned down | No |
| Specification changes | The spec sections the change adds, modifies, or retires, by section number, and the mirrored surfaces of `.claude/rules/spec-driven-development.md` it touches | Yes, as a list |
| Documentation | Each documentation page the change adds, edits, or removes, with its reader (user, author, operator, or contributor) and what changes for that reader, or the line `No reader-facing behavior changes` with the reason | Yes |
| Tests | The tests by level (unit, integration, end-to-end), the spec section each verifies, and the manual-validation scenarios added or changed under `.claude/rules/manual-validation.md` | Yes |

The specification, the code, and the documentation are edited on each step's branch, and the diff is the record of the edit. A change does not stage edits.

## `decisions.md`

| Section | Holds |
| :-- | :-- |
| Open decisions | Questions waiting on the owner, each with its options and a recommendation |
| Decisions | Settled decisions, numbered, each with the owner's answer and its date |

Each open decision is one line that starts in the first column: a bullet (`- `), a numbered item (`1. `), or a table data row. Its options and recommendation are nested under it, indented, and an indented line is never counted as a decision. A section whose text starts with "None" holds none. When the owner settles an open decision, it moves to Decisions with the answer. A change with no decisions writes "None." under both headings.

Only a maintainer settles a decision or rules a step ready, and a change becomes `Decided` only when every Decisions entry meets that rule. Each Decisions entry and each `ruled-ready` mark quotes the owner's words with the date and the source, as "Owner decisions" in [`.claude/rules/working-practices.md`](../.claude/rules/working-practices.md#owner-decisions) states, and `changes.py check` reports an Open decisions section that holds a heading or no first-column item.

## `steps.md`

| Section | Holds |
| :-- | :-- |
| Validation owed | What has to be measured or run before a step is trusted, and which step waits on it |
| Steps | The step entries |

A change decides once and lands in steps. A step is the unit that is built, reviewed, and merged: one branch and one pull request, carrying the specification edits, then the code and the tests, then the documentation that the step needs. A large change has many steps, and a small one has one.

Each step is a heading `<change>.S<n> <title>` followed by these fields, then the step's description:

```markdown
### 0072.S2 Registry read path
- status: Planned
- lanes: [specification, code, documentation]
- depends-on: [0072.S1]
- closes: [#470]

The read path applies the new rule, ...
```

- `status` is `Planned`, `Building`, `Landed`, or `Cancelled`.
- `lanes` lists the kinds of edit the step makes, in the order they land, which is always `specification`, `code`, then `documentation`. The `code` lane carries the code, its tests, and the manual-validation scenarios the step adds or changes.
- `depends-on` lists steps of any change that must land first. A reason for an edge, when it is not obvious, goes in the description. Steps that land together share a branch. When only part of the step waits, the entry carries `(part)`, such as `0072.S1 (part)`, and the description names the part: the rest of the step can land first, and the waiting part lands with or after the other step.
- `closes` lists the GitHub issues the step closes, as `#<number>`. A step that closes part of an issue lists it with `(part)` and names the part in its description, and the issue closes when its last part lands.

A step can be built while its change is `Draft` when none of the change's open decisions touches it and the owner rules so; the step then carries `- ruled-ready: <date>, <reason>`, and the board counts it as ready. Several small steps may share a branch.

### Status

| Status | Meaning |
| :-- | :-- |
| `Draft` | The change is being written, or it has open decisions, and no step has started other than a step ruled ready. |
| `Decided` | Every decision is settled, and no step has started. |
| `In progress` | At least one step is `Building` or `Landed`. Open decisions that arise during the build are listed in the change and on the board. While open decisions remain, only steps ruled ready may start, and `changes.py check` warns about a building step without a ruled-ready mark. |
| `Implemented` | Every step is `Landed` or `Cancelled`, at least one is `Landed`, and no open decision remains. The folder moves to `archive/`. |
| `Cancelled` | The change will not be done. The reason is in `review-history.md`, and the folder moves to `archive/`. |

The change's status follows from its decisions and its steps' statuses.

After a change is implemented, the specification holds what it decided, and each decision's reason becomes rationale in the spec section that owns it. The archive keeps the history, the alternatives, and the evidence.

## The step's pull request

Each step merges through a pull request under `.claude/rules/merging-pull-requests.md`. Its description is the step's digest, so the owner can review what the branch changed without reading the diff. It lists:

- the step or steps it builds;
- each spec section the step added, modified, or retired;
- the code and the tests of each, by package and test name, and the spec section each test cites;
- for a fix, the evidence that each new test fails before the fix, which "Tests for fixed behavior" in `.claude/rules/test-coverage.md` defines;
- the documentation pages edited, with their readers, or the reason none needed an edit;
- the manual-validation scenarios added or changed, or the reason none was needed, as `.claude/rules/manual-validation.md` requires;
- the checks run on the head with their results;
- the review outcome: "Review: pending" until the review comment that "Adversarial review before the merge" in `.claude/rules/merging-pull-requests.md` defines is posted, then a link to that comment, which lists the fixes made, the open decisions raised, and the issues filed;
- every default the agent applied without asking the owner;
- a `Closes #<number>` line for each issue the step's `closes` lists, except an issue the step closes only in part.

Once the review's findings are resolved, the merging session adds one records-only commit right before the merge. It sets each step the pull request builds to `Landed`, sets the change to `Implemented` and archives it when the step is the change's last, and regenerates the board. The records exemption under "Adversarial review before the merge" in `.claude/rules/merging-pull-requests.md` covers that commit, and "Landing" in the `build` skill gives the procedure. The commit reaches `main` only when the pull request merges, so the records on `main` say a step has landed exactly when it has. A step is `Building` only on its branch, and `main` shows it `Planned` until its pull request merges. A step being built is visible as its `change/<step>-<slug>` branch and its open pull request.

## `review-history.md`

One entry per review or revision, newest last. An entry has the date, the step it concerns when it concerns one, what triggered it (a review, an owner decision, or a revision), what was found, and what changed. `change.md` carries no history.

## Edits that need no change

An edit that changes no spec requirement, no defined value, and no behavior lands as a plain pull request with the checks green. Typos, glosses, links, page moves, and documentation edits that bring a page in line with the current specification are such edits.

## Programs

A program is a plan over several changes: its goal, its member changes, milestones with exit criteria, and the current milestone. Members stay in their own folders, and the program lists them by number, and each milestone's `steps` lists step identifiers, as a flow list or a block list, so a change can belong to two programs or move between them. A program changes whenever the plan does, including after implementation starts, and git history records each revision. Dependency edges live in the changes' steps. A program may also state how agents read its member changes together while it runs, such as which state counts as the target and how a conflict between members is raised, in a section named "Reading the program".

```yaml
---
program: "1.0"
goal: >-
  The 1.0 surface is implemented, and the specification states the result.
members: [0072, 0073]
milestones:
  - id: M1
    title: Registry read path
    steps: [0072.S1, 0072.S2]
    exit: The read path applies every rule of the change, and the integration tests pass.
current: M1
---
```

The front matter uses the keys the example shows and no others, with space indentation and no flow mappings; `changes.py` refuses any other form rather than guess.

`BOARD.md` is generated from the steps and the programs and is never edited by hand. For each milestone it lists the steps ready to start (every dependency landed or cancelled, and no open decision touching them), the steps waiting on decisions, and the blocked steps with what blocks them, and it lists the number of open decisions of each change. A step appears as building only on the board of its own branch, because `main` shows it `Planned` until its pull request merges.

## Workflow

A change moves through these activities. Their order is typical rather than fixed, and a change repeats any of them as often as it needs:

1. **Frame.** State the problem, the scope, and the open decisions, with evidence from the tree.
2. **Decide.** The owner settles the open decisions, steering the design through as many rounds as it takes.
3. **Build.** On one branch, edit the specification, then the code and the tests, then the documentation each reader needs, until the checks and the tests pass. A choice that neither the specification nor the Decisions section settles becomes an open decision, and the work on other items continues.
4. **Review.** Check the result, confirm or refute each finding, fix what needs no decision, and raise the rest as open decisions or issues.
5. **Land.** Add the records-only commit that records the step as landed, merge the step's pull request, and confirm that the issues it lists are closed. A cancelled change is archived in a pull request of its own.

## Helpers

The helpers are skills under `.claude/skills/` that any of these activities can use, in any order. A generic helper takes its target and its conventions as arguments, so it also works on documents and code outside this folder. A bound helper reads the layout of this folder. The logic of the bound helpers that needs no model is in `scripts/changes/changes.py`.

| Helper | What it does | Generic or bound |
| :-- | :-- | :-- |
| `review` | Reviews a target (a change, documents, a diff, a branch, or a pull request) with two subagents in parallel: a general reviewer, who reviews the target itself and cross-references it against the tree, the documentation, and the other changes of the same program, and a security reviewer. The session verifies each finding before it fixes or reports it, and it runs one round. An agent runs the adversarial review that `.claude/rules/merging-pull-requests.md` requires before every merge with it. | Generic |
| `tidy` | Brings a document into a template given as an argument: section order, terms first, each statement made once, history moved out, and the documentation style applied. A verifier refuses the edit if any decision, requirement, value, or dependency changes meaning. | Generic |
| `fact-check` | Checks each factual claim in a document against the tree, and optionally against live external sources, and reports the claims it cannot confirm. | Generic |
| `ask` | Turns the open questions in a document into multiple-choice questions with the recommendation first, and records each answer with its date in the section the caller names. In a change folder it records the answers in `decisions.md` with their sources and writes each decision into the change. | Generic |
| `build` | Carries out a change's steps on a branch cut from `main`: the specification first, then the code with its tests and manual-validation scenarios, then the documentation. It opens the step's pull request with the digest as its description, stops on a choice the change does not settle by recording it as an open decision, and gives the merging session the landing commit. | Bound |
| `change` | Runs the records commands below at the right moments in a change's life. | Bound |

## Records commands

`scripts/changes/changes.py` creates and checks the records. Run it from the repository root:

| Command | Use |
| :-- | :-- |
| `python3 scripts/changes/changes.py new <slug> [title]` | Create the next numbered change folder with `change.md`, `decisions.md`, `steps.md`, and `review-history.md`. |
| `python3 scripts/changes/changes.py status <number> <status>` | Set a change's status. It refuses a status the steps contradict, such as `Implemented` with a step open. |
| `python3 scripts/changes/changes.py step <step> <status>` | Set a step's status: `Building` when work starts, `Landed` in the records-only commit made right before its pull request merges, and `Cancelled` when it is dropped. It refuses `Landed` while a step it depends on, other than through `(part)`, has neither landed nor been cancelled. |
| `python3 scripts/changes/changes.py archive <number>` | Move an `Implemented` or `Cancelled` change to `changes/archive/<date>-<folder>/` and rewrite every relative link into and out of it. |
| `python3 scripts/changes/changes.py check` | Check every step entry (format, identifiers, `closes` entries, lane order, dependencies, cycles, and a landed step with an open dependency), each change's status against its steps, its open decisions, and its place in or out of `archive/`, and each program (its front matter, members, step references, milestone ids, and `current`). |
| `python3 scripts/changes/changes.py board` | Regenerate `changes/BOARD.md`. Run it after any status, dependency, or program edit, and commit it with that edit. It refuses to run while a program cannot be parsed. |
| `python3 scripts/changes/changes.py links` | List broken links under `changes/`. |

CI runs `check`, `board --check`, and the script's tests on every pull request.

## Checks outside this folder

`changes/` records proposed and historical states, so the checks that hold the repository to current truth leave it out, as they leave out `proposals/`: the stale-reference greps in CI and the documentation audits.
