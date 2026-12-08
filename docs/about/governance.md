---
title: Governance
nav_order: 3
description: "How decisions are made: the maintainer model, transition criteria, and the change process."
---

# Governance

This page describes how decisions about Podium are made: the current maintainer model, the criteria for moving to a steering committee, and the change process for spec changes. It also lists the license terms and the contact points.

## Current model: Benevolent Dictator for Now (BDfN)

During the design and early build phases, a single maintainer has final decision authority over architecture, merges, releases, and community policy. The model is intentionally lightweight and is not intended to be permanent.

## Transition to a steering committee

The BDfN model transitions to a multi-maintainer steering committee when the project has **three or more regular contributors**. A regular contributor is someone who has done all of the following:

- Landed substantive changes beyond typos or docs in `main`.
- Participated in architectural discussions or change reviews.
- Sustained that activity for at least three months.

When the criteria are met, the transition follows these steps:

1. The maintainer proposes an initial committee.
2. The committee drafts a charter that covers decision rules, voting, membership, and rotation.
3. This page is updated to describe the new model.

## Decision-making

Spec changes follow a change process. A change is a folder under [`changes/`](https://github.com/lennylabs/podium/tree/main/changes) named `NNNN-<slug>`, where `NNNN` is the next four-digit number after the highest change or proposal number. The folder records the problem, the scope, the design, the open and settled decisions, the steps that build the change, and the history of its reviews. [`changes/README.md`](https://github.com/lennylabs/podium/blob/main/changes/README.md) defines the records.

A change moves through these activities, repeating any of them as often as it needs:

1. **Frame.** The change states the problem, the scope, and the open decisions, with evidence from the code and the spec.
2. **Decide.** A maintainer settles each open decision, and the change records the answer and its date.
3. **Build.** Each step lands through a pull request, and small steps may share one: the spec edits first, then the code and the tests, then the documentation.
4. **Review.** A reviewer independent of the step checks the result before the pull request merges.
5. **Land.** The step's pull request merges, and the change is archived under `changes/archive/` after its last step.

An edit that changes no spec requirement, no defined value, and no behavior, such as a typo or a documentation page brought in line with the spec, lands as a plain pull request. The proposals under [`proposals/`](https://github.com/lennylabs/podium/tree/main/proposals) record the process the project used before changes, and they stay as written.

- **Changes** are written as numbered folders under [`changes/`](https://github.com/lennylabs/podium/tree/main/changes). A problem can be raised first as an issue or a GitHub Discussion, and a change step lists the issues it closes.
- **Discussion** happens in the open, and anyone can participate.
- **Decisions** are recorded with the maintainer's answer and its date in the change's `decisions.md`, and the reasons for a cancelled change are recorded in its `review-history.md`.
- After the steering committee forms, consensus is the preferred decision mode, and a simple-majority vote is the fallback.

## License and DCO

- **License.** Podium is licensed under [MIT](https://github.com/lennylabs/podium/blob/main/LICENSE). Contributions are accepted under the same license.
- **Developer Certificate of Origin.** Every commit must be signed off with `git commit -s`. Podium requires no separate CLA.

## Contact

- **Issues and discussions:** [github.com/lennylabs/podium](https://github.com/lennylabs/podium)
- **Security:** the [security policy](https://github.com/lennylabs/podium/blob/main/SECURITY.md)
- **Conduct:** the [Contributor Covenant](https://github.com/lennylabs/podium/blob/main/CODE_OF_CONDUCT.md)
