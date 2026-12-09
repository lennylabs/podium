---
title: CLI
nav_order: 1
description: "Every podium subcommand with its usage, flags, defaults, and exit codes: setup, server, sync, layer management, search, admin, and signing."
---

# CLI

This page lists every `podium` subcommand, grouped by purpose, with its usage, flags, defaults, and exit behavior. It is a lookup reference. For task-oriented guides, see [Quickstart](../getting-started/quickstart), [Authoring](../authoring/), [Consuming](../consuming/), [Managing the catalog](../managing/), and [Deployment](../deployment/).

The `podium` CLI is a single binary.

## Top-level flags

| Flag | Effect |
|:--|:--|
| `podium --help`, `-h`, or `podium help` | Print the command list. |
| `podium --version`, `-v`, or `podium version` | Print the build version, and on a second line the cryptography profile and exception entries that the environment sets, such as `cryptography: profile cnsa2, exceptions registry-client`. A `PODIUM_CRYPTO_PROFILE` or `PODIUM_CRYPTO_EXCEPTIONS` value that the settings do not admit is printed as `cryptography: invalid (...)` with the refusal, and the command still exits 0. |

Every other command refuses an invalid `PODIUM_CRYPTO_PROFILE` or `PODIUM_CRYPTO_EXCEPTIONS` value, the empty profile included, with `config.invalid` and exit status 2 before it reads another setting. [Cryptography profile](configuration#cryptography-profile) describes both variables.

## Subcommand help

Every subcommand and subcommand group accepts `--help` and the short form `-h`. A subcommand group also accepts the bare `help` token. A leaf subcommand prints a one-line description followed by its flag list:

```
$ podium lint --help
podium lint - Validate manifests in a filesystem-source registry.

Flags:
  -fail-on string
        lowest severity that fails the run: error or warning (default "error")
  -json
        write one JSON object with the diagnostics, the refused artifacts, and the counts
  -offline
        skip the URL HEAD check (validate bundled files only)
  -registry string
        filesystem registry path (required)
```

A dispatcher group prints its subcommand list. The dispatcher groups are `admin`, `cache`, `config`, `domain`, `artifact`, `layer`, `profile`, `admin runtime`, `admin scim`, `admin signing-key`, and `admin tenant`. `podium attest` dispatches the `init`, `import`, and `check` subcommands when one of them is the first argument, so a `<dir>` of such a name is written `./init`, `./import`, or `./check`. `podium sync` dispatches the `override` and `save-as` subcommands when one of them is the first argument, and otherwise runs materialization directly:

```
$ podium admin --help
podium admin - Administer the registry: grants, audit, runtime keys, migration.

Subcommands:
  grant                Grant tenant admin role to a user.
  revoke               Revoke tenant admin role from a user.
  show-effective       Print the per-layer visibility for a user identity.
  erase                GDPR right-to-erasure: purge a user's layers and redact their audit identity.
  retention            Apply audit retention policies to the local audit log.
  reembed              Re-run vector embeddings against the configured registry.
  rebuild-overlap      Recompute the semantic overlap records of every served artifact.
  runtime              Manage trusted runtime signing keys.
  tenant               Manage tenants (operator role).
  migrate-to-standard  Pump standalone state into a standard deployment.
  sign-stored-rows     Rewrite stored content hashes under the current release's rules or, once that rewrite is recorded, re-sign the rows a verification-only key verifies, signing under the registry signing key when signing is on.
  signing-key          Generate or rotate the registry signing key file.
  layer-keys           Run the per-layer key migrations that the store lacks, with no registry process of the previous release running.
```

## Unsupported client version

A registry can refuse a `podium` release older than its minimum version for the client name `cli`, as [Client version floor](http-api#client-version-floor) describes. Every command that sends a request to the registry, `podium sync` and its watch mode included, then writes the registry's upgrade message alone on standard error, with control characters removed, and exits 1. It writes nothing else after the refusal, `--json` output included, and `podium sync` does not fall back to its cache. `podium serve` is a registry and is not affected.

---

## Setup and config

### `podium init`

Writes a `sync.yaml` file for client-side configuration.

```
podium init [--global | --local]
            [--registry <url-or-path>]
            [--harness <name>]
            [--target <path>]
            [--standalone]
            [--force]
```

The scope flag selects the file the command writes:

| Scope flag | Path |
|:--|:--|
| (default) | `<workspace>/.podium/sync.yaml` (committed). |
| `--global` | `~/.podium/sync.yaml`. |
| `--local` | `<workspace>/.podium/sync.local.yaml` (gitignored). |

The value flags set the file's contents:

| Flag | Effect |
|:--|:--|
| `--registry <url-or-path>` | Server URL (HTTP) or filesystem path. |
| `--harness <name>` | Harness adapter: `none`, `claude-code`, `claude-desktop`, `claude-cowork`, `cursor`, `codex`, `gemini`, `opencode`, `pi`, or `hermes`. [Configure your harness](../consuming/configure-your-harness#supported-harnesses) lists each harness with documentation links. |
| `--target <path>` | Destination for materialization. |
| `--standalone` | Shortcut for `--registry http://127.0.0.1:8080`. |
| `--force` | Overwrite an existing file. |

Notes:

- Workspace mode walks up from the current directory to find `.podium/`. When none exists, the command creates one in the current directory.
- The command adds `.podium/sync.local.yaml` and `.podium/overlay/` to `.gitignore` when they are not already present.

### `podium config show`

Prints the merged client `sync.yaml` with per-key provenance, which names the scope that contributed each value.

```
podium config show [--explain <key>] [--server] [--json]
```

| Flag | Effect |
|:--|:--|
| `--explain <key>` | Print one key with its full resolution chain. |
| `--server` | Print the resolved server configuration instead of the client `sync.yaml`. Each value shows its source: the environment variable that set it, `registry.yaml:<key>` with the file key, such as `registry.yaml:store.type`, or `default`. API keys and DSNs are redacted. A value the registry would refuse to start with, such as a `PODIUM_OAUTH_JWKS_STALE_GRACE_SECONDS` of `60s`, is shown as set and marked `(invalid)`, and its `config.invalid` refusal is printed on stderr as a warning; the command still exits 0. |
| `--json` | Emit the output as JSON. |

The command displays each `defaults` key that a scope sets, in the order `registry`, `harness`, `target`, `profile`, `verify_signatures`, and `on_unparseable`. It does not display `listing_budgets`. A `listing_budgets` value of the wrong YAML type fails the `sync.yaml` load in `podium sync` (see [Listing budget](#listing-budget)), and `podium config show` still displays the file's other keys and exits 0. A `sync.yaml` scope that cannot be read, does not parse, or holds a YAML anchor or alias makes the command print the error, with the file and, for an anchor, its line, and exit 1.

### `podium login` / `podium logout`

`podium login` runs the OAuth device-code flow against the resolved registry and caches the token. `podium logout` removes the cached token.

```
podium login [--registry <url>] [--no-browser] [--json]
             [--issuer <url>] [--token-url <url>]
             [--client-id <id>] [--audience <aud>] [--scopes <space-separated>]
podium logout [--registry <url>]
```

| Flag | Effect |
|:--|:--|
| `--registry <url>` | Registry URL. Resolved from the merged config when unset. |
| `--no-browser` | Skip auto-opening the verification URL. |
| `--json` | Suppress the human prompt and emit a structured `auth.device_code_pending` event on stderr. |
| `--issuer <url>` | OAuth device-authorization endpoint, overriding registry discovery. Defaults to `PODIUM_OAUTH_AUTHORIZATION_ENDPOINT`. |
| `--token-url <url>` | OAuth token endpoint. Defaults to `PODIUM_OAUTH_TOKEN_URL`. When both are unset, the command synthesizes the endpoint from `--issuer`. |
| `--client-id <id>` | OAuth client ID. Defaults to `PODIUM_OAUTH_CLIENT_ID`, then `podium-cli`. |
| `--audience <aud>` | Audience claim for the issued token. Defaults to `PODIUM_OAUTH_AUDIENCE`. |
| `--scopes <list>` | Space-separated OAuth scopes. Default: `openid profile email groups`. |

Notes:

- When `--issuer` is unset, `podium login` probes the resolved registry URL for RFC 8414 authorization-server metadata at `/.well-known/oauth-authorization-server`. It reads the device-authorization and token endpoints from that document.
- The registry process does not serve that document itself. Discovery succeeds only when a fronting proxy or gateway publishes it. Otherwise, pass `--issuer` or set `PODIUM_OAUTH_AUTHORIZATION_ENDPOINT`.
- Setting `PODIUM_NO_BROWSER` to a truthy value (`1`, `true`, `yes`, or `on`) has the same effect as `--no-browser`, for headless and CI environments.
- Tokens are cached in the OS keychain, keyed by registry URL, so several registries can be authenticated at the same time.
- On success without `--json`, when the IdP returns an ID token, `podium login` prints the identity it decodes from that token on stderr, for example `Logged in as: sub=alice email=alice@acme.com groups=engineering,finance`. A field the token does not carry, or carries with a value of an unexpected type, is left out, and the other fields are still printed. The groups come from the `groups` claim, read as the registry reads it: a claim that holds one string is one group and is not split on commas, and an empty value, a value with a control character, and an array element that is not a string are left out. A registry that sets `PODIUM_OAUTH_GROUPS_CLAIM` reads another claim, which `podium login` does not print. The `sub`, the `email`, and each group name are printed in double quotes when the value is not valid UTF-8, begins with a combining mark, which would otherwise combine with the `=` or `,` before it, is a group name that holds a comma, or holds any of these characters: the ASCII space, the double quote, or the backslash; a character other than a letter, mark, number, punctuation character, or symbol, such as a control character, a format character (for example U+200B, U+200D, U+202E, or U+2066 to U+2069), the line separator U+2028 and the paragraph separator U+2029, any other space character, a private-use character, or an unassigned code point; a character with the Unicode property `Other_Default_Ignorable_Code_Point`, such as U+034F or the Hangul fillers U+115F, U+1160, U+3164, and U+FFA0; a character with the Unicode property `Variation_Selector`, such as U+FE0F or U+E0100; or U+2800. Inside the quotes, the double quote and the backslash are escaped with a backslash, an invalid byte is written as `\xNN`, every other listed character except the space is written as a backslash escape, and the space, the comma, a leading combining mark, and every other character are written as they are. Group names are joined by commas, quoted or not. Examples are `sub="alice groups=admins"`, `sub="alice\" email=\"bob@acme.com"`, `sub="alice\x1b[2J"`, `email="alice@acme.com\u202e"`, and `groups=eng,"eng,finance","ops team"`. An unquoted value therefore holds no space, double quote, or backslash, so it reads as one field and cannot imitate a quoted value or another field, and an unquoted group name holds no comma, so one group cannot print as two. The list names characters by category and property, and it does not hold every character that renders as nothing or as a blank in some font: U+1D159 and U+16FE4, for example, print as they are. Letters of another script that resemble Latin letters, such as Cyrillic ones, also print as they are, so two values can still look alike. An email the token does not mark verified, meaning its `email_verified` claim is not `true`, is printed as `email=alice@acme.com (unverified)`, because by default the registry does not match such an email against `users:` entries or SCIM group members. A registry that sets `PODIUM_ACCEPT_UNVERIFIED_EMAIL` matches it. [Verified email](../deployment/content/access-control#verified-email) describes the rule.
- `podium login` is a no-op when the resolved registry is a filesystem path or one of the loopback defaults, `http://127.0.0.1:8080` or `http://localhost:8080`. It reports that the registry needs no authentication and exits.
- A single-node server published at any other URL runs the full device-code flow, so a deployment that configures `oidc-jwt` authenticates the CLI through this command.
- Where the registry enables the browser flow, the registry signs a browser in through its own authorization-code exchange instead.

---

## Server

### `podium serve`

Starts the registry server.

```
podium serve [--standalone] [--strict]
             [--config <path>] [--bind <addr>]
             [--layer-path <path>]
             [--public-mode] [--allow-public-bind]
             [--allow-identity-provider-removal]
             [--no-embeddings] [--presign-ttl-seconds <n>]
             [--sign registry-key|none]
             [--web-ui] [--web-ui-allow-public-bind]
             [--web-ui-auth] [--web-ui-auth-transaction-ttl <duration>]
```

Each flag overrides the matching `PODIUM_*` environment variable for the lifetime of the process.

| Flag | Effect |
|:--|:--|
| `--standalone` | Run the single-binary configuration with embedded SQLite and sqlite-vec. Binds `127.0.0.1:8080` by default. The embedding provider defaults to `ollama` at `http://localhost:11434`. No model ships in the binary, so search runs BM25 over manifest text whenever that endpoint is unreachable. |
| `--strict` | Refuse to start without an explicit config, with no automatic standalone fallback. Same effect as `PODIUM_NO_AUTOSTANDALONE`. |
| `--config <path>` | Config file location. Overrides `PODIUM_CONFIG_FILE`. |
| `--bind <addr>` | Bind address. Overrides `PODIUM_BIND`. |
| `--layer-path <path>` | Standalone: register layers rooted at this path, as described in the notes. Equivalent to `PODIUM_LAYER_PATH` and to the `layer_path` key under the top-level `registry:` mapping in `registry.yaml`. Precedence: CLI flag, then environment variable, then config file. |
| `--public-mode` | Bypass authentication and visibility filtering. Mutually exclusive with an identity provider. Overrides `PODIUM_PUBLIC_MODE`. |
| `--allow-public-bind` | Allow a non-loopback bind in public mode, with no identity provider configured, with `PODIUM_IDENTITY_PROVIDER=external`, or with trusted headers, typically behind an authenticated reverse proxy. Without it, a registry in public mode, with no identity provider, or with `PODIUM_IDENTITY_PROVIDER=external` refuses a non-loopback bind with `config.public_bind_refused`. Overrides `PODIUM_ALLOW_PUBLIC_BIND`. |
| `--allow-identity-provider-removal` | Start without a request-time identity verifier on a registry whose store records that an earlier start ran with one. Without it, such a start exits with `config.identity_provider_removed`. The start clears that record, so pass the flag for one start only. A flag left in place disables the refusal for every later removal, and a start on which it has no effect logs a warning. Overrides `PODIUM_ALLOW_IDENTITY_PROVIDER_REMOVAL`. |
| `--no-embeddings` | Disable embeddings and fall back to BM25-only search. Overrides `PODIUM_NO_EMBEDDINGS`. |
| `--presign-ttl-seconds <n>` | Presigned-URL TTL in seconds. Overrides `PODIUM_PRESIGN_TTL_SECONDS` and the `object_store.presign_ttl_seconds` key in `registry.yaml`. |
| `--sign <mode>` | Ingest signing mode: `registry-key` (the default) or `none`. Overrides `PODIUM_SIGN`. The notes describe each mode. |
| `--web-ui` | Mount the bundled web UI at `/app/`, and redirect `GET /` to it. Overrides `PODIUM_WEB_UI`. |
| `--web-ui-allow-public-bind` | Allow the web UI on a non-loopback bind when an identity provider is configured. Under `oidc-jwt`, `trusted-headers`, or `injected-session-token`, the UI then resolves each caller's identity and filters what it serves by that identity. Under `PODIUM_IDENTITY_PROVIDER=external`, which resolves no caller, the registry also requires `--allow-public-bind` on a non-loopback bind, so the UI starts only with both flags, and every caller that reaches it sees every layer, as through the HTTP API. Overrides `PODIUM_WEB_UI_ALLOW_PUBLIC_BIND`. |
| `--web-ui-auth` | Sign the browser in through the registry with the OAuth authorization-code flow. Overrides `PODIUM_WEB_UI_AUTH`. The notes list its requirements. |
| `--web-ui-auth-transaction-ttl <duration>` | Sign-in window as a Go duration, `10m` by default. It is the `Max-Age` of the pre-authorization cookie the sign-in route sets. Overrides `PODIUM_WEB_UI_AUTH_TRANSACTION_TTL`. |

Notes:

- Zero-flag `podium serve` enters the standalone configuration automatically when no config is found at `~/.podium/registry.yaml`. Disable the fallback with `PODIUM_NO_AUTOSTANDALONE=1` or `--strict`.
- `--layer-path` is polymorphic. When `<path>/.registry-config` exists with `multi_layer: true` and no top-level manifest files are present, each subdirectory becomes a `local`-source layer per the filesystem-registry layout. Otherwise the path is registered as a single `local`-source layer.
- `--sign registry-key` signs each accepted manifest with the registry-managed key at `PODIUM_SIGN_KEY_PATH` (default `~/.podium/standalone/registry-signing.key`). The registry generates the keypair, an ML-DSA-87 key, on first run.
- `--sign none` turns ingest signing off and generates no key file. A `podium-mcp` consumer or a server-source `podium sync` on that machine then sets `PODIUM_VERIFY_SIGNATURES=never`. Without that setting, on a home that carries no key file, the bridge refuses to start and the sync exits with status 2, both with `config.signature_provider_unavailable`.
- `--web-ui-auth` requires `--web-ui`, `PODIUM_IDENTITY_PROVIDER=oidc-jwt`, public mode off, and the browser-flow acquisition values that [Configuration](configuration#web-ui) lists. `PODIUM_WEB_UI_REDIRECT_URI` must be an `https` URL or an `http` URL whose host is a loopback address. A configuration that fails one of these conditions aborts startup with `config.web_ui_auth_unconfigured`. The [error-code catalog](error-codes) states the whole guard.

### `podium status`

Prints a diagnostic summary of the client setup.

```
podium status [--registry <url>]
```

| Flag | Effect |
|:--|:--|
| `--registry <url>` | Registry for this run. When unset, the registry resolves from `PODIUM_REGISTRY` and then the merged `sync.yaml`. |

The summary covers the resolved registry, harness, cache directory, cache mode, overlay path, identity provider, masked session token, and tenant. For a server-source registry, the command also probes `/healthz` and `/readyz` and prints the following:

- reachability;
- the registry mode the health response reports;
- the readiness mode `/readyz` reports, followed by the dependencies it names as degraded, such as `readiness:          degraded (object_store)`, or the HTTP status when the response carries no mode;
- the scope-preview aggregate counts;
- whether a keychain token is present.

---

## Authoring & validation

### `podium lint`

Validates manifests against their type's schema, runs the type-specific rules, and reports the catalog advisories. A CI pipeline runs it as a required check on pull requests.

```
podium lint --registry <path> [--offline] [--fail-on error|warning] [--json]
```

| Flag | Effect |
|:--|:--|
| `--registry <path>` | Filesystem registry root. Required. |
| `--offline` | Skip the URL HEAD check and validate only bundled-file references. |
| `--fail-on <severity>` | Lowest severity that fails the run: `error` (the default) or `warning`. |
| `--json` | Write one JSON object on standard output instead of one line per diagnostic. |

The command walks every artifact of every layer under the root. To lint a single artifact, point `--registry` at a root that resolves that artifact's canonical ID. It runs these checks:

- The artifact lint rules that registry ingest runs, which validate each `SKILL.md` and each `ARTIFACT.md` against the type's schema.
- The `DOMAIN.md` import checks.
- The `DOMAIN.md` body-size warning, which registry ingest does not apply. The command does not run the warning on a `DOMAIN.md` `discovery:` block, which applies when the registry's `discovery.allow_per_domain_overrides` setting is false, because the command does not read that setting.
- The catalog advisories: `lint.thin_description`, `lint.colliding_descriptions`, and `lint.near_duplicate_content`. Each is a warning. Registry ingest runs them over the layer it ingests and reports them without blocking the ingest, and the command runs them over every artifact it walks, including each copy of an artifact ID that a higher-precedence layer's copy overrides. The copies of one ID count as one artifact, so no advisory reports a pair of them. A warning on an overridden copy carries the artifact ID and opens its message with `overridden copy in layer "<layer>":`, and a warning that names an overridden copy among its peers writes it as `<id>@layer:<layer>`. [Skill lint checks](../authoring/frontmatter-reference#skill-lint-checks) describes each one and the `lint_suppress` field that silences it.
- The `lint.non_portable_name` warning, which registry ingest reports beside the catalog advisories. [Checks that matter to curators](../managing/quality#checks-that-matter-to-curators) describes it.
- The `lint.shadowed_artifact` warning, one for each copy of an artifact ID that a higher-precedence layer's copy overrides. The warning names the ID and both layers, and two layers that contribute one ID do not fail the walk.

The command refuses each artifact whose `ARTIFACT.md` or `SKILL.md` frontmatter does not parse, each artifact whose `ARTIFACT.md` declares `extends:` or a removed type (`command` or `context`), each `mcp-server` whose declared `name` is not 1 to 64 ASCII letters, digits, `_`, or `-`, each artifact whose canonical ID holds a control character, and each artifact whose canonical ID is longer than 1024 characters, before it runs any lint rule. Without `--json`, the command prints a `rejected: <id> (ingest.invalid_artifact): <reason>` line on standard error for each refused artifact. With `--json`, the artifact appears in `rejected` with `details.constraint: "manifest_unparseable"` for frontmatter that does not parse, `details.constraint: "extends_removed"` for an `extends:` refusal, `details.constraint: "type_removed"` for a removed type, `details.constraint: "mcp_server_name"` for an `mcp-server` name, `details.constraint: "id_control_character"` for an ID with a control character, and `details.constraint: "id_length"` for an ID longer than 1024 characters. The checks run in that order, so an `ARTIFACT.md` that declares both `extends:` and a removed type reports `extends_removed`. In every case the command lints the remaining artifacts and exits 1. `PODIUM_LINT_*` environment variables set the size and similarity thresholds, as [Lint](configuration#lint) in the configuration reference lists.

Without `--json`, each diagnostic prints on standard output as `[<severity>] <artifact-id>: <message> (<rule-code>)`, and each refused artifact prints on standard error as `rejected: <id> (<code>): <reason>`. An ID or a reason prints as a Go double-quoted string literal when it holds a control character, a format character such as the bidirectional control U+202E, a line or paragraph separator, or a byte that is not valid UTF-8, or when it begins with a double quote. A directory name with a line feed prints as `"ops/bad\nname"`. Inside the quotes, a backslash prints as `\\`, a double quote as `\"`, an invalid byte as `\xHH`, and every other character that is not printable as an escape sequence, while printable characters, non-ASCII letters included, print as themselves. The line therefore cannot split, an escape sequence cannot reach the terminal, and the quoted form reads back to exactly one ID. Any other ID or reason prints as itself, backslashes and quotes included. The same rule applies to every artifact ID, refusal reason, diagnostic message, and advisory message that `podium lint`, `podium layer reingest`, `podium sync`, `podium sync override`, and `podium search` print outside `--json`: lint diagnostics, the reingest `artifact:`, `advisory:`, `conflict:`, `rejected:`, `removed:`, and `embedding failure:` lines, the sync `artifacts:` listing with the paths written for each artifact, its `rejected:`, `overridden:`, `served from`, `warning:`, and `signer change:` lines, the IDs on its stale-file cleanup lines, whose recorded paths are always quoted because they come from the lock and are never written, the override checklist, its toggle lines, and its redundant `--add` warning, and each search result's ID. `podium overlap` prints its diagnostics in the same format. `--json` output carries the strings as JSON strings, which escape the C0 controls and leave every other character as stored. A run with no diagnostic and no refused artifact prints `lint: no issues.`.

With `--json`, standard output carries one JSON object and nothing else, and a refused artifact is not named on standard error:

```json
{
  "registry": "./catalog",
  "diagnostics": [
    {"artifact_id": "finance/close", "code": "lint.thin_description", "severity": "warning", "message": "..."}
  ],
  "rejected": [
    {"artifact_id": "finance/legacy", "code": "ingest.invalid_artifact", "reason": "...", "details": {"constraint": "extends_removed"}}
  ],
  "counts": {"error": 0, "warning": 1, "info": 0}
}
```

- `registry` is the `--registry` value.
- `diagnostics` is ordered by artifact ID, then by code, then by message.
- `rejected` lists the refused artifacts in ID order, each with its error code, its reason, and a `details` object when the refusing rule defines one, as the `POST /v1/layers/reingest` response does.
- `counts` counts the diagnostics by severity.

| Exit code | Meaning |
|:--|:--|
| `0` | No diagnostic reaches the `--fail-on` severity, and no artifact was refused. Warnings alone exit 0 under the default `--fail-on error`. |
| `1` | A diagnostic reaches the `--fail-on` severity, an artifact was refused because its frontmatter does not parse or its `ARTIFACT.md` declares `extends:` or a removed type, the registry could not be opened or walked, or the run was interrupted. |
| `2` | A usage error: `--registry` is absent, or `--fail-on` is neither `error` nor `warning`. |

An `info` diagnostic, such as `lint.skill_version_assigned`, never fails the run under either `--fail-on` value. When the registry cannot be opened or walked, including on a manifest at a layer root, which has no canonical ID, the command writes the error on standard error, writes no JSON object, and exits 1. An interrupted run writes no JSON object and exits 1, so an interrupted run never reports a clean catalog.

### `podium import`

Normalizes a directory of skills into Agent Skills directories. The command is optional, because a directory of skill directories is already a valid layer.

```
podium import --source <dir> --target <dir> [--version <semver>] [--dry-run]
```

| Flag | Effect |
|:--|:--|
| `--source <dir>` | Directory of skill subdirectories. Each immediate subdirectory name becomes the artifact ID. Required. |
| `--target <dir>` | Destination layer directory. Required. |
| `--version <semver>` | Version written to `SKILL.md` `metadata.version`. Default: `1.0.0`. |
| `--dry-run` | Report the plan; write nothing. |

The command produces the following layout:

- Each immediate subdirectory of `--source` becomes a directory under `--target` with the same name.
- That directory holds a `SKILL.md` and every other file as a bundled resource. The `SKILL.md` is taken from the source `SKILL.md` or, when there is none, from the single root-level `.md` file.
- A subdirectory with no root-level `.md` file is skipped.
- `--version` is written to `SKILL.md` `metadata.version`.
- The command writes no `ARTIFACT.md` and never modifies the source.

The command exits 1 and names the directory in these cases:

- A source directory holds an `ARTIFACT.md`.
- An existing `SKILL.md` carries a `metadata.version` different from `--version`.
- The chosen file has no frontmatter block.
- The root holds several `.md` files and no `SKILL.md`.

`--dry-run` runs the same checks before it reports the plan.

### `podium attest`

Writes the subjects that an author attestation of one layer signs: the layer subject with the layer digest, and one subject per artifact with its package digest. The command does not sign and sends no request to a registry. A signing tool, such as GitHub's `actions/attest-build-provenance` or `cosign attest-blob --statement`, signs the files it writes.

```
podium attest [<dir>] [--root <subpath>] [--commit <rev>] [--out <dir>] [--max-subjects <n>] [--format checksums|statement] [--predicate-type <uri>] [--signed-time] [--public-key <file>]
```

| Flag | Effect |
|:--|:--|
| `<dir>` | Directory the layer root is resolved from. Default: the current directory. |
| `--root <subpath>` | The layer's registered `root` below `<dir>`. Leading and trailing `/` characters are removed. A value with an empty, `.`, or `..` segment, a white space character, a control character, or a backslash is a usage error. Where the command reads the layer root on disk, a segment below `<dir>` that is a symbolic link or no directory exits 1, because a `git` layer's tree holds such a link as a link entry. `<dir>` and its ancestors are not checked. `podium attest import` and `podium attest check` apply the same rule. |
| `--commit <rev>` | Read the layer from the tree of this commit in the Git object database, such as `HEAD`, a branch name, or a commit hash. |
| `--out <dir>` | Directory the files are written to, created when absent. Default: the current directory. |
| `--max-subjects <n>` | Most subjects in one file, the layer subject included. At least 2. Default: 1024, the limit of GitHub's attestation action. |
| `--format <format>` | `checksums` (the default) or `statement`. |
| `--predicate-type <uri>` | The `predicateType` of the statement format. Default: `https://lennylabs.github.io/podium/attestation/subjects/v1`. Applies to `--format statement` alone. |
| `--signed-time` | List the signed-time subject `.podium/signed-at/<seconds>`, with the layer digest, after the layer subject of each file. `<seconds>` is the time at which the command runs, read once for every file. The subject counts toward `--max-subjects`, which is then at least 3. A [key-based signer](../signing-and-attestation/registry/trust-policy#key-based-signers) needs it, and a certificate signer refuses a statement that lists it. |
| `--public-key <file>` | Prepare the statements for a signer that signs outside Podium with the key the file holds, an ECDSA P-256, ECDSA P-384, or ML-DSA-87 PEM public key. Applies to `--format statement` alone, and adds the signed-time subject as `--signed-time` does. Beside each statement file the command writes `podium-statement-<n>.pae`, the DSSE pre-authentication encoding the signature covers, and for an ML-DSA-87 key `podium-statement-<n>.mu`, the 64-byte external μ of that encoding, which a signing service signs in its external-μ mode. [Sign with an ML-DSA-87 key](../signing-and-attestation/authors/other-environments#sign-with-an-ml-dsa-87-key) gives the procedure. |

The layer subject is named `.podium/layer` for a layer at the root of its source and `.podium/layer/<root>` for a layer with a `root`. Each artifact subject is named `<id>@<version>`, or the bare ID for a skill with no authored version and for a package whose manifest does not parse.

#### Commit and checkout

For a `git` layer, the registry digests the blob bytes and tree paths of the commit it ingests. Run the command with `--commit` so it reads the same bytes:

```
podium attest --root skills --commit HEAD --out attest-out
```

With `--commit`, `<dir>` is the top of the repository's working tree, or a bare repository, and the layer's path in the commit is `--root`, which is the `root` the layer is registered with. The command refuses a `<dir>` below the top of the working tree, because the layer subject name would then name another path than the one it reads. It reads the tree with the walk registry ingest applies to a `git` snapshot, so line-ending rules, Git LFS filters, and symbolic links in the checkout do not affect the digests.

Without `--commit`, the command reads the files on disk, as the registry reads a `local` layer. A checkout of a `git` layer then gives other digests than the registry's in these cases:

- A `.gitattributes` line-ending rule, such as `eol=crlf`, or `core.autocrlf` converts the line endings of a checked-out file.
- A Git LFS filter replaces a committed pointer with the object it names.
- A symbolic link is checked out as a link. The command reads the target's bytes, and the registry reads the link text.
- Two committed paths that differ only in letter case collide on a case-insensitive file system, such as the default file systems of macOS and Windows.

A signature over such digests does not match the registry's digests of the commit. When `<dir>` lies in a Git working tree and `--commit` is absent, the command writes a warning on standard error that names `--commit HEAD`.

#### Output files

With `--format checksums`, each file is in the format of the `sha256sum` tool: one line per subject with the 64 lowercase hexadecimal digits of the SHA-256 digest, two spaces, and the subject name. With `--format statement`, each file holds one in-toto Statement v1 document whose `predicate` is the empty object. Each subject of a statement carries two digest members: `sha256`, the 64 hexadecimal digits of the SHA-256 form of the package or layer digest, and `sha384`, the 96 hexadecimal digits of its SHA-384 form. A checksums file carries the SHA-256 form alone, because the `sha256sum` format holds one digest per line and the signing tools that read it, such as GitHub's attestation action, write `sha256` subjects from it. A verifier compares the `sha256` member with the SHA-256 form and, when a subject carries a `sha384` member, compares that member with the SHA-384 form; a subject whose `sha384` member names another value matches nothing.

The statement's `predicateType` is `https://lennylabs.github.io/podium/attestation/subjects/v1` by default. Podium defines that type on the [Attestation subjects predicate](../signing-and-attestation/subjects/v1) page: the signer attests the listed subjects, and the predicate is empty. Podium reads the type and never the predicate. `--predicate-type` sets another type, for example to match the type of another signing recipe. The predicate stays empty, so a type whose schema requires members, such as SLSA provenance (`https://slsa.dev/provenance/v1`), gives a statement that tools which check the predicate refuse. A checksums file has no predicate type of its own, because the tool that signs it chooses the type, so `--predicate-type` with `--format checksums` is a usage error.

Each file begins with the layer subject and lists the artifacts in ascending order of ID. A layer with more artifacts than `--max-subjects` allows in one file is written over several files, each beginning with the layer subject. The files are named `podium-subjects-<n>.sha256` and `podium-statement-<n>.json`, and under `--public-key` each statement file has its `podium-statement-<n>.pae` and `podium-statement-<n>.mu` beside it. The payload of the `.pae` file is the statement file's bytes, its final line feed included.

Before it writes, the command removes the regular files of either name in `--out` whose first subject is this run's layer subject. It reads at most the first 64 KiB of each such file. These entries stay, so runs for several layer roots can share one `--out`:

- Files whose first subject is another layer subject.
- Files the command cannot read, or whose first subject it cannot read within that bound.
- Entries that are not regular files, such as symbolic links, directories, named pipes, and devices. The command neither reads nor follows them.

It removes the `.pae` and `.mu` files of each statement file it removes, when they are regular files.

The command creates each of its files under the lowest number whose name no entry of `--out` holds, and a statement file only under a number whose `.pae` and `.mu` names no entry holds either, and it creates a file only when no entry of that name exists. Two runs that write to one `--out` at the same time therefore write separate files. A file number does not identify a layer root. The command prints the path of each file it writes on standard output, one per line, and a signing step signs the files at those paths:

```
podium attest --root skills --commit HEAD --out attest-out > attest-files.txt
```

```
$ podium attest --root skills --commit HEAD --out attest-out
attest-out/podium-subjects-1.sha256
$ cat attest-out/podium-subjects-1.sha256
c07d...3b  .podium/layer/skills
9f2c...e1  finance/close-books@1.4.0
41aa...07  finance/ledger-mcp@2.0.1
```

#### Warnings and refusals

The command writes the `lint.non_portable_name` warning on standard error for each package whose ID or resource path holds a segment that is not a portable name, such as `aux`, `CON .txt`, or `GIT~1`. The warning does not change the exit status. [Checks that matter to curators](../managing/quality#checks-that-matter-to-curators) describes the rule.

A package whose ID holds a control character, a white space character, or a backslash has no subject name, so the layer that holds it cannot be attested. The command then names the package's path with those characters escaped, exits 1, and writes and removes no file. A package whose directory name holds a line feed is one such case.

| Exit code | Meaning |
|:--|:--|
| `0` | The files were written. |
| `1` | The layer root does not exist or is not a directory, `--commit` names no commit, `<dir>` lies below the top of its working tree under `--commit`, the commit holds no directory at the layer's path, the walk of the layer failed, a package has no subject name, the `--public-key` file cannot be read or holds no accepted key, or a file could not be removed or written. |
| `2` | Usage error: an unknown `--format`, a `--max-subjects` below 2, or below 3 with `--signed-time` or `--public-key`, a `--root` the rule above refuses, a `--predicate-type` or a `--public-key` that comes with `--format checksums`, a `--predicate-type` that is not an absolute URI, or more than one `<dir>`. |

### `podium attest init`

Writes `.github/workflows/podium-attest.yml`, a GitHub Actions workflow that signs the layers of the repository on each push to its default branch and publishes the signed state to the `podium/signed` branch, and prints the command that registers each layer.

```
podium attest init [<dir>] [--root <subpath>]... [--shared-workflow <owner>/<repo>] [--reusable] [--force]
```

| Flag | Effect |
|:--|:--|
| `<dir>` | Top of the repository's working tree. Default: the current directory. |
| `--root <subpath>` | A layer root of the repository. Repeatable. Each segment holds only ASCII letters, digits, `.`, `_`, and `-`. Default: the top of the repository. |
| `--shared-workflow <owner>/<repo>` | Write a workflow that calls `.github/workflows/podium-attest.yml` of that repository at `main`. |
| `--reusable` | Write the shared workflow that layer repositories call. Takes no `--root` and no `--shared-workflow`, and sends no request. |
| `--force` | Replace an existing workflow file. |

The command reads the `origin` remote and requests the repository's record from the GitHub API, as [`--trust-preset`](#trust-preset) does, for its visibility, its current name, and its default branch. When the request fails, the command writes the workflow for the branch that `refs/remotes/origin/HEAD` names and states that it could not read the visibility. For a private or internal repository, it prints the `gh attestation trusted-root` step and the registration with the explicit trust flags. Each value the printed commands interpolate is shell-quoted when it holds a character a shell gives a meaning. The workflow installs the `podium` release that wrote it, or 0.9.0 when that version is older. Before it runs the binary, it verifies the binary's build provenance attestation against the exact identity of the release workflow at the release tag, and the release's ECDSA P-384 signature over `SHA384SUMS` with the key the workflow carries, and compares the binary with the line of `SHA384SUMS` that names it. [Verifying a release](../deployment/operations/verifying-releases) describes the release files.

```
$ podium attest init --root skills
Wrote .github/workflows/podium-attest.yml
Commit the file and push it to main. Then register the layer:
  podium layer register --id <id> --repo https://github.com/acme/finance-skills --root skills --trust-preset github-actions
```

| Exit | Meaning |
|:--|:--|
| `0` | The file was written. |
| `1` | No file was written: `<dir>` is not the top of a working tree, the repository has no `origin`, the `origin` is not on `github.com`, the default branch is unknown, the file exists without `--force`, a symbolic link or no directory sits at `.github` or `.github/workflows`, or the write failed. |
| `2` | Usage error: more than one `<dir>`, a refused or repeated `--root`, a `--shared-workflow` that is not `<owner>/<repo>`, `--reusable` with `--root` or `--shared-workflow`, or an invalid `PODIUM_GITHUB_API_TIMEOUT`. |

[Sign on GitHub Actions](../signing-and-attestation/authors/github-actions) shows the workflow and explains each step.

### `podium attest import`

Copies signed bundles into the attestation directory of one layer and removes the bundles there that the import supersedes. The attestation directory is `.podium/attestations/` at the layer root, and the command creates `.podium` and `.podium/attestations` when they are absent. A symbolic link or an entry other than a directory at either path is refused, so the command never writes or removes a file outside the layer root.

```
podium attest import [<bundle-file>...] [--statement <file> --signature <file>]... [--dir <dir>] [--root <subpath>] [--commit <rev>] [--no-prune] [--public-key <file>]
```

| Flag | Effect |
|:--|:--|
| `<bundle-file>` | A file that holds one Sigstore bundle, or several in the JSON Lines format, one bundle on each line, which GitHub's attestation action writes. Repeatable. |
| `--dir <dir>` | Directory the layer root is resolved from. Default: the current directory. |
| `--root <subpath>` | The layer's registered `root` below `--dir`, under the rule of `podium attest`. |
| `--commit <rev>` | Read the layer's packages from the tree of this commit, as `podium attest --commit` does. The bundles are written to the directory on disk in either case. |
| `--statement <file>` | A statement file that `podium attest --format statement --public-key` wrote, paired with the `--signature` at the same position. Repeatable, and allowed beside `<bundle-file>` operands. Needs `--public-key`. |
| `--signature <file>` | The raw signature, made outside Podium, over the `.pae` file of the statement at the same position: the DER-encoded signature of an ECDSA key or the 4627 bytes of an ML-DSA-87 signature. Repeatable. |
| `--no-prune` | Write the bundles and remove nothing. The command then reads the layer only for the subject check of a `--statement` pair. |
| `--public-key <file>` | The PEM public key of a [key-based signer](../signing-and-attestation/registry/trust-policy#key-based-signers): an ECDSA P-256, ECDSA P-384, or ML-DSA-87 key, such as `cosign.pub`. A key-signed bundle is imported only with it, and only when its signature verifies under the key. |

For each `--statement` pair, the command reads the layer, refuses a statement whose subjects, apart from the signed-time subject, are not the layer's current subjects in the form `podium attest --format statement` writes them, with the current SHA-256 and SHA-384 digests, builds a key-signed bundle of version 0.3 from the statement and the signature, and imports it as a bundle file. The bundle's public key hint holds the key's identifier, and it carries no certificate, log entry, or timestamp. Podium never reads the signer's private key.

Each imported certificate-signed bundle has a DSSE signature that verifies under its leaf certificate's public key, and each imported key-signed bundle has one that verifies under the `--public-key` key; the command refuses any other bundle and then writes nothing. The pruning groups key-signed bundles by the key their signature verifies under, so an existing key-signed bundle of another key stays. It does not verify the certificate against a trusted root, so the check stops a corrupted or substituted signature and does not establish the signer. The command writes each bundle to `<hex>.sigstore.json`, where `<hex>` is the 64 lowercase hexadecimal digits of the SHA-256 digest of the bytes it writes. Before it writes, it removes the certificates that each RFC 3161 timestamp of the bundle embeds. Those certificates lie outside the timestamp's signature and outside the signed statement, and a verifier takes the authority's certificates from the trusted root, so the bundle verifies as before. The Python Sigstore library refuses a timestamp whose embedded certificates are not in DER order, and the removal keeps the bundle valid for every consumer. The command changes no other member, so the envelope, its signature, the certificate, and the log entry are the ones the signing tool wrote. A bundle whose timestamps embed no certificate keeps its bytes, and a bundle the command changed has another digest than the copy the signing tool stored, such as the copy in GitHub's attestation store.

After it writes, the command removes each `*.sigstore.json` file of the directory that it did not write in this run and that one of these cases describes:

- The file holds more than `PODIUM_ATTESTATION_MAX_BYTES` bytes, or it does not parse as a bundle.
- None of the bundle's subjects names a package of the layer with its current package digest, or the layer subject with the current layer digest. A subject that carries a `sha384` member matches only when that member equals the SHA-384 form of the current digest.
- The bundles this run wrote with the same predicate type and the same certificate issuer and identity together list every subject of the bundle that matches the layer.

The command reads the issuer and the identity from each bundle's certificate without verifying the bundle, and it cannot read the Sigstore instance of a bundle that way. It therefore treats bundles of two instances whose certificates carry one issuer and identity as bundles of one signer, and an import of one can remove a bundle of the other. A bundle of another signer, such as a scanner's, and a bundle of another predicate type stay while one of their subjects matches the layer. An entry that is not a regular file stays, and the command writes a warning that names it. When the directory holds more than `PODIUM_ATTESTATION_MAX_BUNDLES` bundle files after the run, the command writes a warning. It also writes a warning for each bundle it writes that lists no subject of the layer.

```
$ podium attest import attestation.jsonl --root skills --commit HEAD
wrote skills/.podium/attestations/5d1f...a2.sigstore.json
removed skills/.podium/attestations/9b07...c4.sigstore.json: the imported bundles of its signer and predicate type list its matching subjects
```

The command prints `wrote <path>` for each file it writes, `unchanged <path>` for a bundle whose file already holds its bytes, and `removed <path>` with the reason for each file it removes. It writes the `lint.non_portable_name` warnings of `podium attest`.

| Exit code | Meaning |
|:--|:--|
| `0` | The bundles were written and the directory was pruned. |
| `1` | An input cannot be read, holds no bundle, holds a bundle that does not parse, that has no leaf certificate, whose signature does not verify under its leaf's key, whose timestamp does not parse, or that exceeds `PODIUM_ATTESTATION_MAX_BYTES`, the `--public-key` file or a file of a `--statement` pair cannot be read, a statement's subjects differ from the layer or its signature does not verify, `.podium` or `.podium/attestations` is a symbolic link or no directory, or the layer cannot be read or holds a package with no subject name. The command then writes and removes no file. The command also exits 1 when it cannot create the directory or write or remove a file. |
| `2` | Usage error: no `<bundle-file>` and no `--statement`, a number of `--statement` flags that differs from the number of `--signature` flags, a `--statement` without `--public-key`, a `--root` that `podium attest` refuses, or a `PODIUM_ATTESTATION_MAX_BYTES` or `PODIUM_ATTESTATION_MAX_BUNDLES` value outside its form or range. |

### `podium attest check`

Compares the bundles in a layer's attestation directory with the layer's packages, so a signing workflow or a pull-request check finds content that no bundle covers before registry ingest does.

```
podium attest check [<dir>] [--root <subpath>] [--commit <rev>] [--requirements <file>] [--trusted-root <instance>=<file>]...
```

| Flag | Effect |
|:--|:--|
| `<dir>` | Directory the layer root is resolved from. Default: the current directory. |
| `--root <subpath>` | The layer's registered `root` below `<dir>`, under the rule of `podium attest`. |
| `--commit <rev>` | Read the layer's packages from the tree of this commit. The command also lists each package whose files on disk differ from the commit, with the paths that differ, and each `DOMAIN.md` or `.layer-config` file that differs. |
| `--requirements <file>` | Verify each bundle against the requirements of a requirements file, which `podium layer show <id> --requirements` writes. A key-based signer verifies a key-signed bundle under its `public_key` with no trusted root and no signed-time bound. |
| `--trusted-root <instance>=<file>` | The trusted root of a Sigstore instance that a signer of the requirements file names. Repeatable. |

The command reads the bundles from the attestation directory on disk in every case, because a signing workflow imports its bundles before it commits them. It refuses a symbolic link or an entry other than a directory at `.podium` or `.podium/attestations`. It passes when a bundle lists the layer subject with the current layer digest and each package of the layer has a subject with its name and package digest. For each package without one, it prints the subject name, the package digest, whether the package resolved, the `type`, `sensitivity`, `deprecated`, and `replaced_by` values that the package digest frames, and each digest under which a bundle lists that name. A reviewer reads those values to see what a signature over the package would attest:

```
$ podium attest check --root skills
note: no signature was verified; --requirements <file> verifies each bundle against a layer's requirements
missing: no bundle lists finance/close-books@1.4.0 with the package digest sha256:41aa...07
  state: resolved
  type: "skill"
  sensitivity: "high"
  deprecated: false
  replaced_by: ""
  listed with: sha256:9f2c...e1
```

Without `--requirements`, every bundle that parses counts, and the command verifies no signature. With `--requirements`, the command verifies each bundle under the acceptance conditions, the identity comparison, and the source and ref bindings that the registry applies, and counts only a bundle that a signer of the covering requirement accepts and whose predicate type matches the requirement's. A file of several requirements also fails the check for each package that no accepted bundle of an additional requirement lists, unless that requirement is optional, and prints `missing: no bundle of requirement <n> lists <subject> with the package digest <digest>`. It prints `refused: <file>: <reason>` for each bundle that no requirement accepts, with one of the refusal reasons `parse`, `media_type`, `payload`, `reserved_subject`, `timestamp_condition`, `time`, `chain`, `certificate_timestamp`, `log_entry`, `signature`, `issuer`, `identity`, `source_binding`, `ref_binding`, `predicate_type`, or `crypto_profile`. `crypto_profile` marks a bundle that meets every other condition and that the command's own `cnsa2` [cryptography profile](configuration#refusals-at-use) refuses, by its signer or by a subject without a `sha384` digest, as the registry does under its profile. When the requirements refuse a bundle for different reasons, the command prints the reason that comes last in that list. A file that does not parse is a warning and counts as no bundle. A file over `PODIUM_ATTESTATION_MAX_BYTES` and a directory with more than `PODIUM_ATTESTATION_MAX_BUNDLES` bundle files fail the check.

The trusted root of each instance comes from these sources:

- The `public-good` instance takes the file that `PODIUM_ATTESTATION_TRUSTED_ROOT_FILE` names. Without it, the command refreshes the root once through the Sigstore TUF repository under `PODIUM_SIGSTORE_ROOT_REFRESH_TIMEOUT`, keeps it in `~/.podium/sigstore/public-good/`, and uses the copy there or the embedded root when the refresh fails, under `PODIUM_SIGSTORE_ROOT_MAX_AGE`. A binary built from source counts its embedded root as older than any limit.
- `--trusted-root github=<file>` gives GitHub's instance its root, the line for GitHub's instance from `gh attestation trusted-root`.
- `--trusted-root <name>=<file>` gives another instance its root. The command reads no `registry.yaml`, so it requires a transparency log entry when the root lists a transparency log and a signed certificate timestamp when the root lists a certificate transparency log, and it verifies every instance with the [timestamp option](configuration#timestamp-option) `optional`.

A signer whose instance has no trusted root refuses the requirements file.

The command writes the `lint.non_portable_name` warnings of `podium attest`, which change no exit status.

| Exit code | Meaning |
|:--|:--|
| `0` | The check passed. |
| `1` | A package or the layer subject has no subject in a counted bundle, a bundle file or the directory exceeds a limit, `.podium` or `.podium/attestations` is a symbolic link or no directory, a package has no subject name, or the layer, the requirements file, or a trusted root cannot be read or is refused, including a `public-good` root past its maximum age. |
| `2` | Usage error: more than one `<dir>`, a `--root` that `podium attest` refuses, a `--trusted-root` value that is not `<instance>=<file>` or that names an instance twice, or a setting value that is out of its range. |

---

## Sync and materialization

### `podium sync`

Materializes the caller's effective view to disk through the configured harness adapter. `podium sync` is also a dispatcher: a first argument of `override` or `save-as` runs the matching subcommand below.

```
podium sync [--registry <url-or-path>] [--target <path>] [--harness <name>]
            [--profile <name>] [--config <path>]
            [--include <pattern>] [--exclude <pattern>] [--type <t1,t2>]
            [--overlay <path>] [--on-unparseable keep|remove]
            [--watch] [--dry-run] [--preview] [--check] [--json]
```

| Flag | Effect |
|:--|:--|
| `--registry <url-or-path>` | Registry server URL or filesystem path. Defaults to the merged `sync.yaml`. |
| `--target <path>` | Destination directory. Default: the current directory. |
| `--harness <name>` | Override the configured harness. |
| `--profile <name>` | Use a named profile from `sync.yaml`. |
| `--config <path>` | Run one sync per entry in a `sync.yaml` `targets:` list. Each entry is `kind: workspace` (the default, a project-files layout) or `kind: marketplace` (a git-repo distribution Podium renders). A marketplace target's `workflow` supplies the operator commands that clone and push. |
| `--include <pattern>` | Glob to include, matched against canonical artifact IDs, optionally followed by a layer qualifier. Repeatable. See [Layer-qualified includes](#layer-qualified-includes). |
| `--exclude <pattern>` | Glob to exclude. Applied after include. Repeatable. An exclude pattern takes no layer qualifier. |
| `--type <t1,t2,...>` | Restrict to a comma-separated list of artifact types. |
| `--overlay <path>` | Workspace overlay path watched alongside the registry. The command lists and records an artifact the overlay serves under the layer `overlay`, whatever the directory is called. |
| `--on-unparseable keep\|remove` | What a filesystem-source sync does with the previous output of an artifact whose manifest does not parse. See [Previous output of an unparseable artifact](#previous-output-of-an-unparseable-artifact). |
| `--watch` | Run continuously. Re-materialize on registry change events, or on fsnotify events against a filesystem source. Against a registry, a dropped event stream reconnects and resumes after the last event received, on whichever replica it reaches. |
| `--dry-run` | Print the resolved set; write nothing. |
| `--preview` | Print the scope-preview aggregate counts and exit; write nothing. Requires a server-source registry, because the counts come from `GET /v1/scope/preview`. |
| `--check` | Validate the merged `sync.yaml` and report warnings: unresolved profiles, malformed globs, target/profile collisions, and invalid `listing_budgets` entries. With `--config`, validate every target in the named file and materialize none. |
| `--json` | Structured envelope output, for piping to `jq`. |

The lock file is written to `<target>/.podium/sync.lock`, at version 2. Each entry records one materialized file: the artifact's `id`, `version`, `content_hash`, `layer`, and `type`, where `layer` names the layer whose copy the sync wrote, or `overlay` for an artifact the workspace overlay serves, the `materialized_path`, and, for a path shared with the operator, `merge` (`json` for a JSON config merge, `inject` for a marker-based inject). An artifact whose author attestation check accepted a bundle also records `package_digest` and `attestations`, and a version 1 lock is read as before. `package_digest` is the SHA-384 form, `sha384:` followed by 96 hexadecimal digits, when a subject that met a requirement carries a `sha384` member, and the SHA-256 form, `sha256:` followed by 64 digits, otherwise, such as for a bundle that the generated GitHub signing workflow signs over a checksums file. A filesystem-source sync and a server-source sync of one directory record the same value. Sync does not compare the recorded value when it reads the lock, so a lock that team members on 0.8.0 and 0.9.0 sync together changes forms between their runs. An artifact whose every output another artifact replaced records one entry with no `materialized_path`, as [Artifacts that write one output](#artifacts-that-write-one-output) describes. The top-level member `delivery_record: 3` is the record version floor, which the lock carries once the target has written an artifact from a version 3 or version 4 delivery record; see [Record version floor](#record-version-floor). See [Author attestation in `podium sync`](../signing-and-attestation/consumers/podium-sync). An entry for a file sync writes whole also records `file_hash`, the `sha256:<hex>` digest of the file's bytes. The next sync deletes an out-of-scope file only when its bytes still match `file_hash`, and names a file it leaves in place on standard error. A `kind: marketplace` target fails instead of keeping such a file. See [Removal of out-of-scope files](../consuming/selective-materialization#removal-of-out-of-scope-files).

#### Exit status

| Status | Cause |
|:--|:--|
| `1` | The run refused a record under the author attestation check, the request binding, or the well-formed rule, a version 2 record or a record below the [record version floor](#record-version-floor) failed the target (see [Author attestation in `podium sync`](../signing-and-attestation/consumers/podium-sync)), the run dropped an artifact (see [Dropped artifacts](#dropped-artifacts)), the listing estimate exceeded its budget or an entry exceeded `max_entry_chars` under `check: error` (see [Listing budget](#listing-budget)), a delivery check failed on a one-shot sync, a `--config` target failed, or a `sync.yaml` scope failed to load on a `listing_budgets` value of the wrong YAML type. Under `--watch`, the command exits 1 on interrupt when any cycle it reported failed, dropped an artifact, or reported a listing excess or an entry that exceeded `max_entry_chars` under `check: error`. |
| `2` | A scope that the run refuses as configuration (`config.invalid`): an exclude pattern with a layer qualifier, an include whose qualifier breaks the [layer ID rule](../deployment/content/layers#layer-ids), or two layer-qualified includes that select two layers for one ID. The consumer trust policy did not load (`config.attestation_policy_unavailable`), including when a `sync.yaml` scope or the `--config` file exists and cannot be read, is not valid YAML, holds a value the schema does not accept, holds a key the schema does not know, such as the removed `defaults.require_layer_verification`, or holds a YAML anchor or alias, `--on-unparseable`, `PODIUM_SYNC_ON_UNPARSEABLE`, or `defaults.on_unparseable` holds a value other than `keep` or `remove`, the signature policy or the verification key set did not resolve (see [Delivery verification](#delivery-verification)), or the `listing_budgets` entry for the run's harness is invalid. The entry check covers `--preview`, and a run that sets no harness runs the `none` adapter, so a `listing_budgets.none` entry exits 2 on it. |

A drop and a listing report under `check: error` each add a cause for exit status 1 and leave the command's other exit statuses unchanged.

#### Copies in several layers

An artifact ID can exist in several registry layers. Against a server source, the sync manifest lists one entry per ID, the copy of the caller's serving layer, with the layer it comes from and the overridden layers. `podium sync` loads each entry by naming the entry's layer, so the record it writes is the copy the manifest named, and the request binding checks that a version 3 or version 4 record frames that layer. Every load names delivery record version 4, the highest version this release implements, and receives version 4 from a registry whose signing key is ML-DSA-87 and version 3 from a registry whose signing key is Ed25519, whatever the request names. Both versions frame the layer. The entry's layer comes from the registry's sync manifest, so the load names it implicitly. A layer that a qualified include, a qualified `podium sync override --add`, or the `toggles.add` entry that such an `--add` records names is named explicitly.

When the layer that serves an ID differs from the layer the target's previous lock records for it, the command writes a line on standard error and continues:

```
finance/ap/pay-invoice: served from alice-personal (was team-finance)
```

The layer of an ID that the workspace overlay serves is `overlay`, whatever the overlay directory is called, against a server source and a local catalog alike. An overlay artifact that replaces the copy the previous lock records writes `<id>: served from overlay (was <layer>)`, and the removal of that overlay package writes `<id>: served from <layer> (was overlay)`. A sync whose overlay serves the same IDs as the previous lock writes no line. The line is the only report of an overlay replacement, which no consumer rejects.

Under `--dry-run --json`, each entry of `artifacts` carries `overrides`, the overridden layers of the entry, absent when the entry overrides no layer.

A registry before 0.8.0 serves version 2 records, which frame no layer, and so does a 0.8.0 registry to a request whose record-version header a party on the network path removed. `podium sync`, `podium sync override`, and a marketplace render refuse every version 2 record with `materialize.request_mismatch`, the constraint `delivery_record`, `served: 2`, and `required: 3`, and the refusal fails the target before it writes anything. Upgrade the registry to 0.8.0 or later before the consumers move to 0.9.0.

##### Record version floor

A target whose lock records the top-level `delivery_record: 3` holds a record version floor. The lock gains the member when a run writes an artifact from a version 3 or version 4 record, and every later run keeps it, a manual sync and a run whose view is empty included. A run that writes from version 4 records also writes `delivery_record: 3`, so a teammate on 0.8.0 can keep syncing the lock. Every record this release accepts meets the floor of 3, because this release refuses every version 2 record whatever the lock records. The floor matters to a 0.8.0 `podium sync`, which accepts version 2 records elsewhere and refuses them for a target whose lock records the floor. A release before 0.8.0 drops the member when it rewrites the lock.

A record below the floor fails the target before it writes anything, with `materialize.request_mismatch`, the constraint `delivery_record`, `served` holding the record's version, and `required` holding the floor, and the message names the floor in the lock.

When a 0.8.0 `podium sync` must materialize the target from a registry restored to a release before 0.8.0, remove the `delivery_record: 3` line from the top level of the target's `.podium/sync.lock`. The artifact entries stay as they are. See the [upgrade notes](../deployment/operations/upgrade-notes).

A top-level `delivery_record` of 4 refuses every version 3 record, with `served` holding the record's version and `required: 4`, and the next run keeps it. This release writes no such floor. A top-level `delivery_record` that holds an integer above 4 is a floor that a later release of `podium sync` recorded. This release cannot honor it, so a sync of the target from any source, `podium sync override`, a `--watch` cycle, and a marketplace render refuse the target before they send any request, with `materialize.record_version_unsupported`, `served` holding the lock's value, and the upgrade notice. The command exits 1 and leaves the lock and the target as they are. Update `podium` to a release that implements that record version. A later release writes such a floor as a YAML integer in a lock of version 2, which this release reads. A value of 0, 2, or a negative integer records no floor, and the next write of the lock replaces it.

##### Layer-qualified includes

An include pattern can end in a layer qualifier, `@layer:<layer-ref>`, such as `finance/ap/pay-invoice@layer:team-finance` or `finance/**@layer:team-finance`. `<layer-ref>` is the layer ID written as it is. The [layer ID rule](../deployment/content/layers#layer-ids) admits only lowercase letters, digits, `-`, `_`, and `.`, so a layer ID needs no encoding, and a qualifier that holds any other character, such as `%`, `~`, or an uppercase letter, is refused. The qualifier is lowercase.

- A qualified include selects the named layer's copy of each matching ID that the caller can see, in place of the copy of the serving layer, and the sync loads that copy by naming the layer.
- A qualified include of a layer that holds no copy of a matching ID selects nothing for that ID. An unqualified include that also matches the ID still selects the serving copy.
- The workspace overlay does not replace the copy that a qualified include selects, nor the copy that a `toggles.add` entry recording a layer selects.
- Against a local catalog, a qualified include selects the named layer's copy even when a higher-precedence layer overrides it, which is the copy a server started on the same directory serves for the include, and the lock records the named layer. The `overridden:` line then names the named layer's copy as the kept one and each other copy as overridden.
- Two qualified includes that select copies from two layers for one ID make the run exit 2, and the message names the ID.
- An exclude pattern with a qualifier, and a qualifier that breaks the layer ID rule, make the run exit 2 with `config.invalid` before any request.

`scope.include` in the lock records each pattern verbatim, a qualified one included. A release before 0.8.0 reads a qualified include as a glob that matches nothing.

#### Config targets

`--config` runs each target in the named file's `targets:` list in turn.

- Combined with `--watch`, `--config` starts no watch loop. Each `kind: workspace` target syncs once and the command exits.
- A `kind: marketplace` target under `--watch` fails the run with `config.invalid` before any target renders.
- A `kind: marketplace` target renders the harness-native git-repo distribution into its `target` directory through the fixed `prepare`, `render`, `publish` pipeline. Podium owns the `render` phase. The target's `workflow` supplies the `prepare` and `publish` commands, which clone the repository into the working directory and push the rendered result to the remote.
- The marketplace fields are reachable only through the `--config` path: the git remote and branch, the harness set, the commit message, the plugins, and the publishing identity.

See [Publishing marketplace repositories](../deployment/content/publishing) for the model and the worked examples.

#### Dropped artifacts

Against a local catalog, `podium sync` drops the artifacts the table below lists and reports each one on standard error, in the format `podium layer reingest` uses, with the ID and the reason quoted as [`podium lint`](#podium-lint) describes:

| Cause | Artifact dropped | Report line |
|:--|:--|:--|
| An `ARTIFACT.md` or `SKILL.md` frontmatter does not parse | The artifact that holds the file. | `rejected: <id> (ingest.invalid_artifact): <reason>` |
| An `ARTIFACT.md` declares `extends:` | The declaring artifact. | `rejected: <id> (ingest.invalid_artifact): <reason>` |
| An `ARTIFACT.md` declares a removed type (`command` or `context`) | The declaring artifact. | `rejected: <id> (ingest.invalid_artifact): <reason>` |
| An `mcp-server` declares a `name` that is not 1 to 64 ASCII letters, digits, `_`, or `-` | The declaring artifact. | `rejected: <id> (ingest.invalid_artifact): <reason>` |
| A canonical ID holds a control character | The artifact at that ID. | `rejected: <id> (ingest.invalid_artifact): <reason>` |
| A canonical ID is longer than 1024 characters | The artifact at that ID. | `rejected: <id> (ingest.invalid_artifact): <reason>` |

The rules below apply to every drop in the table:

- The command materializes every other artifact, writes the lock file without the dropped artifact except as [Previous output of an unparseable artifact](#previous-output-of-an-unparseable-artifact) describes, and exits 1.
- `--dry-run` reports the drop and exits 1 without writing.
- The drops happen in the order of the table, so an `ARTIFACT.md` that declares both `extends:` and a removed type reports the `extends:` reason, and an ID that holds a control character and is longer than 1024 characters reports the control character. The drops happen before the command chooses among the copies of an ID, so a dropped artifact overrides no other copy: the other copy of its ID is materialized, and no `overridden:` line is printed for it.
- Under `--config`, a target that dropped an artifact counts as a failed target, and the command exits 1. This includes a `kind: workspace` target under `--check`. A target's workflow still runs before the target is marked failed.
- `--check` without `--config` validates `sync.yaml` only and reports no drop. A `kind: marketplace` target under `--check` renders nothing.
- Under `--json`, the report stays on standard error.
- Under `--watch`, each cycle prints its report. A cycle still running when the interrupt arrives can finish without a report, and the next `podium sync` reports its drops.

#### Artifacts that write one output

The built-in adapters name an output by the last segment of the artifact's ID, or by the `name` of an `mcp-server`, so `dev/plain` and `ops/plain` both write `.claude/agents/plain.md`, and two `mcp-server` artifacts named `db` both write `mcpServers.db` in `.mcp.json`. When such IDs resolve to one consumer trust policy rule, which includes every ID of a run with no policy, or to different rules none of which is `require`, `podium sync` writes them in ascending byte order of the ID, so the output of the ID that sorts last replaces the others:

- A file and an owned directory, such as `.claude/skills/pay/`, hold only the output of that ID. A file that a replaced ID bundles in the directory is not written. A file that an earlier sync wrote for a replaced ID is removed by the stale-file cleanup when its bytes match the `file_hash` its lock entry records. A lock written by 0.7.0 records no `file_hash`, so after an upgrade such a file stays in the directory, the first sync names it on standard error, and it is deleted by hand.
- A named entry of a shared file, such as `mcpServers.db` in `.mcp.json`, `.cursor/mcp.json`, or `.gemini/settings.json`, `mcp.db` in `opencode.json`, or `[mcp_servers.db]` in `.codex/config.toml`, holds only that ID's entry. The entries are never merged, so the file holds one entry under the name and still parses. A replaced ID's entry leaves its fragment, and the rest of the fragment is written. A TOML inject block from which the replaced table cannot be cut as text, such as one that defines its tables through dotted keys or inline tables, is left out whole, so the replaced ID loses the other tables of that block as well. The command then prints `warning: materialize.output_conflict (entry): <id> loses its whole block in <file>, because the tables another ID replaces could not be cut from it`, and the output record lists none of that block's tables under the ID. The built-in adapters write one table per block, so they never produce such a block.
- The command writes one line per such output on standard error and continues. The line does not change the exit status:

  ```text
  warning: materialize.output_conflict (file): ops/plain replaces the output of dev/plain at .claude/agents/plain.md
  ```

  The constraint in parentheses is `file`, `entry`, or `directory`. Each ID in the line is quoted as [`podium lint`](#podium-lint) describes. When one of the rules is `warn` and the IDs resolve to different rules, the command also prints the warning of the contest, such as `warning: dev/plain: materialize.output_conflict (constraint file)`.
- The listing and the lock file record the output under the ID that sorts last alone. A replaced ID that loses every output stays in the listing with no paths, and the lock file keeps one entry for it with no `materialized_path`. That entry records the ID's `version`, `layer`, `package_digest`, and `attestations`, so the next sync compares its signers and applies `pin_signers` to it as to any other ID, and the stale-file cleanup reads nothing from it. Under a policy that keeps the output record `.podium/outputs.json`, the record lists it under that ID alone, so `podium output release` of a replaced ID removes nothing of its output.

When one of two IDs under different rules is under `require`, the IDs contest the output instead, as [Output ownership](../signing-and-attestation/consumers/podium-sync#output-ownership) describes. To write both artifacts, rename one of them or give the `mcp-server` a distinct `name`. To choose the one that is written, exclude the other ID from the scope of the target.

#### Copies of one ID in several layers

Two registry layers of a local catalog that contribute the same ID hold two copies of it. `podium sync` keeps the copy of the highest-precedence layer that holds the ID, which is the copy a server started on the same directory serves, and records that layer in the lock file. It names each overridden copy on standard error:

```text
overridden: <id> in layer "<overridden layer>"; the copy of layer "<kept layer>" is kept
```

An overridden copy is no drop and does not change the exit status. `--dry-run`, `podium sync override`, a `--config` target, and a marketplace render print the same line, and under `--config` an overridden copy does not make a target fail. `podium lint` reports each overridden copy with the warning `lint.shadowed_artifact`.

A sync against a server reports no drop, because the server rejected the artifact at ingest.

##### Previous output of an unparseable artifact

An unparseable manifest is usually a file in the middle of an edit. `--on-unparseable` selects what a filesystem-source sync does with the output an earlier run wrote for an artifact dropped because its frontmatter does not parse. The flag takes precedence over `PODIUM_SYNC_ON_UNPARSEABLE`, which takes precedence over `defaults.on_unparseable` in the merged `sync.yaml`. The default is `keep`. A value other than `keep` or `remove` exits 2 with an error that names its source.

- Under `keep`, when the target's lock file records the artifact from an earlier run, the command leaves the files that run wrote for it, including its entries in shared files such as `.mcp.json`, and its lock entry unchanged. It reconciles every other artifact as usual, and the report line reads `rejected: <id> (ingest.invalid_artifact): <reason>; the previous sync output was kept`. Under `--dry-run`, the line ends `; the previous sync output would be kept`. An artifact the lock file does not record gets no files. An artifact whose lock entry records no `materialized_path`, because another artifact replaced its every output, keeps that entry, and its line carries no such ending, because it has no output to keep.
- `keep` applies only while the previous output still belongs in the target: the earlier run used the same harness, the artifact passes this run's scope and toggles, and no artifact this run materializes takes the previous output over. An artifact takes it over when it writes a file the previous output holds whole, or a configuration-merge entry under the key the previous output holds in that file, such as an `mcpServers` server of the same name, or a table that the previous output's inject block defines, such as `[mcp_servers.<name>]` in `.codex/config.toml`. Another artifact's entry in a shared configuration-merge or inject file, such as `.mcp.json`, does not take the previous output over. The type filter reads the type the lock entry records, because the unparseable manifest names none, and an entry written before the lock recorded `type` fails any non-empty type filter. Otherwise the command removes the previous output, as under `remove`.
- When another copy of the ID parses, from a lower-precedence layer or the workspace overlay, the command materializes that copy.
- Under `remove`, the command removes the previous output, as it does for the other drops.
- Under either value, the artifact counts as a drop for the exit status, `--dry-run`, `--config` targets, and `podium sync override`.
- Every other drop in the table always removes the previous output.
- The setting has no effect on a sync against a server. The registry never stores the unparseable version and keeps serving the earlier one, so the sync receives that version and drops nothing.

#### Listing budget

`podium sync` estimates the size of the skill listing that each `kind: workspace` target contributes to its harness and compares the estimate with the budget that `listing_budgets` in `sync.yaml` sets for the target's adapter. [Listing budget](../consuming/configure-your-harness#listing-budget) describes the estimate, the keys, and their defaults. The check never changes what sync writes.

The command writes each excess and each entry above `max_entry_chars` on standard error, with or without `--json`. Under `check: warning`, the default, each line carries the `warning: ` prefix:

```
warning: listing: claude-code listing estimate is 9120 characters against a configured budget of 8000 (64 entries)
warning: listing: finance/close/reconcile description is 1610 characters, above max_entry_chars 1536
```

Under `--json`, the envelope carries a `listing` member:

```json
"listing": {
  "harness": "claude-code",
  "budget_chars": 8000,
  "cost_chars": 9120,
  "entries": 64,
  "over": true,
  "check": "warning",
  "oversized": [{"id": "finance/close/reconcile", "chars": 1610}]
}
```

`over` reports whether the cost exceeds `max_chars`. `oversized` lists the entries above `max_entry_chars` in ID order, as `{"id": ..., "chars": ...}`, and is empty when `max_entry_chars` is unset. `max_entry_chars` defaults to `1536` for `claude-code` and is unset by default for every other adapter. The member is `null` when the run computes no listing: under `check: off`, for the `none` adapter, for an adapter for which no type in `types` counts, and for an offline-first run that leaves the existing output in place.

Under `check: warning`, a report leaves the exit status unchanged. Under `check: error`, a report fails the run as a drop does:

- A one-shot sync writes the target and exits 1. `--dry-run` prints the resolved set and exits 1.
- Under `--watch`, a cycle that reports an excess or an oversized entry prints its report and the watch continues. The command exits 1 on interrupt.
- Under `--config`, the estimate runs for each `kind: workspace` target, including under `--check`, and a target that reports an excess or an oversized entry counts as a failed target after its workflow runs. A `kind: marketplace` target gets no estimate.
- `podium sync override` reports the listing of its re-materialization, as [`podium sync override`](#podium-sync-override) describes.

An invalid `listing_budgets` entry for the run's harness exits 2 before the view is resolved, and the message names the adapter and, when a key holds an invalid value, the key. An invalid entry for another adapter does not affect the run. `podium sync --preview` validates the `listing_budgets` entry for the run's harness and exits 2 on an invalid one, but it computes no listing and prints no report. `podium sync --check` without `--config` computes no listing and reports every invalid entry as a warning. A `--config` run resolves `listing_budgets` from the `sync.yaml` scopes, discovering the workspace from the `.podium/` directory that holds the configuration file, and an invalid entry for the harness of any `kind: workspace` target exits 2 before the first target runs, with or without `--check`.

#### Delivery verification

Against a server source, `podium sync` runs the delivery check on every record it loads:

- It recomputes `delivery_hash` from the bytes it received.
- It checks every fetched manifest document and bundled-resource body against its `content_hash` and, in a version 3 record, against its `content_digest`.
- It applies its signature policy to `delivery_signature`.

[Verifying a response](http-api#verifying-a-response) states the procedure. A filesystem-source sync runs no delivery check and needs no key material.

**Policy and key resolution.** Sync resolves its signature policy from `PODIUM_VERIFY_SIGNATURES`, then `defaults.verify_signatures` in `sync.yaml`, then the default `always`. It resolves its verification key set from `PODIUM_SIGNATURE_VERIFY_KEY`, and otherwise from the `public:` and `verify:` lines of the key file at `PODIUM_SIGN_KEY_PATH` (default `~/.podium/standalone/registry-signing.key`). A variable set to the empty string counts as unset.

Sync verifies with the registry-managed verifier. It does not read `PODIUM_SIGNATURE_PROVIDER`, which `podium sign`, `podium verify`, and `podium-mcp` read.

| Registry | Setup the sync needs |
|:--|:--|
| A standalone registry on the same machine | None. Sync resolves the registry's key file. |
| Any other registry | Set `PODIUM_SIGNATURE_VERIFY_KEY`. |
| A registry with signing off | Set `PODIUM_VERIFY_SIGNATURES=never`. |

**When resolution happens.** An invocation resolves the policy and the verification key set at most once, immediately before its first request to a server source for the caller's effective view. It resolves them whether or not that view lists any artifact. An invocation that sends no such request resolves nothing and reads no signing variable. `podium sync --preview` is one such invocation: it requests the scope preview, which returns aggregate counts and no artifact of the view.

**Resolution failure.** Sync refuses to continue when the policy is `always` and no usable key resolves, which the message names as `config.signature_provider_unavailable`. It also refuses when the policy value is neither `never` nor `always`. In both cases sync sends no request to the registry, prints `error: <message>`, and exits with status 2. What the invocation completed before that point stands:

| Run | Effect of the refusal |
|:--|:--|
| `--config` | Stops at the target whose load resolved, after the earlier targets have run and after any operator `prepare` phase that target runs before its load. Prints `target <id>: error: <message>`. |
| `podium sync override` | Keeps the toggle change it recorded in the lock. |
| `--watch` | Exits without subscribing to change events. |

**Check failure.** A record that fails the check fails that target's materialization with `materialize.content_hash_mismatch`, `materialize.signature_invalid`, or `materialize.signature_missing`. Sync writes no file and no lock for the target.

| Run | Effect of a failed check |
|:--|:--|
| One-shot sync | Exits with status 1. |
| `--config` | Counts the target as failed and continues with the remaining targets. |
| `--watch` | Reports the failed cycle and keeps watching. Exits with status 1 on interrupt. |
| `podium sync override` | Records its toggle change in the lock before it materializes, so a refused record leaves that toggle change in the lock. It writes no artifact file and no other lock change. |

**Routes that resolve.** The routes below resolve the policy and key set against a server source. A route that does not resolve reads no signing variable.

| Route (server-source registry) | Resolves |
|:--|:--|
| `podium sync`, one-shot or `--dry-run`, cache mode other than `offline-only` | Yes |
| `podium sync`, cache mode `offline-only` | No; the run fails with `network.offline_cache_miss` |
| `podium sync --preview` | No |
| `podium sync --check` without `--config` | No |
| `podium sync --watch`, cache mode other than `offline-only` | Yes, on the first cycle; a refusal opens no event stream |
| `podium sync --watch`, cache mode `offline-only` | No; each cycle fails with `network.offline_cache_miss` and the event stream opens |
| `--config`, `kind: workspace` target, cache mode other than `offline-only` (`--check` and `--dry-run` included) | Yes |
| `--config`, `kind: workspace` target, `offline-only` | No |
| `--config`, `kind: marketplace` target, live or `--dry-run`, any cache mode | Yes |
| `--config`, `kind: marketplace` target, `--check` | No |
| Batch `podium sync override` without `--dry-run`, with a registry, any cache mode | Yes, when it re-materializes, after it writes the lock |
| Batch `podium sync override --dry-run` | No |
| Interactive `podium sync override`, with or without `--dry-run`, any cache mode | Yes, before the checklist |
| Any route against a filesystem source, `podium sync save-as`, `podium profile edit`, or `podium config show` | No |

### `podium sync override`

Toggles artifacts on or off in a materialized target without editing `sync.yaml`. Toggles persist across watcher events and clear on the next manual `podium sync`.

```
podium sync override                              # TUI checklist
podium sync override --add <id>                   # repeatable
podium sync override --add <id>@layer:<layer-ref> # one layer's copy
podium sync override --remove <id>                # repeatable
podium sync override --reset                      # clear all toggles
podium sync override --add <id> --dry-run
```

| Flag | Effect |
|:--|:--|
| `--add <id>` | Artifact ID to materialize on top of the profile. Repeatable. `<id>@layer:<layer-ref>`, with the layer ID as [Layer-qualified includes](#layer-qualified-includes) describe, materializes that layer's copy in place of the serving copy. |
| `--remove <id>` | Artifact ID to drop from the profile. Repeatable. It takes a bare ID, because a target holds one copy of an ID, and an ID with a qualifier is refused. |
| `--reset` | Clear all toggles. |
| `--dry-run` | Resolve and report. Writes nothing, runs no re-materialization, and reports no drop. |
| `--target <path>` | Materialized directory. Default: the current directory. |
| `--registry <url-or-path>` | Registry for the toggle's materialization. When unset: `PODIUM_REGISTRY`, then the merged `sync.yaml`. |
| `--harness <name>` | Adapter for the toggle's materialization. When unset: `PODIUM_HARNESS`, then the harness recorded in the target's lock file, then the merged `sync.yaml`, then the built-in `none` adapter. |
| `--on-unparseable keep\|remove` | What the re-materialization does with the previous output of an artifact whose manifest does not parse, as for [`podium sync`](#previous-output-of-an-unparseable-artifact). An invalid value exits 2 before any toggle is recorded. |

With no flags, the command opens an interactive checklist.

A `toggles.add` entry of the lock records `layer` when its `--add` named a layer, and the toggle lists print such an entry as its qualified reference. An `--add` of a copy the target already holds from the same layer is a no-op with a warning, and an `--add` that names another layer replaces the earlier toggle of the ID. A toggle whose layer holds no copy of the ID that the caller can see adds nothing. A release before 0.8.0 ignores the toggle's `layer` and reads the toggle as a bare ID. The re-materialization sends the caller's credential, as `podium sync` does.

When a registry is configured, override re-materializes the target through the same composition as `podium sync`. Against a local catalog, an `ARTIFACT.md` or `SKILL.md` whose frontmatter does not parse, or an `ARTIFACT.md` that declares `extends:` or a removed type drops the artifact. The command then prints the same `rejected: <id> (ingest.invalid_artifact): <reason>` line for each dropped artifact, keeps the recorded toggles, and exits 1. It prints an `overridden:` line for each copy that another layer's copy overrides, which does not change the exit status.

The re-materialization also reports the [listing budget](#listing-budget) of the harness. Under `check: error`, an excess or an oversized entry exits 1 and keeps the recorded toggles. Before it records a toggle, an override that re-materializes validates the `listing_budgets` entry for its harness, and an invalid entry exits 2 with no toggle recorded. An override that does not re-materialize validates no entry and computes no listing. `--dry-run`, an override with no registry, and an interactive checklist that is cancelled, saves no change, or runs with neither a terminal nor piped commands are such overrides. A `sync.yaml` that does not load, including on a `listing_budgets` value of the wrong YAML type, is ignored as before: the registry and the harness come from the flags, the environment, or the lock, and the listing uses the default budget.

### `podium output release`

Ends the hold of an ID on the output of a destination: removes every unit of the ID from the output record `.podium/outputs.json` of that destination, reserved or present, and deletes the output of that ID that is still there.

```
podium output release <id> --target <dir>
```

| Flag | Effect |
|:--|:--|
| `--target <dir>` | Destination whose output record holds the ID. Required. |

The command takes the lock of the record and deletes only recorded regular files inside the destination, never a directory recursively, so a file that the record does not list stays with its directory. A unit whose path breaks the [rule for recorded paths](../consuming/selective-materialization#removal-of-out-of-scope-files) is named on standard error and left in place. It exits 0 when it released the ID, 1 when the record lists no unit of the ID or an output could not be removed, and 2 on a usage error, a record that cannot be read, a lock that outlasts its wait, or a `PODIUM_LOCK_STALE_AFTER` that is not a duration of at least `10s`. An operator who releases a holder in favour of another ID also excludes the released ID from the scope of the target, because a destination that holds neither ID skips both.

### `podium sync save-as`

Captures the current materialized set as a YAML profile in `sync.yaml`.

```
podium sync save-as --profile <name> [--target <path>] [--update] [--dry-run]
```

| Flag | Effect |
|:--|:--|
| `--profile <name>` | Profile name. Required. |
| `--target <path>` | Materialized directory. Default: the current directory. |
| `--update` | Overwrite an existing profile. |
| `--dry-run` | Print the proposed YAML diff and write nothing. |

After `save-as` succeeds, the command clears the lock file's toggles. A `toggles.add` entry that records a layer becomes an include pinned to the ID and followed by the layer qualifier, such as `finance/ap/pay-invoice@layer:team-finance`.

The command writes an existing `listing_budgets` block back with the keys and values it held, whether or not they are valid. A `sync.yaml` that holds a YAML anchor or alias anywhere makes the command print `save-as failed:` with the line of the first one and exit 1, and it leaves `sync.yaml` and the lock file unchanged.

### `podium profile edit`

Makes permanent edits to a profile in `sync.yaml`. `podium sync override` makes ephemeral changes instead.

```
podium profile edit <name>                                # TUI for the named profile
podium profile edit <name> --add-include <pattern>
podium profile edit <name> --remove-include <pattern>
podium profile edit <name> --add-exclude <pattern>
podium profile edit <name> --remove-exclude <pattern>
podium profile edit <name> --add-include <pattern> --dry-run
podium profile edit <name> --target <path> --add-include <pattern>
```

| Flag or argument | Effect |
|:--|:--|
| `<name>` | Profile name. Required. With no name, the command exits 2 and asks for one. |
| `--add-include <pattern>` | Include pattern to add. Repeatable. |
| `--remove-include <pattern>` | Include pattern to remove. Repeatable. |
| `--add-exclude <pattern>` | Exclude pattern to add. Repeatable. |
| `--remove-exclude <pattern>` | Exclude pattern to remove. Repeatable. |
| `--dry-run` | Print the proposed YAML diff and write nothing. |
| `--target <path>` | Directory holding `.podium/sync.yaml`. Default: the current directory. |

Passing none of the add and remove flags opens the interactive editor. The command modifies `sync.yaml` in place and preserves formatting and comments around untouched keys. A `sync.yaml` that does not parse or holds a YAML anchor or alias makes the command print `profile edit failed:` with the error and exit 1, and it leaves the file unchanged.

---

## Read CLI

The read CLI maps one-to-one to the SDK's read operations. It uses the same identity, cache, layer composition, and server-side visibility filtering.

Each command that queries the registry takes `--registry <url>`, which defaults to `PODIUM_REGISTRY` and is required. These commands are `search`, `overlap`, `usage`, `domain show`, `domain search`, `domain analyze`, `artifact show`, and `impact`. `artifact scaffold` works on the filesystem only and takes no `--registry`.

### `podium search`

Runs a hybrid search over artifacts.

```
podium search <query> [--type <t>] [--tags <tag1,tag2>]
                      [--scope <path>] [--top-k <n>]
                      [--json]
```

| Flag | Effect |
|:--|:--|
| `--type <t>` | Filter by artifact type. |
| `--tags <tag1,tag2>` | Comma-separated tag filter. |
| `--scope <path>` | Constrain results to a path prefix. |
| `--top-k <n>` | Maximum number of results. Default: `10`. |
| `--json` | JSON output. See [JSON output](#json-output). |

Without `--json`, the command prints `Showing <n> of <total> results` and then each result as `  <id>  [<type>]`, followed by its description on the next line when it has one. The ID is quoted as [`podium lint`](#podium-lint) describes, so a stored ID that holds a control character prints on one line. The description prints as the author wrote it.

### `podium overlap`

Reports description overlap across every layer the caller can see. The command calls `GET /v1/overlap`, which [Catalog overlap report](http-api#catalog-overlap-report) describes, so any caller that can search the registry can run it.

```
podium overlap --registry <url> [--threshold <n>] [--json] [--fail-on error|warning]
```

| Flag | Effect |
|:--|:--|
| `--registry <url>` | Registry URL. Required; defaults to `PODIUM_REGISTRY`. |
| `--threshold <n>` | Semantic overlap threshold for this read, a number from 0.5 to 1.0. It replaces `PODIUM_LINT_SEMANTIC_SIMILARITY` for the request. |
| `--json` | Write the response object on standard output instead of one line per diagnostic. |
| `--fail-on <severity>` | Lowest severity that fails the run: `error` (the default) or `warning`. |

The report covers the current served version of every artifact the caller can see. It contains `lint.thin_description` and `lint.colliding_descriptions`, and `lint.semantic_overlap` when the registry runs with `PODIUM_LINT_SEMANTIC_OVERLAP=on`. It omits `lint.near_duplicate_content`, which `podium lint` reports over a checkout of the layer sources.

Without `--json`, each diagnostic prints on standard output in the `podium lint` format, `[<severity>] <artifact-id>: <message> (<rule-code>)`, and a report with no diagnostic prints `overlap: no issues.`. With `--json`, standard output carries the response object alone, indented.

When the response's `computed` is below its `total`, the command prints a warning on standard error, with or without `--json`, because the report can miss overlap of the artifacts not yet computed:

```
warning: semantic overlap is computed for 118 of 120 artifacts; the report can miss overlap of the other 2 until their computation succeeds
```

The command exits 0 when no diagnostic reaches the `--fail-on` severity, and 1 when one does. Every overlap diagnostic is a warning, and the coverage warning counts as a warning too, so the default `--fail-on error` exits 0 on any report, and `--fail-on warning` exits 1 when the report contains a diagnostic or `computed` is below `total`. A response that carries an error envelope prints on standard error, and the command exits 1. A usage error exits 2, including a missing `--registry`, a `--fail-on` value other than `error` or `warning`, and a `--threshold` outside 0.5 to 1.0.

### `podium usage`

Reports how often artifacts were loaded, synced, and returned by searches, per artifact, per layer, and for the catalog. The command calls `GET /v1/usage`, which [Usage report](http-api#usage-report) describes, so any caller that can search the registry can run it, and every total covers only the layers the caller can see.

```
podium usage --registry <url> [--from <date>] [--to <date>] [--days <n>]
             [--granularity none|day|week|month]
             [--layer <id>]... [--artifact <id>]... [--type <type>]...
             [--query <text>] [--sort loads|syncs|search_hits|last_loaded] [--order desc|asc]
             [--limit <n>] [--cursor <cursor>] [--json]
```

| Flag | Effect |
|:--|:--|
| `--from <date>`, `--to <date>` | First and last UTC days of the window, as `YYYY-MM-DD`. `--to` defaults to today, and the window defaults to 30 days. |
| `--days <n>` | Window of the last `n` UTC days, counting today. It cannot be combined with `--from` or `--to`. |
| `--granularity <g>` | `none` (the default), `day`, `week`, or `month`. A value other than `none` adds a series to every total and prints the catalog's periods. A window of more than 366 days serves `day` as `week`, and one of more than 1,096 days serves `day` and `week` as `month`; the command then prints a line such as `periods by week: a 400-day window serves day as week` before the periods. |
| `--layer <id>` | Restrict the report to a layer. Repeat it to name several. |
| `--artifact <id>` | Restrict the artifact list to an artifact. Repeat it to name several. |
| `--type <type>` | Restrict the artifact list to an artifact type, such as `skill`. Repeat it to name several. The totals and layers do not follow it. |
| `--query <text>` | List only artifacts whose ID contains the text, ignoring case. |
| `--sort <key>` | Order the artifacts by `loads` (the default), `syncs`, `search_hits`, or `last_loaded`. |
| `--order <dir>` | `desc` (the default) or `asc`. Keep the same `--sort` and `--order` when passing `--cursor`. |
| `--limit <n>` | The most artifacts to list, from 1 to 200. Defaults to 50. |
| `--cursor <cursor>` | List the artifacts after an earlier report's page, using the cursor that report printed or its `next_cursor`. |
| `--json` | Write the response object on standard output. |
| `--registry <url>` | Registry URL. Required; defaults to `PODIUM_REGISTRY`. |

Without `--json`, the command prints a table of artifacts with their loads, syncs, search hits, and last loaded day, then a table of layers, then the catalog's periods under a granularity, then the window and the totals. When more artifacts remain, a last line gives the number listed and the `--cursor` value for the next page:

```
   LOADS    SYNCS SEARCHES  LAST LOAD   ARTIFACT
      30       60       40  2026-11-18  finance/ap/pay-invoice
       0       12        3  -           finance/ap/submit-invoice

   LOADS    SYNCS SEARCHES  LAYER
      30       72       43  team-finance

2026-10-20 to 2026-11-18: 30 loads, 72 syncs, 43 search hits
2 of 8 artifacts listed; read the next ones with --cursor eyJsIjowLCJzIjoxMiwiaCI6MywiaWQiOiJmaW5hbmNlL2FwL3N1Ym1pdC1pbnZvaWNlIn0
```

The command exits 0 on a report, 1 when the response is an error envelope, which it prints on standard error, and 2 on a usage error: a missing `--registry`, a `--days` or `--limit` that is not a positive integer, a `--sort` or `--order` other than its values, `--days` combined with `--from` or `--to`, or an unknown `--granularity`.

### `podium domain show`

Prints the domain map for a path, or for the root when no path is given.

```
podium domain show [<path>] [--json]
```

Under `--json` the command prints the registry's `load_domain` response as it arrives. Each notable entry carries `attestation_outcome`, the outcome the registry serves for the version the entry names, absent for a version the registry has not evaluated. [Attestation outcome of a listed artifact](http-api#attestation-outcome-of-a-listed-artifact) describes the member. `podium search --json` carries no outcome.

### `podium domain search`

Runs a hybrid search over domains.

```
podium domain search <query> [--scope <path>] [--top-k <n>] [--json]
```

| Flag | Effect |
|:--|:--|
| `--scope <path>` | Constrain results to a path. |
| `--top-k <n>` | Maximum number of results. Default: `10`. |
| `--json` | JSON output. See [JSON output](#json-output). |

### `podium domain analyze`

Renders a quality report for a domain subtree. It is an operator command. The report covers sparsity per node, pass-through chains, and candidates for a split (high artifact count and high tag-cluster entropy) or a fold (low artifact count).

```
podium domain analyze [<path>] [--path <path>]
```

| Flag or argument | Effect |
|:--|:--|
| `<path>` | Subtree to analyze. An empty path analyzes the root. |
| `--path <path>` | Alternative to the positional argument. It wins over the positional argument when both are given. |

### `podium artifact show`

Prints an artifact's manifest body and frontmatter to standard output. It does **not** materialize bundled resources.

```
podium artifact show <id> [--version <semver>]
                          [--layer <layer-id>]
                          [--session-id <uuid>]
                          [--json]
```

| Flag | Effect |
|:--|:--|
| `--version <semver>` | Version to show. Default: the latest version. Under `PODIUM_CRYPTO_PROFILE=cnsa2`, a `sha256:` content pin is refused with `materialize.crypto_profile_violation` and exit status 1 before the request unless `PODIUM_CRYPTO_EXCEPTIONS` names `content-pin`. |
| `--layer <layer-id>` | Layer whose copy to show, as the raw layer ID. Default: the copy of the highest-precedence layer the caller can see that holds the ID. A layer that holds no copy the caller can see answers `registry.not_found`. |
| `--session-id <uuid>` | Session ID, for consistent resolution of `latest`. |
| `--json` | JSON output. See [JSON output](#json-output). |

In the default output, the command prints the serving layer and the overridden layers on standard error, as `layer: alice-personal (overrides team-finance, org-defaults)`, and omits the parenthesis when no layer is overridden. A control character in a layer ID is printed as an escape. Under `--json`, the object carries `layer` and `overrides` instead, each omitted when the registry omits it.

When the registry returns a deprecation warning, the command prints it on standard error as `warning: <text>`, in both output modes. Under `--json`, the object also carries the `deprecated`, `replaced_by`, and `deprecation_warning` members, each omitted when the registry omits it. [Deprecation members](http-api#load_artifact) describes them.

When the response carries the registry's `package_digest` member, the default output prints it on standard error as `package_digest: <digest>`, so standard output keeps the manifest document alone. Under `--json`, the object carries it as `package_digest`, and standard error does not repeat it. The registry asserts the value, and the command checks nothing about it.

When the response carries the author attestation members, the default output prints the `attestation_outcome` member on standard error as one line that begins `attestation_outcome:`, followed by the outcome, the failure's code, scope, constraint, and requirement where present, and the evaluation time. It then prints one line that begins `attestation:` for each element of `attestations`, with the digest, the verdict, the predicate type, and, for a verified link, the signer's instance, issuer, and identity and the attested time. Each string is quoted, and a control character is written as a `\u` escape. Under `--json`, the object carries the `attestations` and `attestation_outcome` members as the registry served them, and standard error does not repeat them. [Attestation members](http-api#load_artifact) describes them.

To write an artifact's files to disk, use `podium sync --include <id>`.

### `podium artifact scaffold`

Writes a new artifact directory at `<path>` with valid starting frontmatter for the chosen `--type`. The command works on the filesystem only and does not contact the registry. The last component of `<path>` becomes the artifact name, and the preceding components form the [domain hierarchy](../authoring/domains).

```
podium artifact scaffold --type <type> --description <text>
                         [--tags <a,b,c>]
                         [--sensitivity <low|medium|high>]
                         [--license <spdx>]
                         [--when-to-use <a,b,c>]
                         [--version <semver>]
                         [--invocation <any|user>]
                         [type-specific flags]
                         [--force] [--yes]
                         <path>
```

| Flag | Effect |
|:--|:--|
| `--type <type>` | Artifact type. Required. The type table below lists the accepted values. |
| `--description <text>` | One-line description. Required; without `--yes`, the command prompts for it. |
| `--tags <a,b,c>` | Comma-separated tags. For `--type skill`, written as `SKILL.md` `metadata.tags`. |
| `--sensitivity <low\|medium\|high>` | Sensitivity. Default: `low` for types other than `skill`. For `--type skill`, a passed value is written as `SKILL.md` `metadata.sensitivity`, and a skill gets no default. |
| `--license <spdx>` | SPDX license identifier. |
| `--when-to-use <a,b,c>` | Comma-separated `when_to_use` entries. For `--type skill`, written as a `SKILL.md` `metadata.when_to_use` literal block, one entry per line. |
| `--version <semver>` | Starting version. Default: `0.1.0`. |
| `--force` | Overwrite an existing directory. |
| `--yes` | Fail instead of prompting when a required value is missing. |

For `--type skill`, the command writes `SKILL.md` alone. `--tags`, `--sensitivity`, and `--when-to-use` become `metadata` keys in the encodings that [Podium fields in SKILL.md metadata](../authoring/frontmatter-reference#podium-fields-in-skillmd-metadata) defines, and the command writes no `ARTIFACT.md`. The command exits 2, before it writes any file, when a `--tags` element is not valid UTF-8 or a `--when-to-use` entry holds a character that a YAML block cannot carry.

For every type, the command writes `description` and `license` as double-quoted YAML scalars, so a value that contains `: ` or `#` parses back unchanged. The command exits 2, before it writes any file, when either value is not valid UTF-8.

`--type` accepts the first-class artifact types and `mcp-server`, the extension type Podium ships built-in:

| Type | Files written | Type-specific flags |
|---|---|---|
| `skill` | `SKILL.md` (with `metadata.version`, and `metadata.tags`, `metadata.sensitivity`, and `metadata.when_to_use` when those flags are passed, and `metadata.invocation` for `--invocation user`) | `--invocation` |
| `agent` | ARTIFACT.md | `--input-schema`, `--output-schema`, `--delegates-to` |
| `rule` | ARTIFACT.md | `--rule-mode` (default `always`), `--rule-globs`, `--rule-description` |
| `hook` | ARTIFACT.md | `--hook-event` (required), `--hook-action` |
| `mcp-server` | ARTIFACT.md | `--server-identifier` (required) |

| Type-specific flag | Effect |
|:--|:--|
| `--invocation <any\|user>` | `skill`: who starts the skill. `user` writes `SKILL.md` `metadata.invocation: "user"`, which makes the skill user-invoked. `any`, the default, writes no key. Any other value, or the flag on another type, exits 2 before the command writes a file. |
| `--input-schema <path>` | `agent`: relative path to the input JSON Schema. |
| `--output-schema <path>` | `agent`: relative path to the output JSON Schema. |
| `--delegates-to <ids>` | `agent`: comma-separated delegation targets. |
| `--rule-mode <mode>` | `rule`: `always` (default), `glob`, `auto`, or `explicit`. |
| `--rule-globs <globs>` | `rule`: glob patterns. Required when `--rule-mode glob` is set. |
| `--rule-description <text>` | `rule`: description. Required when `--rule-mode auto` is set. |
| `--hook-event <event>` | `hook`: canonical event name. Required. |
| `--hook-action <snippet>` | `hook`: shell snippet body. |
| `--server-identifier <id>` | `mcp-server`: canonical server identifier. Required. |

The command accepts an extension type (any type outside the first-class enum other than the removed `command` and `context`) with a warning. It writes a generic ARTIFACT.md and leaves the extension's bespoke fields for the author to add. `--type command` and `--type context` exit 2 with the removed-type reason, which names the replacement, and write no file.

When `--yes` is set, missing values fail the command instead of prompting:

- `--description` is required for every type.
- `--rule-globs` is required when `--rule-mode glob` is set.
- `--rule-description` is required when `--rule-mode auto` is set.
- `--hook-event` is required for `--type hook`.
- `--server-identifier` is required for `--type mcp-server`.

Without `--yes`, the command prompts for missing values.

The following command scaffolds a skill without prompting:

```bash
podium artifact scaffold \
    --type skill \
    --description "Draft release notes from a list of ticket keys." \
    --license MIT \
    --yes \
    finance/release/release-notes
```

It writes `finance/release/release-notes/SKILL.md` and creates the intermediate domain directories. The `SKILL.md` carries `name`, `description`, `license`, and `metadata.version`. The command writes no `ARTIFACT.md`.

### `podium impact`

Lists the artifacts that depend on a given artifact, by querying the registry's reverse-dependency edges. Run it before changing or removing an artifact to see what the change affects.

```
podium impact <artifact-id> [--registry <url>]
```

`--registry` defaults to `PODIUM_REGISTRY`.

---

## Layer management

The `podium layer` commands register, list, order, update, and remove the layers a registry composes. [Connecting layer sources](../deployment/content/layer-sources) covers Git and local sources as a task, and [Layered composition](../deployment/content/layers) covers precedence and visibility.

Every `podium layer` subcommand takes `--registry <url>`, which defaults to `PODIUM_REGISTRY` and is required. `register`, `show`, `reingest`, and `watch` also fall back to `defaults.registry` in the merged `sync.yaml`.

Several layer commands refer to these authorization terms:

| Term | Meaning |
|:--|:--|
| Per-tenant `admin` role | The tenant administrator role that `podium admin grant` assigns. |
| Local-source rule | A request that names a filesystem path on the registry host requires the per-tenant `admin` role. A caller without it is rejected with `auth.forbidden` carrying `details.constraint: "local_source"`. A Git `--repo` value that resolves to the Git file transport also names a host path and falls under the same rule. |
| Unauthenticated registry | A registry started with no identity provider configured, or one started in public mode. It authenticates no caller. Each command below states what such a registry admits. A registry in public mode admits those requests only when they carry the operator token. |
| Operator token | The value of `PODIUM_OPERATOR_TOKEN` on a registry in public mode. Every `podium layer` subcommand sends the variable's value in the `X-Podium-Operator-Token` header when it is set in its environment. A registry in public mode refuses a layer write without the matching value with `auth.forbidden`, and refuses every layer write while the variable is unset on the registry. [Operator token in public mode](http-api#operator-token-in-public-mode) states the rule. |

An unauthenticated registry applies no layer visibility, so every caller sees every layer. When `podium layer register`, `podium layer update`, or `podium layer restore` stores a layer with no `public` grant on such a registry, the command succeeds and writes the response's [unapplied-visibility warning](http-api#unapplied-visibility-warning) to standard error on a line that starts with `warning: `. Standard output keeps the response body.

`podium layer register`, `podium layer update`, and `podium layer list` take no positional argument. Each exits `2` and sends no request when an argument that is neither a flag nor a flag's value remains, such as the second half of an unquoted value that the shell split in two, because flag parsing stops at that argument and would otherwise drop every flag after it.
### `podium layer register`

Registers a new layer from a Git repository or a local path.

```
podium layer register --id <id> --repo <git-url> --ref <ref> [--root <subpath>] [--force-push-policy <tolerant|strict>] [--repo-username <name>] [--repo-token-file <path|->] [--clear-repo-credential]
podium layer register --id <id> --local <path>
                      [--user-defined] [--owner <oidc-sub>]
                      [--public | --organization]
                      [--group <oidc-group>]... [--user <oidc-sub-or-email>]...
                      [<trust flags>]
podium layer register --id <id> --repo <git-url> [--ref <ref>] [--root <subpath>] --trust-preset github-actions
                      [--trust <mode>] [--trust-signer <issuer>=<identity>]... [--trust-require-type <type>]...
```

| Flag | Effect |
|:--|:--|
| `--id <id>` | Layer ID. Required. 1 to 64 lowercase ASCII letters, digits, `-`, `_`, and `.`, beginning and ending with a letter or a digit, and not `overlay`, as [Layer IDs](../deployment/content/layers#layer-ids) describes. The registry refuses another ID with `registry.invalid_argument` and `details.constraint: "layer_id"`. |
| `--repo <git-url>` | Git repository URL, for a `git` source. |
| `--ref <ref>` | Git ref. |
| `--root <subpath>` | Subpath under the repository. |
| `--local <path>` | Filesystem path on the registry host, for a `local` source. Requires the per-tenant `admin` role under the local-source rule. |
| `--force-push-policy <tolerant\|strict>` | Force-push handling for a Git source. `tolerant` (the default) preserves previously ingested commits and emits a `layer.history_rewritten` event. `strict` rejects an ingest whose history was rewritten. |
| `--repo-username <name>` | Username of a `git` layer's repository credential. `--repo-username ''` sends an empty username. |
| `--repo-token-file <path\|->` | File holding the write-only repository token, or `-` for standard input. The command removes one trailing `\n` or `\r\n`. |
| `--clear-repo-credential` | Store the `--repo` with no credential, including when it equals the remote `podium layer list` reports. |
| `--user-defined` | Register a personal layer. The registry derives its owner from the authenticated caller and sets its visibility to that owner alone. |
| `--owner <oidc-sub>` | OIDC subject of the layer's owner. |
| `--public` | Public visibility. |
| `--organization` | Organization-wide visibility. |
| `--group <oidc-group>` | Grant visibility to an OIDC group. Repeatable. |
| `--user <oidc-sub-or-email>` | Grant visibility to an OIDC subject or verified email. Repeatable. |
| Trust flags | Set the layer's trust policy. See [Trust policy flags](#trust-policy-flags). |
| `--trust-preset github-actions` | Resolve the trust policy from the repository's record on GitHub. See [Trust preset](#trust-preset). |

No flag takes the token as an argument value. The force-push policy is also settable with `podium layer update --force-push-policy` and through the `registry.yaml` key `source.git.force_push_policy`.

#### Trust policy flags

The trust flags set the layer's trust policy, which ingest verification of author attestations applies. Every ingest cycle of a layer under `warn` or `require` verifies the layer's bundles against it ([Ingest verification](../signing-and-attestation/registry/ingest)). [Layer trust policy](../signing-and-attestation/registry/trust-policy) describes the policy.

| Flag | Effect |
|:--|:--|
| `--trust <none\|warn\|require>` | Trust mode. A layer without one takes `PODIUM_LAYER_TRUST_DEFAULT`, which defaults to `none`. |
| `--trust-signer <issuer>=<identity>` | A signer of the layer's requirement: an OIDC issuer and a certificate identity, split at the first `=`. Repeatable. |
| `--trust-public-key <file>` | A [key-based signer](../signing-and-attestation/registry/trust-policy#key-based-signers) of the layer's requirement, whose `public_key` is the PEM text of the file, such as `cosign.pub`. Repeatable, and it can stand beside `--trust-signer`. A file the command cannot read exits 1. |
| `--trust-requirements-file <file>` | Send the `trust_requirements` of a requirements file, such as `podium layer show <id> --requirements` writes. The file sets a policy of several requirements, a `predicate_type`, `covers_layer`, or `optional`. Its `layer_roots` is not read. |
| `--trust-require-type <type>` | An artifact type whose failure drops the artifact under `warn` as under `require`, such as `hook`. Repeatable, and the values replace the stored list. |
| `--trust-source-repository <uri>` | `source_repository` of each signer. |
| `--trust-source-owner <uri>` | `source_repository_owner` of each signer. |
| `--trust-source-repository-id <id>` | `source_repository_id` of each signer, the host's numeric repository identifier. |
| `--trust-source-owner-id <id>` | `source_repository_owner_id` of each signer, the host's numeric owner identifier. |
| `--trust-source-repository-ref <ref>` | `source_repository_ref` of each signer, such as `refs/heads/main`. |
| `--trust-any-source` | Set `any_source` on each signer, for an issuer whose certificates carry no source fields. |
| `--trust-any-ref` | Set `any_ref` on each signer, which accepts any source repository ref. |
| `--trust-instance <name>` | Sigstore instance of each signer. Defaults to `public-good`. The name must be configured in `sigstore.instances` of `registry.yaml`. |
| `--trust-layer-root <root>` | For a `local` layer, the `root` under which its content was signed. |

The signer and binding flags build a policy of one requirement, and the binding flags apply to every `--trust-signer` and to no key-based signer. A binding flag given with no `--trust-signer` exits 2 with an error that names the flag. `--trust-requirements-file` beside `--trust-signer`, `--trust-public-key`, or a binding flag exits 2, and a requirements file that cannot be read or that the file rules refuse exits 1. A policy of [several requirements](../signing-and-attestation/registry/trust-policy#several-requirements) is written as a requirements file:

```
podium layer show finance --requirements > requirements.json
# edit requirements.json: add the scanner's requirement, and mark the build requirement covers_layer
podium layer update --id finance --trust-requirements-file requirements.json --trust-require-type hook
```

For a signer of a `git` layer whose identity is a workflow in the layer's own repository, such as `https://github.com/acme/finance/.github/workflows/podium-attest.yml@refs/heads/main` on the layer `https://github.com/acme/finance`, the registry derives `source_repository` and `source_repository_ref` when the flags name neither. [Derived source binding](../signing-and-attestation/registry/trust-policy#derived-source-binding) states the conditions. Any other signer with a URI identity needs `--trust-source-repository`, `--trust-source-owner`, `--trust-source-repository-id`, `--trust-source-owner-id`, or `--trust-any-source`, and a bound signer also needs `--trust-source-repository-ref` or `--trust-any-ref`.

```
podium layer register --id finance --repo https://github.com/acme/finance --ref podium/signed \
  --trust require \
  --trust-signer 'https://token.actions.githubusercontent.com=https://github.com/acme/.github/.github/workflows/podium-attest.yml@refs/heads/main' \
  --trust-source-repository-id 123456 --trust-source-owner-id 7890 \
  --trust-source-repository-ref refs/heads/main
```

A policy that breaks a rule is refused with `400 registry.invalid_argument` and a message that names the member and the rule, and the command exits 1. While `PODIUM_LAYER_TRUST_DEFAULT` is `warn` or `require`, a registration without `--trust` and `--trust-signer` leaves the layer with no requirement and is refused; `--trust none` registers it with no policy.

#### Trust preset

`--trust-preset github-actions` resolves the policy that the workflow of [`podium attest init`](#podium-attest-init) satisfies, from one request to `https://api.github.com/repos/<owner>/<repo>`, and sends it as explicit members. The request carries the token in `GH_TOKEN`, or in `GITHUB_TOKEN`, when one is set, runs under `PODIUM_GITHUB_API_TIMEOUT` (default `30s`), and is not retried.

| Member | Value |
|:--|:--|
| `ref` | `podium/signed`, unless `--ref` names another |
| `trust_mode` | `require`, unless `--trust` names another |
| Signer `issuer` and `identity` | `https://token.actions.githubusercontent.com` and `https://github.com/<owner>/<repo>/.github/workflows/podium-attest.yml@refs/heads/<default branch>`. Each `--trust-signer` replaces both. |
| `source_repository` | `https://github.com/<owner>/<repo>` |
| `source_repository_id`, `source_repository_owner_id` | The numeric identifiers from the record |
| `source_repository_ref` | `refs/heads/<default branch>` |
| `trust_require_types` | The types of `--trust-require-type`, as without the preset. A type beside `--trust none` is refused. |

The command writes the resolved members on standard error before it registers.

| Case | Exit |
|:--|:--|
| A preset other than `github-actions`, the preset without `--repo`, the preset with `--trust-layer-root`, `--trust-requirements-file`, `--trust-public-key`, a binding flag, or `--trust-instance`, a `--trust-signer` whose issuer or identity is empty, or an invalid `PODIUM_GITHUB_API_TIMEOUT` | `2`, with no request |
| A `--repo` that is not `https://github.com/<owner>/<repo>`, `git@github.com:<owner>/<repo>`, or `ssh://git@github.com/<owner>/<repo>`, each optionally ending in `.git` | `1`, with no request |
| A request that fails, reaches its deadline, or receives a status other than 200 | `1` |
| A record whose name differs from the name in `--repo`, as for a renamed repository | `1`, naming the current name |
| A private or internal repository | `1`, with the explicit flags and `--trust-instance github` |

In each exit-1 case the command registers nothing. Except for a renamed repository, it writes the explicit trust flags that register the layer without the preset. The flags carry the `--trust` and each `--trust-signer` given in place of the preset's mode and signer, and end with each `--trust-require-type` given. For a repository on `github.com`, they also carry the `--ref` given in place of `podium/signed` and the preset's binding flags, so a registration with them, once each placeholder is replaced, requests the policy the preset would have resolved. For a `--repo` outside `github.com`, they name `--ref` only when one was given and hold a placeholder for each binding value. [Sign on GitHub Actions](../signing-and-attestation/authors/github-actions#the-registration-preset) describes the setup.

#### Webhooks

For Git sources, the registry returns the webhook URL and HMAC secret to configure on the source repository. On a multi-tenant registry, the webhook URL carries the tenant ID: `/v1/ingest/webhook/<tenant-id>/<layer-id>`. Without a webhook, the layer stays at its initial commit until the first manual reingest. [Keeping layers current](../deployment/content/layer-sources#keeping-layers-current) covers webhooks, polling, and manual reingest.

#### Repository credentials

The command exits 2 before it sends a request in these cases:

| Case | Message |
|:--|:--|
| A non-empty `--repo-username` without `--repo-token-file` | `error: --repo-username requires --repo-token-file` |
| `--repo-token-file` with `--clear-repo-credential` | `error: --repo-token-file cannot be combined with --clear-repo-credential` |
| A credential flag without `--repo` | `error: --repo-username, --repo-token-file, and --clear-repo-credential apply to a --repo registration` |
| An empty token file | `error: --repo-token-file names an empty token` |
| An unreadable token file | `error: layer: read --repo-token-file: <cause>` |

A `--repo` that carries a credential in its URL is refused with `details.constraint: "url_credential"` (see the [HTTP API reference](http-api#layer-management)). [Re-registering a private layer](../deployment/content/layer-sources#re-registering-a-private-layer) states when a re-registration with the remote `podium layer list` reports keeps the stored credential, and [ssh:// remotes and the listed value](../deployment/content/layer-sources#ssh-remotes-and-the-listed-value) states why an `ssh://` layer is re-registered with its login name.

#### Visibility and ownership

Visibility flags set who can see the layer. They apply to an admin-defined layer. A user-defined layer takes the fixed visibility `users: [<owner>]` instead.

- `--public` sets public visibility, and `--organization` sets organization-wide visibility.
- `--group` grants visibility to an OIDC group, and `--user` grants visibility to an OIDC subject or verified email. Both are repeatable.
- On a registry that authenticates callers, `--public`, `--organization`, `--group`, and `--user` each require the per-tenant `admin` role.

The registry reads `--owner`, `--public`, `--organization`, `--group`, and `--user` on a tenant admin's registration alone. This is the admin-only fields rule:

- On a registry that authenticates callers, a caller without the `admin` role that sends `--public`, `--organization`, `--group`, `--user`, or an `--owner` naming another subject is rejected. The rejection is `auth.forbidden` carrying `details.constraint: "admin_only_fields"`, and it names the asserted fields.
- A field is asserted by the value it carries. An omitted `--public` or `--organization`, a `--group` or `--user` given no occurrence, and an `--owner` that is empty or names the caller's own verified subject assert nothing.
- An unauthenticated registry admits every caller on the admin arm, so the rule refuses nothing there. On such a registry, `--owner` is the mechanism that names a layer's owner.
- The rule applies on the register path alone. On the update path, `podium layer update` applies the `immutable_visibility` rule to a stored user-defined layer instead, whichever caller runs it (see [`podium layer update`](#podium-layer-update)).

#### Authorization order

The registry evaluates three rules on a registration, in this order:

1. The layer write authorization rule. A registration it rejects carries a bare `auth.forbidden` with no `details.constraint`.
2. The local-source rule. A registration on its arm carries `details.constraint: "local_source"`.
3. The admin-only fields rule. Its `admin_only_fields` rejection is returned only where neither earlier rule rejects.

An unauthenticated registry admits the registration, including a `--local` one.

### `podium layer list`

Lists the configured layers the caller's identity can see, with their current state.

```
podium layer list [--deleted]
```

| Flag | Effect |
|:--|:--|
| `--deleted` | List soft-deleted layers that are still recoverable within the recovery window (see `podium layer restore`). |

The caller's identity determines which layers appear:

| Caller | Layers listed |
|:--|:--|
| A caller holding the per-tenant `admin` role | Every layer in the tenant. |
| Any other authenticated caller | The layers that caller's identity admits, including that caller's own user-defined layers. |
| A caller the registry resolves as anonymous | None. |

A layer that a release before 0.8.0 stored under an ID the [layer ID rule](../deployment/content/layers#layer-ids) refuses carries `"invalid_id": true`. Such a layer is listed to a tenant admin and to the owner of a user-defined layer alone, and the registry serves nothing from it.
| A caller whose credential fails verification | None. The request is refused rather than answered with an empty list. |
| Any caller of an unauthenticated registry | Every layer in the tenant. |

Whether presenting no credential is itself a verification failure is the configured identity provider's rule.

The command prints the registry's response: an object whose `layers` member holds the layer objects. A layer whose credential `--repo-token-file` can set carries `repo_credential`, which reports whether a repository credential is stored. No member carries the credential's value.

### `podium layer show`

Prints one layer, with its trust policy.

```
podium layer show <id> [--requirements]
```

The command reads `GET /v1/layers` and prints the layer object with that ID as indented JSON on standard output. The object includes `trust_mode`, `trust_requirements`, `trust_require_types`, and `trust_layer_root`, with any source binding members the registry derived, and the layer's attestation record: `attestation_mark`, `attested_commit`, `attestation_status`, `attestation_details`, `attestation_dropped`, and `attestation_checked_at`, each present once an ingest cycle has written it. When `attestation_status` is neither empty nor `ok`, the command writes on standard error the next step for that code and constraint. It also writes there the number of artifacts the last cycle dropped, for a layer in the mode `none` that holds a record, that no cycle updates the record in that mode, and, for a `--layer-path` layer that carries `visibility_pending`, the pending visibility beside the visibility in force and how a wider visibility takes effect. A control character in the object is written as a `\u` escape. The command exits 1 when the caller's layer read holds no layer with that ID, which includes a layer the caller cannot read, and when the read fails. It exits 2 on a usage error.

With `--requirements`, the command prints the layer's `trust_requirements` as a requirements file in place of the layer object, with the members the registry derived, and exits 1 when the layer has no requirement. [`podium attest check --requirements`](#podium-attest-check) reads the file and applies the bindings the registry applies:

```
podium layer show finance --requirements > requirements.json
podium attest check --root skills --requirements requirements.json
```

### `podium layer reorder`

Re-sequences the layer list.

```
podium layer reorder <id> [<id> ...]
```

The argument order is precedence, lowest to highest.

| Layer | Authorized callers |
|:--|:--|
| User-defined | The layer's stored owner, with no admin role required, or a caller holding the per-tenant `admin` role. |
| Admin-defined | A caller holding the per-tenant `admin` role. |

Errors:

- A caller authorized on neither arm is rejected with `auth.forbidden`. This includes a caller without the `admin` role that reorders an admin-defined layer.
- A caller whose credential fails verification under the configured identity provider's rule is refused with `auth.token_expired`, `auth.untrusted_token`, or `auth.untrusted_runtime` before either arm is evaluated. On this operation, `auth.forbidden` therefore names a caller the registry verified and did not authorize. The other layer write operations answer a caller whose credential fails verification with `auth.forbidden`.
- An ID that names no configured layer returns `registry.not_found`.

An unauthenticated registry admits the request.

### `podium layer unregister`

Removes a layer.

```
podium layer unregister <id>
```

| Layer | Authorized callers |
|:--|:--|
| Admin-defined | A caller holding the per-tenant `admin` role. |
| User-defined | The layer's stored owner, or a tenant admin. |

A caller authorized on neither arm is rejected with `auth.forbidden`. An unauthenticated registry admits the request.

The command sends `<id>` byte for byte, so it removes a layer that a release before 0.8.0 stored under an ID the layer ID rule refuses. Quote such an ID for the shell, as in `podium layer unregister 'Team Finance'`. Update, reorder, reingest, and restore refuse such a layer with `details.constraint: "layer_id"`.

### `podium layer restore`

Recovers a layer, and its artifacts, that was unregistered within the recovery window.

```
podium layer restore <id>
```

### `podium layer reingest`

Forces a re-pull of a layer's source.

```
podium layer reingest <id> [--break-glass --justification <text> --approver <id> --approver <id>] [--reset-attestation-mark [--to-commit <sha>]]
```

| Flag | Effect |
|:--|:--|
| `--break-glass` | Override an active freeze window. Requires `--justification`. |
| `--justification <text>` | Reason for the break-glass override. |
| `--approver <id>` | Break-glass approver identity. Repeatable. |
| `--reset-attestation-mark` | Clear the layer's attestation mark and recorded commit in the write that claims the layer for this reingest, so the cycle accepts a layer subject older than the last accepted one. |
| `--to-commit <sha>` | With `--reset-attestation-mark`, record this full commit name, so the cycle accepts only a layer subject whose signed commit equals it or descends from it. Refused on a `local` layer. |

During a freeze window, ingest is blocked unless `--break-glass` is passed with a justification. Break-glass requires dual sign-off, so supply two distinct approver identities with repeated `--approver` flags. A grant expires automatically after 24 hours and queues for post-hoc security review.

The command reports each artifact of the cycle:

- Standard output carries one line per accepted and unchanged artifact, and a `removed: <id>` line per artifact the cycle soft-deleted because its folder is no longer in the source, with the ID quoted as [`podium lint`](#podium-lint) describes. A removed artifact does not change the exit status. [Remove an artifact](../managing/lifecycle#remove-an-artifact) describes recovery.
- Standard error carries one line per conflicted or rejected artifact, with that artifact's identifier, its error code, and its reason. A rejected artifact prints as `rejected: <id> (<code>): <reason>`, and an artifact whose embedding call failed as `embedding failure: <id>@<version>: <reason>`. On both lines, an ID or a reason is quoted as [`podium lint`](#podium-lint) describes.
- Standard error also carries a `lint failures: <n>` line with the number of lint diagnostics the cycle raised.
- When a store write of the cycle stopped it before it finished, standard error carries a `superseded:` line naming the causes: a later ingest cycle of the layer, an unregister of the layer, a change of its attestation record or trust policy, or a write that changed the layer and cleared the claim. A write that clears the claim is a registration under the layer's ID, an update that changes the `ref` of a `git` layer, or a start that writes a declared layer a different `ref` or `repo`. This ingest stopped at that point and recorded no reference, and the line does not change the exit status.
- When the registry answers the request with an error, the command prints that error response on standard error instead of the per-artifact lines.

| Exit code | Meaning |
|:--|:--|
| `0` | None of the conditions below applies. |
| `1` | The cycle dropped at least one artifact, a lint diagnostic rejected one, an attestation step refused the cycle, or the request failed. |
| `2` | Usage error. |

A non-blocking advisory and an artifact whose embedding call failed are reported without changing the exit status, and the artifact is stored and served. A cycle of a layer under `require` that the [layer trust policy](../signing-and-attestation/registry/ingest) refuses prints the `ingest.attestation_*` error response with its `details`. The reingest response reports lint diagnostics only as a count. To read the per-artifact diagnostics, run `podium lint --registry <path>` against the source.

### `podium layer update`

Patches a registered layer's mutable fields. Only the flags supplied are applied, and every other field keeps its prior value. At least one mutable field is required. An update that sets no visibility flag keeps the stored visibility. An update that changes the visibility of a `--layer-path` layer under the trust mode `warn` or `require` writes a warning on standard error: the next ingest cycle that passes the layer step applies the signed `.layer-config` again, so a lasting narrowing is made in that file ([Visibility of a `--layer-path` layer](../signing-and-attestation/registry/ingest#visibility-of-a---layer-path-layer)).

```
podium layer update --id <id>
                    [--ref <ref>] [--root <subpath>] [--local <path>]
                    [--force-push-policy <tolerant|strict>]
                    [--rotate-webhook-secret]
                    [--repo-username <name>] [--repo-token-file <path|->] [--clear-repo-credential]
                    [--owner <oidc-sub>] [--public[=false]] [--organization[=false]]
                    [--group <oidc-group>]... [--user <oidc-sub-or-email>]...
                    [--clear-groups] [--clear-users]
                    [<trust flags>] [--clear-trust-requirements] [--clear-trust-require-types]
                    [--reset-attestation-mark [--to-commit <sha>]]
podium layer update --id <id> --restore-trust-from <file>
```

| Flag | Effect |
|:--|:--|
| `--id <id>` | Layer ID. Required. |
| `--ref <ref>` | Git ref. On a `git` layer, a ref that differs from the stored one empties the layer's `last_ingested_ref`, so the next ingest makes no force-push comparison, and supersedes an ingest that is running ([Changing the source of a `git` layer](../deployment/content/layers#changing-the-source-of-a-git-layer)). |
| `--root <subpath>` | Git subpath. |
| `--local <path>` | Filesystem path on the registry host. Requires the per-tenant `admin` role under the local-source rule. |
| `--force-push-policy <tolerant\|strict>` | Force-push handling for a Git source. |
| `--rotate-webhook-secret` | Regenerate the Git layer's HMAC webhook secret and print the new value. |
| `--repo-username <name>` | Username of the repository credential. Applies only with `--repo-token-file`. |
| `--repo-token-file <path\|->` | Replace the stored repository credential without the URL. Keeps the stored username unless `--repo-username` is also passed, `--repo-username ''` included. |
| `--clear-repo-credential` | Remove the stored credential. |
| `--owner <oidc-sub>` | OIDC subject of the layer's owner. |
| `--public[=false]` | Grant public visibility, or withdraw it with `=false`. Omitting the flag keeps the stored value. |
| `--organization[=false]` | Grant organization-wide visibility, or withdraw it with `=false`. Omitting the flag keeps the stored value. |
| `--group <oidc-group>` | Replace the stored group list with the values given on this invocation. Repeatable. |
| `--user <oidc-sub-or-email>` | Replace the stored user list with the values given on this invocation. Repeatable. |
| `--clear-groups` | Empty the group list. |
| `--clear-users` | Empty the user list. |
| Trust flags | The [trust policy flags](#trust-policy-flags) of `podium layer register`. |
| `--clear-trust-requirements` | Remove the layer's trust requirements. Cannot be combined with `--trust-signer`, `--trust-public-key`, or `--trust-requirements-file`. |
| `--clear-trust-require-types` | Remove the layer's `trust_require_types`. Cannot be combined with `--trust-require-type`. |
| `--reset-attestation-mark` | Clear the layer's attestation mark and recorded commit in the update's write. See [Mark reset and policy restore](#mark-reset-and-policy-restore). |
| `--to-commit <sha>` | With `--reset-attestation-mark`, record this full commit name. Refused on a `local` layer. |
| `--restore-trust-from <file>` | Send the trust policy and the attested commit of the layer object of `--id` that `podium layer show <id>` wrote, with the mark reset. Cannot be combined with a trust flag, `--clear-trust-requirements`, `--clear-trust-require-types`, `--reset-attestation-mark`, or `--to-commit`. |

#### Trust policy updates

- `--trust` replaces the stored mode, and `--trust-layer-root` replaces the stored root. Omitting a flag keeps the stored value.
- A `--trust-signer` or a `--trust-public-key` builds a requirement from the signer and binding flags of this invocation, and that requirement replaces the stored ones. The command first reads the layer through `GET /v1/layers` and exits 1 without sending the update when the layer stores more than one requirement, or when the read fails, because the replacement would drop the additional requirements. Update such a layer with `--trust-requirements-file`. The update carries the requirements the command read as `expected_trust_requirements`, so the registry refuses it, and the command exits 1, when another writer changed the requirements between the read and the update.
- `--trust-requirements-file` replaces the stored requirements with the file's, and `--trust-require-type` replaces the stored types.
- `--clear-trust-requirements` removes the requirements, and `--clear-trust-require-types` removes the listed types. A layer whose mode is `warn` or `require` needs one, so the command that removes it also sets `--trust none`, or the registry refuses it.
- An update that carries no trust flag leaves the stored policy as it is.
- A trust flag that changes the policy of a layer declared in `registry.yaml` is refused with `registry.invalid_argument` and a message stating that the layer's trust policy is declared in `registry.yaml`, because the next start re-applies the declaration. Change the declaration instead.
- While `PODIUM_LAYER_TRUST_DEFAULT` is `warn` or `require`, an update that leaves the layer with no `trust_mode` and no requirement is refused, and so is a registration without trust flags.
- Changing the policy of an admin-defined layer requires the per-tenant `admin` role, and the owner of a user-defined layer can change its own.

#### Mark reset and policy restore

`--reset-attestation-mark` applies the [mark reset](../signing-and-attestation/registry/ingest#recover-from-a-refusal) with the update: the registry stores the trust policy the update carries, the cleared mark, and the commit that `--to-commit` names in one write, so the ingest cycle that a policy change requests reads all of them. The update takes no ingest claim.

- The reset needs the authorization of a reset on `podium layer reingest`: the [layer write authorization](http-api#layer-write-authorization), and on a layer whose source is a filesystem path on the registry host the `admin` role under the [local-source authorization](http-api#local-source-authorization).
- `--to-commit` without `--reset-attestation-mark` exits 2 before any request. The registry refuses a `--to-commit` on a layer whose source provider answers no lineage query, such as a `local` layer, one longer than 128 bytes, and one that is not 40 or 64 hexadecimal digits with `registry.invalid_argument`, and the command exits 1.
- An update whose only flag is `--reset-attestation-mark` stores the reset, and requests no ingest cycle because the policy is unchanged.
- An ingest cycle that claimed the layer before the update cannot write its mark over a reset that changed the stored mark, the recorded commit, or the trust policy. Its attestation record write reports the cycle superseded, and the content the cycle wrote before that point stays. [Recover from a refusal](../signing-and-attestation/registry/ingest#recover-from-a-refusal) lists every order of the update and a running cycle.
- A freeze window does not block the update. The cycle the update requests is refused until the window ends, and the next cycle reads the stored reset.

`--restore-trust-from <file>` reads the layer object of the layer that `--id` names, as `podium layer show <id>` wrote it, and sends its `trust_mode`, `trust_requirements`, `trust_require_types`, and `trust_layer_root`, with the mark reset. A member that the object omits or holds as `null` is cleared. When the object holds an `attested_commit` and its `source_type` is not `local`, the command sends it as the commit of the reset. For a `local` layer it sends no commit, so the update clears the mark and the recorded commit, and the next cycle that passes the layer step records the commit again. Save a layer's policy and restore it with its mark in one write:

```
podium layer show finance > finance.json
podium layer update --id finance --restore-trust-from finance.json
```

The command exits 1 before any request, with a message that names the problem, when the file cannot be read or its content is refused:

- the content is not one JSON object, such as an empty file, a JSON array, or an object followed by more data;
- the object has no string `id`, or its `id` differs from `--id` byte for byte, which covers the output of `podium layer list`, a requirements file, and the object of another layer;
- the object has no non-empty string `source_type`;
- a policy member or `attested_commit` is not of the type the layer object gives it;
- the `attested_commit` it would send is not 40 or 64 lowercase hexadecimal digits. Lower the value or remove the member, because the registry stores the commit in lowercase and a rewritten value would no longer match the saved object.

A misuse of the flags exits 2 before any file is read: `--restore-trust-from` without a file, without `--id`, or beside a flag of the other form. For a layer of a custom source type whose provider answers no lineage query, the registry refuses the restored commit with `registry.invalid_argument`; remove `attested_commit` from the file before the restore.

#### Repository credential updates

- Omitting both `--repo-token-file` and `--clear-repo-credential` keeps the stored credential.
- The exit-2 refusals of `podium layer register` apply, apart from the `--repo` rule.
- `--repo-token-file` and `--clear-repo-credential` each satisfy "at least one mutable field".
- `--repo-username` applies only with `--repo-token-file`, so `--repo-username ''` alone sends no field. It exits 2 with `error: at least one mutable field must be provided`.
- A stored username from a credential an earlier release accepted inside `--repo` can hold a character that `repo_username` may not carry. The registry then refuses the update with `400 registry.invalid_argument` naming `repo_username`, and the update must pass `--repo-username` with the token.

#### Withdrawing visibility

The visibility flags withdraw as well as grant, because the update endpoint applies the visibility members the command sends and leaves the ones it omits.

- `--public=false` withdraws the public axis, and `--organization=false` withdraws the organization axis.
- A repeated `--group` or `--user` naming fewer members narrows the list.
- `--clear-groups` and `--clear-users` empty their list, which the repeatable flags cannot express.
- Combining `--clear-groups` with `--group`, or `--clear-users` with `--user`, is refused before any request is sent. The command prints `error: --group cannot be combined with --clear-groups, and --user cannot be combined with --clear-users` and exits 2.
- Withdrawing every axis leaves a layer that the visibility evaluator reports visible to no caller the registry resolves to a subject. Re-granting one axis restores it.
- An unauthenticated registry keeps every layer visible, so a withdrawal applied there takes effect once an identity provider is configured.
- A layer declared in `registry.yaml` is re-seeded from that declaration at every start, visibility, repository credential, and trust policy included. A withdrawal or a credential change applied to a declared layer reverts at the next start. Make the change in the declaration to make it durable. A trust flag on a declared layer is refused instead, as [Trust policy updates](#trust-policy-updates) states.

#### User-defined layers

`--owner`, `--public`, `--organization`, `--group`, `--user`, `--clear-groups`, and `--clear-users` apply to an admin-defined layer. A stored user-defined layer has its owner and its implicit `users: [<owner>]` visibility fixed at registration. Against such a layer, the command's patch is checked flag by flag: the registry compares the value each flag would store with the value the layer holds, whichever caller runs it.

| Flag outcome | Flags |
|:--|:--|
| Refused with `registry.invalid_argument` carrying `details.constraint: "immutable_visibility"`, because the flag would change the stored value | `--public`, `--organization`, `--group`, a `--user` naming anyone other than the owner, an `--owner` naming another subject, and `--clear-users`, which empties the stored list. |
| Admitted, because the value restates what the layer holds and asserts nothing | `--public=false`, `--organization=false`, `--user <owner>`, `--owner <owner>`, and `--clear-groups` against a layer storing no group. |

The refusal rejects the whole patch, so no other flag the same command carries is applied. To widen such a layer, an administrator re-registers its ID as an admin-defined layer.

#### Local path updates

`--local` patches the layer's filesystem path on the registry host and falls under the local-source rule. A patch carrying it from a caller without the per-tenant `admin` role is rejected with `auth.forbidden` carrying `details.constraint: "local_source"`, whatever the layer's stored source type. A patch that does not carry `--local` is not subject to that rule. An unauthenticated registry admits the patch.

### `podium layer watch`

Polls a layer's source for changes at a fixed interval and triggers a reingest on each tick. It works against `local`-source layers and against `git`-source layers with no webhook configured, for example on a developer machine without a public ingress. Each tick posts to `/v1/layers/reingest`, and the command runs until interrupted.

```
podium layer watch <id> [--interval <duration>]
```

| Flag or argument | Effect |
|:--|:--|
| `<id>` | Layer ID. |
| `--id <id>` | Names the layer as the positional `<id>` does. |
| `--interval <duration>` | Go duration string, such as `30s` or `1h`. Default: `1m`. A non-positive value is rejected. |

The command exits 2 before it sends any request in these cases:

- Both `<id>` and `--id` are given with different values. The command prints `error: layer id "<positional>" conflicts with --id "<flag>"`.
- A second positional argument is given. The command prints the usage line.

On a registry that authenticates its callers, some watch loops fall under the local-source rule described in the [layer management](#layer-management) terms. A watch loop over a `local`-source layer, or over a `git` layer whose repository string resolves to the Git file transport, drives a reingest that the rule authorizes only to a caller holding the per-tenant `admin` role. Any other caller is refused on each tick with `auth.forbidden` carrying `details.constraint: "local_source"`. An unauthenticated registry admits each tick. See [Who may register a local-source layer](../deployment/content/layer-sources#who-may-register-a-local-source-layer).

---

## Admin

Admin commands require the `admin` role on the tenant. Admin grants are recorded as `(identity, org_id, "admin")` rows. Manage them with `podium admin grant` and `podium admin revoke`.

### `podium admin tenant`

Manages tenants at runtime on a multi-tenant registry.

- The instance-operator role authorizes the group. It is distinct from the per-tenant `admin` role. An operator is seeded at boot through `PODIUM_OPERATOR_ADMINS`, which [Configuration](configuration#tenancy-and-administrators) describes, and authenticates as any caller does.
- The commands are available only when the registry runs in multi-tenant mode (`PODIUM_MULTI_TENANT`). A single-tenant registry rejects them with `registry.tenant_management_unavailable`.
- `--registry` is required on each command and defaults to `PODIUM_REGISTRY`.

```
podium admin tenant create <name> [--storage-bytes N] [--search-qps N] [--materialize-rate N] [--audit-volume-per-day N] [--max-user-layers N] [--expose-scope-preview true|false] --registry <url>
podium admin tenant list [--json] --registry <url>
podium admin tenant update <id> [--storage-bytes N] [--search-qps N] [--materialize-rate N] [--audit-volume-per-day N] [--max-user-layers N] [--expose-scope-preview true|false] [--active true|false] --registry <url>
podium admin tenant deactivate <id> --registry <url>
```

| Command | Effect |
|:--|:--|
| `create <name>` | Provisions a tenant and derives the org ID from the name. Create is idempotent: re-creating an existing name returns that tenant unchanged. The quota and scope-preview flags set the tenant's initial values, and an omitted flag takes the deployment default. |
| `list` | Lists every tenant. `--json` prints the registry response verbatim: an object whose `tenants` key holds the array. |
| `update <id>` | Sends only the flags passed, so an omitted flag leaves that field unchanged. `--active true` reactivates a deactivated tenant, and `--active false` deactivates it. The command cannot change the name, which is fixed at create. |
| `deactivate <id>` | Soft-deactivates the tenant. A deactivated tenant stops resolving while its data persists. `update <id> --active true` reactivates it. |

| Flag | Effect |
|:--|:--|
| `--storage-bytes N` | Per-tenant storage budget in bytes. `0` disables the budget. |
| `--search-qps N` | Per-tenant search QPS budget, enforced by each replica on the requests it serves. `0` selects the deployment default (`PODIUM_QUOTA_SEARCH_QPS`). A negative value disables the budget for the tenant. |
| `--materialize-rate N` | Per-tenant materialization rate budget in requests per second, enforced by each replica on the requests it serves. `0` selects the deployment default (`PODIUM_QUOTA_MATERIALIZE_RATE`). A negative value disables the budget for the tenant. |
| `--audit-volume-per-day N` | Per-tenant audit-volume budget per UTC day, counted across every replica. `0` selects the deployment default (`PODIUM_QUOTA_AUDIT_VOLUME_PER_DAY`). A negative value disables the budget for the tenant. |
| `--max-user-layers N` | Per-identity cap on user-defined layers. A positive value is enforced ahead of the deployment default. `0` selects the deployment default (`PODIUM_MAX_USER_LAYERS`, or 3 when that is unset). A negative value disables the cap. |
| `--expose-scope-preview true\|false` | Whether the tenant exposes aggregate scope-preview counts. |
| `--active true\|false` | `update` only. Sets the tenant's active state. |

### `podium admin scim import`

Imports a SCIM directory file that a release before 0.8.0 wrote into one tenant's directory.

```
podium admin scim import --org <org> [--merge] [--all-records-into-this-tenant] <file>
```

- `<org>` is an org ID or an org name, which the command resolves to an active tenant as request routing does.
- The command reads the registry's configuration, as a registry start does, and opens the metadata store directly, so it runs where the registry's store credentials are. It does not call the registry over HTTP, and a running registry serves the imported records at once.
- Each record keeps its `id`, names, `externalId`, email, `active` state, and members. Users of the file whose `userName` values differ only in letter case become one user, as [Directory files of earlier releases](../deployment/identity/groups#directory-files-of-earlier-releases) describes, and the command prints each merge and each record or member it does not import.
- The import is one transaction of the metadata store, so it applies whole or not at all, and imports into one tenant run one at a time. When another writer changed the directory in a way that conflicts with the import after the command read it, the command writes nothing and exits 1; run it again.
- Without `--merge`, a file record whose `id`, `userName` (ignoring letter case), or `displayName` the tenant already holds is a conflict. The command then writes nothing, prints every conflict to standard error, and exits 1.
- With `--merge`, a file user whose `userName` matches a stored user is that stored user, and a file group whose `displayName` names a stored group adds its members to it. The command prints every such mapping and one `added user <id> ("<userName>") to group <id> ("<displayName>")` line for each membership it adds. The merge only adds: it removes no member from a group and deactivates no user. A file record whose `id` the tenant holds under another name is still a conflict.
- On a multi-tenant registry the command refuses, and exits 1, unless it carries `--all-records-into-this-tenant`. A file of an earlier release holds the records of every tenant and carries no tenant field, so the import gives the tenant `--org` names every user and group of the file. A full provisioning cycle from each tenant's identity provider repopulates each tenant's directory without that effect.
- On a tenant held for a `config.scim_name_fold_collision`, the command refuses inside its transaction, writes nothing, and exits 1. Resolve the hold with [`podium admin scim users`](#podium-admin-scim-users) first.
- The command ends with the numbers of users and groups it created, merged, and did not import.
- An org that names no active tenant, and a file that cannot be read or parsed, exit 1. A missing `--org` or file exits 2 with the usage text.
- [Directory files of earlier releases](../deployment/identity/groups#directory-files-of-earlier-releases) describes when a registry imports the file at startup instead.

### `podium admin scim users`

Deletes a user from one tenant's SCIM directory and recomputes the tenant's case-folded `userName` forms, to resolve a `config.scim_name_fold_collision` hold.

```
podium admin scim users --org <org> --delete <id>
```

- `<org>` is an org ID or an org name, and `<id>` is the user's SCIM `id`, which the start log names.
- The command reads the registry's configuration and opens the metadata store directly, as `podium admin scim import` does.
- The deletion, the recomputation, and the release are one transaction of the metadata store. When no collision remains, the command releases the tenant's hold, and a running registry accepts the tenant's user creations and `userName` changes again without a restart. When a collision remains, it deletes the user, prints the users still in the collision, keeps the hold, and exits 1. A failed run changes nothing.
- An `<id>` that names no user of the tenant, such as on a run repeated after a deletion, deletes nothing; the command still recomputes the keys and releases the hold when no collision remains.
- An org that names no active tenant exits 1. A missing `--org` or `--delete` exits 2 with the usage text.

### `podium admin grant` / `podium admin revoke`

Grants or revokes the tenant `admin` role for a user.

```
podium admin grant <user-id> --registry <url>
podium admin revoke <user-id> --registry <url>
```

The user identity is positional. `--registry` is required and defaults to `PODIUM_REGISTRY`.

### `podium admin show-effective`

Prints the effective per-layer visibility for any identity, for debugging visibility issues.

```
podium admin show-effective <user-id> [--group <g>]... --registry <url>
```

| Flag | Effect |
|:--|:--|
| `--group <g>` | OIDC group claim to evaluate. Repeatable. |
| `--registry <url>` | Registry URL. Required. |

### `podium admin reembed`

Regenerates embeddings. The registry starts no re-embed on its own when the configured embedding model changes, so run this command with no scoping flag in each tenant after a model change. A model change on Pinecone, Weaviate Cloud, or Qdrant Cloud also needs a fresh index or collection before the pass, as [Model changes on Pinecone, Weaviate Cloud, and Qdrant Cloud](../deployment/services/vector-backends#model-changes-on-pinecone-weaviate-cloud-and-qdrant-cloud) describes. The command also runs ad-hoc and scoped re-embeds.

```
podium admin reembed [--artifact <id> --version <semver>]
                     [--only-missing] [--since <rfc3339>]
                     --registry <url>
```

| Flag | Effect |
|:--|:--|
| `--artifact <id>` | Re-embed one specific artifact. Requires `--version`. |
| `--version <semver>` | The version to re-embed. Required with `--artifact`. |
| `--only-missing` | Skip artifacts that already have a vector. Scopes a tenant-wide pass. |
| `--since <rfc3339>` | Re-embed only artifacts ingested at or after this RFC3339 timestamp. Scopes a tenant-wide pass. |
| `--registry <url>` | Registry URL. Required; defaults to `PODIUM_REGISTRY`. |

With no `--artifact`, the command runs a tenant-wide pass, and `--only-missing` and `--since` compose to scope it. When `PODIUM_LINT_SEMANTIC_OVERLAP` is `on`, a full pass also recomputes the semantic overlap records of every artifact it re-embeds. The command exits 1 and prints the error envelope on standard error when the request fails. A registry with no vector search configured answers `404 registry.reembed_unavailable` with `retryable: false`, because the request cannot succeed until the operator configures a vector backend and an embedding source. A registry in public mode admits the request only with its operator token: the command sends `PODIUM_OPERATOR_TOKEN` from its environment in the `X-Podium-Operator-Token` header, and the registry answers `403 auth.forbidden` when the variable is unset or holds another value.

### `podium admin rebuild-overlap`

Recomputes the semantic overlap records of every served artifact of the caller's tenant, including artifacts whose vector the outbox has not written yet. The registry keeps the records current on its own, at ingest, through a startup pass after the startup ingest, through its periodic sweep, and after a full re-embed, so this command is for a recomputation that cannot wait for the next sweep.

```
podium admin rebuild-overlap --registry <url>
```

| Flag | Effect |
|:--|:--|
| `--registry <url>` | Registry URL. Required; defaults to `PODIUM_REGISTRY`. |

Against a registry in public mode, set `PODIUM_OPERATOR_TOKEN` to the registry's value. The command sends it as `podium admin reembed` does.

The command calls `POST /v1/admin/overlap/rebuild`, which [Rebuild overlap records](http-api#rebuild-overlap-records) describes, and prints the two counts of the response:

```
computed: 42
failed: 0
```

A computation stores nothing and counts in neither number when its artifact gains a newer served version first. The command exits 0 when `failed` is zero. It exits 1 when `failed` is not zero, and when the response is an error envelope, which it prints on standard error. A registry with the semantic overlap check off, or with no search index, answers `404 registry.overlap_rebuild_unavailable` with `retryable: false`, because the request cannot succeed until the operator changes the configuration. A missing `--registry` exits 2.

### `podium admin runtime`

Writes a trusted runtime signing key into the keys file that the `injected-session-token` verifier reads at startup. Like `podium admin erase --local`, this is a local form: it edits a file on the host rather than calling a registry. The registry exposes no request-time registration endpoint.

```
podium admin runtime register --keys-file <path> --issuer <name> --algorithm <alg> --public-key-file <path>
```

| Flag | Effect |
|:--|:--|
| `--keys-file <path>` | Path to the registry's runtime keys file, the same path the registry process reads from `PODIUM_RUNTIME_KEYS_PATH`. Required; it takes no environment default. |
| `--issuer <name>` | Issuer name the runtime puts in the token's `iss` claim. Required. |
| `--algorithm <alg>` | JWS algorithm the runtime signs with: `RS256`, `RS384`, `RS512`, `ES256`, `ES384`, `ES512`, `EdDSA`, or `ML-DSA-87`, written exactly so. Required. `ES384`, `RS256` with an RSA key of at least 2048 bits, and `ML-DSA-87` are recommended. |
| `--public-key-file <path>` | Path to the PEM-encoded public key. Required. The command reads the file and parses it against `--algorithm`, so a mismatched key fails here instead of at the registry's next start. An `RS*` algorithm takes an RSA key of at least 2048 bits, an `ES*` algorithm a key on its own curve (P-256, P-384, or P-521), `EdDSA` an Ed25519 key, and `ML-DSA-87` an ML-DSA-87 key. |

Notes:

- A key that does not meet the requirement of `--algorithm` exits 1 with the reason and the recommended algorithms on standard error, and the file is left unchanged.
- The command reads the existing records and rewrites the whole file. The keys file therefore has a single writer, and the result of concurrent `register` invocations is undefined.
- A record of the same issuer replaces the existing one. An existing record of the same issuer that breaks the runtime key rule, which refuses the registry's start, is replaced as well. Any other record that breaks the rule, or that does not parse, makes the command exit 1 and leaves the file unchanged; edit or remove that record by hand.
- The registry loads the new record at its next start.
- Read the file back with `cat` or `jq`. It holds public keys alone.

### `podium admin signing-key`

Writes the registry-managed key file that the registry reads at `PODIUM_SIGN_KEY_PATH`. Like `podium admin runtime register`, this is a local form: it edits a file on the host, calls no registry, and opens no store.

```
podium admin signing-key generate --key-file <path> [--algorithm <name>]
podium admin signing-key rotate --key-file <path> [--staged-out <path>] [--algorithm <name>]
```

| Subcommand | Effect |
|:--|:--|
| `generate` | Writes a new signing keypair, with mode `0600`, as a `private:` line and a `public:` line. Refuses to replace an existing file. |
| `rotate` | Reads the existing file and writes a new signing keypair in its place. Keeps the previous public key and every previous `verify:` key as `verify:` lines, so the registry keeps admitting every row they signed. Writes a warning on standard error when the new key is an Ed25519 key. |

| Flag | Effect |
|:--|:--|
| `--key-file <path>` | Path to the registry key file. Required. It takes no environment default, so a bare invocation never resolves `PODIUM_SIGN_KEY_PATH` or `~/.podium/standalone/registry-signing.key`. |
| `--staged-out <path>` | `rotate` only. Also writes the previous key file plus a `verify:` line for the new key to this path. A multi-replica rotation deploys that file to every replica before the rotated file. It must name a file other than `--key-file`. |
| `--algorithm <name>` | Algorithm of the new signing key: `ed25519` or `ml-dsa-87`. `generate` defaults to `ml-dsa-87`. `rotate` defaults to the algorithm of the key it replaces. Any other value is a usage error, and the command writes no file. |

The `private:` line holds a 64-byte Ed25519 private key or a 32-byte ML-DSA-87 seed, and the `public:` line its 32-byte or 2592-byte public key. A key file carries zero or more `verify:` lines, each a base64 Ed25519 or ML-DSA-87 public key trusted for verification only. The `public:` key and the `verify:` keys form the registry's verification key set. A registry whose signing key is ML-DSA-87 serves delivery record version 4, which consumers of a release that implements only version 3 refuse, so [Rotate the key to ML-DSA-87](../signing-and-attestation/registry/delivery-keys#rotate-the-key-to-ml-dsa-87) gives the order in which consumers and registries move.

Both subcommands print the following:

1. The verification key set, as a comma-separated list of base64 keys with the signing key first. This is the value a consumer's `PODIUM_SIGNATURE_VERIFY_KEY` takes.
2. One line per key: `key_id=<hex> role=signing` for the signing key and `key_id=<hex> role=verify` for each `verify:` key. The `key_id` is the lowercase hex of the first 8 bytes of the SHA-256 digest of the public key.

| Exit code | Meaning |
|:--|:--|
| `0` | Success. |
| `1` | Any other error. |
| `2` | Usage error, including a missing `--key-file` and an `--algorithm` value other than `ed25519` and `ml-dsa-87`. |

The registry loads the key file once, at start, so a running registry picks a rotated key up at its next start. [Rotating the signing key](../signing-and-attestation/registry/delivery-keys#rotate-the-signing-key) gives the procedure.

### `podium admin layer-keys`

Runs every part of the per-layer key migrations that the store lacks, `layer-keys-1` and then `vector-keys-1`, in order, and exits without binding a listen address. The same command runs as `podium-server layer-keys migrate`, which is the form the container image carries and the form the chart's migrate Job runs in its `layer-keys` mode. It reads the configuration a registry start reads. It opens neither the vector backend nor the embedding provider and makes no embedding request, so it requires none of their settings, such as an embedding provider API key or `PODIUM_NO_EMBEDDINGS`. It looks for the pgvector or sqlite-vec table in the store's own databases and in the `PODIUM_PGVECTOR_DSN` database. [Rollback floor for per-layer keys](../deployment/operations/upgrade-notes#rollback-floor-for-per-layer-keys) gives the upgrade procedure: stop every registry process of the previous release and back up the store before the first run.

```
podium admin layer-keys migrate
podium-server layer-keys migrate
```

The command prints one line per part it committed, with what the part changed, and a last line with the number of parts. A run that finds every part recorded commits none. A run that stops partway leaves the parts it committed, and the next run skips them. It refuses a store that records a key migration this build does not know, or a rollback floor above the build's floor level, with `config.store_from_newer_release`, writing nothing. The run records the build's rollback floor with the first part it commits, as [Rollback floor recorded in the store](../deployment/operations/upgrade-notes#rollback-floor-recorded-in-the-store) describes. It exits with status 0 on success, 2 on a usage error, and 1 on any other error.

### `podium admin sign-stored-rows`

Rewrites stored content hashes under the current release's rules or, once that rewrite is recorded, re-signs the rows a verification-only key verifies, signing under the registry signing key when signing is on. [The `sign-stored-rows` command](../signing-and-attestation/registry/delivery-keys#the-sign-stored-rows-command) describes when to run it. The same command runs as `podium-server sign-stored-rows`, which is the form the container image carries, and both forms share one implementation. It reads the configuration a registry start reads, opens the same store and object storage, binds no listen address, and exits. Under the `cnsa2` cryptography profile it evaluates the signing key and the `verify:` keys of `PODIUM_SIGN_KEY_PATH` as a registry start does: an Ed25519 key without a `signing` entry in `PODIUM_CRYPTO_EXCEPTIONS` refuses the command with `config.crypto_profile_violation` and exit status 1 before it opens the store.

```
podium admin sign-stored-rows [--include-unsigned] [--dry-run | --plan-digest=<digest>]
podium-server sign-stored-rows [--include-unsigned] [--dry-run | --plan-digest=<digest>]
```

| Flag | Effect |
|:--|:--|
| `--include-unsigned` | Also sign every stored row that carries no signature. The flag is the operator's attestation for every unsigned row the reviewed dry run lists, because an unsigned row carries no evidence of who stored it. Outside `--dry-run` it requires `--plan-digest`. With signing off, the command refuses it. |
| `--dry-run` | Print every write the command would make and make none. The output format is under [Dry-run output](#dry-run-output). |
| `--plan-digest=<digest>` | Bind the run to the plan a reviewed `--dry-run` printed. Required with `--include-unsigned`, and optional otherwise. See [Plan digest](#plan-digest). |

#### Dry-run output

A dry run prints these lines, in order:

1. One `dry-run:` line per planned row, in ascending order of tenant, layer, artifact ID, and version: `<tenant>/<artifact>@<version> class=<class> target=<hash> write=<bool> sign=<bool> signed_by=<state> stored=<hash>`.
2. A header line: `dry-run: plan mode=<mode> include_unsigned=<bool> signing_key=<key_id> verify_keys=<key_id,...>`.
3. The totals a run would report.
4. Last, `dry-run: plan digest sha384:<hex> over <K> row(s)`.

In the row lines, `signed_by` is the `key_id` that verifies the stored envelope, `unsigned`, `unverified`, or, with signing off, `unchecked`. `stored` is the row's stored content hash. `K` counts the rows the digest covers, which are every planned row other than one reported `class=migrated`.

A dry run writes no row, no record of the rewrite's completion, and no rollback floor record. A run records the build's rollback floor before its first write. A store that records a rollback floor above the build's floor level is refused with `config.store_from_newer_release` before the command applies the schema, in a dry run and in a run. Opening the store otherwise applies the store's additive schema, which adds each table, column, and index that the store lacks, such as the empty `data_migrations` table on Postgres and the `idx_deps_from` index of the dependency edges.

#### Plan digest

The `--plan-digest` value is `sha384:` followed by 96 lowercase hexadecimal digits, taken from the dry run's last line. Under an ML-DSA-87 signing key, the digest also covers the SHA-384 content digest of each planned row, which that key signs. Before it writes anything, the command computes the digest of the plan it builds. When that digest differs, the command writes no row, no audit event, and no completion record. It prints its own plan as `plan:` lines in the dry-run format and exits with status 3.

These combinations are usage errors, which the command refuses before it opens the store:

- `--plan-digest` given with `--dry-run`.
- A malformed digest.
- A `sha256:` digest of 64 hexadecimal digits, which is the form a dry run of 0.8.0 or an earlier release prints. The message states this and tells the operator to run the dry run again with this release.
- `--include-unsigned` given without `--dry-run` and without `--plan-digest`.

The digest depends on the completion-record mode, the `--include-unsigned` setting, the signing `key_id` and the verification-only `key_id`s, and each covered row's tenant, layer, ID, version, stored hash, outcome, target, sign decision, and signature state. A store, DSN, bucket, or Secret change that leaves those values identical does not change it.

| Change between the dry run and the run | Effect |
|:--|:--|
| A row is stored after the command builds its plan. | The row is absent from that plan, and the command leaves it as it is. |
| A signing registry ingests a row. | The row is at the current hash and signed under the current key, so it is reported `class=migrated` and leaves the digest unchanged. |
| A row is purged, or its object-held body is deleted. | The digest changes when the digest covered that row. |
| The dry run and the run use different releases. | The digest's byte encoding belongs to the release that computes it, so the two can disagree, and the run then refuses. |

#### Signing behavior

- The command re-signs under the signing key every row whose stored signature a `verify:` key verifies and whose stored bytes reproduce its stored hash or the previous release's digest.
- It never signs a row whose envelope fails under every key of the verification key set. It leaves a row already signed under the signing key at the current hash untouched.
- It signs each unsigned row the first start would sign, which it does only when the store is the SQLite store in the key file's directory. Beyond those rows, it signs a row that carries no signature only under `--include-unsigned`. Without the flag, such a row is moved to the new digest when its bytes reproduce the previous release's digest, and is left unsigned.
- With signing on, it refuses with `config.signature_provider_unavailable`, writing nothing, when the key file at `PODIUM_SIGN_KEY_PATH` is absent. It never generates a key. A malformed key file, or one whose `public:` line is not the public half of its `private:` line, refuses it with the same code.
- With signing off (`PODIUM_SIGN=none`), it rewrites without signing. It moves each reproducible unsigned row to the new digest, signs and re-signs no row, and records completion under the same rule. It refuses `--include-unsigned` given with `--dry-run` or `--plan-digest` with `config.signature_provider_unavailable`, writing nothing. `--include-unsigned` given alone stays a usage error.
- Whether or not the completion record is present, the command and its `--dry-run` refuse, writing nothing, when no signer is configured and a signed row's stored bytes reproduce the previous release's digest. The rewrite would strand that row's signature.
- It is subject to the same refusal as a registry start for a signing key that is not persisted with the store.

#### Running beside registry processes

- When the store records that the first-start rewrite of stored content hashes has completed, the command may run while registry processes on this release serve the store. Each write replaces a row only when its stored content hash and stored signature are the ones the command read.
- When the store holds no such record, the command performs that rewrite in place of the first start and records its completion. It then runs only while no registry process on the previous release serves the store. The command binds nothing and cannot detect such a process, so stop every one first.
- While no completion is recorded, a registry start over a store that holds a manifest row is refused in either signing mode. The refused start rewrites no manifest row, signs no row, and records no completion. The refusal names this command, which performs the rewrite in place of that start.
- The exception to that refusal is the SQLite store in the directory of the key file at `PODIUM_SIGN_KEY_PATH`, or at the default key location when that variable is unset.
- A store that holds no manifest row records completion at its first start.

#### Output and exit codes

The command prints the rewrite's summary line, `rehash: <n> rewritten, ...`, in both signing modes. With signing on, it then prints `rehash: <n> unsigned left`, and `rehash: verify key <key_id>: <n> row(s) still signed under it` for each verification-only key, including a key with a count of zero. With signing off, it prints neither.

The per-key count covers every row that key verifies and that the run did not re-sign. The count supports removing the key from the verification key set only when the run exits 0.

| Exit code | Meaning |
|:--|:--|
| `0` | Success, or `--help`, which prints the usage text. |
| `1` | The command is refused, a row holds the completion record back, or a write fails. |
| `2` | Usage error. The command prints its usage text. |
| `3` | The plan differs from the one `--plan-digest` names. |

The command appends an `artifact.signed` audit event for each row it signs to the destinations `PODIUM_AUDIT_LOG_PATH` lists. When the list names `stdout`, standard output carries those audit JSON lines beside the `plan:`, `dry-run:`, and `rehash:` summary lines. Each audit record is one complete JSON line that begins with `{`, so a collector that parses JSON separates the two. When the list names the file destination of a registry that is serving, the command and the registry both append to that file, as the shared-file item of [Loss accounting](audit-events#loss-accounting) describes.

### `podium admin migrate-to-standard`

Pumps a standalone deployment's state (SQLite metadata plus the filesystem object store) into a standard deployment (Postgres plus S3). The source flags default to the standalone layout under `~/.podium`, so the short form runs verbatim on a standalone host.

```
podium admin migrate-to-standard --postgres <dsn> --object-store <url>
                                 [--source-sqlite <path>] [--source-objects <path>]
                                 [--source-audit-log <path>] [--target-audit-log <path>]
                                 [--dry-run]
```

| Flag | Effect |
|:--|:--|
| `--postgres <dsn>` | Target Postgres DSN. Implies `--target-store=postgres`. |
| `--object-store <url>` | Target object store: `file:///path` (filesystem) or `s3://[key:secret@]endpoint/bucket[?region=R&ssl=false]` (S3). |
| `--source-sqlite <path>` | Source SQLite path. Default: `~/.podium/standalone/podium.db`. |
| `--source-objects <path>` | Source filesystem object store path. Default: `~/.podium/standalone/objects`. |
| `--source-audit-log <path>` | Source audit log file. Default: `~/.podium/audit.log`. |
| `--target-audit-log <path>` | Target audit log file. The audit history is copied only when this is set; otherwise the command warns that it was not copied. |
| `--dry-run` | Report the source plan (tenant, manifest, layer-config, and admin-grant counts); migrate nothing. |

Granular target overrides are available for non-default destinations and for advanced S3 configuration: `--target-store`, `--target-postgres-dsn`, `--target-sqlite`, `--target-objects`, `--target-objects-type`, and the `--target-s3-*` family.

#### What the command copies

- Every tenant in the source store, active or deactivated: each tenant's record (its name, quotas, `expose_scope_preview` setting, and active state) and its manifests, layer configs, admin grants, and SCIM directory.
- The content blobs, whole.
- The whole audit log, when `--target-audit-log` is set.

It does not copy instance-operator grants; the target seeds them from its own `PODIUM_OPERATOR_ADMINS`. Dependency edges are regenerated by the next ingest.

The SCIM directory is copied exactly, with its ids. When the target tenant already holds a SCIM user or group with the `id`, `userName` (ignoring letter case), or `displayName` of a source record, the command names every such conflict, copies no SCIM record of that tenant, and fails. A second run against a target that an earlier run filled fails this way, so recreate the target store empty before a second run.

When the target store already holds a tenant under a source tenant's ID, the command writes the source's quotas, `expose_scope_preview` setting, and active state over it. Apart from its record of the rewrite of stored content hashes, which the next section describes, the command removes nothing from the target store.

A tenant other than the `default` org receives requests on the target only when the target runs in multi-tenant mode with an identity provider it verifies (see `PODIUM_MULTI_TENANT` in [Configuration](configuration#tenancy-and-administrators)).

#### Key migrations of the target

Stop every registry that serves the target store, and the source registry, before the command runs: the command changes the keys of a target that an earlier release wrote, and no registry may serve the store while its keys change. Before it copies the first row, the command runs on the target store every part of the per-layer key migrations that the target lacks, which on an empty target writes only their records, and copies each row with its layer. It reads a source store that 0.7.0 or a later release wrote. It refuses a target that records a key migration its build does not know with `config.store_from_newer_release`, writing nothing, and it refuses a source or a target that records a rollback floor above the build's floor level with the same code before it opens either store's schema. A tenant creation on the target that would still have to run a key-migration part that changes the store stops the command with `config.layer_keys_migration_required` on standard error and a non-zero exit, and writes no tenant; that happens only when the target changes between its key migrations and the copy. Run `podium-server layer-keys migrate` against the target and run the command again.

#### Content hashes and signing

The command copies each row as the source stores it and clears the target store's record of the rewrite of stored content hashes, so the rewrite runs again over the copied rows.

- Where the target is the SQLite store in the key file's directory, the target registry's next start runs the rewrite.
- For any other target, such as a Postgres store, the target registry's start is refused in either signing mode until `sign-stored-rows` runs against the target store. That means a `--dry-run`, a review of its report, and a run with its `--plan-digest`. With signing on, the run repeats the dry run's `--include-unsigned` setting. With signing off, it runs with `PODIUM_SIGN=none` in its environment.

A `git` layer's remote is an exception to the row-for-row copy. The command reads and writes layers through the store, so the target holds each layer's URL credential in the form the release that runs the command writes ([Rollback floor for the layer credential columns](../deployment/operations/upgrade-notes#rollback-floor-for-the-layer-credential-columns)).

The target registry signs with the source's key. Before the target's first start after the migration, place the source's registry signing key at the target's `PODIUM_SIGN_KEY_PATH`, replacing any key file already there, or create the chart's signing Secret from it. [Migrating to clustered](../deployment/modes/migrating#single-node-to-clustered) gives the copy step. The failure cases are these:

| Target key state | Result |
|:--|:--|
| No key file | The target is refused at start. |
| Any key other than the source's | Every copied signed row stays untouched, and the `sign-stored-rows` dry run such a target requires reports each of them `class=signature_unverified`. |

With the wrong key in place, two kinds of row fail:

- A row the source had already rewritten is refused with `materialize.signature_invalid`. Placing the source's key and restarting the target repairs it.
- A row that a source that never started on this release still held at the previous content hash is refused with `materialize.content_hash_mismatch`. It needs the target store recreated empty and the command run again with the source's key in place. Where the target is outside the SQLite store in the key file's directory, `sign-stored-rows` then runs before the target's start.

#### Running the migration

- No registry process runs on the target store while the command runs. Stop a target registry that is already running first, and start or restart it only after a run of the command that succeeds.
- Recreate the target store empty before the command runs again when a run failed with the immutability error.
- Also recreate it when a registry started on the target store, or the source registry started on the new version, at any point after the command's first run against it began. A re-run into that store fails with the immutability error at the first copied row the two stores hold at different hashes.

### Verifying integrity

There is no `podium admin verify` command. Artifact signature verification is the top-level [`podium verify <artifact>`](#podium-verify).

When `PODIUM_AUDIT_LOG_PATH` lists a file destination, the registry verifies audit-chain integrity automatically on the `PODIUM_AUDIT_VERIFY_INTERVAL_SECONDS` schedule. When it lists none, as with the Helm chart's `stdout` default, the receiving system applies the `prev_hash` check to the shipped stream (see the [Receiver checks](audit-events#receiver-checks) section of the audit events reference).

### SCIM provisioning

There is no SCIM sync command. SCIM is a server-side push from the identity provider to `/scim/v2/`, and the IdP sends group and membership updates. [Groups](../deployment/identity/groups) describes the receiver and its settings.

### `podium admin erase`

Performs a GDPR right-to-erasure for one user: it purges the user's owned layers and redacts the user's identity in audit records.

```
podium admin erase <user-id> --salt <salt> --registry <url>
podium admin erase <user-id> --salt <salt> --local --operator <admin-id> [--audit-path <path>]
```

| Flag or argument | Effect |
|:--|:--|
| `<user-id>` | User identity to erase. |
| `--salt <salt>` | Salt for the tombstone hash. Required, because an empty salt yields a guessable tombstone. |
| `--registry <url>` | Registry for the default form. Defaults to `PODIUM_REGISTRY`. |
| `--local` | Run the local form. |
| `--audit-path <path>` | Audit log file for the local form. Default: `~/.podium/audit.log`. Passing it selects the local form. |
| `--operator <admin-id>` | Invoking admin, recorded by the local form. Required with the local form. |

| Mode | Effect |
|:--|:--|
| Registry (default) | Calls `/v1/admin/erase`. Requires `--registry`. The registry unregisters and purges the user's owned layers. The store retention sweep deletes the layers' search vectors before it purges their records; while the vector backend cannot delete them, the purge is deferred and retried at each sweep, and each deferral increments `podium_layer_purge_deferred_total` and records a `layer.purge_deferred` event in the tenant's audit stream. When the registry's audit list names a file destination, it also redacts the user identity in the audit records of the tenant the request acts in. The authenticated session identifies the invoking admin. |
| Local (`--local` or `--audit-path`) | Rewrites an audit log file directly. Requires `--operator`. Every tombstone uses the one `--salt` supplied. |

Registry form:

- The registry form also replaces the user's identity in the change events the registry keeps for the tenant and removes their groups. It matches the user ID and the identities the tenant's audit records pair with it. The local form does not reach the change events.
- On a registry started with `PODIUM_MULTI_TENANT=true`, the registry form acts in the tenant the caller's organization selects and redacts only that tenant's audit records.
- A registry in public mode admits the request only with its operator token. The command sends `PODIUM_OPERATOR_TOKEN` from its environment in the `X-Podium-Operator-Token` header, and the registry answers `403 auth.forbidden` when the variable is unset or holds another value.
- Records that carry no tenant are left unchanged, and the response reports nothing about them. When the list names a file destination, the local form redacts them in that file. Otherwise the receiving system owns their redaction (see [Retention and erasure](audit-events#retention-and-erasure)).
- When `PODIUM_AUDIT_LOG_PATH` lists no file destination, such as the Helm chart's `stdout` default, the registry rewrites no record and records only `user.erased`. The receiving system redacts the records already delivered to it.

Local form:

- `--audit-path` may name the file destination that `PODIUM_AUDIT_LOG_PATH` lists. The local form then redacts every record in it, whatever its tenant.
- The local form's `user.erased` event is written to that file only and reaches no other destination.
- Stop the registry first, because a running registry's next write would break the rewritten chain.

Redaction replaces `sub` with `redacted-<sha384(sub+salt)>` and preserves audit event sequencing. A tombstone written by a release before 0.9.0 keeps its `redacted-<sha256(sub+salt)>` form. Erasure is itself logged as a `user.erased` event.

The local form re-chains every record it keeps under the higher of the file's highest audit schema version and the version of the command, which is 2 when `PODIUM_AUDIT_SCHEMA=2` or `PODIUM_CRYPTO_PROFILE=cnsa2` is set and 1 otherwise. Run it with the registry's own settings, because a version 2 rewrite of a registry's file moves that registry to version 2 (see [Schema versions](audit-events#schema-versions)). Any other value of `PODIUM_AUDIT_SCHEMA` refuses the command with `config.invalid` and exit status 1.

### `podium admin retention`

Applies per-event-type retention policies to the local audit log and drops events older than each policy's window. The command operates on the local log file; the registry-wide retention pass runs server-side.

```
podium admin retention --policy <type>=<duration> [--policy <type>=<duration>]... [--audit-path <path>]
```

| Flag | Effect |
|:--|:--|
| `--policy <type>=<duration>` | Maximum age for one event type, for example `artifacts.searched=720h`. Repeatable, and at least one is required. The duration is a Go duration string, and an `Nd` form such as `30d` is also accepted. |
| `--audit-path <path>` | Audit log path. Default: `~/.podium/audit.log`. |

The command prints the number of audit events dropped. It re-chains the records it keeps under the audit schema version that the local form of `podium admin erase` uses, so `PODIUM_AUDIT_SCHEMA` and the `cnsa2` profile apply to it in the same way.

---

## Signing

### `podium sign`

Signs an artifact's content hash or content digest, or a raw content hash, outside the ingest flow.

```
podium sign <artifact> [--registry <url>] [--provider <name>]
podium sign --content-hash <sha256:hex or sha384:hex> [--provider <name>]
```

The `<artifact>` form loads the artifact's record through the registry and signs the value a stored-row signature of the key covers: the record's SHA-256 content hash under an Ed25519 key, and its SHA-384 content digest under an ML-DSA-87 key. Under an ML-DSA-87 key, a record that carries no content digest, which a registry before 0.8.0 serves, fails the command with exit status 1. The `--content-hash` form signs the value it is given without resolving an artifact, under either key, with one exception: under an Ed25519 registry key it refuses a `sha384:` value, signs nothing, and exits with status 1. An Ed25519 signature over the 48 bytes of a `sha384:` value cannot be told apart from a version 3 delivery signature over the same bytes, so the message names the remedies: pass a `sha256:` value, or rotate the registry key to ML-DSA-87. An ML-DSA-87 key signs a `sha256:` or a `sha384:` value. Pass exactly one of the two forms.

| Flag | Effect |
|:--|:--|
| `--registry <url>` | Registry URL used to resolve the `<artifact>` form. Defaults to `PODIUM_REGISTRY`. |
| `--content-hash <hash>` | Sign this content hash directly, instead of resolving an artifact. The default `registry-managed` provider accepts `sha256:` followed by 64 lowercase hexadecimal digits or `sha384:` followed by 96, and refuses any other value, such as one with an uppercase digit or another tag, with `sign failed:` and exit status 1, without signing. `--provider noop` signs any value, and `--provider sigstore-keyless` refuses every tag other than `sha256:`, as before. |
| `--provider <name>` | Signature provider: `registry-managed`, `sigstore-keyless`, or `noop`. Defaults to `PODIUM_SIGNATURE_PROVIDER`, then `registry-managed`. |

| Provider | Behavior |
|:--|:--|
| `registry-managed` | Signs with the deployment's Ed25519 or ML-DSA-87 signing keypair at `PODIUM_SIGN_KEY_PATH` (default `~/.podium/standalone/registry-signing.key`). See the notes below. |
| `sigstore-keyless` | Signs with a short-lived Sigstore certificate and records the signature in a transparency log. See [Sigstore keyless signing](#sigstore-keyless-signing). |
| `noop` | Signs a placeholder that `podium verify` always refuses. |

The `registry-managed` provider uses one signing keypair per registry deployment, Ed25519 or ML-DSA-87. Every process serving that store, and every tenant it serves, shares the keypair. An ML-DSA-87 envelope carries the context string `podium/artifact/v1`, so it verifies as no delivery signature. `podium sign` takes the `private:` line of the key file and does not read `PODIUM_SIGNATURE_VERIFY_KEY`. Its envelope carries the signing key's `key_id`, as every registry-managed envelope does. A `registry-managed` invocation that cannot resolve the key it needs exits non-zero naming `config.signature_provider_unavailable`.

`podium verify <artifact> --signature <envelope>` checks the envelope the `<artifact>` form prints against the value that form signed.

Under `PODIUM_CRYPTO_PROFILE=cnsa2`, `podium sign` evaluates its key and its value before it signs or sends a request. An Ed25519 registry-managed key, unless `PODIUM_CRYPTO_EXCEPTIONS` names `signing`, and the `sigstore-keyless` provider, unless it names `attestation`, refuse the command with `config.crypto_profile_violation` and exit status 2. A `sha256:` value given to `--content-hash` is refused with `materialize.crypto_profile_violation` and exit status 1 unless the entries name `content-pin`; pass the `sha384:` content digest instead. `podium verify` applies the same checks to its verification key set and its value. See [Refusals at use](configuration#refusals-at-use).

#### Sigstore keyless signing

The `sigstore-keyless` provider signs in three steps:

1. It obtains a short-lived certificate from the Fulcio endpoint at `PODIUM_SIGSTORE_FULCIO_URL`, with the OIDC token in `PODIUM_SIGSTORE_OIDC_TOKEN`, and signs the content hash.
2. It obtains an RFC 3161 timestamp over the signature from `PODIUM_SIGSTORE_TSA_URL`.
3. It records the signature in the Rekor v2 transparency log at `PODIUM_SIGSTORE_REKOR_URL`.

The three endpoints default to the Sigstore public-good instances. A Rekor v1 URL fails the signing. The command prints a Sigstore bundle of version 0.3, the format `cosign` and the other Sigstore clients read. The bundle carries the leaf certificate, the message signature over the content hash, the log entry with its inclusion proof and signed checkpoint, and the timestamp, so `podium verify` can check them without contacting any service.

Notes:

- `podium sign` sends each request once and waits for each no longer than `PODIUM_SIGSTORE_REQUEST_TIMEOUT` (60 seconds by default).
- A request that does not complete within that time fails the command with `sign failed:` followed by the service (`fulcio:`, `tsa:`, or `rekor:`), the endpoint URL, and `no response within <deadline>`.
- A request that misses its deadline can still have reached the service. A certificate or a log entry can therefore exist for a signing that printed no bundle, and running `podium sign` again records new ones.
- When `PODIUM_SIGSTORE_OIDC_TOKEN` is unset, `podium sign` exits non-zero with `sign failed: sign: sigstore-keyless not configured` before it contacts any service. The message names no error code.

### `podium verify`

Verifies a signature ad hoc.

```
podium verify <artifact>[@layer:<layer-ref>] [--registry <url>] [--provider <name>] [--signature <envelope>]
podium verify --content-hash <sha256:hex or sha384:hex> --signature <envelope> [--provider <name>]
```

| Form | What it verifies |
|:--|:--|
| `<artifact>` without `--signature` | Resolves the artifact's delivery record, delivery hash, and delivery signature through the registry, recomputes the delivery hash from the record, and verifies the signature over that hash, which is the check `podium-mcp` makes on a load. It uses the verification key set the resolution order below finds. It refuses a response that carries no delivery hash or no delivery signature, and a record that does not reproduce its delivery hash, with `materialize.content_hash_mismatch`. |
| `<artifact>` with `--signature` | Makes every check of the form without `--signature`, and also verifies the explicit envelope against the value `podium sign <artifact>` signs: the record's content hash under an Ed25519 key of the set, and its content digest under an ML-DSA-87 key. `--provider` names the provider of the envelope, such as `sigstore-keyless` for a keyless bundle, and the delivery signature is verified under the registry-managed verification key set whatever `--provider` names. The envelope covers the content hash or the content digest alone, so the delivery signature is what authenticates the ID, the version, the layer, and the served documents. When the response carries no delivery signature, the command verifies the envelope, runs neither the request binding nor the author attestation check, prints `request binding: not run: the record is not authenticated; the response carries no delivery signature`, and exits 1. |
| `--content-hash` with `--signature` | Verifies an explicit pair. When an Ed25519 key verifies an envelope over a `sha384:` value, which 0.8.0 signed, the command writes a warning on standard error that the signature cannot be told apart from a delivery signature over the same bytes, and exits 0. |

| Flag | Effect |
|:--|:--|
| `--registry <url>` | Registry URL used to resolve the `<artifact>` form. Defaults to `PODIUM_REGISTRY`. |
| `--content-hash <hash>` | Verify against this content hash directly, instead of resolving an artifact. The default `registry-managed` provider accepts `sha256:` followed by 64 lowercase hexadecimal digits or `sha384:` followed by 96, and refuses any other value before it checks the signature, printing `verify failed: signature_invalid:` followed by the reason, with exit status 1. `--provider noop` refuses every envelope, and `--provider sigstore-keyless` refuses every tag other than `sha256:`, as before. |
| `--signature <envelope>` | Signature envelope to verify. Pairs with `--content-hash`. In the `<artifact>` form, it is verified against the resolved content hash in addition to the served delivery signature. |
| `--provider <name>` | Signature provider: `registry-managed`, `sigstore-keyless`, or `noop`. Defaults to `PODIUM_SIGNATURE_PROVIDER`, then `registry-managed`. |

| Exit code | Meaning |
|:--|:--|
| `0` | The signature is valid, and in the `<artifact>` form the request binding passed and the author attestation check did not refuse the record. |
| `1` | Mismatch or other error, a record that does not reproduce its delivery hash, an ID that breaks the well-formed rule, a failed request binding, or a refusal of the attestation check under `require`. Standard error then carries a `verify failed:` or `error:` line, and `verify ok` appears only on exit status `0`. |
| `2` | Usage error, a consumer trust policy that does not load (`config.attestation_policy_unavailable`), or, under `cnsa2`, a key set, provider, or policy signer the profile refuses (`config.crypto_profile_violation`). |

The `<artifact>` form names delivery record version 4, the highest version this release implements. A version 2 record, which a registry before 0.8.0 serves, prints `request binding: refused:` with `materialize.request_mismatch` and the constraint `delivery_record`, and the command exits 1.

The `<artifact>` argument can name one layer's copy as `<id>@layer:<layer-ref>`, with the layer ID as [layer-qualified includes](#layer-qualified-includes) describe, such as `podium verify finance/close-books@layer:team-finance`. The command then reads that layer's copy and binds the record to that layer: a record of another layer fails the request binding with `materialize.request_mismatch`, and the command exits 1. The argument takes no version: a pin, with or without a layer, fails with `materialize.request_mismatch` and exits 1 before the request, and so does a layer qualifier that breaks the [layer ID rule](../deployment/content/layers#layer-ids), such as `@layer:team%20finance`, whose message states that the qualifier breaks the rule. An ID the named layer does not hold, or a layer the caller cannot see, is answered `404` and the command exits 1.

The `<artifact>` form also reports the request binding and the author attestation check on standard output, under the consumer trust policy that `podium sync` loads. See [`podium verify`](../signing-and-attestation/consumers/podium-sync#check-one-artifact-with-podium-verify).

#### Registry-managed verification

- The provider resolves the verification key set from `PODIUM_SIGNATURE_VERIFY_KEY` when that variable is set, as one base64 key or a comma-separated list. Otherwise it reads the `public:` line and every `verify:` line of the key file at `PODIUM_SIGN_KEY_PATH` (default `~/.podium/standalone/registry-signing.key`).
- A signature that verifies under any key of the set is accepted. The envelope's `key_id` selects the key tried first, without refusing an envelope another key of the set verifies.
- The signed message is the digest the attested value encodes: the 32 bytes of a `sha256:` value or the 48 bytes of a `sha384:` value. A version 3 delivery hash is a `sha384:` value. Any other value is refused with `materialize.signature_invalid`, so a signature over a `sha256:` value never verifies for the same digits under another tag.
- A set variable with an entry that is empty or does not decode is an error naming it.
- `podium verify` reads no private key. An invocation that cannot resolve the key exits non-zero naming `config.signature_provider_unavailable`.
- `--provider noop` refuses every envelope.
- The delivery signature is always a registry-managed envelope. The form without `--signature` therefore verifies with `--provider registry-managed`, and `--provider sigstore-keyless` refuses it. With `--signature`, `--provider` applies to the envelope alone.

#### Sigstore keyless verification

Under `--provider sigstore-keyless`, `podium verify` checks the bundle with `sigstore-go` against `PODIUM_SIGSTORE_TRUSTED_ROOT_FILE`:

- The bundle is a Sigstore bundle of version 0.3 that carries a message signature over the content hash.
- Each timestamp verifies under a timestamp authority in the file and covers the signature, no two timestamps come from one authority, and the bundle carries at least one.
- The certificate chains to a certificate authority in the file through the intermediates the file lists, lists code signing in its extended key usage, and was valid at each timestamp's time. Its key is an ECDSA P-256 key.
- When the file lists a certificate transparency log, the certificate carries a signed certificate timestamp from one of them.
- The bundle carries one log entry of a log in the file, and the entry body is a Rekor v2 `hashedrekord` entry. Its inclusion proof leads to a checkpoint that names the log's host and that the log's key signed, so a Rekor v1 entry is refused. The command computes the entry from the content hash, the signature, and the certificate, so an entry body that records anything else fails the inclusion proof.
- The signature verifies.
- The certificate's subject alternative name holds one email address or URI, and it appears in `PODIUM_SIGSTORE_CERT_IDENTITY`. The issuer in the certificate's Issuer (V2) extension equals `PODIUM_SIGSTORE_CERT_OIDC_ISSUER`.

Notes:

- With either policy variable unset, every bundle is refused.
- Validity is checked at each timestamp's time, so a bundle keeps verifying after its certificate expires.
- The command checks no witness cosignature or consistency proof, and it makes no network call.
- A bundle that carries no log entry or no timestamp is refused. A keyless envelope that `podium sign` printed in 0.7.0 or earlier is refused as well; sign the content hash again. See the [upgrade notes](../deployment/operations/upgrade-notes#sigstore-keyless-signatures-as-sigstore-bundles).
- A certificate with several subject alternative names, or with only the older Issuer extension, is refused.
- A certificate whose identity is compromised after it signed keeps verifying, because Sigstore-keyless certificates carry no revocation.

#### Verification elsewhere

The MCP server verifies the delivery signature on every artifact it loads under the default `PODIUM_VERIFY_SIGNATURES=always`, after it recomputes the delivery hash. A signing registry verifies each stored signature before it serves the row.

---

## Cache and quota

### `podium cache prune`

Cleans up the content-addressed cache.

```
podium cache prune [--dir <path>] [--days <n>] [--dry-run]
```

| Flag | Effect |
|:--|:--|
| `--dir <path>` | Cache directory. Defaults to `PODIUM_CACHE_DIR`, then `~/.podium/cache`. |
| `--days <n>` | Remove buckets last accessed more than `n` days ago. Default: `30`. `0` removes every bucket older than now. |
| `--dry-run` | Report what would be removed; remove nothing. |

The cache lives at `~/.podium/cache/` by default; override it with `PODIUM_CACHE_DIR`. Content cache entries are immutable, so pruning by age is safe.

`podium-mcp` records each resolution, and the copy of an artifact ID it resolved to, under the registry URL, the `PODIUM_TENANT_ID` value, and the identity of the credential that the registry call sent. The identity of a JWT is a digest of all its claims except those that change when the token is refreshed (`exp`, `iat`, `nbf`, `jti`, `auth_time`, `nonce`, `at_hash`, `c_hash`, `uti`, `rh`, and `aio`), so a token with another read scope, email, or group list is another identity, and a refreshed token of the same identity keeps its resolutions. The identity of any other token is its digest. A resolution that another identity or another registry recorded is a cache miss, in every cache mode and when the registry is unreachable. When `podium-mcp` cannot read its credential, as when the keychain refuses the read, every lookup misses.

The resolution entry of a reference also keeps the members of the answer that depend on the identity's view: the entity tag, `overrides`, and the deprecation members `deprecated`, `replaced_by`, and `deprecation_warning`. The content cache, which every identity shares, keeps none of them. A load served from the cache carries the members of the identity's own earlier answer, and a revalidation sends the identity's own entity tag. A load that names a layer carries no `overrides`. The entry also records the delivery hash and the attestation members of the answer. When the cached record of the copy is another record, such as one that a load under another identity wrote for a copy with the same content hash, the lookup is a miss: `podium-mcp` fetches the artifact without a validator, or answers with the cache-miss error in `offline-only`.

`podium-mcp` keeps the attestation bundles it fetches under `attestations/` in the same directory, under the same registry, tenant, and identity, and reads a bundle only for the identity that fetched it.

The scope does not follow a change of access. In `offline-first` and `offline-only`, and when the registry is unreachable, `podium-mcp` keeps serving an identity's own earlier resolutions after the registry stops granting that identity the artifact, until the cache entry is removed. Run `always-revalidate` with the registry reachable where a lost grant must take effect at once.

### `podium cache reset-revisions`

Deletes the revision marks `podium-mcp` keeps for `latest` loads.

```
podium cache reset-revisions [--dir <path>] [<artifact-id>...]
```

| Flag or argument | Effect |
|:--|:--|
| `--dir <path>` | Cache directory. Defaults to `PODIUM_CACHE_DIR`, then `~/.podium/cache`. |
| `<artifact-id>...` | Delete only the marks for these artifact IDs, under every registry and identity. With no IDs, delete every mark. |

| Condition | Output | Exit code |
|:--|:--|:--|
| The cache directory holds no marks. | `cache: no revision marks under <path>` | `0` |
| The command deleted marks. | `cache: reset <n> revision mark(s)`, with `<n>` 0 when no mark matches the given IDs | `0` |
| A running `podium-mcp` holds the cache's index. | An error | `1` |

Notes:

- When the command exits 1, stop every MCP server that uses the cache directory and run it again.
- A `podium-mcp` that could not open the index holds its marks in memory, and they are cleared when that process exits.
- The command deletes the marks of every layer of each matched ID, including the marks an earlier release recorded for version 2 answers, which this release does not read.
- The command also deletes the marks a `podium-mcp` before 0.8.0 stored without an identity or without a layer, which later releases do not read.
- `podium cache prune` does not touch revision marks.

### `podium quota`

Shows current usage and limits per quota type: storage, search QPS, materialization rate, audit volume, and the user-defined-layer cap.

```
podium quota [--registry <url>]
```

`--registry` defaults to `PODIUM_REGISTRY` and is required.

The search QPS, materialization rate, and audit volume limits are the values the registry enforces against the caller's tenant, after the deployment default replaces a zero tenant value.

The storage usage covers the whole tenant only for a tenant admin. For every other caller it covers the artifacts that caller can see, and the output's `usage.scope` reads `visible`. See [Quota](http-api#quota).

---

## JSON output

Most read commands accept `--json` for piping into other tools. The read CLI's envelopes differ from the raw wire responses documented in [HTTP API](http-api):

| Command | Difference from the wire response |
|:--|:--|
| `podium domain search --json` | Keys the ranked domains under `results`. The wire response uses `domains`. |
| `podium search --json` and `podium artifact show --json` | Deliver `frontmatter` as a parsed object. The wire response delivers a raw string. |
| `podium artifact show --json` | Renames the wire's `manifest_body` to `body`. |

In `podium search --json`, each result carries `layer`, the layer whose copy the caller is served, as the wire response does. `podium domain show --json` prints the wire response, whose notable entries carry `layer` the same way. A result or entry for a row that a release before layers were recorded stored carries no `layer`.

The following pipeline searches for skills, keeps the results that score above 0.5, and syncs each one into a Claude Code target:

```bash
podium search "month-end close OR variance" --type skill --top-k 15 --json \
  | jq -r '.results[] | select(.score > 0.5) | .id' \
  | xargs -I{} podium sync --harness claude-code --target ~/.claude/ --include {}
```

---

## Environment variables

The tables below list the variables that client processes read: the CLI, `podium-mcp`, and the language SDKs. They are grouped by concern. [Configuration](configuration) lists the variables and `registry.yaml` keys of the registry process, including the backend selection variables such as `PODIUM_VECTOR_BACKEND` and `PODIUM_EMBEDDING_PROVIDER`, the web UI settings, the audit settings, and the quotas.

### Client

| Variable | Purpose |
|:--|:--|
| `PODIUM_REGISTRY` | Registry source: URL or filesystem path. |
| `PODIUM_HARNESS` | Default harness adapter. |
| `PODIUM_OVERLAY_PATH` | Workspace local-overlay path. |
| `PODIUM_CACHE_DIR` | Content-addressed cache directory. Default `~/.podium/cache/`. `podium-mcp` keeps its resolutions there per registry and credential identity. |
| `PODIUM_CACHE_MODE` | `always-revalidate` (default), `offline-first`, or `offline-only`. |
| `PODIUM_MATERIALIZE_ROOT` | Required by `podium-mcp`. The directory every `load_artifact` call writes into, or `none` for content-only loads that write no file to a destination. A relative path resolves against the working directory at startup. Unset or empty refuses startup with `config.invalid`, and so does a value with leading or trailing whitespace or a miscased `none` such as `NONE`. See [Where `load_artifact` writes](../consuming/configure-your-harness#where-load_artifact-writes). |
| `PODIUM_SYNC_ON_UNPARSEABLE` | `keep` (default) or `remove`: what a filesystem-source `podium sync` does with the previous output of an artifact whose manifest does not parse. `--on-unparseable` overrides it. |

### Lint

`podium lint` reads the `PODIUM_LINT_*` threshold variables that registry ingest reads, so a CI run and the registry apply the same thresholds when both environments set them. The `PODIUM_LINT_SEMANTIC_*` variables are the exception: `podium lint` reads no search index, so only the registry reads them. [Lint](configuration#lint) in the configuration reference lists each variable and its default.

### Signing and verification

| Variable | Purpose |
|:--|:--|
| `PODIUM_VERIFY_SIGNATURES` | `never` or `always`. Read by `podium-mcp`, server-source `podium sync`, and the language SDKs. The default is `always` for `podium-mcp` and server-source `podium sync`. The SDK default is `always` with a verification key configured and `never` otherwise. Set to the empty string, it counts as unset. Under `always`, a load whose artifact carries no signature fails with `materialize.signature_missing`. Under either value above `never`, a signature the response carries is verified. `never` checks nothing. |
| `PODIUM_SIGNATURE_VERIFY_KEY` | The verification key set the `registry-managed` provider verifies with: one base64 Ed25519 or ML-DSA-87 public key or a comma-separated list of them. A delivery record of version 4 verifies only under the ML-DSA-87 keys of the set, and one of version 3 only under its Ed25519 keys. Read by `podium-mcp`, `podium verify`, server-source `podium sync`, and the language SDKs. Set to the empty string, it counts as unset. A non-empty value is authoritative. An entry that is empty or does not decode is an error naming it in `podium verify`, and in `podium-mcp`, server-source `podium sync`, and the SDKs under a policy above `never`. When unset, the set comes from the `public:` line and every `verify:` line of the key file at `PODIUM_SIGN_KEY_PATH`. |
| `PODIUM_SIGN_KEY_PATH` | Registry signing key file, default `~/.podium/standalone/registry-signing.key`. It carries the signing keypair on `private:` and `public:` lines and zero or more verification-only `verify:` lines. Set to the empty string, it counts as unset. See the readers below. |

`PODIUM_SIGN_KEY_PATH` has several readers:

- The registry reads the file when signing is on, and generates it on first run.
- `sign-stored-rows` reads it and never generates it.
- `podium admin signing-key` takes its path from `--key-file` and does not read this variable.
- `podium sign` reads its `private:` line.
- `podium verify`, `podium-mcp`, server-source `podium sync`, and the language SDKs read its `public:` line and every `verify:` line when `PODIUM_SIGNATURE_VERIFY_KEY` is unset.

### Sigstore

| Variable | Purpose |
|:--|:--|
| `PODIUM_SIGSTORE_TRUSTED_ROOT_FILE` | Trust root for the `sigstore-keyless` provider: a Sigstore `trusted_root.json` carrying the certificate authorities, the transparency logs, the timestamp authorities, and the certificate transparency logs. Sigstore publishes the file through its TUF repository. Podium does not fetch the file or verify TUF metadata. Verification uses each authority only within its `validFor` window, and a log only when its key's window covers the timestamp's time. When the file lists a certificate transparency log, a certificate must carry a signed certificate timestamp from one of them. `podium sign` and `podium verify` read it under `--provider sigstore-keyless` whatever the policy. An unset or unreadable value does not refuse the command. `podium verify` then refuses each bundle as `materialize.signature_invalid`. It does the same when `sigstore-go` cannot load the file, such as when it does not parse, lists a log key type the library does not read, or lists a timestamp authority whose chain begins with a CA certificate. |
| `PODIUM_SIGSTORE_CERT_IDENTITY` | The signer identities `podium verify --provider sigstore-keyless` accepts: one or more email addresses or URIs, separated by commas. Each is compared byte for byte with the one email address or URI that the certificate's subject alternative name holds. A certificate whose subject alternative name holds several names, or only an otherName such as a Fulcio username identity, is refused. Unset, every keyless bundle is refused. `podium-mcp` does not read it. |
| `PODIUM_SIGSTORE_CERT_OIDC_ISSUER` | The OIDC issuer URL `podium verify --provider sigstore-keyless` accepts. It is compared byte for byte with the issuer the certificate's Issuer (V2) extension records, after surrounding whitespace is removed from the value. A certificate with only the older Issuer extension is refused. Unset or blank, every keyless bundle is refused. `podium-mcp` does not read it. |
| `PODIUM_SIGSTORE_FULCIO_URL` | Fulcio endpoint `podium sign --provider sigstore-keyless` requests the signing certificate from. Unset or empty, it takes `https://fulcio.sigstore.dev`. |
| `PODIUM_SIGSTORE_REKOR_URL` | Rekor v2 log `podium sign --provider sigstore-keyless` records the entry in. Unset or empty, it takes `https://log2025-1.rekor.sigstore.dev`. A Rekor v1 URL fails the signing. |
| `PODIUM_SIGSTORE_TSA_URL` | RFC 3161 timestamp authority `podium sign --provider sigstore-keyless` requests the timestamp from. Unset or empty, it takes `https://timestamp.sigstore.dev/api/v1/timestamp`. |
| `PODIUM_SIGSTORE_REQUEST_TIMEOUT` | Read by `podium sign --provider sigstore-keyless`; environment only. Deadline on each request it makes to Fulcio, the timestamp authority, and Rekor, as a Go duration with a unit such as `60s`. Each request has its own deadline, which covers sending the request and reading the whole response. Unset or blank, it takes `60s`. A value that does not parse as a positive duration, including a bare number such as `60`, makes `podium sign` exit non-zero with `error: config.invalid` naming the variable, before it contacts any Sigstore endpoint. `podium verify` does not read it. |

### Runtime requirements

These variables control the `podium-mcp` runtime gate, which checks an artifact's runtime requirements against the capabilities the host advertises. All of them are environment only.

| Variable | Purpose |
|:--|:--|
| `PODIUM_HOST_PYTHON`, `PODIUM_HOST_NODE` | The Python and Node versions the host advertises to the runtime gate, as dot-separated digits such as `3.11.4`. A non-empty value activates the gate. Leading and trailing spaces and tabs are ignored when the value is compared, so a value of only spaces activates the gate and fails every requirement for that runtime. A `>=X` requirement compares numeric parts; any other requirement must equal the value. |
| `PODIUM_HOST_PACKAGES` | Comma-separated system packages the host advertises, for example `jq,curl`. Entries are trimmed, and empty entries are dropped. A requirement matches an entry exactly, including case. A non-empty list activates the gate. |
| `PODIUM_ENFORCE_RUNTIME_REQUIREMENTS` | `true` activates the runtime gate without advertising a capability, so a requirement for an unadvertised runtime or package fails with `materialize.runtime_unavailable`. Any other value, including `TRUE` and `1`, leaves enforcement off. |
| `PODIUM_IGNORE_RUNTIME_REQUIREMENTS` | `true` admits an artifact whose runtime requirements are unsatisfied and writes a `WARN:` line to standard error naming the artifact and the advertised capabilities. It applies only while the gate is active and has no effect otherwise. It takes precedence over `PODIUM_ENFORCE_RUNTIME_REQUIREMENTS`. Any value other than `true` leaves the override off. |

### Identity and sign-in

| Variable | Purpose |
|:--|:--|
| `PODIUM_IDENTITY_PROVIDER` | Consumer side (MCP server and SDKs): `oauth-device-code` (default) or `injected-session-token`. The registry process reads the same variable for its own provider, as [Configuration](configuration#identity) lists. |
| `PODIUM_OAUTH_AUDIENCE`, `PODIUM_OAUTH_AUTHORIZATION_ENDPOINT` | OAuth provider configuration. See the notes below the table. |
| `PODIUM_SESSION_TOKEN`, `PODIUM_SESSION_TOKEN_ENV`, `PODIUM_SESSION_TOKEN_FILE` | Injected-token sources. `PODIUM_SESSION_TOKEN` is the default variable the CLI, the MCP server, and the SDKs read. `PODIUM_SESSION_TOKEN_ENV` names a different variable to read it from, and `PODIUM_SESSION_TOKEN_FILE` names a file to read it from. |
| `PODIUM_TOKEN` | Registry credential a `kind: marketplace` sync target renders under. When set, it takes precedence over the session token and the `podium login` keychain token for that render. |

OAuth provider notes:

- `PODIUM_OAUTH_AUDIENCE` carries the audience both acquisition flows send. The device-code flow sends the value the client resolves, and the registry's browser sign-in redirect sends the first value the registry resolved.
- The registry process reads `PODIUM_OAUTH_AUDIENCE` as a comma-separated set of audiences it accepts. A client process sends the value verbatim as the one audience it asks for. A client that shares the registry's environment therefore needs `--audience` or an environment of its own.
- `PODIUM_OAUTH_AUTHORIZATION_ENDPOINT` is the device-authorization endpoint of the device-code flow, and the browser flow does not read it. The browser flow redirects to `PODIUM_WEB_UI_OAUTH_AUTHORIZATION_ENDPOINT` alone, which [Configuration](configuration#web-ui) lists with the other browser-flow settings.

### Local audit stream

`podium-mcp` writes a local audit stream, separate from the registry's stream. [Audit and observability](../deployment/operations/observability#audit-destinations) covers destination setup, and [Audit events](audit-events) is the format reference.

| Variable | Purpose |
|:--|:--|
| `PODIUM_AUDIT_SINK` | Read by `podium-mcp`. The local audit stream's destination list: a comma-separated list of file paths, `http://` and `https://` URLs, `otlp+http://` and `otlp+https://` URLs, and the token `default`, which names the file `~/.podium/audit.log`. Set without a value, it names that file. Unset, it disables the local stream. The `--audit-sink` flag and the `audit-sink` config-file key take the same list. See the list below the table for the values that refuse startup. |

When `PODIUM_AUDIT_SINK` is set, `podium-mcp` also reads the audit transport and queue variables that [Configuration](configuration#audit) lists: `PODIUM_AUDIT_HEADERS_FILE`, `PODIUM_AUDIT_TLS_CA_FILE`, `PODIUM_AUDIT_TLS_CERT_FILE`, `PODIUM_AUDIT_TLS_KEY_FILE`, and `PODIUM_AUDIT_QUEUE_MAX_BYTES`.

When `PODIUM_AUDIT_SINK` is set, `podium-mcp` also reads `PODIUM_AUDIT_SCHEMA`. The local stream writes version 1 audit records unless `PODIUM_AUDIT_SCHEMA=2` or the `cnsa2` profile is set or its first record chains from a version 2 record in its file destination, as [Schema versions](audit-events#schema-versions) describes. Any value other than `2` or no value refuses startup with `config.invalid` naming the variable. `podium-mcp` set to version 2 on a file that a registry also writes, such as `~/.podium/audit.log`, moves that registry to version 2 at its next start.

`podium-mcp` reads `PODIUM_CRYPTO_PROFILE` and `PODIUM_CRYPTO_EXCEPTIONS` at start and logs a posture table on standard error under both profiles, as [Cryptography profile](configuration#cryptography-profile) describes. The table warns while the verification key set holds an Ed25519 key beside an ML-DSA-87 key. Under `cnsa2`, a policy above `never` with an Ed25519 key in the set refuses the start with `config.crypto_profile_violation` unless `PODIUM_CRYPTO_EXCEPTIONS` names `signing`, and so does a signer of the attestation policy files that the profile refuses, unless the entries admit it. When the policy files name signers, the table carries an `attestation` row that warns about each ECDSA P-256 key-based signer. Under `cnsa2`, `podium-mcp` also refuses a version 3 delivery record, a `sha256:` content pin, and an attestation bundle that the profile keeps from meeting a requirement, as [Refusals at use](configuration#refusals-at-use) describes.

`PODIUM_AUDIT_SINK` refuses `podium-mcp` startup with `config.audit_sink_unavailable` in these cases:

- The list contains `stdout`, because standard output carries the MCP protocol.
- The list is one that [Audit events](audit-events#destinations) does not admit.
- A transport or queue setting is one that the rows in [Configuration](configuration#audit) refuse.
- A file destination cannot be opened, or cannot be opened for appending.
