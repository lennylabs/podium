// Updating a layer. The update is a partial patch, so a field left as the
// stored value is sent unchanged and the registry keeps it. The visibility
// axes are offered on an admin-defined layer, which is the class the endpoint
// applies them to: §7.3.1 applies each visibility member the patch carries and
// keeps the stored value of each member it omits, so an axis turned off and a
// member removed here are both withdrawn. §4.6 fixes a user-defined layer's
// visibility at registration, and §7.3.1 refuses a patch that asserts an owner
// or a visibility member differing from the stored value against a stored
// user-defined layer with `400 registry.invalid_argument` carrying
// `details.constraint: "immutable_visibility"`, so that class displays its
// visibility rather than editing it. The Trust section sets the layer's trust
// policy where the update rule admits the caller on the layer's class
// (§13.10), and a patch that changes the policy requests an ingest cycle, so
// the submit says so.

import type { FormEvent } from "react";
import { useEffect, useRef, useState } from "react";

import { SecretReveal, useSecretAcknowledgement } from "./SecretReveal";
import { members, without } from "./members";
import { RepoCredentialFields, TokenInput } from "./RegisterLayerForm";
import { mayChangeTrust, mayTake, updateTarget } from "./layerrights";
import { TrustPolicySection, policyChanged, storedPolicy, useTrustPolicy } from "./TrustPolicySection";
import type { CycleWatch } from "./cyclefollow";
import { cycleWatch } from "./cyclefollow";
import type { LayerCapabilities } from "../session";
import { DialogBoundary } from "../components/DialogBoundary";
import { Badge, ErrorState, Modal } from "../components/primitives";
import type { LayerRecord, LayerSecretResult, LayerUpdate } from "../api";
import { ApiError, listLayers, updateLayer } from "../api";
import { constraintOf } from "../attestation";

/** UpdateLayerForm is the update dialog inside an error boundary, so a
 * render error closes into a statement of it rather than unmounting the
 * panel. */
export function UpdateLayerForm(props: Parameters<typeof UpdateLayerFormBody>[0]) {
  return (
    <DialogBoundary title={`Edit ${props.layer.id}`} onClose={props.onClose}>
      <UpdateLayerFormBody {...props} />
    </DialogBoundary>
  );
}

function UpdateLayerFormBody({
  layer,
  caps,
  subject,
  readOnly,
  onUpdated,
  onClose,
}: {
  layer: LayerRecord;
  /** caps is what this deployment's layer endpoints admit this caller on.
   * The Local path field patches a filesystem path on the registry host,
   * which §7.3.1 authorizes to a tenant admin alone, so the field is present
   * only where the call admits it while the form itself stays open to the
   * owner for the rest of the patch. */
  caps: LayerCapabilities;
  subject: string;
  readOnly: boolean;
  /** onUpdated has the surface read its layers again after a write. It is
   * called with the watch of the ingest cycle the update requested, which
   * the surface follows until the cycle ends, and with null for an update
   * that requested none and when the dialog closes after a write, so the
   * surface under the closed dialog states what the registry holds then. */
  onUpdated: (watch: CycleWatch | null) => void;
  onClose: () => void;
}) {
  const git = layer.source_type === "git";
  const [ref, setRef] = useState(layer.ref ?? "");
  const [root, setRoot] = useState(layer.root ?? "");
  const [localPath, setLocalPath] = useState(layer.local_path ?? "");
  const [policy, setPolicy] = useState(layer.force_push_policy ?? "tolerant");
  const [rotate, setRotate] = useState(false);
  // §7.3.1: the registry carries repo_credential exactly on a layer whose
  // update takes the credential members, and omits it on every other layer
  // and in a 0.6.0 replica's response. The dialog therefore reads its gate
  // from the member's presence and keeps no rule of its own about which
  // repository takes a credential. The removal is offered only where the
  // member is true, which is where it changes the stored repository.
  const takesCredential = git && typeof layer.repo_credential === "boolean";
  const credentialStored = takesCredential && layer.repo_credential === true;
  const [repoUsername, setRepoUsername] = useState("");
  const [repoSecret, setRepoSecret] = useState("");
  const [clearCredential, setClearCredential] = useState(false);
  const editableVisibility = layer.user_defined !== true;
  const [isPublic, setPublic] = useState(layer.public === true);
  const [organization, setOrganization] = useState(layer.organization === true);
  const groupMembers = useMemberList(layer.groups ?? []);
  const userMembers = useMemberList(layer.users ?? []);
  const [result, setResult] = useState<LayerSecretResult | null>(null);
  const secret = useSecretAcknowledgement();
  const [refusal, setRefusal] = useState<unknown>(null);
  // §7.3.1 sets a layer's trust policy through the operations on its class,
  // so the section is drawn where the update rule admits this caller on the
  // stored class and owner. A policy change requests an ingest cycle that
  // re-reads the stored source, so on a layer whose stored source names a
  // host path the local-source rule reserves it to a tenant admin (§13.10).
  const maySetTrust = mayChangeTrust(updateTarget(layer), caps, subject);
  const trust = useTrustPolicy(storedPolicy(layer), {
    sourceType: layer.source_type,
    repo: layer.repo,
  });
  const trustHeld = maySetTrust && trust.invalid;
  const cycle = maySetTrust ? trust.cycle : "no";
  // cycleRequested is whether the registry's answer holds another policy than
  // the one the section opened on, which is when the registry requests an
  // ingest cycle (§4.7.11); the outcome states it from that answer rather
  // than from the label's prediction.
  const [cycleRequested, setCycleRequested] = useState(false);
  // §13.10: the dialog reads the layer when it opens, and again after a
  // trust_requirements_changed refusal, so the expectation the patch carries
  // is the registry's current one. The panel's list can be older than the
  // dialog: a refused save reloads nothing, so reopening the dialog would
  // otherwise send the same stale expectation again. A read that fails keeps
  // the policy the panel held.
  const mounted = useRef(true);
  const { adopt } = trust;
  const reread = (raced: boolean) => {
    listLayers().then(
      (layers) => {
        const fresh = layers.find((candidate) => candidate.id === layer.id);
        if (mounted.current && fresh !== undefined) {
          adopt(storedPolicy(fresh), raced);
        }
      },
      () => undefined,
    );
  };
  const rereadRef = useRef(reread);
  rereadRef.current = reread;
  useEffect(() => {
    mounted.current = true;
    if (maySetTrust) {
      rereadRef.current(false);
    }
    return () => {
      mounted.current = false;
    };
  }, [maySetTrust]);
  // A patch carrying a rotation issues a fresh webhook secret on every call,
  // and the reveal presents that secret as shown once. A second patch sent
  // while the first is still open rotates again and replaces the value the
  // reader is copying, leaving them holding a secret the registry has already
  // retired. The form holds the write while one is open, on the same terms as
  // the row's Reingest control.
  const [pending, setPending] = useState(false);
  // The field would patch local_path, so the target it predicts names a
  // filesystem path whatever the reader has typed so far. The rest of the
  // patch names none, which is what keeps the form itself open to the
  // non-admin owner of a local layer.
  const mayNamePath = mayTake(
    "update",
    {
      user_defined: layer.user_defined,
      owner: layer.owner,
      local_path: layer.local_path === undefined || layer.local_path === "" ? "a path" : layer.local_path,
    },
    caps,
    subject,
  );

  // send is held apart from the form's submit handler so a refused patch can
  // be re-issued from the refusal itself, which is the treatment every other
  // refused write on the panel carries.
  const send = () => {
    if (pending || trustHeld) {
      return;
    }
    const patch: LayerUpdate = git
      ? { ref, root, force_push_policy: policy, rotate_webhook_secret: rotate }
      : mayNamePath
        ? { local_path: localPath, root }
        : { root };
    if (takesCredential) {
      Object.assign(
        patch,
        credentialPatch(repoUsername, repoSecret, clearCredential),
      );
    }
    if (editableVisibility) {
      // The patch carries every visibility member, so the registry applies
      // each one: an axis the reader turned off is withdrawn, and a member
      // list is stored as the reader left it.
      patch.public = isPublic;
      patch.organization = organization;
      patch.groups = groupMembers.tokens;
      patch.users = userMembers.tokens;
    }
    if (maySetTrust) {
      Object.assign(patch, trust.patch());
    }
    const opened = trust.opened;
    setPending(true);
    updateLayer(layer.id, patch).then(
      (next) => {
        setPending(false);
        setRefusal(null);
        setRepoSecret("");
        const requested = maySetTrust && policyChanged(opened, storedPolicy(next.layer));
        setCycleRequested(requested);
        setResult(next);
        onUpdated(requested ? cycleWatch(next.layer) : null);
      },
      (err: unknown) => {
        setPending(false);
        setResult(null);
        // A refusal of the trust policy is stated under the requirements,
        // where the reader changes it; every other refusal keeps its place.
        const trustRefused = maySetTrust && trust.refuse(err);
        setRefusal(trustRefused ? null : err);
        if (
          trustRefused &&
          err instanceof ApiError &&
          constraintOf(err.details) === "trust_requirements_changed"
        ) {
          reread(true);
        }
      },
    );
  };

  const submit = (event: FormEvent) => {
    event.preventDefault();
    send();
  };

  const done = () => {
    setResult(null);
    onClose();
    onUpdated(null);
  };

  if (result !== null) {
    // A rotation returns the fresh secret once, on the same terms as
    // registration, so the reveal is the one the register flow uses, and
    // until the reader acknowledges it the dialog closes only through the
    // reveal's own acknowledgement. Escape, the scrim, and the close control
    // would discard a credential the reader can then recover only by rotating
    // it again. The acknowledgement retires that hold.
    return (
      <Modal
        title="Layer updated"
        onClose={done}
        dismissible={secret.dismissible(result)}
      >
        <SecretReveal
          result={result}
          outcome={
            cycleRequested
              ? `Layer ${layer.id} is updated. An ingest cycle under the new trust policy is requested.`
              : `Layer ${layer.id} is updated.`
          }
          acknowledged={secret.acknowledged}
          onAcknowledge={secret.setAcknowledged}
          onDone={done}
        />
      </Modal>
    );
  }

  return (
    // The update is reviewed before it is sent, on the same terms as the
    // register and the unregister writes, so it is presented over the panel
    // rather than pushed into the row that opened it. Left inside the actions
    // cell it took that column's width, which is too narrow for a filesystem
    // path, and grew the row enough to reflow its neighbours.
    <Modal title={`Edit ${layer.id}`} onClose={onClose}>
      <form
        className="register-form modal-form"
        aria-label={`Update ${layer.id}`}
        onSubmit={submit}
      >
        <div className="modal-body">
          {git ? (
            <>
              <label className="field">
                <span className="label">Ref</span>
                <input
                  type="text"
                  value={ref}
                  onChange={(event) => {
                    setRef(event.target.value);
                  }}
                />
              </label>
              <label className="field">
                <span className="label">Force-push policy</span>
                <select
                  value={policy}
                  onChange={(event) => {
                    setPolicy(event.target.value);
                  }}
                >
                  <option value="tolerant">
                    Tolerant: ingest a rewritten history
                  </option>
                  <option value="strict">
                    Strict: reject a rewritten history
                  </option>
                </select>
              </label>
              {takesCredential && (
                <>
                  <RepoCredentialFields
                    form="update"
                    username={repoUsername}
                    secret={repoSecret}
                    onUsername={setRepoUsername}
                    onSecret={setRepoSecret}
                    disabled={clearCredential}
                  />
                  <p
                    className="quiet field-note"
                    data-testid="update-repo-hint"
                  >
                    {credentialStored
                      ? "Leave Username empty to keep the stored username."
                      : "No credential is stored. A token entered without a " +
                        "username is stored with an empty username."}
                  </p>
                  {credentialStored && (
                    <label>
                      <input
                        type="checkbox"
                        checked={clearCredential}
                        data-testid="update-repo-clear"
                        onChange={(event) => {
                          setClearCredential(event.target.checked);
                        }}
                      />
                      Remove the stored credential
                    </label>
                  )}
                </>
              )}
            </>
          ) : (
            mayNamePath && (
              <label className="field">
                <span className="label">Local path</span>
                <input
                  type="text"
                  value={localPath}
                  onChange={(event) => {
                    setLocalPath(event.target.value);
                  }}
                />
              </label>
            )
          )}
          <label className="field">
            <span className="label">Root</span>
            <input
              type="text"
              value={root}
              onChange={(event) => {
                setRoot(event.target.value);
              }}
            />
          </label>
          {editableVisibility ? (
            <fieldset className="field visibility visibility-edit">
              <legend className="label">Visibility</legend>
              <label>
                <input
                  type="checkbox"
                  checked={isPublic}
                  onChange={(event) => {
                    setPublic(event.target.checked);
                  }}
                />
                Public
              </label>
              <label>
                <input
                  type="checkbox"
                  checked={organization}
                  onChange={(event) => {
                    setOrganization(event.target.checked);
                  }}
                />
                Organization
              </label>
              <TokenInput
                label="Group names, separated by commas"
                value={groupMembers.line}
                onChange={groupMembers.setLine}
                tokens={groupMembers.tokens}
                onRemove={groupMembers.remove}
              />
              <TokenInput
                label="User identifiers, separated by commas"
                value={userMembers.line}
                onChange={userMembers.setLine}
                tokens={userMembers.tokens}
                onRemove={userMembers.remove}
              />
            </fieldset>
          ) : (
            <div className="field">
              <span className="label">Visibility</span>
              <Badge tone="quiet">you alone</Badge>
              <p className="quiet">
                A layer of your own is fixed to you at registration and cannot
                be widened.
              </p>
            </div>
          )}
          {/* Only a git source carries a webhook secret, so the control stays on
            the row of a layer that has none and reports why it cannot be
            taken rather than disappearing between source types. */}
          <label>
            <input
              type="checkbox"
              checked={rotate}
              disabled={!git}
              onChange={(event) => {
                setRotate(event.target.checked);
              }}
            />
            Rotate the webhook secret
          </label>
          {!git && (
            <p className="quiet">Only a git layer carries a webhook secret.</p>
          )}
          {rotate && (
            <p className="quiet">
              The new secret is shown once. The old one stops working
              immediately.
            </p>
          )}
          {maySetTrust && <TrustPolicySection policy={trust} />}
          {refusal !== null && (
            <>
              <ErrorState error={refusal} write onRetry={send} />
              <button
                type="button"
                onClick={() => {
                  setRefusal(null);
                }}
              >
                Dismiss
              </button>
            </>
          )}
        </div>
        <div className="modal-foot">
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button
            type="submit"
            className="button primary"
            disabled={readOnly || pending || trustHeld}
            aria-busy={pending || undefined}
          >
            {/* §4.7.11: an update that changes the trust policy requests an
                ingest cycle of the layer, so the control names it. */}
            {cycleLabel[cycle]}
          </button>
        </div>
      </form>
    </Modal>
  );
}

/** cycleLabel is the update control's label for whether saving requests an
 * ingest cycle (§4.7.11). Where the section cannot derive the binding the
 * registry compares, the label claims neither. */
const cycleLabel = {
  yes: "Save and reingest",
  no: "Save changes",
  unknown: "Save",
} as const;

/** credentialPatch is the credential half of the patch. §7.3.1 refuses
 * repo_token sent with clear_repo_credential, and a disabled input keeps the
 * value typed into it before the removal box was checked, so each member is
 * gated on the box rather than on the field alone. An empty field sends
 * nothing: an omitted repo_username keeps the stored username, and §7.3.1
 * requires a token to set a credential. */
function credentialPatch(
  username: string,
  secret: string,
  clear: boolean,
): Pick<LayerUpdate, "repo_username" | "repo_token" | "clear_repo_credential"> {
  if (clear) {
    return { clear_repo_credential: true };
  }
  return {
    repo_username: username === "" ? undefined : username,
    repo_token: secret === "" ? undefined : secret,
  };
}

/** useMemberList holds one visibility member list across the dialog: the
 * members the layer already carries, held as the array the record supplied,
 * and the line the reader adds more on.
 *
 * The stored members are held apart from the line rather than joined into it,
 * because the patch replaces the list rather than adding to it and the join is
 * not reversible: a member carrying a comma splits into two on the way back,
 * and one carrying padding returns trimmed. §4.6 refuses only an empty member
 * and one carrying a control character, so a DN-style group name is storable,
 * and an unedited dialog that re-parsed the line would withdraw that grant and
 * grant to names nobody authorized. Held as an array, an untouched dialog
 * sends the stored list verbatim, which §7.3.1 applies as no change at all.
 *
 * A layer stored before the §4.6 entry rule can still hold an empty member.
 * The registry refuses a patch that sends it back, so TokenInput draws it as
 * a labelled token the reader can find and remove before saving. */
function useMemberList(stored: readonly string[]) {
  const [kept, setKept] = useState<string[]>([...stored]);
  const [line, setLine] = useState("");
  // A member already stored is dropped from the additions, so the token row
  // draws it once and the patch names it once.
  const added = members(line).filter((member) => !kept.includes(member));
  return {
    line,
    setLine,
    /** tokens is the list the patch carries: the stored members that survive
     * the reader's removals, followed by the ones they added. */
    tokens: [...kept, ...added],
    /** remove takes one member back from both holdings at once. Dropping it
     * from `kept` alone leaves the same name in the line free to re-enter
     * through `added`, which redraws the token and re-grants the member in the
     * patch, so a withdrawal the reader performed would be discarded while the
     * dialog answered success. Rewriting the line is harmless when the token
     * is absent from it. */
    remove: (token: string) => {
      setKept(without(kept, token));
      setLine(without(members(line), token).join(", "));
    },
  };
}
