import { useEffect, useState } from 'react';
import type { FormEvent } from 'react';
import { ArrowRight, LoaderCircle, ShieldCheck, UserRound } from 'lucide-react';
import { acceptInvite, api, inviteInfo } from '../lib/api';
import { DISPLAY_NAME_MAX, getDisplayName, setDisplayName } from '../lib/identity';
import { Brand } from './ui';
import { useT } from '../lib/i18n';

/**
 * Landing page for an invite link.
 *
 * The token is carried in the URL fragment, so it never reaches the server in a
 * request line, never lands in a log, and is never sent as a Referrer. Reading
 * it is the first thing that happens, then the fragment is wiped from the
 * address bar so a copied URL no longer hands out the library.
 *
 * Someone who already has a session skips the form entirely: the link is an
 * entry point, not a re-login.
 */
export function InvitePage() {
  const t = useT();
  const [token] = useState(() => window.location.hash.replace(/^#/, ''));
  const [state, setState] = useState<'checking' | 'ready' | 'invalid' | 'joining'>('checking');
  const [name, setName] = useState(() => getDisplayName());
  // A returning visitor already told us their name once; asking again would be
  // the very friction this page exists to remove.
  const [editing, setEditing] = useState(() => !getDisplayName());
  const [error, setError] = useState('');

  useEffect(() => {
    window.history.replaceState(null, '', '/invite');
    if (!token) { setState('invalid'); return; }
    // Already signed in? Nothing to accept: go straight to the library.
    api<{ role: string }>('/auth/session')
      .then(() => window.location.replace('/albums'))
      .catch(() => inviteInfo(token).then(() => setState('ready')).catch(() => setState('invalid')));
  }, [token]);

  async function join(event: FormEvent) {
    event.preventDefault();
    const contributor = name.trim();
    if (!contributor) { setError(t('invite.nameRequired')); return; }
    setState('joining');
    setError('');
    try {
      await acceptInvite(token);
      setDisplayName(contributor);
      // Full navigation so the app re-reads the new session from scratch.
      window.location.assign('/albums');
    } catch (reason) {
      setError(reason instanceof Error ? reason.message : t('invite.failed'));
      setState('ready');
    }
  }

  if (state === 'checking') {
    return <main className="min-h-dvh grid place-items-center bg-canvas"><LoaderCircle className="w-7 h-7 animate-spin text-accent" /></main>;
  }
  if (state === 'invalid') {
    return <main className="min-h-dvh grid place-items-center bg-canvas p-6"><div className="w-full max-w-[380px] text-center">
      <div className="flex justify-center"><Brand /></div>
      <h1 className="text-[26px] font-medium tracking-tight mt-10 mb-3">{t('invite.invalidTitle')}</h1>
      <p className="text-[13px] text-muted leading-7">{t('invite.invalidHint')}</p>
    </div></main>;
  }

  return <main className="min-h-dvh grid place-items-center bg-canvas p-6"><div className="w-full max-w-[380px]">
    <div className="flex"><Brand /></div>
    <span className="mt-9 mb-3 flex w-fit items-center gap-1.5 text-[11px] text-muted"><ShieldCheck className="w-4 h-4" />{t('invite.private')}</span>
    <h1 className="text-[30px] font-medium tracking-tight mb-3">{t('invite.title')}</h1>
    <p className="text-[13px] text-muted leading-7 mb-8">{t('invite.hint')}</p>
    <form onSubmit={join}>
      <label className="field-label" htmlFor="invite-name">{t('invite.nameLabel')}</label>
      {editing
        ? <div className="field-leading"><UserRound className="icon text-muted" /><input className="field" id="invite-name" value={name} onChange={event => setName(event.target.value)} required maxLength={DISPLAY_NAME_MAX} autoComplete="nickname" placeholder={t('invite.namePlaceholder')} autoFocus /></div>
        : <div className="flex items-center justify-between gap-3 p-3 rounded-[9px] border border-line bg-soft">
            <span className="text-[13px]">{name}</span>
            <button type="button" className="text-[11px] text-accent underline-offset-4 hover:underline" onClick={() => setEditing(true)}>{t('invite.changeName')}</button>
          </div>}
      {error && <p className="text-xs text-[#a25142] mt-4">{error}</p>}
      <button className="btn btn-primary w-full mt-6" disabled={state === 'joining' || !name.trim()}>
        {state === 'joining' ? <LoaderCircle className="icon animate-spin" /> : <ArrowRight className="icon" />}
        {editing ? t('invite.continue') : t('invite.asName', { name: name.trim() })}
      </button>
    </form>
  </div></main>;
}
