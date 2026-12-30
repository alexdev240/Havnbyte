import { useCallback, useEffect, useState, type FormEvent } from 'react';
import { Check, Copy, KeyRound, Plus, RotateCw, Trash2 } from 'lucide-react';
import { api, type AccessKey, type Bucket, type BucketGrant } from '@/lib/api';
import { formatRelativeTime } from '@/lib/format';
import { Badge, Button, Card, EmptyState, Input, Label, Modal } from '@/components/ui';

export function AccessKeysPage() {
  const [keys, setKeys] = useState<AccessKey[]>([]);
  const [buckets, setBuckets] = useState<Bucket[]>([]);
  const [createOpen, setCreateOpen] = useState(false);
  const [name, setName] = useState('');
  const [grants, setGrants] = useState<Record<string, { read: boolean; write: boolean; delete: boolean }>>({});
  const [revealed, setRevealed] = useState<{ accessKeyId: string; secretKey: string; name: string } | null>(null);
  const [copiedField, setCopiedField] = useState('');

  const load = useCallback(async () => {
    const [ks, bs] = await Promise.all([api<AccessKey[]>('/api/keys'), api<Bucket[]>('/api/buckets')]);
    setKeys(ks);
    setBuckets(bs);
  }, []);

  useEffect(() => {
    const id = requestAnimationFrame(() => { void load(); });
    return () => cancelAnimationFrame(id);
  }, [load]);

  function openCreate() {
    const init: Record<string, { read: boolean; write: boolean; delete: boolean }> = {};
    for (const b of buckets) init[b.id] = { read: false, write: false, delete: false };
    setGrants(init);
    setName('');
    setCreateOpen(true);
  }

  async function handleCreate(e: FormEvent) {
    e.preventDefault();
    const list: BucketGrant[] = Object.entries(grants)
      .filter(([, g]) => g.read || g.write || g.delete)
      .map(([bucketId, g]) => ({ bucketId, canRead: g.read, canWrite: g.write, canDelete: g.delete }));
    const res = await api<{ key: AccessKey; secretKey: string }>('/api/keys', {
      method: 'POST',
      body: JSON.stringify({ name: name.trim(), grants: list }),
    });
    setCreateOpen(false);
    setRevealed({ accessKeyId: res.key.accessKeyId, secretKey: res.secretKey, name: res.key.name });
    await load();
  }

  async function handleRotate(k: AccessKey) {
    const res = await api<{ key: AccessKey; secretKey: string }>(`/api/keys/${k.id}/rotate`, { method: 'POST' });
    setRevealed({ accessKeyId: res.key.accessKeyId, secretKey: res.secretKey, name: res.key.name });
    await load();
  }

  async function handleRevoke(k: AccessKey) {
    await api(`/api/keys/${k.id}/revoke`, { method: 'POST' });
    await load();
  }

  const copy = (field: string, val: string) => {
    void navigator.clipboard.writeText(val);
    setCopiedField(field);
    setTimeout(() => setCopiedField(''), 1600);
  };

  return (
    <div className="space-y-5">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h1 className="text-[28px] font-semibold tracking-tight">Access Keys</h1>
          <p className="text-xs text-text-secondary">Issue independent per-bucket credentials for AMP, Coolify, and recovery tools.</p>
        </div>
        <Button variant="primary" onClick={openCreate}>
          <Plus className="h-4 w-4" aria-hidden />
          New key
        </Button>
      </div>

      {keys.length === 0 ? (
        <EmptyState
          icon={<KeyRound className="h-8 w-8" />}
          title="No access keys"
          description="Create a named S3 key pair scoped only to the buckets each client needs."
          action={<Button variant="primary" onClick={openCreate}>Issue first key</Button>}
        />
      ) : (
        <div className="space-y-3">
          {keys.map((k) => (
            <Card key={k.id} className="p-4">
              <div className="flex flex-wrap items-start justify-between gap-3">
                <div>
                  <div className="flex items-center gap-2">
                    <span className="text-sm font-semibold">{k.name}</span>
                    {k.revokedAt ? <Badge tone="danger">Revoked</Badge> : <Badge tone="success">Active</Badge>}
                  </div>
                  <div className="mt-1 font-mono text-xs text-text-secondary">
                    {k.accessKeyId} · secret {k.secretPrefix}••••••
                  </div>
                  <div className="mt-1 text-[11px] text-text-muted">
                    Created {formatRelativeTime(k.createdAt)} · Last used {formatRelativeTime(k.lastUsedAt)}
                  </div>
                </div>
                {!k.revokedAt && (
                  <div className="flex items-center gap-2">
                    <Button variant="secondary" size="sm" onClick={() => void handleRotate(k)}>
                      <RotateCw className="h-3.5 w-3.5" aria-hidden />
                      Rotate
                    </Button>
                    <Button variant="danger" size="sm" onClick={() => void handleRevoke(k)}>
                      <Trash2 className="h-3.5 w-3.5" aria-hidden />
                      Revoke
                    </Button>
                  </div>
                )}
              </div>

              {k.grants && k.grants.length > 0 && (
                <div className="mt-3 flex flex-wrap gap-2 border-t border-border-subtle pt-3">
                  {k.grants.map((g) => (
                    <span key={g.bucketId} className="rounded-md bg-surface-elevated px-2.5 py-1 font-mono text-[11px] text-text-secondary">
                      {g.bucketName || g.bucketId}: {[g.canRead && 'read', g.canWrite && 'write', g.canDelete && 'delete'].filter(Boolean).join('/')}
                    </span>
                  ))}
                </div>
              )}
            </Card>
          ))}
        </div>
      )}

      <Modal open={createOpen} title="Create access key" onClose={() => setCreateOpen(false)}>
        <form onSubmit={handleCreate} className="space-y-4">
          <div>
            <Label htmlFor="key-name">Credential name</Label>
            <Input id="key-name" placeholder="coolify-db" value={name} onChange={(e) => setName(e.target.value)} required />
          </div>
          <div>
            <Label>Per-bucket permissions</Label>
            {buckets.length === 0 ? (
              <p className="text-xs text-text-muted">Create a bucket first to assign grants.</p>
            ) : (
              <div className="divide-y divide-border-subtle rounded-lg border border-border-subtle">
                {buckets.map((b) => {
                  const g = grants[b.id] ?? { read: false, write: false, delete: false };
                  return (
                    <div key={b.id} className="flex flex-wrap items-center justify-between gap-2 px-3 py-2 text-xs">
                      <span className="font-mono font-medium">{b.name}</span>
                      <div className="flex items-center gap-3">
                        {(['read', 'write', 'delete'] as const).map((perm) => (
                          <label key={perm} className="flex items-center gap-1.5 capitalize">
                            <input
                              type="checkbox"
                              checked={g[perm]}
                              onChange={(e) =>
                                setGrants((prev) => ({
                                  ...prev,
                                  [b.id]: { ...g, [perm]: e.target.checked },
                                }))
                              }
                            />
                            {perm}
                          </label>
                        ))}
                      </div>
                    </div>
                  );
                })}
              </div>
            )}
          </div>
          <div className="flex justify-end gap-2">
            <Button type="button" variant="secondary" onClick={() => setCreateOpen(false)}>Cancel</Button>
            <Button type="submit" variant="primary">Create key</Button>
          </div>
        </form>
      </Modal>

      <Modal open={!!revealed} title="Save secret key now" onClose={() => setRevealed(null)}>
        {revealed && (
          <div className="space-y-3">
            <p className="text-xs text-text-secondary">
              This secret key for <strong>{revealed.name}</strong> is shown once and stored encrypted at rest.
            </p>
            <div className="flex items-center justify-between rounded-lg border border-border-subtle bg-canvas px-3 py-2">
              <div className="min-w-0">
                <div className="text-[11px] text-text-muted">Access Key ID</div>
                <div className="truncate font-mono text-xs">{revealed.accessKeyId}</div>
              </div>
              <Button variant="ghost" size="icon" onClick={() => copy('ak', revealed.accessKeyId)} aria-label="Copy access key">
                {copiedField === 'ak' ? <Check className="h-3.5 w-3.5 text-success" /> : <Copy className="h-3.5 w-3.5" />}
              </Button>
            </div>
            <div className="flex items-center justify-between rounded-lg border border-border-subtle bg-canvas px-3 py-2">
              <div className="min-w-0">
                <div className="text-[11px] text-text-muted">Secret Access Key</div>
                <div className="truncate font-mono text-xs">{revealed.secretKey}</div>
              </div>
              <Button variant="ghost" size="icon" onClick={() => copy('sk', revealed.secretKey)} aria-label="Copy secret key">
                {copiedField === 'sk' ? <Check className="h-3.5 w-3.5 text-success" /> : <Copy className="h-3.5 w-3.5" />}
              </Button>
            </div>
            <Button variant="primary" className="w-full" onClick={() => setRevealed(null)}>I have saved this secret</Button>
          </div>
        )}
      </Modal>
    </div>
  );
}
