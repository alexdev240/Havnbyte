# Havnbyte progress

| Field | Current handoff |
| --- | --- |
| Branch | `main` · PR #3 merged. [v1.0.0-beta.1](https://github.com/alexdev240/Havnbyte/releases/tag/v1.0.0-beta.1) published from `9678391` via [release workflow](https://github.com/alexdev240/Havnbyte/actions/runs/53021906982). Public beta only, manual updates. |
| Completed | **Live validation (PR #3):** installer re-run, upgrade, 5 GiB and 50 GiB interrupted soaks, Coolify database and AMP 2 round trips, fresh guest recovery, encrypted export/import and the Google client secret rotation passed on disposable guests. Nine defects found during this work are fixed with regression tests. Drive uploads use 32 MiB chunks, about 60% faster in live tests. **Earlier:** OAuth callback guidance (merged), M0–M6, release hardening and the PVE installer fix. |
| Next | Test AMP scheduled backups and retention, Coolify instance backup and local CA TLS. Configure offline Ed25519 release signing keys before tagging `v1.0.0`. |
| Evidence | See "Live validation, 2026-12-31" in `TESTING.md`. `go vet`, `go test ./internal/...` and the web checks passed locally on Windows. `web/scripts/e2e-browser.mjs` passed on `e5c2fcc`. |
| Independent review | Initial read-only audit (`8fbb8e57-5afb-461e-b40b-c9b79295c8c7`) completed; critical, high, medium, and remaining low/hardening items addressed. The transfer changes in PR #3 have not had an independent review. |
| Blockers | None. |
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
