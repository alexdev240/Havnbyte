import { useEffect, useState } from 'react';
import { Link } from 'react-router-dom';
import {
  Area,
  AreaChart,
  CartesianGrid,
  ResponsiveContainer,
  Tooltip,
  XAxis,
  YAxis,
} from 'recharts';
import {
  AlertTriangle,
  CheckCircle2,
  Cloud,
  FileArchive,
  HardDrive,
  ShieldAlert,
} from 'lucide-react';
import { api, type ForecastData, type HistorySample, type OverviewData } from '@/lib/api';
import { baseName, formatBytes, formatETA, formatRate, formatRelativeTime, pct } from '@/lib/format';
import { Button, Card, ProgressBar, Select, StatusPill } from '@/components/ui';

export function OverviewPage({ overview }: { overview: OverviewData | null }) {
  const [granularity, setGranularity] = useState<'minute' | 'hour' | 'day'>('minute');
  const [history, setHistory] = useState<HistorySample[]>([]);
  const [forecast, setForecast] = useState<ForecastData | null>(null);

  useEffect(() => {
    void api<HistorySample[]>(`/api/history?granularity=${granularity}&limit=60`)
      .then(setHistory)
      .catch(() => setHistory([]));
    void api<ForecastData>('/api/forecast')
      .then(setForecast)
      .catch(() => setForecast(null));
  }, [granularity]);

  if (!overview) {
    return (
      <div className="space-y-4">
        <div className="h-8 w-40 animate-pulse rounded bg-surface-elevated" />
        <div className="grid gap-4 md:grid-cols-3">
          {[1, 2, 3].map((i) => <div key={i} className="h-28 animate-pulse rounded-xl bg-surface" />)}
        </div>
      </div>
    );
  }

  const activeTransfers = overview.activeTransfers ?? [];
  const openIncidents = overview.openIncidents ?? [];
  const recentBackups = overview.recentBackups ?? [];
  const drivePct = pct(overview.driveUsedBytes, overview.driveLimitBytes);
  const cachePct = pct(overview.cacheUsedBytes, overview.cacheTotalBytes);
  const safeHistory = history ?? [];
  const chartData = safeHistory.map((h) => ({
    time: new Date(h.ts * 1000).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }),
    uploadMB: Number((h.uploadBps / (1024 * 1024)).toFixed(2)),
    downloadMB: Number((h.downloadBps / (1024 * 1024)).toFixed(2)),
  }));
  const avgUp = safeHistory.length ? safeHistory.reduce((a, h) => a + h.uploadBps, 0) / safeHistory.length : 0;
  const avgDown = safeHistory.length ? safeHistory.reduce((a, h) => a + h.downloadBps, 0) / safeHistory.length : 0;

  return (
    <div className="space-y-6">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <h1 className="text-[28px] font-semibold tracking-tight">Overview</h1>
        <StatusPill state={overview.status === 'unconfigured' ? 'setup_required' : overview.status} />
      </div>

      {/* Prioritize degraded / unverified / unconfigured states above statistics */}
      {!overview.driveConnected && (
        <Card className="flex flex-wrap items-center justify-between gap-3 border-warning/40 bg-warning-soft p-4">
          <div className="flex items-start gap-3">
            <AlertTriangle className="mt-0.5 h-5 w-5 shrink-0 text-warning" aria-hidden />
            <div>
              <div className="text-sm font-medium text-text-primary">Google Drive is not connected</div>
              <div className="text-xs text-text-secondary">Connect your personal Google OAuth client before accepting production backups.</div>
            </div>
          </div>
          <Link to="/settings"><Button variant="primary" size="sm">Connect Drive</Button></Link>
        </Card>
      )}

      {openIncidents.length > 0 && (
        <Card className="flex flex-wrap items-center justify-between gap-3 border-danger/40 bg-danger-soft p-4">
          <div className="flex items-start gap-3">
            <ShieldAlert className="mt-0.5 h-5 w-5 shrink-0 text-danger" aria-hidden />
            <div>
              <div className="text-sm font-medium text-text-primary">
                {openIncidents.length} open incident{openIncidents.length > 1 ? 's' : ''}
              </div>
              <div className="text-xs text-text-secondary">{openIncidents[0]?.title}</div>
            </div>
          </div>
          <Link to="/activity"><Button variant="danger" size="sm">Review</Button></Link>
        </Card>
      )}

      {overview.localOnlyCount > 0 && (
        <Card className="flex flex-wrap items-center justify-between gap-3 border-warning/40 p-4">
          <div className="text-xs text-text-secondary">
            <strong className="text-warning">{overview.localOnlyCount} local-only cop{overview.localOnlyCount > 1 ? 'ies' : 'y'}</strong> awaiting remote verification
            {overview.oldestUnverified ? ` · oldest queued ${formatRelativeTime(overview.oldestUnverified)}` : ''}.
          </div>
          <Link to="/transfers"><Button variant="secondary" size="sm">View queue</Button></Link>
        </Card>
      )}

      {/* Summary metric cards */}
      <div className="grid gap-4 md:grid-cols-3">
        <Card className="p-5">
          <div className="mb-3 flex items-center justify-between text-xs text-text-secondary">
            <span className="flex items-center gap-2"><Cloud className="h-4 w-4 text-accent" aria-hidden /> Google Drive</span>
            <span className="tabular-nums">{overview.driveLimitBytes > 0 ? `${drivePct}%` : '—'}</span>
          </div>
          <div className="mb-3 text-xl font-semibold tabular-nums">
            {formatBytes(overview.driveUsedBytes)}
            {overview.driveLimitBytes > 0 && (
              <span className="text-sm font-normal text-text-muted"> / {formatBytes(overview.driveLimitBytes)}</span>
            )}
          </div>
          <ProgressBar value={drivePct} tone={drivePct > 90 ? 'danger' : drivePct > 75 ? 'warning' : 'accent'} />
          <div className="mt-2 flex items-center justify-between text-[11px] text-text-muted">
            <span>Managed: {formatBytes(overview.managedBytes)}</span>
            <span>
              {forecast?.status === 'growing' && forecast.estimatedDaysRemaining != null
                ? `~${forecast.estimatedDaysRemaining}d remaining`
                : forecast?.status === 'stable'
                  ? 'Stable'
                  : 'Insufficient history'}
            </span>
          </div>
        </Card>

        <Card className="p-5">
          <div className="mb-3 flex items-center justify-between text-xs text-text-secondary">
            <span className="flex items-center gap-2"><HardDrive className="h-4 w-4 text-text-secondary" aria-hidden /> Local cache</span>
            <span className="tabular-nums">{cachePct}%</span>
          </div>
          <div className="mb-3 text-xl font-semibold tabular-nums">
            {formatBytes(overview.cacheUsedBytes)}
            <span className="text-sm font-normal text-text-muted"> / {formatBytes(overview.cacheTotalBytes)}</span>
          </div>
          <ProgressBar value={cachePct} tone={cachePct > 90 ? 'danger' : cachePct > 80 ? 'warning' : 'accent'} />
          <div className="mt-2 flex items-center justify-between text-[11px] text-text-muted">
            <span>Pending: {formatBytes(overview.pendingBytes)}</span>
            <span>Reserve: {formatBytes(overview.cacheHeadroom)}</span>
          </div>
        </Card>

        <Card className="p-5">
          <div className="mb-3 flex items-center gap-2 text-xs text-text-secondary">
            <CheckCircle2 className="h-4 w-4 text-success" aria-hidden />
            <span>Verified today</span>
          </div>
          <div className="text-2xl font-semibold tabular-nums">
            {overview.verifiedToday} backup{overview.verifiedToday === 1 ? '' : 's'}
          </div>
          <div className="mt-2 text-[11px] text-text-muted">
            {overview.bucketCount} bucket{overview.bucketCount === 1 ? '' : 's'} · {activeTransfers.length} queued/active
          </div>
        </Card>
      </div>

      {/* Transfer speed chart */}
      <Card className="p-5">
        <div className="mb-4 flex flex-wrap items-center justify-between gap-2">
          <div>
            <h2 className="text-sm font-semibold">Transfer speed</h2>
            <p className="sr-only">
              Historical upload average {formatRate(avgUp)}, download average {formatRate(avgDown)} over {safeHistory.length} samples.
            </p>
          </div>
          <Select
            aria-label="Chart time range"
            className="w-32"
            value={granularity}
            onChange={(e) => setGranularity(e.target.value as 'minute' | 'hour' | 'day')}
          >
            <option value="minute">Last hour</option>
            <option value="hour">Last 24h</option>
            <option value="day">Last 30d</option>
          </Select>
        </div>

        <div className="h-56 w-full" aria-hidden={chartData.length === 0}>
          {chartData.length === 0 ? (
            <div className="flex h-full items-center justify-center rounded-lg border border-dashed border-border-subtle text-xs text-text-muted">
              No transfer history samples recorded yet.
            </div>
          ) : (
            <ResponsiveContainer width="100%" height="100%">
              <AreaChart data={chartData} margin={{ top: 8, right: 8, left: -12, bottom: 0 }}>
                <defs>
                  <linearGradient id="hbUploadGrad" x1="0" y1="0" x2="0" y2="1">
                    <stop offset="5%" stopColor="var(--hb-accent)" stopOpacity={0.3} />
                    <stop offset="95%" stopColor="var(--hb-accent)" stopOpacity={0.02} />
                  </linearGradient>
                </defs>
                <CartesianGrid strokeDasharray="3 3" stroke="var(--hb-border)" vertical={false} />
                <XAxis dataKey="time" tick={{ fill: 'var(--hb-text-muted)', fontSize: 11 }} axisLine={false} tickLine={false} />
                <YAxis tick={{ fill: 'var(--hb-text-muted)', fontSize: 11 }} axisLine={false} tickLine={false} unit=" MB/s" />
                <Tooltip
                  contentStyle={{
                    backgroundColor: 'var(--hb-surface)',
                    borderColor: 'var(--hb-border)',
                    borderRadius: '8px',
                    fontSize: '12px',
                  }}
                />
                <Area type="monotone" dataKey="uploadMB" name="Upload (MB/s)" stroke="var(--hb-accent)" strokeWidth={2} fill="url(#hbUploadGrad)" />
                <Area type="monotone" dataKey="downloadMB" name="Download (MB/s)" stroke="var(--hb-success)" strokeWidth={1.5} fill="none" />
              </AreaChart>
            </ResponsiveContainer>
          )}
        </div>
        <div className="mt-3 flex flex-wrap items-center gap-5 text-xs text-text-secondary tabular-nums">
          <span className="flex items-center gap-2">
            <span className="h-2 w-2 rounded-full bg-accent" aria-hidden /> Upload (avg {formatRate(avgUp)})
          </span>
          <span className="flex items-center gap-2">
            <span className="h-2 w-2 rounded-full bg-success" aria-hidden /> Download (avg {formatRate(avgDown)})
          </span>
        </div>
      </Card>

      {/* Active transfers */}
      <Card className="p-5">
        <div className="mb-3 flex items-center justify-between">
          <h2 className="text-sm font-semibold">Active transfers</h2>
          <Link to="/transfers" className="text-xs text-accent hover:underline">View all</Link>
        </div>
        {activeTransfers.length === 0 ? (
          <p className="py-4 text-xs text-text-muted">No active or queued transfers.</p>
        ) : (
          <div className="space-y-3">
            {activeTransfers.slice(0, 5).map((j) => {
              const p = pct(j.bytesDone, j.bytesTotal);
              return (
                <div key={j.id} className="grid grid-cols-1 items-center gap-2 rounded-lg border border-border-subtle bg-canvas px-3 py-2.5 sm:grid-cols-12">
                  <div className="flex min-w-0 items-center gap-2 sm:col-span-4">
                    <FileArchive className="h-4 w-4 shrink-0 text-text-muted" aria-hidden />
                    <span className="truncate font-mono text-xs">{baseName(j.objectKey)}</span>
                  </div>
                  <div className="hidden sm:col-span-2 sm:block">
                    <span className="rounded bg-surface-elevated px-2 py-0.5 font-mono text-[11px] text-text-secondary">{j.bucketName || '—'}</span>
                  </div>
                  <div className="flex items-center gap-2 sm:col-span-3">
                    <ProgressBar value={p} tone={j.state === 'failed' ? 'danger' : 'accent'} />
                    <span className="w-9 text-right text-xs text-text-secondary tabular-nums">{p}%</span>
                  </div>
                  <div className="text-xs text-text-secondary tabular-nums sm:col-span-1 sm:text-right">{formatRate(j.rateBps)}</div>
                  <div className="text-xs text-text-muted tabular-nums sm:col-span-2 sm:text-right">{formatETA(j.bytesTotal, j.bytesDone, j.rateBps)}</div>
                </div>
              );
            })}
          </div>
        )}
      </Card>

      {/* Recent backups */}
      <Card className="p-5">
        <div className="mb-3 flex items-center justify-between">
          <h2 className="text-sm font-semibold">Recent backups</h2>
          <Link to="/files" className="text-xs text-accent hover:underline">Browse files</Link>
        </div>
        {recentBackups.length === 0 ? (
          <p className="py-4 text-xs text-text-muted">No backups uploaded yet.</p>
        ) : (
          <div className="divide-y divide-border-subtle">
            {recentBackups.slice(0, 8).map((o) => (
              <div key={o.generationId} className="flex flex-wrap items-center justify-between gap-2 py-2.5">
                <div className="flex min-w-0 items-center gap-2.5">
                  <FileArchive className="h-4 w-4 shrink-0 text-text-muted" aria-hidden />
                  <div className="min-w-0">
                    <div className="truncate font-mono text-xs text-text-primary">{baseName(o.key)}</div>
                    <div className="text-[11px] text-text-muted">{o.bucketName} · {formatBytes(o.sizeBytes)}</div>
                  </div>
                </div>
                <div className="flex items-center gap-3">
                  <StatusPill state={o.missingState !== 'ok' ? o.missingState : o.state} />
                  <span className="text-xs text-text-muted tabular-nums">{formatRelativeTime(o.verifiedAt ?? o.updatedAt)}</span>
                </div>
              </div>
            ))}
          </div>
        )}
      </Card>
    </div>
  );
}
