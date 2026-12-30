import { render, screen, waitFor } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { App } from './App';

describe('App', () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  it('shows setup wizard when instance is unclaimed', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn().mockResolvedValue({
        ok: true,
        status: 200,
        json: async () => ({
          claimed: false,
          oidcEnabled: false,
          driveConnected: false,
          bucketCount: 0,
          accessKeyCount: 0,
          s3Endpoint: 'http://localhost:9000',
          version: '0.1.0-dev',
        }),
      }),
    );
    render(<App />);
    await waitFor(() => {
      expect(screen.getByRole('heading', { name: 'Set up Havnbyte' })).toBeInTheDocument();
    });
  });

  it('shows login page when claimed but unauthenticated', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn().mockImplementation(async (url: string) => {
        if (url === '/api/setup/status') {
          return {
            ok: true,
            status: 200,
            json: async () => ({
              claimed: true,
              oidcEnabled: true,
              oidcDisplayName: 'Pocket ID',
              driveConnected: true,
              bucketCount: 2,
              accessKeyCount: 2,
              s3Endpoint: 'http://localhost:9000',
              version: '0.1.0-dev',
            }),
          };
        }
        return {
          ok: false,
          status: 401,
          json: async () => ({ code: 'unauthorized', error: 'Not signed in' }),
        };
      }),
    );
    render(<App />);
    await waitFor(() => {
      expect(screen.getByRole('heading', { name: 'Havnbyte' })).toBeInTheDocument();
      expect(screen.getByRole('button', { name: 'Continue with Pocket ID' })).toBeInTheDocument();
    });
  });
});
