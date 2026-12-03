// A control that explains itself in a tooltip. The browser's own title
// appears after a delay, never opens from the keyboard or on a touch screen,
// cannot be styled, and is no accessible description, so a mark that states
// an outcome in an icon draws a tooltip of its own instead.

import type { PointerEvent as ReactPointerEvent, ReactNode } from 'react';
import { useEffect, useId, useLayoutEffect, useRef, useState } from 'react';

/** leaveGraceMs is how long the tooltip stays open after the pointer leaves
 * the mark or the tooltip, which is the time a pointer takes to cross the gap
 * between the two. Without it the tooltip closes on the way to it, and a
 * reader cannot point at the text to read it or select it. */
const leaveGraceMs = 150;

/** gap is the space between the mark and the tooltip, and the margin the
 * tooltip keeps from the viewport's edges. */
const gap = 8;

/** shown is the tooltip open on the page, and its close. One tooltip is open
 * at a time: a reader who focused one mark and points at another reads the
 * one they point at, and two bubbles over one list read as a list of
 * tooltips rather than as the answer to one mark. */
let shown: { id: string; close: () => void } | null = null;

/** headerBottom is the bottom edge of the shell's sticky top bar, which a
 * mark scrolls under while its row leaves the top of the viewport. */
function headerBottom(): number {
  return document.querySelector('.topbar')?.getBoundingClientRect().bottom ?? 0;
}

/**
 * TooltipButton is a focusable mark whose accessible name is `label` and
 * whose accessible description is `description`. The tooltip draws `head`
 * in bold above the description for the eye, and the description points at
 * the inner element that holds the description alone: a browser computes a
 * description from the whole of the element it names, `aria-hidden` parts
 * included, so a head inside that element would be read after the name it
 * repeats. The tooltip opens on
 * pointer hover, on keyboard focus, and on a tap, and stays open while the
 * pointer is over the mark or the tooltip or while the mark holds the focus.
 * Escape closes it wherever the focus is, and so does a second tap; a
 * tooltip the reader closed so stays closed until the pointer and the focus
 * have both left the mark, so a reader who dismissed it is not shown it again
 * by the pointer still resting there. It also closes when another mark's
 * tooltip opens and when its mark scrolls out of view, under the page's top
 * bar or past the bottom of the viewport; a tooltip closed for either reason
 * opens again on the next hover or focus of its mark, because the reader did
 * not dismiss it.
 *
 * These are the close and reopen conditions §13.10 (Search) lists for a row
 * mark's tooltip: it closes on Escape, on a second tap, when another mark's
 * tooltip opens, when its mark scrolls out of view under the top bar or past
 * the bottom of the viewport, and when the pointer is over neither the mark
 * nor the tooltip and the mark does not hold the focus, and a tooltip closed
 * because another opened or its mark left the view opens again on the next
 * hover or focus of its mark.
 *
 * The tooltip is in the document from the first render, so the description
 * is there for assistive technology before anything opens it, and it is
 * positioned against the viewport rather than inside the row, so a list or a
 * table that clips its overflow does not clip the text. It opens above the
 * mark, or below it where the viewport has no room above, and keeps inside
 * the viewport's edges.
 *
 * Spec: §13.10 (Search)
 */
export function TooltipButton({
  label,
  head,
  description,
  className,
  testID,
  children,
}: {
  label: string;
  head: ReactNode;
  description: ReactNode;
  className?: string;
  testID?: string;
  children: ReactNode;
}) {
  const tipID = useId();
  const descriptionID = useId();
  const wrapper = useRef<HTMLSpanElement>(null);
  const button = useRef<HTMLButtonElement>(null);
  const bubble = useRef<HTMLSpanElement>(null);
  const leaving = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const pointer = useRef('');
  // openAtDown is whether the tooltip was open when the press began. A tap in
  // Chromium focuses the mark between the pointer's release and the click,
  // and the focus opens the tooltip, so a click that toggled from the state
  // it found would close the tooltip the same tap opened.
  const openAtDown = useRef<boolean | null>(null);
  const [hovered, setHovered] = useState(false);
  const [focused, setFocused] = useState(false);
  const [tapped, setTapped] = useState(false);
  // dismissed is why a tooltip that would be open is closed: `reader` for a
  // dismissal the reader made with Escape or a second tap, which holds until
  // the reader leaves the mark, and `page` for one the page made when another
  // tooltip opened or the mark left the view, which the next hover or focus
  // of the mark clears.
  const [dismissed, setDismissed] = useState<'' | 'reader' | 'page'>('');
  const [place, setPlace] = useState<{ left: number; top: number } | null>(null);
  const open = dismissed === '' && (hovered || focused || tapped);

  // A dismissal holds until the reader has left the mark, so the next
  // approach opens the tooltip again.
  useEffect(() => {
    if (!hovered && !focused && !tapped) {
      setDismissed('');
    }
  }, [hovered, focused, tapped]);

  useEffect(() => () => clearTimeout(leaving.current), []);

  useEffect(() => {
    if (!open) {
      return;
    }
    if (shown !== null && shown.id !== tipID) {
      shown.close();
    }
    shown = {
      id: tipID,
      close: () => {
        setDismissed('page');
        setTapped(false);
      },
    };
    return () => {
      if (shown?.id === tipID) {
        shown = null;
      }
    };
  }, [open, tipID]);

  useEffect(() => {
    if (!open) {
      return;
    }
    const onKey = (event: KeyboardEvent) => {
      if (event.key === 'Escape') {
        setDismissed('reader');
        setTapped(false);
      }
    };
    // A tap elsewhere closes a tooltip a tap opened, as it would close a
    // menu; the pointer leaving does not, because a touch has no hover.
    const onDown = (event: PointerEvent) => {
      if (wrapper.current !== null && !wrapper.current.contains(event.target as Node)) {
        setTapped(false);
      }
    };
    document.addEventListener('keydown', onKey);
    document.addEventListener('pointerdown', onDown);
    return () => {
      document.removeEventListener('keydown', onKey);
      document.removeEventListener('pointerdown', onDown);
    };
  }, [open]);

  useLayoutEffect(() => {
    if (!open) {
      setPlace(null);
      return;
    }
    const measure = () => {
      const mark = button.current?.getBoundingClientRect();
      const text = bubble.current?.getBoundingClientRect();
      if (mark === undefined || text === undefined) {
        return;
      }
      // A mark scrolled under the sticky top bar, or out of the viewport, is
      // no longer where the reader is looking, and a tooltip drawn for it
      // would float over the bar, so the tooltip closes.
      // A mark with no box has not been laid out, and is not a mark the reader
      // scrolled away.
      const ceiling = headerBottom();
      const laidOut = mark.width > 0 || mark.height > 0;
      if (laidOut && (mark.bottom <= ceiling || mark.top >= window.innerHeight)) {
        setDismissed('page');
        setTapped(false);
        return;
      }
      const above = mark.top - text.height - gap;
      const top = above >= ceiling + gap ? above : mark.bottom + gap;
      const centred = mark.left + mark.width / 2 - text.width / 2;
      const left = Math.max(gap, Math.min(centred, window.innerWidth - text.width - gap));
      setPlace({ left, top });
    };
    measure();
    window.addEventListener('scroll', measure, true);
    window.addEventListener('resize', measure);
    return () => {
      window.removeEventListener('scroll', measure, true);
      window.removeEventListener('resize', measure);
    };
  }, [open]);

  const enter = (event: ReactPointerEvent) => {
    if (event.pointerType === 'touch') {
      return;
    }
    clearTimeout(leaving.current);
    setHovered(true);
    setDismissed((why) => (why === 'page' ? '' : why));
  };
  const exit = (event: ReactPointerEvent) => {
    if (event.pointerType === 'touch') {
      return;
    }
    clearTimeout(leaving.current);
    leaving.current = setTimeout(() => {
      setHovered(false);
    }, leaveGraceMs);
  };
  // A press from a mouse leaves the tooltip as the hover set it, and a press
  // from the keyboard, which arrives with no pointer before it, only opens
  // it: §13.10 lists no keyboard press among the close conditions, and Escape
  // is the keyboard's close. A tap toggles it: the first opens it and the
  // second closes it.
  const press = () => {
    const wasOpen = openAtDown.current ?? open;
    openAtDown.current = null;
    const from = pointer.current;
    pointer.current = '';
    if (from === 'mouse' || from === '') {
      setDismissed('');
      return;
    }
    if (wasOpen) {
      setDismissed('reader');
      setTapped(false);
    } else {
      setDismissed('');
      setTapped(true);
    }
  };

  return (
    <span
      ref={wrapper}
      className="tooltip-anchor"
      data-testid={testID}
      onPointerEnter={enter}
      onPointerLeave={exit}
    >
      <button
        ref={button}
        type="button"
        className={className}
        aria-label={label}
        aria-describedby={descriptionID}
        onPointerDown={(event) => {
          pointer.current = event.pointerType;
          openAtDown.current = open;
        }}
        // A touch that turns into a scroll is cancelled and no click follows,
        // so the press it began is forgotten; otherwise the next keyboard
        // press would be taken for that touch and toggle the tooltip.
        onPointerCancel={() => {
          pointer.current = '';
          openAtDown.current = null;
        }}
        onClick={press}
        onFocus={() => {
          setFocused(true);
          setDismissed((why) => (why === 'page' ? '' : why));
        }}
        onBlur={() => {
          setFocused(false);
          setTapped(false);
        }}
      >
        {children}
      </button>
      <span
        ref={bubble}
        id={tipID}
        role="tooltip"
        className="tooltip"
        data-open={open ? '' : undefined}
        style={place === null ? undefined : { left: `${place.left}px`, top: `${place.top}px` }}
      >
        <strong className="tooltip-head">{head}</strong>{' '}
        <span id={descriptionID} className="tooltip-description">
          {description}
        </span>
      </span>
    </span>
  );
}
