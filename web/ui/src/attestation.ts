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
 * on. */
export interface WorkflowSigner {
  repository: string;
  workflow: string;
  ref: string;
}

// A GitHub Actions certificate names the workflow file by its URL inside the
// repository, `https://<host>/<owner>/<repo>/.github/workflows/<file>@<ref>`.
// The host is left open because a GitHub Enterprise Server instance issues
// the same layout under its own host.
const githubWorkflow = /^https:\/\/[^/]+\/([^/]+\/[^/]+)\/\.github\/workflows\/([^@]+)@(.+)$/;

// A GitLab CI certificate names the pipeline configuration file after a
// double slash that ends the project path, which can nest groups:
// `https://<host>/<group>/<project>//<config path>@<ref>`.
const gitlabWorkflow = /^https:\/\/[^/]+\/([^/].*?)\/\/([^@]+)@(.+)$/;

/** workflowSigner reads a certificate identity as a GitHub or GitLab
 * workflow identity, and returns null for any other identity: an email
 * address, a key identifier, or a URI of another layout. A caller then shows
 * the identity whole, because a part of an identity it cannot parse states
 * less than the certificate does and can mislead. */
export function workflowSigner(identity: string): WorkflowSigner | null {
  const match = githubWorkflow.exec(identity) ?? gitlabWorkflow.exec(identity);
  if (match === null) {
    return null;
  }
  return { repository: match[1], workflow: match[2], ref: shortRef(match[3]) };
}

/** shortRef drops the namespace of a branch or tag ref, which is how the ref
 * reads in the repository's own interface. Any other ref, such as a pull
 * request's merge ref, keeps its whole name, because its namespace is what
 * says it is not a branch. */
function shortRef(ref: string): string {
  for (const prefix of ['refs/heads/', 'refs/tags/']) {
    if (ref.startsWith(prefix) && ref.length > prefix.length) {
      return ref.slice(prefix.length);
    }
  }
  return ref;
}

/** signerLabel is the one-line name of a signer: `owner/repo · file @ ref`
 * for a workflow identity, and the identity whole otherwise. */
export function signerLabel(identity: string): string {
  const workflow = workflowSigner(identity);
  return workflow === null ? identity : `${workflow.repository} · ${workflow.workflow} @ ${workflow.ref}`;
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
  'ingest.attestation_missing/no_bundle': "The layer's tracked ref holds no attestation bundle.",
  'ingest.attestation_missing/no_accepted_bundle': "No bundle comes from a signer the layer's trust policy accepts.",
  'ingest.attestation_missing/no_layer_subject': 'No accepted bundle covers this layer.',
  'ingest.attestation_missing/incomplete': 'The accepted bundles do not list this artifact.',
  'ingest.attestation_missing/link_downgraded':
    "A change of the layer's trust policy left a requirement without a verified attestation for this version.",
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
