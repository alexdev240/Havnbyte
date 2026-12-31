import { useState, type FormEvent } from 'react';
import { api, APIError, setCSRFToken, type AuthMe, type Bucket, type SetupStatus } from '@/lib/api';
import { Button, Card, Input, Label, Select } from '@/components/ui';
import { AlertCircle, Check, CheckCircle2, Copy } from 'lucide-react';

function CopyField({ label, value, mono = true }: { label: string; value: string; mono?: boolean }) {
  const [copied, setCopied] = useState(false);
  return (
    <div className="flex items-center justify-between gap-2 rounded-lg border border-border-subtle bg-canvas px-3 py-2">
      <div className="min-w-0">
        <div className="text-[11px] text-text-muted">{label}</div>
        <div className={`truncate text-xs text-text-primary ${mono ? 'font-mono' : ''}`}>{value}</div>
      </div>
      <Button
        type="button"
        variant="ghost"
        size="icon"
        aria-label={`Copy ${label}`}
        onClick={() => {
          void navigator.clipboard.writeText(value);
          setCopied(true);
          setTimeout(() => setCopied(false), 1800);
        }}
      >
        {copied ? <Check className="h-3.5 w-3.5 text-success" /> : <Copy className="h-3.5 w-3.5" />}
      </Button>
    </div>
  );
}

export function SetupWizardPage({
  setup,
  onClaimed,
  onFinished,
}: {
  setup: SetupStatus;
  onClaimed: (me: AuthMe) => void;
  onFinished: () => void;
}) {
  const [step, setStep] = useState<'claim' | 'bucket' | 'key' | 'done'>(setup.claimed ? 'bucket' : 'claim');
  const [claimToken, setClaimToken] = useState('');
  const [username, setUsername] = useState('owner');
  const [password, setPassword] = useState('');
  const [bucketName, setBucketName] = useState('amp');
  const [ackMode, setAckMode] = useState<'remote' | 'local'>('remote');
  const [createdBucket, setCreatedBucket] = useState<Bucket | null>(null);
  const [keyName, setKeyName] = useState('amp-backups');
  const [createdKey, setCreatedKey] = useState<{ accessKeyId: string; secretKey: string } | null>(null);
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);

  async function handleClaim(e: FormEvent) {
    e.preventDefault();
    setError('');
    setBusy(true);
    try {
      const me = await api<AuthMe>('/api/setup/claim', {
        method: 'POST',
        body: JSON.stringify({ claimToken: claimToken.trim(), username: username.trim(), password }),
      });
      setCSRFToken(me.csrfToken);
      onClaimed(me);
      setStep('bucket');
    } catch (err) {
      setError(err instanceof APIError ? err.message : 'Claim failed');
    } finally {
      setBusy(false);
    }
  }

  async function handleBucket(e: FormEvent) {
    e.preventDefault();
    setError('');
    setBusy(true);
    try {
      const b = await api<Bucket>('/api/buckets', {
        method: 'POST',
        body: JSON.stringify({ name: bucketName.trim().toLowerCase(), ackMode, region: 'us-east-1' }),
      });
      setCreatedBucket(b);
      setStep('key');
    } catch (err) {
      setError(err instanceof APIError ? err.message : 'Bucket creation failed');
    } finally {
      setBusy(false);
    }
  }

  async function handleKey(e: FormEvent) {
    e.preventDefault();
    if (!createdBucket) return;
    setError('');
    setBusy(true);
    try {
      const res = await api<{ key: { accessKeyId: string }; secretKey: string }>('/api/keys', {
        method: 'POST',
        body: JSON.stringify({
          name: keyName.trim(),
          grants: [{ bucketId: createdBucket.id, canRead: true, canWrite: true, canDelete: true }],
        }),
      });
      setCreatedKey({ accessKeyId: res.key.accessKeyId, secretKey: res.secretKey });
      setStep('done');
    } catch (err) {
      setError(err instanceof APIError ? err.message : 'Key creation failed');
    } finally {
      setBusy(false);
    }
  }

  return (
    <main className="flex min-h-screen items-center justify-center bg-canvas px-4 py-10">
      <Card className="w-full max-w-lg p-6 sm:p-8">
        <div className="mb-6 flex items-center gap-3">
          <img src="/logo-64.png" alt="Havnbyte" width={36} height={36} />
          <div>
            <h1 className="text-lg font-semibold tracking-tight">Set up Havnbyte</h1>
            <p className="text-xs text-text-secondary">
              {step === 'claim' && 'Step 1 of 4 · Claim ownership'}
              {step === 'bucket' && 'Step 2 of 4 · Create your first bucket'}
              {step === 'key' && 'Step 3 of 4 · Issue an S3 access key'}
              {step === 'done' && 'Step 4 of 4 · Connection details (save secret now)'}
            </p>
          </div>
        </div>

        {error && (
          <div className="mb-4 flex items-start gap-2 rounded-lg border border-danger/30 bg-danger-soft p-3 text-xs text-danger" role="alert">
            <AlertCircle className="mt-0.5 h-3.5 w-3.5 shrink-0" aria-hidden />
            <span>{error}</span>
          </div>
        )}

        {step === 'claim' && (
          <form onSubmit={handleClaim} className="space-y-4">
            <p className="text-xs text-text-secondary">
              Enter the one-time claim token printed by the installer or stored in <code className="font-mono">claim.token</code>.
            </p>
            <div>
              <Label htmlFor="claim-token">One-time claim token</Label>
              <Input id="claim-token" className="font-mono" value={claimToken} onChange={(e) => setClaimToken(e.target.value)} required />
            </div>
            <div>
              <Label htmlFor="claim-user">Administrator username</Label>
              <Input id="claim-user" value={username} onChange={(e) => setUsername(e.target.value)} required />
            </div>
            <div>
              <Label htmlFor="claim-pass">Administrator password (min 10 characters)</Label>
              <Input id="claim-pass" type="password" value={password} onChange={(e) => setPassword(e.target.value)} minLength={10} required />
            </div>
            <Button type="submit" variant="primary" className="w-full" disabled={busy}>
              {busy ? 'Claiming…' : 'Claim instance & continue'}
            </Button>
          </form>
        )}

        {step === 'bucket' && (
          <form onSubmit={handleBucket} className="space-y-4">
            <div>
              <Label htmlFor="wiz-bucket">Bucket name (e.g. amp, coolify)</Label>
              <Input id="wiz-bucket" value={bucketName} onChange={(e) => setBucketName(e.target.value)} required />
            </div>
            <div>
              <Label htmlFor="wiz-ack">Acknowledgement mode</Label>
              <Select id="wiz-ack" value={ackMode} onChange={(e) => setAckMode(e.target.value as 'remote' | 'local')}>
                <option value="remote">Remote verification (default — waits for Drive checksum)</option>
                <option value="local">Local acknowledgement (fast, data-loss risk if cache fails)</option>
              </Select>
            </div>
            <div className="flex gap-2">
              <Button type="button" variant="secondary" onClick={onFinished} className="flex-1">Skip to dashboard</Button>
              <Button type="submit" variant="primary" disabled={busy} className="flex-1">
                {busy ? 'Creating…' : 'Create bucket'}
              </Button>
            </div>
          </form>
        )}

        {step === 'key' && (
          <form onSubmit={handleKey} className="space-y-4">
            <p className="text-xs text-text-secondary">
              Issue a dedicated credential scoped to bucket <code className="font-mono">{createdBucket?.name}</code>.
            </p>
            <div>
              <Label htmlFor="wiz-keyname">Credential label</Label>
              <Input id="wiz-keyname" value={keyName} onChange={(e) => setKeyName(e.target.value)} required />
            </div>
            <Button type="submit" variant="primary" className="w-full" disabled={busy}>
              {busy ? 'Generating…' : 'Generate access key'}
            </Button>
          </form>
        )}

        {step === 'done' && createdKey && createdBucket && (
          <div className="space-y-3">
            <div className="flex items-center gap-2 rounded-lg bg-success-soft px-3 py-2 text-xs text-success">
              <CheckCircle2 className="h-4 w-4 shrink-0" />
              <span>Ready! Copy this secret key now — it will not be shown again.</span>
            </div>
            <CopyField label="S3 Endpoint" value={setup.s3Endpoint} />
            <CopyField label="Bucket" value={createdBucket.name} />
            <CopyField label="Region" value={createdBucket.region} />
            <CopyField label="Addressing mode" value="Path-style" mono={false} />
            <CopyField label="Access Key ID" value={createdKey.accessKeyId} />
            <CopyField label="Secret Access Key (shown once)" value={createdKey.secretKey} />
            <p className="pt-1 text-xs text-text-secondary">
              Next, connect your personal Google Drive account under <strong>Settings → Connection</strong>. Google needs an HTTPS hostname or localhost through a port forward, not a LAN IP address. That page shows the steps.
            </p>
            <Button variant="primary" className="w-full" onClick={onFinished}>
              Open dashboard
            </Button>
          </div>
        )}
      </Card>
    </main>
  );
}
