import { useCallback, useEffect, useState, type FormEvent } from 'react';
import { Database, Plus, Trash2 } from 'lucide-react';
import { api, APIError, type Bucket, type RetentionPreview } from '@/lib/api';
import { formatBytes, formatRelativeTime } from '@/lib/format';
import { Badge, Button, Card, EmptyState, Input, Label, Modal, Select } from '@/components/ui';

export function BucketsPage() {
  const [buckets, setBuckets] = useState<Bucket[]>([]);
  const [loading, setLoading] = useState(true);
  const [createOpen, setCreateOpen] = useState(false);
  const [deleteTarget, setDeleteTarget] = useState<Bucket | null>(null);
  const [preview, setPreview] = useState<RetentionPreview | null>(null);
  const [error, setError] = useState('');

  const [name, setName] = useState('');
  const [ackMode, setAckMode] = useState<'remote' | 'local'>('remote');
  const [quotaGB, setQuotaGB] = useState('0');
  const [inactivityHours, setInactivityHours] = useState('0');
  const [cacheHours, setCacheHours] = useState('24');

  const load = useCallback(async () => {
    try {
      setBuckets(await api<Bucket[]>('/api/buckets'));
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to load buckets');
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    const id = requestAnimationFrame(() => { void load(); });
    return () => cancelAnimationFrame(id);
  }, [load]);

  async function handleCreate(e: FormEvent) {
    e.preventDefault();
    setError('');
    try {
      await api('/api/buckets', {
        method: 'POST',
        body: JSON.stringify({
          name: name.trim().toLowerCase(),
          ackMode,
          quotaBytes: Math.max(0, Math.round(Number(quotaGB) * 1024 * 1024 * 1024)),
          inactivitySeconds: Math.max(0, Math.round(Number(inactivityHours) * 3600)),
          cacheRetentionSeconds: Math.max(3600, Math.round(Number(cacheHours) * 3600)),
          region: 'us-east-1',
        }),
      });
      setCreateOpen(false);
      setName('');
      await load();
    } catch (err) {
      setError(err instanceof APIError ? err.message : 'Failed to create bucket');
    }
  }

  async function handleDelete() {
    if (!deleteTarget) return;
    try {
      await api(`/api/buckets/${deleteTarget.id}`, { method: 'DELETE' });
      setDeleteTarget(null);
      await load();
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Delete failed');
    }
  }

  async function handlePreviewRetention(b: Bucket) {
    const p = await api<RetentionPreview>(`/api/buckets/${b.id}/retention-preview`);
    setPreview(p);
  }

  return (
    <div className="space-y-6">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h1 className="text-[28px] font-semibold tracking-tight">Buckets</h1>
          <p className="text-xs text-text-secondary">Each bucket maps to a readable folder in your Google Drive root.</p>
        </div>
        <Button variant="primary" onClick={() => setCreateOpen(true)}>
          <Plus className="h-4 w-4" aria-hidden />
          New bucket
        </Button>
      </div>

      {error && <div className="rounded-lg border border-danger/30 bg-danger-soft p-3 text-xs text-danger">{error}</div>}

      {!loading && buckets.length === 0 ? (
        <EmptyState
          icon={<Database className="h-8 w-8" />}
          title="No buckets yet"
          description="Create distinct buckets for AMP and Coolify to isolate permissions, quotas, and backup policies."
          action={<Button variant="primary" onClick={() => setCreateOpen(true)}>Create first bucket</Button>}
        />
      ) : (
        <div className="grid gap-4 md:grid-cols-2">
          {buckets.map((b) => (
            <Card key={b.id} className="flex flex-col justify-between p-5">
              <div>
                <div className="flex items-start justify-between gap-2">
                  <div>
                    <h2 className="font-mono text-base font-semibold">{b.name}</h2>
                    <p className="mt-0.5 text-xs text-text-muted">Region: {b.region}</p>
                  </div>
                  <Badge tone={b.ackMode === 'remote' ? 'success' : 'warning'}>
                    {b.ackMode === 'remote' ? 'Remote verified' : 'Local ack (risk)'}
                  </Badge>
                </div>

                <dl className="mt-4 grid grid-cols-2 gap-3 text-xs">
                  <div>
                    <dt className="text-text-muted">Objects</dt>
                    <dd className="font-medium tabular-nums">{b.objectCount}</dd>
                  </div>
                  <div>
                    <dt className="text-text-muted">Used / Quota</dt>
                    <dd className="font-medium tabular-nums">
                      {formatBytes(b.usedBytes)} / {b.quotaBytes > 0 ? formatBytes(b.quotaBytes) : 'Unlimited'}
                    </dd>
                  </div>
                  <div>
                    <dt className="text-text-muted">Last verified</dt>
                    <dd className="font-medium">{formatRelativeTime(b.lastVerifiedBackupAt)}</dd>
                  </div>
                  <div>
                    <dt className="text-text-muted">Inactivity alert</dt>
                    <dd className="font-medium">{b.inactivitySeconds > 0 ? `${Math.round(b.inactivitySeconds / 3600)}h` : 'Off'}</dd>
                  </div>
                </dl>
              </div>

              <div className="mt-5 flex flex-wrap items-center justify-end gap-2 border-t border-border-subtle pt-3">
                <Button variant="secondary" size="sm" onClick={() => void handlePreviewRetention(b)}>
                  Retention preview
                </Button>
                <Button variant="danger" size="sm" onClick={() => setDeleteTarget(b)}>
                  <Trash2 className="h-3.5 w-3.5" aria-hidden />
                  Delete
                </Button>
              </div>
            </Card>
          ))}
        </div>
      )}

      <Modal open={createOpen} title="Create bucket" onClose={() => setCreateOpen(false)}>
        <form onSubmit={handleCreate} className="space-y-4">
          <div>
            <Label htmlFor="bkt-name">Bucket name</Label>
            <Input id="bkt-name" placeholder="amp" value={name} onChange={(e) => setName(e.target.value)} required />
          </div>
          <div>
            <Label htmlFor="bkt-ack">Acknowledgement policy</Label>
            <Select id="bkt-ack" value={ackMode} onChange={(e) => setAckMode(e.target.value as 'remote' | 'local')}>
              <option value="remote">Remote verified (recommended — zero unverified 200 OK)</option>
              <option value="local">Local acknowledgement (fast; loses pending bytes if cache fails)</option>
            </Select>
            {ackMode === 'local' && (
              <p className="mt-1.5 rounded bg-warning-soft p-2 text-[11px] text-warning">
                Warning: A locally acknowledged backup is NOT off-site until Drive verification completes.
              </p>
            )}
          </div>
          <div className="grid grid-cols-3 gap-3">
            <div>
              <Label htmlFor="bkt-quota">Quota (GB, 0=none)</Label>
              <Input id="bkt-quota" type="number" min="0" value={quotaGB} onChange={(e) => setQuotaGB(e.target.value)} />
            </div>
            <div>
              <Label htmlFor="bkt-cache">Cache (hours)</Label>
              <Input id="bkt-cache" type="number" min="1" value={cacheHours} onChange={(e) => setCacheHours(e.target.value)} />
            </div>
            <div>
              <Label htmlFor="bkt-inact">Inactivity (h)</Label>
              <Input id="bkt-inact" type="number" min="0" value={inactivityHours} onChange={(e) => setInactivityHours(e.target.value)} />
            </div>
          </div>
          <div className="flex justify-end gap-2 pt-2">
            <Button type="button" variant="secondary" onClick={() => setCreateOpen(false)}>Cancel</Button>
            <Button type="submit" variant="primary">Create bucket</Button>
          </div>
        </form>
      </Modal>

      <Modal open={!!deleteTarget} title="Delete bucket?" onClose={() => setDeleteTarget(null)}>
        {deleteTarget && (
          <div className="space-y-4">
            <p className="text-sm text-text-secondary">
              This removes bucket <code className="font-mono text-text-primary">{deleteTarget.name}</code> ({deleteTarget.objectCount} cataloged object{deleteTarget.objectCount === 1 ? '' : 's'}) from Havnbyte. Existing files in Google Drive are never permanently purged automatically.
            </p>
            <div className="flex justify-end gap-2">
              <Button variant="secondary" onClick={() => setDeleteTarget(null)}>Cancel</Button>
              <Button variant="danger" onClick={() => void handleDelete()}>Remove bucket</Button>
            </div>
          </div>
        )}
      </Modal>

      <Modal open={!!preview} title="Retention preview" onClose={() => setPreview(null)}>
        {preview && (
          <div className="space-y-3 text-xs">
            <p className="text-text-secondary">
              Bucket <code className="font-mono text-text-primary">{preview.bucketName}</code>: {preview.affectedCount} object(s) would move to Google Drive trash ({formatBytes(preview.reclaimBytes)}). {preview.protectedActive} active/pending object(s) stay protected.
            </p>
            {preview.sampleKeys && preview.sampleKeys.length > 0 && (
              <ul className="max-h-40 space-y-1 overflow-y-auto rounded-lg border border-border-subtle bg-canvas p-2 font-mono">
                {preview.sampleKeys.map((k) => <li key={k}>{k}</li>)}
              </ul>
            )}
            <div className="flex justify-end gap-2 pt-2">
              <Button variant="secondary" onClick={() => setPreview(null)}>Close</Button>
              {preview.affectedCount > 0 && (
                <Button
                  variant="danger"
                  onClick={async () => {
                    await api(`/api/buckets/${preview.bucketId}/retention-apply`, { method: 'POST' });
                    setPreview(null);
                    await load();
                  }}
                >
                  Move {preview.affectedCount} to trash
                </Button>
              )}
            </div>
          </div>
        )}
      </Modal>
    </div>
  );
}
