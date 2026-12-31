import { useCallback, useEffect, useState, type FormEvent } from 'react';
import { Bell, Cloud, Download, Lock, RefreshCw, Shield, Sliders, Upload } from 'lucide-react';
import {
  api,
  apiBlob,
  type BandwidthSchedule,
  type DiagnosticsData,
  type DiscoveryReport,
  type NotificationChannel,
  type ReportSchedule,
  type SettingsData,
  type TLSStatus,
} from '@/lib/api';
import { formatUptime } from '@/lib/format';
import { useTheme, type ThemeMode } from '@/lib/theme';
import { GOOGLE_CALLBACK_PATH, type CallbackVerdict } from '@/lib/oauth';
import { GoogleCallbackGuide } from '@/components/GoogleCallbackGuide';
import { Badge, Button, Card, Input, Label, Select } from '@/components/ui';

type Tab = 'connection' | 'network' | 'auth' | 'ops' | 'recovery' | 'system';

function oauthResult(): string | null {
  return new URLSearchParams(window.location.search).get('oauth');
}

export function SettingsPage() {
  const [tab, setTab] = useState<Tab>('connection');
  const [settings, setSettings] = useState<SettingsData | null>(null);
  const [tls, setTLS] = useState<TLSStatus | null>(null);
  const [diag, setDiag] = useState<DiagnosticsData | null>(null);
  const [channels, setChannels] = useState<NotificationChannel[]>([]);
  const [reports, setReports] = useState<ReportSchedule[]>([]);
  const [schedules, setSchedules] = useState<BandwidthSchedule[]>([]);
  // Google sends the browser back here with the authorization result in the query string.
  const [notice, setNotice] = useState(() => (oauthResult() === 'connected' ? 'Google Drive connected.' : ''));
  const [errMsg, setErrMsg] = useState(() =>
    oauthResult() === 'error'
      ? `Google authorization failed: ${new URLSearchParams(window.location.search).get('msg') || 'unknown error'}`
      : '',
  );
  const { mode, setMode } = useTheme();

  // Google OAuth form
  const [gClientId, setGClientId] = useState('');
  const [gClientSecret, setGClientSecret] = useState('');
  const [gRedirect, setGRedirect] = useState('');
  const [gVerdict, setGVerdict] = useState<CallbackVerdict | null>(null);

  // OIDC form
  const [oidcEnabled, setOidcEnabled] = useState(false);
  const [oidcIssuer, setOidcIssuer] = useState('');
  const [oidcClientId, setOidcClientId] = useState('');
  const [oidcSecret, setOidcSecret] = useState('');
  const [oidcRedirect, setOidcRedirect] = useState('');
  const [oidcSub, setOidcSub] = useState('');

  // TLS form
  const [tlsDNS, setTlsDNS] = useState('havnbyte.home.example');
  const [tlsIPs, setTlsIPs] = useState('127.0.0.1');

  // Export/Import/Discovery
  const [exportPw, setExportPw] = useState('');
  const [importPw, setImportPw] = useState('');
  const [importFile, setImportFile] = useState<File | null>(null);
  const [discovery, setDiscovery] = useState<DiscoveryReport | null>(null);

  // Notification quick-add
  const [ntfKind, setNtfKind] = useState<'discord' | 'smtp'>('discord');
  const [ntfName, setNtfName] = useState('');
  const [ntfWebhook, setNtfWebhook] = useState('');

  const load = useCallback(async () => {
    const [st, t, d, ch, rp, sc] = await Promise.all([
      api<SettingsData>('/api/settings'),
      api<TLSStatus>('/api/settings/tls'),
      api<DiagnosticsData>('/api/diagnostics'),
      api<NotificationChannel[]>('/api/notifications'),
      api<ReportSchedule[]>('/api/reports'),
      api<BandwidthSchedule[]>('/api/schedules'),
    ]);
    setSettings(st);
    setTLS(t);
    setDiag(d);
    setChannels(ch);
    setReports(rp);
    setSchedules(sc);
    setGClientId(st.google.clientId);
    setGRedirect(st.google.redirectUri || `${window.location.origin}${GOOGLE_CALLBACK_PATH}`);
    setOidcEnabled(st.oidc.enabled);
    setOidcIssuer(st.oidc.issuer);
    setOidcClientId(st.oidc.clientId);
    setOidcRedirect(st.oidc.redirectUri || `${window.location.origin}/api/auth/oidc/callback`);
    setOidcSub(st.oidc.boundSubject);
  }, []);

  useEffect(() => {
    const id = requestAnimationFrame(() => { void load(); });
    return () => cancelAnimationFrame(id);
  }, [load]);

  // Validate the callback while it is edited so problems show before saving or authorizing.
  const callbackUri = gRedirect.trim();
  useEffect(() => {
    if (!callbackUri) return;
    let active = true;
    const id = setTimeout(() => {
      api<{ valid: boolean; warnings: string[] | null }>('/api/settings/google/validate-uri', {
        method: 'POST',
        body: JSON.stringify({ redirectUri: callbackUri }),
      })
        .then((res) => {
          if (active) setGVerdict({ uri: callbackUri, valid: res.valid, warnings: res.warnings ?? [] });
        })
        .catch(() => {
          // The server validates again on save and on authorization.
        });
    }, 250);
    return () => {
      active = false;
      clearTimeout(id);
    };
  }, [callbackUri]);

  const verdict = gVerdict?.uri === callbackUri ? gVerdict : null;
  const googleUnsaved =
    !!settings &&
    (callbackUri !== settings.google.redirectUri || gClientId.trim() !== settings.google.clientId || gClientSecret !== '');

  const flash = (msg: string, isErr = false) => {
    if (isErr) {
      setErrMsg(msg);
      setNotice('');
    } else {
      setNotice(msg);
      setErrMsg('');
    }
  };

  async function saveGoogle(e: FormEvent) {
    e.preventDefault();
    try {
      await api('/api/settings/google', {
        method: 'PUT',
        body: JSON.stringify({ clientId: gClientId.trim(), clientSecret: gClientSecret, redirectUri: callbackUri, testingMode: true }),
      });
      setGClientSecret('');
      flash('Google OAuth client saved. Click "Authorize Google Drive" to connect.');
      await load();
    } catch (err) {
      flash(err instanceof Error ? err.message : 'Failed to save Google settings', true);
    }
  }

  async function startGoogle() {
    try {
      const res = await api<{ authUrl: string }>('/api/settings/google/start', { method: 'POST' });
      window.location.href = res.authUrl;
    } catch (err) {
      flash(err instanceof Error ? err.message : 'OAuth start failed', true);
    }
  }

  async function generateTLS(e: FormEvent) {
    e.preventDefault();
    try {
      const res = await api<{ note: string }>('/api/settings/tls/generate', {
        method: 'POST',
        body: JSON.stringify({
          dnsNames: tlsDNS.split(',').map((s) => s.trim()).filter(Boolean),
          ipAddresses: tlsIPs.split(',').map((s) => s.trim()).filter(Boolean),
        }),
      });
      flash(res.note);
      await load();
    } catch (err) {
      flash(err instanceof Error ? err.message : 'TLS generation failed', true);
    }
  }

  async function saveOIDC(e: FormEvent) {
    e.preventDefault();
    try {
      await api('/api/settings/oidc', {
        method: 'PUT',
        body: JSON.stringify({
          enabled: oidcEnabled,
          issuer: oidcIssuer.trim(),
          clientId: oidcClientId.trim(),
          clientSecret: oidcSecret,
          redirectUri: oidcRedirect.trim(),
          boundSubject: oidcSub.trim(),
          displayName: 'Pocket ID',
        }),
      });
      flash('Pocket ID OIDC configuration saved.');
      await load();
    } catch (err) {
      flash(err instanceof Error ? err.message : 'OIDC save failed', true);
    }
  }

  async function addChannel(e: FormEvent) {
    e.preventDefault();
    try {
      await api('/api/notifications', {
        method: 'POST',
        body: JSON.stringify({
          kind: ntfKind,
          name: ntfName.trim(),
          enabled: true,
          events: ['all'],
          config: ntfKind === 'discord' ? { webhookUrl: ntfWebhook.trim() } : {},
        }),
      });
      setNtfName('');
      setNtfWebhook('');
      flash('Notification channel added.');
      await load();
    } catch (err) {
      flash(err instanceof Error ? err.message : 'Failed to save channel', true);
    }
  }

  async function handleExport(e: FormEvent) {
    e.preventDefault();
    try {
      const blob = await apiBlob('/api/export', { method: 'POST', body: JSON.stringify({ password: exportPw }) });
      const url = URL.createObjectURL(blob);
      const a = document.createElement('a');
      a.href = url;
      a.download = 'havnbyte-config.hbe';
      a.click();
      URL.revokeObjectURL(url);
      setExportPw('');
      flash('Encrypted configuration archive downloaded.');
    } catch (err) {
      flash(err instanceof Error ? err.message : 'Export failed', true);
    }
  }

  async function handleImport(e: FormEvent) {
    e.preventDefault();
    if (!importFile) return;
    try {
      const fd = new FormData();
      fd.append('password', importPw);
      fd.append('file', importFile);
      const res = await api<{ buckets: number; warning: string }>('/api/import', { method: 'POST', body: fd });
      flash(`Imported ${res.buckets} bucket(s). ${res.warning}`);
      setImportPw('');
      await load();
    } catch (err) {
      flash(err instanceof Error ? err.message : 'Import failed', true);
    }
  }

  const tabs: { id: Tab; label: string; icon: typeof Cloud }[] = [
    { id: 'connection', label: 'Connection', icon: Cloud },
    { id: 'network', label: 'Network & TLS', icon: Lock },
    { id: 'auth', label: 'Auth', icon: Shield },
    { id: 'ops', label: 'Alerts & Reports', icon: Bell },
    { id: 'recovery', label: 'Export & Recovery', icon: RefreshCw },
    { id: 'system', label: 'System', icon: Sliders },
  ];

  return (
    <div className="space-y-6">
      <h1 className="text-[28px] font-semibold tracking-tight">Settings</h1>

      <div className="flex flex-wrap gap-1.5 border-b border-border-subtle pb-2">
        {tabs.map((t) => {
          const Icon = t.icon;
          return (
            <button
              key={t.id}
              type="button"
              onClick={() => setTab(t.id)}
              className={`inline-flex items-center gap-1.5 rounded-lg px-3 py-1.5 text-xs font-medium transition-colors ${
                tab === t.id ? 'bg-accent-soft text-accent' : 'text-text-secondary hover:bg-surface-hover'
              }`}
            >
              <Icon className="h-3.5 w-3.5" aria-hidden />
              {t.label}
            </button>
          );
        })}
      </div>

      {notice && <div className="rounded-lg border border-success/30 bg-success-soft p-3 text-xs text-success">{notice}</div>}
      {errMsg && <div className="rounded-lg border border-danger/30 bg-danger-soft p-3 text-xs text-danger">{errMsg}</div>}

      {tab === 'connection' && settings && (
        <Card className="space-y-4 p-5">
          <div className="flex items-center justify-between">
            <div>
              <h2 className="text-sm font-semibold">Google Drive (OAuth 2.0 · drive.file only)</h2>
              <p className="text-xs text-text-secondary">Supply your own personal Google Cloud OAuth Web client. Scope is strictly limited to Havnbyte-created files.</p>
            </div>
            <Badge tone={settings.google.connected ? 'success' : 'warning'}>
              {settings.google.connected ? `Connected (${settings.google.connectedEmail || 'authorized'})` : 'Not connected'}
            </Badge>
          </div>
          <form onSubmit={saveGoogle} className="space-y-3">
            <div>
              <Label htmlFor="g-cid">Client ID</Label>
              <Input id="g-cid" className="font-mono" value={gClientId} onChange={(e) => setGClientId(e.target.value)} />
            </div>
            <div>
              <Label htmlFor="g-csec">Client Secret {settings.google.hasSecret ? '(saved — leave blank to keep)' : ''}</Label>
              <Input id="g-csec" type="password" value={gClientSecret} onChange={(e) => setGClientSecret(e.target.value)} />
            </div>
            <div>
              <Label htmlFor="g-redir">Authorized Redirect URI</Label>
              <Input id="g-redir" className="font-mono" value={gRedirect} onChange={(e) => setGRedirect(e.target.value)} />
            </div>
            <GoogleCallbackGuide callback={callbackUri} verdict={verdict} pageUrl={window.location.href} onUseCallback={setGRedirect} />
            <div className="flex flex-wrap gap-2">
              <Button type="submit" variant="secondary">Save & validate URI</Button>
              <Button type="button" variant="primary" disabled={googleUnsaved || verdict?.valid === false} onClick={() => void startGoogle()}>Authorize Google Drive</Button>
            </div>
            {googleUnsaved && verdict?.valid !== false && (
              <p className="text-xs text-text-secondary">Save these settings before authorizing.</p>
            )}
          </form>
        </Card>
      )}

      {tab === 'network' && tls && (
        <Card className="space-y-4 p-5">
          <div className="flex items-center justify-between">
            <div>
              <h2 className="text-sm font-semibold">LAN HTTPS / TLS Certificates</h2>
              <p className="text-xs text-text-secondary">
                Mode: <strong className="capitalize">{tls.mode.replace('_', ' ')}</strong>
                {tls.daysLeft ? ` · ${tls.daysLeft} days remaining` : ''}
              </p>
            </div>
            {tls.hasLocalCa && (
              <a href="/api/network/ca.pem">
                <Button variant="secondary" size="sm">
                  <Download className="h-3.5 w-3.5" aria-hidden />
                  Download local CA
                </Button>
              </a>
            )}
          </div>
          <form onSubmit={generateTLS} className="space-y-3">
            <div className="grid gap-3 sm:grid-cols-2">
              <div>
                <Label htmlFor="tls-dns">DNS SANs (comma-separated)</Label>
                <Input id="tls-dns" className="font-mono" value={tlsDNS} onChange={(e) => setTlsDNS(e.target.value)} />
              </div>
              <div>
                <Label htmlFor="tls-ips">IP SANs (comma-separated)</Label>
                <Input id="tls-ips" className="font-mono" value={tlsIPs} onChange={(e) => setTlsIPs(e.target.value)} />
              </div>
            </div>
            <Button type="submit" variant="primary">Generate local CA & certificate</Button>
          </form>
        </Card>
      )}

      {tab === 'auth' && (
        <Card className="space-y-4 p-5">
          <h2 className="text-sm font-semibold">Pocket ID (OpenID Connect)</h2>
          <p className="text-xs text-text-secondary">Bind exactly one approved issuer and subject to your existing owner account. Local recovery login always remains available.</p>
          <form onSubmit={saveOIDC} className="space-y-3">
            <label className="flex items-center gap-2 text-xs">
              <input type="checkbox" checked={oidcEnabled} onChange={(e) => setOidcEnabled(e.target.checked)} />
              Enable Pocket ID sign-in
            </label>
            <div className="grid gap-3 sm:grid-cols-2">
              <div>
                <Label htmlFor="oidc-issuer">Issuer URL</Label>
                <Input id="oidc-issuer" className="font-mono" value={oidcIssuer} onChange={(e) => setOidcIssuer(e.target.value)} />
              </div>
              <div>
                <Label htmlFor="oidc-cid">Client ID</Label>
                <Input id="oidc-cid" className="font-mono" value={oidcClientId} onChange={(e) => setOidcClientId(e.target.value)} />
              </div>
              <div>
                <Label htmlFor="oidc-sec">Client Secret</Label>
                <Input id="oidc-sec" type="password" value={oidcSecret} onChange={(e) => setOidcSecret(e.target.value)} />
              </div>
              <div>
                <Label htmlFor="oidc-sub">Approved Subject (sub)</Label>
                <Input id="oidc-sub" className="font-mono" value={oidcSub} onChange={(e) => setOidcSub(e.target.value)} />
              </div>
            </div>
            <div>
              <Label htmlFor="oidc-redir">Redirect URI</Label>
              <Input id="oidc-redir" className="font-mono" value={oidcRedirect} onChange={(e) => setOidcRedirect(e.target.value)} />
            </div>
            <Button type="submit" variant="primary">Save OIDC settings</Button>
          </form>
        </Card>
      )}

      {tab === 'ops' && (
        <div className="space-y-4">
          <Card className="space-y-3 p-5">
            <h2 className="text-sm font-semibold">Notifications (Discord & SMTP)</h2>
            {channels.map((ch) => (
              <div key={ch.id} className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-border-subtle px-3 py-2 text-xs">
                <div>
                  <strong>{ch.name}</strong> <span className="ml-2 uppercase text-text-muted">{ch.kind}</span>
                </div>
                <div className="flex gap-2">
                  <Button
                    variant="secondary"
                    size="sm"
                    onClick={async () => {
                      await api(`/api/notifications/${ch.id}/test`, { method: 'POST' });
                      flash(`Sent test alert to ${ch.name}.`);
                    }}
                  >
                    Test
                  </Button>
                  <Button
                    variant="ghost"
                    size="sm"
                    onClick={async () => {
                      await api(`/api/notifications/${ch.id}`, { method: 'DELETE' });
                      await load();
                    }}
                  >
                    Delete
                  </Button>
                </div>
              </div>
            ))}
            <form onSubmit={addChannel} className="grid gap-2 border-t border-border-subtle pt-3 sm:grid-cols-4">
              <Select value={ntfKind} onChange={(e) => setNtfKind(e.target.value as 'discord' | 'smtp')}>
                <option value="discord">Discord</option>
                <option value="smtp">SMTP</option>
              </Select>
              <Input placeholder="Channel name" value={ntfName} onChange={(e) => setNtfName(e.target.value)} required />
              <Input placeholder={ntfKind === 'discord' ? 'Webhook URL' : 'Host (configure via API)'} value={ntfWebhook} onChange={(e) => setNtfWebhook(e.target.value)} required />
              <Button type="submit" variant="primary">Add channel</Button>
            </form>
          </Card>

          <Card className="p-5 text-xs">
            <h2 className="mb-2 text-sm font-semibold">Scheduled reports & bandwidth limits</h2>
            <p className="text-text-secondary">
              {reports.length} report schedule(s) · {schedules.length} bandwidth window(s) active.
            </p>
          </Card>
        </div>
      )}

      {tab === 'recovery' && (
        <div className="space-y-4">
          <Card className="space-y-3 p-5">
            <h2 className="text-sm font-semibold">Encrypted configuration export</h2>
            <p className="text-xs text-text-secondary">Uses a separate password (Argon2id + AES-256-GCM). Unuploaded pending bytes on the cache disk are NOT included.</p>
            <form onSubmit={handleExport} className="flex flex-wrap gap-2">
              <Input type="password" placeholder="Export password (min 8 chars)" className="max-w-xs" value={exportPw} onChange={(e) => setExportPw(e.target.value)} minLength={8} required />
              <Button type="submit" variant="primary">
                <Download className="h-4 w-4" aria-hidden />
                Export .hbe
              </Button>
            </form>
            <form onSubmit={handleImport} className="flex flex-wrap items-center gap-2 border-t border-border-subtle pt-3">
              <input type="file" accept=".hbe" onChange={(e) => setImportFile(e.target.files?.[0] ?? null)} className="text-xs" />
              <Input type="password" placeholder="Archive password" className="max-w-xs" value={importPw} onChange={(e) => setImportPw(e.target.value)} required />
              <Button type="submit" variant="secondary">
                <Upload className="h-4 w-4" aria-hidden />
                Validate & import
              </Button>
            </form>
          </Card>

          <Card className="space-y-3 p-5">
            <h2 className="text-sm font-semibold">Rebuild catalog from Google Drive</h2>
            <p className="text-xs text-text-secondary">Discover verified Havnbyte objects on a fresh installation while ignoring manually added files and shortcuts.</p>
            <div className="flex flex-wrap gap-2">
              <Button
                variant="secondary"
                onClick={async () => {
                  setDiscovery(await api<DiscoveryReport>('/api/recovery/discover', { method: 'POST', body: JSON.stringify({ dryRun: true }) }));
                }}
              >
                Dry run
              </Button>
              <Button
                variant="primary"
                onClick={async () => {
                  setDiscovery(await api<DiscoveryReport>('/api/recovery/discover', { method: 'POST', body: JSON.stringify({ dryRun: false }) }));
                  flash('Catalog discovery completed.');
                }}
              >
                Rebuild index
              </Button>
              <Button
                variant="secondary"
                onClick={async () => {
                  const res = await api<{ missingCount: number }>('/api/recovery/reconcile', { method: 'POST' });
                  flash(`Reconciliation complete. Missing/trashed objects flagged: ${res.missingCount}.`);
                }}
              >
                Check missing files
              </Button>
            </div>
            {discovery && (
              <div className="rounded-lg border border-border-subtle bg-canvas p-3 font-mono text-xs">
                dryRun={String(discovery.dryRun)} · manifest={String(discovery.manifestUsed)} · buckets={discovery.bucketsFound} · found={discovery.objectsFound} · imported={discovery.objectsImported} · foreignIgnored={discovery.foreignIgnored}
              </div>
            )}
          </Card>
        </div>
      )}

      {tab === 'system' && diag && (
        <div className="space-y-4">
          <Card className="space-y-3 p-5">
            <h2 className="text-sm font-semibold">Appearance</h2>
            <Select className="max-w-xs" value={mode} onChange={(e) => setMode(e.target.value as ThemeMode)}>
              <option value="system">System theme</option>
              <option value="dark">Dark</option>
              <option value="light">Light</option>
            </Select>
          </Card>

          <Card className="p-5">
            <h2 className="mb-3 text-sm font-semibold">Diagnostics</h2>
            <dl className="grid grid-cols-2 gap-3 text-xs sm:grid-cols-3">
              <div><dt className="text-text-muted">Version</dt><dd className="font-mono">{diag.version}</dd></div>
              <div><dt className="text-text-muted">Runtime</dt><dd className="font-mono">{diag.os}/{diag.arch}</dd></div>
              <div><dt className="text-text-muted">Uptime</dt><dd>{formatUptime(diag.uptimeSeconds)}</dd></div>
              <div><dt className="text-text-muted">Memory (Alloc/Sys)</dt><dd className="tabular-nums">{diag.allocMB} / {diag.sysMB} MB</dd></div>
              <div><dt className="text-text-muted">SQLite integrity</dt><dd className="text-success">{diag.dbIntegrity}</dd></div>
              <div><dt className="text-text-muted">Cache mount</dt><dd className="text-success">{diag.cacheMount}</dd></div>
            </dl>
          </Card>
        </div>
      )}
    </div>
  );
}
