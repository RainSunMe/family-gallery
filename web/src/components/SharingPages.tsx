import { useEffect, useState } from 'react';
import { Check, Copy, Images, Link2, LoaderCircle, ShieldCheck } from 'lucide-react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { QRCodeSVG } from 'qrcode.react';
import type { Album } from '../lib/api';
import { copyText, createShare, formatDate, listShares, revokeShare } from '../lib/api';
import { Dialog, Empty, Loading, Select } from './ui';
import { PageHeading } from './LibraryPages';
import { useLocale, useT } from '../lib/i18n';

/**
 * A QR code on its own white card.
 *
 * Two reasons this is not a bare `<svg>`: a scanner needs a light quiet zone
 * around the modules (the padding plus `marginSize` provide it), and on the dark
 * surface a white card is the only thing that gives the code an edge at all.
 * The corners are rounded on the card, never on the SVG, so the finder patterns
 * are not clipped.
 */
function QrCard({ value, size }: { value: string; size: number }) {
  return <div className="qr-card w-fit">
    <QRCodeSVG value={value} size={size} fgColor="#0a0a0a" bgColor="#ffffff" level="M" marginSize={2} />
  </div>;
}

/**
 * Creates a read-only link and shows it in place.
 *
 * Creating must not close the dialog: the link and its QR code are exactly what
 * the user came for, and there is no second chance to see them here (the share
 * list only offers a copy of the URL). `onCreated` therefore means "the album is
 * shared now, refresh your list" — it no longer closes anything.
 *
 * Sharing is read-only by design. Uploading is a member capability, so anyone
 * who wants to add photos is invited as family instead — that keeps the
 * permission model to two clean cases rather than three.
 */
export function ShareDialog({ album, onClose, onCreated }: { album: Album; onClose: () => void; onCreated: (url: string) => void }) {
  const t = useT();
  const client = useQueryClient();
  const [days, setDays] = useState(30);
  const [url, setURL] = useState('');
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const [copied, setCopied] = useState(false);

  // An album can already be shared. Showing that link instead of minting a new
  // one keeps the share list from filling up with duplicates every time the
  // panel is opened.
  const { data: shares } = useQuery({ queryKey: ['shares'], queryFn: listShares });
  const existing = shares?.items.find(item => item.album_id === album.id && (!item.expires_at || new Date(item.expires_at) > new Date()));
  useEffect(() => { if (existing?.url) setURL(current => current || existing.url); }, [existing?.url]);

  async function create() {
    setBusy(true); setError('');
    try {
      const result = await createShare({ album_id: album.id, expiry_days: days });
      setURL(result.url);
      onCreated(result.url);
      void client.invalidateQueries({ queryKey: ['shares'] });
      // The user asked for a link, so hand it over straight away: the click that
      // created it is still a user gesture, which is when the clipboard works.
      await copyText(result.url);
      setCopied(true);
    } catch (reason) {
      setError(reason instanceof Error ? reason.message : t('sharing.share.createFailed'));
    } finally { setBusy(false); }
  }

  async function copy() {
    await copyText(url);
    setCopied(true);
  }

  // The lifetime is decided at creation, so once a link exists the select would
  // only be a lie: say when the link actually ends.
  const reuseExisting = !!existing?.url && url === existing.url;
  const expiryLine = reuseExisting && existing?.expires_at
    ? t('sharing.share.expiresOn', { date: formatDate(existing.expires_at) })
    : days ? t('sharing.share.expiresIn', { count: days }) : t('sharing.share.noExpiry');

  return <Dialog title={t('sharing.share.title')} description={t('sharing.share.description', { name: album.name })} onClose={onClose}>
    <div className="p-4 rounded-xl bg-accent-soft flex gap-3">
      <ShieldCheck className="icon text-accent" />
      <div><strong className="text-[13px] font-medium">{t('sharing.share.readOnly')}</strong><p className="text-[11px] text-secondary leading-6 mt-1">{t('sharing.share.readOnlyText')}</p></div>
    </div>

    {url
      ? <p className="mt-4 text-[11px] text-muted">{expiryLine}</p>
      : <>
          <label className="field-label" htmlFor="share-expiry">{t('sharing.share.expiry')}</label>
          <Select id="share-expiry" value={String(days)} onChange={value => setDays(Number(value))} disabled={busy} options={[{ value: '7', label: t('sharing.days', { count: 7 }) }, { value: '30', label: t('sharing.days', { count: 30 }) }, { value: '0', label: t('sharing.noExpiry') }]} />
        </>}

    {url && <div className="mt-4">
      <label className="field-label" htmlFor="share-url">{t('sharing.share.linkLabel')}</label>
      <div className="flex items-center gap-2 p-2 pl-3 border border-line rounded-[9px] bg-canvas">
        <Link2 className="w-4 h-4 shrink-0 text-muted" />
        <input id="share-url" className="flex-1 min-w-0 border-0 bg-transparent text-[11px] text-secondary" value={url} readOnly onFocus={event => event.currentTarget.select()} />
        <button className="icon-btn border border-line" aria-label={t('sharing.share.copy')} onClick={copy}><Copy className="w-3.5 h-3.5" /></button>
      </div>
      <div className="flex justify-center mt-5"><QrCard value={url} size={150} /></div>
    </div>}

    {error && <p className="text-xs text-[#a25142] mt-4">{error}</p>}

    <div className="dialog-actions">
      <button type="button" className="btn btn-secondary" onClick={onClose}>{url ? t('common.close') : t('common.cancel')}</button>
      {url
        ? <button type="button" className="btn btn-primary" onClick={copy}>{copied ? <Check className="icon" /> : <Copy className="icon" />}{copied ? t('sharing.share.copied') : t('sharing.share.copy')}</button>
        : <button type="button" className="btn btn-primary" onClick={create} disabled={busy}>{busy ? <LoaderCircle className="icon animate-spin" /> : <Link2 className="icon" />}{t('sharing.share.create')}</button>}
    </div>
  </Dialog>;
}

export function SharesPage({ onToast }: { onToast: (message: string) => void }) {
  const t = useT();
  const locale = useLocale();
  const client = useQueryClient();
  const { data, isLoading } = useQuery({ queryKey: ['shares'], queryFn: listShares });
  const shares = data?.items || [];
  return <div className="page">
    <PageHeading title={t('sharing.shares.title')} description={t('sharing.shares.description')} />
    <div className="panel flex flex-wrap items-center gap-3 p-5 mb-8">
      <ShieldCheck className="w-5 h-5 text-accent" />
      <strong className="text-[13px] font-medium">{t('sharing.shares.scope')}</strong>
      <span className="flex-1 min-w-[220px] text-xs text-muted leading-6">{t('sharing.shares.scopeText')}</span>
      <span className="status"><i />{t('sharing.shares.readOnly')}</span>
    </div>
    <h2 className="text-lg font-medium mb-5">{t('sharing.shares.active')} <span className="text-[11px] text-muted bg-soft px-2 py-0.5 rounded ml-2">{shares.length}</span></h2>
    {isLoading ? <Loading rows={1} /> : shares.length ? <div className="space-y-3">
      {shares.map(share => <article className="panel share-row" key={share.id}>
        <div className="share-cover">{share.album_cover_url ? <img src={share.album_cover_url} alt={t('albums.coverAlt', { name: share.album_name })} /> : <Images className="icon" />}</div>
        <div className="flex-1 min-w-0">
          <div className="flex items-center gap-2"><h3 className="text-sm font-medium truncate">{share.album_name}</h3><span className="status"><i />{t('sharing.shares.badge')}</span></div>
          <p className="text-[11px] text-muted mt-1.5">{t('sharing.shares.meta', { photos: share.photo_count, views: share.view_count, expiry: share.expires_at ? t('sharing.shares.expiry', { date: new Date(share.expires_at).toLocaleDateString(locale === 'zh' ? 'zh-CN' : 'en-US') }) : t('sharing.shares.noExpiry') })}</p>
          <p className="text-[11px] text-muted truncate mt-1.5">{share.url}</p>
        </div>
        <div className="flex gap-2">
          <button className="btn btn-secondary" onClick={async () => { await copyText(share.url); onToast(t('sharing.shares.copied')); }}><Copy className="icon" />{t('sharing.share.copy')}</button>
          <button className="btn btn-secondary" onClick={async () => {
            if (!confirm(t('sharing.shares.stopConfirm'))) return;
            await revokeShare(share.id);
            await client.invalidateQueries({ queryKey: ['shares'] });
            await client.invalidateQueries({ queryKey: ['albums'] });
            onToast(t('sharing.shares.stopped'));
          }}>{t('sharing.shares.stop')}</button>
        </div>
      </article>)}
    </div> : <Empty icon={<Link2 className="w-8 h-8" />} title={t('sharing.shares.emptyTitle')} description={t('sharing.shares.emptyText')} />}
    <style>{`.share-row{display:flex;align-items:center;gap:17px;padding:14px}.share-cover{width:92px;height:76px;display:grid;place-items:center;flex-shrink:0;border-radius:10px;overflow:hidden;background:var(--color-soft);color:var(--color-muted)}.share-cover img{width:100%;height:100%;object-fit:cover}.share-row .btn{font-size:12px;min-height:38px}@media(max-width:700px){.share-row{flex-direction:column;align-items:stretch;gap:14px;padding:15px}.share-row>div:last-child{display:grid;grid-template-columns:1fr 1fr;gap:8px}.share-row .btn{width:100%}}`}</style>
  </div>;
}
