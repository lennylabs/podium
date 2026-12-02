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
import { useId, useState } from 'react';

import type { TrustRequirement } from '../api';
import { escapeControls } from '../attestation';
import { defaultModeNote, FailureStatement } from '../components/AttestationMarks';
import { trustPolicyRefusalHref } from '../docs';
import { firstClassTypes } from './SearchSurface';
import type { PolicyDraft } from './trustpolicy';
import {
  isTrustRefusal,
  parseRequirements,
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
}

/** TrustAnswer is what the section states under the requirements text. */
type TrustAnswer =
  | { kind: 'empty' }
  | { kind: 'valid'; requirements: number; signers: number }
  | { kind: 'refused'; sentence: string; code: string };

/** TrustPolicy is the section's state and what the dialog reads from it. */
export interface TrustPolicy {
  mode: string;
  types: string[];
  text: string;
  choices: string[];
  answer: TrustAnswer;
  /** invalid holds the dialog's submit: the text breaks a rule, or the
   * registry refused the policy and the reader has not changed it since. */
  invalid: boolean;
  /** changed reports whether the policy differs from the stored one, which
   * on an update requests an ingest cycle (§4.7.11). */
  changed: boolean;
  setMode: (mode: string) => void;
  setType: (type: string, on: boolean) => void;
  setText: (text: string) => void;
  /** refuse takes a refused write and reports whether it was a trust policy
   * refusal, which the section then states. */
  refuse: (err: unknown) => boolean;
  /** clearRefusal drops the registry's refusal, for a dialog whose other
   * fields the policy reads, such as the repository a binding derives from. */
  clearRefusal: () => void;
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
}): StoredPolicy {
  return {
    mode: layer.trust_mode ?? '',
    requirements: layer.trust_requirements ?? [],
    types: layer.trust_require_types ?? [],
  };
}

const noPolicy: StoredPolicy = { mode: '', requirements: [], types: [] };

/**
 * useTrustPolicy holds the section's state for a dialog. `stored` is the
 * layer's policy on an update and null on a registration. On an update the
 * policy is checked only where the patch would carry a trust member, as the
 * registry checks it: a stored policy that a later configuration made
 * invalid does not hold an update of another member.
 *
 * Spec: §13.10, §7.3.1 (Layer trust policy)
 */
export function useTrustPolicy(stored: StoredPolicy | null): TrustPolicy {
  const base = stored ?? noPolicy;
  const [mode, setModeState] = useState(base.mode);
  const [types, setTypes] = useState<string[]>(base.types);
  const [text, setTextState] = useState(() => requirementsFileText(base.requirements));
  const [refusal, setRefusal] = useState<{ message: string; code: string } | null>(null);

  const choices = [...firstClassTypes, ...base.types.filter((t) => !firstClassTypes.includes(t))];
  const parsed = parseRequirements(text);
  const modeChanged = mode !== base.mode;
  const typesChanged = !sameTypes(types, base.types);
  const requirementsChanged = parsed.ok && !requirementsEqual(parsed.requirements, base.requirements);
  const changed = modeChanged || typesChanged || requirementsChanged;
  // A registration is checked whatever it carries, and an update only where
  // its patch carries a trust member; a text that does not parse is a change
  // the reader made, which the patch cannot carry.
  const checked = stored === null || changed || !parsed.ok;

  // A text that is no requirements file never reaches the registry, which
  // reads the requirements the dialog sends rather than the file, so its
  // sentence carries no code, as `podium layer update` exits 1 with none for
  // a file it cannot read. A policy rule is one the registry answers with
  // registry.invalid_argument, and the sentence carries that code.
  let answer: TrustAnswer;
  if (!parsed.ok) {
    answer = { kind: 'refused', sentence: parsed.message, code: '' };
  } else {
    const draft: PolicyDraft = { mode, requirements: parsed.requirements, types };
    const broken = checked ? policyRefusal(draft) : null;
    if (broken !== null) {
      answer = { kind: 'refused', sentence: refusalSentence(broken), code: 'registry.invalid_argument' };
    } else if (refusal !== null) {
      answer = { kind: 'refused', sentence: refusalSentence(refusal.message), code: refusal.code };
    } else if (parsed.requirements.length > 0) {
      answer = { kind: 'valid', requirements: parsed.requirements.length, signers: signerCount(parsed.requirements) };
    } else {
      answer = { kind: 'empty' };
    }
  }

  const requirements = parsed.ok ? parsed.requirements : [];
  // A type list is sent in the order the checkboxes draw it, which the
  // registry stores as sent.
  const typeList = choices.filter((t) => types.includes(t));
  return {
    mode,
    types,
    text,
    choices,
    answer,
    invalid: answer.kind === 'refused',
    changed,
    setMode: (next) => {
      setRefusal(null);
      setModeState(next);
    },
    setType: (type, on) => {
      setRefusal(null);
      setTypes((current) => (on ? [...current.filter((t) => t !== type), type] : current.filter((t) => t !== type)));
    },
    setText: (next) => {
      setRefusal(null);
      setTextState(next);
    },
    refuse: (err) => {
      if (!isTrustRefusal(err)) {
        return false;
      }
      setRefusal({ message: err.message, code: err.label });
      return true;
    },
    clearRefusal: () => {
      setRefusal(null);
    },
    registration: () => ({
      trust_mode: mode === '' ? undefined : mode,
      trust_requirements: requirements.length > 0 ? requirements : undefined,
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
      if (requirementsChanged) {
        out.trust_requirements = requirements;
        out.expected_trust_requirements = base.requirements;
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
  const [unreadable, setUnreadable] = useState(false);

  const upload = (event: ChangeEvent<HTMLInputElement>) => {
    const file = event.target.files?.[0];
    // The same file chosen twice raises no change event unless the value is
    // cleared, and a reader who edited the text and chose the file again
    // expects it back.
    event.target.value = '';
    if (file === undefined) {
      return;
    }
    readText(file).then(
      (content) => {
        setUnreadable(false);
        policy.setText(content);
      },
      () => {
        setUnreadable(true);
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
                <label className="mono" htmlFor={inputID}>
                  {mode}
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
        <label className="trust-group-label" htmlFor={textID}>
          Requirements
        </label>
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
            setUnreadable(false);
            policy.setText(event.target.value);
          }}
        />
        <div className="trust-answer-row">
          <div id={answerID} className="trust-answer" role="status" aria-live="polite" data-testid="trust-answer">
            <TrustAnswerLine answer={policy.answer} />
            {unreadable && <p className="attest-fail">The chosen file cannot be read.</p>}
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
