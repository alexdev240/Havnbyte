export const GOOGLE_CALLBACK_PATH = '/api/auth/google/callback';

export interface CallbackVerdict {
  uri: string;
  valid: boolean;
  warnings: string[];
}

export interface TunnelGuide {
  command: string;
  dashboardUrl: string;
  callback: string;
}

/**
 * Builds SSH port-forward instructions from the address the dashboard is open on.
 * The tunnel goes through the Proxmox host, so the container needs no SSH server.
 */
export function buildTunnelGuide(pageUrl: string): TunnelGuide {
  const page = new URL(pageUrl);
  const isIP = /^\d+(\.\d+){3}$/.test(page.hostname) || page.hostname.startsWith('[');
  const isLoopback = page.hostname.startsWith('127.') || page.hostname === '[::1]';
  // Only a direct LAN IP reveals the container's address, scheme and port. A proxy hostname does not.
  const direct = isIP && !isLoopback;
  const scheme = direct ? page.protocol : 'http:';
  const target = direct ? page.hostname : '<container-ip>';
  const targetPort = direct ? page.port || (scheme === 'https:' ? '443' : '80') : '8080';
  // Ports below 1024 can need administrator rights on the browser's computer.
  const localPort = Number(targetPort) < 1024 ? '8080' : targetPort;
  const dashboardUrl = `${scheme}//localhost:${localPort}`;
  return {
    command: `ssh -N -L ${localPort}:${target}:${targetPort} root@<proxmox-host>`,
    dashboardUrl,
    callback: `${dashboardUrl}${GOOGLE_CALLBACK_PATH}`,
  };
}
