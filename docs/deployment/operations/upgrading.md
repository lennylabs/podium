---
title: Upgrading
nav_order: 4
description: "Upgrade a registry: how migrations run, key migrations, the procedure for a single node and for a rolling clustered upgrade, mixed-version replicas, releases that migrate stored values, and rollback."
---

# Upgrading

This page gives the general upgrade procedure for each deployment mode. A release that needs steps of its own lists them in [Upgrade notes](upgrade-notes), and its `CHANGELOG.md` entry names them. Read both for the target version before an upgrade.

## How migrations run

The registry binary carries its schema migrations and applies them additively at startup. A new version creates tables and columns when they are absent, so an upgrade migrates the database forward in place with no separate migration step.

A release whose changelog names a key migration is the exception: it changes the primary keys of stored tables and rebuilds them before it serves. The default single-node layout, the SQLite store in the directory of the signing key file, runs the migration at the first start of the new version. Every other store runs it with `podium-server layer-keys migrate` before that start, and a start over a store that still needs it exits with `config.layer_keys_migration_required`. 0.8.0 is such a release, and [Rollback floor for per-layer keys](upgrade-notes#rollback-floor-for-per-layer-keys) gives its procedure.

The additive guarantee covers the database schema and does not cover the values stored under it. A release whose changelog names a migration of stored values computes those values differently from the previous release and rewrites the stored rows once. Such a release follows [Releases that migrate stored values](#releases-that-migrate-stored-values) in place of the procedure below.

## Upgrade procedure

### Single node

Take the backup that [Backup and restore](backup-restore#single-node) describes, replace the binary, and restart the registry. The schema migrations run on the first start of the new version.

### Clustered rolling upgrade

1. **Prepare.** Read the changelog and the [upgrade notes](upgrade-notes) for the target version. Schedule a maintenance window for a non-trivial migration, such as reshuffling embeddings or changing the audit schema.
2. **Canary.** Roll one registry replica to the new version. Watch metrics for 30 minutes and confirm that latency, error rate, and cache hit rate are unchanged.
3. **Roll.** Roll the rest of the replicas one at a time, and wait for each new replica's `/readyz` to report `ready` before stopping the next. Because migrations are additive, an older replica ignores the new tables and columns, so old and new replicas coexist during the roll. Each stopping replica leaves the load balancer's rotation during its drain delay before it stops accepting connections, so a load balancer that checks `/readyz` as [Stopping a replica behind a load balancer](../modes/clustered#stopping-a-replica-behind-a-load-balancer) describes routes no request to a closed listener. A request still running at the shutdown deadline ends with the replica, an open event stream ends when the replica's drain delay begins and its subscriber resumes on another replica, and the roll ends each session's `latest` snapshot on the replaced replicas.
4. **Verify.** After the roll completes, confirm that `/readyz` reports `ready` on every replica. When `PODIUM_AUDIT_LOG_PATH` lists a file destination, confirm that the audit-integrity pass logs no gap on its next run. When it lists none, as with the chart's `stdout` default, confirm that the receiving system's `prev_hash` check reports no gap.

On a Helm chart deployment, `helm upgrade` with the new image tag runs this roll through the Deployment's default rolling update, as [Later upgrades](upgrade-notes#later-upgrades) states. The rolling update starts each new pod and waits for its readiness probe before it stops an old one, and the chart's disruption budget and grace period cover node drains and the registry's stop, as [Stopping and rolling out](../modes/helm-chart#stopping-and-rolling-out) describes.

## Mixed-version replicas

Replicas on the previous and the new version run together during a rolling upgrade, with these exceptions:

- A release whose changelog names a migration of stored values does not permit mixed-version replicas.
- A release whose changelog names a rollback floor permits mixed-version replicas only at or above that floor. [Rollback floor for the layer credential columns](upgrade-notes#rollback-floor-for-the-layer-credential-columns) describes such a release.
- A release whose changelog names a key migration permits no mixed-version replicas: every process of the previous release stops before the first process of the new release starts. 0.8.0 is such a release.

From 0.8.0, a replica records its release's rollback floor in the store before it serves, and a replica of a release whose floor level is below a recorded floor exits at start with `config.store_from_newer_release`. [Rollback floor recorded in the store](upgrade-notes#rollback-floor-recorded-in-the-store) describes the record and the refusal.

## Retiring an old client version

A registry can refuse requests from releases of the `podium` CLI, the MCP server, and the SDKs that are older than a minimum version, so the users of an old client read an upgrade notice instead of failures they cannot explain. Each registry release carries a built-in minimum for each client, stated in its [upgrade notes](upgrade-notes), and an operator can raise it. The built-in minimum of the `podium` CLI, the MCP server, and the SDKs is 0.8.0, so a registry refuses their releases before 0.8.0 with no setting. [Client versions](../../reference/configuration#client-versions) lists the settings.

To retire a client version:

1. Find which client versions still reach the registry. The [usage report](../../managing/usage#built-in-usage-report) counts calls per client name, and the `caller.client` member of each audit record carries the reported `version` ([Client software](../../reference/audit-events#client-software)).
2. Announce the minimum, the date, and the upgrade instructions to the users of each client.
3. Write the upgrade message. It names the remedy and, when it helps, a page with the instructions, and it can carry `{version}` and `{minimum}`:

   ```bash
   export PODIUM_CLIENT_UPGRADE_MESSAGE='Your current version ({version}) is no longer supported. Please update podium to {minimum} or later. More info: https://wiki.acme.com/podium'
   ```

4. Set the minimum of each client name to retire, and restart every replica with the same values:

   ```bash
   export PODIUM_CLIENT_MIN_VERSIONS='cli=0.9.0,mcp=0.9.0'
   ```

   A minimum below the built-in minimum of the release refuses the start with `config.invalid`, which names both versions. Raise the value, or leave that client name out to keep the built-in minimum.

5. Confirm the refusal with a request that reports an old version:

   ```bash
   curl -s -H 'X-Podium-Client: name=cli&version=0.8.0' "https://podium.acme.com/v1/search_artifacts?query=x"
   ```

   The response is `400` with the code `registry.client_version_unsupported` and the message. The registry writes a log line that starts with `client floor: refused` for each refusal, which shows the clients that still need an update.

The check reads the version that the client reports about itself. It is an upgrade notice and does not keep a caller out: a caller that reports a newer version, or another client name, is served, and so is a client that reports a version whose major, minor, and patch numbers are all zero, such as the `0.0.0-dev` of a TypeScript SDK run from a source checkout. Health and readiness checks, `/metrics`, and the web UI are never refused.

A client released before 0.8.0 does not recognize the refusal and reports it as it reports any other error. The 0.7.0 `podium` CLI prints the HTTP status and the response body, which carries the message. The 0.7.0 MCP server and SDKs report the code and the message.

To lift a minimum, remove the client name from `PODIUM_CLIENT_MIN_VERSIONS` and restart. A built-in minimum cannot be lowered without a registry release that lowers it.

## Releases that migrate stored values

A release that migrates stored values has no canary phase. The new version computes different values over the stored bytes than a process on the previous version, which still reads and writes them, so every process on the previous version stops before the first process on the new version starts.

The registry rewrites the stored values at the first start of the new version only for the SQLite store in the directory of the signing key file, which is the default single-node layout, and for a store that holds no manifest row. Every other store needs `sign-stored-rows` before that start, in either signing mode, and the registry refuses to start over it until the command has recorded the rewrite. [Stores that need `sign-stored-rows` before a start](../../signing-and-attestation/registry/delivery-keys#content-hash-rewrite) states the rule and what a refused start leaves behind. A multi-replica deployment always falls in this group, and so does a single node whose store sits at a custom `PODIUM_SQLITE_PATH` outside the key file's directory, with signing on or off.

Follow the procedure the release's changelog entry gives, in a maintenance window:

1. Stop every registry process.
2. Back up the store.
3. With signing on, when no file exists yet at `PODIUM_SIGN_KEY_PATH`, create it with `podium admin signing-key generate --key-file <path>`. `sign-stored-rows` never generates a key.
4. Unless the registry rewrites the store at its first start, run `sign-stored-rows --dry-run` and review its report. Then run `sign-stored-rows --plan-digest=<digest>` with the `sha256:` value from the report's last line. With signing on, the run repeats the dry run's `--include-unsigned` setting. With signing off, both commands run with `PODIUM_SIGN=none` in their environment, because `podium serve --sign none` sets the mode only for its own process.
5. Start the registry, with every replica on the new version together.

`sign-stored-rows` runs as `podium admin sign-stored-rows` or, where only the server binary is installed, as `podium-server sign-stored-rows`. [The `sign-stored-rows` command](../../signing-and-attestation/registry/delivery-keys#the-sign-stored-rows-command) describes the command.

A Helm chart deployment runs this procedure through the chart's migrate Job, in either signing mode. The Job holds the Deployment at zero replicas while `sign-stored-rows` rewrites the store. [Upgrading the chart from v0.4.0](upgrade-notes#upgrading-the-chart-from-v040) gives the chart procedure.

- A registry pod over a store that needs the command exits at start, in either signing mode.
- A GitOps controller such as Argo CD runs the same procedure as the value commits that [GitOps controllers](upgrade-notes#gitops-controllers) lists, in that order.
- Pass neither `--rollback-on-failure` (Helm v4) nor `--atomic` (Helm v3) to those upgrades, because an automatic rollback reinstalls the previous binary over rows it cannot read.

## Rolling back

Roll back by reverting the binary. The additive schema stays forward-compatible with the previous version's binary, so an older binary continues to run against a schema-migrated database. A release whose rollback restores the backup taken before its upgrade is the exception, and 0.8.0 is such a release: no 0.7.0 process runs on a store that 0.8.0 has written, and [Rollback to 0.7.0](upgrade-notes#rollback-to-070) restores the backup.

A release that migrates stored values is reverted differently. Restore the store from the backup that the release's upgrade procedure takes, revert the registry and its consumers together, and clear each reverted consumer's cache as the changelog entry states.

Where a changelog entry names a rollback floor, revert to a version at or above that floor, including when the upgrade started from a version below it. A process of 0.8.0 or a later release below the floor that the store records exits at start with `config.store_from_newer_release`, writes nothing, and names the floor and the restore; on Helm, its pods restart until the backup is restored or a release at or above the floor is deployed again. [Rollback floor recorded in the store](upgrade-notes#rollback-floor-recorded-in-the-store) describes the refusal.
