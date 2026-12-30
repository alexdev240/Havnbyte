import { useCallback, useEffect, useState } from 'react';
import { Activity, AlertTriangle, Search } from 'lucide-react';
import { api, type AuditEvent, type Incident } from '@/lib/api';
import { formatTimestamp } from '@/lib/format';
import { Badge, Card, EmptyState, Input } from '@/components/ui';

export function ActivityPage() {
  const [events, setEvents] = useState<AuditEvent[]>([]);
  const [incidents, setIncidents] = useState<Incident[]>([]);
  const [filter, setFilter] = useState('');

  const load = useCallback(async () => {
    const [ev, inc] = await Promise.all([
      api<AuditEvent[]>(`/api/activity?filter=${encodeURIComponent(filter)}`),
      api<Incident[]>('/api/incidents'),
    ]);
    setEvents(ev);
    setIncidents(inc);
  }, [filter]);

  useEffect(() => {
    const id = requestAnimationFrame(() => { void load(); });
    return () => cancelAnimationFrame(id);
  }, [load]);

  return (
    <div className="space-y-6">
      <div>
        <h1 className="text-[28px] font-semibold tracking-tight">Activity</h1>
        <p className="text-xs text-text-secondary">Redacted operational audit trail and deduplicated incidents.</p>
      </div>

      {incidents.length > 0 && (
        <section className="space-y-2">
          <h2 className="text-sm font-semibold">Incidents</h2>
          <div className="space-y-2">
            {incidents.map((inc) => (
              <Card key={inc.id} className="flex flex-wrap items-start justify-between gap-3 p-4">
                <div className="flex items-start gap-2.5">
                  <AlertTriangle className={`mt-0.5 h-4 w-4 shrink-0 ${inc.state === 'open' ? 'text-danger' : 'text-success'}`} aria-hidden />
                  <div>
                    <div className="text-sm font-medium">{inc.title}</div>
                    <div className="text-xs text-text-secondary">{inc.detail}</div>
                    <div className="mt-1 text-[11px] text-text-muted">
                      Seen {inc.count}× · Last {formatTimestamp(inc.lastSeenAt)}
                    </div>
                  </div>
                </div>
                <Badge tone={inc.state === 'open' ? (inc.severity === 'critical' ? 'danger' : 'warning') : 'success'}>
                  {inc.state}
                </Badge>
              </Card>
            ))}
          </div>
        </section>
      )}

      <section className="space-y-3">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <h2 className="text-sm font-semibold">Audit log</h2>
          <div className="relative w-full sm:w-64">
            <Search className="pointer-events-none absolute top-2.5 left-3 h-4 w-4 text-text-muted" aria-hidden />
            <Input
              placeholder="Filter action…"
              className="pl-9"
              value={filter}
              onChange={(e) => setFilter(e.target.value)}
            />
          </div>
        </div>

        {events.length === 0 ? (
          <EmptyState
            icon={<Activity className="h-8 w-8" />}
            title="No audit events"
            description="Authentication, configuration changes, key operations, and verified backup commits are logged here."
          />
        ) : (
          <Card className="divide-y divide-border-subtle">
            {events.map((e) => (
              <div key={e.id} className="flex flex-wrap items-center justify-between gap-2 px-4 py-2.5 text-xs">
                <div className="min-w-0">
                  <span className="font-mono font-medium text-text-primary">{e.action}</span>
                  <span className="ml-2 text-text-muted">{e.actorType}:{e.actorId} → {e.targetType}:{e.targetId}</span>
                </div>
                <div className="flex items-center gap-2">
                  <Badge tone={e.result === 'ok' ? 'success' : 'danger'}>{e.result}</Badge>
                  <span className="text-text-muted tabular-nums">{formatTimestamp(e.ts)}</span>
                </div>
              </div>
            ))}
          </Card>
        )}
      </section>
    </div>
  );
}
