# Verification contract & recorded evidence

A row passes only with recorded results. Automated/simulated passes are clearly separated from live acceptance runs (`PENDING`). Missing live targets are never reported as passed.

## Latest automated verification

- **Date:** 2026-12-30
- **Environment:** Windows amd64 (`go1.27.5`, Node `v26.13.1`, `npm 11.20.0`, `CGO_ENABLED=0`) + GitHub Actions `ubuntu-24.04` (`CGO_ENABLED=1 go test -race`, `govulncheck`, `linux/amd64` + `linux/arm64` static builds)
- **Command:** `powershell -ExecutionPolicy Bypass -File .\scripts\check.ps1` (exit `0`)

| Area | Status | Evidence |
| --- | --- | --- |
| Code & Static Builds | **PASS (automated)** | `gofmt`, `go vet`, `tsc --noEmit`, `eslint` (0 errors/warnings), `vitest` (2/2), `vite build`, static binaries for `windows/amd64`, `linux/amd64`, `linux/arm64`. M0 CI run `52846757748` passed `-race` and `govulncheck`. |
| S3 Protocol | **PASS (automated)** | `internal/s3gw/eval_test.go`: `aws-sdk-go-v2/service/s3 v1.119.6` & `minio-go/v7 v7.4.1` round-trips (ListBuckets, PutObject with spaces, GetObject, Range, Multipart, PresignGetObject, per-bucket grant denial). AWS CLI live test: `PENDING`. |
| Failure Injection | **PASS (simulated)** | `internal/drive/google/client_test.go` & `internal/transfer/engine_test.go`: mid-chunk drop w/ partial accept & offset probe, 429 + `Retry-After`, 503, ambiguous final response without duplicate file, crash/restart mid-upload resume. |
| Acknowledgement Modes | **PASS (simulated)** | `TestRemoteAndLocalAckVerticalSlice` & `TestCrashRestartResumeQuotaLeasesAndRetention`: remote mode blocks/fails on Drive outage (never early 200); local mode persists durably, serves immediately (including multipart), promotes to `verified` on recovery. |
| Replacement & Trash | **PASS (simulated)** | `TestMultipartReplacementTrashAndEviction`: overwrite uploads new Drive file, verifies, swaps pointer, trashes old file; deletes trash-only (never permanent purge); generation fencing blocks stale resurrection. |
| Integrity | **PASS (simulated)** | `TestResumableDropDigestFaultAndReadBackFallback` & `TestWriteStreamReserveLeaseAndIntegrity`: corrupt staged file detected; corrupt remote SHA-256 blocks publish & opens critical incident; missing remote digest falls back to streamed read-back. |
| Capacity & Leases | **PASS (simulated)** | `staging/store_test.go` & `transfer/engine_test.go`: reserve headroom enforced, bucket & global quotas enforced, eviction refuses unverified pending bytes and actively leased files, frees verified cache & falls back to Drive. |
| Recovery & Discovery | **PASS (simulated)** | `TestFreshInstallDiscoveryAndMissingReconciliation`: wipes SQLite DB, dry-run + rebuild from Drive manifest/appProperties, Unicode/nested keys recovered byte-identically, foreign files ignored, auth errors do NOT mark files missing, trashed file detected & restored. |
| Identity & Redaction | **PASS (automated)** | `internal/mgmt/security_test.go`: unauthenticated 401, claim guard & single-owner lock, CSRF 403, OIDC subject mismatch denial, session expiry, key revocation, invalid export password leaves live DB untouched, TLS local CA + SANs, LAN redirect URI validator, secret redaction. |
| Operations & Alerting | **PASS (simulated)** | `internal/ops/ops_test.go`: overnight timezone schedule evaluation, Discord webhook test + deduplicated open/resolve alerts, bucket inactivity tracking, growth forecast (`insufficient_history` / `growing`), report preview. |
| Updater & Rollback | **PASS (simulated)** | `internal/updater/updater_test.go`: Ed25519 signature check, wrong arch & tampered binary/manifest rejection, policy matrix (auto patch / explicit minor / manual major), simulated migration crash rolls back binary + SQLite snapshot, Drive outage does NOT trigger rollback. |
| Proxmox Installer | **PASS (mocked host)** | `scripts/test-installer.sh`: syntax check, default & advanced dry-run, refuses existing CT ID overwrite, refuses insufficient storage. Real Proxmox VE execution: `PENDING`. |
| UI (Browser & Themes) | **PASS (unit/build)** | Strict TS + ESLint + Vitest + Vite production build verified. Headless Playwright visual screenshot run on live server: `PENDING` (no browser binary installed in this Windows sandbox). |

## Live acceptance run (`PENDING` — requires disposable hardware & credentials)

Execute on disposable resources before tagging a stable `v1.0.0` release:

1. **Proxmox VE LXC & LAN HTTPS:** Run `bash scripts/install-proxmox.sh --default` on a disposable Proxmox VE host, claim ownership from a second LAN PC, configure local CA or domain TLS, connect a personal Google Drive account (`drive.file` only), and verify offline token refresh & reconnect.
2. **CubeCoders AMP:** Point AMP at the disposable `amp` bucket (path-style or `--s3-base-domain` virtual-hosted-style), run storage validation, create & restore a game backup to a disposable instance, compare files, and confirm client retention moves deleted files to Drive trash.
3. **Coolify:** Point Coolify at `coolify` with `use_path_style_endpoint: true`, run destination validation, back up & restore a disposable database, test instance backup retrieval separately from the worker container, and verify required Coolify `APP_KEY` guidance.
4. **5 GB & 50 GB Interrupted Soak:** Generate non-sensitive 5 GB and 50 GB fixtures outside Git with recorded SHA-256 digests. Interrupt network mid-upload and restart `havnbyte` during recovery. Verify byte-identical restores via S3, dashboard, and direct Google Drive download. Record peak RSS (against 1 GB RAM), disk high-water mark (against 100 GB cache), throughput, retries, and client timeout behavior.
5. **Fresh Guest Rebuild:** Reconnect the original OAuth client on a new LXC, rebuild the catalog from Drive, verify old objects & restore, then repeat with encrypted `.hbe` configuration import.
