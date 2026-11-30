import { useEffect } from 'react';
import type { ComponentType } from 'react';

/**
 * One entry in the bottom action bar.
 *
 * The bar is icon-only: it replaces the phone's bottom navigation, so it has to
 * fit the same 54px pill the dock occupies. A word under each glyph would
double its height and push it over the thumb zone. `label` is therefore not
 * decoration — it is the accessible name and the hover tooltip on desktop.
 */
export type PhotoAction = {
  key: string;
  label: string;
  icon: ComponentType<{ className?: string }>;
  onClick: () => void;
  disabled?: boolean;
  /** Destructive actions read in red; nothing else should use this. */
  danger?: boolean;
};

/**
 * The frosted bottom bar shared by multi-select and the photo viewer.
 *
 * It floats above the page rather than sitting in the layout: both places it is
 * used scroll (the grid is long, the viewer is full-screen), and a bar in the
 * flow would either scroll away or need a spacer at the end of every list.
 *
 * On a phone it takes the dock's exact position and the dock steps aside — one
 * bottom bar at a time. That handover is expressed as a document attribute
 * rather than a prop because the dock lives in the shell and the bar is rendered
 * by whichever page is selecting; a stylesheet cannot see React state.
 *
 * `variant="dark"` is for the viewer, whose whole surface is dark; the light one
 * follows the theme like the rest of the app.
 */
export function PhotoActionBar({ actions, variant = 'light', overlay = false, summary }: {
  actions: PhotoAction[];
  variant?: 'light' | 'dark';
  /** Rendered inside the photo viewer, which owns the whole screen. */
  overlay?: boolean;
  /**
   * Small text on the left of the bar, e.g. the selected count. It belongs here
   * rather than in the page header because the header scrolls away: a selection
   * that already spans two screens would otherwise lose both the count and the
   * way out, which is exactly when a thumb looks for them.
   */
  summary?: string;
}) {
  // While the bar is mounted the dock hides (see index.css). The attribute is
  // removed on unmount, so leaving selection mode always brings the dock back.
  useEffect(() => {
    const root = document.documentElement;
    root.dataset.photoActions = '';
    return () => { delete root.dataset.photoActions; };
  }, []);
  if (!actions.length) return null;
  const modifiers = [variant === 'dark' ? 'is-dark' : '', overlay ? 'is-overlay' : ''].filter(Boolean).join(' ');
  return <div className={`photo-actions ${modifiers}`} role="toolbar">
    {summary && <span className="photo-actions-summary">{summary}</span>}
    {actions.map(action => <button
      key={action.key}
      type="button"
      className={action.danger ? 'danger' : undefined}
      onClick={action.onClick}
      disabled={action.disabled}
      aria-label={action.label}
      title={action.label}
    >
      <action.icon className="icon" />
    </button>)}
  </div>;
}
