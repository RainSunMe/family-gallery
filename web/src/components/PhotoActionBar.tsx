import type { ComponentType } from 'react';

/**
 * One entry in the bottom action bar.
 *
 * The bar is icon-over-label rather than a row of text buttons because these
 * actions are used one-handed on a phone: a 20px glyph with a word under it is
 * readable at a glance and has a hit target tall enough for a thumb, while a
 * row of text pills has to shrink the words to fit three of them.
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
 * `variant="dark"` is for the viewer, whose whole surface is dark; the light one
 * follows the theme like the rest of the app.
 */
export function PhotoActionBar({ actions, variant = 'light', overlay = false, dockVisible = false }: {
  actions: PhotoAction[];
  variant?: 'light' | 'dark';
  /** Rendered inside the photo viewer, which owns the whole screen. */
  overlay?: boolean;
  /** The mobile dock is on screen underneath, so the bar has to clear it. */
  dockVisible?: boolean;
}) {
  if (!actions.length) return null;
  const modifiers = [variant === 'dark' ? 'is-dark' : '', overlay ? 'is-overlay' : '', dockVisible ? 'has-dock' : ''].filter(Boolean).join(' ');
  return <div className={`photo-actions ${modifiers}`} role="toolbar">
    {actions.map(action => <button
      key={action.key}
      type="button"
      className={action.danger ? 'danger' : undefined}
      onClick={action.onClick}
      disabled={action.disabled}
    >
      <action.icon className="icon" />
      <span>{action.label}</span>
    </button>)}
  </div>;
}
