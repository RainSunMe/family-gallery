import { useState } from 'react';
import { Check, Copy, Link2, LoaderCircle, Plus, X } from 'lucide-react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { copyText, createInvite, listInvites, revokeInvite } from '../lib/api';
import { Select } from './ui';
import { useLocale, useT } from '../lib/i18n';

/**
 * Admin-only invite management.
 *
 * An invite link grants a full family session, so it is deliberately a
 * considered action: it expires, it can be revoked one at a time, and the list
 * shows how many times each link was used. Rotating the family passphrase does
 * not affect links that are already out, which is why revocation has to exist
 * as its own control.
 */
export function InviteManager() {
  const t = useT();
  const locale = useLocale();
  const client = useQueryClient();
  const { data } = useQuery({ queryKey: ['invites'], queryFn: listInvites });
  const invites = data?.items || [];
  const [days, setDays] = useState('30');
  const [busy, setBusy] = useState(false);
  const [created, setCreated] = useState('');
  const [copied, setCopied] = useState('');
  const [error, setError] = useState('');

  async function create() {
    setBusy(true);
    setError('');
    try {
      const result = await createInvite(Number(days));
      setCreated(result.url);
      await copyText(result.url);
      setCopied(result.url);
      await client.invalidateQueries({ queryKey: ['invites'] });
    } catch (reason) {
      setError(reason instanceof Error ? reason.message : t('settings.invitesFailed'));
    } finally { setBusy(false); }
  }

  async function copy(url: string) {
    await copyText(url);
    setCopied(url);
  }

  return <section>
    <h2 className="text-xs font-medium mt-7 mb-3">{t('settings.invites')}</h2>
    <div className="panel p-4">
      <p className="text-[11px] text-muted leading-6 mb-3">{t('settings.invitesHint')}</p>
      {/* The label sits above the row, not inside the left column: with it inside,
          aligning to the bottom by height left the button shorter than the trigger
          and the two boxes visibly stepped. Stretching instead makes the button
          take the trigger's exact height at every font size. */}
      <label className="field-label" htmlFor="invite-expiry">{t('settings.invitesExpiry')}</label>
      <div className="flex items-stretch gap-2">
        <div className="flex-1 min-w-0">
          <Select id="invite-expiry" value={days} onChange={setDays} disabled={busy} options={[
            { value: '7', label: t('sharing.days', { count: 7 }) },
            { value: '30', label: t('sharing.days', { count: 30 }) },
            { value: '90', label: t('sharing.days', { count: 90 }) },
          ]} />
        </div>
        <button type="button" className="btn btn-primary shrink-0" onClick={create} disabled={busy}>
          {busy ? <LoaderCircle className="icon animate-spin" /> : <Plus className="icon" />}{t('settings.invitesCreate')}
        </button>
      </div>
      {error && <p className="text-xs text-[#a25142] mt-3">{error}</p>}

      {created && <div className="mt-3">
        <p className="text-[11px] text-accent mb-1.5">{t('settings.invitesCopied')}</p>
        <div className="flex items-center gap-2 p-2 pl-3 border border-line rounded-[9px] bg-canvas">
          <Link2 className="w-4 h-4 shrink-0 text-muted" />
          <input className="flex-1 min-w-0 border-0 bg-transparent text-[11px] text-secondary" value={created} readOnly onFocus={event => event.currentTarget.select()} />
          <button type="button" className="icon-btn border border-line" aria-label={t('settings.invitesCopy')} onClick={() => copy(created)}>
            {copied === created ? <Check className="w-3.5 h-3.5" /> : <Copy className="w-3.5 h-3.5" />}
          </button>
        </div>
      </div>}

      {invites.length > 0 && <ul className="mt-4 divide-y divide-line/60">
        {invites.map(invite => <li key={invite.id} className="flex items-center gap-2 py-2.5">
          <div className="flex-1 min-w-0">
            <p className={`text-[11px] truncate ${invite.valid ? 'text-secondary' : 'text-muted line-through'}`}>{invite.url}</p>
            <p className="text-[10px] text-muted mt-0.5">
              {t('settings.invitesMeta', {
                date: new Date(invite.expires_at).toLocaleDateString(locale === 'zh' ? 'zh-CN' : 'en-US'),
                count: invite.use_count,
              })}
            </p>
          </div>
          {invite.valid && <>
            <button type="button" className="icon-btn" aria-label={t('settings.invitesCopy')} onClick={() => copy(invite.url)}>
              {copied === invite.url ? <Check className="w-3.5 h-3.5" /> : <Copy className="w-3.5 h-3.5" />}
            </button>
            <button type="button" className="icon-btn" aria-label={t('settings.invitesRevoke')} onClick={async () => {
              if (!confirm(t('settings.invitesRevokeConfirm'))) return;
              await revokeInvite(invite.id);
              await client.invalidateQueries({ queryKey: ['invites'] });
            }}><X className="w-3.5 h-3.5" /></button>
          </>}
        </li>)}
      </ul>}
    </div>
  </section>;
}
