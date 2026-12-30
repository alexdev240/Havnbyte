import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { Download, FileArchive, RotateCcw, Search, Trash2 } from 'lucide-react';
import { api, type Bucket, type ObjectSummary } from '@/lib/api';
import { baseName, formatBytes, formatRelativeTime, formatTimestamp } from '@/lib/format';
import { Button, Card, EmptyState, Input, Modal, Select, StatusPill } from '@/components/ui';

export function FilesPage() {
  const [buckets, setBuckets] = useState<Bucket[]>([]);
  const [selectedBucketId, setSelectedBucketId] = useState<string>('');
  const [files, setFiles] = useState<ObjectSummary[]>([]);
  const [search, setSearch] = useState('');
  const [sortBy, setSortBy] = useState<'name' | 'size' | 'date'>('date');
  const [selectedIds, setSelectedIds] = useState<Set<string>>(new Set());
  const [activeFile, setActiveFile] = useState<ObjectSummary | null>(null);
  const [bulkConfirm, setBulkConfirm] = useState(false);
  const searchRef = useRef<HTMLInputElement>(null);

  const loadBuckets = useCallback(async () => {
    const b = await api<Bucket[]>('/api/buckets');
    setBuckets(b);
  }, []);

  const loadFiles = useCallback(async () => {
    const q = new URLSearchParams();
    if (selectedBucketId) q.set('bucketId', selectedBucketId);
    if (search.trim()) q.set('search', search.trim());
    setFiles(await api<ObjectSummary[]>(`/api/files?${q.toString()}`));
  }, [selectedBucketId, search]);

  useEffect(() => {
    const id = requestAnimationFrame(() => { void loadBuckets(); });
    return () => cancelAnimationFrame(id);
  }, [loadBuckets]);

  useEffect(() => {
    const id = requestAnimationFrame(() => { void loadFiles(); });
    return () => cancelAnimationFrame(id);
  }, [loadFiles]);

  // Keyboard shortcut "/" focuses search input.
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === '/' && document.activeElement?.tagName !== 'INPUT' && document.activeElement?.tagName !== 'TEXTAREA') {
        e.preventDefault();
        searchRef.current?.focus();
      }
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, []);

  const sorted = useMemo(() => {
    const cp = [...files];
    cp.sort((a, b) => {
      if (sortBy === 'name') return a.key.localeCompare(b.key);
      if (sortBy === 'size') return b.sizeBytes - a.sizeBytes;
      return b.updatedAt - a.updatedAt;
    });
    return cp;
  }, [files, sortBy]);

  const toggleSelect = (id: string) => {
    setSelectedIds((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  };

  async function handleBulkTrash() {
    const items = files
      .filter((f) => selectedIds.has(f.objectId))
      .map((f) => ({ bucket: f.bucketName, key: f.key }));
    await api('/api/files/trash', { method: 'POST', body: JSON.stringify({ items }) });
    setSelectedIds(new Set());
    setBulkConfirm(false);
    await loadFiles();
  }

  async function handleRestoreMissing(obj: ObjectSummary) {
    await api(`/api/files/${obj.objectId}/restore`, { method: 'POST' });
    setActiveFile(null);
    await loadFiles();
  }

  const downloadUrl = (o: ObjectSummary) =>
    `/api/files/download?bucket=${encodeURIComponent(o.bucketName)}&key=${encodeURIComponent(o.key)}`;

  return (
    <div className="space-y-5">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <h1 className="text-[28px] font-semibold tracking-tight">Files</h1>
          <p className="text-xs text-text-muted">
            Buckets / {selectedBucketId ? buckets.find((b) => b.id === selectedBucketId)?.name ?? '…' : 'All'}
          </p>
        </div>
        {selectedIds.size > 0 && (
          <Button variant="danger" size="sm" onClick={() => setBulkConfirm(true)}>
            <Trash2 className="h-3.5 w-3.5" aria-hidden />
            Move {selectedIds.size} to trash
          </Button>
        )}
      </div>

      <div className="flex flex-col gap-2 sm:flex-row">
        <div className="relative flex-1">
          <Search className="pointer-events-none absolute top-2.5 left-3 h-4 w-4 text-text-muted" aria-hidden />
          <Input
            ref={searchRef}
            placeholder="Search files… (/)"
            className="pl-9"
            value={search}
            onChange={(e) => setSearch(e.target.value)}
            aria-label="Search files"
          />
        </div>
        <Select className="sm:w-44" aria-label="Filter by bucket" value={selectedBucketId} onChange={(e) => setSelectedBucketId(e.target.value)}>
          <option value="">All buckets</option>
          {buckets.map((b) => <option key={b.id} value={b.id}>{b.name}</option>)}
        </Select>
        <Select className="sm:w-36" aria-label="Sort files" value={sortBy} onChange={(e) => setSortBy(e.target.value as 'name' | 'size' | 'date')}>
          <option value="date">Newest</option>
          <option value="name">Name</option>
          <option value="size">Size</option>
        </Select>
      </div>

      {sorted.length === 0 ? (
        <EmptyState
          icon={<FileArchive className="h-8 w-8" />}
          title="No matching files"
          description="Backups uploaded via AMP, Coolify, or any S3 client will appear here with verification status and checksums."
        />
      ) : (
        <Card className="divide-y divide-border-subtle">
          {sorted.map((o) => (
            <div key={o.objectId} className="flex items-center gap-3 px-4 py-3 hover:bg-surface-hover">
              <input
                type="checkbox"
                checked={selectedIds.has(o.objectId)}
                onChange={() => toggleSelect(o.objectId)}
                aria-label={`Select ${o.key}`}
                className="h-4 w-4 accent-indigo-600"
              />
              <button
                type="button"
                onClick={() => setActiveFile(o)}
                className="flex min-w-0 flex-1 items-center gap-3 text-left"
              >
                <FileArchive className="h-4 w-4 shrink-0 text-text-muted" aria-hidden />
                <div className="min-w-0 flex-1">
                  <div className="truncate font-mono text-xs font-medium text-text-primary">{baseName(o.key)}</div>
                  <div className="truncate text-[11px] text-text-muted">
                    {o.bucketName} · {formatBytes(o.sizeBytes)} · {formatRelativeTime(o.verifiedAt ?? o.updatedAt)}
                  </div>
                </div>
              </button>
              <div className="hidden sm:block">
                <StatusPill state={o.missingState !== 'ok' ? o.missingState : o.state} />
              </div>
              <a href={downloadUrl(o)} aria-label={`Download ${o.key}`}>
                <Button variant="ghost" size="icon"><Download className="h-4 w-4" /></Button>
              </a>
            </div>
          ))}
        </Card>
      )}

      {/* Detail sheet */}
      <Modal open={!!activeFile} title={activeFile ? baseName(activeFile.key) : 'File details'} onClose={() => setActiveFile(null)}>
        {activeFile && (
          <div className="space-y-4">
            <StatusPill state={activeFile.missingState !== 'ok' ? activeFile.missingState : activeFile.state} />
            <dl className="space-y-2.5 rounded-lg border border-border-subtle bg-canvas p-3 text-xs">
              <div className="flex justify-between gap-2">
                <dt className="text-text-muted">Bucket</dt>
                <dd className="font-mono">{activeFile.bucketName}</dd>
              </div>
              <div className="flex justify-between gap-2">
                <dt className="text-text-muted">Key</dt>
                <dd className="max-w-[260px] truncate font-mono">{activeFile.key}</dd>
              </div>
              <div className="flex justify-between gap-2">
                <dt className="text-text-muted">Size</dt>
                <dd className="tabular-nums">{formatBytes(activeFile.sizeBytes)}</dd>
              </div>
              <div className="flex justify-between gap-2">
                <dt className="text-text-muted">Generation</dt>
                <dd className="font-mono">v{activeFile.genNumber}</dd>
              </div>
              <div className="flex justify-between gap-2">
                <dt className="text-text-muted">SHA-256</dt>
                <dd className="max-w-[220px] truncate font-mono" title={activeFile.sha256}>{activeFile.sha256 || '—'}</dd>
              </div>
              <div className="flex justify-between gap-2">
                <dt className="text-text-muted">Verified at</dt>
                <dd>{formatTimestamp(activeFile.verifiedAt)}</dd>
              </div>
              <div className="flex justify-between gap-2">
                <dt className="text-text-muted">Cached locally</dt>
                <dd>{activeFile.cachedLocally ? 'Yes' : 'Drive only'}</dd>
              </div>
            </dl>
            <div className="flex flex-wrap gap-2">
              <a href={downloadUrl(activeFile)} className="flex-1">
                <Button variant="primary" className="w-full">
                  <Download className="h-4 w-4" aria-hidden />
                  Download
                </Button>
              </a>
              {activeFile.missingState === 'trashed' && (
                <Button variant="secondary" className="flex-1" onClick={() => void handleRestoreMissing(activeFile)}>
                  <RotateCcw className="h-4 w-4" aria-hidden />
                  Restore from trash
                </Button>
              )}
            </div>
          </div>
        )}
      </Modal>

      <Modal open={bulkConfirm} title="Move selected files to Drive trash?" onClose={() => setBulkConfirm(false)}>
        <div className="space-y-4">
          <p className="text-xs text-text-secondary">
            These {selectedIds.size} object(s) will be moved to Google Drive trash (never permanently purged):
          </p>
          <ul className="max-h-40 space-y-1 overflow-y-auto rounded-lg border border-border-subtle bg-canvas p-2 font-mono text-xs">
            {files.filter((f) => selectedIds.has(f.objectId)).map((f) => (
              <li key={f.objectId}>{f.bucketName}/{f.key}</li>
            ))}
          </ul>
          <div className="flex justify-end gap-2">
            <Button variant="secondary" onClick={() => setBulkConfirm(false)}>Cancel</Button>
            <Button variant="danger" onClick={() => void handleBulkTrash()}>Move to trash</Button>
          </div>
        </div>
      </Modal>
    </div>
  );
}
