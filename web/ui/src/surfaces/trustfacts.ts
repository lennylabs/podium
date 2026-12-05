// What a layer record states about its trust policy and its attestation
// record, derived once for the layer panel's Trust column, its trust detail,
// and its reingest result. `podium layer show` states the same record beside
// the layer object, so the next step a failed check carries is the text that
// command prints, and the two never give a reader different advice.

import type { IngestRejection, LayerRecord, TrustRequirement } from '../api';
import { isAttestationCode } from '../attestation';

/** nextSteps is the next step `podium layer show` prints under a failed
 * check, keyed by the status and the constraint of the details the way that
 * command keys it, with a status that has no constraint of its own keyed
 * with the empty constraint. A fetch deadline is keyed with its operation
 * appended (failureKey), as the command keys it. The text is the command's
 * own, character for character: trustfacts.test.ts reads
 * cmd/podium/layer_attestation.go and fails when the two differ.
 *
 * Spec: §4.7.11 (Attestation record), §7.3.1 */
export const nextSteps: Record<string, string> = {
  'ingest.attestation_missing|no_bundle':
    'Check that the tracked ref is the signed ref and that the last run of the signing workflow succeeded.',
  'ingest.attestation_missing|no_accepted_bundle':
    "The listed bundles were refused. Compare each certificate's identity, source repository, and source ref with the layer's signers.",
  'ingest.attestation_missing|incomplete':
    'The attestation directory on the tracked ref lacks a statement of the covering signer, and the listed artifacts have no subject from that signer. Compare the tip of the tracked ref with the signed ref of the repository, and run the signing workflow again. A recipe written by hand signs every file that `podium attest` writes.',
  'ingest.attestation_missing|no_layer_subject':
    "The accepted bundles carry no layer subject for this layer's root. Check the --root the workflow passes to `podium attest`. For a local layer, check the layer's trust_layer_root.",
  'ingest.attestation_mismatch|layer_digest':
    "The tracked ref holds content that no bundle covers. Check the last run of the signing workflow, and compare the listed subjects when the podium version in CI differs from the registry's. When no subject is listed, a DOMAIN.md or the .layer-config file differs from the signed state. For a layer that --layer-path loads, a changed .layer-config that admits fewer callers has taken effect, and one that admits more waits for a cycle that passes the layer step; visibility_pending shows it. When a listed subject carries fields, compare them with the output of `podium attest check` run with the registry's release of podium.",
  'ingest.attestation_stale|mark':
    "The newest bundle on the tracked ref is older than the last accepted one. Run the signing workflow on the current tip of the main branch. After a change of the layer's source, reset the mark with `podium layer reingest <id> --reset-attestation-mark`.",
  'ingest.attestation_stale|not_descendant':
    "The signed commit does not descend from the last accepted one. After a re-run of an old workflow run, run the workflow on the current tip of the main branch. After a rewrite of the main branch, or a change of the layer's source, reset the mark with `podium layer reingest <id> --reset-attestation-mark --to-commit <sha>`, naming the new tip.",
  'ingest.attestation_stale|signed_time_ahead':
    "The signed time of the key-signed layer subject is later than the registry's clock plus PODIUM_ATTESTATION_SIGNED_TIME_ALLOWANCE. Check the clock of the machine that ran `podium attest --signed-time` and the clock of the registry, and sign again.",
  'ingest.attestation_stale|not_in_history':
    'The signed commit is not in the history of the tracked ref. A recipe that publishes to a separate ref gives each published commit the source commit as a parent.',
  'ingest.source_unreachable|fetch_deadline:snapshot':
    'The Git snapshot of this layer did not finish within PODIUM_GIT_FETCH_TIMEOUT. Raise PODIUM_GIT_FETCH_TIMEOUT, or check the size of the repository and the network between the registry and the remote.',
  'ingest.source_unreachable|fetch_deadline:lineage_query':
    'The Git fetch for this layer reached PODIUM_GIT_FETCH_TIMEOUT at the reported depth before the history decided an answer. A cycle needs that much history after a rewritten history, after a recreated signed ref, and for a signed commit that does not descend from the last accepted one. Raise PODIUM_GIT_FETCH_TIMEOUT until a cycle reports the underlying result, or reset the mark when the cause is known.',
  'ingest.attestation_invalid|subject_name':
    'A package directory on the tracked ref has a name with a control character, a white space character, or a backslash, and no statement can name it. Rename the listed directories.',
  'ingest.attestation_invalid|unreadable':
    'The attestation directory on the tracked ref, or the bundle entry the details name, cannot be read as a directory of regular files. Replace a directory, a dangling symbolic link, or a link to a directory with the bundle file, and run the signing workflow again.',
  'ingest.attestation_invalid|limits':
    "The attestation directory on the tracked ref exceeds the limits. Run the signing workflow with recover, which rebuilds the directory from that run's bundles.",
  'ingest.attestation_policy_invalid|below_floor':
    "The layer's trust mode is below the mode of the tenant trust floor. Raise it with `podium layer update --id <id> --trust <mode>`. A tenant admin lists every reason the floor makes the policy invalid with `GET /v1/layers/trust_floor`. A layer declared in registry.yaml takes its policy from the declaration: change the declaration and restart the registry.",
  'ingest.attestation_policy_invalid|missing_required_type':
    "The layer's trust_require_types omits a type that the tenant trust floor requires. Pass every type the layer requires, the floor's types included, with `podium layer update --id <id> --trust-require-type <type>`, because the values replace the stored list. A tenant admin lists every reason the floor makes the policy invalid with `GET /v1/layers/trust_floor`. A layer declared in registry.yaml takes its policy from the declaration: change the declaration and restart the registry.",
  'ingest.attestation_policy_invalid|signer_outside_floor':
    "A signer of the layer's trust policy matches no signer entry of the tenant trust floor, and a key-based signer matches none. Replace it with a signer the floor admits through `podium layer update`. A tenant admin lists every reason the floor makes the policy invalid with `GET /v1/layers/trust_floor`. A layer declared in registry.yaml takes its policy from the declaration: change the declaration and restart the registry.",
  'ingest.attestation_policy_invalid|':
    "The layer's trust policy does not meet the registry default, or names an instance the registry no longer configures. Update the policy with `podium layer update`.",
  'ingest.attestation_root_stale|':
    "The registry's trusted root for the public-good instance is past its maximum age. Check the registry's access to the Sigstore TUF repository, or set PODIUM_ATTESTATION_TRUSTED_ROOT_FILE.",
};

/** nextStep returns the next step for a status and a constraint, falling back
 * to the status keyed alone the way `podium layer show` does, and the empty
 * string where the command prints none. */
export function nextStep(status: string, constraint: string): string {
  return nextSteps[`${status}|${constraint}`] ?? nextSteps[`${status}|`] ?? '';
}

/** failedCheck reports whether the layer's last check failed: a status is
 * recorded and it is not `ok`. A layer no cycle has checked carries no
 * status, which is not a failure. */
export function failedCheck(layer: LayerRecord): boolean {
  const status = layer.attestation_status ?? '';
  return status !== '' && status !== 'ok';
}

/** RequirementRole is how a requirement takes part in the policy. */
export type RequirementRole = 'covering' | 'additional' | 'optional';

/** requirementRole names a requirement's role. The only requirement of a
 * policy is its covering requirement, and in a policy with several the one
 * that sets covers_layer is. Any other is additional, and optional where it
 * says so (§4.7.11). */
export function requirementRole(requirements: TrustRequirement[], index: number): RequirementRole {
  const requirement = requirements[index];
  if (requirements.length === 1 || requirement.covers_layer === true) {
    return 'covering';
  }
  return requirement.optional === true ? 'optional' : 'additional';
}

/** roleText is the role as the detail states it. */
export const roleText: Record<RequirementRole, string> = {
  covering: 'Covers the layer',
  additional: 'Required',
  optional: 'Optional',
};

/** commitHosts maps a git host the UI can link a commit on to the path that
 * names a commit there. A self-hosted forge answers on a host the record does
 * not identify, so its commit is stated as plain text. */
const commitHosts: Record<string, string> = {
  'github.com': 'commit',
  'gitlab.com': '-/commit',
  'bitbucket.org': 'commits',
};

/** repoSegment is one plain owner or repository segment. A segment that
 * holds a `%`, a `?`, a `#`, or a `\` could steer the path of the link, so
 * the character class admits none of them, and a `.` or `..` segment is
 * refused separately. */
const repoSegment = /^[A-Za-z0-9_.-]+$/;

/** plainSegment reports whether a segment is a plain owner or repository
 * name rather than one that names another path. */
function plainSegment(part: string): boolean {
  return repoSegment.test(part) && part !== '.' && part !== '..';
}

/** commitHref links a commit to its page on the layer's git host, or returns
 * the empty string where the source is not a git repository on a host the UI
 * can link to, the repository is not a plain `owner/repo`, or the value is
 * not a full lowercase commit name of 40 or 64 digits. The repository is read
 * in its https form and its `git@host:owner/repo` form, with no userinfo and
 * no port. */
export function commitHref(layer: LayerRecord, commit: string): string {
  if (layer.source_type !== 'git' || !fullCommitName(commit)) {
    return '';
  }
  const repo = layer.repo ?? '';
  const match =
    /^https:\/\/([a-z0-9.-]+)\/([^/]+)\/([^/]+?)(?:\.git)?\/?$/.exec(repo) ??
    /^git@([a-z0-9.-]+):([^/]+)\/([^/]+?)(?:\.git)?$/.exec(repo);
  if (match === null) {
    return '';
  }
  const [, host, owner, name] = match;
  const path = commitHosts[host];
  if (path === undefined || !plainSegment(owner) || !plainSegment(name)) {
    return '';
  }
  return `https://${host}/${owner}/${name}/${path}/${commit}`;
}

/** attestationDrops are the rejections of a completed cycle that the
 * §4.7.11 artifact step made: the artifacts dropped for an attestation code
 * rather than for lint or another rule. */
export function attestationDrops(rejected: IngestRejection[]): IngestRejection[] {
  return rejected.filter((rejection) => isAttestationCode(rejection.code));
}

/** fullCommit is a full lowercase hexadecimal Git object name: 40 digits
 * under SHA-1 and 64 under SHA-256. */
const fullCommit = /^([0-9a-f]{40}|[0-9a-f]{64})$/;

/** fullCommitName reports whether a value is a full lowercase commit name.
 * The registry also reads uppercase digits and stores the name in lowercase.
 * The panel asks for the form the registry stores, so the value the reader
 * typed is the value the record holds. */
export function fullCommitName(value: string): boolean {
  return fullCommit.test(value);
}

/** holdsAttestationRecord reports whether the layer object carries the
 * §4.7.11 attestation record, which is what a mark reset clears. A layer no
 * cycle has checked carries none, and the panel offers no reset there.
 *
 * Spec: §13.10 */
export function holdsAttestationRecord(layer: LayerRecord): boolean {
  return (
    (layer.attestation_mark ?? '') !== '' ||
    (layer.attested_commit ?? '') !== '' ||
    (layer.attestation_status ?? '') !== ''
  );
}

/** answersLineage reports whether the layer's source answers a lineage
 * query, which is what lets a mark reset name a commit. The built-in `git`
 * provider answers one, the built-in `local` provider does not, and the
 * registry refuses `to_commit` for every source type other than `git`.
 *
 * Spec: §4.7.11 (Mark reset), §9.1 (Lineage query) */
export function answersLineage(layer: Pick<LayerRecord, 'source_type'>): boolean {
  return layer.source_type === 'git';
}

/** ResetVerdict is what the layer record read after a refused reset says
 * about the reset: the record holds the values a reset writes and did not
 * before (`applied`), the record reads as it did before the request
 * (`unchanged`), or the record cannot tell the two apart (`unknown`). */
export type ResetVerdict = 'applied' | 'unchanged' | 'unknown';

/** AttestationMarkState is the part of the attestation record a reset
 * writes: the mark, which it clears, and the attested commit, which it sets
 * to the reset's commit or clears. */
export type AttestationMarkState = Pick<LayerRecord, 'attestation_mark' | 'attested_commit'>;

/** resetVerdict decides whether a refused reset took effect by comparing the
 * layer record read before the request with the one read after the refusal.
 * The registry applies the reset in the write that claims the layer, and
 * some refusals, such as `ingest.source_unreachable` and an attestation
 * refusal of the cycle, come after that write. The refusal code therefore
 * does not settle it, and the record does. A record that already held the
 * values a reset writes, a record that changed to other values, and a read
 * that failed cannot tell an applied reset from one that was not, so they
 * are `unknown`.
 *
 * Spec: §4.7.11 (Mark reset) */
export function resetVerdict(
  before: AttestationMarkState | undefined,
  after: AttestationMarkState | undefined,
  toCommit: string,
): ResetVerdict {
  if (before === undefined || after === undefined) {
    return 'unknown';
  }
  const was = { mark: before.attestation_mark ?? '', commit: before.attested_commit ?? '' };
  const now = { mark: after.attestation_mark ?? '', commit: after.attested_commit ?? '' };
  if (was.mark === '' && was.commit === toCommit) {
    return 'unknown';
  }
  if (now.mark === was.mark && now.commit === was.commit) {
    return 'unchanged';
  }
  if (now.mark === '' && now.commit === toCommit) {
    return 'applied';
  }
  return 'unknown';
}

/** stepNamesReset reports whether a next step names the mark reset, which is
 * where the trust detail offers the reset control beside the command. */
export function stepNamesReset(step: string): boolean {
  return step.includes('reset the mark');
}
