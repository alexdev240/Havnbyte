import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { buildTunnelGuide } from '@/lib/oauth';
import { ThemeProvider } from '@/lib/theme';
import { SettingsPage } from './SettingsPage';

const PATH = '/api/auth/google/callback';

// Fixed stand-in for the server verdict. The real rules are covered by internal/mgmt/oauth_test.go.
function stubServer(redirectUri: string) {
  const responses: Record<string, unknown> = {
    '/api/settings': {
      general: {},
      google: { clientId: 'test-client', hasSecret: true, redirectUri, connected: false, connectedEmail: '' },
      oidc: { enabled: false, issuer: '', clientId: '', redirectUri: '', boundSubject: '' },
    },
    '/api/settings/tls': { enabled: false, mode: 'http', hasLocalCa: false },
    '/api/diagnostics': {},
    '/api/notifications': [],
    '/api/reports': [],
    '/api/schedules': [],
  };
  vi.stubGlobal(
    'fetch',
    vi.fn().mockImplementation(async (url: string, init?: RequestInit) => {
      let body = responses[url];
      if (url === '/api/settings/google/validate-uri') {
        const uri = (JSON.parse(String(init?.body)) as { redirectUri: string }).redirectUri;
        const valid = !uri.includes('192.168.');
        body = { valid, warnings: [valid ? 'Testing mode note' : 'Raw LAN IP rejected.'] };
      }
      return { ok: true, status: 200, json: async () => body };
    }),
  );
}

function renderSettings() {
  render(<ThemeProvider><SettingsPage /></ThemeProvider>);
}

const authorize = () => screen.getByRole('button', { name: 'Authorize Google Drive' });

describe('Google callback guidance', () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    window.history.replaceState(null, '', '/');
  });

  it('warns and blocks authorization for a LAN IP callback, then offers localhost', async () => {
    stubServer(`http://192.168.1.50:8080${PATH}`);
    renderSettings();
    expect(await screen.findByRole('alert')).toHaveTextContent('Google will not accept this callback. Raw LAN IP rejected.');
    expect(screen.queryByTestId('google-callback')).not.toBeInTheDocument();
    expect(authorize()).toBeDisabled();

    fireEvent.click(screen.getByRole('button', { name: 'Use localhost callback' }));
    expect(await screen.findByTestId('google-callback')).toHaveTextContent(`http://localhost:8080${PATH}`);
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
    // The new callback is not saved yet, so authorizing would still use the old one.
    expect(authorize()).toBeDisabled();
    expect(screen.getByText('Save these settings before authorizing.')).toBeInTheDocument();
  });

  it.each([`https://backup.example.com${PATH}`, `http://localhost:8080${PATH}`])(
    'shows the exact saved callback and allows authorization for %s',
    async (uri) => {
      stubServer(uri);
      renderSettings();
      expect((await screen.findByTestId('google-callback')).textContent).toBe(uri);
      await waitFor(() => expect(authorize()).toBeEnabled());
      expect(screen.queryByRole('alert')).not.toBeInTheDocument();
    },
  );
});

describe('Google authorization result', () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    window.history.replaceState(null, '', '/');
  });

  it('shows why authorization failed', async () => {
    window.history.replaceState(null, '', '/settings?oauth=error&msg=invalid+or+expired+OAuth+state');
    stubServer(`https://backup.example.com${PATH}`);
    renderSettings();
    expect(await screen.findByText('Google authorization failed: invalid or expired OAuth state')).toBeInTheDocument();
  });
});

describe('buildTunnelGuide', () => {
  it('uses the LAN address, scheme and port the dashboard is open on', () => {
    expect(buildTunnelGuide('http://192.168.1.50:8080/settings')).toEqual({
      command: 'ssh -N -L 8080:192.168.1.50:8080 root@<proxmox-host>',
      dashboardUrl: 'http://localhost:8080',
      callback: `http://localhost:8080${PATH}`,
    });
    expect(buildTunnelGuide('https://192.168.1.50/settings')).toEqual({
      command: 'ssh -N -L 8080:192.168.1.50:443 root@<proxmox-host>',
      dashboardUrl: 'https://localhost:8080',
      callback: `https://localhost:8080${PATH}`,
    });
  });

  it('does not treat a proxy or loopback address as the container address', () => {
    for (const page of ['https://backup.example.com/settings', 'http://127.0.0.1:8080/settings']) {
      expect(buildTunnelGuide(page).command).toBe('ssh -N -L 8080:<container-ip>:8080 root@<proxmox-host>');
    }
  });
});
