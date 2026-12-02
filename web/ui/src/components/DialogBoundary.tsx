// An error boundary for a dialog. A render error inside a dialog would
// otherwise unmount the whole page, which leaves a blank screen until a
// reload and discards whatever the reader had open behind the dialog. The
// boundary confines the failure to the dialog: it replaces the dialog's
// content with a statement of the failure and a control that closes it, and
// the panel underneath keeps its state.

import type { ErrorInfo, ReactNode } from 'react';
import { Component } from 'react';

import { escapeControls } from '../attestation';
import { Modal } from './primitives';

interface Props {
  /** title names the dialog in the fallback. */
  title: string;
  onClose: () => void;
  children: ReactNode;
}

interface State {
  error: Error | null;
}

/**
 * DialogBoundary catches a render error of the dialog it wraps and draws, in
 * its place, a dialog that states the failure and closes. React offers no
 * hook for this, so it is a class component.
 */
export class DialogBoundary extends Component<Props, State> {
  state: State = { error: null };

  static getDerivedStateFromError(error: unknown): State {
    return { error: error instanceof Error ? error : new Error(String(error)) };
  }

  componentDidCatch(error: Error, info: ErrorInfo): void {
    // The failure is the page's own, so it is reported where a developer
    // looks for one; the reader gets the statement below.
    console.error('dialog render failed', error, info.componentStack);
  }

  render(): ReactNode {
    const { error } = this.state;
    if (error === null) {
      return this.props.children;
    }
    return (
      <Modal title={this.props.title} onClose={this.props.onClose}>
        <div className="modal-body" data-testid="dialog-failure">
          {/* The error can follow a request the dialog already sent, so the
              statement says nothing about whether one reached the registry
              and sends the reader to the layer's state instead. */}
          <p className="attest-fail">
            This dialog stopped because of an error in the page. Check the layer&apos;s current state before trying
            again.
          </p>
          <p className="quiet mono">{escapeControls(`${error.name}: ${error.message}`)}</p>
        </div>
        <div className="modal-foot">
          <button type="button" className="button primary" onClick={this.props.onClose}>
            Close
          </button>
        </div>
      </Modal>
    );
  }
}
