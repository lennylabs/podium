# Documentation updates

Project-wide rule for keeping the documentation current with the code. It applies to every pull request whose change a user, an author, or an operator can observe, whatever files it touches. That includes Go code under `pkg/`, `cmd/`, and `internal/`, the SDKs under `sdks/`, the web UI under `web/`, the Helm chart under `deploy/`, the root `Dockerfile` and `docker-compose.yml`, and the release workflow `.github/workflows/release.yml`. [`doc-style.md`](doc-style.md) governs how the documentation is written, and this rule governs when it changes.

## Top-level principle

A pull request that changes what a user, an author, or an operator observes or does updates the documentation in the same pull request. The documentation describes the behavior of the branch it sits on, so a merged change never leaves a page that describes the old behavior.

## What a change updates

A change updates every page that describes the behavior it changes, and it adds a description where none exists. The following surfaces have a fixed home:

| Change | Page to update |
|:--|:--|
| A new, changed, or removed environment variable, `registry.yaml` key, or flag of `podium-server` | `docs/reference/configuration.md` |
| A new, changed, or removed `podium` command, flag, or output | `docs/reference/cli.md` |
| A new, changed, or removed HTTP route, status code, header, or response member | `docs/reference/http-api.md` |
| A new or changed error code, or a new cause of an existing one | `docs/reference/error-codes.md` |
| A new or changed audit event or audit field | `docs/reference/audit-events.md` |
| A new, changed, or removed Helm chart value | `docs/deployment/modes/helm-chart.md` |
| A new, changed, or removed manifest frontmatter field | `docs/authoring/frontmatter-reference.md` |
| A new or changed lint code | `docs/managing/quality.md` |
| A new or changed metric, or a change to who may read `/metrics` | `docs/deployment/operations/observability.md` |
| A change an operator acts on at upgrade or at rollback: a new startup refusal, a changed default, a data migration, a removed setting, or a behavior change an existing deployment notices | the unreleased section of `docs/deployment/operations/upgrade-notes.md` |
| Any change a user, an author, or an operator observes | an entry in the `[Unreleased]` section of `CHANGELOG.md`, grouped as [`release-process.md`](release-process.md) describes |

When `upgrade-notes.md` has no unreleased section, which happens after a release until the next note, add `## X.Y.Z (unreleased)` for the next release above the most recent release.

The concept, how-to, authoring, consuming, and deployment pages that describe the behavior are updated as well. Find them by searching `docs/` for the setting, the command, the error code, and the terms the change touches, and update each match that the change makes inaccurate. A page that describes removed behavior loses that description. A new runnable example needs its `tools/doccov/manifest.yaml` entry and the end-to-end test that executes it, as [`spec-driven-development.md`](spec-driven-development.md) requires. A diagram whose content the change makes wrong is updated under [`doc-diagram-style.md`](doc-diagram-style.md).

The documentation cites no specification section numbers, as [`doc-style.md`](doc-style.md) requires, and it states the behavior directly rather than pointing at the spec.

## Changes that need no documentation

A change needs no documentation update when nothing a user, an author, or an operator observes changes: a refactor that preserves behavior, a test-only change, or a CI change that alters no published artifact. A spec change that lands before the code that implements it changes no page either, because the documentation describes the behavior the branch implements, and the pages change in the pull request that lands the code.

A fix that restores the documented behavior changes no page, and its `CHANGELOG.md` entry follows [`release-process.md`](release-process.md): a fix to behavior a release shipped adds a `Fixed` entry, or a `Security` entry, and a fix to work no release shipped adds none.

The pull request description states the reason a page did not change in one sentence, for example "No docs change: the fix restores the behavior `configuration.md` already describes."

## Review

The adversarial reviewer under [`merging-pull-requests.md`](merging-pull-requests.md) checks the documentation as part of the change. Missing documentation for an observable change is a finding, and so is a page the change makes inaccurate, an upgrade note that omits an action an operator must take, and a sentence that contradicts the code. The reviewer checks a statement against the code or the built binary rather than against the pull request description.

## How to apply when editing

1. List what the change makes observable: settings, commands, routes, error codes, audit events, metrics, defaults, refusals, and behavior.
2. Update the fixed-home page for each item in the table above.
3. Search `docs/` for each item and for the terms the change touches, and update or remove each statement the change makes inaccurate.
4. Write the upgrade note when an operator must act or will notice the change, and the `CHANGELOG.md` entry.
5. Run `cd site && npm run check` and `make doccov-check`.
6. State in the pull request description which pages changed, or why none needed to.

## Where this rule applies

- Every pull request into `main`, a `release/*` branch, or a `feature/*` branch whose change a user, an author, or an operator can observe, including changes to the published container image, the Compose file, and the release workflow.
- Agents and workflows that write such changes, and the reviewers they start before a merge.

## Maintenance

When a review finds a recurring documentation gap that this rule does not cover, add the surface to the table above or a specific step to the list.
