// The trust floor page's wording: the sentence that states each reason a
// floor makes a layer's policy invalid, what the page says about a floor that
// sets nothing, how the floor is changed for each source, and the sentence
// that states a refused or failed read. The page draws what these return, so
// the words a reader relies on are stated once and tested apart from the
// markup.
//
// A sentence is returned as parts rather than as one string, because the
// values inside it come from the response: a mode, a type, and a position are
// each drawn as their own bidirectional run, so a value cannot reorder the
// words around it.
//
// Spec: §13.10 (Trust floor), §7.3.1 (Trust floor read)

import type { FloorReason, TrustFloorRead } from './api';
import { ApiError, isIdentityRefusal } from './api';

/** ReasonPart is one part of a reason's sentence: fixed text, or a value from
 * the response, which the page escapes, isolates, and bounds. */
export type ReasonPart = string | { value: string };

/** responseValue reads a member of the response as a value to draw. A
 * position is a number on the wire, and a member the response left out reads
 * as empty. */
function responseValue(member: string | number | undefined): { value: string } {
  return { value: member === undefined ? '' : String(member) };
}

/** raised opens the sentence of every reason that a floor raising the
 * layer's empty mode exposes. */
const raised = "The floor raises the layer's empty mode";

/** reasonParts states one reason as a sentence. The sentence for each case
 * is the one the spec names: for below_floor the layer's mode and the floor's
 * mode; for no_requirements, unknown_instance, and policy_rule that the floor
 * raises the empty mode, with what each adds; for missing_required_type the
 * type; and for signer_outside_floor the positions of the requirement and the
 * signer. A constraint this page does not know is still a reason the registry
 * reported, so it is stated as one rather than dropped, and the constraint
 * the page draws after the sentence says which.
 *
 * Spec: §13.10 (Trust floor) */
export function reasonParts(reason: FloorReason, floorMode: string): ReasonPart[] {
  switch (reason.constraint) {
    case 'below_floor':
      return ['Mode ', responseValue(reason.trust_mode), " is below the floor's ", responseValue(floorMode), '.'];
    case 'no_requirements':
      return [`${raised}, and the layer has no requirement.`];
    case 'unknown_instance':
      return [
        `${raised}, and signer `,
        responseValue(reason.signer),
        ' of requirement ',
        responseValue(reason.requirement),
        ' names a Sigstore instance the registry does not configure.',
      ];
    case 'policy_rule':
      return [
        `${raised}, and the policy breaks another policy rule, which the registry names when an update carries the policy.`,
      ];
    case 'missing_required_type':
      return ['The floor requires ', responseValue(reason.type), ', which the policy does not list.'];
    case 'signer_outside_floor':
      return [
        'Signer ',
        responseValue(reason.signer),
        ' of requirement ',
        responseValue(reason.requirement),
        ' matches no signer entry of the floor.',
      ];
    default:
      return ["The floor makes the layer's policy invalid."];
  }
}

/** namesPositions reports whether any reason names a requirement or a signer
 * by its position, which is when the page states how positions count. */
export function namesPositions(read: TrustFloorRead): boolean {
  return read.invalidLayers.some((layer) =>
    layer.reasons.some((reason) => reason.requirement !== undefined || reason.signer !== undefined),
  );
}

/** FloorSetting is what the floor sets: nothing at all, lists with no
 * minimum mode, or a mode. */
export type FloorSetting = 'none' | 'no-minimum-mode' | 'mode';

/** floorSetting reads what the floor sets. A floor whose mode and lists are
 * all empty is no floor, and an empty mode beside a list that is not empty
 * is a floor that sets no minimum mode, which is a different statement from
 * the `default` an empty layer mode reads as.
 *
 * Spec: §13.10 (Trust floor) */
export function floorSetting(read: TrustFloorRead): FloorSetting {
  if (read.mode !== '') {
    return 'mode';
  }
  return read.requireTypes.length === 0 && read.signers.length === 0 ? 'none' : 'no-minimum-mode';
}

/** ChangePart is one part of the change instruction: prose, or a name the
 * reader types, which the page draws as code. */
export type ChangePart = string | { code: string };

/** changeInstruction states how the floor is changed for the source the read
 * reports. A tenant floor is the instance operator's to change through the
 * tenant endpoint, and a deployment floor is the setting the registry process
 * read at its start, so a change to it takes effect at the next start. A
 * source this page does not know is stated without naming a mechanism, so the
 * page never sends an operator to edit a setting that holds no floor.
 *
 * Spec: §13.10 (Trust floor), §7.3.3, §13.12 */
export function changeInstruction(source: string): ChangePart[] {
  switch (source) {
    case 'tenant':
      return ['An operator changes this floor through ', { code: 'PATCH /v1/admin/tenants/{id}' }, '.'];
    case 'deployment':
      return [
        'The operator of the registry process changes this floor in the file that ',
        { code: 'PODIUM_LAYER_TRUST_FLOOR_FILE' },
        ' names, or in the ',
        { code: 'registry.yaml' },
        ' key ',
        { code: 'trust_floor' },
        ' when the variable is unset. The registry reads the change at its next start.',
      ];
    default:
      return ['An operator sets this floor; this page cannot change it.'];
  }
}

/** ReadFailure is a refused or failed read as the page states it: a sentence,
 * and the §6.10 code where the response carried an envelope. */
export interface ReadFailure {
  sentence: string;
  code: string;
  retryable: boolean;
}

/** readFailure states a refused or failed trust floor read. The sentence
 * names the cause in the reader's terms where the code settles it, and the
 * code follows only where the response carried one: a status from a gateway
 * that carried no envelope is stated by its status, and a request that never
 * reached the registry carries no code at all, although the client marks it
 * with one internally.
 *
 * Spec: §13.10 (Trust floor), §6.10 */
export function readFailure(err: unknown): ReadFailure {
  if (!(err instanceof ApiError) || err.status === 0) {
    return { sentence: 'The registry could not be reached from this browser.', code: '', retryable: true };
  }
  if (err.code === '') {
    return {
      sentence: `The trust floor read was answered with HTTP ${String(err.status)} and no error code.`,
      code: '',
      retryable: err.retryable,
    };
  }
  return { sentence: failureSentence(err), code: err.code, retryable: err.retryable };
}

/** failureSentence names the cause of a refusal that carried a code. A
 * refusal of a verified caller, such as a request whose organization names no
 * tenant, reads as a refusal with its code under it rather than through a
 * sentence keyed on that code: the bundle keys on the codes of an unverified
 * identity alone, which the served-bundle test pins. */
function failureSentence(err: ApiError): string {
  if (err.code === 'auth.forbidden') {
    return 'The registry does not admit this reader to the trust floor read.';
  }
  if (isIdentityRefusal(err)) {
    return "The registry could not verify this reader's credential.";
  }
  if (err.code === 'registry.unavailable') {
    return 'The registry could not read the trust floor or the layers.';
  }
  return err.status >= 500
    ? 'The registry failed to answer the trust floor read.'
    : 'The registry refused the trust floor read.';
}
