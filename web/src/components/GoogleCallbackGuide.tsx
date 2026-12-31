import { Button } from '@/components/ui';
import { buildTunnelGuide, GOOGLE_CALLBACK_PATH, type CallbackVerdict } from '@/lib/oauth';

/** Shows the exact callback to register and, when Google would refuse it, the two ways to fix it. */
export function GoogleCallbackGuide({
  callback,
  verdict,
  pageUrl,
  onUseCallback,
}: {
  callback: string;
  verdict: CallbackVerdict | null;
  pageUrl: string;
  onUseCallback: (uri: string) => void;
}) {
  const rejected = verdict?.valid === false;
  const tunnel = buildTunnelGuide(pageUrl);
  return (
    <div className="space-y-3 text-xs">
      {verdict?.valid && (
        <div className="rounded-lg border border-border-subtle bg-canvas p-3">
          <p className="text-text-secondary">Add this exact callback under Authorized redirect URIs in Google Cloud:</p>
          <code data-testid="google-callback" className="mt-1 block select-all break-all font-mono text-text-primary">{callback}</code>
        </div>
      )}
      {verdict?.valid && verdict.warnings.length > 0 && (
        <ul className="space-y-1 rounded-lg bg-warning-soft p-3 text-warning">
          {verdict.warnings.map((w) => <li key={w}>• {w}</li>)}
        </ul>
      )}
      {rejected && (
        <div className="space-y-3 rounded-lg border border-warning/30 bg-warning-soft p-3" role="alert">
          <p className="font-medium text-warning">Google will not accept this callback. {verdict.warnings[0]}</p>
          <div className="text-text-secondary">
            <p className="font-medium text-text-primary">Option 1: HTTPS hostname (recommended)</p>
            <p>
              Use a hostname under a domain you own, through local DNS or your reverse proxy, with a trusted certificate. The callback is{' '}
              <code className="break-all font-mono">https://&lt;your-hostname&gt;{GOOGLE_CALLBACK_PATH}</code>. Include the port if it is not 443.
            </p>
          </div>
          <div className="space-y-1 text-text-secondary">
            <p className="font-medium text-text-primary">Option 2: localhost through an SSH port forward</p>
            <p>Run this on the computer with your browser and keep it open until Drive is connected:</p>
            <code className="block select-all break-all font-mono text-text-primary">{tunnel.command}</code>
            <p>
              Then open <code className="break-all font-mono">{tunnel.dashboardUrl}</code>, sign in and use this callback:
            </p>
            <code className="block select-all break-all font-mono text-text-primary">{tunnel.callback}</code>
            <Button type="button" size="sm" onClick={() => onUseCallback(tunnel.callback)}>Use localhost callback</Button>
          </div>
        </div>
      )}
    </div>
  );
}
