// Attestation presentation, shared by every surface that states what the
// registry asserts about who built an artifact. The artifact viewer's
// Authorship section reads it now, and the layer panel's trust column and
// last check read the same signer and failure wording, so a signer or a
// failure reads the same wherever it appears.
//
// Everything here formats what the registry served. Nothing here verifies a
// bundle or a signature: the browser holds no trusted root, and a reader who
// has to check the claim runs `podium verify` under their own policy
// (§13.10).

/** isAttestationCode reports whether a §6.10 code is one of the §4.7.11
 * attestation codes, which a layer step or an artifact step answers with. A
 * Git fetch that reached its deadline during the lineage check answers with
 * ingest.source_unreachable instead, and a caller that reads an attestation
 * record treats that status as a failed check as well. */
export function isAttestationCode(code: string): boolean {
  return code.startsWith('ingest.attestation_');
}

/** fetchDeadline is the `details.constraint` of an ingest.source_unreachable
 * failure whose Git call reached PODIUM_GIT_FETCH_TIMEOUT (§7.3.1, Git
 * fetch). */
const fetchDeadline = 'fetch_deadline';

/** FetchOperation is the `details.operation` of a fetch deadline: the
 * snapshot clone, the lineage query of the attestation steps, or the empty
 * string for a failure that names no operation or one this UI does not
 * know. */
export type FetchOperation = 'snapshot' | 'lineage_query' | '';

/** fetchDeadlineOperation returns the operation of a failure whose Git call
 * reached PODIUM_GIT_FETCH_TIMEOUT, and null for any other failure. The two
 * operations have different causes and remedies: a snapshot clone runs under
 * every trust mode and has no mark to reset, and only the lineage query
 * belongs to the attestation steps.
 *
 * Spec: §7.3.1 (Git fetch: Deadline) */
export function fetchDeadlineOperation(
  code: string,
  details: Record<string, unknown> | null | undefined,
): FetchOperation | null {
  if (code !== 'ingest.source_unreachable' || constraintOf(details) !== fetchDeadline) {
    return null;
  }
  const operation = details?.operation;
  return operation === 'snapshot' || operation === 'lineage_query' ? operation : '';
}

/** failureKey is the constraint a failure's sentence and next step are keyed
 * by: `details.constraint`, with the operation appended for a fetch deadline
 * whose operation is known, as `podium layer show` keys its next step. A
 * deadline with no known operation keeps the bare constraint, which keys a
 * sentence that names no cause and no next step. */
export function failureKey(code: string, details: Record<string, unknown> | null | undefined): string {
  const operation = fetchDeadlineOperation(code, details);
  const constraint = constraintOf(details);
  return operation === null || operation === '' ? constraint : `${constraint}:${operation}`;
}

/** isCheckFailure reports whether a refusal is a failure of the attestation
 * steps, which a reingest states the way the layer's trust detail does: an
 * attestation code, or a lineage query that reached its deadline. A snapshot
 * clone that reached its deadline is a source failure under every mode, and
 * it is not routed here (§4.7.11, Attestation record).
 *
 * Spec: §4.7.11 (Attestation record), §7.3.1 (Git fetch) */
export function isCheckFailure(code: string, details: Record<string, unknown> | null | undefined): boolean {
  return isAttestationCode(code) || fetchDeadlineOperation(code, details) === 'lineage_query';
}

/** constraintOf reads `details.constraint`, which keys the cause and the next
 * step of a code. A details object that carries none, or carries a value of
 * another kind, keys the code alone. */
export function constraintOf(details: Record<string, unknown> | null | undefined): string {
  const constraint = details?.constraint;
  return typeof constraint === 'string' ? constraint : '';
}

/** escapeControls writes each character of the categories Cc, Cf, Zl, and Zp
 * as a \u escape, the way `podium layer show` prints a layer object. A
 * bidirectional control in a signer identity would otherwise reorder what the
 * page shows, so a spoofed identity could read as a trusted one. An escaped
 * value holds a backslash, which no workflow layout below admits, so an
 * identity that held a control character is shown whole.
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

/** WorkflowSigner is a certificate identity read as the CI workflow that
 * signed: the repository or project, the workflow file, and the ref it ran
 * on. `repository` carries the host in front of the path whenever the host is
 * not the forge's own, so an identity on another host never reads as one on
 * github.com or gitlab.com. `owner` is that leading part through the owner
 * on GitHub or the top-level group on GitLab, and `path` is the rest of the
 * repository path after it, so `repository` is `owner/path`. */
export interface WorkflowSigner {
  repository: string;
  owner: string;
  path: string;
  workflow: string;
  ref: string;
}

/** SignerName is what a signer line reads from: the certificate's issuer and
 * identity as the registry serves them. */
export interface SignerName {
  issuer: string;
  identity: string;
}

// The issuers whose certificates name a workflow in a layout this file reads,
// with the host the forge itself serves. A layout is read only under its own
// issuer: the identity string is whatever the certificate says, and the same
// path shape under another issuer is a claim no forge made. A GitHub
// Enterprise or self-managed GitLab issuer is not listed, so its identity is
// shown whole.
const githubIssuer = 'https://token.actions.githubusercontent.com';
const githubHost = 'github.com';
const gitlabIssuer = 'https://gitlab.com';
const gitlabHost = 'gitlab.com';

// The parts of an identity, held to the characters the forges allow in each.
// Anything else, such as userinfo before the host, percent-encoding, a
// non-ASCII look-alike, a bidirectional control, a `.` or `..` segment, or an
// empty segment, fails the match and leaves the identity shown whole. A host
// takes no userinfo and no port.
const host = '([A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?(?:\\.[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?)+)';
const segment = '(?!\\.\\.?(?:/|$|@))[A-Za-z0-9._-]+';
const ref = '(refs/(?:heads|tags|pull)/[A-Za-z0-9._/-]+)';

// A GitHub Actions certificate names the workflow file by its URL inside the
// repository: `https://<host>/<owner>/<repo>/.github/workflows/<file>@<ref>`.
const githubWorkflow = new RegExp(
  `^https://${host}/(${segment}/${segment})/\\.github/workflows/(${segment}\\.ya?ml)@${ref}$`,
);

// A GitLab CI certificate names the pipeline configuration file after the
// double slash that ends the project path, which can nest groups:
// `https://<host>/<group>/<project>//<config path>@<ref>`. Each path holds
// single slashes alone, so the double slash is the only boundary.
const gitlabWorkflow = new RegExp(
  `^https://${host}/(${segment}(?:/${segment})+)//(${segment}(?:/${segment})*)@${ref}$`,
);

/** workflowSigner reads a certificate identity as a GitHub Actions or GitLab
 * CI workflow identity, and returns null for any other signer: another
 * issuer, an email address, a key identifier, or an identity whose layout
 * does not hold exactly. A caller then shows the identity whole, because a
 * part of an identity it cannot parse states less than the certificate does
 * and can mislead. */
export function workflowSigner(signer: SignerName): WorkflowSigner | null {
  const layouts: [string, RegExp, string][] = [
    [githubIssuer, githubWorkflow, githubHost],
    [gitlabIssuer, gitlabWorkflow, gitlabHost],
  ];
  for (const [issuer, layout, forgeHost] of layouts) {
    if (signer.issuer !== issuer) {
      continue;
    }
    const match = layout.exec(signer.identity);
    if (match === null) {
      return null;
    }
    const [, at, repository, workflow, signedRef] = match;
    const slash = repository.indexOf('/');
    const owner = at.toLowerCase() === forgeHost ? repository.slice(0, slash) : `${at}/${repository.slice(0, slash)}`;
    const path = repository.slice(slash + 1);
    return { repository: `${owner}/${path}`, owner, path, workflow, ref: shortRef(signedRef) };
  }
  return null;
}

/** shortRef drops the namespace of a branch or tag ref, which is how the ref
 * reads in the repository's own interface. Any other ref, such as a pull
 * request's merge ref, keeps its whole name, because its namespace is what
 * says it is not a branch. */
function shortRef(name: string): string {
  for (const prefix of ['refs/heads/', 'refs/tags/']) {
    if (name.startsWith(prefix) && name.length > prefix.length) {
      return name.slice(prefix.length);
    }
  }
  return name;
}

/** displayLimit is the most characters a value from a certificate or a
 * statement takes on a line. The registry bounds such a value only by the
 * size of the bundle that carries it, and one that runs to kilobytes would
 * push every line under it out of the rail. The whole value stays on the
 * line's title and in the disclosure under it. */
export const displayLimit = 96;

/** bounded cuts a value to the display limit by taking out its middle and
 * marking the cut. The two ends are what a reader tells values apart by: the
 * start names the scheme and the host, and the end names the version of a
 * predicate type or the ref of an identity, so neither is the end to lose. It
 * counts code points, so a cut never splits a surrogate pair. */
export function bounded(value: string, limit = displayLimit): string {
  const points = Array.from(value);
  if (points.length <= limit) {
    return value;
  }
  const head = Math.ceil((limit - 1) / 2);
  const tail = limit - 1 - head;
  return `${points.slice(0, head).join('')}…${points.slice(points.length - tail).join('')}`;
}

/** minPathRoom is the fewest code points the repository path after the
 * owner keeps once it is cut. Below it the path names no repository a reader
 * could recognize, and the label gives way to the identity. */
const minPathRoom = 8;

/** signerLabel is the one-line name of a signer: `owner/repo · file @ ref`
 * for a workflow identity on its forge's own host, the same with the host in
 * front for another host, and the identity otherwise.
 *
 * A label over the display limit is cut in the middle of the repository name
 * after the owner, and nowhere else, and only where that name is one
 * segment. The host and the owner name the account
 * that controls the repository, and two owners that differ only at their end
 * read alike once the end is cut. The workflow and the ref are what tell a
 * release from an unreviewed branch: cut from the end, a branch
 * `main-unreviewed` could read as `main…`, and cut in the middle, a branch
 * `release/unreviewed-…` loses the prefix that says what it is.
 *
 * Where the path after the owner holds several segments, or where the owner,
 * the workflow, and the ref leave it too little room, the line names the
 * whole identity, uncut. The identity passed the forge's
 * layout under the forge's own issuer, so the forge's limits on an owner, a
 * repository, a file name, and a ref keep it to a few hundred characters,
 * which the rail wraps. An identity the parser does not read has no such
 * bound and is cut in its middle. The caller keeps the whole issuer and
 * identity beside the line. Each character of the categories Cc, Cf, Zl, and
 * Zp is written as an escape before anything else reads the identity. */
export function signerLabel(name: SignerName): string {
  // The escape runs before the parse, so a control character fails every
  // layout rather than reaching a label, and it adds nothing a layout admits.
  const signer = { issuer: escapeControls(name.issuer), identity: escapeControls(name.identity) };
  const workflow = workflowSigner(signer);
  if (workflow === null) {
    return bounded(signer.identity);
  }
  const rest = ` · ${workflow.workflow} @ ${workflow.ref}`;
  const label = `${workflow.repository}${rest}`;
  if (Array.from(label).length <= displayLimit) {
    return label;
  }
  // A path of several segments is a GitLab subgroup chain, and a subgroup
  // can have members of its own, so a cut inside the chain can make two
  // projects that differ in a hidden subgroup read the same. Only a single
  // segment, a GitHub repository or a project directly under its top-level
  // group, is cut.
  const room = displayLimit - Array.from(`${workflow.owner}/${rest}`).length;
  if (workflow.path.includes('/') || room < minPathRoom) {
    return signer.identity;
  }
  return `${workflow.owner}/${bounded(workflow.path, room)}${rest}`;
}

/** SignerLine is what a policy signer's line states: the label it draws and
 * the full issuer and identity it carries on its title. */
export interface SignerLine {
  label: string;
  full: string;
}

/** signerLine states a signer of a layer trust policy. A key-based signer
 * names a public key and no identity, so it is stated by its kind with the
 * key as its full value. Any other signer reads through signerLabel, and its
 * full value is the escaped issuer and identity.
 *
 * Spec: §13.10, §4.7.11 (Key-based signers) */
export function signerLine(signer: { issuer?: string; identity?: string; public_key?: string }): SignerLine {
  const issuer = signer.issuer ?? '';
  const identity = signer.identity ?? '';
  if (identity === '' && (signer.public_key ?? '') !== '') {
    return { label: 'Key-based signer', full: escapeControls(signer.public_key ?? '') };
  }
  const shown = escapeControls(identity);
  return {
    label: signerLabel({ issuer, identity }),
    full: issuer === '' ? shown : `${escapeControls(issuer)}\n${shown}`,
  };
}

// The SLSA provenance predicate types, `https://slsa.dev/provenance/v1` and
// the pre-1.0 versions before it.
const slsaProvenance = /^https:\/\/slsa\.dev\/provenance\/v[0-9][0-9.]*$/;

// The subjects type `podium attest` writes by default, which Podium defines.
const podiumSubjects = 'https://lennylabs.github.io/podium/attestation/subjects/v1';

/** predicateName names an attestation's predicate type for a reader. The SLSA
 * provenance types read as "Build provenance", which is what a build
 * attestation states, and the subjects type Podium defines reads as "Podium
 * subjects v1". Any other type keeps its URI, because a name this UI invented
 * for it would be a claim the predicate does not make. A trust policy
 * requirement that names no type accepts a bundle of any type (§4.7.11), so
 * an absent type reads as that. A caller draws the result through bounded. */
export function predicateName(predicateType: string | undefined): string {
  const type = predicateType ?? '';
  if (type === '') {
    return 'any predicate type';
  }
  if (slsaProvenance.test(type)) {
    return 'Build provenance';
  }
  return type === podiumSubjects ? 'Podium subjects v1' : type;
}

// failureSentences states each failure as the cause it reports, keyed
// `code|constraint`, with a code alone keyed by the empty constraint for a
// failure whose constraint has no sentence of its own. The layer-level
// sentences name the cause the troubleshooting page indexes the fix by. The
// artifact-level ones, a missing or mismatched subject and a link a
// re-evaluation downgraded, read from the side of the version on screen,
// which is the only side that carries them.
//
// Spec: §4.7.11 (Ingest verification), §6.10
const failureSentences: Record<string, string> = {
  'ingest.attestation_missing|no_bundle': "The layer's attestation directory holds no bundle.",
  'ingest.attestation_missing|no_accepted_bundle': 'No signer of the covering requirement accepts a bundle.',
  'ingest.attestation_missing|no_layer_subject': "The accepted bundles carry no layer subject for this layer's root.",
  'ingest.attestation_missing|incomplete': 'Some artifacts have no subject from the covering signer.',
  'ingest.attestation_missing|link_downgraded':
    "A re-evaluation under the layer's trust policy, the trusted roots, or the tenant trust floor left a requirement without a verified attestation for this version.",
  'ingest.attestation_missing|': 'No accepted bundle of a required attestation lists this artifact.',
  'ingest.attestation_mismatch|layer_digest': 'The tracked ref holds content that no bundle covers.',
  'ingest.attestation_mismatch|version':
    'The signed version of this artifact differs from the version the registry ingested.',
  'ingest.attestation_mismatch|digest': "The signed package digest differs from this version's package.",
  'ingest.attestation_mismatch|': 'The signed content differs from the content the registry ingested.',
  'ingest.attestation_stale|mark': 'The newest bundle is older than the one the registry last accepted.',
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
  'ingest.source_unreachable|fetch_deadline:lineage_query':
    'The Git fetch reached its deadline before the history answered the lineage check.',
  'ingest.source_unreachable|fetch_deadline:snapshot':
    "The Git clone of the layer's snapshot reached PODIUM_GIT_FETCH_TIMEOUT before it finished.",
  'ingest.source_unreachable|fetch_deadline': 'The Git fetch for this layer reached PODIUM_GIT_FETCH_TIMEOUT.',
};

/** failureSentence states a failure as the cause it reports, from its code
 * and its constraint, falling back to the code keyed alone. A code this table
 * does not know is still a failure the registry reported, and a served
 * outcome that carries no failure object is one too, so both are stated as a
 * failed check rather than dropped; the code under the sentence, where there
 * is one, says which. */
export function failureSentence(code: string, constraint: string): string {
  return (
    failureSentences[`${code}|${constraint}`] ??
    failureSentences[`${code}|`] ??
    'The attestation check failed.'
  );
}

/** bundleFileName is the name a downloaded bundle is saved under. The digest
 * names the bundle, and its colon is replaced because some file systems
 * refuse it in a name. The extension is the one a signing run writes into
 * the attestation directory, which the Sigstore clients read. */
export function bundleFileName(digest: string): string {
  return `${digest.replace(':', '-')}.sigstore.json`;
}
