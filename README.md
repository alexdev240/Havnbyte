<img src="design/havnbyte.png" alt="" width="76">

# Havnbyte

A self-hosted S3 gateway for Google Drive.

Point CubeCoders AMP and Coolify at a private S3 endpoint. Keep ordinary, downloadable backup files in a personal Google Drive account. If the gateway disappears, verified files remain directly usable.

**Project status · Implementation complete (M0–M6 automated checks passing). Live acceptance pending.** Automated unit, integration, cross-SDK, security, fault-injection, updater rollback, and mocked installer checks pass. Live Proxmox VE, personal Google Drive OAuth, AMP, Coolify, and 50 GB soak validation remain `PENDING` — see [TESTING.md](TESTING.md). Keep your existing backups until live acceptance completes.

![Desktop overview concept](design/overview-dark.png)

## What is built

- **Single static Go binary** (`linux/amd64` and `linux/arm64`, `CGO_ENABLED=0`) with embedded React 19 / strict TypeScript / Tailwind v4 dashboard and embedded SQLite WAL migrations (`modernc.org/sqlite`, `synchronous=FULL`).
- **Focused S3 server** (`internal/s3gw`) with constant-time SigV4 (header, presigned URLs, and `aws-chunked` streaming), path-style and optional virtual-hosted-style routing, byte ranges, conditionals, listing (v1/v2), multi-delete, multipart uploads, and per-bucket `read/write/delete` grants.
- **Durable hybrid transfer engine** (`internal/staging`, `internal/transfer`, `internal/drive`) with UUID staging paths, fsync before ack, remote verification by default, opt-in local acknowledgement, resumable Google Drive v3 chunking with offset probing, SHA-256 verification with streamed read-back fallback, sequential multipart streaming (no second full local file), replacement + generation fencing, trash-only deletes, cache eviction protecting pending/leased data, recovery manifest, fresh-install discovery, missing-file reconciliation, and optional retention.
- **Security & ownership** (`internal/mgmt`) with one-time claim token, single local admin (Argon2id + sessions + CSRF + rate limit), optional Pocket ID OIDC bound to one `issuer`/`sub`, local ECDSA CA & SAN TLS certificate generator, personal Google OAuth wizard (`drive.file` only) with LAN redirect validation, encrypted config export/import (`.hbe`), and secret redaction.
- **Operations & distribution** (`internal/ops`, `internal/updater`, `scripts/install-proxmox.sh`) with timezone/DST bandwidth schedules, Discord & SMTP alerts with deduplication, scheduled reports, `/healthz` & `/readyz`, history rollups & growth forecasting, Ed25519-signed updates with automatic SQLite+binary rollback (cloud-outage tolerant), and a Proxmox VE Debian 12 LXC installer.

## Local build & verification

```sh
git clone https://github.com/alexdev240/Havnbyte.git
cd Havnbyte
./scripts/check.sh   # Linux / macOS
# or on Windows PowerShell:
powershell -ExecutionPolicy Bypass -File .\scripts\check.ps1
```

| Documentation | Purpose |
| --- | --- |
| [Progress](PROGRESS.md) · [Roadmap](DEVELOPMENT_ROADMAP.md) | Current status, commits, and next actions |
| [Setup](docs/SETUP.md) · [Troubleshooting](docs/TROUBLESHOOTING.md) | Proxmox LXC, LAN TLS, Google OAuth, Pocket ID, health probes |
| [AMP](docs/AMP.md) · [Coolify](docs/COOLIFY.md) · [Compatibility](docs/COMPATIBILITY.md) | Client configuration, addressing style, and library evaluation |
| [Recovery](docs/RECOVERY.md) · [Updates](docs/UPDATES.md) | Fresh-install discovery, `.hbe` export, signed updates & rollback |
| [Testing](TESTING.md) · [Decisions](DECISIONS.md) | Automated pass evidence, pending live tests, and design rationale |

MIT licensed. Zero telemetry, zero analytics, no hosted control plane.
