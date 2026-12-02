// What the registry reports about author attestation, put into the words a
// surface states it in. The layer panel's trust detail and its reingest result
// state an attestation failure and name a signer, and the artifact viewer
// states the same facts about a served version, so both derive them here and
// one failure or one signer reads the same way wherever it is reported. The
// browser verifies nothing: every value is what a registry response carried.

import { docsHref } from './route';

/** troubleshootingHref is the documentation page that gives the cause and the
 * fix for each attestation code, indexed by where the code appears. A failure
 * links its code here, because the code alone names the check and not the
 * remedy. */
export const troubleshootingHref = `${docsHref}/signing-and-attestation/troubleshooting`;

/** isAttestationCode reports whether a §6.10 code is one of the §4.7.11
 * attestation codes, which a layer step or an artifact step answers with. A
 * Git fetch that reached its deadline during the lineage check answers with
 * ingest.source_unreachable instead, and a caller that reads an attestation
 * record treats that status as a failed check as well. */
export function isAttestationCode(code: string): boolean {
  return code.startsWith('ingest.attestation_');
}

/** constraintOf reads `details.constraint`, which keys the cause and the next
 * step of a code. A details object that carries none, or carries a value of
 * another kind, keys the code alone. */
export function constraintOf(details: Record<string, unknown> | null | undefined): string {
  const constraint = details?.constraint;
  return typeof constraint === 'string' ? constraint : '';
}

/** failureSentences states each failure as the cause it reports, keyed by the
 * code and the constraint the way the troubleshooting page indexes them. A
 * constraint with no sentence of its own takes the code's sentence, keyed with
 * the empty constraint.
 *
 * Spec: §4.7.11 (Ingest verification), §6.10 */
const failureSentences: Record<string, string> = {
  'ingest.attestation_missing|no_bundle': 'The attestation directory on the tracked ref holds no bundle.',
  'ingest.attestation_missing|no_accepted_bundle': 'No signer of the covering requirement accepts a bundle.',
  'ingest.attestation_missing|no_layer_subject': "The accepted bundles carry no layer subject for this layer's root.",
  'ingest.attestation_missing|incomplete': 'Some artifacts have no subject from the covering signer.',
  'ingest.attestation_missing|': 'No accepted bundle lists the content.',
  'ingest.attestation_mismatch|layer_digest': 'The tracked ref holds content that no bundle covers.',
  'ingest.attestation_mismatch|': 'The content differs from what the accepted bundles list.',
  'ingest.attestation_stale|mark': 'The newest signed state is older than the one already accepted.',
  'ingest.attestation_stale|not_descendant': 'The signed commit does not descend from the commit already accepted.',
  'ingest.attestation_stale|not_in_history': 'The signed commit is not in the history of the tracked ref.',
  'ingest.attestation_stale|signed_time_ahead': "The signed time is later than the registry's clock allows.",
  'ingest.attestation_stale|': "The signed state is older than the one already accepted, or outside the layer's history.",
  'ingest.attestation_invalid|limits': "The attestation directory exceeds the registry's limits.",
  'ingest.attestation_invalid|subject_name': 'A package directory has a name that no subject can carry.',
  'ingest.attestation_invalid|unreadable': 'The attestation directory, or a bundle in it, cannot be read.',
  'ingest.attestation_invalid|': 'The attestation directory cannot be read as a set of bundles.',
  'ingest.attestation_policy_invalid|below_floor': "The layer's trust policy does not meet the tenant trust floor.",
  'ingest.attestation_policy_invalid|missing_required_type': "The layer's trust policy does not meet the tenant trust floor.",
  'ingest.attestation_policy_invalid|signer_outside_floor': "The layer's trust policy does not meet the tenant trust floor.",
  'ingest.attestation_policy_invalid|': "The layer's trust policy cannot be applied.",
  'ingest.attestation_root_stale|': "The registry's trusted root for the public-good instance is past its maximum age.",
  'ingest.source_unreachable|fetch_deadline': 'The Git fetch reached its deadline before the history answered the lineage check.',
};

/** failureSentence states a failure as the cause it reports. A code this
 * table does not know is still a failure the registry reported, so it is
 * stated as one rather than dropped. */
export function failureSentence(code: string, constraint: string): string {
  return (
    failureSentences[`${code}|${constraint}`] ??
    failureSentences[`${code}|`] ??
    'The attestation check failed.'
  );
}

/** escapeControls writes each character of the categories Cc, Cf, Zl, and Zp
 * as a \u escape, the way `podium layer show` prints a layer object. A
 * bidirectional control in a signer identity would otherwise reorder what the
 * page shows, so a spoofed identity could read as a trusted one.
 *
 * Spec: §4.7.11 (Reported strings) */
export function escapeControls(value: string): string {
  return value.replace(/[\p{Cc}\p{Cf}\p{Zl}\p{Zp}]/gu, (ch) => {
    const code = ch.codePointAt(0) ?? 0;
    if (code > 0xffff) {
      const hi = Math.floor((code - 0x10000) / 0x400) + 0xd800;
      const lo = ((code - 0x10000) % 0x400) + 0xdc00;
      return `\\u${hi.toString(16)}\\u${lo.toString(16)}`;
    }
    return `\\u${code.toString(16).padStart(4, '0')}`;
  });
}


/** displayLimit is how many characters of an identity, a label, or a
 * predicate type a surface draws in a line. An identity is set by whoever
 * writes the policy and has no length bound, and an unbounded one pushes the
 * detail past the table. The whole value stays on the line's title and in the
 * signer's expanded detail. */
export const displayLimit = 96;

/** bounded cuts a value to displayLimit characters and marks the cut with an
 * ellipsis, so a reader can tell a drawn value from a whole one. */
export function bounded(value: string): string {
  const chars = Array.from(value);
  return chars.length <= displayLimit ? value : `${chars.slice(0, displayLimit - 1).join('')}…`;
}

/** githubIssuer and gitlabIssuer are the OIDC issuers of GitHub Actions and
 * of GitLab CI on gitlab.com. A workflow identity is shortened only when its
 * certificate came from the issuer that runs that host's workflows. */
export const githubIssuer = 'https://token.actions.githubusercontent.com';
export const gitlabIssuer = 'https://gitlab.com';

/** WorkflowIdentity is a CI workflow identity in parts: the host, the
 * repository, the workflow file, and the ref the run was on. */
export interface WorkflowIdentity {
  platform: 'github' | 'gitlab';
  host: string;
  repository: string;
  workflow: string;
  ref: string;
}

/** segment is one path segment of a repository or a workflow path: the
 * characters a forge allows in an owner, a project, or a file name. A segment
 * of `.` or `..` is refused separately, because it names another path. */
const segment = '[A-Za-z0-9_.-]+';
const host = '[a-z0-9](?:[a-z0-9-]*[a-z0-9])?(?:\\.[a-z0-9](?:[a-z0-9-]*[a-z0-9])?)+';
const ref = 'refs/[A-Za-z0-9_./-]+';

/** githubLayout is `https://<host>/<owner>/<repo>/.github/workflows/<file>@<ref>`,
 * and gitlabLayout is `https://<host>/<group>/<project>//<ci-config-path>@<ref>`,
 * where the group may nest. The host holds no userinfo, no port, and no
 * upper case, so `https://github.com@evil.example/…` and
 * `https://user@github.com/…` parse as neither. */
const githubLayout = new RegExp(
  `^https://(${host})/(${segment}/${segment})/\\.github/workflows/(${segment}\\.ya?ml)@(${ref})$`,
);
const gitlabLayout = new RegExp(`^https://(${host})/(${segment}(?:/${segment})+)//(${segment}(?:/${segment})*)@(${ref})$`);

/** dotSegment reports whether a path holds a `.` or `..` segment. */
function dotSegment(path: string): boolean {
  return path.split('/').some((part) => part === '.' || part === '..');
}

/** workflowIdentity parses a GitHub Actions or a GitLab CI workflow identity
 * whose every part meets the strict layout above, and returns null for any
 * other identity, which the caller states whole. The ref drops its
 * `refs/heads/` or `refs/tags/` prefix; any other ref is kept whole. */
export function workflowIdentity(identity: string): WorkflowIdentity | null {
  const github = githubLayout.exec(identity);
  const gitlab = github === null ? gitlabLayout.exec(identity) : null;
  const match = github ?? gitlab;
  if (match === null) {
    return null;
  }
  const [, matchedHost, repository, path, matchedRef] = match;
  if (dotSegment(repository) || dotSegment(path) || dotSegment(matchedRef)) {
    return null;
  }
  return {
    platform: github !== null ? 'github' : 'gitlab',
    host: matchedHost,
    repository,
    workflow: path.split('/').at(-1) ?? path,
    ref: matchedRef.replace(/^refs\/(heads|tags)\//, ''),
  };
}

/** SignerLine is what a surface states for one signer: the label it draws,
 * bounded to displayLimit, and the full issuer and identity it carries on
 * the line's title and in the signer's expanded detail. */
export interface SignerLine {
  label: string;
  full: string;
}

/** shortForm reports whether a parsed identity may drop its host from the
 * label: a GitHub layout on github.com under the GitHub Actions issuer, or a
 * GitLab layout on gitlab.com under GitLab's issuer. Any other pairing, a
 * GitHub Enterprise host included, keeps the host in the label, so an
 * identity on another host never reads as the github.com one. */
function shortForm(parsed: WorkflowIdentity, issuer: string): boolean {
  if (parsed.platform === 'github') {
    return parsed.host === 'github.com' && issuer === githubIssuer;
  }
  return parsed.host === 'gitlab.com' && issuer === gitlabIssuer;
}

/** signerLine states a signer as `owner/repo · workflow-file @ ref` where the
 * identity is a workflow identity under the short-form rule above, as
 * `host/owner/repo · workflow-file @ ref` where it is one on another host or
 * under another issuer, and whole where it is not one. A key-based signer
 * names no identity, so it is stated by its kind. Every value passes through
 * escapeControls before it is parsed or drawn, so an escaped control
 * character fails the layout and the identity is stated whole.
 *
 * Spec: §13.10, §4.7.11 (Reported strings) */
export function signerLine(signer: { issuer?: string; identity?: string; public_key?: string }): SignerLine {
  const identity = escapeControls(signer.identity ?? '');
  const issuer = escapeControls(signer.issuer ?? '');
  if (identity === '' && (signer.public_key ?? '') !== '') {
    return { label: 'Key-based signer', full: escapeControls(signer.public_key ?? '') };
  }
  const full = issuer === '' ? identity : `${issuer}\n${identity}`;
  const parsed = workflowIdentity(identity);
  if (parsed === null) {
    return { label: bounded(identity), full };
  }
  const repository = shortForm(parsed, issuer) ? parsed.repository : `${parsed.host}/${parsed.repository}`;
  return { label: bounded(`${repository} · ${parsed.workflow} @ ${parsed.ref}`), full };
}
