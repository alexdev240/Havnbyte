# Architecture and durability contract

Use a single Go executable with embedded React build and embedded migrations, supervised by systemd as an unprivileged service account. SQLite in WAL mode on the root volume holds durable metadata. A dedicated mounted volume holds staging, multipart data and cache. Avoid a message broker, separate database, Docker runtime and rclone dependency. Keep the Go storage and transfer logic independent of both HTTP handlers and UI.

## Boundaries

| Component | Owns |
| --- | --- |
| Management listener | First claim, local and OIDC sessions, typed API, UI assets, live server events and redacted health endpoints |
| S3 listener | Maintained server library, SigV4, presigning, XML and grant checks. No admin routes |
| Catalog | Buckets, grants, logical keys, generation pointers, tombstones, multipart manifests, jobs, incidents, quotas, schedules, audit and rollups |
| Staging store | Random internal IDs, durable manifests, immutable parts, reservations and safe eviction |
| Drive adapter | Official Drive API v3, OAuth, resumable session probes, metadata, checksum, reads, changes and trash |
| Worker pool | Per-key sequencing, leases, retries, rate limits, reconciliation and recovery |
| Updater | Narrowly scoped privileged helper mode of the same executable with verified inputs. Web process never receives general root access |

## Write and restore path

1. Authorize the exact operation, bucket and key. Reserve storage atomically, including concurrency, headroom and replacement overlap. Recheck stream lengths. Treat object keys as opaque bytes within supported S3 encoding. Never join client input to a local filesystem path.
2. Stream to uniquely named immutable files and hash incrementally. For multipart, store each validated part durably before returning its receipt. Validate ordered completion and part ETags. Stream parts sequentially to Drive without creating a second full local output file. Bound buffers across all workers. Measure peak usage against 1 GB RAM and a 100 GB cache.
3. Flush files and directory metadata before durable catalog transition. Use full synchronous durability for acknowledged writes. Recovery must reconcile both sides of any filesystem/SQL crash gap. Acknowledge local mode only after durable bytes, logical mapping and queued job exist. Serve locally acknowledged objects immediately. Flag these as local-only until verified.
4. Send complete bytes via resumable uploads. Persist protected session identifiers, source identity, offset and generation. After interruption query the server for its accepted range. Resume from that position or safely restart from staged bytes if expired. Reconcile ambiguous final responses before creating a duplicate. Apply backoff with jitter and provider retry hints. Pause auth and capacity failures with actionable alerts.
5. Compare whole-object size and checksum using a matching provider digest. Prefer SHA-256, with a streamed read-back when an adequate remote digest is unavailable. A multipart ETag is not a whole-file verification signal. Mismatch blocks publication and eviction. Retain the source, report the failure and retry within bounds.
6. Publish the verified generation atomically, retain S3 metadata, then enqueue trash of the superseded Drive ID. Record a recoverable commit marker in Drive for fresh-install discovery. Serialize replacements, deletes and stale worker callbacks by key and generation. Keep the previous verified object available until replacement is safe. Interrupted jobs must never resurrect deleted keys.
7. For remote mode only return successful object completion after verification. An S3 part receipt is distinct from object completion. If a client deadline is exceeded, return a retryable error where possible, keep staged work, and reconcile identical retries. No early 200 or silent mode change. Verify real client timeouts, including multipart completion. Do not promise transparent resumption of an incomplete single PUT if the sender never delivered the remaining bytes.
8. Pin readers to a generation, support conditional and range reads, stream from a verified cache or Drive, and keep ETag, length and metadata stable. Make remote-unavailable, missing, permission-denied and locally pending states distinct. Cache eviction must respect active reader leases.

## Recovery and capacity

Manage the Drive root, buckets and files by ID. Store a schema version, stable object identity, generation, status and integrity metadata using app-visible properties and, if needed, a bounded versioned recovery manifest inside the managed root. Account for metadata size limits, duplicate Drive names, case, Unicode, slash ambiguity, empty segments and conflicts between a file and directory. Preserve readable file paths where possible. Ignore foreign objects and never follow shortcuts out of scope. Identify safe recovery candidates with a dry run. Report ambiguous versions for review. Never infer deletion solely from token failure or an incomplete list. Rescan safely if a change cursor expires.

On boot verify the expected cache mount before writing. Fail closed if absent. Reclaim only safe, verified entries. Protect both disks during cache pressure, SQLite checkpointing, backup and migration. Count in-flight reservations. Two 50 GB uploads may exceed usable cache once reserve is included. Throttle or refuse the second operation without losing the first. Keep pending jobs across stalls and expose age, attempt count and next retry. Inactivity should track successful backups independently of credentials or probes.

## Security and setup

- Use established libraries for password hashing, OIDC, TLS, signing, authenticated encryption and key derivation. Separate the local encryption key from the database, restrict OS permissions, redact exception paths, support rotation, protect sessions with expiry, CSRF defenses, secure cookies, rate limits and authorization on every action. Isolate notification destinations and sanitize filenames, headers and exports.
- The wizard must prove a Google-supported callback works from a different PC on the LAN. Prefer a registered HTTPS hostname under an owned domain, with local DNS and trusted TLS. Avoid assuming a raw LAN IP or .local callback is accepted. A localhost redirect points at the browser computer. Only offer a loopback flow if it can genuinely reach an approved listener. No public relay, deprecated out-of-band flow or copying tokens into chat. Protect state and use PKCE where supported. Warn about testing-mode refresh expiry. Verify drive.file access after reinstall with the original OAuth client. Document the consequence of losing that client.
- Use transactionally consistent SQLite snapshots including WAL contents. Stop writes while switching schema versions and during rollback. Preserve queued data and local keys. Validate a signed versioned artifact against a pinned trust root, reject tampering and wrong architecture, stage atomically, validate login, catalog, cache and health before resuming writes. A cloud outage alone must not trigger rollback loops.
- Secure by default on the LAN, including IPv6. Restrict trusted hosts and interfaces. Do not trust arbitrary forwarded headers. Keep sessions and credentials separate across management and S3 listeners. Avoid exposing administrative cookies on the S3 service.

## Primary references for implementation

Check current versions and record actual compatibility results.

- [Drive uploads](https://developers.google.com/workspace/drive/api/guides/manage-uploads) · [File resource](https://developers.google.com/workspace/drive/api/reference/rest/v3/files) · [Scopes](https://developers.google.com/workspace/drive/api/guides/api-specific-auth)
- [Google web OAuth](https://developers.google.com/identity/protocols/oauth2/web-server) · [S3 API](https://docs.aws.amazon.com/AmazonS3/latest/API/Welcome.html)
- [Coolify database backups](https://coolify.io/docs/databases/backups) · [Coolify instance recovery](https://coolify.io/docs/core/backup-and-recovery/instance-restore) · [AMP support](https://discourse.cubecoders.com/t/s3-backup-configuration/3241)
