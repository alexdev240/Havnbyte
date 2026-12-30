export interface SetupStatus {
  claimed: boolean;
  oidcEnabled: boolean;
  oidcDisplayName?: string;
  driveConnected: boolean;
  bucketCount: number;
  accessKeyCount: number;
  s3Endpoint: string;
  version: string;
}

export interface AuthMe {
  username: string;
  csrfToken: string;
}

export type AckMode = 'remote' | 'local';

export interface Bucket {
  id: string;
  name: string;
  driveFolderId: string;
  ackMode: AckMode;
  quotaBytes: number;
  cacheRetentionSeconds: number;
  inactivitySeconds: number;
  retentionEnabled: boolean;
  retentionMaxVersions: number;
  retentionMaxAgeSeconds: number;
  region: string;
  lastVerifiedBackupAt?: number | null;
  createdAt: number;
  updatedAt: number;
  objectCount: number;
  usedBytes: number;
  pendingCount: number;
}

export interface BucketGrant {
  bucketId: string;
  bucketName?: string;
  canRead: boolean;
  canWrite: boolean;
  canDelete: boolean;
}

export interface AccessKey {
  id: string;
  name: string;
  accessKeyId: string;
  secretPrefix: string;
  revokedAt?: number | null;
  expiresAt?: number | null;
  lastUsedAt?: number | null;
  createdAt: number;
  grants: BucketGrant[] | null;
}

export interface ObjectSummary {
  objectId: string;
  generationId: string;
  bucketId: string;
  bucketName: string;
  key: string;
  sizeBytes: number;
  etag: string;
  sha256: string;
  contentType: string;
  metadata?: Record<string, string>;
  state: string;
  missingState: string;
  driveFileId?: string;
  driveTrashed: boolean;
  cachedLocally: boolean;
  ackMode: AckMode;
  acknowledgedAt?: number | null;
  verifiedAt?: number | null;
  updatedAt: number;
  genNumber: number;
}

export interface TransferJob {
  id: string;
  kind: string;
  bucketId: string;
  bucketName?: string;
  objectKey: string;
  generationId?: string;
  state: string;
  bytesTotal: number;
  bytesDone: number;
  rateBps: number;
  attempts: number;
  maxAttempts: number;
  nextRetryAt: number;
  lastError: string;
  startedAt?: number | null;
  completedAt?: number | null;
  createdAt: number;
  updatedAt: number;
}

export interface Incident {
  id: string;
  fingerprint: string;
  category: string;
  severity: string;
  title: string;
  detail: string;
  state: string;
  count: number;
  bucketId?: string | null;
  objectKey?: string | null;
  firstSeenAt: number;
  lastSeenAt: number;
  resolvedAt?: number | null;
}

export interface AuditEvent {
  id: number;
  ts: number;
  actorType: string;
  actorId: string;
  action: string;
  targetType: string;
  targetId: string;
  result: string;
  detailJson: string;
}

export interface OverviewData {
  status: 'healthy' | 'warning' | 'degraded' | 'unconfigured';
  driveConnected: boolean;
  driveEmail: string;
  driveUsedBytes: number;
  driveLimitBytes: number;
  driveTrashBytes: number;
  managedBytes: number;
  cacheUsedBytes: number;
  cacheTotalBytes: number;
  cacheFreeBytes: number;
  cacheReserved: number;
  cacheHeadroom: number;
  pendingBytes: number;
  localOnlyCount: number;
  oldestUnverified?: number | null;
  verifiedToday: number;
  activeTransfers: TransferJob[];
  openIncidents: Incident[];
  recentBackups: ObjectSummary[];
  bucketCount: number;
  s3Endpoint: string;
  uptimeSeconds: number;
}

export interface HistorySample {
  ts: number;
  uploadBps: number;
  downloadBps: number;
  driveUsedBytes: number;
  driveTotalBytes: number;
  managedBytes: number;
  cacheUsedBytes: number;
  cacheTotalBytes: number;
  pendingJobs: number;
  failedJobs: number;
}

export interface ForecastData {
  status: 'insufficient_history' | 'stable' | 'growing';
  bytesPerDay?: number;
  estimatedDaysRemaining?: number;
  sampleCount?: number;
}

export interface RetentionPreview {
  bucketId: string;
  bucketName: string;
  affectedCount: number;
  reclaimBytes: number;
  sampleKeys: string[] | null;
  protectedActive: number;
}

export interface DiscoveryReport {
  dryRun: boolean;
  bucketsFound: number;
  objectsFound: number;
  objectsImported: number;
  foreignIgnored: number;
  trashedSkipped: number;
  ambiguousKeys: string[] | null;
  manifestUsed: boolean;
}

export interface SettingsData {
  general: {
    historyRetentionDays: number;
    updateChannel: string;
    autoPatchUpdates: boolean;
    globalQuotaBytes: number;
  };
  google: {
    clientId: string;
    hasSecret: boolean;
    redirectUri: string;
    connected: boolean;
    connectedEmail: string;
    connectedAt?: number | null;
    testingMode: boolean;
    scope: string;
  };
  oidc: {
    enabled: boolean;
    issuer: string;
    clientId: string;
    hasSecret: boolean;
    redirectUri: string;
    boundSubject: string;
    displayName: string;
  };
  s3Endpoint: string;
}

export interface TLSStatus {
  enabled: boolean;
  mode: string;
  dnsNames: string[] | null;
  ipAddresses: string[] | null;
  notAfter?: number | null;
  daysLeft?: number;
  hasLocalCa: boolean;
  warning?: string;
}

export interface DiagnosticsData {
  version: string;
  goVersion: string;
  os: string;
  arch: string;
  allocMB: number;
  sysMB: number;
  goroutines: number;
  dbIntegrity: string;
  cacheMount: string;
  uptimeSeconds: number;
}

export interface NotificationChannel {
  id: string;
  kind: 'discord' | 'smtp';
  name: string;
  events: string[] | null;
  enabled: boolean;
  config?: Record<string, unknown>;
}

export interface ReportSchedule {
  id: string;
  name: string;
  enabled: boolean;
  cadence: 'daily' | 'weekly' | 'monthly';
  timezone: string;
  sendHour: number;
  sendMinute: number;
  weekday: number;
  dayOfMonth: number;
  rangeDays: number;
  sections: string[] | null;
  channelIds: string[] | null;
  lastSentAt?: number | null;
  nextRunAt?: number | null;
}

export interface BandwidthSchedule {
  id: string;
  name: string;
  enabled: boolean;
  timezone: string;
  startHour: number;
  startMinute: number;
  endHour: number;
  endMinute: number;
  daysMask: number;
  uploadLimitBps: number;
  downloadLimitBps: number;
  maxConcurrency: number;
  priority: number;
}

let csrfToken = '';

export function setCSRFToken(tok: string): void {
  csrfToken = tok;
}

export class APIError extends Error {
  status: number;
  code: string;
  constructor(status: number, code: string, message: string) {
    super(message);
    this.status = status;
    this.code = code;
  }
}

export async function api<T>(path: string, init: RequestInit = {}): Promise<T> {
  const headers = new Headers(init.headers);
  if (init.body && !(init.body instanceof FormData) && !headers.has('Content-Type')) {
    headers.set('Content-Type', 'application/json');
  }
  const method = (init.method ?? 'GET').toUpperCase();
  if (method !== 'GET' && method !== 'HEAD' && csrfToken) {
    headers.set('X-CSRF-Token', csrfToken);
  }
  const res = await fetch(path, { ...init, headers, credentials: 'same-origin' });
  if (!res.ok) {
    let code = 'request_failed';
    let msg = `Request failed (${res.status})`;
    try {
      const data = (await res.json()) as { code?: string; error?: string };
      if (data.code) code = data.code;
      if (data.error) msg = data.error;
    } catch {
      // Keep generic error.
    }
    throw new APIError(res.status, code, msg);
  }
  if (res.status === 204) return undefined as T;
  return (await res.json()) as T;
}

export async function apiBlob(path: string, init: RequestInit = {}): Promise<Blob> {
  const headers = new Headers(init.headers);
  if (init.body && !(init.body instanceof FormData) && !headers.has('Content-Type')) {
    headers.set('Content-Type', 'application/json');
  }
  if (csrfToken) {
    headers.set('X-CSRF-Token', csrfToken);
  }
  const res = await fetch(path, { ...init, headers, credentials: 'same-origin' });
  if (!res.ok) {
    let msg = `Request failed (${res.status})`;
    try {
      const data = (await res.json()) as { error?: string };
      if (data.error) msg = data.error;
    } catch {
      // ignore
    }
    throw new Error(msg);
  }
  return res.blob();
}
