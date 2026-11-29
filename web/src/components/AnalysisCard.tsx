import { useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Activity, Cpu, RotateCcw, ScanFace } from 'lucide-react';
import { analysisStatus, resetAnalysis } from '../lib/api';
import { useT } from '../lib/i18n';
import { Dialog } from './ui';

/**
 * The worker is a separate process on a separate machine, so "is it running" is
 * a real question a family admin will ask. Answering it with numbers instead of
 * a status light means a stalled worker looks like a stalled number, which is
 * easier to act on than a red dot.
 */
export function AnalysisCard() {
  const t = useT();
  const queryClient = useQueryClient();
  const { data, isLoading } = useQuery({ queryKey: ['analysis-status'], queryFn: analysisStatus, refetchInterval: 30_000 });
  const [confirming, setConfirming] = useState(false);
  const [resetting, setResetting] = useState(false);
  if (isLoading || !data) return null;

  const percent = data.photos > 0 ? Math.min(100, Math.round((data.analyzed / data.photos) * 100)) : 0;
  const leaseAlive = !!data.lease_owner;
  const nothingYet = data.analyzed === 0 && data.people === 0 && data.burst_groups === 0;

  const reset = async () => {
    setResetting(true);
    try {
      await resetAnalysis();
      await queryClient.invalidateQueries();
      setConfirming(false);
    } finally {
      setResetting(false);
    }
  };

  return <section className="mt-7">
    <h2 className="text-xs font-medium mb-3">{t('analysis.title')}</h2>
    <div className="p-4 rounded-xl bg-soft">
      <div className="flex items-center gap-3">
        <span className="w-10 h-10 grid place-items-center rounded-[10px] bg-accent-soft text-accent"><Activity className="icon" /></span>
        <div className="flex-1 min-w-0">
          <strong className="block text-[13px] font-medium">{t('analysis.progress', { done: data.analyzed, total: data.photos })}</strong>
          <small className="block text-[11px] text-muted mt-1">
            {leaseAlive ? t('analysis.workerActive', { owner: data.lease_owner }) : t('analysis.workerIdle')}
          </small>
        </div>
        <span className="text-[11px] text-muted tabular-nums">{percent}%</span>
      </div>

      <div className="mt-3 h-1.5 rounded-full bg-line overflow-hidden" role="progressbar" aria-valuenow={percent} aria-valuemin={0} aria-valuemax={100}>
        <span className="block h-full bg-accent transition-[width] duration-500" style={{ width: `${percent}%` }} />
      </div>

      <div className="flex flex-wrap gap-x-5 gap-y-2 mt-4 text-[11px] text-secondary">
        <span className="inline-flex items-center gap-1.5"><Cpu className="w-3.5 h-3.5" />{t('analysis.bursts', { count: data.burst_groups })}</span>
        {!data.faces_disabled && <span className="inline-flex items-center gap-1.5"><ScanFace className="w-3.5 h-3.5" />{t('analysis.people', { count: data.people, unnamed: data.unnamed })}</span>}
        {data.suggestions > 0 && <span>{t('analysis.suggestions', { count: data.suggestions })}</span>}
        {data.last_analyzed_at && <span>{t('analysis.lastRun', { when: data.last_analyzed_at.slice(0, 16).replace('T', ' ') })}</span>}
      </div>

      <p className="text-[11px] text-muted leading-6 mt-3">
        {nothingYet ? t('analysis.emptyHint') : t('analysis.safeHint')}
      </p>

      {!nothingYet && <button className="mt-3 inline-flex items-center gap-1.5 text-[11px] text-secondary hover:text-ink" onClick={() => setConfirming(true)}>
        <RotateCcw className="w-3.5 h-3.5" />{t('analysis.reset')}
      </button>}
    </div>

    {confirming && <Dialog title={t('analysis.resetTitle')} description={t('analysis.resetBody')} onClose={() => { if (!resetting) setConfirming(false); }}>
      <div className="dialog-actions">
        <button className="btn btn-secondary" onClick={() => setConfirming(false)} disabled={resetting}>{t('common.cancel')}</button>
        <button className="btn btn-danger" onClick={() => void reset()} disabled={resetting}>{resetting ? t('common.saving') : t('analysis.resetConfirm')}</button>
      </div>
    </Dialog>}
  </section>;
}
