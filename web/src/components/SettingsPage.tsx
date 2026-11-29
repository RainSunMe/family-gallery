import { useState } from 'react';
import type { FormEvent } from 'react';
import { Check, KeyRound, LogOut, Moon, ShieldCheck, Sun, UserRound } from 'lucide-react';
import type { Role } from '../lib/api';
import { useSite } from '../lib/site';
import { LOCALES, useLocale, useSetLocale, useT } from '../lib/i18n';
import { DISPLAY_NAME_MAX, getDisplayName, setDisplayName } from '../lib/identity';
import { PageHeading } from './LibraryPages';
import { InviteManager } from './InviteManager';
import { AnalysisCard } from './AnalysisCard';

/**
 * Settings is a page, not a dialog.
 *
 * It holds a whole column of unrelated controls — identity, invites, theme,
 * language, privacy, sign out — which is more than a modal should carry, and on
 * a phone a modal over a modal (invite management) is a worse place to be than
 * a page you can scroll. Making it a destination also gives the mobile dock the
 * slot that the removed "Requests" tab used to occupy.
 */
export function SettingsPage({ role, dark, onTheme, onLogout }: {
  role: Role;
  dark: boolean;
  onTheme: () => void;
  onLogout: () => Promise<void>;
}) {
  const t = useT();
  const locale = useLocale();
  const setLocale = useSetLocale();
  const site = useSite();
  const [name, setName] = useState(() => getDisplayName());
  const [nameSaved, setNameSaved] = useState(false);
  const [signingOut, setSigningOut] = useState(false);

  function saveName(event: FormEvent) {
    event.preventDefault();
    setName(setDisplayName(name));
    setNameSaved(true);
    window.setTimeout(() => setNameSaved(false), 2200);
  }

  // A 620px column inside a 1580px page: without `mx-auto` it sat against the
  // left edge while the title stretched across the full width, so the heading and
  // the controls below it started at two different places. The heading belongs
  // inside the column for the same reason — it is this page's title, not a
  // full-width banner.
  return <div className="page settings-compact">
    <div className="max-w-[620px] mx-auto">
      <PageHeading title={t('settings.title')} description={t('settings.description')} />

      <div className="flex items-center gap-3 p-4 rounded-xl bg-soft">
        <span className="w-10 h-10 grid place-items-center rounded-[10px] bg-accent-soft text-accent"><ShieldCheck className="icon" /></span>
        <div className="flex-1">
          <strong className="block text-[13px] font-medium">{t('settings.space')}</strong>
          <small className="block text-[11px] text-muted mt-1">{t('settings.spaceMeta')}</small>
        </div>
        <span className="px-2 py-1 rounded bg-accent-soft text-accent text-[10px]">{role === 'admin' ? t('settings.admin') : t('settings.member')}</span>
      </div>

      <h2 className="text-xs font-medium mt-7 mb-3">{t('settings.identity')}</h2>
      <form onSubmit={saveName}>
        <label className="field-label" htmlFor="settings-name">{t('settings.displayName')}</label>
        <div className="flex items-stretch gap-2">
          <div className="field-leading flex-1"><UserRound className="icon text-muted" /><input className="field" id="settings-name" value={name} onChange={event => { setName(event.target.value); setNameSaved(false); }} maxLength={DISPLAY_NAME_MAX} autoComplete="nickname" placeholder={t('settings.displayNamePlaceholder')} /></div>
          <button className="btn btn-primary shrink-0" disabled={!name.trim() || name.trim() === getDisplayName()}>{t('common.save')}</button>
        </div>
        <small className="block text-[11px] text-muted leading-6 mt-2">{t('settings.displayNameHint')}</small>
        {nameSaved && <p className="text-[11px] text-accent mt-2" role="status">{t('settings.displayNameSaved')}</p>}
      </form>

      {role === 'admin' && <InviteManager />}
      {site.analysis && <AnalysisCard />}

      <h2 className="text-xs font-medium mt-7 mb-3">{t('settings.appearance')}</h2>
      <div className="grid grid-cols-2 gap-3">
        <button className={`p-4 rounded-xl border text-left ${!dark ? 'border-accent bg-accent-soft' : 'border-line'}`} onClick={() => { if (dark) onTheme(); }}>
          <Sun className="icon mb-3 text-accent" /><span className="flex justify-between text-xs">{t('settings.light')}{!dark && <Check className="w-3.5 h-3.5 text-accent" />}</span>
        </button>
        <button className={`p-4 rounded-xl border text-left ${dark ? 'border-accent bg-accent-soft' : 'border-line'}`} onClick={() => { if (!dark) onTheme(); }}>
          <Moon className="icon mb-3 text-accent" /><span className="flex justify-between text-xs">{t('settings.dark')}{dark && <Check className="w-3.5 h-3.5 text-accent" />}</span>
        </button>
      </div>

      <h2 className="text-xs font-medium mt-7 mb-3">{t('language.label')}</h2>
      <div className="grid grid-cols-2 gap-3">
        {LOCALES.map(item => <button key={item.id} onClick={() => setLocale(item.id)} className={`p-3 rounded-xl border text-xs flex items-center justify-between ${locale === item.id ? 'border-accent bg-accent-soft text-accent' : 'border-line text-secondary'}`}>{item.label}{locale === item.id && <Check className="w-3.5 h-3.5 text-accent" />}</button>)}
      </div>

      <h2 className="text-xs font-medium mt-7 mb-3">{t('settings.privacy')}</h2>
      <div className="panel divide-y divide-line/60 px-4">
        <div className="flex items-start gap-3 py-4"><KeyRound className="icon text-accent" /><div><strong className="block text-xs font-medium">{t('settings.passphrase')}</strong><small className="block text-[11px] text-muted leading-6 mt-1">{t('settings.passphraseText')}</small></div></div>
        <div className="flex items-start gap-3 py-4"><ShieldCheck className="icon text-accent" /><div><strong className="block text-xs font-medium">{t('settings.storage')}</strong><small className="block text-[11px] text-muted leading-6 mt-1">{t('settings.storageText')}</small></div></div>
      </div>

      <button className="btn btn-secondary w-full mt-7" disabled={signingOut} onClick={async () => { setSigningOut(true); try { await onLogout(); } finally { setSigningOut(false); } }}>
        <LogOut className="icon" />{t('settings.logout')}
      </button>

      <p className="text-[11px] text-muted leading-6 text-center mt-6">{site.name} · {site.description}<br />{t('settings.footer')}</p>
    </div>

    {/* Settings is a long column of short rows, so its controls sit a little
        tighter than a form elsewhere: 8px of vertical padding instead of 11px,
        and a 1.45 line box instead of 1.7. The font size is left alone on
        purpose — 16px on phones is what stops iOS from zooming the page when a
        field takes focus. */}
    <style>{`.settings-compact .field,.settings-compact .select-trigger{min-height:42px;padding-top:8px;padding-bottom:8px;line-height:1.45}`}</style>
  </div>;
}
