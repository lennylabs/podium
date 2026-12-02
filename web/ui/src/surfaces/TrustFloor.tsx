// The trust floor page. It shows the tenant trust floor and the layers whose
// trust policy the floor makes invalid, from the §7.3.1 trust floor read made
// with the reader's identity. The page is read-only: an operator sets the
// floor, so the page states how and offers no control that changes it. Each
// listed layer the reader may update carries the layer panel's update dialog,
// which is where its policy is changed.
//
// Two reads back it. The trust floor read is the page's own, and the layer
// list adds what the update rule reads for each listed layer: its class, its
// stored owner, its source type, and its path, and whether --layer-path
// bootstraps it. A list that fails or is still in flight leaves the page
// without the update controls rather than failing it (§13.10).
//
// Structure comes from type, spacing, and hairlines, as on the layer panel's
// trust detail: the floor is a list of labelled values, a reason is a
// sentence with its constraint after it, and nothing here draws a box.

import { useEffect, useId, useRef, useState } from 'react';
import type { RefObject } from 'react';

import type { FloorInvalidLayer, LayerRecord, TrustFloorRead, TrustFloorSigner } from '../api';
import { listLayers, readTrustFloor } from '../api';
import { bounded, escapeControls } from '../attestation';
import { FailureStatement, TrustModeMark } from '../components/AttestationMarks';
import { Loading } from '../components/primitives';
import { errorCodesHref, tenantFloorHref } from '../docs';
import type { LayerCapabilities } from '../session';
import type { ChangePart, ReasonPart } from '../trustfloor';
import { changeInstruction, floorSetting, namesPositions, readFailure, reasonParts } from '../trustfloor';
import { useAsync } from '../useAsync';
import { mayTake, updateTarget } from './layerrights';
import { UpdateLayerForm } from './UpdateLayerForm';

/** TrustFloor is the page at #/admin/trust.
 *
 * Spec: §13.10 (Trust floor), §7.3.1 (Trust floor read) */
export function TrustFloor({
  caps,
  subject,
  readOnly,
}: {
  /** caps is what this deployment's layer endpoints admit this caller on,
   * which the update rule reads for each listed layer. */
  caps: LayerCapabilities;
  subject: string;
  /** readOnly is the §13.2.1 marker, which disables the update controls the
   * rule leaves present. */
  readOnly: boolean;
}) {
  const floor = useAsync(() => readTrustFloor(), []);
  const layers = useAsync(() => listLayers(), []);
  // The layer whose update dialog is open. The record is held as it was when
  // the dialog opened, and the dialog stands at the page's level rather than
  // inside the layer's entry: an update that meets the floor takes the layer
  // off the list when the reads reload, and a dialog inside the entry would
  // go with it, taking a rotated webhook secret it shows once.
  const [editing, setEditing] = useState<LayerRecord | null>(null);
  // Focus returns to the control that opened the dialog. Where the update
  // took that control's layer off the list, the control is gone and focus
  // would be left on the document body, so it moves to the list's heading.
  // Where the re-read after the update failed, the list is gone with the
  // floor, so focus moves to the retry the failure offers, or to the page's
  // heading where it offers none.
  const pageHeading = useRef<HTMLHeadingElement>(null);
  const listHeading = useRef<HTMLHeadingElement>(null);
  const retry = useRef<HTMLButtonElement>(null);
  const owed = useRef(false);
  useEffect(() => {
    if (editing !== null || !owed.current) {
      return;
    }
    owed.current = false;
    const held = document.activeElement;
    if (held === null || held === document.body) {
      (listHeading.current ?? retry.current ?? pageHeading.current)?.focus();
    }
  }, [editing]);
  const reload = () => {
    floor.reload();
    layers.reload();
  };
  return (
    <section className="surface trust-floor" aria-label="Trust floor">
      <h1 ref={pageHeading} tabIndex={-1}>
        Trust floor
      </h1>
      <p className="lead">
        The minimum that the trust policy of each layer of this tenant must meet, and the layers whose policy it makes
        invalid. An operator sets the floor, and this page does not change it.
      </p>
      {floor.error !== null && <ReadFailed error={floor.error} onRetry={reload} retryRef={retry} />}
      {floor.error === null && floor.value === null && <Loading label="Loading the trust floor." />}
      {floor.value !== null && (
        <div className="floor-grid">
          <FloorPart read={floor.value} />
          <InvalidLayers
            read={floor.value}
            layers={layers.value}
            caps={caps}
            subject={subject}
            readOnly={readOnly}
            heading={listHeading}
            onUpdate={setEditing}
          />
        </div>
      )}
      {editing !== null && (
        <UpdateLayerForm
          layer={editing}
          caps={caps}
          subject={subject}
          readOnly={readOnly}
          onUpdated={reload}
          onClose={() => {
            owed.current = true;
            setEditing(null);
          }}
        />
      )}
    </section>
  );
}

/** Value draws one value from the response as its own bidirectional run,
 * with each control character escaped and its length bounded, and the whole
 * value on its title where the bound cut it. */
function Value({ text, mono = true }: { text: string; mono?: boolean }) {
  const escaped = escapeControls(text);
  const shown = bounded(escaped);
  return (
    <bdi className={mono ? 'mono' : undefined} title={shown === escaped ? undefined : escaped}>
      {shown}
    </bdi>
  );
}

/** ReadFailed states a refused or failed read as a sentence and, where the
 * response carried an envelope, its code, and offers the retry where the
 * condition clears on its own. The page then shows no floor and no layer. */
function ReadFailed({
  error,
  onRetry,
  retryRef,
}: {
  error: unknown;
  onRetry: () => void;
  /** retryRef is where the page finds the retry when focus has nowhere else
   * to go. */
  retryRef: RefObject<HTMLButtonElement | null>;
}) {
  const failure = readFailure(error);
  return (
    <div className="floor-failed" role="alert" data-testid="floor-failed">
      <FailureStatement code={failure.code} href={errorCodesHref} sentence={failure.sentence} />
      {failure.retryable && (
        <button type="button" ref={retryRef} className="floor-retry" onClick={onRetry}>
          Try again
        </button>
      )}
    </div>
  );
}

/** FloorPart states the floor: its mode, its required types, and each signer
 * entry with the members it names, or that the tenant sets no floor, and how
 * the floor is changed. */
function FloorPart({ read }: { read: TrustFloorRead }) {
  const headingID = useId();
  const setting = floorSetting(read);
  return (
    <section className="floor-part" aria-labelledby={headingID} data-testid="floor-setting">
      <h2 className="label" id={headingID}>
        Floor
      </h2>
      {setting === 'none' ? (
        <p data-testid="floor-none">The tenant sets no floor.</p>
      ) : (
        <dl className="rail-facts floor-facts">
          <div className="rail-fact">
            <dt className="mono">mode</dt>
            <dd data-testid="floor-mode">
              {setting === 'mode' ? (
                <bdi>
                  <TrustModeMark mode={read.mode} />
                </bdi>
              ) : (
                'The floor sets no minimum mode.'
              )}
            </dd>
          </div>
          <div className="rail-fact">
            <dt className="mono">required types</dt>
            <dd className="mono" data-testid="floor-types">
              {read.requireTypes.length === 0 ? (
                <span className="quiet">none</span>
              ) : (
                read.requireTypes.map((type, index) => (
                  <span key={index}>
                    {index > 0 && ', '}
                    <Value text={type} />
                  </span>
                ))
              )}
            </dd>
          </div>
          {/* An entry is a list of labelled values of its own, so it stands
              under the label rather than beside it, where a second label
              column left the values a few characters a line on a phone. */}
          <div className="rail-fact floor-fact-stack">
            <dt className="mono">signers</dt>
            <dd data-testid="floor-signers">
              {read.signers.length === 0 ? (
                <span className="quiet">none listed, so the floor admits every signer</span>
              ) : (
                <ul className="floor-signers">
                  {read.signers.map((entry, index) => (
                    <li key={index} data-testid="floor-signer">
                      <SignerEntry entry={entry} />
                    </li>
                  ))}
                </ul>
              )}
            </dd>
          </div>
        </dl>
      )}
      <p className="quiet trust-note" data-testid="floor-change">
        <ChangeText parts={changeInstruction(read.source)} />{' '}
        <a href={tenantFloorHref} target="_blank" rel="noreferrer">
          How the floor is set
        </a>
      </p>
    </section>
  );
}

/** entryMembers are the members of a floor signer entry, in the order the
 * tenant floor page lists them. An entry names only some of them. */
const entryMembers: [keyof TrustFloorSigner, string][] = [
  ['issuer', 'issuer'],
  ['instance', 'instance'],
  ['source_repository_owner', 'source owner'],
  ['source_repository_owner_id', 'source owner ID'],
  ['source_repository_ref', 'source ref'],
  ['identity', 'identity'],
];

/** SignerEntry states one entry of the floor's signer list by the members it
 * names. An entry is a pattern a layer's signer matches rather than a signer,
 * so it is stated member by member rather than as a signer label. */
function SignerEntry({ entry }: { entry: TrustFloorSigner }) {
  return (
    <dl className="floor-signer-facts">
      {entryMembers
        .filter(([member]) => typeof entry[member] === 'string' && entry[member] !== '')
        .map(([member, label]) => (
          <div className="rail-fact" key={member}>
            <dt className="mono">{label}</dt>
            <dd>
              <Value text={entry[member] ?? ''} />
            </dd>
          </div>
        ))}
    </dl>
  );
}

function ChangeText({ parts }: { parts: ChangePart[] }) {
  return (
    <>
      {parts.map((part, index) =>
        typeof part === 'string' ? (
          <span key={index}>{part}</span>
        ) : (
          <code key={index}>{part.code}</code>
        ),
      )}
    </>
  );
}

/** InvalidLayers lists each layer of layers_invalid_under_floor in the order
 * of the response, with every reason, and states that the floor makes no
 * layer's policy invalid where the list is empty. */
function InvalidLayers({
  read,
  layers,
  caps,
  subject,
  readOnly,
  heading,
  onUpdate,
}: {
  read: TrustFloorRead;
  /** layers is the layer list, or null while it is in flight or where it
   * failed, which leaves every entry without its update control. */
  layers: LayerRecord[] | null;
  caps: LayerCapabilities;
  subject: string;
  readOnly: boolean;
  heading: RefObject<HTMLHeadingElement | null>;
  onUpdate: (layer: LayerRecord) => void;
}) {
  const headingID = useId();
  const byID = new Map((layers ?? []).map((layer) => [layer.id, layer]));
  return (
    <section className="floor-part" aria-labelledby={headingID} data-testid="floor-invalid">
      <h2 className="label" id={headingID} ref={heading} tabIndex={-1}>
        Layers the floor makes invalid
      </h2>
      {read.invalidLayers.length === 0 ? (
        <p data-testid="floor-no-layers">The floor makes no layer&apos;s policy invalid.</p>
      ) : (
        <ul className="floor-layers" aria-labelledby={headingID}>
          {read.invalidLayers.map((entry, index) => (
            <InvalidLayer
              key={`${String(index)}:${entry.id}`}
              entry={entry}
              floorMode={read.mode}
              record={byID.get(entry.id)}
              caps={caps}
              subject={subject}
              readOnly={readOnly}
              onUpdate={onUpdate}
            />
          ))}
        </ul>
      )}
      {namesPositions(read) && (
        <p className="quiet trust-note">
          Requirements and signers are numbered from zero, as <code>podium layer show</code> numbers them.
        </p>
      )}
    </section>
  );
}

/** InvalidLayer is one listed layer: its ID, each reason as a sentence
 * followed by its constraint, and how its policy is changed. A declared
 * layer's policy is changed in registry.yaml, so it carries the statement and
 * no control. Any other layer carries the update control where the layer
 * panel would render its update control, which the rule reads from the layer
 * list, so a layer the list does not return carries none. */
function InvalidLayer({
  entry,
  floorMode,
  record,
  caps,
  subject,
  readOnly,
  onUpdate,
}: {
  entry: FloorInvalidLayer;
  floorMode: string;
  record: LayerRecord | undefined;
  caps: LayerCapabilities;
  subject: string;
  readOnly: boolean;
  onUpdate: (layer: LayerRecord) => void;
}) {
  const updatable = !entry.declared && record !== undefined && mayTake('update', updateTarget(record), caps, subject);
  const bootstrapped = (record?.visibility_source ?? '') !== '';
  return (
    <li className="floor-layer" data-testid="floor-layer">
      <p className="floor-layer-id">
        <Value text={entry.id} />
      </p>
      <ul className="floor-reasons" aria-label={`Reasons for ${escapeControls(entry.id)}`}>
        {entry.reasons.map((reason, index) => (
          <li key={index} data-testid="floor-reason">
            <span className="floor-sentence">
              <ReasonText parts={reasonParts(reason, floorMode)} />
            </span>{' '}
            <span className="floor-constraint" data-testid="floor-constraint">
              <Value text={reason.constraint} />
            </span>
          </li>
        ))}
      </ul>
      {entry.declared && (
        <p className="quiet trust-note" data-testid="floor-declared">
          Declared in <code>registry.yaml</code>. Its policy is changed in its declaration there, which the registry
          applies at its next start.
        </p>
      )}
      {bootstrapped && (
        <p className="quiet trust-note" data-testid="floor-bootstrap">
          Where <code>PODIUM_LAYER_TRUST_REQUIREMENTS_FILE</code> is set, each start gives this layer the{' '}
          <code>trust_requirements</code> of that file again, so an update of its requirements lasts until the next
          start. Make a durable change in that file.
        </p>
      )}
      {updatable && (
        <p className="floor-action">
          <button
            type="button"
            className="floor-update"
            aria-label={`Update policy of ${escapeControls(entry.id)}`}
            disabled={readOnly}
            title={readOnly ? 'The registry is read-only.' : undefined}
            onClick={() => {
              onUpdate(record);
            }}
          >
            Update policy
          </button>
        </p>
      )}
    </li>
  );
}

function ReasonText({ parts }: { parts: ReasonPart[] }) {
  return (
    <>
      {parts.map((part, index) =>
        typeof part === 'string' ? <span key={index}>{part}</span> : <Value key={index} text={part.value} />,
      )}
    </>
  );
}
