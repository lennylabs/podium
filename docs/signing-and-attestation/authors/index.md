---
title: Layer authors
nav_order: 4
description: Lists the pages that set up the signing a layer trust policy requires, for a layer repository on GitHub Actions or in another environment.
---

# Layer authors

These pages set up the CI step that signs a layer repository's artifacts on each change, so that the registry and the consumers can verify who signed the content. Read [Signing concepts](../concepts) and [Signing paths and terms](../in-podium) first.

| Page | When it applies |
|:--|:--|
| [Sign on GitHub Actions](github-actions) | The repository is on GitHub. `podium attest init` writes the complete workflow. |
| [Sign in other environments](other-environments) | Another CI system, a key pair in place of keyless signing, or a second signer such as a scanner. |
