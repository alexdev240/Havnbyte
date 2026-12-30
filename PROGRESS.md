# Havnbyte progress

| Field | Current handoff |
| --- | --- |
| Branch | `main` (PVE 9.3.1 `lost+found` `chown` fix fast-forward merged from `fix/proxmox-lost-found-chown`) |
| Completed | **M0–M6** and **release hardening** green on `main` (`6d90f83`, CI `52855438780`). **PVE 9.3.1 installer fix** on `fix/proxmox-lost-found-chown`: removed `-R` from `chown` in `scripts/install-proxmox.sh` so ext4 `/var/cache/havnbyte/lost+found` does not fail with `Permission denied` in unprivileged LXCs, corrected dry-run checksum wording (`verify against SHA256SUMS on install`), updated `docs/PROXMOX_TEST_GUIDE.md`, and added a 7th regression test + mock `chown` guard in `scripts/test-installer.sh`. Recorded sanitized partial PVE 9.3.1 bootstrap evidence in `TESTING.md` and `README.md`. |
| Next | Re-run the updated upstream installer end-to-end on the disposable Proxmox VE environment and complete the remaining `PENDING` live acceptance suite in `docs/PROXMOX_TEST_GUIDE.md` (ownership claim, LAN TLS, personal Google Drive `drive.file`, AMP, Coolify, 5 GB & 50 GB interrupted soak, fresh-guest rebuild), record actual results in `TESTING.md`, and configure offline Ed25519 release signing keys before tagging `v1.0.0`. |
| Evidence | Fix `5053535` (CI `52858671152` PASS: `Web`, `Go -race`, `CGO_ENABLED=0`, cross-builds, `govulncheck@v1.11.0`, 7-test `scripts/test-installer.sh` with `lost+found` regression guard & dry-run wording check; local `scripts/check.ps1` exit `0`). Partial live PVE 9.3.1 run (`6d90f83`, unprivileged Debian 12 LXC, separate `local-lvm` cache): advanced `--dry-run`, LXC creation, staged `linux/amd64` SHA-256 verification via `file://`, service running as `havnbyte`, `/healthz` & `/readyz` `200`, unsigned S3 `403`, and browser setup step 1 passed after removing `-R` from `chown` around `/var/cache/havnbyte/lost+found`. Full installer re-run, TLS, ownership claim, Drive, client restores, fresh-guest rebuild, and soak remain `PENDING`. Previous `main` baseline `6d90f83` CI `52855438780` PASS. |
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
