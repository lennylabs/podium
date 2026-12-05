# Manual validation

Project-wide rule for keeping `test/manual-validation.md` current with what users can observe. That document holds the hand-runnable end-to-end scenarios that validate a build before a release. This rule decides when a pull request adds or changes a scenario. The document's own "How to use this document" section governs how a scenario is written.

## Top-level principle

A pull request that adds, modifies, or removes a user surface adds, updates, or removes the manual validation steps that cover it in the same pull request, as *When a scenario is needed* describes. A change that leaves every user surface as it was needs no scenario. The automated suites cover changes that alter no user surface, which keeps the document a release checklist.

## What counts as a user surface

A user surface is something a user, an author, or an operator invokes, configures, reads, or depends on, such as:

- a `podium`, `podium-server`, or `podium-mcp` command, flag, exit status, or output that a person or a script reads;
- an HTTP route, status code, header, request member, response member, or error code;
- an MCP meta-tool, resource, argument, or result member;
- the public API of a language SDK;
- an environment variable, `registry.yaml` key, or `sync.yaml` key, including its default and the startup refusals it causes;
- a file that a consumer writes or reads, such as a harness layout, the sync lock, an output record, or a marketplace repository;
- an authoring format: a manifest field, a layer layout rule, a lint code, or an ingest refusal;
- an audit event or audit field, an outbound webhook or change-event payload, an exported span attribute, or a metric and the rule for who may read it;
- a Helm chart resource or value, the published container image, the Compose file, or a released binary;
- a web UI page, control, or displayed value;
- an upgrade, migration, or rollback step an operator runs; or
- a security control a user or an operator relies on, such as a visibility rule, a signature or attestation check, or an authentication path.

## When a scenario is needed

- **A new user surface** gets a scenario that exercises it end to end through the shipped binaries, the SDKs, or the web UI. An existing scenario can absorb it as new steps when it already sets up what the surface needs.
- **A modified user surface** updates every scenario whose commands or expected results the change makes wrong, and adds steps where no scenario exercises the modified behavior yet.
- **A removed user surface** removes or rewrites the steps that exercise it.

A scenario is not needed for:

- a refactor, a performance change, or an internal change that leaves every user surface as it was;
- a fix that restores the specified or documented behavior of an existing surface. When a scenario's expected result states the defective behavior, the fix corrects that expected result under *Changing an expected result*;
- a test-only change, a CI change that alters no published artifact, a documentation-only change, or a spec-only change;
- a change whose observable result neither a person nor a consuming tool reads, such as a debug log line.

A small change to an existing surface gets a step in an existing scenario rather than a new scenario. A scenario covers what a person checks by hand before a release. A step that only restates an automated test's assertion, without reaching output that test does not read, is unneeded. The `change-proposal` skill stages scenarios under its own criteria, and where they differ, this rule governs at review.

## Changing an expected result

An expected result changes when the specified behavior changes, or when it contradicts the spec or the documentation as they stand. Either way, the pull request that edits it cites the spec section or the documentation page that states the behavior. Never rewrite an expected result to match what the build now prints. A scenario that fails against a build is a product finding until the spec shows that the new behavior is intended. The same applies to a removed check and to an expectation made looser.

## Writing and running the scenario

- Expected results come from the spec and the documentation rather than from the output of the build.
- The scenario follows the "How to use this document" section of `test/manual-validation.md`, including its isolation block, its Conventions list, and its Cleanup step.
- A new scenario takes the next ID after the highest one in the scenario index and adds its row there. When a merge of the base branch brings in the same ID, the branch renumbers its scenario.
- The author runs each scenario that has a new or changed step against the branch's build before the review, and states the result in the pull request description. A scenario that needs credentials or infrastructure the author lacks is marked as such in the description, with the steps that were run.

## Review

The adversarial reviewer under [`merging-pull-requests.md`](merging-pull-requests.md) decides whether the change adds, modifies, or removes a user surface under the lists above, and whether the pull request carries the scenario work the change needs.

- A needed scenario or step that is missing is a finding. The fix adds it before the merge.
- A scenario added for a change that needs none is a finding as well, because each scenario adds to the release checklist.
- An expected result changed without a basis under *Changing an expected result* is a finding.
- The reviewer runs each scenario that has a new or changed step, from the isolation block through the last changed step, against the branch's build, and records the result in the review. A scenario that needs credentials or infrastructure that its Prerequisites name and the reviewer lacks is checked against the spec and recorded as not run, with the reason.

## Pull request description

A pull request that changes code under `pkg/`, `cmd/`, `internal/`, `sdks/`, `web/`, or `deploy/`, the root `Dockerfile` or `docker-compose.yml`, or the release workflow names the scenarios and steps it adds or changes, or states in one sentence why none were needed, for example "No manual validation: the change restores the behavior that S12 step 4 already expects."

## Where this rule applies

- Every pull request into `main`, a `release/*` branch, or a `feature/*` branch.
- Agents and workflows that write such changes, and the reviewers they start before a merge.

## Maintenance

When a release finds a user surface that no scenario covered, add the kind of surface to the list above if it is missing.
