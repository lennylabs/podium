# Test coverage

Project-wide rules for testing new and changed code in Podium. These rules apply to every change to Go code under `pkg/`, `internal/`, and `cmd/`, and to the SDKs under `sdks/` through their own test suites.

## Top-level principle

New and changed code carries tests. The new code reaches at least 85% line coverage, and a test exercises it at the highest level its behavior reaches, up to end-to-end. A fix carries a test that fails without it.

## Coverage threshold

- New or changed code reaches at least 85% line coverage.
- Measure coverage across packages, because a package's code is often exercised by another package's tests. Use the cross-package profile that CI uses: `go test -coverpkg=./... -coverprofile=cover.out ./...`, or the subset of packages the change touches. A per-package run such as `go test ./pkg/foo/` reports only that package's own tests and undercounts code reached from another package. A server middleware exercised by a `serverboot` integration test is one example of code that a per-package run scores as uncovered.
- Inspect per-function coverage with `go tool cover -func=cover.out` and add tests for the functions below the threshold.
- A function below 85% needs a test for the uncovered branch, or a comment that names why the branch cannot run.

## Codecov on a pull request

Codecov reports the coverage of the changed lines, and it is a separate signal from the test lanes. A pull request is not green until it has reported.

- Wait for `codecov/patch` before merging. The test lanes finishing says the tests passed; it says nothing about whether the changed lines are covered, and the two land at different times.
- Read it as a **check-run**, not a commit status. `gh api repos/<owner>/<repo>/commits/<sha>/check-runs` lists it. The commit-status endpoint carries no codecov context on this repository, so polling `commits/<sha>/status` reports an empty list forever and reads as "codecov has not answered" when it has.
- Treat codecov's absence and its refusal differently. A run whose upload step succeeded and whose check has not appeared is still in flight; the upload logs `Upload queued for processing complete` when the data reached Codecov. A check that reported a failure is a coverage result to act on.
- The local figure and the reported one are computed differently, so a local measurement above the bar predicts the check rather than replacing it.

## Test level

- Unit tests cover pure functions, branch logic, and error mapping.
- Integration tests cover a component wired to its real collaborators in one process. A registry behind the meta-tool server, driven over HTTP with an in-memory store, is an integration test.
- End-to-end tests cover behavior that appears only when the compiled binary runs: the boot sequence, configuration validation, the command-line interface, and signal handling.
- Add a test at the highest level the change reaches. A change to request handling gets an integration test. A change to the boot path or the CLI gets an end-to-end test. A pure helper gets a unit test.

## Tests for fixed behavior

A pull request that fixes a defect adds a test that pins the fixed behavior. Coverage of the changed lines does not satisfy this rule, because a line can be covered by a test that never checks the result the fix restores. This section applies to fixes in the code listed under *Where these rules apply* and to fixes to the tests under `test/`. A fix confined to documentation, CI workflows, or rule text carries no obligation under this section. A new runnable documentation example still needs its `tools/doccov` entry and end-to-end test, as [`spec-driven-development.md`](spec-driven-development.md) requires.

- The test fails against the pre-fix code and passes with the fix. The pre-fix code is the merge base for a fix the pull request carries from its first commit, and the commit before the fix for a fix made in response to a review.
- The failure is the test's assertion on the wrong result. A test that fails on the pre-fix code only because it does not compile does not count. When the fix adds the API the test calls, revert only the fix's behavioral lines to observe the failure.
- Run the test by name with `-v` in both states and confirm that it reports `--- FAIL` before the fix and `--- PASS` after it. A `--- SKIP` in either run does not count. For the SDKs, use the per-test result line of `pytest -v` or of the Node test runner, which also distinguishes a skip from a pass. A test that skips on the local platform is confirmed on a platform where it runs, such as the Linux CI lane. The pull request quotes the failure message from the pre-fix run and names the platform that produced each result.
- The test asserts the observable result that was wrong: the response, the exit code, the stored row, the error code, or the absence of a leaked value. A test that only runs the changed code without asserting that result does not count.
- The test runs at the level that owns the behavior, following the test levels above, and at least at the level where the defect was observed. Identity, visibility, and CLI behavior are owned end-to-end under `test/e2e/`. Reconciliation, idempotency, and deduplication are owned at integration. Harness output paths and layouts are owned by `test/materialization/`, store and SPI contracts by `test/conformance/`, and pure logic and error mapping by unit tests. A unit test can be added alongside the owning-level test.
- A race gets a deterministic test that forces the interleaving through a hook or an injected dependency. A stress test under `-race` does not satisfy this requirement on its own.
- The pull request for a fix to a flaky test, including a test under `test/`, states how the flake was reproduced, through a forced interleaving or a `-count=N` run that failed before the fix, and shows the same run passing after the fix.
- The pull request for a fix to a test that missed a defect shows that the corrected test fails when the behavior it guards is broken, by reverting or mutating the product lines it covers, and passes on the current code. This check replaces the pre-fix run of the first bullet.
- A reviewer's or a reporter's reproduction is the starting point for the test. Keep its setup and its assertion, and give it a name that describes the behavior rather than the review.
- A change that adds or changes behavior without fixing a defect carries tests that assert each behavior it introduces, covering the paths the *Test-driven* section of [`spec-driven-development.md`](spec-driven-development.md) lists.

## Code that runs in a spawned process

- The end-to-end tests start the `podium` binary as a subprocess. A plain `go test` coverage profile records only the test process, so lines that run inside the spawned binary read as uncovered even when an end-to-end test drives them. The boot path, configuration validation, and the CLI fall in this category.
- Cover this code with an end-to-end test that drives the behavior through the binary and asserts the observable result: the exit code, the error envelope, or the response body.
- Measure the subprocess coverage when you need to confirm it. The command harness in `internal/testharness/cmdharness` builds the binary with `-cover` when `GOCOVERDIR` is set, so `GOCOVERDIR=$(mktemp -d) go test ./test/e2e/...` records the subprocess execution into that directory. Convert it with `go tool covdata textfmt -i=$GOCOVERDIR -o=e2e.txt` and read it with `go tool cover -func=e2e.txt`.
- Keep the end-to-end test even when the default `go test` profile does not move. Removing it to simplify a coverage report removes the only check on that code.

## Where these rules apply

- Go code under `pkg/`, `internal/`, and `cmd/`.
- The SDKs under `sdks/` meet the same bar through their own suites: pytest for `podium-py`, and the Node test runner for `podium-ts`.

## How to apply when editing

1. Identify the level the change reaches and add or extend a test there.
2. For a fix, write the test that reproduces the defect first, confirm that its assertion fails against the pre-fix code, then confirm that it passes with the fix. A fix to a test uses the check that *Tests for fixed behavior* gives for its kind.
3. Run the cross-package coverage profile over the packages you changed and confirm the new lines reach 85%.
4. For a boot-path or CLI change, add or extend an end-to-end test under `test/e2e/` and assert the observable result.
5. For a branch that needs external infrastructure such as a live database or a real identity provider, cover it in the live or nightly suite and make the default run skip it cleanly.

## Escape hatches

- A branch that cannot run without external infrastructure may be covered by a live or nightly test instead of the default suite.
- A defect that reproduces only against external infrastructure gets its test in the live or nightly suite, and the pull request names that suite and records the before-and-after runs. When an in-process fake or the in-memory store reproduces the defect, the default suite carries a test as well. A reviewer without the infrastructure records the test as read and not run.
- Generated code and vendored code are exempt.
- An unreachable branch, such as a default arm on an exhaustive switch or a guard against a condition the type system already prevents, carries a comment that names why instead of a contrived test.

## Maintenance

When a new coverage gap pattern surfaces in review, add a specific, actionable rule above. Keep each rule actionable and specific.
