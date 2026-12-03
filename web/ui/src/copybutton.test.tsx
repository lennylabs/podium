// The copy control's report. A press reports "Copied" or "Not copied" beside
// the control and in a live region, and the report returns to rest a short
// interval after the press, so a standing report never reads as a property of
// the value. The cases drive the control with fake timers, because the
// interval is what they pin.
//
// Spec: §13.10

import { act, cleanup, fireEvent, render, screen } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { CopyButton, copyReportMs } from './components/primitives';

import './index.css';

/** installClipboard installs a clipboard whose writes resolve, or one that
 * refuses every write, and returns what it was handed. */
function installClipboard(refuse = false): string[] {
  const written: string[] = [];
  Object.defineProperty(navigator, 'clipboard', {
    configurable: true,
    value: {
      writeText: (value: string) => {
        written.push(value);
        return refuse ? Promise.reject(new Error('denied')) : Promise.resolve();
      },
    },
  });
  return written;
}

/** press clicks the control and lets the clipboard's answer commit. */
async function press(): Promise<void> {
  await act(async () => {
    fireEvent.click(screen.getByRole('button', { name: 'Copy Content hash' }));
    await Promise.resolve();
  });
}

function advance(ms: number): void {
  act(() => {
    vi.advanceTimersByTime(ms);
  });
}

function copied(): boolean {
  return screen.getByText('Copied').hasAttribute('data-copied');
}

function failed(): boolean {
  return screen.getByText('Not copied').hasAttribute('data-failed');
}

function announced(): string {
  return screen.getByTestId('copy-announcement').textContent ?? '';
}

beforeEach(() => {
  vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] });
});

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  delete (navigator as unknown as { clipboard?: unknown }).clipboard;
});

describe('the copy report', () => {
  it('returns to rest about two seconds after a press that copied', async () => {
    const written = installClipboard();
    render(<CopyButton value="sha256:abc" subject="Content hash" />);
    await press();
    expect(written).toEqual(['sha256:abc']);
    expect(copied()).toBe(true);
    expect(announced()).toBe('Content hash copied to clipboard.');
    expect(copyReportMs).toBe(2000);
    advance(copyReportMs - 1);
    expect(copied()).toBe(true);
    advance(1);
    expect(copied()).toBe(false);
    expect(announced()).toBe('');
  });

  // A failure asks the reader to select and copy the value by hand, so it
  // stands until the next press or until the control loses focus.
  it('keeps a failure that reached no clipboard until the control loses focus', async () => {
    render(<CopyButton value="sha256:abc" subject="Content hash" />);
    await press();
    expect(failed()).toBe(true);
    advance(copyReportMs * 5);
    expect(failed()).toBe(true);
    expect(announced()).toContain('select the value on the page and copy it yourself');
    fireEvent.blur(screen.getByRole('button', { name: 'Copy Content hash' }));
    expect(failed()).toBe(false);
    expect(announced()).toBe('');
  });

  it('keeps a failure the clipboard refused until the next press', async () => {
    const written = installClipboard(true);
    render(<CopyButton value="sha256:abc" subject="Content hash" />);
    await press();
    expect(failed()).toBe(true);
    advance(copyReportMs * 5);
    expect(failed()).toBe(true);
    installClipboard();
    await press();
    expect(failed()).toBe(false);
    expect(copied()).toBe(true);
    expect(written).toEqual(['sha256:abc']);
  });

  // A screen reader announces a change of the live region, so each press
  // writes its report into a new node, and a second press with the same
  // outcome is announced again.
  it('announces a second press with the same outcome again', async () => {
    render(<CopyButton value="sha256:abc" subject="Content hash" />);
    await press();
    const region = screen.getByTestId('copy-announcement');
    const added: string[] = [];
    const observer = new MutationObserver((records) => {
      for (const record of records) {
        for (const node of Array.from(record.addedNodes)) {
          added.push(node.textContent ?? '');
        }
      }
    });
    observer.observe(region, { childList: true, subtree: true, characterData: true });
    await press();
    await act(async () => {
      await Promise.resolve();
    });
    observer.disconnect();
    expect(added).toContain(
      'Content hash was not copied. The clipboard was not reachable, so select the value on the page and copy it yourself.',
    );
  });

  it('restarts the interval when the control is pressed again', async () => {
    installClipboard();
    render(<CopyButton value="sha256:abc" subject="Content hash" />);
    await press();
    advance(1500);
    await press();
    expect(copied()).toBe(true);
    advance(1500);
    // The first press's interval has passed, and the report still answers
    // the second press.
    expect(copied()).toBe(true);
    advance(500);
    expect(copied()).toBe(false);
  });

  it('reports a copy in the ok tone', () => {
    render(<CopyButton value="sha256:abc" subject="Content hash" />);
    const confirmation = screen.getByText('Copied');
    expect(confirmation.classList.contains('quiet')).toBe(false);
    expect(getComputedStyle(confirmation).color).toBe('var(--ok-ink)');
  });

  it('keeps the place of both reports while at rest', async () => {
    installClipboard();
    render(<CopyButton value="sha256:abc" subject="Content hash" />);
    await press();
    advance(copyReportMs);
    // Both reports are still on the page, hidden rather than removed, so the
    // row keeps the width it reserved.
    expect(screen.getByText('Copied').classList.contains('copy-confirmation')).toBe(true);
    expect(screen.getByText('Not copied').classList.contains('copy-failure')).toBe(true);
  });

  it('clears its timer when it unmounts', async () => {
    installClipboard();
    const { unmount } = render(<CopyButton value="sha256:abc" subject="Content hash" />);
    await press();
    expect(vi.getTimerCount()).toBe(1);
    unmount();
    expect(vi.getTimerCount()).toBe(0);
  });
});
