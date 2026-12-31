# Havnbyte progress

| Field | Current handoff |
| --- | --- |
| Branch | `fix/live-validation-findings`, based on `main` at `64a91e7`. Pushed, not merged or released. |
| Completed | **Live validation (this branch):** installer re-run, upgrade, 5 GiB interrupted soak, Coolify database round trip, fresh guest recovery and encrypted export/import passed on disposable guests. Six defects found there are fixed with regression tests. **Earlier:** OAuth callback guidance (merged), M0–M6, release hardening and the PVE installer fix. |
| Next | Record the 50 GiB soak result. After the owner stores a new Google client secret, force a token refresh before the old one is retired. Then merge this branch, and test AMP when a licence is available, Coolify instance backup and local CA TLS. Configure offline Ed25519 release signing keys before tagging `v1.0.0`. |
| Evidence | See "Live validation, 2026-12-31" in `TESTING.md`. `go vet`, `go test ./internal/...` and the web checks passed locally on Windows. `web/scripts/e2e-browser.mjs` has not been run on this branch. |
| Independent review | Initial read-only audit (`8fbb8e57-5afb-461e-b40b-c9b79295c8c7`) completed; critical, high, medium, and remaining low/hardening items addressed. |
| Blockers | AMP: a separate disposable installation needs its own licence activation. Client secret rotation: waits for the owner to enter the new secret. |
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
