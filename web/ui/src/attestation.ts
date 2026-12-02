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

import type { AttestationFailure } from './api';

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
 * identity beside the line. */
export function signerLabel(signer: SignerName): string {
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

// The SLSA provenance predicate types, `https://slsa.dev/provenance/v1` and
// the pre-1.0 versions before it.
const slsaProvenance = /^https:\/\/slsa\.dev\/provenance\/v[0-9][0-9.]*$/;

/** predicateName names an attestation's predicate type for a reader. The SLSA
 * provenance types read as "Build provenance", which is what a build
 * attestation states, and any other type keeps its URI, because a name this
 * UI invented for it would be a claim the predicate does not make. */
export function predicateName(predicateType: string): string {
  return slsaProvenance.test(predicateType) ? 'Build provenance' : predicateType;
}

// failureSentences states each §6.10 attestation code and constraint a served
// outcome carries as what went wrong, from the reader's side of the version on
// screen. A key is `code/constraint`, and a code alone covers a failure whose
// constraint has no sentence of its own.
const failureSentences: Record<string, string> = {
  'ingest.attestation_missing/no_bundle': "The layer's attestation directory holds no bundle.",
  'ingest.attestation_missing/no_accepted_bundle': "No bundle comes from a signer the layer's trust policy accepts.",
  'ingest.attestation_missing/no_layer_subject': 'No accepted bundle covers this layer.',
  'ingest.attestation_missing/incomplete': 'The accepted bundles do not list this artifact.',
  'ingest.attestation_missing/link_downgraded':
    "A re-evaluation under the layer's trust policy, the trusted roots, or the tenant trust floor left a requirement without a verified attestation for this version.",
  'ingest.attestation_missing': 'No accepted bundle of a required attestation lists this artifact.',
  'ingest.attestation_mismatch/layer_digest': "The layer's content differs from the state its authors signed.",
  'ingest.attestation_mismatch/version': 'The signed version of this artifact differs from the version the registry ingested.',
  'ingest.attestation_mismatch/digest': "The signed package digest differs from this version's package.",
  'ingest.attestation_mismatch': 'The signed content differs from the content the registry ingested.',
  'ingest.attestation_stale/mark': 'The newest bundle is older than the one the registry last accepted.',
  'ingest.attestation_stale/not_descendant': 'The signed commit does not descend from the commit the registry last accepted.',
  'ingest.attestation_stale/not_in_history': "The signed commit is not in the history of the layer's tracked ref.",
  'ingest.attestation_stale/signed_time_ahead': "The signed time is later than the registry's clock allows.",
  'ingest.attestation_stale': 'The signed state is older than the one the registry last accepted.',
  'ingest.attestation_invalid/limits': "The layer's attestation directory exceeds the registry's limits.",
  'ingest.attestation_invalid/unreadable': "The layer's attestation directory cannot be read.",
  'ingest.attestation_invalid/subject_name': 'A package name in the layer cannot be named by an attestation subject.',
  'ingest.attestation_invalid': "The layer's attestation directory is invalid.",
  'ingest.attestation_policy_invalid': "The layer's trust policy is invalid, so the registry serves this version as failed.",
  'ingest.attestation_root_stale': "The registry's trusted root for the public-good instance is past its maximum age.",
};

/** failureSentence states a failed outcome as a sentence. A code this UI does
 * not know still reads as a refusal, and the code itself, which the caller
 * shows under the sentence, says which one. */
export function failureSentence(failure: AttestationFailure | undefined): string {
  if (failure === undefined) {
    return 'The registry did not accept the attestations of this version.';
  }
  return (
    failureSentences[`${failure.code}/${failure.constraint ?? ''}`] ??
    failureSentences[failure.code] ??
    'The registry did not accept the attestations of this version.'
  );
}

/** bundleFileName is the name a downloaded bundle is saved under. The digest
 * names the bundle, and its colon is replaced because some file systems
 * refuse it in a name. The extension is the one a signing run writes into
 * the attestation directory, which the Sigstore clients read. */
export function bundleFileName(digest: string): string {
  return `${digest.replace(':', '-')}.sigstore.json`;
}
