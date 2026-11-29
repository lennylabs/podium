# 4. Artifact Model

## 4.1 Artifacts Are Packages of Arbitrary Files

An artifact is a directory with one or two manifest files at its root.

**Every non-skill artifact has an `ARTIFACT.md`.** It is a markdown file with YAML frontmatter that carries Podium's canonical schema (universal fields, caller-interpreted fields, and type-specific fields). The frontmatter is what the registry indexes. For non-skill types, the prose body is what the host reads when the artifact is loaded.

**Skill artifacts (`type: skill`) have a `SKILL.md`** that complies with the [Agent Skills specification](https://agentskills.io/specification). `SKILL.md` carries the standard's required frontmatter (`name`, `description`) and any of the standard's optional fields (`license`, `compatibility`, `metadata`, `allowed-tools`); its prose body holds the agent-facing skill instructions. A package (§4.2) whose root holds a `SKILL.md` and no `ARTIFACT.md` is a skill artifact, and the registry indexes its `SKILL.md` frontmatter. `SKILL.md` `metadata` can carry the Podium-only fields that §4.3.4 lists under **Podium fields in `metadata`**. An optional `ARTIFACT.md` beside `SKILL.md` carries Podium-only frontmatter and omits the prose body (a one-line pointer comment is allowed). Field allocation, version precedence, and lint are in §4.3.4.

**Bundled resources alongside the manifest are arbitrary files.** Python scripts, shell scripts, templates, JSON / YAML schemas, evaluation datasets, model weights, binary blobs, or anything else the host needs at runtime. The registry treats these as opaque versioned blobs.

### First-class types

Full lint coverage, conformance suite participation, broad adapter support:

- `skill`: instructions (and optional scripts) loaded into the host agent's context on demand. A skill whose `invocation` is `user` (§4.3.4) is meant for a human to invoke, typically as a slash command. Adapters materialize it with the harness's user-only control or as the harness's native command file (§5.2, §6.7), so the harness does not load it on its own. It stays discoverable and loadable through the meta-tools (§5).
- `agent`: a complete agent definition meant to run in isolation as a delegated child.
- `rule`: passive context loaded by the harness based on its `rule_mode` (`always`, `glob`, `auto`, `explicit`); see §6.7.1 for adapter mapping.
- `hook`: a lifecycle observer for the agent loop with a declared `hook_event` from the canonical taxonomy (§4.3.5) and a shell `hook_action`.

### Built-in extension types

Schemas and lint rules but no conformance commitment beyond what the type owner specifies:

- `mcp-server`: an MCP server registration (name, endpoint, auth profile, description).

### Example extension type identifiers

Names a deployment can register through the `TypeProvider` SPI (§9) when it has a use for them. Podium does not ship implementations for these:

- `dataset`, `model`, `eval`, `policy`.
- `workflow` is reserved for future multi-agent flows.

The type system is extensible: deployments register additional types with their own lint rules. Podium treats every type uniformly for discovery, search, and load; type-specific runtime behaviour lives in hosts.

**Removed types.** `command` and `context` are not artifact types. A command is a skill whose `invocation` is `user` (§4.3.4, §5.2). Reference material is a skill's `references/` resources, a skill that carries reference material and whose description says so, or a `DOMAIN.md` body (§4.5). An `ARTIFACT.md` whose frontmatter `type` is `command` or `context` is refused. Ingest rejects it with `ingest.invalid_artifact` (§6.10) before lint and before every other per-artifact ingest rule except the §4.6 no-inheritance rule, which is applied first (§7.3.1), so an `ARTIFACT.md` that both declares `extends:` and names a removed type reports the §4.6 rejection. The rejection carries `details.constraint: "type_removed"` and no other `details` member, and its reason names the replacement and names no layer. The rejected artifact is not stored, so it collides with no other artifact under the §4.6 collision rule. A filesystem-source `podium sync` drops it before it applies the collision rule (§13.11.3), and `podium lint` reports it as an error. The rule applies whatever `TypeProvider` is registered. The workspace local overlay applies no ingest rule (§6.4). A consumer materializes an overlay artifact of a removed type as follows: the `none` adapter writes the canonical layout, the `claude-code` adapter writes its `ARTIFACT.md` and bundled resources under `.claude/podium/<artifact-id>/`, and every other adapter writes nothing for it.

**MCP server names.** The `name` of an `mcp-server` artifact is the key of its entry in the configuration files that harnesses read, such as `mcpServers.<name>` in `.mcp.json` and the `[mcp_servers.<name>]` table of `.codex/config.toml` (§6.7). When an `mcp-server` artifact declares `name`, the value is 1 to 64 characters, each an ASCII letter, an ASCII digit, `_`, or `-`. An `mcp-server` that declares no `name` takes the last segment of its canonical ID as the key, and the rule does not apply to it. Ingest rejects an `mcp-server` artifact whose declared `name` breaks the rule with `ingest.invalid_artifact` (§6.10) after the removed-type rule above and before lint. The rejection carries `details.constraint: "mcp_server_name"` and no other `details` member, and its reason holds no part of the name and names no layer. The rejected artifact is not stored, so it collides with no other artifact under the §4.6 collision rule. A filesystem-source `podium sync` drops it before it applies the collision rule (§13.11.3), and `podium lint` reports it as an error. Ingest does not re-check a stored row, and the workspace local overlay applies no ingest rule (§6.4), so a consumer applies the rule again before it writes. `podium sync` and `load_artifact` refuse to materialize such an artifact for every harness other than `none` with `materialize.untranslatable` and `details.constraint: "mcp_server_name"` (§6.9), and a §7.8 render fails its target on one. Without the rule, a name that holds a quote, a dot, or a line break could address another table of a TOML file, or add one, and change the entry of another artifact. Adapters also encode every key and value they write by the rules of the file's format (§6.7), so a name the rule does not cover, such as an ID segment, stays one key.

A stored row whose type is `command` or `context` is retired. The registry treats it as §4.6 treats a stored row whose `ARTIFACT.md` declares `extends:`: no read path serves it, the ingest collision check and the registry-assigned-version rules (§7.3.1) treat it as a soft-deleted row (§8.4), it is not served again when its layer is restored, the §4.7.8 quota read counts it, and ingest counts it as a stored earlier version of its ID when it decides whether a new version flipped `deprecated: true` (§7.3.2). Its `(artifact_id, version)` stays immutable, so a converted artifact is ingested at a new version. §4.7.3 states when the reverse index admits its edges. This rule rewrites and deletes no stored row.

**Unparseable manifests.** An artifact whose `ARTIFACT.md` or `SKILL.md` frontmatter does not parse is refused, and the refusal does not stop the other artifacts of its layer. Frontmatter does not parse when the file has none, when it is not valid YAML, when its root is not a mapping, or when a field holds a value of a kind its definition does not allow, such as a `name` or a `description` that is a mapping. A sequence or a mapping under a `SKILL.md` `metadata` key does not make the frontmatter unparseable (§4.3.4). An artifact whose `ARTIFACT.md` declares `type: skill` and whose package root holds no `SKILL.md` is refused under this rule as well, because its skill document is absent, and its reason names the missing `SKILL.md`. So is an artifact whose `type`, `sensitivity`, or `replaced_by` resolves to a value that is not valid UTF-8, which a `!!binary` scalar produces (§4.7.6). Ingest rejects the artifact with `ingest.invalid_artifact` (§6.10) before every other per-artifact ingest rule, including the §4.6 no-inheritance rule and the removed-type rule above, because neither can be evaluated without the parsed frontmatter. The rejection carries `details.constraint: "manifest_unparseable"` and no other `details` member, and its reason names the file and the parse error and names no layer. The rejected artifact is not stored, so it collides with no other artifact under the §4.6 collision rule. A filesystem-source `podium sync` drops it before it applies the collision rule (§13.11.3), and `podium lint` reports it among its refused artifacts (§7.3.1). A stored row is not re-parsed under this rule. A directory that cannot hold an artifact at all, such as a root-level manifest with no canonical ID (§4.2), still fails the walk of its layer.

The type determines indexing, loading semantics, governance requirements, and search ranking.

**Manifest size lint.** Lint estimates a token count as the byte length divided by four, rounded up. Lint errors when manifest content exceeds 20,000 estimated tokens by default, and the cap is configurable (§13.12). Larger reference content belongs in a skill's `references/` directory (§4.3.4), or, when no single skill owns it, in a skill that carries reference material and whose description says so. For skills, the cap applies to the `SKILL.md` body; the agentskills.io spec recommends keeping `SKILL.md` body content under 5K tokens and ≤ 500 lines, with longer reference material moved into `references/`.

**Package layout example (skill).** A skill that ships with a Python script and a Jinja template, following the agentskills.io directory conventions (`scripts/`, `references/`, `assets/`):

![Artifact package layout for a skill: a single directory containing SKILL.md (required for a skill), an optional ARTIFACT.md, and optional scripts/, references/, assets/, or other files. An artifact of any other type carries ARTIFACT.md and no SKILL.md.](../docs/assets/diagrams/artifact-package.svg)

<!--
ASCII fallback for the diagram above (artifact package layout):

  finance/close-reporting/run-variance-analysis/
    ARTIFACT.md            [OPTIONAL] Podium-only frontmatter
    SKILL.md               [REQUIRED] agentskills.io body
    scripts/               [OPTIONAL] code resources
      variance.py
      helpers.py
    references/            [OPTIONAL] supporting reference documents
      variance-explained.md
    assets/                [OPTIONAL] templates, schemas, fixtures
      variance-report.md.j2
      output-schema.json
-->


**Package layout example (non-skill).** An agent that ships with input and output schemas:

```
finance/procurement/vendor-compliance-check/
  ARTIFACT.md
  schemas/
    input.json
    output.json
```

**Three size thresholds with distinct roles:**

- **Inline cutoff (256 KB, 262144 bytes)**: a resource at or below this size is returned in the `load_artifact` response body; a resource above it is returned as a presigned URL. A resource the registry holds inline on the manifest record is returned inline at any size (§7.2).
- **Per-file soft cap (1 MB, configurable, §13.12)**: ingest-time warning above this.
- **Per-package soft cap (10 MB, configurable, §13.12)**: ingest-time error above this.

For resources larger than the per-package cap (model files, datasets), use the `external_resources:` mechanism (§4.3): the manifest references pre-uploaded object-storage URLs with content hashes and signatures; bytes don't transit the registry. Caps don't apply to external resources.

## 4.2 Registry Layout on Disk

The registry's authoring layout is a domain hierarchy. Directories are domain paths and the leaves are artifact packages. The **canonical artifact ID** is the directory path under the registry root (e.g., `finance/ap/pay-invoice`). All references (`delegates_to:`, glob patterns) use this ID, optionally suffixed with `@<semver>` or `@sha256:<hash>`.

![Registry layout on disk: a directory tree under registry/ where each leaf directory is an artifact package and intermediate directories form the domain hierarchy.](../docs/assets/diagrams/registry-layout.svg)

<!--
ASCII fallback for the diagram above (registry layout on disk):

  registry/
    company-glossary/                  [type: skill]
      SKILL.md
    finance/
      DOMAIN.md
      ap/
        DOMAIN.md
        pay-invoice/                   [type: skill]
          SKILL.md
          ARTIFACT.md
        reconcile-invoice/             [type: skill]
          SKILL.md
          ARTIFACT.md
          scripts/
            reconcile.py
      close-reporting/
        run-variance-analysis/         [type: skill]
          SKILL.md
          ARTIFACT.md
          scripts/
          references/
          assets/
    _shared/
      payment-helpers/                 [unlisted: imports + search only]
        DOMAIN.md
        routing-validator/             [type: skill]
          SKILL.md
        swift-bic-parser/              [type: skill]
          SKILL.md
    engineering/platform/code-change-pr/    [type: skill, invocation: user]
      SKILL.md
-->

A directory below the layer root is an artifact package when it directly contains a file named `ARTIFACT.md`, or when it directly contains a file named `SKILL.md` and no directory between it and the layer root is itself a package (§4.1). A `SKILL.md` below a package's root is a bundled resource of that package (§4.4) and starts no package. Package discovery does not descend into a directory below the layer root whose name begins with a dot, so no package is discovered inside one. Files under a dot-prefixed subdirectory of a package remain that package's bundled resources (§4.4). A layer whose skills sit under `.claude/skills/` or `.agents/skills/` therefore places its root at that directory or at the dot-prefixed directory itself: a `git` source sets `root` (§4.6), and a `local` source, `--layer-path`, or a `podium sync` path names the directory as its path. A manifest file directly at the layer root is an error, because the canonical ID is the non-empty directory path under the root. No segment of a canonical ID names `.git` or `.podium` under the §7.5.3 aliasing rule, because a consumer writes the ID as a path in a workspace (§6.7), and a filesystem resolves a segment such as `GIT~1`, or `.git` preceded by U+200C, to the `.git` directory. Discovery skips a dot-prefixed directory, but these names do not begin with a dot. A package whose canonical ID has such a segment fails the walk of its layer, as a root-level manifest does. The rule applies to every walk that derives a canonical ID: registry ingest, a filesystem-source `podium sync`, and the §6.4 workspace overlay.

A package whose canonical ID is not valid UTF-8 or holds a control character, a white space character, or a backslash, as the §4.7.6 subject name rule lists them, and a package that holds a file whose path is not valid UTF-8, have no subject name, so no author attestation can name them. The control-character rule below refuses an ID that holds a control character, and the ID rules above do not refuse the others. The directory `.podium/attestations/` at the layer root is reserved for author attestations (§4.6) and belongs to no package.

**Control characters in canonical IDs.** A canonical ID that holds a control character is refused. A control character here is a C0 control (U+0000 to U+001F), DEL (U+007F), a C1 control (U+0080 to U+009F), U+2028, or U+2029. A consumer writes the ID into the marker comments of shared files (§6.7), and a line break in an ID would end the comment line and add the rest of the ID to the file, such as a table to `.codex/config.toml`. Ingest rejects such an artifact with `ingest.invalid_artifact` (§6.10) and `details.constraint: "id_control_character"` after the §4.1 MCP server name rule and before lint. The rejection carries no other `details` member, and its reason holds no part of the ID and names no layer. The rejected artifact is not stored, so it collides with no other artifact under the §4.6 collision rule. A filesystem-source `podium sync` drops it before it applies the collision rule (§13.11.3), and `podium lint` reports it as an error. Ingest does not re-check a stored row, and the workspace local overlay applies no ingest rule (§6.4), so `podium sync`, `load_artifact`, and a §7.8 render refuse to materialize a record whose ID breaks the rule with `materialize.untranslatable` and `details.constraint: "id_control_character"` for every harness, `none` included, before they write (§6.9).

A segment of a canonical ID or of a bundled resource path is a *portable name* when each of the following holds:

- It ends in neither `.` nor a space.
- It holds none of the characters `<`, `>`, `:`, `"`, `|`, `?`, and `*`.
- It is not a Windows device name in any letter case, alone or followed by zero or more spaces and then `.` or `:` and any further text, as in `CON .txt`. The device names are `CON`, `PRN`, `AUX`, `NUL`, `CONIN$`, `CONOUT$`, `COM0` to `COM9`, `LPT0` to `LPT9`, and `COM` or `LPT` followed by `¹`, `²`, or `³`.
- It holds no code point that HFS+ ignores in a name: U+200C to U+200F, U+202A to U+202E, U+206A to U+206F, and U+FEFF.
- It is not in the 8.3 short-name form. A segment has that form when its part before the first `.` has at most 8 code points and ends in `~` followed by one or more ASCII digits, and the segment holds at most one `.` with at most 3 code points after it, as `GIT~1` and `CLOSE-~1.MD` do. A segment outside the form, such as `release~2`, whose part before the first `.` has 9 code points, abbreviates no other name.

Windows removes a trailing `.` or space from a name, opens a device for a device name, and resolves a short name to the long name it abbreviates, and HFS+ ignores the listed code points. A segment that is not a portable name can therefore name another file than the one it spells on the file system a consumer writes to (§6.7). The ID rules above do not refuse such a segment. Lint warns with `lint.non_portable_name` for each artifact whose canonical ID or one of whose bundled resource paths holds a segment that is not a portable name. Lint reports one warning per artifact. The warning names the first such segment, and lint checks the ID before the resource paths and the resource paths in ascending byte-wise order. The warning does not block ingest, and `lint_suppress` does not silence it. Registry ingest reports it among the non-blocking advisories of the cycle, which the `POST /v1/layers/reingest` response carries and `podium layer reingest` prints (§7.3.1). `podium lint` and `podium attest` (§7.3.5) report it as well.

The hierarchy can nest to arbitrary depth for organization. The discovery output returned by `load_domain` is a separate concern, governed by configurable rules (§4.5.5): a tenant-level `max_depth` (default 3) caps how deep the rendered subtree goes below the requested path, `fold_below_artifacts` collapses sparse subdomains into the parent's leaf set, and `fold_passthrough_chains` collapses single-child intermediate domains. All of these can be overridden per-subtree via `DOMAIN.md`. Authoring depth never changes the canonical artifact ID; that remains the directory path.

Each layer (§4.6) is rooted at a Git repo or local filesystem path; the directory hierarchy under that root is the domain hierarchy for the layer's contribution to the catalog. At request time, the registry composes the caller's effective view across every visible layer.

## 4.3 Artifact Manifest Schema

The manifest frontmatter is YAML; the prose body is markdown. The registry indexes frontmatter for `search_artifacts` and `load_domain`. The prose body is returned inline by `load_artifact`.

For non-skill types, frontmatter and prose both live in `ARTIFACT.md`. For skills, the Agent Skills fields and the prose body live in `SKILL.md`, and the Podium-only fields live under `SKILL.md` `metadata` or in an optional `ARTIFACT.md`, as §4.3.4 allocates them.

### Universal fields (any artifact type)

```yaml
---
type: skill | agent | rule | hook | mcp-server | <extension type>
name: run-variance-analysis
version: 1.0.0 # semver, author-chosen
description: One-line "when should I use this?"
when_to_use:
  - "After month-end close, to flag unusual variance vs. forecast"
tags: [finance, close, variance]
sensitivity: low | medium | high # informational; not enforced by the registry
license: MIT # SPDX identifier
search_visibility: indexed | direct-only # default: indexed
deprecated: false # set to true to mark this version deprecated
replaced_by: finance/close-reporting/run-variance-analysis-v2 # optional, suggested upgrade target
release_notes: "Initial release."
lint_suppress: [lint.thin_description] # lint codes this artifact silences (§4.3.4)
---
```

### Caller-interpreted fields (stored verbatim; consumed by the host)

```yaml
mcpServers:
  - name: finance-warehouse
    transport: stdio
    command: npx
    args: ["-y", "@company/finance-warehouse-mcp"]

requiresApproval:
  - tool: payment-submit
    reason: irreversible

runtime_requirements:
  python: ">=3.10"
  node: ">=20"
  system_packages: []

sandbox_profile: unrestricted | read-only-fs | network-isolated | seccomp-strict

# Author hints about the runtime resources this artifact ideally consumes.
# Both are advisory only — Podium never enforces them; the host (or a custom
# SDK consumer) decides whether and how to honor them. Applicable to types
# `agent` and `skill`; ingest lint warns if set on other types.
effort_hint: low | medium | high | max
model_class_hint: nano | small | medium | large | frontier

sbom: # author-supplied passthrough; Podium does not parse or validate it.
  format: cyclonedx-1.5  # informational
  ref: ./sbom.json       # consumers fetch sbom.json via the bundled-resource path
```

The `sbom:` field is informational. Podium stores whatever YAML the author writes and exposes it on `load_artifact` for consumers that want a hint, but the registry does not parse the SBOM file referenced (or any inline SBOM) and does not enforce its presence or format. Vulnerability scanning is the responsibility of the CI pipeline that authored the artifact and the CD pipeline that deploys agents using it; see §1.1 "What Podium is not."

### Type-specific fields

```yaml
# For type: skill — who starts the skill (§4.3.4). `any` lets the agent load it on
# its own and lets a human invoke it; `user` means a human invokes it. Ingest lint
# warns if set on other types.
invocation: any | user  # default: any

# For type: agent — declared input/output schemas
input: { $ref: ./schemas/input.json }
output: { $ref: ./schemas/output.json }

# For type: agent — well-known delegation targets (advisory; any artifact type, not enforced at ingest)
delegates_to:
  - finance/procurement/vendor-compliance-check@1.x

# For type: rule — controls when the harness loads this rule into the agent's context.
# The harness adapter (§6.7.1) translates these to the harness-native rule format.
rule_mode: always | glob | auto | explicit  # default: always
rule_globs: "src/**/*.ts,src/**/*.tsx"      # required when rule_mode: glob
rule_description: "Apply when working with database migrations"  # required when rule_mode: auto
```

**`rule_mode` values.**

| Value      | Loaded when                                                                      | Required field     |
| ---------- | -------------------------------------------------------------------------------- | ------------------ |
| `always`   | The agent session starts (or every turn).                                        | none               |
| `glob`     | A file matching `rule_globs` is touched in the session.                          | `rule_globs`       |
| `auto`     | The harness's autoload heuristic decides this rule's `rule_description` matches. | `rule_description` |
| `explicit` | The user references the rule by name (slash command, `@rule-name`, or similar). | none               |

The harness adapter (§6.7.1) translates the canonical mode to the harness's native rule format. Per-(mode, harness) compatibility is in the §6.7.1 capability matrix.

```yaml
# For type: hook — lifecycle observer wired into the agent loop.
# `hook_event` is one of the canonical event names defined in §4.3.5.
# The harness adapter translates the canonical name to the harness's native event vocabulary.
hook_event: stop
hook_action: |                    # shell snippet executed when the event fires; receives event payload on stdin
  echo "[hook] $hook_event triggered"

# For type: mcp-server — canonical server identifier (drives reverse index)
server_identifier: npx:@company/finance-warehouse-mcp

# Adapter targeting — opt out of cross-harness materialization for this artifact
target_harnesses: [claude-code, opencode]
```

### External resources

For artifacts that need bytes too large to bundle:

```yaml
external_resources:
  - path: ./model.onnx
    url: s3://company-models/variance/v1/model.onnx
    sha256: 9f2c...
    size: 145000000
    signature: "sigstore:..."
```

The registry stores the URL + hash + size + signature, not the bytes.

### 4.3.4 SKILL.md compliance for `type: skill`

Skill artifacts comply with the [agentskills.io specification](https://agentskills.io/specification). The compliance rules below apply on top of the universal and type-specific schema described above.

**Manifest files.** A skill artifact directory contains a `SKILL.md` and may contain an `ARTIFACT.md`. `SKILL.md` is the agentskills.io manifest read by every SKILL.md-aware tool (the `npx skills` CLI, the public Vercel skills.sh registry, third-party skill validators, and any harness that consumes SKILL.md directly). `ARTIFACT.md` is an optional overlay that the author writes by hand to carry Podium-only fields, and no Podium tool generates one for a skill. The registry, the MCP server, the SDKs, and `podium sync` read both files when both are present.

**Field allocation.** The split keeps `SKILL.md` strictly within the agentskills.io spec. `SKILL.md` carries a Podium field as a `metadata` value, which the standard defines as a string, so the spec's `skills-ref validate` check passes without warnings. The one exception is a top-level `when_to_use`, which Claude Code defines and Podium also reads (**Claude Code's `when_to_use`**, below). `version`, which the **Version** paragraph governs, and the fields that **Podium fields in `metadata`** lists can live in either file. Every other Podium field stays in `ARTIFACT.md`: a structured field keeps its YAML type there, and `sandbox_profile`, `effort_hint`, `model_class_hint`, and `source` are read from the served `ARTIFACT.md` document, which for a skill with no `ARTIFACT.md` is the synthesized document below.

| Field | SKILL.md | ARTIFACT.md (optional overlay) |
| --- | --- | --- |
| `name` | Top-level (per spec; matches parent directory name) | Omitted (Podium reads from SKILL.md) |
| `description` | Top-level (per spec; ≤ 1024 chars) | Omitted (Podium reads from SKILL.md) |
| `license` | Top-level (per spec) | Omitted (Podium reads from SKILL.md) |
| `compatibility` | Top-level (per spec; ≤ 500 chars; human-readable string) | Omitted. When `SKILL.md` does not author it, every harness adapter that writes a skill's `SKILL.md` (§6.7) and every marketplace emitter that writes one (§7.8) derives it from `runtime_requirements` and `sandbox_profile` at materialization time and adds it to the materialized `SKILL.md`. An authored value is kept unchanged. The `none` adapter writes `SKILL.md` without translation (§6.7) and derives nothing. |
| `metadata` | Top-level (per spec; string-to-string map for free-form extension). Podium reads `version` and the keys that **Podium fields in `metadata`** lists, and keeps a sequence or a mapping under any other key unchanged with a lint warning | Omitted |
| `allowed-tools` | Top-level (per spec; experimental). The standard defines a space-separated string, and published skills also separate the entries with commas; a YAML sequence of strings is also accepted. Podium stores the authored bytes and does not interpret the value | Omitted |
| `type` | Not present | Top-level (`type: skill`); implied when `ARTIFACT.md` is absent |
| `version` | As `metadata.version` (string) | Top-level; equal to `metadata.version` when `metadata.version` is a `major.minor.patch` value |
| `when_to_use` | Optional, as a `metadata` value in the encoding of **Podium fields in `metadata`**, or top-level in the same encoding, as Claude Code reads it (**Claude Code's `when_to_use`**) | Top-level; takes precedence over both `SKILL.md` values when stated |
| `tags`, `sensitivity`, `search_visibility`, `deprecated`, `replaced_by`, `release_notes`, `invocation` | Optional, as `metadata` values in the encodings of **Podium fields in `metadata`** | Top-level; takes precedence over the `metadata` value when stated |
| `mcpServers`, `requiresApproval`, `runtime_requirements`, `sandbox_profile`, `effort_hint`, `model_class_hint`, `sbom`, `target_harnesses`, `external_resources`, `lint_suppress` | Not present | Top-level |

**Version.** A skill's version is `SKILL.md` `metadata.version`, the `ARTIFACT.md` `version`, or both. When `ARTIFACT.md` declares `version`, that value is the version. Otherwise a `metadata.version` in `major.minor.patch` form is the version. A `metadata.version` in any other form is ignored, because `metadata` is free-form in the Agent Skills standard. When `ARTIFACT.md` declares `version` and `metadata.version` is a `major.minor.patch` value, the two are equal. A skill that declares no usable version carries an assigned version in the reserved form of §4.7.6 (§7.3.1, §13.11.3).

**Podium fields in `metadata`.** `SKILL.md` `metadata` can carry `when_to_use`, `tags`, `sensitivity`, `search_visibility`, `deprecated`, `replaced_by`, `release_notes`, and `invocation`, each under the key that names the field and as a string in the encoding the table below states. Apart from `version`, which the **Version** paragraph governs, `metadata` carries no other Podium field. A `metadata` key that names any other Podium field is a free-form value, and Podium ignores it.

| Key | Encoding | Value |
| --- | --- | --- |
| `when_to_use` | One situation per line. Each line is trimmed of white space, and empty lines are dropped. At least one line remains. | The lines, in order |
| `tags` | Comma-separated. Each element is trimmed of white space, and no element is empty. The value holds no line break. | The elements, in order |
| `sensitivity` | `low`, `medium`, or `high` | That label |
| `search_visibility` | `indexed` or `direct-only` | That value |
| `deprecated` | `true` or `false` | That boolean |
| `replaced_by` | One line | That value |
| `release_notes` | Any string | That value |
| `invocation` | `any` or `user` | That value |

A field takes its `ARTIFACT.md` value when `ARTIFACT.md` states the key, and otherwise takes the `metadata` value. `ARTIFACT.md` states a key when the key is a top-level key of its frontmatter as written. A key that reaches the frontmatter only through a YAML merge key or an alias key is not stated, so a `metadata` value that follows its encoding takes precedence over the merged value. `when_to_use` has one more source between the two, which the next paragraph describes. A `metadata` value that is the empty string or a YAML null is absent. A `metadata` value that does not follow its encoding is ignored, and the field takes no value from `metadata`. A sequence or a mapping under one of these keys does not follow its encoding, so it is ignored the same way. The Agent Skills standard defines `metadata` values as strings, and published skills also nest mappings and sequences under keys of their own, such as `requires` and `openclaw`. Podium reads no key other than `version` and the keys this list names, so a sequence or a mapping under any other key does not affect the artifact: the `SKILL.md` parses, Podium keeps its bytes unchanged in every materialized and published copy, and lint reports the key (`lint.skill_metadata_nonstring`, below). The one exception is an adapter that adds the user-only control (§6.7) to a frontmatter written as a flow mapping or opening with an explicit key, which re-encodes the frontmatter and keeps every value.

**Claude Code's `when_to_use`.** Claude Code reads a top-level `when_to_use` string in `SKILL.md` as additional context for when to invoke the skill, and appends it to the description in its skill listing. The Agent Skills standard does not define the key. Podium reads a top-level `when_to_use` as a `SKILL.md` value of the `when_to_use` field, in the encoding the `metadata` key of the same name follows: one situation per line, each line trimmed of white space, empty lines dropped, and at least one line remaining. `when_to_use` takes its `ARTIFACT.md` value when `ARTIFACT.md` states the key, otherwise the top-level value when it follows the encoding, and otherwise the `metadata` value. A top-level value that is the empty string or a YAML null is absent. A top-level value that does not follow the encoding, including a sequence or a mapping, is ignored, and the field takes the `metadata` value. Podium keeps an authored top-level key's bytes unchanged in every materialized and published copy of `SKILL.md`, so Claude Code reads the authored text. When the authored `SKILL.md` has no top-level `when_to_use` key, whatever its value, and the field resolves to a value from `ARTIFACT.md` or from `metadata`, the `claude-code` adapter (§6.7) and the Claude marketplace emitter (§7.8) write the resolved value as a top-level `when_to_use` string, its situations joined by line feeds, so Claude Code reads the situations the skill states. The `metadata` key stays in place. No other adapter or emitter writes the top-level key, because no other harness defines it.

The value a field resolves to is the skill's value for that field. Ingest, the §13.2.2 public-mode sensitivity floor, search and its filters, the §4.7 embedding projection, §13.4 stored-row admission, the §6.7 adapters, and the §7.8 marketplace emitters read the resolved value, and `search_artifacts` and `load_artifact` serve it in the members that carry the field (§4.7.4, §4.7.10, §7.2). For a skill row that a release which did not resolve these fields stored, §13.4 states which readers read the values that release stored. A workspace overlay (§6.4) reads the resolved value of each field it reads, with one exception. An overlay that reads frontmatter without a YAML parser takes a field that **Podium fields in `metadata`** lists from `metadata` only for a skill with no `ARTIFACT.md`, takes `metadata.version` when `ARTIFACT.md` is absent or declares no version, as the version rule above states. In both cases it takes a value only when the value is written on one line in a restricted form, in a frontmatter whose other lines meet the restrictions that make the line reading of that value equal its YAML decoding. It takes nothing from `metadata` for any other value. For a `SKILL.md` whose frontmatter decodes, including one that nests a sequence or a mapping under a `metadata` key, the overlay therefore reports the decoded `metadata` value or no value, and never a value the YAML decoding does not produce, such as a `version:` line nested inside another key's block or inside a multi-line scalar, or a value that a later tagged key of the same mapping replaces. A `SKILL.md` whose frontmatter does not decode is refused at ingest (§4.1), and such an overlay reports the value its line reading finds for it.

The precedence above for `sensitivity`, `deprecated`, and `replaced_by` is part of the §4.7.6 package digest, which frames the resolved values of those fields. A change to the precedence, or to the decoding of any of the three fields, is a change of that digest's format.

**Invocation.** `invocation` applies to `type: skill`. A skill whose `invocation` is `user` is meant for a human to invoke (§5.2), and the §6.7 adapters and the §7.8 marketplace emitters materialize it with the harness's user-only control, as the harness's native command file, or not at all. Every other skill has `invocation` `any`: the agent can load it on its own, and a human can invoke it. `any` is the default. It applies when the field is absent and when the resolved value is anything other than `user`, including the empty string, a YAML null, a value in another case such as `User`, and an unknown word. `invocation` resolves under the precedence above with no exception. When `ARTIFACT.md` states the key, its value decides, whatever `metadata` holds. Otherwise a `metadata` value of `any` or `user` decides. Every reader that resolves the field resolves it this way whether or not lint runs, including the §6.4 workspace overlay, a filesystem-source `podium sync` (§13.11.3), and a §13.4 admitted row. Ingest lint warns on an invalid value in either file (below) and does not change the resolved value.

**Synthesized `ARTIFACT.md`.** For a skill with no `ARTIFACT.md`, every response or record that serves an `ARTIFACT.md` document carries exactly these bytes, where `<version>` is the resolved version. Each line ends with a single line feed, and the document ends with the line feed after the comment.

```
---
type: skill
version: <version>
---
<!-- Synthesized by Podium: this skill has no ARTIFACT.md. -->
```

The document is not part of the authored package. The §4.7.6 content hash frames a zero-length value in its position, the registry does not store it, and no adapter or SDK writer materializes it (§6.7, §7.6). Those writers also omit an authored `ARTIFACT.md` whose bytes equal this document for the version it names. The document carries the version and no other resolved field. A field that **Podium fields in `metadata`** resolves for such a skill reaches consumers in the response members and record fields that carry it (§4.7.4, §4.7.10, §7.2).

**Body content.** `SKILL.md` carries the agent-facing skill prose body. `ARTIFACT.md` for skills has no prose body; a one-line HTML comment pointer (`<!-- Skill body lives in SKILL.md. -->`) is allowed and ignored by the linter.

**`name` constraints (per the agentskills.io spec).**

- 1–64 characters.
- Lowercase Unicode alphanumeric (`a-z`, `0-9`) and hyphens.
- No leading or trailing hyphen.
- No consecutive hyphens.
- Matches the parent directory name.

**Directory conventions.** Subfolders inside a skill package follow the agentskills.io conventions: `scripts/` for executable code, `references/` for documentation loaded on demand, `assets/` for templates and data files. Other subfolders are permitted; these three are recognized by the spec and by adapter targets.

**Body size guidance.** The agentskills.io spec recommends the SKILL.md body stay under 5K tokens and ≤ 500 lines, with longer reference content factored into `references/`. Podium's manifest size lint (§4.1) applies to the SKILL.md body for skills. By default lint warns above 5,000 estimated tokens (§4.1) and above 500 lines, and errors above 20,000 estimated tokens. Each threshold is configurable (§13.12).

**Lint suppression.** `lint_suppress` is an `ARTIFACT.md` field that lists lint codes. An artifact that lists a code raises no diagnostic of that code from the rules that honor the list: the `skills-ref validate` check below and the catalog advisories of §7.3.1. Every other rule ignores the list. A skill with no `ARTIFACT.md` lists no code.

**Skill-artifact ingest lint.** For every artifact with `type: skill`:

- `SKILL.md` is present. An artifact whose `ARTIFACT.md` declares `type: skill` and that has no `SKILL.md` is refused before lint under the §4.1 unparseable-manifest rule.
- `SKILL.md` has top-level `name` matching the parent directory and `description` non-empty (error).
- `SKILL.md` `name` follows the agentskills.io syntax constraints (error).
- `SKILL.md` does not contain Podium-only fields (`type`, `tags`, etc.) at the top level; if present, error. A top-level `version` is a warning rather than an error, because many published skills carry one: Podium ignores it and takes the version from `metadata.version` or `ARTIFACT.md`. A top-level `when_to_use` is a warning rather than an error, because Claude Code defines it: Podium reads it (**Claude Code's `when_to_use`**), and the diagnostic says that the Agent Skills standard does not define the key, so a skill upload outside Claude Code refuses it. The diagnostic recommends `metadata.version` for a version, the `metadata` key of the same name for a field that **Podium fields in `metadata`** lists, and the `ARTIFACT.md` overlay for every other field.
- When `ARTIFACT.md` is present, it does not contain `name`, `description`, or `license` fields (warning); if present, the values must match `SKILL.md` exactly (error on mismatch). A `version` in `ARTIFACT.md` equals `SKILL.md` `metadata.version` when both are set and `metadata.version` is a `major.minor.patch` value (error on mismatch).
- When `ARTIFACT.md` states a key that **Podium fields in `metadata`** lists and `SKILL.md` `metadata` carries a value for that key that follows its encoding, the two values are equal (error on mismatch). `tags` and `when_to_use` compare as ordered lists. A top-level `SKILL.md` `when_to_use` that follows its encoding equals the `ARTIFACT.md` value when `ARTIFACT.md` states the key, and equals a `metadata.when_to_use` that follows its encoding (error on each mismatch).
- A `SKILL.md` `metadata` value for a key that **Podium fields in `metadata`** lists and that does not follow its encoding, including a sequence or a mapping, is ignored (warning that names the key, the value, and the encoding). A top-level `SKILL.md` `when_to_use` that does not follow its encoding is ignored the same way (warning that names the key as top-level, the value, and the encoding).
- A `SKILL.md` `metadata` value that is a sequence or a mapping under a key that is neither `version` nor a key **Podium fields in `metadata`** lists is kept and not read (warning `lint.skill_metadata_nonstring` that names the key and says the Agent Skills standard defines `metadata` values as strings). A sequence or a mapping under `version` is ignored, and the skill declares no usable version.
- A non-empty `ARTIFACT.md` `invocation` value other than `any` or `user` resolves to `any` (warning that names the value and the allowed values).
- When `ARTIFACT.md` is present, its body is empty or a single HTML comment (warning otherwise).
- A skill that declares no usable version has its version assigned (info that names any ignored `metadata.version` value and the fix). The diagnostic is informational because a plain Agent Skill commonly declares no version, and an `info` diagnostic never fails `podium lint` (§7.3.1).
- An authored version in the reserved form of §4.7.6, in either file, is an error (`lint.invalid_version`).
- The `skills-ref validate` reference check from the agentskills.io project passes against `SKILL.md` (warning on failure, `lint.skill_ref_validate`; an `ARTIFACT.md` that lists that code under `lint_suppress` silences it for cases where the standard's validator is overly strict).

### 4.3.5 Canonical hook events

`hook_event` (for `type: hook`) is constrained to a canonical event name from the table below. The harness adapter (§6.7) translates the canonical name to the harness's native event at materialization time.

The taxonomy is grouped by concern. The generic tool events (`pre_tool_use`, `post_tool_use`) cover every tool call uniformly; the specific subtypes (`pre_shell_execution`, `pre_mcp_execution`, `pre_read_file`, `post_file_edit`) target a single category and let the adapter pick a more precise harness-native event when one exists. Authors choose the level of specificity that matches the action's intent.

| Canonical name | Group | Fires when |
| --- | --- | --- |
| `session_start` | session | An agent session begins or resumes. |
| `session_end` | session | An agent session terminates. |
| `user_prompt_submit` | prompt | After the user submits a prompt, before the model processes it. Can inject context or block. |
| `pre_tool_use` | tool (generic) | Before any tool call executes. Can block. |
| `post_tool_use` | tool (generic) | After any tool call succeeds. |
| `post_tool_use_failure` | tool (generic) | After a tool call fails (error, timeout, denied). |
| `pre_shell_execution` | tool (subtype) | Before a shell command tool call. |
| `post_shell_execution` | tool (subtype) | After a shell command tool call. |
| `pre_mcp_execution` | tool (subtype) | Before an MCP tool call. |
| `post_mcp_execution` | tool (subtype) | After an MCP tool call. |
| `pre_read_file` | tool (subtype) | Before the agent reads a file. |
| `post_file_edit` | tool (subtype) | After the agent edits a file. |
| `permission_request` | permission | The harness requests user permission for a sensitive action. |
| `permission_denied` | permission | A tool call is denied (by the user, by policy, or by an auto-deny classifier). |
| `subagent_start` | subagent | A subagent (delegated child) is spawned. |
| `subagent_stop` | subagent | A subagent finishes. |
| `stop` | turn | The agent finishes responding (end of turn). |
| `pre_compact` | compaction | Before context compaction. |
| `post_compact` | compaction | After context compaction completes. |
| `notification` | notification | The harness sends a system notification (waiting for input, idle prompt, and similar). |

**Generic vs. subtype.** The adapter must accept either: a generic event (`pre_tool_use`) OR a subtype (`pre_shell_execution`). When the harness emits only the generic event natively, the adapter installs the subtype hook with a tool-name matcher so only matching tool calls fire it. When the harness emits the subtype natively (Cursor's `beforeShellExecution`, for example), the adapter wires it directly.

**Coverage varies by harness.** No harness today implements every event in the table, and adapter coverage shifts as harnesses introduce or rename events. Authors choose an event from the canonical list. When an artifact declares `target_harnesses:` (§4.3 universal fields), ingest lint rejects a ✗ intersection for any named harness, so the author drops the field or removes that harness from the list. When `target_harnesses:` is absent, ingest stays permissive and the ✗ intersection is enforced at materialization: a `load_artifact` onto a harness that cannot translate the event fails with `materialize.untranslatable` (§6.9).

The canonical-to-native mapping lives in the adapter implementation. For the current event surface of each harness, refer to the harness's own documentation rather than to a Podium-side per-harness table; the harness's documentation is the source of truth.

The list of canonical events grows as new harnesses introduce events that warrant a generic name. New events are introduced in spec releases with a deprecation window; existing names remain stable.

**`hook_action` payload.** The harness fires the event and writes a JSON payload to the action's stdin. The payload schema is harness-defined and event-defined; common fields (session identifier, working directory, tool name and arguments for tool events, prompt text for `user_prompt_submit`) appear across most harnesses, but the exact field set varies. Authors who depend on payload fields should guard against missing keys (`jq -r '.field // empty'` and similar) so the action stays portable across harness versions.

## 4.4 Bundled Resources

Bundled resources ship with the artifact package and are discovered implicitly from the directory: every file under the artifact's root other than the root `ARTIFACT.md` (and, for skills, the root `SKILL.md`) is a bundled resource, including a file whose own name or whose parent directory's name begins with a dot, and including a file named `SKILL.md` in a subdirectory of the package. A `SKILL.md` in a subdirectory of a package does not start a package (§4.2). Every file below a nested directory that is itself a package under the §4.2 discovery rule, which is a directory that carries its own `ARTIFACT.md` and whose path from the layer root has no segment that begins with a dot, is excluded from the enclosing artifact's set. A directory below a dot-prefixed directory of the package is no package, because discovery does not descend into it, so its files stay bundled resources of the enclosing artifact even when it carries an `ARTIFACT.md`. A directory or a file named exactly `.git`, at any depth below the artifact's root, is version-control data rather than a bundled resource: it and every file below it are excluded from the set, discovery does not read them, and they enter no content hash. In a `local` layer or a filesystem source, a skill directory that is a Git clone or a submodule checkout therefore bundles its working files alone. In a `git` layer, a submodule is a gitlink entry rather than files, and a gitlink inside an artifact package fails the walk of the layer (§4.7.6). No ignore file, size threshold, or other name pattern removes a file from the set; the §4.1 size caps are lint diagnostics over the set. A bundled resource whose path has another segment that names `.git` under the §7.5.3 aliasing rule, such as `.GIT`, `GIT~1`, or `.git.`, is a lint error, `lint.resource_path_reserved`, that `lint_suppress` does not silence, so ingest refuses the artifact with `ingest.lint_failed` (§7.3.1). Lint reports one such error per artifact, naming the first offending path and segment. Every consumer writes a resource below the artifact's directory, and such a resource would land in a `.git` directory there. A Git working tree lists its own repository directory as exactly `.git`, so the exclusion and the error do not overlap. The set is what the §4.7.6 content hash covers. There is no `resources:` list in frontmatter; what's in the folder ships, and the manifest references files inline in prose.

The registry stores bundled resources content-addressed by SHA-256 in object storage; bytes are deduplicated across all artifact versions within an org's storage namespace. Presigned URLs deliver them at load time.

At materialization (§6.6), resources land at a host-supplied path. The Podium MCP server downloads each resource and writes it atomically (`.tmp` + rename) so partial downloads cannot corrupt a working set.

The ingest-time linter validates that prose references in the manifest body (`SKILL.md` for skills, `ARTIFACT.md` for other types) resolve to:

- Bundled files (existence check)
- URLs (HTTP HEAD returns 200/3xx)
- Other artifacts (registry-side resolution against current visible catalog)

A prose reference is the destination of a Markdown inline link or image, `[text](target)` or `![alt](target)`, as CommonMark parses the body. Link syntax inside a code span, a fenced code block, or an indented code block, including one nested in a list item or a block quote, and link syntax whose bracket is escaped are not links, and they are not checked. A target with a URL scheme other than `http` or `https`, such as `mailto:`, is not checked. Before the bundled-file and artifact lookups, the linter removes the target's fragment (from `#`) and query (from `?`) and decodes its percent-encoding, so `references/api.md#errors` resolves to the bundled file `references/api.md`. A target that is only a fragment refers to the same document and is not checked. A target that begins with `/` is root-relative: it names a path on a website, such as `/features/analytics`, and never a bundled file or an artifact, because bundled-file and artifact references are relative to the package. It is not checked. A target that names a directory of the package, with or without a trailing `/`, resolves when at least one bundled file lies below it, so `[templates](assets/templates/)` names the bundled templates.

The URL check probes each distinct URL once per lint run, whichever artifacts and references name it, and every reference to a URL takes that probe's outcome. A probe that does not answer within 5 seconds fails. The run holds at most `PODIUM_LINT_URL_CONCURRENCY` (§13.12) probes in flight at once, so a layer with many URL references does not hold its ingest for one probe deadline per reference. A run that probes more than 20 distinct URLs logs the number it will probe when it starts, its progress at most once every 10 seconds, and, when it ends, the number probed and the number that failed; the registry writes these lines to its log, and `podium lint` writes them to standard error. A run that ingests offline (`PODIUM_INGEST_OFFLINE`, or `podium lint --offline`) probes no URL.

Drift between manifest text and bundled files is an ingest error. A relative target that leaves the package, such as `../other-skill/SKILL.md`, is a warning rather than an error: it names no bundled file, and it resolves only while the artifacts sit side by side in one source tree, which a consumer that installs one of them does not reproduce. The diagnostic recommends naming the other artifact by its canonical ID.

**Trust model.** Bundled scripts inherit the artifact's sensitivity label. A high-sensitivity skill that bundles a Python script is effectively shipping code into the host; pre-merge CI run by the source repository (secret scanning, static analysis, dependency scanning, optional sandbox policy review) takes bundled scripts seriously. Podium does not run any of these checks itself — bundle contents are opaque to the registry per §1.1.

### 4.4.1 Execution Model Contract

The MCP server materializes scripts; the host's runtime executes them. Authors declare runtime expectations in `runtime_requirements:`:

```yaml
runtime_requirements:
  python: ">=3.10"
  node: ">=20"
  system_packages: ["jq", "curl"]
```

Adapters surface these requirements to the host where supported. Once a host advertises its runtime capabilities to the Podium MCP server, or opts into enforcement, the MCP server refuses a `load_artifact` whose requirements the advertised capabilities do not satisfy with `materialize.runtime_unavailable`. A host that advertises no capabilities and does not opt in receives the requirements without a refusal. An explicit host override bypasses the refusal and logs a warning. §6.2 lists the environment variables through which a host advertises its runtime capabilities, opts into enforcement, and sets the override. `podium sync` does not evaluate runtime requirements.

The `sandbox_profile:` field declares execution constraints:

| Profile            | Meaning                                                                |
| ------------------ | ---------------------------------------------------------------------- |
| `unrestricted`     | No sandbox constraints. Default for low-sensitivity.                   |
| `read-only-fs`     | Filesystem is read-only outside the materialization destination.       |
| `network-isolated` | No outbound network.                                                   |
| `seccomp-strict`   | Strict syscall allowlist (per a baseline profile shipped with Podium). |

Hosts with sandbox capability honor the profile; hosts without it MUST refuse to materialize an artifact whose `sandbox_profile != unrestricted` unless explicitly configured to ignore (with a loud warning logged).

### 4.4.2 Content Provenance

Prose in artifact manifests can declare its provenance to enable differential trust at the host:

```markdown
---
source: authored
---

<authored prose>

<!-- begin imported source="https://wiki.example.com/policy/payments" -->
<imported text>
<!-- end imported -->
```

Adapters propagate provenance markers to harnesses that support trust regions (e.g., Claude's `<untrusted-data>` convention). Hosts can apply differential trust, e.g., quote imported content as data rather than treating it as instruction. This is the primary defense against prompt injection from manifests that aggregate external content.

An adapter that writes a trust region writes its `source` attribute with `&`, `"`, `<`, and `>` escaped as the XML character references `&amp;`, `&quot;`, `&lt;`, and `&gt;`, so the value cannot close the attribute or the opening tag. Before it writes a region, it rewrites every closing tag of a region that the prose already holds, `</untrusted-data` in any letter case, by escaping its `<` as `&lt;`, so text inside a region cannot end the region and continue as trusted prose. The closing tags the adapter writes are the only ones the output holds.

## 4.5 Domain Organization

A domain is a directory in the registry. Its members at discovery time are: every artifact directly under that directory, every subdirectory that itself qualifies as a domain, and (optionally) anything brought in by an explicit import. Domain composition is configured by an optional `DOMAIN.md` at the directory root.

### 4.5.1 DOMAIN.md

```markdown
---
unlisted: false
description: "AP-related operations"

discovery:
  max_depth: 4
  fold_below_artifacts: 5
  featured:
    - finance/ap/pay-invoice
  deprioritize:
    - finance/ap/_archive/**
  keywords:
    - invoice
    - remittance
    - reconciliation
    - 1099
    - vendor master

include:
  - finance/ap/pay-invoice
  - finance/ap/payments/*
  - finance/refunds/**
  - _shared/payment-helpers/*
  - _shared/regex/{ssn,iban,routing-number}

exclude:
  - finance/ap/internal/**
---

# Accounts Payable

Operations and artifacts for the AP function: invoice processing, vendor
remittance, payment reconciliation, and 1099 reporting. Use this domain when
you need to act on or reason about money flowing out of the company to
vendors. For inbound payments and AR, see `finance/ar/`.

...
```

A domain folder without a `DOMAIN.md` is a regular navigable domain by default. The file is only needed to import from elsewhere, exclude paths, set the description, mark the folder as unlisted, or override discovery rendering for the subtree (§4.5.5). One consequence: a domain without a `DOMAIN.md` does not appear in `search_domains` results (it has no projection to embed); it remains reachable via `load_domain` enumeration only.

The frontmatter `description:` is a single-line summary used wherever this domain appears as a child or sibling in another `load_domain` response. The prose body below the frontmatter is long-form context, returned by `load_domain` only when this domain is the requested path. Resolution and rendering of both are described in §4.5.5 *Description rendering*.

Every `DOMAIN.md` of a layer is a layer file of the §4.7.6 layer digest under the tree rule that section states, whether or not its frontmatter parses. That includes a `DOMAIN.md` at the layer root, for which ingest stores no domain record (§4.5.5), and a `DOMAIN.md` inside an artifact package, which is also a bundled resource of that package. A `DOMAIN.md` under a directory whose name begins with a dot is not a layer file.

### 4.5.2 Imports and Globs

Glob syntax: `*` (one segment), `**` (recursive), `{a,b,c}` (alternatives). `exclude:` is applied after `include:`.

**Resolution at `load_domain` time.** "Effective view" is context-dependent:

- A remote `DOMAIN.md`'s globs resolve over the registry view (layers org + team + user).
- A local `DOMAIN.md`'s globs resolve over the merged view (layers org + team + user + local).

This asymmetry exists because the workspace local overlay is merged client-side (§6.4); the registry doesn't see it.

Imports are dynamic: an artifact added at `finance/ap/payments/new-thing/` is automatically picked up by any domain whose `DOMAIN.md` includes `finance/ap/payments/*`; no `DOMAIN.md` re-ingest needed.

**Imports do not change canonical paths.** An artifact has exactly one canonical home (its package directory, which holds an `ARTIFACT.md`, a `SKILL.md`, or both, per §4.2). Imports add additional appearances under other domains. `search_artifacts` returns the artifact once, with its canonical path and (optionally) the list of domains that import it.

**Authoring rights for imports.** Editing a domain's `include:`/`exclude:` requires write access to the layer that contains the destination `DOMAIN.md` (a Git merge or a `local`-source filesystem write). Importing does not require any rights in the source path; only that the artifact resolves under some layer the registry has ingested. Visibility at read time is enforced per layer.

**Cycle detection.** Two domains importing each other is allowed but lint-warned.

**Validation.** Imports that don't currently resolve in any view the registry knows about produce an ingest-time **warning**, not an error. This handles "expected to be defined in another layer later" without coordinated ingests.

### 4.5.3 Unlisted Folders

Setting `unlisted: true` in a folder's `DOMAIN.md` removes that folder and its entire subtree from `load_domain` enumeration. Artifacts inside still:

- Are reachable via `load_artifact(<id>)` if the host has visibility.
- Appear in `search_artifacts` results normally (subject to per-artifact `search_visibility:`).
- Can be imported into other domains via `include:`.

`unlisted: true` propagates to the whole subtree.

### 4.5.4 DOMAIN.md Across Layers

If multiple layers contribute a `DOMAIN.md` for the same path, the registry merges them:

- `description` and prose body: last-layer-wins.
- `include:`: additive across layers.
- `exclude:`: additive across layers; applied after the merged include set.
- `unlisted`: most-restrictive-wins.
- `discovery.max_depth`, `discovery.notable_count`, `discovery.target_response_tokens`: most-restrictive-wins (lowest value).
- `discovery.fold_below_artifacts`: most-restrictive-wins (highest value).
- `discovery.fold_passthrough_chains`: most-restrictive-wins (`true` over `false`).
- `discovery.featured`, `discovery.deprioritize`, `discovery.keywords`: append-unique.

When a workspace-local-overlay `DOMAIN.md` is involved, the consumers that expose `load_domain` apply the merge client-side after the registry returns its result for the registry-side layers: the MCP server and the language SDKs. `podium sync` materializes by the sync.yaml scope rather than by domain enumeration, so it does not apply this merge.

### 4.5.5 Discovery Rendering

The rendering of the map returned by `load_domain` is governed by configurable rules: depth, folding of sparse subdomains, ordering of notable entries, and a soft response-size budget. These rules affect rendering only; canonical artifact IDs (§4.2), authoring layout, and visibility filtering (§4.6) are unchanged.

**Knobs.**

| Field                     | Type                          | Effect                                                                                                                                           |
| ------------------------- | ----------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------ |
| `max_depth`               | int (≥1)                      | Cap on the depth of the rendered subtree below the requested path. Default 3.                                                                    |
| `fold_below_artifacts`    | int (≥0)                      | A subdomain whose visible artifact count (recursive; see *Visibility-aware counts*) is below this threshold collapses into its parent's leaf set. Default 0 (no folding). |
| `fold_passthrough_chains` | bool                          | Collapse single-child intermediate domains into the deepest non-passthrough ancestor. Default `true`.                                            |
| `notable_count`           | int (≥0)                      | Cap on the notable list per domain in `load_domain` output. Default 10.                                                                          |
| `target_response_tokens`  | int                           | Soft budget per `load_domain` response; the renderer tightens depth and notable count to fit. Default 4000.                                      |
| `featured`                | list of canonical artifact IDs | Surfaced first in the notable list.                                                                                                              |
| `deprioritize`            | list of glob patterns         | Children matching are ranked last and excluded from the notable list unless space permits.                                                       |
| `keywords`                | list of strings               | Author-curated terms agents should associate with this domain (synonyms, jargon, distinguishing terminology). Returned verbatim in `load_domain` output for this domain. Per-domain only; no tenant default. |

**Where they're configured.**

- **Tenant scope**: `discovery:` block in `registry.yaml` (§13.12). Applies registry-wide.
- **Per-domain scope**: `discovery:` block in `DOMAIN.md` frontmatter (§4.5.1). Overrides at this subtree only; cross-layer merge per §4.5.4. A tenant-level `discovery.allow_per_domain_overrides: false` disables per-domain overrides registry-wide; lint warns on `DOMAIN.md` `discovery:` blocks under that setting, ingest still succeeds.

**Description rendering.** Each domain has two slots for prose:

- Frontmatter `description:`: a one-line summary used wherever the domain appears as a child or sibling in another `load_domain` response.
- Prose body of `DOMAIN.md`: long-form context authored as markdown, returned only when the domain is the requested path.

Resolution for the requested domain's description: prose body if present, else frontmatter `description`, else a synthesized fallback (the directory basename, title-cased and de-slugged). For each child or sibling listed in the response, only the frontmatter `description` (or fallback) is included; the body is never returned for non-requested entries. With `depth` > 1, this rule applies once: only the originally requested domain gets its body; expanded subtrees get short descriptions only. This bounds response size while letting authors invest detail where it matters.

Concrete: `load_domain("finance", depth=2)` returns finance's body plus a two-level subtree of subdomains, each rendered with their short `description` only. To read another domain's body, the agent calls `load_domain` on it directly.

Each subdomain entry's `name` field is the directory basename; `path` is the full canonical path. Both are populated even when the subdomain has no `DOMAIN.md`.

Body length is recommended ≤ 2000 tokens. By default lint warns above 2,000 estimated tokens (§4.1), and the threshold is configurable (§13.12). Cross-layer merge of the body follows §4.5.4 (last-layer-wins).

**Notable selection.** Notable artifacts surfaced by `load_domain` are the union of:

- Author-curated entries in `featured:`, in author-supplied order.
- The domain's other artifacts, ordered by the learn-from-usage signal (§3.3).

Resolution rules:

- **Deduplication.** An artifact appearing in both sources is tagged `source: "featured"`; featured wins.
- **Cap.** The combined list is capped at `notable_count`. When `featured:` alone exceeds the cap, it is truncated in author-supplied order and no signal entries are added.
- **Candidate pool.** Only artifacts enumerated under this domain are eligible: canonical children plus those brought in by `DOMAIN.md include:` (after `exclude:`). Signals from artifacts outside this domain do not surface here.

When both sources are empty, the notable list is returned as `[]`. There is no synthesized fallback. Agents should treat absence as "no curated entry points," and either drill into subdomains or call `search_artifacts`.

**Visibility-aware counts.** Artifact counts used for folding and the response budget are computed per-caller from the effective view (§4.6). The count for a domain includes both canonical children and artifacts brought in via `DOMAIN.md include:` (after `exclude:`). Two callers with different visibility may see different `load_domain` results for the same path; this is consistent with how visibility filters every other read surface. Audit events (§8) record the resolved depth and fold decisions per call.

**Folding mechanics.** When a subdomain folds, its artifacts surface in the parent's leaf list with a `folded_from: <subpath>` annotation so the agent can navigate further if it wants. Folded subdomains still resolve through `load_domain(<full-path>)` directly; folding is an enumeration choice rather than a way to hide content. Pass-through chain folding leaves intermediate path segments in canonical IDs unchanged; only the rendered tree is compressed.

**Caller overrides.** Hosts can pass `depth` directly to `load_domain` (§5.1) to override the configured default. The value is bounded by the resolved `max_depth` ceiling for the requested subtree; values exceeding the ceiling are silently capped, with the cap surfaced in the rendering note. `depth` counts levels in the rendered (post-fold) tree rather than the underlying directory hierarchy. With pass-through folding enabled and a chain `a/b/c/d` where `b` and `c` are single-child intermediates, `load_domain("a", depth=1)` reaches `d` directly, even though `d` is three directory levels below `a`. Authors who want depth to track the directory hierarchy can disable folding (`fold_passthrough_chains: false`, `fold_below_artifacts: 0`).

**Rendering note.** When the renderer reduces the response in any way the caller did not explicitly request, the response includes a `note` field with a single short natural-language sentence describing what was reduced. The note covers two cases:

1. The renderer tightened depth or notable count to fit `target_response_tokens`.
2. The caller passed `depth` greater than the resolved `max_depth` ceiling, and the value was capped.

Folding decisions are not surfaced in the note; folded artifacts already carry the `folded_from` annotation in the response. When neither case applies, the field is omitted. Examples:

- "Notable list reduced from 10 to 4 to fit the response budget."
- "Subtree depth reduced from 3 to 1 to fit the response budget."
- "Notable list reduced from 10 to 5; subtree depth reduced from 3 to 2 to fit the response budget."
- "Requested depth 5 capped at the configured ceiling of 3."

Agents that need a fuller map can pass an explicit `depth` (within the ceiling); agents that need more notable entries should call `search_artifacts(scope=<path>)` or drill into a specific subdomain. There is no pagination cursor.

**Root domain.** `load_domain()` (no path) describes the registry root. The root has no `DOMAIN.md`: `description` is omitted, `keywords` is `[]`, and `notable` is signal-only (no `featured` source is possible at root). `subdomains` lists top-level directories with their short `description` and `name` (basename).

**Unknown paths.** A path that doesn't resolve to any visible domain returns a structured `domain.not_found` error (§6.10). Paths that exist only under `unlisted: true` (§4.5.3) are indistinguishable from typos. Both return `domain.not_found`, so unlisted folders are not detectable through enumeration probing.

**Layout analysis.** `podium domain analyze [<path>]` renders a quality report: sparsity per node, pass-through chains, candidates for split (high artifact count + tag-cluster entropy) or fold (low artifact count). Operator-facing; agents do not call it.

## 4.6 Layers and Visibility

### Terminology

- **Layer**: a unit of composition. Each layer has a single **source** (a Git repo or a local filesystem path) and a **visibility** declaration.
- **Effective view**: the composition of every layer the caller's identity is entitled to see, in precedence order.

### The layer list

Layers are an explicit, ordered list configured per tenant. There is no fixed `org / team / user` hierarchy: the ordering is whatever the registry config says, and a deployment can have any number of layers.

Layers fall into three classes:

1. **Admin-defined layers**: declared in the registry config by tenant admins.
2. **User-defined layers**: registered at runtime by individual users via the CLI/API (§7.3.1). Each user-defined layer is visible only to the user who registered it.
3. **Workspace local overlay**: the per-workspace `.podium/overlay/` directory read by the MCP server's `LocalOverlayProvider` (§6.4). Always highest precedence in the user's effective view.

Composition order (lowest to highest precedence):

1. Admin-defined layers, in the order they appear in the registry config.
2. User-defined layers belonging to the caller, in the user-controlled order returned by `podium layer list`.
3. The workspace local overlay (when configured).

A canonical-ID collision between registry-side layers (the admin-defined and user-defined layers above) follows the collision rule below. The workspace local overlay follows §6.4. Resolution of layers 1 and 2 happens at the registry on every `load_domain`, `search_domains`, `search_artifacts`, and `load_artifact` call; layer 3 is merged in by the consumer that reads it (§6.4).

**Fallback list.** A read resolves layers 1 and 2 from the tenant's stored layer rows. The registry keeps one fallback list per tenant, and a read that reads the rows of its tenant replaces that tenant's list with what it read. Replacements are ordered by the moment the registry records the store's answer, so the list holds the rows of the read whose answer it recorded last, which is the *last successful read* below; a read that began earlier and was answered later replaces the list of a read that began later. A read that succeeds and returns no rows is authoritative: the tenant then has no layer, the read shows no layer, and the tenant's list becomes empty. A read that cannot read the rows uses the list of its tenant. Before its first successful read, the tenant that owns the layers a start bootstraps from `--layer-path` or declares in the registry config uses the list that the start builds from that tenant's rows after its startup ingests, and every other tenant uses an empty list. The fallback therefore shows a layer of one tenant to no caller of another tenant, keeps no layer that a successful read no longer lists, and shows a layer to no caller that the rows of the last successful read do not admit. A change that another replica writes after that read is absent from the list until the next successful read for that tenant. A registry whose store keeps no layer rows, which is the filesystem source (§13.11), resolves every read from the layers it read at startup.

### Source types

Source types are pluggable via the `LayerSourceProvider` SPI (§9.1). The built-in options:

- **`git`**: a remote Git repository at a tracked ref, optionally rooted at a subpath. The registry ingests on webhook when one is configured, and supports manual reingest and polling via `podium layer watch <id>` for refs without a webhook (§7.3.1). Provider-level details (signature verification, fetch semantics) flow through the `GitProvider` SPI (§9.1), with built-in support for GitHub, GitLab, Bitbucket.
- **`local`**: a filesystem path readable by the registry process. Re-scanned on demand via `podium layer reingest <id>` or polled by `podium layer watch <id>` (§7.3.1). Intended for standalone and small-team installations where the registry runs alongside the author. Which caller may declare a layer that names such a path is governed by the §7.3.1 local-source authorization rule.

The directory `.podium/attestations/` at the layer root, which for a `git` layer that sets `root` is below that subpath, is reserved for author attestations. It belongs to no package, because package discovery does not descend into a directory whose name begins with a dot (§4.2), and no content hash, package digest, or layer digest covers its files (§4.7.6).

Custom source types register through `LayerSourceProvider`. Common targets include S3 (versioned bucket), OCI registries (content-addressed), and HTTP-served archives. Each implementation is responsible for fetch semantics, snapshotting at a stable reference, and declaring its trigger model: webhook, polling, or push notification (§7.3.1 *Ingestion triggers*).

The checks the registry applies to a snapshot's content run in the registry core and are one procedure for every source type, and a provider takes no part in them. The remote source is the party those checks examine, so a check supplied per source would let the examined party take part in it. A provider delivers bytes, and the source contract states what the registry needs from it:

- **Snapshot tree.** The registry reads, digests, and stores the file tree that the provider's snapshot exposes, as it does for the built-in sources. A provider needs no digest logic.
- **Consistency.** The files of one snapshot come from one state of the source. A provider that reads parts of the tree at different moments can pair the content of one state with files of another.
- **Lineage, optional.** A provider declares whether it answers lineage queries (§9.1 *Lineage query*), and the declaration is a constant of the provider, as its trigger model is. The `git` provider answers them, and the `local` provider does not. A provider gains from answering them only when the commits a query names identify states of its own source, as the commits of a Git history do. A source that a CI job publishes from a Git repository, such as a bucket or an archive, has no such history of its own, and its layers do without the query.

The `git` provider clones a bounded depth of history and deepens it while an answer it needs is undecided (§7.3.1 *Git fetch*).

### Visibility

Each layer declares zero or more of the following:

| Field                         | Effect                                     |
| ----------------------------- | ------------------------------------------ |
| `public: true`                | Anyone, including unauthenticated callers. |
| `organization: true`          | Any authenticated user in the tenant org.  |
| `groups: [<oidc-group>, ...]` | Members of the listed OIDC groups.         |
| `users: [<user-id>, ...]`     | Listed user identifiers, matched against the caller's OIDC subject or email. |

Multiple fields combine as a union; a caller sees the layer if any condition matches. An admin-defined layer's fields are granted at registration and are each withdrawn afterwards, on the terms §7.3.1's patch semantics set, so a stored record may set no field at all. A declaration that omits every field takes the deployment's default layer visibility (`PODIUM_DEFAULT_LAYER_VISIBILITY`, §13.12), which the registry stamps at registration and at a start that seeds a declared layer, and which a layer that `--layer-path` bootstraps takes under §4.7.11 *Visibility of a path-bootstrapped layer*; where that default resolves to no field, the stored record is a record setting no field. A record that sets no field matches no condition above, whatever wrote it, so this section's evaluator reports the layer visible to no caller the registry resolves to a subject, and the layer contributes to no composed view. Two reads sit outside this evaluator and still reach such a layer: §7.3.1's layer read visibility rule reports it on the layer list to a caller holding the §4.7.2 admin role, and, on a registry started with no identity provider configured or one started in public mode, to every caller, on the terms §7.3.1 states; and that role's diagnostic override reads its contents on a `load_artifact` or a `search_artifacts` taken with the override, which the override's own audit event records. No caller outside those terms reaches either. The bypass paragraphs below are the conditions under which the evaluator reports a layer visible without reading its fields, and each applies to a record setting no field exactly as it applies to every other layer. User-defined layers (§7.3.1) have implicit visibility `users: [<registrant>]`; the field is set automatically and cannot be widened. The layer's owner is fixed on the same terms. Neither is patchable afterwards by any caller, including a tenant admin; §7.3.1 states the refusal the update operation returns and the re-registration that places the layer in the admin-defined class.

Each entry of `groups` and `users` is a non-empty string that contains no control character, which is a code point of Unicode general category Cc, such as the line feed. An entry is matched exactly as written, so white space around it is part of the entry. A layer registration or update that carries any other entry is refused on the terms §7.3.1 states. A layer declared in the registry config, and a `.layer-config` file (§13.11.1) that a registry reads through `--layer-path`, that carries such an entry refuses startup with `config.invalid`, with a message that names the layer and the entry's position. An ingest cycle that reads such a `.layer-config` after the start reads it as a visibility that admits no caller (§4.7.11). A stored record that an earlier release wrote with such an entry keeps it.

**Evaluator.** `public: true` admits every caller, an unauthenticated one included. `organization`, `groups`, and `users` admit a caller with a verified identity alone, and a `groups` or `users` member admits such a caller only through an entry that is not empty, which equals the caller's non-empty subject or non-empty email, or names a group the caller belongs to. An empty entry therefore admits no caller, and a request that carries no credential sees the layers that set `public: true` (§6.3.3).

**Order and meet.** One visibility is *within* another when its fields admit no caller that the other does not admit. A is within B when B sets `public`. Otherwise A is not within B when A sets `public`. Otherwise A is within B when B sets `organization`. Otherwise A is not within B when A sets `organization`. Otherwise A is within B when each group of A is a group of B and each user of A is a user of B. Group and user entries are compared byte for byte. The *meet* of A and B admits only the callers that both admit. It is B when A sets `public`, and A when B sets `public`. Otherwise it is B when A sets `organization`, and A when B sets `organization`. Otherwise it holds the groups that both list and the users that both list, and it sets neither `public` nor `organization`. The meet is within each of the two, so the meet of two visibilities of which neither is within the other, such as two that each name one other group, can admit no caller. The order and the meet hold under the evaluator rule above, which admits through `groups` and `users` only callers that `organization` admits, and §4.7.11 applies them to a layer that `--layer-path` bootstraps.

Read-side enforcement happens at the registry on every call. The §7.6 change-event stream applies this evaluator to each event it delivers, on the terms §7.6 states. Git provider permissions are not consulted at request time; visibility is governed entirely by the registry config (or, for user-defined layers, by the registration record).

**Public-mode bypass.** When the registry is started with `--public-mode` (§13.10), the visibility evaluator short-circuits to `true` for every layer and every caller. `visibility:` declarations stay in config (so artifacts remain portable to non-public deployments) but are not enforced at request time. Public mode is mutually exclusive with an identity provider; see §13.10 for the safety constraints.

**No-identity bypass.** A registry started with no request-time identity verifier resolves every caller as anonymous-public, so the visibility evaluator short-circuits to `true` for every layer and every caller on the same terms as public mode. That covers a deployment configuring no identity provider, which includes a §13.10 standalone registry started without one and the §13.1.1 evaluation deployment, and it covers a deployment that sets `PODIUM_IDENTITY_PROVIDER` to `external`, which declares that authentication in front of the registry decides who reaches it (§13.10). The condition is the absent verifier rather than the topology: a standalone or a standard registry configuring `oidc-jwt` or `trusted-headers` (§6.3.3) wires a request-time verifier and enforces the evaluator normally, so this paragraph does not apply to it. A deployment naming a provider the registry recognizes but does not verify server-side, or naming a value that is neither a provider the registry recognizes, `external`, nor `none`, is refused at startup with `config.identity_provider_unverified` (§6.3, §6.3.2, §6.3.3, §13.12) rather than run with the evaluator bypassed. A registry whose metadata store records that an earlier start installed a request-time verifier is refused at startup with `config.identity_provider_removed` when it starts without one, unless the operator acknowledges the removal, so a dropped identity-provider setting does not make restricted layers visible to every caller unnoticed (§13.10). `visibility:` declarations stay in config and are not enforced at request time, so a layer that declares restricted visibility on such a registry is visible to every caller until an identity provider is configured. The registry reports this where it matters to the operator: a layer `register`, `update`, or `restore` response for such a layer carries a warning (§7.3.1), and the registry logs the stored layers that declare restricted visibility at startup (§13.10).

**Filesystem-registry bypass.** With a filesystem-source registry (§13.11) there is no identity, so the visibility evaluator short-circuits to `true` for every layer. `visibility:` declarations stay in the layer config (artifacts remain portable to server-source deployments) but are not enforced.

Authoring rights are out of Podium's scope. Whoever can merge to the tracked Git ref publishes; whoever can write to the `local` filesystem path publishes there. Teams configure branch protection, required reviewers, and signing requirements in their Git provider as they see fit. Podium reads no in-repo permission files.

### Config schema

```yaml
# Registry config (per tenant)
layers:
  - id: org-defaults
    source:
      git:
        repo: git@github.com:acme/podium-org-defaults.git
        ref: main
        root: artifacts/
    visibility:
      organization: true

  - id: team-finance
    source:
      git:
        repo: https://github.com/acme/podium-finance
        ref: podium/signed
    visibility:
      groups: [acme-finance, acme-finance-leads]
    trust_mode: require
    trust_requirements:
      - signers:
          - issuer: https://token.actions.githubusercontent.com
            identity: https://github.com/acme/podium-finance/.github/workflows/podium-attest.yml@refs/heads/main

  - id: platform-shared
    source:
      git:
        repo: git@github.com:acme/podium-platform.git
        ref: main
    visibility:
      groups: [acme-engineering]
      users: [security-lead@acme.com]

  - id: public-marketing
    source:
      git:
        repo: git@github.com:acme/podium-public.git
        ref: main
    visibility:
      public: true

  - id: dev-finance
    source:
      local:
        path: /var/podium/dev/podium-finance
    visibility:
      users: [alice@acme.com]
```

A declared layer carries its trust policy in the keys `trust_mode`, `trust_requirements`, `trust_require_types`, and `trust_layer_root`, in the form of the §7.3.1 layer object members of those names (§4.7.11).

### Collisions

If two registry-side layers contribute artifacts with the same canonical ID, the collision is rejected. The rejected artifact is dropped with `ingest.collision` (§7.3.1), and the other artifact stays in the effective view. At ingest, the dropped artifact is the one the cycle is ingesting (§7.3.1). A filesystem-source `podium sync` drops the higher-precedence artifact (§13.11.3). The rejection reason names the artifact and directs the author to rename it or to remove the other copy first. It does not name the layer that already contributes the ID, because that layer may be one the caller cannot read (§4.7.2).

To replace an artifact, the lower-precedence layer removes it first, or the higher-precedence one is renamed. Neither ingest nor a filesystem-source `podium sync` admits a silent shadow between registry-side layers, and "Manifests do not inherit" below states the outcome for rows an earlier release admitted. The workspace local overlay is an exception, and §6.4 states its collision rule.

### Manifests do not inherit

No artifact inherits frontmatter, prose, or resources from another artifact. An `ARTIFACT.md` whose frontmatter carries the top-level key `extends`, directly or through a YAML merge key and whatever its value, is refused. Ingest rejects it with `ingest.invalid_artifact` (§6.10) before lint and before every other per-artifact ingest rule (§7.3.1), so the rejection reports it whatever other rule it also fails. The rejection carries `details.constraint: "extends_removed"` and no other `details` member, and its reason names no layer. The rejected artifact is not stored, so it collides with no other artifact under the rule above. A filesystem-source `podium sync` drops it before it applies the collision rule (§13.11.3), and `podium lint` reports it as an error. An `extends` key in a skill's `SKILL.md` is not a Podium field (§4.3.4), and this rule does not refuse it. The workspace local overlay applies no ingest rule (§6.4).

A stored row whose `ARTIFACT.md` carries that key is served by no read path. The ingest collision check, the registry-assigned-version rules (§7.3.1), and every read path treat it as a soft-deleted row (§8.4). Unlike a soft-deleted row, it is not served again when its layer is restored, the §4.7.8 quota read counts it toward the tenant's storage usage, and ingest counts it as a stored earlier version of its ID when it decides whether a new version flipped `deprecated: true` (§7.3.2). Such a row is not a collision under the rule above. Its `(artifact_id, version)` stays immutable, and §7.3.1 states its place in the registry-assigned version. Its `delegates_to:` and `mcpServers:` edges stay recorded by artifact ID. §4.7.3 states when the reverse index admits them, and the §4.7.3 search ranking signal, which counts dependents across the tenant, counts them. This rule rewrites and deletes no stored row.

An earlier release admitted a same-ID artifact from another registry-side layer while a stored row of that ID declared `extends:` on it. Once this rule retires those rows, the rows of such an ID that it does not retire can come from two or more registry-side layers. Those rows are served. Version resolution treats them as versions of one artifact (§4.7.6), so `latest` is the most recently ingested of them, whichever layer contributed it. Each later ingest of that ID from any of those layers is rejected with `ingest.collision` under the rule above, including a re-ingest of that layer's unchanged artifact. Unregistering all but one of those layers soft-deletes their rows (§7.3.1, §8.4), after which the remaining layer is the only contributor of the ID.

## 4.7 Registry as a Service

The registry is a deployable service. The on-disk layout described above (§4.2–§4.5) is the **authoring** model; layers (§4.6), access control (§4.7.2), and the runtime model below are how the service serves requests. The runtime model has three persistent stores and a front-door API:

- **Metadata store (Postgres in standard, SQLite in standalone).** Manifest metadata, descriptors, layer config, admin grants, user-defined-layer registrations, dependency edges, and deprecation status. Pluggable via `RegistryStore` (§9.1).
- **Vector store.** `pgvector` collocated in Postgres (standard default) or `sqlite-vec` collocated in SQLite (standalone default). Pluggable via `RegistrySearchProvider` (§9.1) to a managed service (Pinecone, Weaviate Cloud, Qdrant Cloud); when a managed backend is configured, embeddings move out of the metadata store and the registry assumes responsibility for dual-write consistency.
- **Object storage.** Bundled resource bytes per artifact version, fronted by presigned URL generation. Versioned: each artifact version is immutable.
- **HTTP/JSON API.** Stateless front door. Accepts OAuth-attested identity, composes the caller's effective view from the layer list, applies per-layer visibility, queries the metadata and vector stores, signs URLs, returns responses.

### Version immutability invariant

A `(artifact_id, version)` pair, once ingested, is bit-for-bit immutable forever in the registry's content store. Subsequent commits in a layer's source that change the same `version:` with different content are rejected at ingest. Readers in flight when a re-ingest occurs continue to see their pinned version.

Force-push or history rewrite at the source does not break the invariant: previously-ingested commits' bytes are preserved in the content-addressed store, and the registry emits a `layer.history_rewritten` event for the operator. Strict mode is configurable per layer (§7.3.1).

### Embedding generation

Hybrid retrieval (BM25 + vectors via RRF) needs an embedding for every artifact and for each domain that has a `DOMAIN.md`, plus an embedding for each `search_artifacts` and `search_domains` query. The registry computes all four.

**Artifact embeddings.** A canonical text projection per artifact, built from frontmatter only:

- `name`
- `description`
- `when_to_use` (joined with newlines)
- `tags` (joined)

The projection is built from the frontmatter the registry serves for the artifact, so an artifact is indexed under the same `description` and `tags` that `load_artifact` and `search_artifacts` serve for it. The requirement is over `description` and `tags`; a registry whose metadata store persists no resolved `name` or `when_to_use` is under no obligation for those two fields. A skill row that a release which did not resolve the §4.3.4 `metadata` fields stored keeps the vector that release wrote, which can omit tags that §4.3.4 resolves from `SKILL.md` `metadata`, until a new version of the skill is ingested (§13.4).

The prose body is **not** embedded (the `SKILL.md` body for skills, the `ARTIFACT.md` body for other types). The body is noisy for retrieval and risks busting embedding-model context limits at the long-tail end. Authors who want richer search recall put discoverability content in `description` and `when_to_use`. The same projection is applied to `search_artifacts` queries when the caller passes a text `query` (the `query` is treated as a free-text search target rather than concatenated with the projection).

**Domain embeddings.** A canonical text projection per domain, built when a `DOMAIN.md` is present:

- `description` (frontmatter)
- `keywords` (joined)
- Prose body of `DOMAIN.md`, truncated to the first 500 tokens

Domains without a `DOMAIN.md` are not embedded and do not appear in `search_domains` results; they remain reachable via `load_domain` enumeration. The same `EmbeddingProvider` and storage backend serve both artifact and domain indexes; on `DOMAIN.md` ingest the domain projection is re-embedded with the same dual-write outbox semantics described below. `search_domains` queries are embedded the same way `search_artifacts` queries are: the free-text `query` is sent to the embedding pipeline and matched against the domain index. Visibility filtering applies identically: a domain whose `DOMAIN.md` was ingested only under a layer the caller cannot see (§4.6) does not surface in `search_domains` results, even though its projection embedding exists in the vector store.

**Where embeddings come from.** Determined by the configured `RegistrySearchProvider`:

1. **Self-embedding backend**: Pinecone Integrated Inference, Weaviate Cloud with a vectorizer, Qdrant Cloud Inference, and similar. The registry passes the text projection to the backend; the backend computes and stores the embedding inline. No external `EmbeddingProvider` required.
2. **Storage-only backend**: pgvector, sqlite-vec, plain Qdrant, plain Weaviate without a vectorizer. The registry calls a configured `EmbeddingProvider` to compute the vector, then writes the vector to the backend.

In either case, an `EmbeddingProvider` can be **explicitly configured** to override the backend's hosted model. This is useful when an existing corpus is already embedded with a specific model and you want continuity, or when you want a model the backend doesn't host.

**Built-in `EmbeddingProvider` implementations** (selected via `PODIUM_EMBEDDING_PROVIDER`):

| Value                         | Model defaults                       | Notes                                                                                                           |
| ----------------------------- | ------------------------------------ | --------------------------------------------------------------------------------------------------------------- |
| `openai` _(standard default)_ | `text-embedding-3-small` (1536 dim)  | Requires `OPENAI_API_KEY`.                                                                                      |
| `voyage`                      | `voyage-3`                           | Requires `VOYAGE_API_KEY`.                                                                                      |
| `cohere`                      | `embed-v4`                           | Requires `COHERE_API_KEY`.                                                                                      |
| `ollama` _(offline default)_  | `nomic-embed-text` (768 dim)         | Points at any Ollama endpoint (default `http://localhost:11434`). Recommended for standalone / offline / air-gapped deployments. |

Custom embedding providers register through the SPI as Go-module plugins.

**Model versioning and re-embedding.** The collocated vector stores (pgvector and sqlite-vec) record `(model_id, dimensions)` per row. When the configured embedding model changes (operator switches `EmbeddingProvider`, switches the self-embedding backend's hosted model, or upgrades to a new version of the same model), the registry triggers a background re-embed via `podium admin reembed`, which with no flags runs a full pass over the tenant and with `--since <timestamp>` or `--only-missing` runs a scoped pass. During a re-embed the registry emits `embedding.reembed_in_progress` events for progress monitoring. A collocated store may transiently contain vectors from two models during the pass, and at query time the registry restricts its results to vectors that match the currently-configured model. Once a full pass completes, the previous model's rows are purged from a collocated store. A pass scoped with `--since` or `--only-missing` purges nothing. The managed backends (Pinecone, Weaviate Cloud, and Qdrant Cloud) record no model per row, and the registry neither filters their results by model nor purges their rows. Every tenant shares the configured managed index or collection, so a model change on a managed backend requires pointing the registry at a fresh index or collection and then running a full re-embed in every tenant. The re-embed runs over the caller's tenant and is authorized by the per-tenant `admin` role (§4.7.2). `POST /v1/admin/reembed` rejects a caller without that role with `auth.forbidden` (§6.10), and it is a write endpoint under §13.2.1, so a read-only registry rejects it with `registry.read_only`. A registry with no vector search configured, meaning no vector backend, or a vector backend with neither an embedding provider nor self-embedding (§13.12), answers the endpoint with `registry.reembed_unavailable` (§6.10) and HTTP `404` after the role and read-only checks, and re-embeds nothing. A registry started with no identity provider configured authenticates no caller, so no caller can hold the admin role and the re-embed endpoint admits the request there; the local operator owns the process and triggers the pass after a model change. A registry started in public mode (§13.10) authenticates no caller either, and it can be reachable beyond the local machine, so there the endpoint admits a request only when `PODIUM_OPERATOR_TOKEN` (§13.12) is set and the request carries the same value in the `X-Podium-Operator-Token` header, compared in constant time. It rejects every other request with `auth.forbidden` (§6.10), including every request when the variable is unset. Configuring an identity provider makes the gate live, whether or not the registry verifies callers itself. This exception is specific to re-embed and does not extend to the other admin-gated endpoints, whose posture is defined in §4.7.2 and §7.3.2.

### Dual-write semantics for external vector backends

When `RegistrySearchProvider` is configured to a backend outside the metadata store (any managed service or a separate pgvector instance), the registry coordinates writes through a **transactional outbox**:

1. At ingest, the manifest commit and a `vector_pending` row land in the same `RegistryStore` transaction. The outbox row carries either the pre-computed vector (storage-only backends) or the canonical text projection (self-embedding backends).
2. A background worker drains the outbox by writing to the vector backend with exponential-backoff retry, marking each row complete on success.
3. Ingest itself never blocks on the external service. If the vector backend is down, ingest succeeds, the outbox grows, and the metadata store stays the source of truth.

While an outbox row is unresolved, the affected artifact remains discoverable via BM25 and direct `load_artifact` calls; only its semantic-search recall is degraded until the vector lands. An outbox row records the error of its last failed attempt. The recorded text carries no credential: the registry removes URL userinfo, query strings, connection-string password values, and every configured secret value from it before it stores or logs it. Operators monitor outbox depth via a Prometheus gauge; a `vector.outbox_lagging` event fires when depth or oldest-row age exceeds an operator-configured threshold.

Self-embedding backends collapse the embedding step into the same call (text-in instead of vector-in), so they avoid a separate inference round-trip from the registry but the outbox semantics are otherwise identical.

The collocated defaults (pgvector, sqlite-vec) sidestep the outbox entirely; embeddings and metadata commit in a single database transaction.

### 4.7.1 Tenancy

The tenant boundary is the **org**. Each org has its own layer list (§4.6), its own admins, its own audit stream, and its own quotas. Org IDs are UUIDs; org names are human-readable aliases.

User identity comes from the configured identity provider (§6.3). Group membership comes from OIDC group claims and from SCIM 2.0 push (where the IdP supports it). Layer visibility (§4.6) references those groups and user identifiers directly. There is no Podium-side concept of "team" beyond what OIDC groups provide.

**Provisioning.** A tenant is provisioned before any request resolves to it. On a multi-tenant registry (§6.3.1, started with `PODIUM_MULTI_TENANT`), a request whose organization names no provisioned tenant is rejected with `auth.tenant_unknown` (§6.10) under `oidc-jwt`, or sees public visibility only under `trusted-headers` (§6.3.3). Per-request tenant resolution exists only on a multi-tenant registry; a single-tenant registry (§6.3.1) binds every request to its sole tenant and does not consult the organization value. A single-tenant registry has no additional tenant to resolve: it provisions no tenant from configuration beyond the `default` org, and it rejects every `/v1/admin/tenants` provisioning request with `registry.tenant_management_unavailable` (§7.3.3, §6.10). An operator (§4.7.1 Operator role) provisions a tenant at runtime through the `/v1/admin/tenants` API (§7.3.3) or the `podium admin tenant` CLI (§13), and creates, lists, updates, and deactivates tenants there; provisioning is idempotent, so creating an already-provisioned name is a no-op. The registry provisions no tenant from configuration at boot beyond the single `default` org, which it always creates. A deactivated tenant stops resolving and is treated as unprovisioned, while its data, including its audit history, persists per the §8 retention guarantees (audit events retained per §8.4) and stays in the deployment's single region (§4.7.1.1); reactivating it restores resolution. The operator grant is held in a cross-org operator-grant table outside any per-org schema, so it is not scoped to a tenant; reads and writes of the operator grant use a privileged cross-org path.

**Operator role.** Provisioning crosses tenant boundaries, so it is authorized at the instance level rather than by a per-tenant admin grant (§4.7.2). An operator is an identity the deployment designates through `PODIUM_OPERATOR_ADMINS` (§13.12), which seeds an instance-operator grant at boot. The operator role authorizes the `/v1/admin/tenants` endpoints only; it confers no per-tenant admin rights, and a per-tenant admin grant confers no operator rights. Because tenant management is an instance-level operation that crosses tenant boundaries, the `/v1/admin/tenants` endpoints are exempt from the §6.3.1 per-request tenant selection: the registry does not resolve the caller's organization to a tenant for these endpoints and does not reject the request with `auth.tenant_unknown` when the caller's `org_id` names no provisioned tenant. On a multi-tenant registry (§6.3.1, started with `PODIUM_MULTI_TENANT`) the endpoints are gated by operator authorization alone, so the first operator can create the first additional tenant even though only the `default` org has been provisioned at boot; a single-tenant registry rejects every `/v1/admin/tenants` request with `registry.tenant_management_unavailable` regardless of operator authorization (§7.3.3). The accept-versus-reject distinction is keyed on the registry mode (`PODIUM_MULTI_TENANT`), never on the count of provisioned tenants. A request that reaches a tenant-management endpoint without operator authorization is rejected with `auth.forbidden`.

**Postgres isolation.** Each org has its own schema. The tenant registry is a per-org cross-org table under forced row-level security whose policy admits a session scoped to one org and an instance operator-list sentinel (§7.3.3), so a session scoped to one org, including the table owner's, reads and writes only that org's registry row, while the registry's operator-list read sets the sentinel on the table-owner connection to read every org's row. The vector outbox is a per-org cross-org table that carries the same org_id check but does not force row-level security, so a non-owner session scoped to one org reads and writes only its own rows while the trusted registry process, which connects as the table owner, reads and writes every org's rows to drain the outbox in one scan (§4.7). An instance-scoped cross-org table that holds no per-org data, such as the operator-grant table (§4.7.1 Operator role), carries no org_id column and cannot use an org_id check; the registry reads and writes it through a privileged cross-org path rather than through the per-org row-level-security predicate. Schema-per-org gives clean drop-org semantics, isolates query patterns, and bounds the blast radius of SQL injection.

#### 4.7.1.1 Data Residency

A deployment is single-region. Multi-region deployments run separate registries per region with no cross-region replication.

### 4.7.2 Access Control

Read access is governed by per-layer visibility (§4.6), enforced at the registry on every API call. There are no per-artifact roles. A caller sees a layer if its visibility declaration matches their identity (`public`, `organization`, an OIDC group claim, or an explicit user listing); the caller's effective view is the composition of every visible layer.

**Authoring rights are out of Podium's scope.** Whoever can merge to a layer's tracked Git ref publishes; whoever can write to a `local` source's filesystem path publishes there. Branch protection, required reviewers, signing requirements, and code ownership are configured by the team in their Git provider as they see fit. Podium reads no in-repo permission files. That scope statement is about writing content into a source the registry already reads. Which caller may declare a layer that makes the registry read a given filesystem path is governed by the §7.3.1 local-source authorization rule, because the registry process reads that path with its own rights rather than with the registrant's.

**The `admin` role.** A single Podium-side role exists per tenant. Admins can:

- Add, remove, and reorder admin-defined layers in the registry config.
- Manage tenant-level settings (freeze windows, default user-layer cap, audit retention).
- Trigger manual reingests across any layer in the tenant.
- Trigger a catalog re-embed after an embedding-model change (§4.7).
- View any layer's contents for diagnostic purposes (override visibility; the override is itself audited).

Admin grants are stored as `(identity, org_id, "admin")` rows in Postgres and are managed via `podium admin grant` / `podium admin revoke`.

**Freeze windows.** Org-level config:

```yaml
freeze_windows:
  - name: "year-end-close"
    start: "2026-12-15T00:00:00Z"
    end: "2026-12-31T23:59:59Z"
    blocks: [ingest, layer-config]
    break_glass_role: admin
```

During a freeze, blocked operations are rejected unless `--break-glass` is passed. Break-glass requires dual-signoff (two admins), justification, auto-expires after 24h, and queues for post-hoc security review. `ingest` covers webhook-driven and manual reingests; `layer-config` covers admin layer-list edits.

### 4.7.3 Reverse Dependency Index

The registry indexes "X depends on Y" edges across artifacts:

- `delegates_to:` references (target type is advisory, not enforced at ingest)
- `mcpServers:` references that resolve to `mcp-server`-type artifacts via `server_identifier`

Tag co-occurrence is **not** a dependency edge (too noisy for impact analysis).

The index drives:

- **Impact analysis.** Before deprecating an artifact, list everything that depends on it.
- **Search ranking signals.** Frequently-depended-on artifacts surface higher.

**Visibility.** Edge queries against the reverse index are filtered per caller. An edge is returned only when the requesting identity can see both of its endpoints under §4.7.2 per-layer visibility: the artifact that declared the relation and the artifact the relation names. The index admits no edge whose source ID has no row other than rows the §4.6 no-inheritance rule or the §4.1 removed-type rule retires. The search ranking signal above is exempt from this filter: it counts an artifact's dependents across the tenant, including dependents in layers the caller cannot see.

A query against an artifact the caller cannot see returns an empty edge list. It does not return an error, and it is not distinguishable from a query against an artifact that does not exist or one that nothing depends on. The query is filtered rather than refused, so the §6.9 visibility-denial row and the §8.1 `visibility.denied` event do not apply to it. Impact analysis is therefore a view of the caller's effective composition rather than of the whole tenant, and an operator assessing the blast radius of a deprecation sees the dependents in the layers that operator can read.

### 4.7.4 Classification and Lifecycle

Each artifact carries:

- **Sensitivity label.** `low` / `medium` / `high`, declared in frontmatter. Informational metadata exposed in `search_artifacts` and `load_artifact` responses for filtering and display. Reviewer requirements based on sensitivity are enforced in the Git provider's branch protection (e.g., path-scoped CODEOWNERS plus required-reviewer counts), not by the registry.
- **Ownership.** Authoring rights flow through the source layer's Git permissions. The artifact's manifest can name owners informationally for routing ingest-failure notifications via the `NotificationProvider` SPI.
- **Lifecycle.** An ingested artifact is live until a subsequent ingest sets `deprecated: true`. Deprecated artifacts return a warning when loaded and are excluded from default search results. When the manifest sets `replaced_by:`, every load of the artifact returns the upgrade target, and a load of a deprecated artifact returns it alongside the warning. A `latest` load also returns a warning when the most recently ingested version visible to the caller is deprecated and the load serves another version under §4.7.6, so a caller is told that the artifact's newest version is deprecated even though the version it receives is not. That warning names the deprecated version and, when that version's manifest sets `replaced_by:`, its upgrade target, and the load returns that upgrade target when the served version's manifest names none. A load by an exact version, a range, or a content hash returns the warning only when the version it serves is deprecated. §7.2 states the members that carry the warning and the upgrade target. For a skill row that a release which did not resolve the §4.3.4 `metadata` fields stored, default search reads the deprecation flag that release stored (§13.4), so a row that only its `SKILL.md` `metadata` deprecates returns the warning when loaded and stays in default search results.

### 4.7.5 Audit

Every `load_domain`, `search_domains`, `search_artifacts`, and `load_artifact` call is logged with caller identity, visibility outcome, requested artifact (or query), timestamp, resolved layer composition, and result size. Ingest events (success and failure), admin actions (layer-list edits, admin grants), and break-glass invocations are also logged. Hosts keep their own audit streams for runtime events; Podium's audit stream stays focused on the catalogue. Detail in §8.

### 4.7.6 Version Resolution and Consistency

Versions are semver-named and author-chosen through `ARTIFACT.md` `version:` or, for a skill, `SKILL.md` `metadata.version` (§4.3.4). An authored version is `major.minor.patch`. A skill that declares no usable version carries a registry-assigned version `0.0.0-auto.<N>` (§7.3.1). That form is a semver 2.0.0 prerelease of `0.0.0`, where N is a non-negative decimal integer with no leading zeros, and it orders by semver precedence. The form is reserved to the registry, and an authored version in that form fails lint (§4.3.4). Internally, the registry stores `(artifact_id, semver, content_hash)` triples. `content_hash` is the SHA-256 digest of the artifact's canonical serialization. No two versions of one `artifact_id` share a `content_hash`, soft-deleted versions included: an authored version lies in the hashed bytes, and ingest refuses a registry-assigned version whose content a stored row of the artifact already holds (§7.3.1). A `sha256:` pin therefore selects at most one version of an artifact.

A framed value is its length in bytes, encoded as an unsigned 64-bit big-endian integer, followed by the bytes themselves. The canonical serialization is the framed bytes of the artifact's `ARTIFACT.md`, then the framed bytes of its `SKILL.md`, then, for each bundled resource in ascending byte-wise order of its UTF-8 path, the framed path followed by the framed body. An artifact that carries no `SKILL.md` frames a zero-length value in that position, so an absent and an empty `SKILL.md` produce the same digest. An artifact that carries no `ARTIFACT.md` frames a zero-length value in the first position in the same way. The content hash never frames the synthesized document of §4.3.4, and the §4.7.10 delivery record frames it as the served `ARTIFACT.md` document.

The first framed value is the artifact's own `ARTIFACT.md` as ingested.

The registry computes the digest at ingest and recomputes it from a stored row's bytes at the §13.4 first-start rewrite and at the §13.4 stored-row admission check, and a workspace overlay (§6.4) computes it from the overlay package's bytes. A server-source consumer does not recompute it: the §6.6 delivery check verifies the §4.7.10 delivery record, which frames this digest as the identity of the stored artifact the response was composed from. A `podium sync` against a server source records the registry's value in the §7.5.3 lock, and a filesystem-source sync computes it over the same authored bytes. The framing makes the serialization injective, so no artifact that differs in a manifest byte, in `SKILL.md`, in a resource path, or in a resource body can share a content hash with another.

The bundled resources the serialization covers are the artifact's §4.4 bundled resources: every file under the artifact package's root directory, including files and directories whose names begin with a dot, other than the package root's `ARTIFACT.md` and, for a skill, the package root's `SKILL.md`, and excluding every file below a nested package that §4.2 discovery finds, which is a directory that carries its own `ARTIFACT.md` and whose path from the layer root has no dot-prefixed segment, and every directory or file named exactly `.git` with every file below it. A file named `SKILL.md` in a subdirectory of the package is a bundled resource. No ignore file, size threshold, or other name pattern removes a file from the set. A resource's path is its slash-separated path relative to the package root.

Every framed value is the bytes as ingested. The registry applies no line-ending, Unicode, whitespace, case, or byte-order-mark normalization to the manifest, to `SKILL.md`, to a resource path, or to a resource body. Paths are framed and ordered as raw UTF-8 bytes, so two paths that differ only in Unicode normal form or in letter case are distinct resources.

A bundled resource's framed body is its full bytes, whether the registry stores those bytes inline on the manifest record or in object storage above the §4.1 inline cutoff.

**Package digest.** The package digest identifies an artifact package by the digests of its files and by the fields that the registry resolves from its documents. A party that holds the file digests and the resolved field values computes it without the file bodies and without a YAML decoder. It is written `sha256:<hex>`, where `<hex>` is the lowercase hexadecimal SHA-256 digest of this serialization, in which every value is framed as above:

1. the ASCII tag `podium/package-digest/1`;
2. the resolution state, which is the ASCII text `resolved` or `unresolved`;
3. for a resolved package, the resolved fields in the order `type`, `sensitivity`, `deprecated`, and `replaced_by`, and for an unresolved package, no value;
4. for each entry in ascending byte-wise order of its UTF-8 path, the path followed by the file digest.

The resolution state fixes how many field values follow it, so no field value can be read as an entry path. A file digest is the ASCII text `sha256:` followed by the lowercase hexadecimal SHA-256 digest of the file's bytes. The entries are the files of the package, each under its slash-separated path relative to the package root: the root `ARTIFACT.md` when the package carries one, the root `SKILL.md` when the package carries one, and every other file of the bundled-resource set above. The root `SKILL.md` is one entry under the path `SKILL.md`, whatever its role. It is the skill document of a package with no `ARTIFACT.md` and of a package whose `ARTIFACT.md` parses and declares `type: skill`. In every other package, including one whose `ARTIFACT.md` does not parse, it is a bundled resource. A zero-length skill document is not an entry, so an absent and an empty skill document give one package digest, as they give one delivery record (§4.7.10). A zero-length `SKILL.md` that is a bundled resource is an entry under the digest of zero bytes. The rule reads the tree and the `type` that the package's own `ARTIFACT.md` declares.

The bytes of a file, and the files and paths a package holds, are the ones the registry reads from the layer's source, which are the bytes it stores and serves. For a `git` layer, they are the blob bytes and the tree paths of the snapshot commit: no line-ending conversion, no Git LFS smudge, and no other filter applies, a symbolic-link entry is a file whose bytes are its link text, and two paths that differ only in letter case are two entries. A Git submodule, which a commit records as a gitlink entry rather than as files, inside an artifact package fails the walk of the layer, so the layer has no digest. For a `local` layer and a filesystem source, they are the bytes and paths that the walk of the directory reads. The walk follows a symbolic link to a file to its target's bytes. A symbolic link to a directory inside an artifact package fails the walk of the layer, so the layer has no digest. A checkout of a `git` layer can therefore give another package digest than the registry's: a checkout that applies a line-ending or LFS filter, that writes a symbolic link as a link, or that lies on a case-insensitive filesystem where two paths collide holds other bytes or other paths than the commit.

**Resolved fields.** The resolved fields are the `type`, `sensitivity`, `deprecated`, and `replaced_by` values that the documents of a package determine and that a `load_artifact` response serves in the members of the same names (§7.2). One function resolves them, and registry ingest, filesystem-source sync, and §13.4 stored-row admission call it:

- A package with an `ARTIFACT.md` is resolved from that document. When the document declares `type: skill`, the root `SKILL.md` is parsed, and the fields take the §4.3.4 precedence over its `metadata`. A `SKILL.md` in a package of any other type is a bundled resource and takes no part in the resolution.
- A package with a `SKILL.md` and no `ARTIFACT.md` has the type `skill`, and its other fields take their §4.3.4 `metadata` values, with no key stated.
- A package is unresolved when its `ARTIFACT.md` does not parse (§4.1), when its `ARTIFACT.md` declares `type: skill` and its `SKILL.md` is absent or does not parse, and when it has no `ARTIFACT.md` and its `SKILL.md` does not parse. A zero-length document does not parse. A package whose resolved `type`, `sensitivity`, or `replaced_by` is not valid UTF-8 is unresolved as well. A `!!binary` scalar yields such a value, and the rule makes the definition total.

`type` is framed as the UTF-8 bytes of the resolved type, as the YAML decoder yields it. `sensitivity` and `replaced_by` are framed as the UTF-8 bytes of the resolved value, or as a zero-length value when the documents declare none. The §13.10 standalone default of `sensitivity` does not enter the digest. `deprecated` is framed as the ASCII text `true` or `false`. No value is normalized after resolution. The resolved fields exclude the ID and the version, which the subject name binds. They exclude every field that no `load_artifact` member carries, such as `name`, `description`, `when_to_use`, and `tags`, and the values that the registry determines, such as `content_hash`, `layer`, and the ingest time.

The registry stores the package digest of each version it ingests, computed from the files it read, and serves it in the `package_digest` member of a `load_artifact` response (§7.2). §13.4 states how the registry fills the value for a version stored without one.

**Subject names.** The subject name of a package is `<artifact-id>@<version>`, where `<artifact-id>` is the canonical ID (§4.2) and `<version>` is the authored version: the `ARTIFACT.md` `version`, or for a skill the version §4.3.4 resolves. The name carries a version only for a resolved package whose authored version is in `major.minor.patch` form. A package that is unresolved, that declares no version, or that declares a version of another form has its bare canonical ID as its name. A name is split at its last `@`. A subject name is valid UTF-8 and holds no control character, no white space character, and no backslash: none of U+0000 to U+001F, U+007F to U+009F, U+0020, U+00A0, U+1680, U+2000 to U+200A, U+2028, U+2029, U+202F, U+205F, U+3000, U+FEFF, and U+005C. A package whose canonical ID holds one of them has no subject name. A package that holds a file whose path relative to the package root is not valid UTF-8 has no subject name either, because no consumer that reads the path as a Unicode string reproduces its framing. The layer subject name is `.podium/layer` for a layer whose content sits at the root of its source, and `.podium/layer/<root>` for a `git` layer with a `root` subpath (§4.6), where `<root>` is that `root` with its leading and trailing `/` characters removed. A `root` that then holds an excluded character gives the layer no layer subject name, and no further normalization applies. Names are compared byte for byte. A name that begins with `.podium/` and is no layer subject name is reserved, and it names no artifact and no layer. A signed statement that lists subjects by these names is not accepted when it lists a name that begins with `.podium/signed-at/`. `podium attest` (§7.3.5) writes the subject names and digests of a layer for a signing tool.

**Layer digest.** The layer digest covers the full artifact list of a layer and its layer files. It is written `sha256:<hex>`, where `<hex>` is the lowercase hexadecimal SHA-256 digest of this serialization, in which every value is framed as above:

1. the ASCII tag `podium/layer-digest/1`;
2. the number of artifacts, written in ASCII decimal digits;
3. for each artifact in ascending byte-wise order of its UTF-8 subject name, the subject name followed by the package digest in its `sha256:<hex>` form;
4. for each layer file in ascending byte-wise order of its UTF-8 path relative to the layer root, the path followed by the file digest.

The framed number separates the two lists, so no path can be read as a subject name. The artifact list is every package that §4.2 discovery finds under the layer root, taken before lint and before every ingest rule that refuses an artifact, so a package that ingest refuses is listed, and an unresolved package is listed under its bare ID with the package digest of the state `unresolved`. A layer that holds a package with no subject name has no layer digest. The layer files are every file named `DOMAIN.md` in the layer root or in a directory below it whose path from the layer root has no segment that begins with a dot, and the `.layer-config` file at the layer root when it is present. The rule reads no parse result and no ingest outcome. Any other file outside every package is not covered.

**Format stability.** The serializations tagged `podium/package-digest/1` and `podium/layer-digest/1`, the resolution of the resolved fields, the discovery rules behind the artifact list, and the subject name rules are fixed. A change to any of them is a new tag version, and an update of the YAML decoder or of the toolchain that changes the resolved value of any document is such a change. The package digest and the layer digest exist beside `content_hash`, which keeps its uses.

Pinning syntax in references (`delegates_to:`, `mcpServers:`):

- `<id>`: resolves to `latest`.
- `<id>@<semver>`: exact version.
- `<id>@0.0.0-auto.<N>`: exact registry-assigned version.
- `<id>@<semver>.x`: minor or patch range (e.g., `1.2.x`, `1.x`). A range never selects a registry-assigned version.
- `<id>@sha256:<hash>`: content-pinned.

`load_artifact(<id>)` resolves to `latest` = "the most recently ingested non-deprecated version visible under the caller's effective view, at resolution time." Resolution is registry-side. Registry-assigned versions are candidates for `latest`. §4.6 and the §4.1 removed-type rule state which stored rows are not candidates for resolution. For a skill row that a release which did not resolve the §4.3.4 `metadata` fields stored, resolution reads the deprecation flag that release stored (§13.4). When the most recently ingested version visible to the caller is deprecated, the load serves the most recently ingested non-deprecated one, or that deprecated version when every visible version is deprecated, and it returns the §4.7.4 warning naming the deprecated version.

For session consistency, the meta-tools accept an optional `session_id` argument (UUID generated by the host per agent session). The first `latest` lookup within a session is recorded and reused for all subsequent same-id lookups in that session, so the host sees a consistent snapshot.

### 4.7.7 Vulnerability Tracking — Out of Scope

Vulnerability scanning is not a registry responsibility. The natural place for CVE checks is the CI pipeline that authored the artifact (pre-merge) and the CD pipeline that deploys agents using it (continuous). Authors who ship an SBOM bundle it as an ordinary resource (e.g. `bom.json` or `sbom.spdx.json`); consumers fetch it via `load_artifact` and feed their own scanner. The registry stores SBOMs as opaque bytes alongside other bundled resources, performs no parsing, no scoring, no live feed ingestion, and emits no `vulnerability.detected` events. See §1.1 "What Podium is not."

### 4.7.8 Quotas

Per-org limits, admin-configurable: storage (bytes), search QPS, materialization rate, audit volume, and the per-identity user-defined-layer cap (§7.3.1).

Search QPS, materialization rate, and audit volume each have a deployment default (§13.12). For each of these limits, a positive tenant value is enforced, a zero tenant value selects the deployment default, and a negative tenant value disables the budget for that tenant. A limit whose tenant value is zero and whose deployment default is zero is not enforced. A `storage` value of zero or less is treated as no limit. The per-identity user-layer cap resolves in the same order as search QPS, materialization rate, and audit volume: a positive tenant value is enforced, a zero tenant value selects the deployment default, and a negative tenant value disables the cap. The cap's deployment default is 3 user-defined layers per identity unless the deployment configures another (§13.12).

Each `search_domains` and `search_artifacts` request counts against the search QPS limit, and each `load_artifact` request and each item of a bulk load (§7.6.2) counts against the materialization rate, of the tenant the request resolves to (§6.3.1). On a multi-tenant registry, a request that resolves to no provisioned tenant is charged to one budget that every such request shares, at the deployment defaults. This covers an unauthenticated request, including one made anonymous by an unavailable key set (§6.3.3), and a request whose organization names no provisioned tenant under `trusted-headers` (§6.3.1). Under `oidc-jwt`, a request whose organization names no provisioned tenant is rejected with `auth.tenant_unknown` before any quota is charged (§6.3.1). Such an unresolved request never draws on a provisioned tenant's budget, and it is not refused on that account. On a single-tenant registry, the deployment defaults are the search QPS, materialization rate, and audit volume limits (§13.12). A change to a tenant's values applies from that tenant's next request, and a changed rate limit does not refill the tenant's unspent allowance.

`podium quota` CLI surfaces current usage and limits. The quota read reports, for the request's tenant, the search QPS, materialization rate, and audit volume limits enforced against that tenant after the deployment default is applied. It reports the storage and user-layer values as stored. The storage usage it reports counts the stored manifests and the stored bundles of author attestations (§4.7.11). Quota exhaustion returns structured errors (`quota.storage_exceeded`, etc.).

The audit-volume limit is a per-tenant daily cap on emitted audit events. Each event counts against the daily count of the tenant the emitting request resolves to, for the current UTC day; once that tenant's cap is reached, new ingest writes to that tenant's layers are refused with `quota.audit_volume_exceeded` until the count resets at the day boundary. Reads continue to serve, so a spent budget bounds write-driven audit growth without dropping events.

### 4.7.9 Signing

The registry signs each artifact version it ingests with its registry-managed key while the signing mode resolves to `registry-key`, the default, and signs none at ingest under `none` (§13.12). `podium sign` signs outside the ingest flow (below). Two key models:

- **Registry-managed key.** One Ed25519 signing keypair per registry deployment, held in the key file at `PODIUM_SIGN_KEY_PATH` and generated on first run when absent. The key file carries the signing keypair on a `private:` line and a `public:` line, and zero or more `verify:` lines, each a base64 Ed25519 public key trusted for verification only. The signing public key and the `verify:` keys form the registry's **verification key set**. The registry signs under the signing key alone, across every tenant that deployment serves, and verifies a stored signature under any key of its verification key set (§13.4). The registry signs at ingest by default (§13.10).
- **Sigstore-keyless.** An OIDC-attested signature with a transparency-log entry and no key management. No registry signing mode produces one. A keyless signature is a Sigstore bundle of version 0.3 in the format §4.7.11 states, which carries a message signature in place of a DSSE envelope. The bundle carries:
  - the signer's leaf certificate, and no other certificate of its chain;
  - the message signature: the SHA-256 digest that the attested `sha256:<hex>` value encodes, and the signature over that digest;
  - one transparency-log entry that records them: a Rekor v2 `hashedrekord` entry of version `0.0.2` with its log index, the log ID of its log, its entry body, its inclusion proof, and the signed checkpoint the proof leads to;
  - one or more RFC 3161 timestamps over the signature, each the DER timestamp response the timestamp authority returned.

A keyless bundle `podium sign` produces carries one log entry and one timestamp, which it obtains from the transparency log and the timestamp authority configured under §6.2. The verifier is `sigstore-go`, and Podium code applies the conditions below that the library does not check, before the library's own verification of the whole bundle runs. The trusted root is the document `PODIUM_SIGSTORE_TRUSTED_ROOT_FILE` names (§6.2), loaded by the §4.7.11 load rules. A verifier accepts a keyless bundle only when all of the following hold:
  - The bundle is a JSON text that satisfies the §4.7.10 JSON rule, its top-level `mediaType` member, read by exact name, is a string that holds one of the version 0.3 media types of §4.7.11, and the bundle parses as a Sigstore bundle. It carries a message signature whose digest algorithm is SHA-256 and whose digest is the digest being verified. A bundle that carries a DSSE envelope is refused.
  - The bundle meets the §4.7.11 timestamp condition: each RFC 3161 timestamp verifies under a timestamp authority of the trusted root, no two of them come from one authority, each embeds at most one certificate, and the bundle carries at most one log entry. A timestamp verifies when its message imprint is a digest of the bundle's signature and it is signed by a certificate that chains to a timestamp authority of the trusted root at the time the timestamp states and whose extended key usage extension is critical and lists time stamping alone. The bundle carries at least one timestamp, and the time each timestamp states is a verified time. The integrated time of a log entry is no verified time.
  - The leaf certificate is valid at each verified time, chains to a certificate authority of the trusted root at each verified time through the intermediates the trusted root lists for it, and lists code signing in its extended key usage.
  - The leaf's public key is an ECDSA P-256 key, and the signature verifies over the digest under it.
  - Where the trusted root lists a certificate transparency log, the leaf carries a signed certificate timestamp that verifies under one of them.
  - The bundle carries exactly one log entry, and its log ID names a transparency log of the trusted root. The entry meets the **Log entries** rule of §4.7.11 in its Rekor v2 form, with the message digest in place of the digest of the DSSE pre-authentication encoding: the kind and version are read from the signed body, the body is a Rekor v2 `hashedrekord` 0.0.2 body, and the checkpoint's origin line is the host of the log's base URL. The Rekor v1 form that §4.7.11 also accepts is refused, so an entry with a Rekor v1 body, or under a Rekor v1 checkpoint, is refused whatever its `kindVersion` member states. The checkpoint carries a signature that verifies under that log's key, and the log's key validity window contains each verified time, as §4.7.11 states. The RFC 6962 Merkle audit path leads, at the entry's log index, from the body the verifier builds from the bundle's digest, signature, and leaf certificate to the root hash and tree size the checkpoint states, so an entry body that records another digest, signature, or certificate fails the audit path.
  - The leaf's identity equals an entry of the certificate identity configured under §6.2. The identity is read by the §4.7.11 identity comparison: the subject alternative name extension holds exactly one name, an email address or a URI, and the identity is the content of that name, compared byte for byte.
  - The issuer equals the OIDC issuer configured under §6.2. The issuer is the content of the leaf's Issuer (V2) extension, read by the §4.7.11 identity comparison and compared byte for byte. A leaf with no Issuer (V2) extension is refused, including a leaf that carries only the older Issuer extension, and so is a leaf in which an extension of the §4.7.11 certificate field table occurs twice or holds no single DER UTF8String.

A certificate that carries no extended key usage, or whose extended key usage lists only the any-purpose usage, lists no code signing. A trusted-root certificate authority or timestamp authority whose validity period excludes a verified time is not used for that time, and a log whose key validity window excludes a verified time verifies no entry, by the §4.7.11 rule for log key windows, which also states which listing of a log ID listed more than once applies. A verifier with no certificate identity or no OIDC issuer configured accepts no keyless bundle. Validity is evaluated at the verified times, so a bundle stays verifiable after its short-lived certificate expires. The verifier makes no network call. A bundle that carries no log entry or no timestamp is refused, and so is a keyless envelope in the JSON format of 0.7.0 and earlier releases, which carried `cert`, `signature`, `tlog`, and `timestamp` members and no `mediaType`. Every refusal is `materialize.signature_invalid`.

`podium sign` sends each request to the certificate authority, the timestamp authority, and the transparency log once, under the per-request deadline `PODIUM_SIGSTORE_REQUEST_TIMEOUT` sets (§6.2). A request that fails, answers with an error status, or misses its deadline fails the signing: `podium sign` writes no bundle and exits non-zero. When the request cannot be sent, answers with an HTTP error status, or misses its deadline, the error names the endpoint URL.

The signature the registry mints at ingest attests the artifact's `content_hash` (§4.7.6) and nothing else, and it is stored with the artifact. A registry configured with a signer verifies it at its §13.4 stored-row admission before it serves the artifact. No registry serves it. The signature a consumer verifies is the §4.7.10 delivery signature, which the registry-managed key mints per response over the served record's `delivery_hash`, and it is the one the policy below governs; in this section "signature" means that delivery signature unless a sentence names the stored one. A Sigstore-keyless or author-key signature stored alongside content is neither served nor verified on materialization.

A registry-managed envelope is a JSON text that satisfies the §4.7.10 JSON rule and whose top-level value is an object. Its `signature` member is a string holding the canonical base64 encoding (§4.7.10) of a 64-byte Ed25519 signature. The signed message is the 32-byte SHA-256 digest that the attested `sha256:<hex>` value encodes, rather than the text of that value. Its optional `key_id` member is a string. A verifier reads these two members by exact name, ignores every other member (including one whose name differs from `signature` or `key_id` only in letter case), and treats a member whose value is `null` as absent. An absent `key_id`, or one that names no key in the verification key set, names no key. An envelope is refused with `materialize.signature_invalid` when it fails the JSON rule, when its top-level value is not an object, when it has no `signature`, when its `signature` or `key_id` is present and is not a string, or when its `signature` is not the canonical encoding of exactly 64 bytes. The registry writes the envelope as `{"key_id":"<key_id>","signature":"<base64>"}` with no whitespace.

Every registry-managed envelope carries a `key_id`, the lowercase hexadecimal encoding of the first 8 bytes of the SHA-256 digest of the signing key's 32-byte public key, including an envelope `podium sign` mints. A verifier checks the signature first under the key of its verification key set whose `key_id` the envelope names, when one does, and then under each other key in its set, and accepts the envelope when any of them verifies it. The `key_id` is not covered by the signature and never on its own refuses an envelope that a trusted key verifies.

Under any policy other than `never`, a consumer verifies every signature the registry serves it before it reads any policy input out of the record and before it caches, returns, or writes the record, and every body it returns, caches, or writes is covered by the digest that signature attests. The MCP server verifies before the §8.2 read event, the §4.4.1 gates, or the §6.7 adapter reads manifest content (§6.6 step 2). The §6.4 workspace overlay is outside this: its bytes come from the consumer's own filesystem rather than from the registry, it carries no signature, and no policy value requires one for it. The §5.0 resources mirror of `load_artifact` runs the same §6.6 step-2 verification before it returns an artifact's text, returns no text for a load that verification refuses, and returns only text the verified record covers. Above `never`, `PODIUM_VERIFY_SIGNATURES` (§6.2) governs whether a *missing* signature aborts the load; `never` checks nothing, including a signature the response carries. The policy takes `never` or `always`, and `always` requires one on every registry-served artifact. No policy value reads `sensitivity`: the registry reports that value and signs the record that carries it, so a threshold on it would be set by the party verification defends against. A signature that does not validate aborts materialization with `materialize.signature_invalid`, except that a record served from the §6.5 content cache whose signature does not validate is handled by the §6.5 cache-miss rule; a required signature that is absent aborts with `materialize.signature_missing`.

A consumer resolves its policy in one order: its own explicit configuration (the MCP server's flag and configuration file, §6.2, or the `verify_signatures` argument of a language SDK client, §7.6.3), then `PODIUM_VERIFY_SIGNATURES`, then `defaults.verify_signatures` (§7.5.2), then its default. The default is `always` for the MCP server and for server-source `podium sync`. For a language SDK the default is `always` when a verification key is configured and `never` otherwise, so an SDK that holds no verification key loads without a signature check, whether or not it authenticates. A verification key is configured when the SDK client is given a key list (§7.6.3), when `PODIUM_SIGNATURE_VERIFY_KEY` is set, or when a key file is named or present at the path the order below resolves (`PODIUM_SIGN_KEY_PATH`, otherwise its default path). A key file present at the default path is configured whether or not it holds the key of the registry the SDK reaches. Whether configured material decodes does not affect the default: configured material that does not decode selects `always`, and the client then refuses as the next paragraph states. For `PODIUM_VERIFY_SIGNATURES`, `PODIUM_SIGNATURE_VERIFY_KEY`, and `PODIUM_SIGN_KEY_PATH`, a variable set to the empty string counts as unset.

The consumer verifies the signature it is served under the registry's verification key set, which it holds. It resolves that set in one order, which is normative here and cross-referenced everywhere else: the value of `PODIUM_SIGNATURE_VERIFY_KEY`, one or more base64 Ed25519 public keys separated by commas, and otherwise the `public:` line and every `verify:` line of the registry-managed key file at `PODIUM_SIGN_KEY_PATH`, which defaults to `~/.podium/standalone/registry-signing.key` (§13.10). A set `PODIUM_SIGNATURE_VERIFY_KEY` is authoritative: the key file is consulted only when the variable is unset, and a non-empty value with an entry that is empty or does not decode to an Ed25519 public key refuses the start of a consumer whose policy is above `never` with `config.signature_provider_unavailable`, naming the variable, rather than falling through to the file. A language SDK client given a key list (§7.6.3) uses that list in place of the variable, under the same rules. The second source resolves only where the registry runs on the same machine under the same user account, because the registry writes that file readable by its owner alone; every other deployment supplies the variable. `podium sign` needs the private half and resolves it from the `private:` line of the same file, on the same path resolution, with no variable carrying a private key value. A consumer resolves this material once, at startup, except that a language SDK client resolves it once, before its first registry request (§7.6.3), and server-source `podium sync` resolves it once, at the point §7.5 states. A consumer refuses at that point with `config.signature_provider_unavailable` when its policy is above `never` and no usable material resolves (§6.9). Under `never` it resolves none and verifies nothing. No configuration file carries key material. This rule governs every party that verifies a delivery signature.

Every registry process serving one store signs under a key that the verification key set of every other such process contains, and in steady state every process holds the same signing key. A multi-replica rotation first adds the new public key as a `verify:` line to every process and only then changes any process's signing key (§13.12). A consumer accepts a delivery signature under any key in its set, so a consumer holding the new key and the retired key verifies across the rotation.

Rotating the registry-managed key replaces the signing keypair and keeps the retired public key on a `verify:` line, so the §13.4 stored-row admission keeps admitting every row the retired key signed while the registry signs every new envelope under the new key. Each consumer adds the new public key to its verification key set before any process signs under it, and keeps the retired key until every process signs under the new one. The `sign-stored-rows` command (§13.4) re-signs the stored rows under the new key and reports how many stored rows remain signed under each verification-only key. When a run that exits with a success status reports none under the retired key, the operator removes that key's `verify:` line from every process and the key from every consumer's set. A row still signed under a key that has left the registry's set is refused with `materialize.signature_invalid`. A `verify:` line trusts every envelope its key made, including one made after the key was compromised, so a compromised key is removed from every set at once, and the rows it signed are restored from a backup or re-ingested at a new version.

`podium verify <artifact>` performs ad-hoc verification of the §4.7.10 delivery signature the registry serves for the artifact, and `podium sign <artifact>` signs explicitly outside the ingest flow. Under `registry-managed`, `podium verify` resolves the verification key set by the order stated above and reads no private key, and `podium sign` resolves the private key from the key file alone and does not read `PODIUM_SIGNATURE_VERIFY_KEY`. An invocation that cannot resolve the key it needs fails with `config.signature_provider_unavailable`.

### 4.7.10 Delivery Attestation

The `content_hash` (§4.7.6) names the stored artifact. For a skill with no `ARTIFACT.md`, the registry serves the synthesized document of §4.3.4, which names the skill's version, including a registry-assigned one, and which the content hash does not frame, so the record a consumer materializes is not the record the content hash names. The delivery attestation binds the served record instead.

The **delivery record** is the artifact identity, type, and resolved version the response carries; the `content_hash` of the stored artifact the registry composed the response from; the served `sensitivity`; the ingest time of the served version; the served `ARTIFACT.md` document for every type including a skill, which for a skill with no `ARTIFACT.md` is the synthesized document of §4.3.4 rather than a zero-length value; the served manifest body; the served `SKILL.md`; and, for each bundled resource, its path and its content hash. Its canonical serialization uses the §4.7.6 framing: the framed ASCII tag `podium/delivery-record/2`, then the framed identity, version, type, content hash, sensitivity, and ingest time in that order, then the framed `ARTIFACT.md` document, manifest body, and `SKILL.md`, then, for each bundled resource in ascending byte-wise order of its UTF-8 path, the framed path followed by the framed resource content hash. An absent `SKILL.md` frames a zero-length value. The `delivery_hash` is the SHA-256 digest of that serialization, served as `sha256:<hex>`.

The **ingest time** is the time at which the registry stored the served `(artifact_id, version)`, written as an RFC 3339 timestamp in UTC with exactly six fractional digits and the zone written `Z` (for example `2025-01-01T00:00:00.000000Z`), and as `1970-01-01T00:00:00.000000Z` when the registry holds no ingest time for the version or holds one before that instant. A stored version is immutable (§4.7), so its ingest time does not depend on when or by whom the record is read. A consumer compares it only with ingest times the same registry served earlier, so no consumer clock reads it. The HTTP response serves it as `artifact_revision` (§7.2).

The serialization carries a resource's content hash rather than its body, so composing the delivery hash reads nothing from object storage, and a consumer checks each resource body it fetches or decodes against a content hash the verified record carries. The lifecycle fields (§4.7.4) and the contributing layer are excluded: the first change after ingest, and a §7.6.2 batch entry does not carry the second, so including either would make the digest depend on when the record was read or on which path served it.

The registry computes the delivery hash per response and signs it with its registry-managed key (§4.7.9), serving the envelope as `delivery_signature`. The registry-managed key is the delivery signer whatever key model signed the artifact at ingest and whatever `SignatureProvider` (§9.1) the deployment configures. It does so for every `load_artifact` response and every batch entry. A registry that holds no registry-managed key serves `delivery_hash` with an empty `delivery_signature`, including a registry whose artifacts carry Sigstore-keyless or author-key signatures. The envelope is minted per response under the signing key of the registry process that serves it, so a process signs under a rotated key from its next response onward. A consumer verifies each delivery signature, including one it cached before a rotation, under its §4.7.9 verification key set. A cached signature made under a key the consumer no longer trusts is handled by the §6.5 cache-miss rule.

Sigstore-keyless and every other network-backed provider do not sign delivery records, because a per-response certificate request and transparency-log entry would put a network round trip inside every load. A consumer verifies `delivery_signature` with the registry-managed verifier under its §4.7.9 verification key set. The envelope carries no certificate chain, so a consumer whose verifier is Sigstore-keyless refuses a present delivery signature with `materialize.signature_invalid` whenever its §4.7.9 policy verifies the signature.

The MCP server (§6.6), server-source `podium sync` (§7.5), and the language SDKs (§7.6.3) run the delivery check on every registry-served record they return or materialize. The read CLI (§7.6.1) prints a served record without the delivery check and writes nothing to a harness target. On each `load_artifact` response, and on each `ok` entry of a §7.6.2 batch response, the consumer reconstructs the delivery record by the verification procedure below, recomputes the delivery hash, and compares it to the served value before it reads any policy input out of the record, caches it, returns it, or writes any byte to disk. A response or entry that carries no `delivery_hash` fails the comparison. A failed comparison is refused with `materialize.content_hash_mismatch` under every §4.7.9 policy. The consumer then applies its §4.7.9 verification policy to `(delivery_hash, delivery_signature)`. Only the MCP server compares the served ingest time with an earlier one (§6.5). Server-source `podium sync` and the language SDKs frame it into the record they verify and compare it with no earlier value, so a `latest` answer whose ingest time is below one they received earlier is delivered. A §6.4 workspace overlay load is served from the consumer's own filesystem, carries no delivery record, and is outside the check. A filesystem-source `podium sync` composes and materializes in one process, so it has no delivery to attest, computes no delivery hash, and runs no delivery check. The delivery-hash comparison is identical across these consumers and modes (§2.2). The materialized output is identical across them as well, except that a language SDK returns and materializes a `manifest_body_url` document that is not valid UTF-8 as text decoded with U+FFFD replacement (§7.6.3). The consumers differ in the §4.7.9 policy they apply when none is configured and in how a refusal surfaces (§6.9).

**Verification procedure.** A consumer verifies a `load_artifact` response body (§7.2), and each `ok` entry of a §7.6.2 batch response body, by the steps below. A refusal in steps 1 to 6 uses `materialize.content_hash_mismatch`.

1. *JSON rule.* The body is an RFC 8259 JSON text. It is valid UTF-8, carries no byte order mark, and nests arrays and objects no deeper than 64 levels, where the top-level array or object is level 1. Its top-level value is an object, or for a batch body an array of objects. `NaN` and `Infinity` are not JSON. In a member name or a string value, a `\u` escape of a UTF-16 surrogate is valid only as a high surrogate escape followed directly by a low surrogate escape, and a body that holds any other surrogate escape fails the rule. The depth and surrogate conditions apply to the whole text, including a member that a later member of the same name replaces. When two members of one object have the same name, the later member is used. A body that fails this rule yields no record and is refused; for a batch, the whole call is refused.
2. *Members.* The consumer reads, by exact name, the members that §7.2 "Record fields" names for a `load_artifact` body and the §7.6.2 "Delivery record" bullet names for a batch entry, and it ignores every other member, including `layer` and a link object's `size` and `content_type`. A member whose value is `null` is absent. An absent string is the empty value, and an absent `resources_base64` or `inline_base64` is false. A body or entry is refused when one of these members is present with a JSON type other than the one §7.2 "Record fields" gives it in a `load_artifact` body or the §7.6.2 "Delivery record" bullet gives it in a batch entry, when a link object's `presigned_url` is absent or empty, or when a batch reference has no `path`. A batch reference whose `presigned_url` is non-empty is a link reference, and the consumer ignores its `inline` and `inline_base64` after this type check. Every other batch reference is an inline reference, and its body is its `inline` value, empty when `inline` is absent.
3. *Base64.* A base64 value is accepted only in its canonical form: decoding it with the RFC 4648 §4 alphabet and re-encoding the bytes with that alphabet and `=` padding must reproduce the value exactly. A line break, whitespace, a URL-safe character, missing padding, or a non-zero pad bit makes a value non-canonical. When `resources_base64` is true every `resources` value is base64, and when an inline batch reference's `inline_base64` is true its `inline` value is base64. A non-canonical value is refused.
4. *Paths.* A resource path is the UTF-8 encoding of its decoded string, compared byte for byte without normalization. A `load_artifact` body whose `resources` and `large_resources` name the same path is refused. A batch entry whose `resources` array names a path in more than one reference is refused.
5. *Record.* Each record field other than a resource content hash is the UTF-8 encoding of the member that §7.2 "Record fields" names for it, read from the `load_artifact` body or, for a batch entry, from the member the §7.6.2 "Delivery record" bullet gives it. The resource content hash of a path in `large_resources` is that link's `content_hash`, including an empty one. The resource content hash of every other `resources` path is `sha256:` followed by the lowercase hexadecimal SHA-256 digest of its body, which is the UTF-8 encoding of the value, or the decoded bytes when `resources_base64` is true. A batch entry takes each resource content hash from its reference's `content_hash`. When a `load_artifact` body carries `manifest_body_url`, the consumer fetches the document its link names, checks the fetched bytes by step 6, places the document in `skill_raw` for a skill and in `frontmatter` for every other type, and derives the manifest body from it. The record frames the document and the derived body as the fetched bytes, unmodified. The derivation applies one rule. The document opens with `---`, an optional CR, and an LF. The frontmatter closes at the earliest later position that holds an optional CR, an LF, and `---`. The body is every byte after that closing `---`, with leading CR and LF characters removed. A document that does not open and close this way has an empty body. The document step does not apply to a batch entry.
6. *Bodies.* Each body fetched through a link, and the body of each inline batch reference after step 3, is checked before the consumer returns or writes it. The check compares `sha256:` and the lowercase hexadecimal digest of the body with the link's or reference's `content_hash` as exact strings, and a body that does not match is refused. A link or reference whose `content_hash` is empty is not checked on its own. For a large-resource link or a batch reference, the empty value is the resource content hash the record frames, so it fails step 7. A `manifest_body_url` document is framed into the record itself, so an empty link `content_hash` skips only this check, and step 7 still covers the document's bytes.
7. *Compare and verify.* The consumer serializes and hashes the record by the canonical serialization above and compares the result with `delivery_hash` as exact strings. An absent or empty `delivery_hash`, or any difference including letter case, is refused with `materialize.content_hash_mismatch`. The consumer then applies its §4.7.9 policy to `(delivery_hash, delivery_signature)`, and it decodes the envelope by the §4.7.9 envelope rule only when that policy verifies a signature.

The steps run before any policy input is read out of the record and before anything is cached, returned, or written. Every resource body, manifest document, and record field the consumer returns or writes is framed into the record or checked against a content hash the record frames. A member the steps do not read, such as `layer`, a link object's `size` and `content_type`, and the §4.7.4 lifecycle members `deprecated`, `replaced_by`, and `deprecation_warning`, lies outside the record, and a consumer that returns it returns it unattested. The steps fix the outcome for every member they read. A consumer that also reads a member outside them by exact name, such as `layer`, may refuse a body in which that member does not have the type §7.2 "Other response members" gives it. Reading such a member does not change the outcome of steps 1 and 2: a member whose name differs from it only in letter case is still ignored, and of two members with its name only the later is read.

After step 7, and before it reads any policy input out of the record, caches it, returns it, or writes any byte, a consumer applies the well-formed rule and the request binding of §4.7.11 (*Well-formed requests and records*, *Request binding*) to every registry-served record, under every §4.7.9 policy and every attestation mode, and then the §4.7.11 attestation check to a record whose requested ID resolves to a mode above `none`. The read CLI stays exempt from both, as it is from the delivery check.

The attestation states that the registry composed and served these bytes. Between the registry's response and the consumer's disk, the attestation binds the record against every party that holds the private half of no key in the consumer's §4.7.9 verification key set. During a rotation that set includes the retired key, and a key that is lost or compromised stays in it until the operator removes it (§4.7.9). It carries no nonce, and its ingest time names when the served version was stored rather than when the response was made, so a record captured from an earlier response verifies when it is replayed. The MCP server refuses a record that answers a `latest` resolution with an ingest time below one it already accepted for that registry and artifact (§6.5). Within one session, it compares a `latest` answer with the first `latest` answer it accepted for that artifact in that session. A replayed record that answers a pinned request, a replayed record that server-source `podium sync` or a language SDK receives, and any record a consumer that does not verify receives are not detected. An honest registry serves a `latest` ingest time below one it served earlier when it answers a §4.7.6 session pin, after it is restored from an earlier backup, after a purge or erasure removes the newest versions (§8.4, §8.5), after an upgrade retires them under the §4.6 no-inheritance rule or the §4.1 removed-type rule, when the caller's view loses them, and when it serves from a read replica that lags the primary, either in read-only mode or after that replica is promoted (§13.2.1). §6.5 states which of these the MCP server refuses and the remedy for each. It binds what the registry served, and the §13.4 stored-row admission check decides which stored rows the registry may compose a record from.

### 4.7.11 Author Attestation

An author attestation is a Sigstore bundle that a layer repository's CI signs with Sigstore keyless signing, or that a signer signs with a key that a trust policy lists (**Key-based signers** below). The bundle carries a DSSE envelope whose payload is an in-toto Statement v1. Each subject of the statement names one artifact version and carries the package digest of that artifact, and one subject, the layer subject, carries the layer digest of the layer that the signing run read. Standard Sigstore tools sign and verify the format, and Podium reads no Podium-specific predicate. This section states the subject format, the conditions under which a verifier accepts a bundle for a signer, how a verifier reads the signer's identity from the bundle's certificate, and how it verifies a key-signed bundle. Verification makes no network call.

**Subject format.** A statement's `subject` array follows these rules.

- *Subject name.* A subject name is `<artifact-id>@<version>`. The ID is the canonical ID (§4.2), and the version is the authored version: the `ARTIFACT.md` `version`, or for a skill the version §4.3.4 resolves from `SKILL.md` `metadata.version`. A skill with no usable authored version has its bare ID as its name, because the registry assigns its version at ingest. A package of any other type whose manifests yield no version in the `major.minor.patch` form is also listed under its bare ID, and a consumer accepts a bare-ID subject for a skill only. The name is split at its last `@`, which is the `<id>@<semver>` form of §4.7.6.
- *Subject name characters.* A subject name is valid UTF-8 and holds no control character, no white space character, and no backslash. The excluded characters are U+0000 to U+001F, U+007F to U+009F, U+0020, U+00A0, U+1680, U+2000 to U+200A, U+2028, U+2029, U+202F, U+205F, U+3000, U+FEFF, and U+005C. A package whose ID holds one of them has no subject name, and neither has a layer whose `root` holds one. A verifier treats a subject whose name breaks the rule as a subject that matches nothing. The rule exists because the checksums format that signing tools read carries one subject on each line, with white space between the digest and the name.
- *Subject digest.* The `sha256` member of a subject's `digest` holds the hexadecimal part of the digest it names, written as 64 lowercase hexadecimal characters. A subject whose `sha256` member has another form, such as uppercase characters, matches no artifact and no layer. Other digest algorithms in the subject are ignored.
- *Layer subject.* The layer subject is named `.podium/layer` for a layer at the repository root, and `.podium/layer/<root>` for a layer with a `root` subpath, where `<root>` is the layer's `root` with its leading and trailing `/` characters removed. Names are compared byte for byte. The subject's `sha256` member holds the hexadecimal part of the layer digest. Package discovery skips dot-prefixed directories, so no artifact subject has the name of a layer subject.
- *Reserved names.* A subject name that begins with `.podium/` and is no layer subject name is reserved, and such a subject matches no artifact and no layer. A bundle whose statement lists a subject whose name begins with `.podium/signed-at/` is not accepted, at the registry in every mode and at every consumer, apart from the one signed-time subject of a key-signed bundle (**Key-based signers** below).
- *Predicate.* A verifier reads `predicateType` and does not read `predicate`. Any predicate type is accepted, and a requirement can name the type it needs.
- *Coverage.* A statement can list any subset of a layer's artifacts. An artifact meets a requirement through any accepted statement that lists its exact name and digest, so a layer with more subjects than a signing tool accepts in one statement is covered by several statements.

**Bundle format.** An author attestation is a Sigstore bundle of version 0.3. Its media type is `application/vnd.dev.sigstore.bundle.v0.3+json` or the older spelling `application/vnd.dev.sigstore.bundle+json;version=0.3`, and a later bundle version is added by a change to this section. The bundle carries a DSSE envelope with payload type `application/vnd.in-toto+json` and exactly one signature. The signed bytes are the DSSE pre-authentication encoding of the payload, so a verifier never serializes the statement again. The payload is an in-toto Statement v1: a JSON object whose `_type` member is the string `https://in-toto.io/Statement/v1`, whose `subject` member is a non-empty array of objects that each carry a non-empty `digest` object of string values and, where present, a string `name`, and whose `predicateType` member is a non-empty string. A subject with no `name` matches no artifact and no layer. The payload satisfies the §4.7.10 JSON rule, and a verifier reads these members by exact name. A payload with an object that names one member twice, compared after the JSON escapes of the names are decoded, is no statement of the accepted format, because two readers of such an object can take different values.

**Attestation directory.** The attestation directory of a layer is `.podium/attestations/` at the layer root (§4.6). It holds one bundle per file, and every file whose name ends in `.sigstore.json` is a bundle file, whatever the rest of its name. The attestation digest of a bundle is the SHA-256 digest of the bundle's bytes as stored, written `sha256:<hex>`, and it identifies the bundle. `podium attest import` (§7.3.5) names each file it writes `<hex>.sigstore.json`, where `<hex>` is the 64 lowercase hexadecimal digits of that digest. The name leaves out the `sha256:` prefix, because `:` is not valid in a file name on Windows, and a checkout of the directory there would fail. A bundle file holds at most `PODIUM_ATTESTATION_MAX_BYTES` bytes, and a directory holds at most `PODIUM_ATTESTATION_MAX_BUNDLES` bundle files (§13.12). The entries `.podium` and `.podium/attestations` at the layer root are directories. A symbolic link or an entry of another kind at either path is no attestation directory, because it would name files outside the layer root that a Git tree of the layer does not hold, and `podium attest import` and `podium attest check` refuse it (§7.3.5).

**Acceptance conditions.** A signer that names an `issuer` and an `identity` is a certificate signer. A verifier accepts a bundle for a certificate signer when all of the following hold:

- The bundle is a JSON text that satisfies the §4.7.10 JSON rule, its top-level `mediaType` member, read by exact name, is a string that holds one of the media types above, and the bundle parses as a Sigstore bundle. A member spelled another way, such as the protobuf field name `media_type`, is not the media type. Each implementation compares the media type in Podium code before it calls its Sigstore library, because a library also accepts a bundle of version 0.1, which carries an inclusion promise and no inclusion proof.
- The bundle carries the DSSE envelope and the statement that **Bundle format** describes, and the statement lists no subject under `.podium/signed-at/`.
- The bundle carries at least one time that the signer's Sigstore instance vouches for: an RFC 3161 timestamp over the signature from a timestamp authority of the instance, or, on an instance with a transparency log, the integrated time of a log entry that the log signed. The integrated time counts only when the entry carries a signed entry timestamp, the bundle's `inclusionPromise`, that verifies under a log key of the instance, because the inclusion proof of a Rekor v1 entry does not cover the integrated time. Each time that verifies is a verified time.
- The bundle meets the timestamp condition below.
- The leaf certificate is valid at each verified time, chains to a certificate authority of the instance at each verified time, and lists code signing in its extended key usage. A leaf that carries no extended key usage, or whose extended key usage lists only the any-purpose usage, lists no code signing, as §4.7.9 states.
- Where the instance requires a transparency log, the bundle carries a log entry for this signature with an inclusion proof and a checkpoint signed by a log key of the instance, in one of the forms that **Log entries** below states.
- Where the instance has certificate transparency logs, the leaf certificate carries a signed certificate timestamp that verifies under one of them. An instance has certificate transparency logs when its trusted root lists one, and an instance configuration can require them of a root that lists none, which then accepts no bundle. A configuration cannot remove the requirement from a root that lists them.
- The signature verifies over the DSSE pre-authentication encoding under the leaf's public key.
- The certificate's issuer and identity equal the signer's `issuer` and `identity`, and each source binding member and the ref binding member that the signer names equals the matching certificate field, by the identity comparison below. A certificate that lacks a field the signer names is refused.

Every bundle that a certificate signer accepts is signed under a certificate. A bundle that carries neither kind of verified time is refused, so a certificate signer accepts no key-signed bundle. A key-based signer accepts a bundle under the conditions of **Key-based signers** below. On an instance with no transparency log, an RFC 3161 timestamp is the only accepted time.

**Log entries.** A log entry's `kindVersion` member lies outside the signed bytes, so a verifier reads the kind and the version from the entry's canonicalized body, which the inclusion proof covers, and refuses an entry whose `kindVersion` differs from them. The body's form decides how the entry is bound to the bundle, and a verifier accepts an entry in one of two forms:

- *Rekor v1.* The body is a Rekor v1 `dsse` 0.0.1 or `intoto` 0.0.2 body. The inclusion proof leads to a Rekor v1 checkpoint, whose origin line has the form `<host> - <tree ID>`, with the tree ID in decimal digits. The verifier compares the body with the bundle: the body records the bundle's signature, its leaf certificate, and the SHA-256 digest of the DSSE payload. A signed entry timestamp the entry carries verifies under the log key of the instance.
- *Rekor v2.* The body is a Rekor v2 `hashedrekord` 0.0.2 body. The inclusion proof leads to a checkpoint whose origin line equals the host of the log's `baseUrl` in the trusted root. The verifier builds the body from the bundle, from the digest of the DSSE pre-authentication encoding, the signature, and the leaf certificate, and proves the built body, so the entry's own body is never trusted for its content.

Any other combination of body and checkpoint is refused, including a Rekor v2 body under a Rekor v1 checkpoint, which a library proves over the raw body without comparing it with the bundle. Every accepted entry therefore records the bundle's statement digest, signature, and certificate.

A transparency log whose key validity window, the `validFor` of its entry in the trusted root, excludes a verified time of the bundle verifies no entry at that time, whether the entry's time comes from a signed entry timestamp or the bundle's time comes from an RFC 3161 timestamp. A window includes both ends, and an absent `start` or `end` leaves that side unbounded. Where the trusted root lists one log ID more than once, the last listing is the one a verifier uses. The check covers each verified time, because a log's inclusion proof and checkpoint carry no time of their own, and a library checks the window only against the integrated time of a signed entry timestamp.

**Attested time.** The attested time of a bundle that a certificate signer accepts is the earliest of its verified times, and **Key-based signers** below states the attested time of a key-signed bundle. The time evidence of a bundle sits outside the signed bytes, so a party who holds a bundle can change it. A timestamp over a signature cannot predate the signature, so the earliest verified time is the one closest to the signing event. A timestamp added from another authority of the instance is issued after the times the bundle holds, so it moves the earliest time by no more than the difference between the clocks of the authorities. Evidence that is removed and replaced can move the attested time later by no more than the validity period of the certificate, because the certificate must be valid at each verified time.

**Timestamp condition.** Each RFC 3161 timestamp the bundle carries verifies under a timestamp authority of the instance, and no two of them come from one authority. Entries of the trusted root that share a URI, or that carry none, count as one authority. The bundle carries at most one log entry, and it carries none where the instance requires no transparency log. Each timestamp embeds at most one certificate. The registry and the Go consumers check the condition in Podium code over every timestamp and log entry of a bundle before the library verifies the bundle, because the Sigstore libraries differ on a bundle that breaks it. One library reports a single timestamp for each authority whatever its time and passes over a timestamp that does not verify, and another refuses a bundle with such a timestamp. A bundle that meets the condition passes the timestamp checks and the log entry count checks of each library. The limit on embedded certificates exists because the Python library refuses a timestamp whose embedded certificates are not in DER order when it parses a bundle, and a set of one certificate is always in order. `podium attest import` removes the certificates that each timestamp of a bundle embeds (§7.3.5), so a bundle it writes meets the limit whatever the authority. Those certificates lie outside the signature of the timestamp and outside the signed statement, and a verifier takes the authority's certificates from the trusted root, so the timestamp and the bundle verify as before.

**Timestamp authorities.** A trusted root lists each timestamp authority of an instance with its certificate chain, and a verifier takes the authority's certificates from the root. The first certificate of an entry is the authority's own certificate and is no CA certificate, and a trusted root with an entry that breaks this rule is refused where it is loaded. A root can list authorities that were rotated out and whose certificates have expired, and loading such a root succeeds, because a verifier checks an entry's chain at the time of each timestamp it verifies. The Go verifier accepts a timestamp of each authority the root lists. The TypeScript library verifies a timestamp only when its signature is ECDSA, or RSA with SHA-256, and when each certificate of the authority's chain carries a SHA-2 signature. The Go verifier reports the authorities whose chain holds a SHA-1 signature when it loads a root, and it marks each accepted bundle whose timestamp carries an RSA signature with a digest other than SHA-256, so an operator can find an instance whose bundles TypeScript consumers refuse.

**Identity comparison.** Every implementation compares the issuer, the identity, and each binding member in Podium code, on the leaf certificate that its library verified, and passes no identity policy to its library. The Go verifier turns the library's identity policy off, reads the leaf from the bundle's verification content, which is the certificate the library checked the chain and the signature against, and reads the raw extension values of that certificate. It reads neither the library's certificate summary nor the parsed URI list of the certificate, which holds a re-serialized form. The comparison is byte equality between the UTF-8 bytes of the policy value and the bytes read from the certificate. No implementation applies a pattern, a case fold, a Unicode normalization, or a URI normalization.

- *Issuer.* The issuer is the content of the one DER UTF8String that the Issuer (V2) extension holds. A certificate without that extension is refused, including a certificate that carries only the older Issuer extension, `1.3.6.1.4.1.57264.1.1`, which no implementation reads.
- *Identity.* The subject alternative name extension, `2.5.29.17`, holds exactly one general name, and that name is a URI (`uniformResourceIdentifier`) or an email address (`rfc822Name`). The identity is the content of that name. A certificate whose extension holds several names, or a name of another kind such as an OtherName, is refused.
- *Binding members.* Each binding value is the content of the one DER UTF8String that its extension in the table below holds.
- *Malformed values.* A certificate in which an extension of the table occurs twice, or in which the value of such an extension is not exactly one DER UTF8String, is refused, whether or not the signer names that field.

**Certificate fields.** Each value comes from one extension of the leaf certificate, so every implementation reads the same field.

| Value | Fulcio extension | OID |
|:--|:--|:--|
| `issuer` | Issuer (V2) | `1.3.6.1.4.1.57264.1.8` |
| `source_repository` | Source Repository URI | `1.3.6.1.4.1.57264.1.12` |
| Source commit | Source Repository Digest | `1.3.6.1.4.1.57264.1.13` |
| `source_repository_ref` | Source Repository Ref | `1.3.6.1.4.1.57264.1.14` |
| `source_repository_id` | Source Repository Identifier | `1.3.6.1.4.1.57264.1.15` |
| `source_repository_owner` | Source Repository Owner URI | `1.3.6.1.4.1.57264.1.16` |
| `source_repository_owner_id` | Source Repository Owner Identifier | `1.3.6.1.4.1.57264.1.17` |

The `identity` is the URI or email entry of the subject alternative name. The source commit is the attested commit of a bundle whose certificate records one. The Build Signer Digest, `1.3.6.1.4.1.57264.1.10`, names the commit of the workflow that signed, which differs from the caller's commit for a reusable workflow, and no implementation reads it.

**Source binding.** A signer whose `identity` is a URI names a source binding or `any_source: true`. A source binding names one or more of `source_repository`, `source_repository_owner`, `source_repository_id`, and `source_repository_owner_id`, and a certificate must match every member named. A policy with a URI-identity signer that names none of them is refused where it is loaded, and a verifier accepts no bundle whose identity is a URI for such a signer. The binding is required because a shared workflow's identity is issued to every repository that calls it. A signer with an email identity needs no binding. The identifier forms hold the host's stable numeric identifiers. A repository or owner name can be registered again by another party after a rename or a deletion, and an identifier is not assigned twice, so an identifier binding refuses that party where a name binding admits it.

**Ref binding.** A signer with a source binding also names `source_repository_ref`, such as `refs/heads/main`, or `any_ref: true`, and the certificate's source repository ref must equal the named value. The binding is required because the identity of a reusable workflow carries that workflow's own ref, so a caller on any branch of a bound repository obtains the same identity, and the calling branch appears only in the certificate's source repository ref. A policy with a bound signer that names neither member is refused where it is loaded, and a verifier accepts no bundle for such a signer. A run on a tag or on a pull request carries a ref of another form and is refused under a ref binding that names a branch.

**Key-based signers.** A signer can name a public key in place of an issuer and an identity. Such a signer is a key-based signer, and a bundle signed with its key is a key-signed bundle, which carries a public key hint in place of a certificate. A key-signed bundle needs no certificate, no log entry, and no timestamp, so signing contacts no outside service. `cosign attest-blob --key` writes such a bundle from a statement that `podium attest` writes (§7.3.5). A key-based signer serves a private repository whose host has no Sigstore instance of its own and an air-gapped deployment, and its operator distributes and rotates the key.

- *Public key.* A key-based signer names its key in the `public_key` member, a string that holds one PEM block of type `PUBLIC KEY`, which is the DER SubjectPublicKeyInfo encoding of the key in base64, as `cosign generate-key-pair` writes it to `cosign.pub`. White space can surround the block, and the value holds the block's `-----BEGIN` and `-----END` lines once each. A value with a second block, a malformed one included, with other text before or after the block, with a header line inside the block, or with a block that does not decode is refused where the policy is loaded. The accepted algorithm is ECDSA on the P-256 curve with SHA-256 as the digest, and a key of another algorithm or curve, such as an RSA, Ed25519, or P-384 key, is refused where the policy is loaded. A further algorithm is added by a change to this section.
- *Signer members.* A key-based signer names no `issuer`, `identity`, source binding member, `any_source`, `source_repository_ref`, `any_ref`, or `instance`, and a signer that names a public key with one of them is refused where the policy is loaded.
- *Identifier.* The identifier of a key-based signer is the SHA-256 digest of its public key in the DER SubjectPublicKeyInfo encoding, with the curve point in uncompressed form, which is the encoding that cosign and OpenSSL write, written `sha256:<hex>` with 64 lowercase hexadecimal digits. Where a record holds the instance, the issuer, and the identity of a signer, the instance and the issuer of a key-based signer are empty and the identity holds the identifier. This holds for a link key and a stored bundle (**Attestation storage** below), for the served `signer` (§7.2), and for the events of §8.1.
- *Signed-time subject.* `podium attest --signed-time` (§7.3.5) adds one subject to each file it writes, named `.podium/signed-at/<seconds>`, whose `sha256` member holds the layer digest. `<seconds>` is the time at which the command runs, written as the decimal number of seconds since the Unix epoch in one to eleven ASCII digits with no sign and no leading zero, so the value `0` is no signed time.
- *Acceptance.* A verifier accepts a bundle for a key-based signer when all of the following hold. The bundle meets the media type, envelope, and statement conditions of **Acceptance conditions** above, with the signed-time rule of this list in place of the refusal of every subject under `.podium/signed-at/`. Its verification material is a public key hint and no certificate. It carries no log entry. Its DSSE signature verifies over the pre-authentication encoding under the signer's public key.
- *Signed-time rule.* The statement of a key-signed bundle lists at most one subject whose name begins with `.podium/signed-at/`, and that subject is a signed-time subject in the form above. A statement that lists a layer subject, a subject named `.podium/layer` or one whose name begins with `.podium/layer/`, also lists a signed-time subject. A statement that lists two such subjects, one in another form, or a layer subject and no signed-time subject is refused for every signer.
- *Timestamps.* The conditions of **Acceptance conditions** on a certificate, on a verified time, and on timestamps do not apply to a key-signed bundle. A verifier reads no timestamp that the bundle carries, and the registry removes the timestamps before its library verifies the bundle, so a timestamp that does not verify, or one from an authority that no instance lists, changes nothing.
- *Key selection.* The `keyid` member of the DSSE signature and the public key hint of the bundle lie outside the signed bytes, and no verifier reads either to select or to accept a key. A verifier tries a bundle against the public key of each key-based signer of a requirement, whatever hint or `keyid` the bundle carries, so a bundle whose `keyid` or hint names another key verifies under the signer's key, and one that names the signer's key and carries another key's signature does not.
- *Attested time.* The attested time of a key-signed bundle is the `<seconds>` value of its signed-time subject, and a key-signed bundle that lists no signed-time subject has no attested time. A timestamp cannot serve as that time: a key-signed bundle has no certificate whose validity period bounds the time of a timestamp over its signature, and the timestamp lies outside the signed bytes, so a party who holds an old bundle can obtain a new timestamp and put it in place of the old one. The signature covers the signed time, so a party without the key cannot move it. A key signature carries no proof of the time at which it was made, so a policy trusts a key for as long as it lists the key, and no rule accepts the signatures of a removed key on the ground that they predate its removal.
- *Instances.* A key-based signer names no Sigstore instance, and no trusted root enters the verification of a key-signed bundle. A key-based signer accepts no bundle signed under a certificate, so a certificate-signed bundle that lists a signed-time subject stays refused for every signer.

**Refusal reasons.** A verifier that reports why it refused a bundle reports one value of a fixed set. The value names the condition that failed and carries no text from the bundle or from a library error. The values, in order, are:

| Reason | Condition |
|:--|:--|
| `parse` | The bundle fails the §4.7.10 JSON rule or does not parse as a Sigstore bundle, or its leaf certificate does not parse |
| `media_type` | The top-level `mediaType` member, read by exact name, is absent, is not a string, or names no accepted bundle version |
| `payload` | The bundle carries no DSSE envelope of the accepted payload type with exactly one signature, or the payload is no statement of the accepted format |
| `reserved_subject` | The statement lists a subject under `.podium/signed-at/`, other than the one signed-time subject that the signed-time rule of **Key-based signers** admits in a key-signed bundle, or a key-signed statement lists a layer subject and no signed-time subject |
| `timestamp_condition` | The bundle breaks the timestamp condition |
| `time` | The bundle carries no verified time, the leaf certificate is not valid at a verified time, or a verified time falls outside the key validity window of the log that proves the bundle's entry |
| `chain` | The bundle carries no leaf certificate, the leaf does not chain to a certificate authority of the instance, or its extended key usage does not list code signing |
| `certificate_timestamp` | The instance has certificate transparency logs and no signed certificate timestamp of the leaf verifies |
| `log_entry` | The instance requires a transparency log and the bundle carries no log entry with an inclusion proof that verifies, or the entry's `kindVersion` differs from its body, or its body and checkpoint are in no accepted form of **Log entries**, or a key-signed bundle carries a log entry |
| `signature` | The signature does not verify, the library refuses the bundle after every earlier condition held, or a key-based signer is given a bundle whose verification material is a certificate |
| `issuer` | The issuer is absent or malformed, differs from the signer's, or the signer names no issuer |
| `identity` | The subject alternative name is absent, holds another number or kind of names, differs from the signer's identity, or the signer names no identity |
| `source_binding` | A source binding member or the source commit is malformed, a member the signer names is absent or differs, or a signer with a URI identity names no source binding |
| `ref_binding` | The source repository ref is malformed, a ref the signer names is absent or differs, or a bound signer names no ref binding |
| `predicate_type` | The statement's predicate type differs from the type the requirement names |

Where the signers of a policy refuse one bundle for different reasons, the reported reason is the one that comes last in this list.

**Sigstore instances.** A certificate signer names the Sigstore instance whose trusted root verifies its bundles, and a certificate signer that names no instance has the instance `public-good`. A key-based signer names no instance. An instance has a name, a trusted root, and the logs it requires. The registry reads its instances from the `sigstore.instances` key of `registry.yaml` (§13.12).

| Instance | Trusted root | Transparency log | Certificate transparency |
|:--|:--|:--|:--|
| `public-good` | Refreshed from the Sigstore TUF repository, or read from the file that `PODIUM_ATTESTATION_TRUSTED_ROOT_FILE` names | Required | Required |
| `github` | A file that the operator obtains with `gh attestation trusted-root` | None | None |
| An operator-defined name | A file | As configured | As configured |

The registry configures `public-good` in every deployment, and `sigstore.instances` cannot define an instance of that name. The `github` instance is configured when `sigstore.instances` lists it with a trusted root file, and its log requirements are the ones the table states. An operator-defined instance names a trusted root file and states whether it requires a transparency log and certificate transparency logs. A root of the `public-good` instance lists at least one transparency log and at least one certificate transparency log, and a root of that instance that lists none of either kind is refused where it is loaded. An instance name is a label of the configuration that holds it.

**Trusted root files.** A trusted root file holds one Sigstore trusted root, which is a `trusted_root.json` document. `gh attestation trusted-root` writes one trusted root on each line. The line for GitHub's instance lists certificate authorities and timestamp authorities and no logs of either kind, and the operator keeps that line in the file of the `github` instance. A file that holds several trusted roots, one on each line, is refused where it is loaded, because the verifier would otherwise choose the root a bundle verifies against. The registry reads each trusted root file once, at its start, and uses the root it read until it restarts. The digest of a trusted root is the SHA-256 digest of the bytes of its document as read, and the root time of a root read from a file is the time at which the process read the file.

**Trusted root refresh.** For `public-good`, the registry refreshes the trusted root through the TUF client of `sigstore-go`, which starts from the TUF `root.json` that the binary embeds. The refresh runs only on a registry that can verify on the `public-good` instance: one whose trust default, tenant floor, or layer trust policy is above `none` and names a signer of that instance. Ingest verification starts it, at startup or when such a policy first applies, and then it runs every `PODIUM_SIGSTORE_ROOT_REFRESH` (§13.12). A registry that cannot verify on `public-good` makes no request to the TUF repository and creates no directory for it. The registry keeps the TUF metadata and the last verified copy of the root on disk, and the first refresh creates the directory. The refresh is the only network call of attestation verification, and it runs outside the verification path, so it does not delay a start. Until a refresh completes, verification uses the copy on disk or the embedded copy, whichever has the later root time, because both were verified through TUF; a root of unknown time counts as the earlier one, and the copy on disk wins a tie. A refresh that fails leaves the root in use unchanged. The binary embeds the `public-good` trusted root that was current when it was built. An embedded root that predates a log shard refuses the bundles logged in that shard. A refreshed root that fails a load rule of this section counts as a failed refresh, and each failed refresh is logged.

**Refresh deadline.** Each refresh runs under the deadline `PODIUM_SIGSTORE_ROOT_REFRESH_TIMEOUT`, which covers every request of that refresh. A refresh that fails or reaches the deadline is tried again after a delay. The delay starts at 1 minute and doubles after each further failure, up to the refresh interval, and each delay is multiplied by a random factor between 0.5 and 1.5. A successful refresh returns the schedule to the interval, multiplied by a random factor between 0.9 and 1.1 so that replicas started together do not refresh together.

**Maximum age.** When the `public-good` root in use is older than `PODIUM_SIGSTORE_ROOT_MAX_AGE`, verification on `public-good` is refused as a stale root, because a root of that age can list a key that the Sigstore project has since withdrawn. A stale root is no refusal of a bundle. The age of a refreshed copy, in memory or on disk, counts from its last successful refresh. The age of the embedded copy counts from the build date that the release pipeline records in the binary. A binary built from source records no build date, so the age of its embedded copy is unknown and exceeds every limit: such a binary verifies on `public-good` only after a refresh succeeds, or with the limit set to `0`, which removes the limit. The limit applies to the refreshed copy and the embedded copy of the `public-good` root and to no other root. The registry logs a warning at each failed refresh once the root in use is older than half the limit.

**Static root file.** `PODIUM_ATTESTATION_TRUSTED_ROOT_FILE` names a file that holds the trusted root of the `public-good` instance for attestation verification, which serves an air-gapped deployment. When it is set, the registry makes no refresh and uses neither the copy on disk nor the embedded copy. A root read from a file, which is this root and the root of every other instance, has no refresh and no issue time that the registry can read, so it carries no age limit and the operator replaces it. Attestation verification does not read `PODIUM_SIGSTORE_TRUSTED_ROOT_FILE`, which keeps the meaning §6.2 gives it for the §4.7.9 envelope. A deployment can hold the root of a private or staging Sigstore instance in that setting, and reading it as the `public-good` root would verify every signer that names no instance against that instance's certificate authority.

**Start checks.** A registry start loads the trusted root of every configured instance before any ingest. The following abort the start with `config.invalid`, in an error that names the instance and the file or the setting: a trusted root file of a configured instance, or the file that `PODIUM_ATTESTATION_TRUSTED_ROOT_FILE` names, that cannot be read or parsed or that holds several roots; a root with a timestamp authority entry that does not begin with the authority's own certificate; a `public-good` root file that lists no transparency log or no certificate transparency log; a `sigstore.instances` entry that breaks a rule of §13.12; and a `PODIUM_SIGSTORE_ROOT_REFRESH`, `PODIUM_SIGSTORE_ROOT_REFRESH_TIMEOUT`, `PODIUM_SIGSTORE_ROOT_MAX_AGE`, or `PODIUM_ATTESTATION_SIGNED_TIME_ALLOWANCE` value that §13.12 does not admit. The `public-good` root without a file has its copy on disk and its embedded copy and raises no such failure. The start logs the digest and the root time of the root of each instance, and a warning for each timestamp authority whose chain holds a SHA-1 signature. A root past its maximum age is no start failure.

**Layer trust policy.** Each layer carries a trust policy, which ingest verification applies to the content of the layer. The policy is held in the members `trust_mode`, `trust_requirements`, `trust_require_types`, and `trust_layer_root` of the §7.3.1 layer object.

- `trust_mode` is `none`, `warn`, or `require`. An empty value resolves to the stricter of the mode of the tenant trust floor (**Tenant trust floor** below) and `PODIUM_LAYER_TRUST_DEFAULT` (§13.12), in the order `none`, `warn`, `require`, and to `none` when neither sets a mode.
- `trust_requirements` is an array of requirements. A requirement is an object with the members `signers`, an array of signer objects, `predicate_type`, an optional string, `covers_layer`, an optional boolean, and `optional`, an optional boolean. An artifact meets a requirement when an accepted bundle of one of its signers lists a subject with the artifact's name and package digest, and the bundle's `predicateType` equals the requirement's `predicate_type` when the requirement names one. An artifact is verified when it meets every requirement that is not optional.
- One requirement of a policy is the covering requirement, whose signers attest the layer subject and every artifact of the layer. It is the only requirement of a policy that holds one, and the requirement that sets `covers_layer` to true in a policy that holds several. Every other requirement is an additional requirement, which is how a layer requires a build attestation from its signing workflow and a scan attestation from a scanner with an identity of its own.
- An additional requirement that sets `optional` to true is an optional requirement. The registry verifies and links the bundles it accepts, and an artifact that it does not cover is neither dropped nor reported. A layer uses it to serve the bundles of a signer that some consumer policies trust and the layer does not require.
- `trust_require_types` is an array of artifact types. An artifact of a listed type that fails the attestation steps is dropped under `warn` as it is under `require` (**Artifact step** below), so a layer can run `warn` while its hooks and MCP servers require attestation. An artifact is of a listed type when its manifest or its resolved `type` names a listed type, or when a live stored version of its ID in the layer is of a listed type, so a snapshot cannot take an artifact out of per-type enforcement by declaring another type. A resolved mode of `none` runs no attestation step, so the list enforces nothing while the mode resolves to `none`. An empty array, which is the default, lists no type, and the layer object reports it as `null`.
- `trust_layer_root` applies to a `local` layer. It holds the `root` under which the layer's content was signed, and the layer subject expected for the layer is `.podium/layer/<trust_layer_root>`. An empty value, which is the default, expects `.podium/layer`. A `git` layer takes the name of its layer subject from its `root`.

A signer object has the string members `issuer` and `identity`, the string `public_key` of a key-based signer (**Key-based signers** above), the source binding members `source_repository`, `source_repository_owner`, `source_repository_id`, and `source_repository_owner_id`, the boolean `any_source`, the ref binding member `source_repository_ref`, the boolean `any_ref`, and the string `instance`. `instance` names the Sigstore instance of the signer, and an empty value is `public-good`. A requirement object or a signer object that holds a member of another name is refused, so a misspelled member cannot drop a binding or move a signer to `public-good` without an error. A signer whose `instance` is `public-good` and one that names no instance name the same instance: the registry stores the value as given and compares the two as equal.

A requirement states that one of its signers signed a statement of its predicate type over the artifact's bytes. It states nothing about what the statement says, because a verifier does not read `predicate`, so a scan statement that records findings meets a requirement as a statement of a passing result does. A signer that a requirement lists therefore signs only on a passing result: a scanner signs after a scan with no finding above its threshold, and a review signer signs after an approval.

**Requirements file.** A requirements file is a JSON object with the member `trust_requirements`, an array of requirements in the form above, and the optional member `layer_roots`, an object that maps the ID of a layer to its `trust_layer_root`. An object with a member of another name is refused, and the rules of **Policy rules** below that read a requirement or a signer apply to the requirements of the file. `podium layer show <id> --requirements` writes the file for a registered layer (§7.3.1), `podium attest check --requirements` reads it and does not read `layer_roots` (§7.3.5), and the registry reads it for the layers it bootstraps from `PODIUM_LAYER_TRUST_REQUIREMENTS_FILE` (**Trust of bootstrap layers** below).

**Derived source binding.** When a signer of a `git` layer has a URI identity, names no source binding member, does not set `any_source`, and has an identity that begins with the layer's repository URL followed by `/.github/workflows/`, the registry sets the signer's `source_repository` to the layer's repository URL. When that signer also names no `source_repository_ref` and does not set `any_ref`, the registry sets `source_repository_ref` to the part of the identity after its last `@`, when that part is not empty. The registry derives the binding only from a repository URL of the form `https://<host>/<owner>/<repo>`, optionally followed by `.git` or by `/` but not by both, with no user information, port or empty port, query, fragment, or percent-escape, and with a host that does not end with a dot. The host is a sequence of dot-separated labels, each of ASCII letters, digits, and `-` that neither begins nor ends with `-`, so an empty label derives nothing. `<owner>` and `<repo>` hold only ASCII letters, digits, `.`, `_`, and `-`, and neither is `.` or `..`, so a segment with a space or any other character derives nothing. The `.git` suffix is matched in lower case alone, and a repository URL that ends with `.git` in another letter case, such as `.GIT`, derives nothing, so the rule stays a byte comparison. The derived `source_repository` is that URL without the trailing `.git` or `/`, and the identity is compared with it byte for byte. An SSH URL, an scp-like address, a URL that breaks one of these conditions, and a URL of any other form derive nothing, so a signer of such a layer that names no binding is refused by the rules below. A URL whose letter case differs from the name the host records derives a binding that matches no certificate. The registry derives the binding when it validates a policy, and the stored policy holds the derived members, which the layer object reports. A workflow in the layer's own repository can be called from another repository as a reusable workflow, and the derived binding refuses a certificate issued to such a caller. A signer whose workflow lives in another repository names its binding.

**Policy rules.** The registry refuses a trust policy that breaks one of the following rules:

- `trust_mode` is `none`, `warn`, `require`, or the empty value.
- In a policy with several requirements, exactly one requirement sets `covers_layer` to true.
- The covering requirement does not set `optional` to true.
- Each entry of `trust_require_types` names an artifact type the registry knows, which is a §4.1 type or an extension type that a registered type provider (§9.1) supplies, and no entry is listed twice. A policy that lists a type has a requirement, and its `trust_mode` is not `none`.
- A `trust_mode` of `warn` or `require` has a requirement. At the layer endpoints the rule reads the resolved mode, so while `PODIUM_LAYER_TRUST_DEFAULT` or the mode of the tenant trust floor is `warn` or `require`, a registration or an update that leaves a layer with an empty `trust_mode` and no requirement is refused. For a layer declared in `registry.yaml` the rule reads the layer's own `trust_mode`: a declared layer whose empty mode only the default raises is a layer whose policy the default made invalid, which aborts no start, and the start log below names it.
- A requirement has at least one signer.
- A signer names an `issuer` and an `identity`, or it names a `public_key` and none of the other members, as **Key-based signers** above states. A `public_key` holds one PEM block of an ECDSA P-256 key. A signer whose identity is a URI names a source binding member or sets `any_source`, and a signer that names a source binding member names `source_repository_ref` or sets `any_ref`. Each rule applies after the derivation above.
- A signer that sets `any_source` names no source binding member, and a signer that sets `any_ref` names no `source_repository_ref`.
- A certificate signer's `instance` is empty or names an instance the registry configures (§13.12).
- A `git` layer has an empty `trust_layer_root`. A `trust_layer_root` neither begins nor ends with `/`, holds no empty, `.`, or `..` segment, and holds no character that the subject name character rule excludes.

The layer endpoints refuse such a policy with `registry.invalid_argument` (§7.3.1). A layer declared in `registry.yaml` whose policy breaks a rule aborts the registry start with `config.invalid_layer_trust`, in an error that names the layer and the rule (§7.3.1).

**Tenant trust floor.** A tenant carries a trust floor, which the trust policy of each of its layers meets, a user-defined layer included. A floor has a mode, which is `none`, `warn`, `require`, or the empty value that sets no minimum, a list of required artifact types, and a list of admissible signers. An entry of the signer list is an object with the string members `issuer`, `instance`, `source_repository_owner`, `source_repository_owner_id`, `source_repository_ref`, and `identity`, of which `issuer` is required and an empty member is not named. An entry names at most one of `source_repository_owner` and `source_repository_owner_id`, and an entry that names no `instance` has the instance `public-good`. A floor is refused when its mode is another value, when a required type is not an artifact type the registry knows or is listed twice, when it lists a required type and its mode is not `warn` or `require`, because a type list under a lower mode enforces nothing, or when an entry holds a member of another name, names no issuer, names both owner members, or names an instance the registry does not configure (§13.12). An empty floor, which is the default, sets no minimum. A stored floor that breaks one of these rules, such as one whose mode the registry cannot read, is a floor the registry cannot read, and every check that needs it fails closed as for a failed read: the cycle fails before it writes anything, a load of a verified version of the tenant answers `registry.unavailable`, and the layer endpoints refuse the request.

A layer meets the floor of its tenant when each of the following holds:

- The resolved mode of the layer is not below the mode of the floor, in the order `none`, `warn`, `require`. An empty `trust_mode` resolves to at least the mode of the floor, so only an explicit mode can be below it.
- The layer's `trust_require_types` lists every type the floor requires.
- When the floor's signer list is not empty, every signer of every requirement of the layer matches an entry of the list.

A signer matches an entry when each of the following holds:

- The issuers are equal.
- The instances are equal, where an empty instance on either side is `public-good`. An entry therefore admits the signers of one instance, and a tenant that admits signers of another instance lists an entry for it, because an operator-defined instance has a certificate authority of its own, whose configuration decides the issuer and source values its certificates carry.
- Where the entry names `source_repository_owner`, the signer does not set `any_source` and names that `source_repository_owner`, or names a `source_repository` that equals the owner followed by `/` and one path segment, which holds no `/` and is neither `.` nor `..`. `https://github.com/acme-tools/x` therefore does not match the owner `https://github.com/acme`.
- Where the entry names `source_repository_owner_id`, the signer does not set `any_source` and names the same `source_repository_owner_id`.
- Where the entry names `source_repository_ref`, the signer does not set `any_ref` and names the same `source_repository_ref`.
- Where the entry names `identity`, the signer does not set `any_source` and its `identity` equals it. A shared signing workflow is issued the same identity in every repository that calls it, so an `any_source` signer of that identity would admit content of any calling repository.

A key-based signer names no issuer, so it matches no entry, and a layer under a floor whose signer list is not empty cannot name one. Every comparison is byte for byte, and it reads the signer after the derivation of **Derived source binding** above, so a derived `source_repository` can match an entry that names its owner, and a derived binding matches no entry that names an owner identifier. An entry with an owner and no ref admits a signer bound to any branch of any repository of that owner, so a tenant member with branch write access there can register a user-defined layer that serves content no review covered; an entry that names the ref, and the identity of a shared signing workflow, narrows the entry to runs of that workflow on that branch. An entry that names no owner and no owner identifier admits the repositories of every owner whose signers it otherwise matches: an entry that names the identity of a public reusable workflow admits a signer bound to any repository that calls that workflow. Each entry therefore names an owner or an owner identifier. With an empty signer list the owner of a user-defined layer chooses the layer's signers, and the floor then establishes that some signer of the layer's requirements signed the content.

On a multi-tenant registry (§6.3.1) the floor is held in the members `trust_floor_mode`, `trust_floor_require_types`, and `trust_floor_signers` of the §7.3.3 tenant object, which the operator-only tenant endpoints set (§4.7.1), so neither the per-tenant `admin` role nor the owner of a user-defined layer changes a floor. A single-tenant registry rejects every tenant endpoint, and the floor of its `default` org is the deployment setting `PODIUM_LAYER_TRUST_FLOOR_FILE` or the `registry.yaml` key `trust_floor` (§13.12), which the operator of the process sets and the registry reads at each start. A floor setting that does not meet the rules above refuses the start with `config.invalid_layer_trust`, and a multi-tenant registry refuses to start when either setting is set, because each tenant carries its own floor there.

The layer endpoints refuse a registration, and an update that carries a trust policy member, whose policy does not meet the floor of the layer's tenant, with `registry.invalid_argument` and a message that names the rule (§7.3.1). A floor applies at ingest and at serving to a layer registered before the floor was raised, as **Policy that became invalid** and **Served outcome** below state. A declared layer whose policy only the floor makes invalid aborts no start.

**Policy changes.** Changing the trust policy of an admin-defined layer requires the per-tenant `admin` role, and the owner of a user-defined layer changes the policy of that layer, under the §7.3.1 layer write authorization rule. A change records the previous and the new `trust_mode`, `trust_requirements`, `trust_require_types`, and `trust_layer_root` in the layer's §8.1 event, which records any use of `any_source` and `any_ref`. The policy of a layer declared in `registry.yaml` is set in the declaration alone, and the layer endpoints refuse a request that carries a trust policy member for such a layer (§7.3.1). A change applies from the next ingest cycle and refuses no version the registry already stores. It runs the re-evaluation of the layer's links (**Re-evaluation** below). At each start, after the declared and `--layer-path` layers are seeded, the registry logs a warning for each stored layer whose `trust_mode` is empty, whose mode `PODIUM_LAYER_TRUST_DEFAULT` resolves to `warn` or `require`, and that has no requirement, and for each stored layer whose policy does not meet the floor of its tenant, with the rule it breaks.

**Ingest verification.** A §7.3.1 ingest cycle of a layer whose resolved mode is `warn` or `require` runs the attestation steps at fixed points, in this order. The cycle claims the layer, and the re-evaluation of the layer's links runs (**Re-evaluation** below). A cycle of a layer whose resolved policy is invalid is then refused (**Policy that became invalid** below). The cycle reads its snapshot and runs package discovery and the domain walk, and neither walk writes to the store. The layer step runs next, once per cycle. The §4.1 unparseable-manifest rule, the §4.6 no-inheritance rule, and the §4.1 removed-type rule follow in that order, and the artifact step runs for the artifacts they keep. The cycle then writes its attestation record. Lint and the rest of the §7.3.1 cycle come last: domain records, artifacts, links, removals, and the recorded reference. A cycle of a layer that `--layer-path` bootstraps that passed the layer step applies the visibility of its snapshot after its removals (**Visibility of a path-bootstrapped layer** below). A cycle that the layer step refuses under `require` ends at its attestation record, so it writes no domain record and no artifact and removes nothing. A cycle under `none` runs no attestation step and writes no attestation record.

**Snapshot reads.** A cycle reads each file of its snapshot once. The bytes it digests for a package digest and for the layer digest are the bytes it parses, stores, and serves, and the same holds for each `DOMAIN.md`, for `.layer-config`, and for each bundle, whose attestation digest is computed over the bytes the cycle verifies. A `local` source exposes a live directory, so a second read of a path could return other bytes than the ones the layer step covered.

**Layer step.** The layer step reads the covering requirement of the policy, whose signers attest the layer subject and every artifact of the layer. When a certificate signer of the policy names the `public-good` instance and that instance's trusted root is past its maximum age, the step fails with `ingest.attestation_root_stale`. A key-based signer names no instance and raises no such failure. Otherwise:

1. The step reads every bundle file in the attestation directory of the snapshot. More bundle files than `PODIUM_ATTESTATION_MAX_BUNDLES`, or a file of more than `PODIUM_ATTESTATION_MAX_BYTES` bytes, fails the step with `ingest.attestation_invalid` and `details.constraint: "limits"`. A snapshot that holds a package with no subject name fails the step with `ingest.attestation_invalid` and `details.constraint: "subject_name"`, and `details.ids` lists up to 5 of those IDs. A missing directory holds no bundle. A path of the attestation directory that the cycle cannot list as a directory, and an entry whose name ends in `.sigstore.json` that the cycle cannot read as a regular file, such as a directory, a dangling symbolic link, or a link to a directory, fail the step with `ingest.attestation_invalid` and `details.constraint: "unreadable"`, and `details.file` names the entry.
2. The step verifies each bundle against the signers of each requirement by the acceptance conditions above. A bundle that a signer accepts, and whose predicate type equals the requirement's when the requirement names one, is an accepted bundle of that requirement. The step records, for each bundle that no requirement accepts, the refusal reason that comes last among the reasons its signers gave (**Refusal reasons** above).
3. The step computes the snapshot's layer digest and the name of the layer subject: from the layer's `root` for a `git` layer, and from `trust_layer_root` for a `local` layer. Among the accepted bundles of the covering requirement, it selects those that list a subject with that name. When there is none, the step fails with `ingest.attestation_missing`, whose `details.constraint` is `no_bundle` when the directory holds no bundle, `no_accepted_bundle` when the covering requirement accepts none of its bundles, and `no_layer_subject` when the accepted bundles list no subject with that name. For `no_accepted_bundle`, `details.bundles` lists up to 5 bundles, each with its attestation digest and the reason that comes last among the reasons the signers of the covering requirement gave, and, for a bundle whose signature, chain, and time verified under an instance a signer names, that instance and the certificate's `issuer`, `identity`, `source_repository`, `source_repository_owner`, `source_repository_id`, `source_repository_owner_id`, and `source_repository_ref`. It holds no certificate field of any other bundle, because such a bundle can carry a certificate that its sender made. When none of the selected bundles carries the snapshot's layer digest, the step fails with `ingest.attestation_mismatch` and `details.constraint: "layer_digest"`. Its `details` lists up to 20 subjects of each kind: those only in the snapshot (`only_in_snapshot`), those only in the covering requirement's accepted bundles (`only_in_bundles`), and those in both with different digests (`different`), the first 5 of which carry the resolution state and the resolved fields that the registry framed. When no subject differs, `details.subjects_agree` is true, and the difference lies in a layer file.
4. The selected bundles that carry the snapshot's layer digest are the candidates. A candidate passes when its attested time is not earlier than the layer's attestation mark, when, for a key-signed candidate, its attested time is not later than the registry's clock plus `PODIUM_ATTESTATION_SIGNED_TIME_ALLOWANCE` (§13.12), and when it meets step 5. The registry reads its clock once in a cycle for that bound. The layer bundle is the passing candidate with the latest attested time, with the lowest attestation digest breaking a tie, and its attested time is the layer attested time. When no candidate passes, the step reports the failure of the candidate with the latest attested time: `ingest.attestation_stale` with `details.constraint: "signed_time_ahead"` for a signed time later than that bound, whose `details` hold the signed time as `signed_at`, the registry's time as `registry_time`, and the allowance as `allowance`, with `details.constraint: "mark"` for a time earlier than the mark, or with the constraint that step 5 gives. The bound applies in this step alone, which covers `local` layers and the standalone bootstrap. Filesystem-source sync and the consumer procedure keep no mark and apply no bound. A newer bundle for an older commit therefore does not refuse a cycle that also holds a valid bundle.
5. This step applies to a layer whose source provider answers lineage queries (§9.1), which the `git` provider does, and to a candidate whose certificate records a source commit, which is the candidate's attested commit. The cycle sends the provider a lineage query that names the snapshot reference, the layer's recorded attested commit as the base, and the attested commits of the candidates that passed the mark, at most 64 to a query, and a candidate meets the step when its answer is `in_lineage`. The answers `not_in_history` and `not_descendant` are `ingest.attestation_stale` with the answer as `details.constraint`. A commit longer than 128 bytes is `not_in_history` and is not sent. A query that the provider cannot answer fails the cycle with `ingest.source_unreachable`. That failure is no attestation refusal, the cycle writes no attestation record for it unless the Git source reached its fetch deadline (**Attestation record** below), and the next cycle sends the query again.
6. Each artifact of the snapshot's artifact list (§4.7.6) has a subject with its name and its package digest in an accepted bundle of the covering requirement, whatever that bundle's attested time. This is the completeness condition. An artifact without such a subject fails the step with `ingest.attestation_missing` and `details.constraint: "incomplete"`, and `details.artifacts` lists up to 20 of those artifacts by subject name. A signing run of the covering signer lists every artifact of the layer, so a directory in which an artifact has no covering subject is no state that a signing run produced, such as a directory from which a party who serves the tracked ref removed one statement beside the layer bundle.

Under `require`, a layer-step failure refuses the whole cycle with that code and its `details`, which the reingest response carries in its §6.10 envelope. Apart from the attestation record, the cycle stores nothing and removes nothing, and the versions the registry stores keep serving. Under `warn`, the cycle records the failure and continues, and it stores the versions of its snapshot with the outcome `failed` (**Attestation outcome** below), with one exception. An artifact whose type `trust_require_types` lists is treated as failing the artifact step: the cycle stores no version of it, reports it among its rejections with the code and the `details` of the layer step, and removes no stored version of an artifact whose live stored version is of a listed type. A replayed or altered layer state therefore cannot bypass per-type enforcement, whether it changes such an artifact, omits it, or declares another type for its ID.

**Artifact step.** After a passed layer step, and for each artifact that the pre-lint rules keep, the artifact step looks in the accepted bundles of each requirement for a subject whose name and digest equal the artifact's subject name and package digest. The artifact meets the requirement when one does. Otherwise, for a requirement that is not optional, the code is `ingest.attestation_mismatch` with `details.constraint` set to `digest` when an accepted bundle of the requirement lists the artifact's subject name with another digest and `version` when it lists the artifact's ID under another version, and `ingest.attestation_missing` with `details.scope: "artifact"` when no accepted bundle of the requirement lists the ID. `details.requirement` holds the position of the requirement in `trust_requirements`, counted from zero, and the step reports the first requirement in that order that the artifact fails. An optional requirement takes part in the search alone: the cycle links what it finds, and a missing or mismatched subject is neither a failure nor a report. A bundle's attested time plays no part in the artifact step, because a subject binds exact bytes. The completeness condition already places every artifact under the covering requirement, so an artifact fails the step only through an additional requirement, which is decided for each artifact because a second signer can lag behind the covering signer or decline an artifact.

Under `require`, and for an artifact whose type `trust_require_types` lists, an artifact that fails a requirement is dropped and reported among the cycle's rejections with its code and `details`. A dropped artifact that is unchanged from a stored version leaves that version serving, as other drops do. Under `warn` any other artifact that fails a requirement is stored with the outcome `failed`. A dropped artifact is never counted as a lint failure, and the cycle discards the lint diagnostics whose subject is the dropped artifact. It stays in the set that the cycle's lint reads and in the cycle's `server_identifier` index, so a reference to it from another artifact of the cycle resolves. The same holds for an artifact of a listed type that a failed layer step withholds under `warn`. A party who serves the tracked ref can remove the bundle of a second signer from the attestation directory of a signed state, which drops each changed artifact that needs it and leaves each unchanged one at its stored version, the state that a lagging second signer produces. The registry cannot tell the two apart, and `attestation_dropped` and the reingest response report the dropped artifacts. A layer that must apply a signed state whole or not at all uses the covering requirement alone.

**Reported strings.** Every string that a cycle takes from a bundle, a certificate, a statement, or a path of the snapshot and places in an error envelope, an audit event, the attestation record, or a log line is bounded. A string longer than 256 bytes is cut to its first 256 bytes at a character boundary, and the mark `...(<n> bytes, sha256:<hex>)` is appended, where `<n>` is the byte length of the full string and `<hex>` is the first 16 hexadecimal digits of its SHA-256 digest. Each character of the Unicode categories Cc, Cf, Zl, and Zp, and each byte that is not valid UTF-8, is replaced with U+FFFD, in a cut string and in an uncut one. No comparison reads a reported string. The lists of a `details` object have the lengths this section states, and the cycle bounds the object as a whole: while its JSON encoding, with `<`, `>`, and `&` escaped as `\u003c`, `\u003e`, and `\u0026`, is 32 KiB or longer, the cycle drops the last entry of its longest list and sets `details.truncated` to true, so the `attestation_details` of a layer stays below 32 KiB in every encoding a reader applies. The stored and served encoding leaves those three characters unescaped. `podium layer show` and `podium layer list` write each control character of the layer objects they print as a `\u` escape.

**Attestation mark.** A cycle that passes the layer step sets the layer's attestation mark to the layer attested time and records the attested commit of the layer bundle. A layer bundle whose certificate records no source commit leaves the recorded commit as it is. The layer subject and the mark refuse a replayed or altered layer state: a snapshot of an older signed commit carries layer subjects older than the mark, a snapshot that omits, adds, or alters a package has a layer digest that no accepted bundle carries, a snapshot of another `root` carries a layer subject of another name, and a re-run of an old signing run signs an older commit whose attested commit does not descend from the recorded one. Commit descent applies where the certificate records the source commit and the source answers lineage queries. A layer whose signer has an email identity, a layer whose covering signer is a key-based signer, and a `local` layer rely on the mark alone. A key holder who signs an older layer state again produces a newer signed time, and the layer accepts it.

**Attestation record.** The attestation record of a layer is the set of layer members `attestation_mark`, `attested_commit`, `attestation_status`, `attestation_details`, `attestation_dropped`, and `attestation_checked_at` (§7.3.1). A cycle under `warn` or `require` writes the record once, in one store write, after the layer step and the artifact step and before it writes any domain record, artifact, removal, or reference. For a layer that `--layer-path` bootstraps, the same write carries the visibility members of the row (**Visibility of a path-bootstrapped layer** below).

- A cycle that passed the layer step writes the mark, the attested commit when the layer bundle records one, the status `ok`, and empty details.
- A cycle whose layer step failed writes the failure's code as the status and its `details` object, and leaves the mark and the commit as they are, under `require` and under `warn`.
- A cycle that is refused for an invalid policy writes the record at that refusal, with `ingest.attestation_policy_invalid` as the status, and leaves the mark and the commit as they are.
- A cycle whose Git source call reaches the deadline of `PODIUM_GIT_FETCH_TIMEOUT` (§7.3.1 *Git fetch*), in its snapshot or in its lineage query, writes the record at that failure, with `ingest.source_unreachable` as the status and the failure's `details` object, and leaves the mark and the commit as they are. It is the only source failure that the record holds.
- Every such write sets `attestation_checked_at` from the registry's clock and sets `attestation_dropped` to the number of artifacts the artifact step dropped in the cycle, which includes the artifacts of a listed type that a failed layer step withholds under `warn` and is zero for a refused cycle.

A cycle that fails for another reason before this point writes no record. The write applies only while the cycle's claim is the latest (§7.3.1). A write that sets the mark or the commit applies, in addition, only while the stored mark and the stored commit equal the values the cycle read when it claimed the layer, so the mark and the commit move forward only, under every order in which replicas claim the layer, fail, and hand a claim back. A cycle whose write does not apply stops there, as a superseded cycle stops at a §7.3.1 check. The record write is a store write in the sense of §7.3.1, so a cycle that made it keeps its claim when it fails afterwards. The mark and the commit are therefore stored before the cycle stores or removes any artifact: a cycle that passes the layer step and then ends with an `ingest.lint_failed` envelope has already moved the mark, and a later replay of the previous signed state is refused.

The store keeps the record out of the value that a write of the layer row carries. A layer write keeps the record as the stored row holds it, of a live row and of a soft-deleted one, whatever the caller passes. The record write of a cycle, the mark reset, and the §13.4 migration copy set it, and no other operation does. A registry start, `update`, `reorder`, `register` under an existing ID, `unregister`, and `restore` therefore leave the mark and the commit in force, and a §8.4 purge removes the row with its record. A layer whose source changed through a declaration, an update, or a re-registration keeps the mark and the commit of the earlier source, and where the new source does not continue that history, the operator resets the mark.

**Mark reset.** A legitimate rollback is a new commit on the signed branch, which the signing workflow attests with a new attested time, so it passes. An administrator who must ingest an older signed state runs `podium layer reingest <id> --reset-attestation-mark`, which clears the mark and the recorded commit and records `layer.attestation_mark_reset` (§8.1). With `--to-commit <sha>`, the reset clears the mark and sets the recorded commit to that commit, so the next cycle accepts only a layer subject whose attested commit equals it or descends from it. The reset requires the §7.3.1 layer write authorization of a reingest. The registry applies the reset in the store write that claims the layer for that reingest, so the reset supersedes a cycle in flight before it can write a mark, and the reingest cycle reads the reset values. The claim with the reset is a store write, so the reingest keeps its claim whatever its cycle's failure. A reingest that is refused before it claims the layer, such as one a freeze window blocks, applies no reset. `--to-commit` is refused with `registry.invalid_argument` for a layer whose source provider answers no lineage query, for a value longer than 128 bytes, for a value that is not a full hexadecimal commit name, and without `--reset-attestation-mark`. A force-push that rewrites the signed branch needs a reset with `--to-commit` naming the new tip once the signing workflow has run on it. A reset without `--to-commit` accepts any signed state on the next cycle, and so does a layer's first ingest.

**Policy that became invalid.** The registration rules cannot refuse a layer that already exists when an operator raises `PODIUM_LAYER_TRUST_DEFAULT` or the tenant trust floor or removes a Sigstore instance. Each ingest cycle of such a layer is refused with `ingest.attestation_policy_invalid`, whose `details.constraint` is `no_requirements` for a resolved mode above `none` with no requirement, `unknown_instance` for a signer whose instance the registry does not configure, `below_floor` for an explicit mode below the mode of the floor, `missing_required_type` for a `trust_require_types` that omits a type the floor requires, and `signer_outside_floor` for a signer that matches no entry of the floor's signer list. The floor constraints apply in every mode, so a layer whose explicit mode `none` is below the floor is refused as well. A stored policy that breaks another policy rule, including a `trust_mode` that is none of `none`, `warn`, `require`, and the empty value, such as `REQUIRE` or ` require`, is refused with the constraint `policy_rule`, so a mode the registry cannot read never skips the attestation steps. Stored versions keep serving, and the cycle stores and removes nothing apart from its attestation record.

**Startup ingest.** A start ingests each `local` layer that the configuration declares or that `--layer-path` names, and that ingest is a cycle like any other that runs against the kept record. An invalid policy and a layer-step failure under `require` refuse it as they refuse any cycle: the cycle writes the refusal to the layer's attestation record, the registry logs the layer, the code, and the constraint, the versions the store holds stay served, and the start continues with the next layer, so the registry listens and the mark reset can run. Every other failure of a startup ingest aborts the start, as it does without a trust policy. A trusted root past its maximum age is no start failure. A refused startup ingest of a layer that `--layer-path` bootstraps leaves the visibility of the row at the meet of its baseline and the directory visibility, which is no wider than the start write left it (**Visibility of a path-bootstrapped layer** below).

**Trust of bootstrap layers.** A layer that `--layer-path` or `PODIUM_LAYER_PATH` bootstraps carries no signers of its own. When `PODIUM_LAYER_TRUST_REQUIREMENTS_FILE` (§13.12) names a requirements file, each bootstrap layer carries the file's requirements and the `trust_layer_root` that `layer_roots` names for its ID, empty when it names none, which expects the layer subject `.podium/layer`. A file that the registry cannot read, that is not valid JSON in the form of **Requirements file** above, whose requirements break a policy rule, or whose `layer_roots` holds a value that is no valid `trust_layer_root` refuses the start with `config.invalid_layer_trust`. Without the file, a bootstrap layer keeps the policy it stores, and a bootstrap layer whose resolved mode is above `none` with no requirement refuses the start with `config.invalid_layer_trust`.

**Visibility of a path-bootstrapped layer.** A layer that `--layer-path` or `PODIUM_LAYER_PATH` bootstraps (§13.10) takes its visibility from the `.layer-config` file of its directory (§13.11.1). A visibility that took effect before the layer step would let a party who delivers the directory replace the file and open the stored versions of a restricted layer to every caller, and a visibility that waited for the layer step in every case would serve new content under an earlier, wider visibility after an operator narrowed the file. Under `warn` and `require` a change that admits fewer callers therefore applies at once, and a change that admits more callers waits for a cycle that passes the layer step. The rules use the §4.6 order and meet and these terms:

- The *directory visibility* of a snapshot, or of the directory as a start reads it, is the visibility that its `.layer-config` declares, or the deployment default (`PODIUM_DEFAULT_LAYER_VISIBILITY`, §13.12) where the file is absent or its `visibility` block is empty. A cycle parses it from the bytes it reads for the layer digest, and a `.layer-config` that is not a regular file is absent, as it is for the layer digest. A file that does not parse, or whose visibility breaks the §4.6 entry rule, refuses a start with `config.invalid` in every mode, and a cycle reads it as a visibility that admits no caller.
- The layer row carries `visibility_source` and `visibility_pending` (§7.3.1). `visibility_source` is `declared` or `default`, and it records whether the visibility of the row was last set from a declaration or from the deployment default. `visibility_pending` holds a directory visibility that a start or a cycle read and did not apply in full. Both members are absent on every other layer, and `visibility_pending` is absent when nothing is pending.
- The *baseline* of a row is the current deployment default when `visibility_source` is `default`, and the stored visibility of the row otherwise. A row that an earlier release stored carries no `visibility_source`, and its baseline is its stored visibility.

For such a layer whose resolved trust mode is `warn` or `require`:

- **Start write.** Where the store holds a row for the layer, live or soft-deleted, the start write sets its visibility to the meet of the baseline and the directory visibility that the start read. A narrower file therefore takes effect before the startup ingest stores anything, and a wider one changes nothing at this point. A change of the deployment default applies at this write in either direction on a row whose `visibility_source` is `default`, because it replaces the baseline. On any other row the default enters only as the directory visibility of a file that declares none, so a narrower default applies through the meet and a wider one changes nothing. The start write changes the visibility members only while they hold the values it read, and it reads the row again and recomputes when another writer changed them in between, so a narrowing that a cycle of another replica wrote is not undone. Where the store holds no row, the start write creates it with no visibility field set, which §4.6 reports as visible to no caller that the registry resolves to a subject, sets `visibility_source` to `default`, and writes the directory visibility to `visibility_pending`.
- **Passed layer step.** A cycle that passed the layer step applies the directory visibility of its snapshot in two writes. Its attestation record write, which precedes every artifact write of the cycle, sets the visibility of the row to the meet of the baseline and that directory visibility, so no new version is served more widely than the signed file allows. After the cycle has stored its artifacts and applied its removals, a second write sets the visibility to the directory visibility itself, and sets `visibility_source` to `default` where the file is absent or declares none and to `declared` otherwise. The second write applies only while the claim of the cycle is the latest (§7.3.1), and only while the stored mark and the stored commit are the values that the cycle's record write stored. A superseded cycle that passed on an older signed state with a wider file therefore cannot widen a row that a newer cycle has narrowed, and a signed state that removes an artifact and widens the file widens the layer only after the removal. A cycle that fails between the two writes leaves the meet in force and the wider value in `visibility_pending`, and the next cycle that passes completes it. An absent file is verified as well, because the layer digest lists the file only when it is present.
- **Failed layer step.** A cycle that writes its attestation record after a failed layer step sets the visibility of the row to the meet of the baseline and the directory visibility of its snapshot in that write, and leaves `visibility_source` as it is. Under `warn` the write precedes the artifact writes of the cycle, so content the cycle stores is served no more widely than the file of that snapshot allows. An unsigned change cannot widen the visibility, because the meet is within the baseline.
- **Row created by a start.** The startup ingest that follows the start write which created the row, when its layer step fails, sets the visibility to the meet of the deployment default and the directory visibility, and sets `visibility_source` to `default` where the file declares none and to `declared` otherwise, so a later unsigned file cannot widen the layer beyond that meet. Under `warn` the content of such a layer is visible to the callers that both the deployment default and the file admit. Under `require` the cycle stores nothing, so a first start under `require` whose layer step fails leaves a layer that holds no version.
- **Mode `none`.** The start writes the directory visibility to the row and sets `visibility_source` from the file, and a cycle under `none` applies nothing, so in that mode a changed file takes effect at the next start in either direction. A layer that moves from `none` to `warn` or `require` starts from the stored visibility under the rules above.
- **Updates.** An `update` of the visibility members through the layer endpoints (§7.3.1) applies as on any other layer, and one that changes the visibility sets `visibility_source` to `declared` and clears a `visibility_pending` equal to the visibility it stores. The next start, and the next cycle under `warn` or `require`, applies the meet of the updated visibility and the directory visibility, so an update that admits callers the file does not admit is narrowed back to the file. An operator who widens the visibility of a layer whose cycles do not pass the layer step edits `.layer-config` to the wider visibility and then runs the update with the same value: the update supplies the operator's decision that an unsigned file cannot, and the meet then keeps it. The next cycle that passes the layer step replaces it with the signed value, and so does a cycle that passes over the signed state already applied, such as the startup ingest of a restart: a narrowing made through an update lasts until the next passed cycle. A durable narrowing is made in `.layer-config`, where an unsigned file that admits fewer callers applies at once and is kept by every later cycle. A row whose `visibility_source` is `default` takes its baseline from the deployment default, which the last signed state applied, so an unsigned file that narrows it applies, and removing that file returns the row to the default without a signature; the row is never wider than the default.
- **Writes that keep the visibility.** A `reorder`, and an `update` that carries no visibility member, write rows that their handler read earlier, so the store keeps the stored visibility, `visibility_source`, and `visibility_pending` on those writes, as it keeps the attestation record (§7.3.1). An `update` that carries a visibility member writes the visibility members only while they hold the values its handler read, and otherwise applies its members to the fresh row (§7.3.1). A cycle's narrowing that lands between the handler's read and its write therefore stays in force.
- **Pending change.** Where the visibility of the row after a start write or a cycle's write differs from the directory visibility that the step read, the write stores that directory visibility in `visibility_pending`, and it clears the member otherwise. `podium layer show` prints it (§7.3.1).
- **Event.** A start write or a cycle that changes the visibility, `visibility_source`, or `visibility_pending` of the row records `layer.config_changed` (§8.1) with the earlier and the new values and the cause, which is `start` or `cycle`. The event of a cycle reaches the §7.6 change-event stream on the terms of an `update` that changes the layer's visibility. A step that changes nothing records nothing.

A registry in public mode, and one with no identity provider, shows every layer to every caller whatever its visibility (§4.6), so these rules change nothing that a caller observes there. A declared layer takes its visibility from the registry config and a registered layer from its request, and neither reads `.layer-config`, so these rules do not apply to them.

**Attestation outcome.** Each stored version carries the result of the last evaluation of its bytes against the layer trust policy, in the members `attestation_outcome`, `attestation_failure`, and `attestation_evaluated_at` of its stored row. The outcome is `verified`, `failed`, or `not_evaluated`. `attestation_failure` is present on a `failed` version. It holds `code`, `scope`, which is `layer` or `artifact`, `constraint` where the code carries one, and, for the scope `artifact`, `requirement`, which is the position of the failed requirement in `trust_requirements` counted from zero. A link states that one requirement accepts one bundle (**Verified links** below), and the outcome states whether the version met the policy as a whole, so a version with a `verified` link can hold the outcome `failed`. A cycle sets the members as follows:

- A cycle that passed the layer step sets `verified` on each version it stores and on each version it classifies as unchanged when the artifact meets every requirement that is not optional, and `failed` with the code and the constraint of the artifact step, the scope `artifact`, and the requirement otherwise.
- An artifact that the artifact step drops, under `require` or because `trust_require_types` lists its type, stores no version. A stored version from which the dropped artifact is unchanged is set to `failed` with the same members, because the cycle evaluated its bytes.
- A cycle under `warn` whose layer step failed sets `failed`, with the code and the constraint of the layer step and the scope `layer`, on each version it stores. A version it classifies as unchanged keeps its outcome, because the cycle evaluated none of its subjects, and so does a stored version from which an artifact of a listed type that the cycle withholds is unchanged.
- A refused cycle writes no outcome.
- A cycle under `none` sets `not_evaluated` on each version it stores or classifies as unchanged.

The cycle writes the members of an unchanged version only when the outcome or its failure differs from the stored one, and each write that changes them sets `attestation_evaluated_at` from the registry's clock. A version stored before the registry kept outcomes, and a version of a layer that never ran under `warn` or `require`, is `not_evaluated`. A policy change rewrites no outcome apart from the downgrade of **Re-evaluation** below, the next cycle that passes the layer step evaluates every version still in the tree, and a version that is no longer in the tree keeps its last outcome. Raising a layer's mode refuses no stored version: each stored version keeps serving with its outcome, and a consumer whose own policy requires an attestation refuses an unattested version.

**Served outcome.** While the resolved policy of a layer is invalid by the rules of **Policy that became invalid** above, applied to the layer's stored policy, the trust default, the floor of the layer's tenant, and the configured instances at the time of the read, which for a single-tenant registry is the floor setting of the running process, the registry serves each version of the layer whose stored outcome is `verified` as `failed`, with the code `ingest.attestation_policy_invalid`, the constraint of the rule that fails, and the scope `layer`. The decision reads no attestation record and waits for no cycle, so it takes effect when the policy becomes invalid and ends when the policy is repaired, and it changes no stored outcome.

**Attestation storage.** The registry stores each bundle that it links once per tenant and attestation digest, as the exact bytes the cycle verified. With the bytes it records the layer whose cycle first stored the bundle, the snapshot reference of that cycle, the statement's predicate type, the instance under which the bundle's signature, certificate chain, and time verified, the certificate's issuer, identity, source repository, source repository owner, and source repository ref, the log index where the instance keeps a transparency log, the attested time, and the time of the write. For a key-signed bundle the instance, the issuer, and the source repository members are empty, the identity holds the identifier of the key-based signer that accepted it, the log index is absent, and the attested time is empty when the bundle has none. A link joins one stored version to one stored bundle under a key of predicate type and signer, where the signer is the instance under which the bundle verified together with the issuer and the identity of its certificate, or, for a key-signed bundle, the empty instance and issuer with the identifier of the key. Two keys that sign one predicate type therefore have separate links, which a key rotation with an overlap needs. A version holds one link for each key and at most 16 links, which is the number of references a consumer accepts. A link carries the verdict `verified` or `unverified`, and a `verified` link carries the policy key under which the registry last verified it (**Re-evaluation** below). The verdict is the one the registry recorded when it linked or last re-evaluated the link, and the attestation outcome is authoritative for the version: while the policy of a layer is invalid, a link keeps its recorded verdict beside the served outcome `failed`. Stored bundle bytes count toward the tenant's storage usage (§4.7.8). A §8.4 purge of a version, which includes the purge that completes a §8.5 erasure, deletes the links of the version, and the purge then deletes each bundle that no version links, in the same store transaction as the removal of the version. A link that a cycle writes keeps the bundle it references from that deletion. A bundle that several artifacts share keeps listing the subject of an erased artifact until no version links it.

**Verified links.** Under `warn` and `require` a cycle links only bundles that a requirement accepts, an optional requirement included, so the key of every link comes from a verified certificate. A bundle that no requirement accepts is reported in the cycle's audit event and is not stored, and a cycle that the layer step refuses links nothing. For each version that the cycle stores or classifies as unchanged and does not drop, and for each requirement in order, the cycle reads the accepted bundles of the requirement that list the version's subject name with its package digest. A stored `verified` link is kept, so an unchanged artifact keeps its bundle across signing runs and a consumer fetches no new bundle for it after each merge. For a key that holds no `verified` link, the cycle links the bundle of that key with the latest attested time, and the lowest attestation digest breaks a tie. A rule of this section that chooses among bundles by attested time places a bundle with no attested time after every bundle that has one, with the lowest attestation digest first among them. Verified links fill the limit in requirement order, within a requirement in descending order of attested time and then in ascending order of attestation digest, and an `unverified` link of the version is kept while the limit leaves room. A version that is no longer in the tree keeps its links. A re-attested layer therefore attaches attestations to the versions it ingested before it adopted a trust policy.

The cycle writes the links of its versions, the bundles they reference, and the outcomes of the versions it stores and of those it classifies as unchanged in one store write, after it stores its artifacts and before it applies its removals. A version the cycle stores, or restores from a soft-deleted row, holds only the links this write gives it, which can be none, and it holds the outcome `not_evaluated` until the write applies. The write applies only while the cycle's claim is the latest (§7.3.1) and while the trust policy that the layer stores, its `trust_mode`, `trust_requirements`, `trust_require_types`, and `trust_layer_root`, equals the policy the cycle read at its claim. A cycle whose write does not apply for either reason stops there as a superseded cycle, so a cycle in flight across a policy change writes no link and no outcome under the earlier policy.

**Unverified links.** Under `none`, a cycle whose snapshot holds an attestation directory sets the links of every version it stores or classifies as unchanged to the bundles of the directory that list the version's subject name with its package digest and that meet, under one of the configured instances, the acceptance conditions other than the identity comparison and the bindings. Each such link is `unverified`. A directory that holds more bundle files than `PODIUM_ATTESTATION_MAX_BUNDLES` changes no link in that cycle, and a file of more than `PODIUM_ATTESTATION_MAX_BYTES` bytes is not linked. Where several bundles share a key, the one with the latest attested time is linked, and the lowest attestation digest breaks a tie. Where the keys exceed the limit, the links go to the bundles with the latest attested times. The signature and chain check binds the issuer and the identity of a link key to a certificate that an instance issued, so a bundle with a certificate its sender made is not linked. A key-signed bundle meets the conditions under no instance, and no policy names a key under `none`, so a cycle under `none` links no key-signed bundle. A party who can write the tracked ref of a layer under `none` controls its content already, and it can fill the limit with bundles under identities of its own.

**Policy key.** The policy key of a layer whose resolved mode is `warn` or `require` is the SHA-256 digest of a JSON document that holds the layer's stored `trust_requirements` and, for each instance that a certificate signer in them names, the instance's name, whether the instance requires a transparency log and a certificate transparency log, and the root digest of the instance's root record. The policy key of a layer whose resolved mode is `none` is empty. The key is not served.

**Root record.** The store holds one root record for each Sigstore instance, which holds the digest and the root time of the trusted root that re-evaluation runs under. A registry process replaces the record of an instance when the instance has no record, or when the root that the process uses has another digest and a later root time than the record. The replacement is one conditional store write on the record it replaces, and it depends on no ingest claim. A process holds the recorded root of an instance when the digest of its root equals the recorded one and the root is not past its maximum age, and it is behind the record otherwise. Every process takes the digest for the policy key from the record, so processes that share a store compute one key for a layer while their roots differ between two refreshes or during the rollout of a root file. A process whose root is older and whose root time is later takes the record, such as a process that still reads the previous root file and restarts during a rollout, and a process with the newer root takes the record back when its root time passes the recorded one.

**Re-evaluation.** A re-evaluation of a layer runs in each ingest cycle of the layer after the cycle claims it, when a register or an update through the layer endpoints changes the layer's trust policy (§7.3.1), and at each registry start for every stored layer of every tenant, after the start seeds the declared and bootstrap layers and loads the trusted roots, so a policy that a declaration, `PODIUM_LAYER_TRUST_DEFAULT`, the floor setting of a single-tenant registry, or a replaced trusted root changed between two starts is re-evaluated before the registry serves, and a start that cannot complete that re-evaluation aborts (§13.10). A tenant floor update through the §7.3.3 tenant endpoints that changes the floor runs a re-evaluation of every live layer of the tenant, because the floor decides the mode an empty `trust_mode` resolves to. A register or an update that changes the policy also requests an ingest cycle of the layer, where the registry runs ingest, so the versions still in the tree are evaluated under the new policy. A process keeps at most one such requested cycle of a layer waiting, and it waits for the requested cycles at shutdown within the shutdown deadline. It does not run while the layer's resolved policy is invalid. The process first replaces the root records it is ahead of, for the instances that the policy names. It then selects the layer's `verified` links whose recorded key differs from the layer's current policy key, and under `none` every `verified` link. A re-evaluation that follows no change of policy or root record selects no link and reads no stored bundle. For the selected links:

- A process that holds the recorded root of every instance that the policy names verifies the stored bytes of each distinct selected bundle once against the current policy. It records the current key on each link whose bundle a requirement accepts, and it changes a link to `unverified` when no requirement accepts its bundle. The check reads the stored bundle, so it applies every member of the current policy, including a ref binding that was tightened.
- A process that is behind the record of one of those instances changes a link to `unverified` only when no requirement has a signer whose issuer, identity, source binding, and ref binding the bundle's certificate matches and whose predicate type, where the requirement names one, equals the bundle's. It leaves every other selected link with its recorded key, so a process that holds the recorded roots verifies it later, and it downgrades no link because a chain, a log entry, or a time fails under its older root.
- A link of a key-signed bundle, whose instance is empty, is verified in full against the key-based signers of the current policy by every process, including a process that is behind a root record, because no trusted root enters the verification of a key-signed bundle.
- Under `none`, the re-evaluation changes each selected link to `unverified` and sets the outcome of every version of the layer to `not_evaluated`. A layer that returns to `warn` or `require` links verified bundles again through its next cycle that passes the layer step.

A re-evaluation that changes a link of a version to `unverified` sets a `verified` outcome of that version to `failed`, with the code `ingest.attestation_missing`, the scope `artifact`, the constraint `link_downgraded`, and as `requirement` the position of the first requirement that is not optional and that accepts the bundle of none of the version's remaining `verified` links. It leaves the outcome where every requirement that is not optional still accepts the bundle of one of those links, so a downgraded link of an optional requirement changes no outcome. A version with a downgraded link keeps serving, and a version that is still in the tree gains a `verified` link when the layer is attested under the new policy. A link that a cycle writes as `verified` records the key of the policy that the cycle read at its claim, and an empty key when the process is behind a root record, so the next re-evaluation by a process that holds the recorded roots selects the link.

A re-evaluation that cannot read the stored bundle of a link it needs, other than a bundle the store no longer holds, fails and writes nothing, so no read failure keeps an outcome `verified`; a cycle whose re-evaluation fails fails outside the attestation steps, and the next cycle or start runs it again. The re-evaluation writes of a cycle apply only while the cycle's claim is the latest, and they are store writes in the sense of §7.3.1, so a cycle that changed a link keeps its claim when it fails afterwards. A re-evaluation that a policy change or a start runs holds no claim, and each of its writes applies to a link only while the link holds the bundle, the verdict, and the recorded key that the re-evaluation read, so a re-evaluation under an earlier policy cannot return a link that a later one downgraded to `verified`. The event names only the links whose update applied. A re-evaluation runs whether or not the cycle later stores anything, so the links of a removed signer stop reporting `verified` while every cycle is refused for lack of a new bundle. It records `layer.attestation_links_downgraded` (§8.1) when it changes a link to `unverified`, and it makes no network call.

**Limits of re-evaluation.** A re-evaluation changes a link only when no requirement accepts its bundle, and it changes an outcome only when it downgrades a link. A policy change that adds a requirement, or that moves acceptance of a bundle from one signer of a requirement to another, leaves the stored outcome `verified` until a cycle that passes the layer step evaluates the version again, which the ingest cycle that a policy change requests does for each version still in the tree. A version that is no longer in the tree keeps its last outcome, as raising a mode leaves stored versions serving.

**Consumer trust policy.** The consumer trust policy is configuration of a consumer: the MCP server, `podium sync`, `podium verify`, and the language SDKs. The registry neither supplies nor reads it. It is held in policy files. A policy file is a JSON text that is valid UTF-8 and carries no byte order mark. Its top-level value is an object with the members `version`, the number `1`, `instances`, an optional array of instance objects, and `rules`, an array of rule objects. Member names are compared byte for byte, and an object of the file that holds a member of another name, or one member twice, is refused, so a misspelled member cannot drop a rule or a binding without an error.

- *Rules.* A rule object has the members `ids`, a non-empty array of ID patterns, `mode`, an optional string that is `none`, `warn`, or `require`, and `requirements`, an optional array of requirements in the form of **Layer trust policy** above. A consumer reads the `signers` and the `predicate_type` of a requirement, and it does not read `covers_layer` or `optional`. A rule whose `mode` is `warn` or `require` holds a requirement, and each requirement holds a signer. Each signer meets the signer rules of **Policy rules** above. A consumer derives no source binding, and a key-based signer names no `instance`.
- *Patterns.* An ID pattern is a non-empty sequence of segments separated by `/`. The segment `*` matches one ID segment, the segment `**` matches zero or more ID segments, and every other segment matches the ID segment that equals it byte for byte. A pattern with an empty segment, or with a segment that holds `*` beside another character, is refused. A segment other than `*` and `**` that no well-formed requested ID can hold is refused as well: a `.` or `..` segment, a segment that begins with `.`, and a segment that breaks the well-formed rule below, which includes a segment that holds `@`. A pattern therefore carries no partial-segment wildcard and no alternation, and `finance/**` matches `finance` and every ID below it.
- *Matching.* The rules of a file are evaluated in file order, and the first rule with a pattern that matches the requested ID applies. The ID matched is the requested ID of **Request binding** below and never an ID that a registry served. The order of the rules decides which rule an ID resolves to and nothing else.
- *Instances.* An instance object has the members `name`, `trusted_root_file`, `transparency_log`, and `certificate_transparency`. The name follows the §13.12 instance name rule, and the name `public-good` is refused, because that instance is built in. A relative `trusted_root_file` resolves against the directory of the policy file that lists it. `transparency_log` and `certificate_transparency` are `required` or `none`. An instance named `github` has neither kind of log and states each member as `none` or omits it. Every other instance states `transparency_log`, and an omitted `certificate_transparency` is `none`. An instance name is scoped to the file that lists it: the `instance` of a signer resolves among the instances of its own file and the built-in `public-good`, so two files can each list `github` with a different root, and each rule verifies under the root of its own file. A signer whose `instance` names neither is refused. A trusted root file follows **Trusted root files** and **Timestamp authorities** above.

**Policy sources.** A consumer reads its policy from every source that sets one, and every source contributes. No source replaces another. A source names policy files, sets a default mode, or does both. A *user source* is a source that the user of the consumer controls: the user's own `sync.yaml`, the machine-wide `sync.yaml`, an argument that an application passes to an SDK client, and the environment of a `podium sync` or SDK process. A *repository source* is a source that a repository can set: a `sync.yaml` or `sync.local.yaml` inside a workspace, and every flag, configuration file, and environment variable of the MCP server, which harnesses read from project files that a repository commits. §6.2, §7.5.2, and §7.6.3 name the settings of each consumer. The sources combine as follows.

- *Files.* Every policy file that a source names applies, and each file resolves the requested ID to its first matching rule.
- *Default mode.* The default mode is the strictest mode that a source sets, in the order `none`, `warn`, `require`, and `none` when no source sets one. A rule that omits `mode` takes the default mode.
- *Floor.* The user default mode is the strictest mode that a user source sets. A rule of a file that a repository source names takes the stricter of its own mode and the user default mode. A rule of a file that a user source names keeps its own mode, so a user's file can hold a `none` rule beside a user default of `require`.
- *Mode of an ID.* An ID takes the strictest of the modes of the rules that it matched, one in each file, and the default mode when it matched no rule. Under `require` the record meets the requirements of every matched rule whose mode is `require`. The consumer reports the failures of every matched rule whose mode is `warn` as warnings, under `warn` and under `require` alike, so a `require` rule of one source tightens the outcome and does not replace the check of a `warn` rule of another source. An ID whose mode is above `none` and whose rules of that mode hold no requirement has no trusted signer, which **Attestation check** below reports.
- *User mode.* The user mode of an ID is the mode that the user sources alone give it: the strictest of the modes of the first matching rule of each file that a user source names, where a rule that omits `mode` takes the user default mode, and the user default mode when no rule of such a file matches. When the user mode is `require`, the rules the record meets include a matched rule of a user-source file whose mode is `require` and that holds a requirement. When no matched rule of a user-source file is such a rule, the record is refused with `materialize.attestation_untrusted` and `details.constraint: "user_rule"`. Under a user mode of `warn`, the same case is reported as a warning. A requirement of a repository-source file therefore tightens a user's `require` and never meets it alone.
- *Rule of an ID.* The rule of an ID is the set of rules that it matched, one in each file. Two IDs resolve to one rule when they match the same rule in each file, and the IDs that match no rule in any file resolve to one rule, the default.

The order of the sources follows who can write them rather than the §7.5.2 order, in which a workspace `sync.yaml` overrides the user's file, because every party who can push to a repository writes its workspace files. A repository source can make the policy of an ID stricter. It cannot make the policy less strict than the user mode, and it cannot meet a user's `require` with its own signers.

**Trusted roots of a consumer.** A consumer verifies a bundle under the instance that the accepting signer names. A file instance uses the root of its `trusted_root_file`. The `public-good` instance of a rule of a repository-source file uses the root that the consumer's own `public-good` settings give it (§13.12). The `public-good` instance of a rule of a user-source file uses the root that the user source configures, and no repository source changes that root, so a repository cannot name a certificate authority that it holds for a rule that the user wrote. A consumer can therefore hold two `public-good` roots at once.

**Policy load.** A consumer loads each policy file that its sources name, and the trusted root of each instance the file lists, once at its start. A file that cannot be read, a file that breaks a rule above, and an instance whose trusted root file cannot be read or is refused refuse the start with `config.attestation_policy_unavailable`, naming the file. The refusal applies whatever the modes, because the rules of a file that cannot be read are unknown. A `public-good` root past its maximum age refuses no start, and each check under that root fails with `materialize.attestation_root_stale` until a refresh replaces it. A policy file names identities and trusted root files and holds no private key material.

**Well-formed requests and records.** A consumer checks the form of each requested ID and of each resource path of a served record. The check runs in every consumer, under every mode, `none` included, and in a consumer that holds no policy file.

- A requested ID is a non-empty sequence of segments separated by `/` that is valid UTF-8. It has no leading `/`, no empty segment, no `.` or `..` segment, no segment that begins with `.`, no `@`, no backslash, and no control character (U+0000 to U+001F and U+007F to U+009F), and each segment is a portable name (§4.2).
- A resource path is a non-empty sequence of segments separated by `/`. It has no leading `/`, no empty segment, no `.` or `..` segment, no backslash, no control character, and no volume name on the platform of the consumer, and each segment is a portable name.

A consumer refuses a requested ID that breaks the rule before it sends the request, with `materialize.request_mismatch` and `details.constraint: "id_form"`. It refuses a served record with a resource path that breaks the rule with the constraint `resource_path`, before anything of the record is cached, returned, or written. No mode reduces either refusal. The adapters join an ID and a resource path to a directory, so without the rule a record under a `none` rule could write into the directory of another artifact, and an ID such as `GIT~1`, which Windows resolves to `.git`, could write into the repository's Git directory.

**Request binding.** A consumer refuses a registry-served record that does not answer its request. The binding runs after §4.7.10 step 7, on every registry-served record, in every consumer, under every §4.7.9 policy and every attestation mode, and in a consumer that holds no policy file. It runs before the consumer reads any policy input out of the record, caches it, returns it, or writes any byte.

- The served `id` equals the requested ID byte for byte. The requested ID is the string that the consumer sent in its request.
- A pin is read as the registry reads it (§4.7.6), so the binding refuses no answer that the registry's own pin rule selects. A version number in a pin is a run of ASCII decimal digits that can follow one `+` or one `-`, and its value is at most 9223372036854775807. A number in a served version is a run of ASCII decimal digits. Numbers are compared by value, so `1.2.3` and `1.02.3` name one version, `-0` is zero, and a pin with a negative number names no version.
- Where the request carries an exact pin of the form `major.minor.patch`, the served `version` has that form and the same three numbers. Where the pin is a registry-assigned version, `0.0.0-auto.<N>`, the served `version` equals it byte for byte.
- Where the request carries a range pin, `<major>.x` or `<major>.<minor>.x`, the served `version` has the form `major.minor.patch` with the major number of the pin and, for a `<major>.<minor>.x` pin, its minor number. A registry-assigned version meets no range pin.
- Where the request carries a content pin, `sha256:<hex>`, the served `content_hash` equals `sha256:` followed by the digits of the pin in lowercase.
- A request with no pin asks for `latest`, and the served version is not compared.
- A pin in none of these forms names no version that a registry can serve. A record that answers such a request is refused with the constraint `version`.

A failure is `materialize.request_mismatch` with `details.constraint` set to `id`, `version`, or `content_hash`. It refuses the load under every mode, and no mode reduces it to a warning. After the binding, the requested ID is the ID of the record for every later use: the policy rule, the expected subject name, the warning text, the cache entry, the lock file, and the ID that an adapter receives. Without the binding, a registry that holds a valid delivery signature could answer a request for `finance/close-books` with the record of `personal/x`, which a `none` rule would deliver unchecked under the requested ID.

**Batch entries.** §7.6.2 fixes no order for the entries of a batch response, so a consumer matches each `ok` entry to the request by its `id`. An `ok` entry whose `id` is no ID of the request, and each `ok` entry whose `id` occurs in more `ok` entries of the response than the request lists that ID, becomes an error result with `materialize.request_mismatch` and `details.constraint: "batch_entry"`. The pin of an entry is the `version_pins` value of its ID.

**Attestation check.** A consumer runs these steps on each registry-served record whose requested ID resolves to a mode above `none`, after the request binding. Each step reads the results of the steps before it.

1. *Rule.* Resolve the requested ID under **Policy sources** above. An ID with no trusted signer is `materialize.attestation_untrusted`, with the constraint `no_rule` when it matched no rule and `no_requirements` otherwise. A user mode of `require` with no rule of a user-source file to meet is `materialize.attestation_untrusted` with the constraint `user_rule`.
2. *Document slots.* A resource at the path `ARTIFACT.md`, a resource at the path `SKILL.md` in a record whose served `type` is `skill`, and a served `SKILL.md` that is not empty in a record whose served `type` is not `skill` are each `materialize.attestation_mismatch` with the constraint `document_slot`. Paths are compared byte for byte. The package digest lists files by path, so without this step a registry could serve an authored document in a resource slot and a document of its own in the document slot, and the package digest would match.
3. *Manifest body and lifecycle members.* The served manifest body equals the body that the §4.7.10 step 5 derivation rule yields from the served `SKILL.md` for a skill, and from the served `ARTIFACT.md` document for every other type. For a skill whose served `SKILL.md` is empty, the body is empty or equals the derivation from the served `ARTIFACT.md` document. The consumer reads the served `deprecated` and `replaced_by` members by exact name under the member rules of §4.7.10 step 2: a member whose value is null is absent, an absent `deprecated` is false, and an absent `replaced_by` is empty. A body that differs from its derivation, a `deprecated` that is not a boolean, and a `replaced_by` that is not a string are each `materialize.attestation_mismatch` with the constraint `derived_field`. A record delivered from a cache uses the members of the response that the consumer cached with it.
4. *Synthesized document.* For a skill, compare the served `ARTIFACT.md` document byte for byte with the §4.3.4 synthesized document for the served version.
5. *Package digest.* Compute the package digest of §4.7.6 from the verified record and the members that step 3 read, in the state `resolved`, with the served `type`, the served `sensitivity`, `true` when the served `deprecated` is true and `false` otherwise, and the served `replaced_by`. The entries are the file digest of the served `ARTIFACT.md` document under the path `ARTIFACT.md`, the file digest of the served `SKILL.md` under the path `SKILL.md` when it is not empty, and the resource content hash that the record frames for each resource path, a zero-length resource included. The consumer computes more than one candidate in two cases. When step 4 found the served document equal to the synthesized one, it computes candidates that omit `ARTIFACT.md` and candidates that include it, because an authored `ARTIFACT.md` can equal the synthesized bytes. When the served `replaced_by` is not empty, it computes candidates with that value and with a zero-length value, because §4.7.4 lets a `latest` load serve the upgrade target of a newer deprecated version. A record therefore has at most four candidates. A resource content hash that is not `sha256:` followed by 64 lowercase hexadecimal digits yields no candidate that a subject can list, which is `materialize.attestation_mismatch` with the constraint `subject`.
6. *Subject name.* The expected subject name is `<id>@<version>` for the requested ID and the served version, when the served version has the form `major.minor.patch`. When the served version is a registry-assigned `0.0.0-auto.<N>` version and the served `type` is `skill`, the expected name is the bare ID. A registry-assigned version on a record of another type is `materialize.attestation_mismatch` with the constraint `assigned_version`, and a served version of any other form is `materialize.attestation_mismatch` with the constraint `version`.
7. *References.* Read the `attestations` member. A reference is usable when it is an object whose `digest` is `sha256:` followed by 64 lowercase hexadecimal digits, and the consumer reads no other member of it. A member that is present and is no array, and an array of more than 16 elements, are `materialize.attestation_invalid` with the constraint `references`. No usable reference is `materialize.attestation_missing`.
8. *Fetch.* For each usable reference, read the bundle from the consumer's attestation cache, or fetch it from `GET /v1/attestations/{digest}` (§7.3.5) with the consumer's registry client and its deadline, and check that the attestation digest of the bundle bytes equals the reference's digest. A consumer fetches a bundle at most once for each digest and keeps it in its cache. A bundle larger than the consumer's own `PODIUM_ATTESTATION_MAX_BYTES` is `materialize.attestation_invalid` with the constraint `limits`, and the consumer stops reading a response once its body exceeds the base64 length of a bundle at the limit by more than 1 KiB. A digest mismatch, a response that is not a JSON object whose `bundle` member is a canonical base64 string (§4.7.10 step 3), and an answer with a `4xx` status other than `404` are `materialize.attestation_invalid` with the constraint `fetch`. A reference whose bundle the registry answers with not found or with a `5xx` status, whose fetch cannot reach the registry, or, under the `offline-only` cache mode (§7.4), whose bundle is not cached, is unusable, and the consumer goes on with the other references. When no reference yields a bundle, the check is `network.registry_unreachable` where a fetch could not reach the registry under the `always-revalidate` or `offline-first` cache mode, and `materialize.attestation_missing` otherwise.
9. *Trusted root.* When a signer of a rule that the record meets names the `public-good` instance and the `public-good` root of that rule is past its maximum age, the check is `materialize.attestation_root_stale`.
10. *Requirements.* For each requirement of each rule that the record meets, find a fetched bundle that the acceptance conditions above accept for one of the requirement's signers, under the instance that the signer names in its own file, whose `predicateType` equals the requirement's `predicate_type` when it names one, and whose statement lists a subject with the expected name and a `sha256` digest equal to a candidate of step 5. The record passes when every requirement is met.

A requirement that fails is reported with one code, chosen by the bundle that came closest to meeting it. The code is `materialize.attestation_mismatch` when a bundle is accepted for one of the requirement's signers: with the constraint `subject` when such a bundle carries the required predicate type and lists no matching subject, and with the constraint `predicate_type` otherwise. It is `materialize.attestation_untrusted` with the constraint `signer` when no bundle is accepted for a signer of the requirement and a bundle verifies under an instance that a signer of the requirement names. It is `materialize.attestation_invalid` otherwise, with the refusal reason of a bundle as the constraint. In this order a bundle that fails verification does not mask a bundle from the wrong signer.

Under `require` every failure of the check refuses the load with its code. Under `warn` the consumer delivers the record and reports each failure as a warning whose text consists of the requested ID, the code, and the `details.constraint` value, and carries no string taken from a bundle or from a registry-asserted member. The check reads no YAML: it parses JSON, the delimiter of §4.7.10 step 5, and the bytes of the synthesized document. The ingest time, `layer`, `deprecation_warning`, and a `replaced_by` that the served version does not declare remain registry assertions.
