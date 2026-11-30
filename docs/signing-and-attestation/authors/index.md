---
title: For layer authors
nav_order: 4
description: Pages for the author of a layer repository who sets up the signing that a layer trust policy requires, on GitHub Actions or in another environment.
---

# For layer authors

These pages are for the author of a layer repository. They set up the CI step that signs the layer's artifacts on each change, so that the registry and the consumers can verify who signed the content. Read [Basic concepts](../concepts) and [How Podium uses them](../in-podium) first.

| Page | When it applies |
|:--|:--|
| [Sign on GitHub Actions](github-actions) | The repository is on GitHub. `podium attest init` writes the whole workflow. |
| [Sign in other environments](other-environments) | Another CI system, a key pair in place of keyless signing, or a second signer such as a scanner. |
