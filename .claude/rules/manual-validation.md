# Manual validation

Project-wide rule for keeping `test/manual-validation.md` current with what users can observe. That document holds the hand-runnable end-to-end scenarios that validate a build before a release. This rule decides when a pull request adds or changes a scenario. The document's own "How to use this document" section governs how a scenario is written.

## Top-level principle

A pull request that adds or changes a user surface adds a manual validation scenario for it, or updates the scenario that already covers it, in the same pull request. A change that leaves every user surface as it was needs no scenario. The automated suites cover the rest, and the document stays a release checklist.

## What counts as a user surface

A user surface is something a user, an author, or an operator invokes, configures, reads, or depends on, such as:

- a `podium`, `podium-server`, or `podium-mcp` command, flag, exit status, or output that a person or a script reads;
- an HTTP route, status code, header, request member, response member, or error code;
- an MCP meta-tool, resource, argument, or result member;
- the public API of a language SDK;
- an environment variable, `registry.yaml` key, `sync.yaml` key, or Helm chart value, and a startup refusal or a changed default;
- a file that a consumer writes or reads, such as a harness layout, the sync lock, an output record, or a marketplace repository;
- an authoring format: a manifest field, a layer layout rule, a lint code, or an ingest refusal;
- a web UI page, control, or displayed value;
- an upgrade, migration, or rollback step an operator runs;
- a security control a user or an operator relies on, such as a visibility rule, a signature or attestation check, or an authentication path.

## When a scenario is needed

- **A new user surface** gets a scenario that exercises it end to end through the shipped binaries, the SDKs, or the web UI. An existing scenario can absorb it as new steps when it already sets up what the surface needs.
- **A modified user surface** updates every scenario whose commands or expected results the change makes wrong, and adds steps where no scenario exercises the modified behavior yet.
- **A removed user surface** removes or rewrites the steps that exercise it.

A scenario is not needed for:

- a refactor, a performance change, or an internal change that leaves every user surface as it was;
- a fix that restores the specified behavior of a surface that a scenario already exercises, when that scenario's expected results already state the specified behavior;
- a test-only, CI-only, documentation-only, or spec-only change;
- a change that the automated suites cover completely and that a person would not check by hand before a release, such as a log line no one reads or an internal metric label.

A small change to an existing surface gets a step in an existing scenario rather than a new scenario.

## Changing an expected result

An expected result changes only when the specified behavior changes. The pull request that edits an expected result cites the spec section or the documentation page that states the new behavior. Never rewrite an expected result to match what the build now prints. A scenario that fails against a build is a product finding until the spec shows that the new behavior is intended. The same applies to a removed check and to an expectation made looser.

## Writing and running the scenario

- Expected results come from the spec and the documentation rather than from the output of the build.
- The scenario follows the conventions of `test/manual-validation.md`: the isolation block, loopback ports that no other scenario binds, cleanup, commands that run under bash and under zsh, and, for a security control, a check that the control is switched on and a negative control.
- A new scenario gets a line in the scenario index.
- The author runs every new or changed step against the branch's build before the review, and states the result in the pull request description. A step that needs credentials or infrastructure the author lacks is marked as such in the description, with the steps that were run.

## Review

The adversarial reviewer under [`merging-pull-requests.md`](merging-pull-requests.md) decides whether the change adds, modifies, or removes a user surface under the lists above, and whether the pull request carries the scenario work the change needs.

- A needed scenario or step that is missing is a finding. The fix adds it before the merge.
- A scenario added for a change that needs none is a finding as well, because each scenario adds to the release checklist.
- An expected result changed without a specified behavior change is a finding.
- The reviewer runs each new or changed step that runs on a laptop without credentials against the branch's build, and records the result in the review. A step that needs credentials or external infrastructure is checked against the spec and recorded as not run.

## Pull request description

The description names the scenarios and steps the pull request adds or changes, or states in one sentence why none were needed, for example "No manual validation: the change restores the behavior that S12 step 4 already expects."

## Where this rule applies

- Every pull request into `main`, a `release/*` branch, or a `feature/*` branch.
- Agents and workflows that write such changes, and the reviewers they start before a merge.

## Maintenance

When a release finds a user surface that no scenario covered, add the kind of surface to the list above if it is missing.
