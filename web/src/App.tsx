import { useCallback, useEffect, useState } from 'react';
import { BrowserRouter, Navigate, Route, Routes } from 'react-router-dom';
import { api, setCSRFToken, type AuthMe, type OverviewData, type SetupStatus } from '@/lib/api';
import { ThemeProvider } from '@/lib/theme';
import { Layout } from '@/components/Layout';
import { LoginPage } from '@/pages/LoginPage';
import { SetupWizardPage } from '@/pages/SetupWizardPage';
import { OverviewPage } from '@/pages/OverviewPage';
import { BucketsPage } from '@/pages/BucketsPage';
import { FilesPage } from '@/pages/FilesPage';
import { TransfersPage } from '@/pages/TransfersPage';
import { AccessKeysPage } from '@/pages/AccessKeysPage';
import { ActivityPage } from '@/pages/ActivityPage';
import { SettingsPage } from '@/pages/SettingsPage';

export function App() {
  const [setup, setSetup] = useState<SetupStatus | null>(null);
  const [me, setMe] = useState<AuthMe | null>(null);
  const [inWizard, setInWizard] = useState(false);
  const [overview, setOverview] = useState<OverviewData | null>(null);
  const [tick, setTick] = useState(0);
  const [bootDone, setBootDone] = useState(false);

  const boot = useCallback(async () => {
    try {
      const st = await api<SetupStatus>('/api/setup/status');
      setSetup(st);
      if (st.claimed) {
        try {
          const auth = await api<AuthMe>('/api/auth/me');
          setCSRFToken(auth.csrfToken);
          setMe(auth);
        } catch {
          setMe(null);
        }
      }
    } catch {
      setSetup(null);
    } finally {
      setBootDone(true);
    }
  }, []);

  useEffect(() => {
    const id = requestAnimationFrame(() => { void boot(); });
    return () => cancelAnimationFrame(id);
  }, [boot]);

  const loadOverview = useCallback(async () => {
    if (!me) return;
    try {
      setOverview(await api<OverviewData>('/api/overview'));
    } catch {
      // ignore transient poll errors
    }
  }, [me]);

  useEffect(() => {
    if (!me) return;
    const raf = requestAnimationFrame(() => { void loadOverview(); });
    const interval = setInterval(() => void loadOverview(), 10000);
    const es = new EventSource('/api/events', { withCredentials: true });
    const bump = () => {
      setTick((t) => t + 1);
      void loadOverview();
    };
    es.addEventListener('transfer.queued', bump);
    es.addEventListener('transfer.progress', bump);
    es.addEventListener('transfer.completed', bump);
    es.addEventListener('transfer.failed', bump);
    es.addEventListener('transfer.retry', bump);
    return () => {
      cancelAnimationFrame(raf);
      clearInterval(interval);
      es.close();
    };
  }, [me, loadOverview]);

  async function handleLogout() {
    await api('/api/auth/logout', { method: 'POST' });
    setCSRFToken('');
    setMe(null);
    setOverview(null);
  }

  return (
    <ThemeProvider>
      {!bootDone ? (
        <main className="flex min-h-screen items-center justify-center bg-canvas">
          <div className="flex items-center gap-3 text-sm text-text-secondary">
            <img src="/logo-64.png" alt="Havnbyte" width={28} height={28} />
            <span>Loading Havnbyte…</span>
          </div>
        </main>
      ) : !setup ? (
        <main className="flex min-h-screen items-center justify-center bg-canvas px-4 text-center">
          <div className="rounded-xl border border-border-subtle bg-surface p-8">
            <h1 className="text-lg font-semibold">Havnbyte</h1>
            <p className="mt-2 text-xs text-text-secondary">Unable to reach the Havnbyte backend. Check service health and refresh.</p>
          </div>
        </main>
      ) : !setup.claimed || inWizard ? (
        <SetupWizardPage
          setup={setup}
          onClaimed={(auth) => {
            setInWizard(true);
            setMe(auth);
            setSetup((prev) => (prev ? { ...prev, claimed: true } : prev));
          }}
          onFinished={() => {
            setInWizard(false);
            void boot();
          }}
        />
      ) : !me ? (
        <LoginPage
          setup={setup}
          onAuthenticated={(auth) => {
            setMe(auth);
            void loadOverview();
          }}
        />
      ) : (
        <BrowserRouter>
          <Layout
            activeTransferCount={overview?.activeTransfers?.length ?? 0}
            openIncidentCount={overview?.openIncidents?.length ?? 0}
            status={overview?.status ?? 'unconfigured'}
            onLogout={() => void handleLogout()}
          >
            <Routes>
              <Route path="/" element={<OverviewPage overview={overview} />} />
              <Route path="/buckets" element={<BucketsPage />} />
              <Route path="/files" element={<FilesPage />} />
              <Route path="/transfers" element={<TransfersPage tick={tick} />} />
              <Route path="/keys" element={<AccessKeysPage />} />
              <Route path="/activity" element={<ActivityPage />} />
              <Route path="/settings" element={<SettingsPage />} />
              <Route path="*" element={<Navigate to="/" replace />} />
            </Routes>
          </Layout>
        </BrowserRouter>
      )}
    </ThemeProvider>
  );
}
