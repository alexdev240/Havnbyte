import { useCallback, useEffect, useState } from 'react';
import { ArrowLeftRight, RefreshCw, X } from 'lucide-react';
import { api, type TransferJob } from '@/lib/api';
import { baseName, formatBytes, formatETA, formatRate, formatRelativeTime, pct } from '@/lib/format';
import { Button, Card, EmptyState, ProgressBar, StatusPill } from '@/components/ui';

export function TransfersPage({ tick }: { tick: number }) {
  const [jobs, setJobs] = useState<TransferJob[]>([]);
  const [showAll, setShowAll] = useState(false);

  const load = useCallback(async () => {
    setJobs(await api<TransferJob[]>(`/api/transfers?active=${showAll ? 'false' : 'true'}`));
  }, [showAll]);

  useEffect(() => {
    const id = requestAnimationFrame(() => { void load(); });
    return () => cancelAnimationFrame(id);
  }, [load, tick]);

  async function retry(id: string) {
    await api(`/api/transfers/${id}/retry`, { method: 'POST' });
    await load();
  }

  async function cancel(id: string) {
    await api(`/api/transfers/${id}/cancel`, { method: 'POST' });
    await load();
  }

  return (
    <div className="space-y-5">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h1 className="text-[28px] font-semibold tracking-tight">Transfers</h1>
          <p className="text-xs text-text-secondary">
            Retrying resumes from Google Drive&apos;s accepted byte offset. Cancelling stops upload scheduling; staged bytes remain protected until reconciled.
          </p>
        </div>
        <Button variant="secondary" size="sm" onClick={() => setShowAll((s) => !s)}>
          {showAll ? 'Active & failed only' : 'Show completed'}
        </Button>
      </div>

      {jobs.length === 0 ? (
        <EmptyState
          icon={<ArrowLeftRight className="h-8 w-8" />}
          title="Queue is clear"
          description="Incoming uploads, Drive verification steps, and retry attempts appear here in real time."
        />
      ) : (
        <div className="space-y-3">
          {jobs.map((j) => {
            const p = j.bytesTotal > 0 ? pct(j.bytesDone, j.bytesTotal) : j.state === 'completed' ? 100 : 0;
            const canRetry = ['failed', 'retry_scheduled', 'paused_auth', 'paused_capacity'].includes(j.state);
            const canCancel = ['queued', 'retry_scheduled', 'paused_auth', 'paused_capacity'].includes(j.state);
            return (
              <Card key={j.id} className="p-4">
                <div className="flex flex-wrap items-start justify-between gap-3">
                  <div className="min-w-0 flex-1">
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="truncate font-mono text-sm font-medium">{baseName(j.objectKey)}</span>
                      <StatusPill state={j.state} />
                    </div>
                    <div className="mt-1 text-xs text-text-muted">
                      {j.bucketName || '—'} · {j.kind.replace('_', ' ')} · {formatBytes(j.bytesDone)} / {formatBytes(j.bytesTotal)} · attempt {j.attempts}/{j.maxAttempts}
                    </div>
                  </div>
                  <div className="flex items-center gap-2">
                    {canRetry && (
                      <Button variant="secondary" size="sm" onClick={() => void retry(j.id)}>
                        <RefreshCw className="h-3.5 w-3.5" aria-hidden />
                        Retry
                      </Button>
                    )}
                    {canCancel && (
                      <Button variant="ghost" size="sm" onClick={() => void cancel(j.id)}>
                        <X className="h-3.5 w-3.5" aria-hidden />
                        Cancel
                      </Button>
                    )}
                  </div>
                </div>

                {j.bytesTotal > 0 && (
                  <div className="mt-3 flex items-center gap-3">
                    <ProgressBar value={p} tone={j.state === 'failed' ? 'danger' : j.state === 'completed' ? 'success' : 'accent'} />
                    <span className="w-10 text-right text-xs tabular-nums">{p}%</span>
                    <span className="hidden text-xs text-text-secondary tabular-nums sm:inline">{formatRate(j.rateBps)}</span>
                    <span className="hidden text-xs text-text-muted tabular-nums sm:inline">ETA {formatETA(j.bytesTotal, j.bytesDone, j.rateBps)}</span>
                  </div>
                )}

                {j.lastError && (
                  <p className="mt-2 rounded bg-danger-soft px-2.5 py-1.5 font-mono text-[11px] text-danger">
                    {j.lastError}
                    {j.nextRetryAt > 0 ? ` · next retry ${formatRelativeTime(j.nextRetryAt)}` : ''}
                  </p>
                )}
              </Card>
            );
          })}
        </div>
      )}
    </div>
  );
}
