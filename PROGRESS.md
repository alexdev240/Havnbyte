# Havnbyte progress

| Field | Current handoff |
| --- | --- |
| Branch | `main` (release hardening fast-forward merged from `feat/release-hardening`) |
| Completed | **M0–M6** implemented and green on `main` (`f50977a`, CI `52850731870`). **Release hardening** completed on `feat/release-hardening`: installer `SHA256SUMS` verification & safe positional argument passing, signed manifest generation (`sign-manifest`) + compile-time trust root slot (empty in repo) + downgrade rejection + safe stop/snapshot/restart/rollback updater integration, SHA-pinned Node-24-native GitHub Actions & pinned `govulncheck@v1.11.0`, Dependabot `typescript` semver-major ignore (fixes `52847420457`), remaining low/hardening review fixes (recursive audit redaction, dummy Argon2id on unknown user, CSRF on logout, SigV4 `host` & credential date check, staging lease/remove lock & dir sync), local headless Chromium E2E verification (`docs/screenshots/`), 4 real bugs fixed from E2E (`inWizard` flow, `formatListenURL`, nil-slice JSON in `handleOverview`, Tailwind v4 `@custom-variant dark` light-mode button contrast), and `docs/PROXMOX_TEST_GUIDE.md`. |
| Next | Run the disposable live acceptance suite in `docs/PROXMOX_TEST_GUIDE.md` (Proxmox VE LXC, personal Google Drive `drive.file`, AMP, Coolify, 5 GB & 50 GB interrupted soak, fresh-guest discovery), record actual results in `TESTING.md`, and configure offline Ed25519 release signing keys before tagging `v1.0.0`. |
| Evidence | Release hardening `373c8a6` (CI `52854506841` PASS: `Web`, `Go -race`, `CGO_ENABLED=0`, cross-builds, `govulncheck@v1.11.0`, 6-test `scripts/test-installer.sh`). Local checks: `powershell -ExecutionPolicy Bypass -File .\scripts\check.ps1` exit `0`; `node web/scripts/e2e-browser.mjs` exit `0` (Chrome, `1440x900` dark/light + `360x800` light, reduced motion, zero overflow, zero errors); visually inspected all 4 screenshots in `docs/screenshots/`. Previous `main` baseline `f50977a` CI `52850731870` PASS. |
| Independent review | Initial read-only audit (`8fbb8e57-5afb-461e-b40b-c9b79295c8c7`) completed; critical, high, medium, and remaining low/hardening items addressed. |
| Blockers | Live acceptance tests require disposable Proxmox VE, Google Drive, AMP, and Coolify targets. |
| Pending decisions | Do not invent or commit a production Ed25519 trust root key, and do not tag a stable `v1.0.0` release until live acceptance gates in `TESTING.md` pass. |

## Copyable resume prompt

Paste into Antigravity, Codex, or Claude Code from the repository root:

> Continue Havnbyte from PROGRESS.md. Verify git status and the latest CI run on main, follow AGENTS.md and MASTER_PROMPT.md, check docs/PROXMOX_TEST_GUIDE.md and TESTING.md for any newly recorded live results, and complete the next unblocked task without tagging a stable release until live acceptance passes.

## Clean clone resume

```sh
git clone https://github.com/alexdev240/Havnbyte.git
cd Havnbyte
./scripts/check.sh   # or: powershell -ExecutionPolicy Bypass -File .\scripts\check.ps1
```
