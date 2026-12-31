<img src="design/havnbyte.png" alt="" width="76">

# Havnbyte

A self-hosted S3 gateway for Google Drive.

Point CubeCoders AMP and Coolify at a private S3 endpoint. Keep ordinary, downloadable backup files in a personal Google Drive account. If the gateway disappears, verified files remain directly usable.

**Project status · Implementation and release hardening complete. Partial PVE 9.3.1 bootstrap passed; live acceptance still pending.** Automated unit, integration, cross-SDK, security, fault-injection, updater rollback, mocked installer checksum/`lost+found` regression, and local Chromium browser checks pass. On PVE 9.3.1 (`6d90f83`, unprivileged Debian 12 LXC, separate `local-lvm` cache), advanced dry-run, creation, staged SHA-256 verification via `file://`, service startup as `havnbyte` (after fixing non-recursive `chown`), `/healthz`/`/readyz` `200`, unsigned S3 `403`, and setup step 1 passed. Owner setup, HTTPS through a reverse proxy, and Google Drive authorization have since passed live. The installer re-run, a 5 GiB interrupted backup and restore, a Coolify database restore, an AMP 2 backup and restore, fresh-guest recovery and configuration export/import have passed live on disposable guests. Local CA TLS, AMP scheduled backups and retention, Coolify instance backup, and the 50 GB soak remain `PENDING` — see [TESTING.md](TESTING.md). Keep your existing backups until live acceptance completes.

## Next steps

| Track | Status | What to do |
| --- | --- | --- |
| Code, CI, security hardening & local browser check | **Done** | Maintain on `main`; Actions are SHA-pinned and `govulncheck` is version-pinned. |
| Production release signing key (optional before tagging) | **Owner action when ready to publish** | Generate an offline Ed25519 key pair (see [docs/UPDATES.md](docs/UPDATES.md)), store the public key in repo variable `HAVNBYTE_RELEASE_PUBLIC_KEY` and the private key in secret `HAVNBYTE_RELEASE_SIGNING_KEY`. Never commit private keys. |
| Disposable Proxmox VE live acceptance | **Next live action (`PENDING`)** | Follow [docs/PROXMOX_TEST_GUIDE.md](docs/PROXMOX_TEST_GUIDE.md) step by step on a disposable container and disposable Google Drive/AMP/Coolify test targets, then record results in [TESTING.md](TESTING.md). |
| Stable `v1.0.0` release tag | **Gated on live evidence** | Tag only after all live acceptance gates in [TESTING.md](TESTING.md) pass. |

**Resume prompt for Antigravity, Codex or Claude Code**

> Continue Havnbyte from PROGRESS.md. Verify git status and the latest CI run on main, follow AGENTS.md and MASTER_PROMPT.md, review docs/PROXMOX_TEST_GUIDE.md and TESTING.md for any newly recorded live results, and complete the next unblocked task without tagging a stable release until live acceptance passes.

![Desktop overview concept](design/overview-dark.png)

### Disposable local browser verification screenshots

Captured directly from a disposable local `havnbyte` instance via `node web/scripts/e2e-browser.mjs` (not live Drive/Proxmox data — see [TESTING.md](TESTING.md)):

| Overview (Dark, 1440×900) | Overview (Light, 1440×900) |
| --- | --- |
| ![Local E2E overview dark](docs/screenshots/overview-dark.png) | ![Local E2E overview light](docs/screenshots/overview-light.png) |

| Buckets (Dark, 1440×900) | Overview (Light, 360×800 mobile) |
| --- | --- |
| ![Local E2E buckets dark](docs/screenshots/buckets-dark.png) | ![Local E2E mobile overview light](docs/screenshots/mobile-overview-light.png) |

## What is built

- **Single static Go binary** (`linux/amd64` and `linux/arm64`, `CGO_ENABLED=0`) with embedded React 19 / strict TypeScript / Tailwind v4 dashboard and embedded SQLite WAL migrations (`modernc.org/sqlite`, `synchronous=FULL`).
- **Focused S3 server** (`internal/s3gw`) with constant-time SigV4 (header, presigned URLs, and `aws-chunked` streaming), path-style and optional virtual-hosted-style routing, byte ranges, conditionals, listing (v1/v2), multi-delete, multipart uploads, and per-bucket `read/write/delete` grants.
- **Durable hybrid transfer engine** (`internal/staging`, `internal/transfer`, `internal/drive`) with UUID staging paths, fsync before ack, remote verification by default, opt-in local acknowledgement, resumable Google Drive v3 chunking with offset probing, SHA-256 verification with streamed read-back fallback, sequential multipart streaming (no second full local file), replacement + generation fencing, trash-only deletes, cache eviction protecting pending/leased data, recovery manifest, fresh-install discovery, missing-file reconciliation, and optional retention.
- **Security & ownership** (`internal/mgmt`) with one-time claim token, single local admin (Argon2id + sessions + CSRF + rate limit), optional Pocket ID OIDC bound to one `issuer`/`sub`, local ECDSA CA & SAN TLS certificate generator, personal Google OAuth wizard (`drive.file` only) with LAN redirect validation, encrypted config export/import (`.hbe`), and secret redaction.
- **Operations & distribution** (`internal/ops`, `internal/updater`, `scripts/install-proxmox.sh`) with timezone/DST bandwidth schedules, Discord & SMTP alerts with deduplication, scheduled reports, `/healthz` & `/readyz`, history rollups & growth forecasting, Ed25519-signed manifest generation and updater with safe stop/snapshot/restart/rollback (cloud-outage tolerant), and a checksum-verifying Proxmox VE Debian 12 LXC installer.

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
| [Progress](PROGRESS.md) · [Roadmap](DEVELOPMENT_ROADMAP.md) | Current handoff, resume prompt, and milestones |
| [Disposable Proxmox Test Guide](docs/PROXMOX_TEST_GUIDE.md) | Step-by-step live acceptance runbook and safe cleanup |
| [Setup](docs/SETUP.md) · [Troubleshooting](docs/TROUBLESHOOTING.md) | Proxmox LXC, LAN TLS, Google OAuth, Pocket ID, health probes |
| [AMP](docs/AMP.md) · [Coolify](docs/COOLIFY.md) · [Compatibility](docs/COMPATIBILITY.md) | Client configuration, addressing style, and library evaluation |
| [Recovery](docs/RECOVERY.md) · [Updates](docs/UPDATES.md) | Fresh-install discovery, `.hbe` export, signed updates & key rotation |
| [Testing](TESTING.md) · [Decisions](DECISIONS.md) | Automated pass evidence, pending live tests, and design rationale |

MIT licensed. Zero telemetry, zero analytics, no hosted control plane.
