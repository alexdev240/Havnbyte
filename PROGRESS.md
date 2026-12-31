# Havnbyte progress

| Field | Current handoff |
| --- | --- |
| Branch | `feat/oauth-lan-callback-guidance`, based on `main` at `5d3872c`. Pushed for review, not merged or released. |
| Completed | **OAuth callback guidance (this branch):** Settings → Connection validates the callback while it is edited, shows the exact callback to register, and for a LAN IP blocks authorization and explains the HTTPS hostname and localhost port-forward options. The server now also rejects non-localhost `http://`, private hostnames, wrong paths, credentials and fragments, and checks the saved callback again before redirecting to Google. Reverse proxy hostnames and localhost still work. **Earlier:** **M0–M6** and **release hardening** green on `main` (`6d90f83`, CI `52855438780`). **PVE 9.3.1 installer fix** on `fix/proxmox-lost-found-chown`: removed `-R` from `chown` in `scripts/install-proxmox.sh` so ext4 `/var/cache/havnbyte/lost+found` does not fail with `Permission denied` in unprivileged LXCs, corrected dry-run checksum wording (`verify against SHA256SUMS on install`), updated `docs/PROXMOX_TEST_GUIDE.md`, and added a 7th regression test + mock `chown` guard in `scripts/test-installer.sh`. Recorded sanitized partial PVE 9.3.1 bootstrap evidence in `TESTING.md` and `README.md`. |
| Next | Continue `docs/PROXMOX_TEST_GUIDE.md` with disposable AMP and Coolify backup and restore checks, the 5 GB and 50 GB soak, fresh-guest rebuild and an installer re-run. Record results in `TESTING.md`. Configure offline Ed25519 release signing keys before tagging `v1.0.0`. |
| Evidence | This branch: all `scripts/check.ps1` steps (run as parallel parts) and `web/scripts/e2e-browser.mjs` passed locally on Windows. The SSH port-forward steps are not live tested. Live evidence reported by Codex (build commit not recorded here): owner setup passed, a bucket and a scoped key were created, HTTPS through a reverse proxy with Cloudflare Access and Pocket ID sign-in worked, and Google Drive showed `Connected (authorized)`. A disposable 64 KiB random fixture passed S3 PUT and GET (HTTP 200, byte-for-byte match). The dashboard reported Verified. With only this fixture’s cache file temporarily moved aside, the dashboard restored the file from Drive. The cache path remained absent through download and the restored SHA-256 matched the original. The cache file was returned and the temporary read/write key was revoked. This tested the earlier installed binary, not the OAuth changes. Cold S3 GET, direct Drive download, fresh catalog recovery and client-specific restores remain untested. Baseline: fix `5053535` passed CI `52858671152`; earlier partial PVE 9.3.1 results are in `TESTING.md`. |
| Independent review | Initial read-only audit (`8fbb8e57-5afb-461e-b40b-c9b79295c8c7`) completed; critical, high, medium, and remaining low/hardening items addressed. |
| Blockers | None for this branch. The remaining live tests need the disposable targets Codex manages. |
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
