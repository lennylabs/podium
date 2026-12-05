// The Trust section of the layer register and update dialogs (§13.10). It
// sets the §4.7.11 trust policy: the mode as a choice of three, the required
// types as checkboxes, and the requirements as the text of a requirements
// file, pasted or read from a local file. The dialog that holds it decides
// whether it is drawn, from the layer write rule, and builds the request from
// what useTrustPolicy reports.
//
// The registry offers no validation-only call, so the section states two
// kinds of answer in one place under the requirements text: the refusal of a
// rule the policy settles alone, which it applies as the registry does
// (./trustpolicy), and the registry's own refusal of the request, which is
// the authority on every rule. Both hold the dialog's submit.
//
// The GitHub preset stays in the CLI: it reads the repository's record from
// the GitHub API with the operator's credentials, which the browser does not
// hold.

import type { ChangeEvent } from 'react';
import { useCallback, useEffect, useId, useMemo, useRef, useState } from 'react';

import type { TrustRequirement } from '../api';
import { escapeControls } from '../attestation';
import { defaultModeNote, FailureStatement } from '../components/AttestationMarks';
import { newTabNote } from '../components/primitives';
import { requirementsFileHref, trustPolicyRefusalHref } from '../docs';
import { firstClassTypes } from './SearchSurface';
import {
  deriveSourceBinding,
  isTrustRefusal,
  parseRequirements,
  policyEqual,
  policyRefusal,
  refusalSentence,
  requirementsEqual,
  requirementsFileText,
  sameTypes,
  signerCount,
  trustModes,
} from './trustpolicy';

/** StoredPolicy is the trust policy a layer stores, as the layer object
 * reports it. A registration starts from no policy. */
export interface StoredPolicy {
  mode: string;
  requirements: TrustRequirement[];
  types: string[];
  layerRoot?: string;
}

/** LayerSource is what the registry derives a signer's source binding from:
 * the stored source type and repository, which an update never changes. */
export interface LayerSource {
  sourceType: string;
  repo?: string;
}

/** TrustAnswer is what the section states under the requirements text. */
type TrustAnswer =
  | { kind: 'empty' }
  | { kind: 'valid'; requirements: number; signers: number }
  | { kind: 'refused'; sentence: string; code: string };

/** Cycle is whether saving the update requests an ingest cycle: `yes` where
 * the policy changes as the registry compares it, `no` where the patch
 * carries no trust member, and `unknown` where the patch carries requirements
 * the section cannot derive the binding of. */
export type Cycle = 'yes' | 'no' | 'unknown';

/** TrustPolicy is the section's state and what the dialog reads from it. */
export interface TrustPolicy {
  mode: string;
  types: string[];
  text: string;
  choices: string[];
  answer: TrustAnswer;
  /** notice states that the section was reset to a policy the registry
   * reported after the reader began, which the reader has to know before
   * making the change again. */
  notice: string | null;
  /** invalid holds the dialog's submit: the text breaks a rule, or the
   * registry refused the policy and the reader has not changed it since. */
  invalid: boolean;
  /** cycle decides the update control's label (§4.7.11). */
  cycle: Cycle;
  /** opened is the policy the section was opened or last reset on, which the
   * update's expectation and the outcome read. */
  opened: StoredPolicy;
  setMode: (mode: string) => void;
  setType: (type: string, on: boolean) => void;
  /** setAllTypes checks every type choice, or unchecks every one. */
  setAllTypes: (on: boolean) => void;
  setText: (text: string) => void;
  /** refuse takes a refused write and reports whether it was a trust policy
   * refusal, which the section then states. */
  refuse: (err: unknown) => boolean;
  /** adopt takes the policy a fresh read of the layer reports. A policy
   * other than the one the section opened on resets the section to it, and
   * so does every read after a raced refusal, with a notice where the reader
   * had already begun or was refused. */
  adopt: (fresh: StoredPolicy, raced: boolean) => void;
  /** registration returns the trust members of a registration. */
  registration: () => Pick<PolicyMembers, 'trust_mode' | 'trust_requirements' | 'trust_require_types'>;
  /** patch returns the trust members of an update: only those the reader
   * changed, because a patch that carries one is checked against the tenant
   * trust floor (§7.3.1). */
  patch: () => PolicyMembers;
}

interface PolicyMembers {
  trust_mode?: string;
  trust_requirements?: TrustRequirement[];
  trust_require_types?: string[];
  expected_trust_requirements?: TrustRequirement[];
}

/** storedPolicy reads the policy members of a layer object. */
export function storedPolicy(layer: {
  trust_mode?: string;
  trust_requirements?: TrustRequirement[] | null;
  trust_require_types?: string[] | null;
  trust_layer_root?: string;
}): StoredPolicy {
  return {
    mode: layer.trust_mode ?? '',
    requirements: layer.trust_requirements ?? [],
    types: layer.trust_require_types ?? [],
    layerRoot: layer.trust_layer_root ?? '',
  };
}

/** policyChanged reports whether a layer the registry returned holds another
 * policy than the one the section opened on, which is what the registry
 * compares before it requests an ingest cycle. */
export function policyChanged(opened: StoredPolicy, returned: StoredPolicy): boolean {
  return !policyEqual(opened, returned);
}

const noPolicy: StoredPolicy = { mode: '', requirements: [], types: [] };

/** resetNotice is the notice of a section reset to the registry's policy. */
const resetNotice =
  'The trust policy of this layer changed since the dialog read it. The section now shows the stored policy; make the change again.';

interface SectionState {
  opened: StoredPolicy;
  mode: string;
  types: string[];
  text: string;
  refusal: { message: string; code: string } | null;
  notice: string | null;
  edited: boolean;
}

function stateOf(policy: StoredPolicy, notice: string | null): SectionState {
  return {
    opened: policy,
    mode: policy.mode,
    types: policy.types,
    text: requirementsFileText(policy.requirements),
    refusal: null,
    notice,
    edited: false,
  };
}

/**
 * useTrustPolicy holds the section's state for a dialog. `stored` is the
 * layer's policy on an update and null on a registration, and `source` is
 * the layer's source on an update. On an update the policy is checked only
 * where the patch would carry a trust member, as the registry checks it: a
 * stored policy that a later configuration made invalid does not hold an
 * update of another member.
 *
 * The parse and the rules run once per text and policy, so a keystroke in
 * another field of the dialog does not read the requirements again.
 *
 * Spec: §13.10, §7.3.1 (Layer trust policy), §4.7.11 (Derived source binding)
 */
export function useTrustPolicy(stored: StoredPolicy | null, source?: LayerSource): TrustPolicy {
  const [state, setState] = useState<SectionState>(() => stateOf(stored ?? noPolicy, null));
  const { opened, mode, types, text, refusal } = state;
  const update = stored !== null;
  const sourceType = source?.sourceType ?? '';
  const repo = source?.repo;

  const parsed = useMemo(() => parseRequirements(text), [text]);
  const choices = useMemo(
    () => [...firstClassTypes, ...opened.types.filter((t) => !firstClassTypes.includes(t))],
    [opened.types],
  );
  const modeChanged = mode !== opened.mode;
  const typesChanged = !sameTypes(types, opened.types);
  // The registry derives the source binding before it compares, so a
  // hand-written file that derives to the stored requirements is no change.
  // Where the layer object carries no repository the derivation is unknown,
  // and a requirement list that differs as written is sent and named neither
  // way.
  const requirements = useMemo(() => {
    if (!parsed.ok) {
      return { changed: false, known: true };
    }
    const derived = update ? deriveSourceBinding(sourceType, repo, parsed.requirements) : parsed.requirements;
    return {
      changed: !requirementsEqual(derived ?? parsed.requirements, opened.requirements),
      known: derived !== null,
    };
  }, [parsed, update, sourceType, repo, opened.requirements]);
  const changed = modeChanged || typesChanged || requirements.changed;
  let cycle: Cycle = 'no';
  if (modeChanged || typesChanged || (requirements.changed && requirements.known)) {
    cycle = 'yes';
  } else if (requirements.changed) {
    cycle = 'unknown';
  }
  // A registration is checked whatever it carries, and an update only where
  // its patch carries a trust member; a text that does not parse is a change
  // the reader made, which the patch cannot carry.
  const checked = !update || changed || !parsed.ok;
  const broken = useMemo(
    () => (parsed.ok && checked ? policyRefusal({ mode, requirements: parsed.requirements, types }) : null),
    [parsed, checked, mode, types],
  );

  // A text that is no requirements file never reaches the registry, which
  // reads the requirements the dialog sends rather than the file, so its
  // sentence carries no code, as `podium layer update` exits 1 with none for
  // a file it cannot read. A policy rule is one the registry answers with
  // registry.invalid_argument, and the sentence carries that code.
  let answer: TrustAnswer;
  if (!parsed.ok) {
    answer = { kind: 'refused', sentence: parsed.message, code: '' };
  } else if (broken !== null) {
    answer = { kind: 'refused', sentence: refusalSentence(broken), code: 'registry.invalid_argument' };
  } else if (refusal !== null) {
    answer = { kind: 'refused', sentence: refusalSentence(refusal.message), code: refusal.code };
  } else if (parsed.requirements.length > 0) {
    answer = { kind: 'valid', requirements: parsed.requirements.length, signers: signerCount(parsed.requirements) };
  } else {
    answer = { kind: 'empty' };
  }

  const sent = parsed.ok ? parsed.requirements : [];
  // A type list is sent in the order the checkboxes draw it, which the
  // registry stores as sent.
  const typeList = choices.filter((t) => types.includes(t));
  const edit = (change: Partial<SectionState>) => {
    setState((prev) => ({ ...prev, ...change, refusal: null, notice: null, edited: true }));
  };
  const adopt = useCallback((fresh: StoredPolicy, raced: boolean) => {
    setState((prev) => {
      if (!raced && policyEqual(fresh, prev.opened)) {
        return prev;
      }
      return stateOf(fresh, raced || prev.edited ? resetNotice : null);
    });
  }, []);
  return {
    mode,
    types,
    text,
    choices,
    answer,
    notice: state.notice,
    invalid: answer.kind === 'refused',
    cycle,
    opened,
    setMode: (next) => {
      edit({ mode: next });
    },
    setType: (type, on) => {
      edit({ types: on ? [...types.filter((t) => t !== type), type] : types.filter((t) => t !== type) });
    },
    setAllTypes: (on) => {
      edit({ types: on ? [...choices] : [] });
    },
    setText: (next) => {
      edit({ text: next });
    },
    refuse: (err) => {
      if (!isTrustRefusal(err)) {
        return false;
      }
      setState((prev) => ({ ...prev, refusal: { message: err.message, code: err.label } }));
      return true;
    },
    adopt,
    registration: () => ({
      trust_mode: mode === '' ? undefined : mode,
      trust_requirements: sent.length > 0 ? sent : undefined,
      trust_require_types: typeList.length > 0 ? typeList : undefined,
    }),
    patch: () => {
      const out: PolicyMembers = {};
      if (modeChanged) {
        out.trust_mode = mode;
      }
      if (typesChanged) {
        out.trust_require_types = typeList;
      }
      if (requirements.changed) {
        out.trust_requirements = sent;
        out.expected_trust_requirements = opened.requirements;
      }
      return out;
    },
  };
}

/**
 * TrustPolicySection draws the section. The mode and the types are native
 * radio buttons and checkboxes in labelled groups, so the browser's own
 * keyboard handling applies: one Tab stop for the modes, with the arrows
 * moving the choice. The file control is a native file input kept in the Tab
 * order behind its label, which reads as a link.
 *
 * Spec: §13.10
 */
export function TrustPolicySection({ policy }: { policy: TrustPolicy }) {
  const modeName = useId();
  const textID = useId();
  const answerID = useId();
  const uploadID = useId();
  const [uploadProblem, setUploadProblem] = useState<string | null>(null);

  const upload = (event: ChangeEvent<HTMLInputElement>) => {
    const file = event.target.files?.[0];
    // The same file chosen twice raises no change event unless the value is
    // cleared, and a reader who edited the text and chose the file again
    // expects it back.
    event.target.value = '';
    if (file === undefined) {
      return;
    }
    if (file.size > maxUploadBytes) {
      setUploadProblem('The chosen file is larger than 1 MiB, so it is not read. A requirements file is a few kilobytes.');
      return;
    }
    readText(file).then(
      (content) => {
        setUploadProblem(null);
        policy.setText(content);
      },
      () => {
        setUploadProblem('The chosen file cannot be read.');
      },
    );
  };

  return (
    <fieldset className="field trust-policy" data-testid="trust-section">
      <legend className="label">Trust</legend>
      <fieldset className="trust-group">
        <legend className="trust-group-label">Trust mode</legend>
        <div className="trust-modes">
          {/* The mode alone names each choice, and its line of help
              describes it, so a screen reader announces the help once rather
              than as part of the name. */}
          {trustModes.map(({ mode, help }) => {
            const inputID = `${modeName}-${mode}`;
            const helpID = `${inputID}-help`;
            return (
              <div key={mode} className="trust-mode-choice">
                {/* The radio sits inside its label, which centres it on the
                    mode's line, and the label takes the row's baseline from
                    the mode, so the help beside it stays on the same line
                    and the radio stays on the first line where the help
                    wraps. */}
                <label className="trust-mode-label" htmlFor={inputID}>
                  <input
                    id={inputID}
                    type="radio"
                    name={modeName}
                    value={mode}
                    checked={policy.mode === mode}
                    aria-describedby={helpID}
                    onChange={() => {
                      policy.setMode(mode);
                    }}
                  />
                  <span className="mono">{mode}</span>
                </label>
                <span className="quiet" id={helpID}>
                  {help}
                </span>
              </div>
            );
          })}
        </div>
        {policy.mode === '' && (
          <p className="quiet field-note" data-testid="trust-mode-default">
            {defaultModeNote}
          </p>
        )}
      </fieldset>
      <fieldset className="trust-group">
        <legend className="trust-group-label">Required types</legend>
        <div className="trust-types">
          <AllTypes policy={policy} />
          {policy.choices.map((type) => (
            <label key={type} className="trust-type-choice">
              <input
                type="checkbox"
                checked={policy.types.includes(type)}
                onChange={(event) => {
                  policy.setType(type, event.target.checked);
                }}
              />
              <span className="mono">{escapeControls(type)}</span>
            </label>
          ))}
        </div>
      </fieldset>
      <div className="trust-group">
        <div className="trust-group-head">
          <label className="trust-group-label" htmlFor={textID}>
            Requirements
          </label>
          {/* The format of the text is documented rather than restated here,
              so the mark opens the section that states it. It is a link
              rather than a tip, because the format is a table and an example
              the field has no room for, and it draws the ⓘ the Usage page's
              tips draw, so one mark reads the same on every surface. The
              link opens a new tab, which its name says, because a reader
              moved out of the dialog loses what they typed in it.
              Spec: §13.10 (Layer panel) */}
          <a
            className="info-link info-tip-button"
            href={requirementsFileHref}
            target="_blank"
            rel="noreferrer"
            title="Requirements file format"
          >
            <span aria-hidden="true">ⓘ</span>
            <span className="assistive-only">Requirements file format {newTabNote}</span>
          </a>
        </div>
        <textarea
          id={textID}
          className="trust-requirements mono"
          rows={7}
          spellCheck={false}
          autoComplete="off"
          value={policy.text}
          aria-invalid={policy.invalid || undefined}
          aria-describedby={answerID}
          placeholder='{"trust_requirements": [{"signers": [{"issuer": "…", "identity": "…"}]}]}'
          onChange={(event) => {
            setUploadProblem(null);
            policy.setText(event.target.value);
          }}
        />
        <div className="trust-answer-row">
          <div id={answerID} className="trust-answer" role="status" aria-live="polite" data-testid="trust-answer">
            {policy.notice !== null && (
              <p className="trust-notice" data-testid="trust-notice">
                {policy.notice}
              </p>
            )}
            <TrustAnswerLine answer={policy.answer} />
            {uploadProblem !== null && <p className="attest-fail">{uploadProblem}</p>}
          </div>
          <label className="trust-upload" htmlFor={uploadID}>
            <input
              id={uploadID}
              type="file"
              accept=".json,application/json"
              data-testid="trust-upload"
              onChange={upload}
            />
            Upload a file
          </label>
        </div>
      </div>
    </fieldset>
  );
}

/** AllTypes is the checkbox ahead of the type choices. It is checked where
 * every choice is checked, mixed where some are, and clear where none are,
 * and a press checks every choice, or clears every choice where all are
 * checked. The mixed state is the `indeterminate` property, which a
 * checkbox exposes to assistive technology as `aria-checked="mixed"` and
 * which no attribute sets, so an effect sets it after each render. The box
 * is no type: the list the dialog sends is the checked type choices, in the
 * order they draw, whichever control checked them.
 *
 * Spec: §13.10 (Layer panel) */
function AllTypes({ policy }: { policy: TrustPolicy }) {
  const box = useRef<HTMLInputElement>(null);
  const checked = policy.choices.filter((type) => policy.types.includes(type)).length;
  const all = checked > 0 && checked === policy.choices.length;
  const some = checked > 0 && !all;
  useEffect(() => {
    if (box.current !== null) {
      box.current.indeterminate = some;
    }
  }, [some]);
  return (
    <label className="trust-type-choice trust-type-all">
      <input
        ref={box}
        type="checkbox"
        checked={all}
        data-testid="trust-types-all"
        onChange={() => {
          policy.setAllTypes(!all);
        }}
      />
      <span>All</span>
    </label>
  );
}

/** TrustAnswerLine states the section's answer: a refusal as a sentence with
 * its code under it, linked to the troubleshooting page; a valid policy with
 * its counts and the rules the registry applies on save; or no requirement. */
function TrustAnswerLine({ answer }: { answer: TrustAnswer }) {
  switch (answer.kind) {
    case 'refused':
      return (
        <FailureStatement code={answer.code} href={trustPolicyRefusalHref} sentence={escapeControls(answer.sentence)} />
      );
    case 'valid':
      return (
        <>
          <p className="attest-ok">
            Valid. {plural(answer.requirements, 'requirement')}, {plural(answer.signers, 'signer')}.
          </p>
          <p className="quiet trust-note">
            The registry checks the signers&rsquo; instances, keys, and bindings and the tenant trust floor on save.
          </p>
        </>
      );
    case 'empty':
      return <p className="quiet trust-note">No requirement.</p>;
  }
}

/** maxUploadBytes bounds a chosen requirements file. A requirements file of
 * several requirements is a few kilobytes, and a larger file would stall the
 * dialog's parse. The bound sits well under the registry's request body
 * limit, PODIUM_REQUEST_MAX_BODY_BYTES, whose default is 4 MiB, so a file
 * the dialog accepts leaves room for the rest of the layer request at that
 * default. */
const maxUploadBytes = 1 << 20;

/** readText reads a chosen file as UTF-8 text through FileReader, which
 * every browser the UI serves carries. */
function readText(file: Blob): Promise<string> {
  return new Promise((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () => {
      resolve(typeof reader.result === 'string' ? reader.result : '');
    };
    reader.onerror = () => {
      reject(reader.error ?? new Error('the file cannot be read'));
    };
    reader.readAsText(file);
  });
}

function plural(n: number, noun: string): string {
  return `${n} ${noun}${n === 1 ? '' : 's'}`;
}
