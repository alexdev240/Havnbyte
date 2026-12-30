import { useState, type FormEvent } from 'react';
import { api, APIError, setCSRFToken, type AuthMe, type SetupStatus } from '@/lib/api';
import { Button, Card, Input, Label } from '@/components/ui';
import { AlertCircle, KeyRound } from 'lucide-react';

export function LoginPage({
  setup,
  onAuthenticated,
}: {
  setup: SetupStatus;
  onAuthenticated: (me: AuthMe) => void;
}) {
  const params = new URLSearchParams(window.location.search);
  const initialError = params.get('error') ?? '';

  const [username, setUsername] = useState('');
  const [password, setPassword] = useState('');
  const [error, setError] = useState(initialError);
  const [loading, setLoading] = useState(false);

  async function handleSubmit(e: FormEvent) {
    e.preventDefault();
    setError('');
    setLoading(true);
    try {
      const me = await api<AuthMe>('/api/auth/login', {
        method: 'POST',
        body: JSON.stringify({ username, password }),
      });
      setCSRFToken(me.csrfToken);
      onAuthenticated(me);
    } catch (err) {
      setError(err instanceof APIError ? err.message : 'Sign-in failed. Try again.');
    } finally {
      setLoading(false);
    }
  }

  return (
    <main className="relative flex min-h-screen items-center justify-center overflow-hidden bg-canvas px-4 py-12">
      {/* Subtle animated indigo glow respecting prefers-reduced-motion */}
      <div
        className="hb-login-glow pointer-events-none absolute h-[480px] w-[480px] rounded-full bg-accent/12 blur-[120px]"
        aria-hidden
      />

      <Card className="relative z-10 w-full max-w-sm p-7">
        <div className="mb-6 flex flex-col items-center text-center">
          <img src="/logo-128.png" alt="Havnbyte" width={48} height={48} className="mb-3" />
          <h1 className="text-xl font-semibold tracking-tight text-text-primary">Havnbyte</h1>
          <p className="mt-1 text-xs text-text-secondary">
            A self-hosted S3 gateway for Google Drive.
          </p>
        </div>

        {error && (
          <div className="mb-4 flex items-start gap-2 rounded-lg border border-danger/30 bg-danger-soft p-3 text-xs text-danger" role="alert">
            <AlertCircle className="mt-0.5 h-3.5 w-3.5 shrink-0" aria-hidden />
            <span>{error}</span>
          </div>
        )}

        <form onSubmit={handleSubmit} className="space-y-4">
          <div>
            <Label htmlFor="login-username">Username</Label>
            <Input
              id="login-username"
              autoComplete="username"
              value={username}
              onChange={(e) => setUsername(e.target.value)}
              placeholder="owner"
              required
            />
          </div>
          <div>
            <Label htmlFor="login-password">Password</Label>
            <Input
              id="login-password"
              type="password"
              autoComplete="current-password"
              value={password}
              onChange={(e) => setPassword(e.target.value)}
              placeholder="••••••••••"
              required
            />
          </div>
          <Button type="submit" variant="primary" className="w-full" disabled={loading}>
            {loading ? 'Signing in…' : 'Sign in'}
          </Button>
        </form>

        {setup.oidcEnabled && (
          <div className="mt-4 border-t border-border-subtle pt-4">
            <a href="/api/auth/oidc/login" className="block">
              <Button type="button" variant="secondary" className="w-full">
                <KeyRound className="h-4 w-4" aria-hidden />
                Continue with {setup.oidcDisplayName || 'Pocket ID'}
              </Button>
            </a>
          </div>
        )}
      </Card>
    </main>
  );
}
