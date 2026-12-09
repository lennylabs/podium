// The §6.10 codes and details.constraint values of consumer verification
// (spec §4.7.11) and output ownership (§6.6), and the error that carries
// them. Mirrors pkg/attest/failure.go.

import { RegistryError } from "../errors.js";

export const CODE_REQUEST_MISMATCH = "materialize.request_mismatch";
export const CODE_ATTESTATION_MISSING = "materialize.attestation_missing";
export const CODE_ATTESTATION_INVALID = "materialize.attestation_invalid";
export const CODE_ATTESTATION_UNTRUSTED = "materialize.attestation_untrusted";
export const CODE_ATTESTATION_MISMATCH = "materialize.attestation_mismatch";
export const CODE_ATTESTATION_ROOT_STALE = "materialize.attestation_root_stale";
export const CODE_POLICY_UNAVAILABLE = "config.attestation_policy_unavailable";
export const CODE_REGISTRY_UNREACHABLE = "network.registry_unreachable";
export const CODE_OUTPUT_CONFLICT = "materialize.output_conflict";
export const CODE_CONFIG_INVALID = "config.invalid";

// The details.constraint values. A refusal of a bundle's verification
// carries its §4.7.11 refusal reason instead (verify.ts).
export const C = {
  id: "id",
  version: "version",
  contentHash: "content_hash",
  contentDigest: "content_digest",
  deliveryRecord: "delivery_record",
  layer: "layer",
  batchEntry: "batch_entry",
  idForm: "id_form",
  resourcePath: "resource_path",
  documentSlot: "document_slot",
  derivedField: "derived_field",
  assignedVersion: "assigned_version",
  subject: "subject",
  predicateType: "predicate_type",
  references: "references",
  limits: "limits",
  fetch: "fetch",
  signer: "signer",
  noRule: "no_rule",
  noRequirements: "no_requirements",
  userRule: "user_rule",
  overlay: "overlay",
  file: "file",
  entry: "entry",
  directory: "directory",
  record: "record",
  reservedPath: "reserved_path",
  recordedPath: "recorded_path",
} as const;

// AttestationFailure is a refusal or a warning of the consumer procedure: a
// §6.10 code and the details.constraint value that names the failed
// condition. It is a RegistryError, so a caller that catches the SDK's
// structured errors catches it too, and details.constraint carries the
// constraint as the §6.10 envelope does. Its message is Podium's own text and
// holds no string taken from a bundle or from a registry-asserted member.
export class AttestationFailure extends RegistryError {
  readonly constraint: string;

  // extra holds the details members the failure carries beside constraint,
  // such as served and required of the delivery_record constraint.
  constructor(code: string, constraint: string, detail: string, extra: Record<string, unknown> = {}) {
    super(code, constraint ? `(${constraint}) ${detail}` : detail, false, constraint ? { constraint, ...extra } : { ...extra });
    this.name = "AttestationFailure";
    this.constraint = constraint;
  }

  // warningText is the §4.7.11 warning text of the failure for the requested
  // ID: the ID, the code, and the constraint, and nothing taken from a bundle
  // or from a registry-asserted member. The requested ID passed the
  // well-formed rule, so it holds no control character.
  //
  // Spec: §4.7.11 (Attestation check)
  warningText(requestedID: string): string {
    return this.constraint
      ? `${requestedID}: ${this.code} (constraint ${this.constraint})`
      : `${requestedID}: ${this.code}`;
  }
}

export function fail(
  code: string,
  constraint: string,
  detail: string,
  extra: Record<string, unknown> = {},
): AttestationFailure {
  return new AttestationFailure(code, constraint, detail, extra);
}

// emitAttestationWarning raises a §4.7.11 warning through Node's warning
// mechanism, which is the language's warning channel (§7.6.3). A runtime
// without process.emitWarning drops it.
export function emitAttestationWarning(text: string, code: string): void {
  globalThis.process?.emitWarning?.(text, { type: "PodiumAttestationWarning", code });
}
