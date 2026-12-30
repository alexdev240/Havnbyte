# Havnbyte progress

| Field | Current handoff |
| --- | --- |
| Branch | `feat/m1-vertical-slice` (M0 `5d41bdc` merged to `main`, CI green) |
| Completed | **M0**: Pinned Go `1.27.5` / Node `26`, CI + Dependabot, `web/` scaffold + embedded SPA, `catalog`, `crypto`, `staging`, `drive`, `s3gw` (cross-SDK verified). **M1 + M2**: Full `catalog` store (`store.go`, `objects.go`), `transfer` durable worker pool (`engine.go`, `worker.go`, `recovery.go`) covering remote & opt-in local ack, resumable chunking with offset probe & `Retry-After` backoff, SHA-256 verification w/ streamed read-back fallback, sequential multipart streaming without full-file copy, immediate `local_only` multipart reads, replacement + generation fencing + tombstones, trash-only deletes, cache eviction respecting leases & protecting pending bytes, quotas, recovery manifest, fresh-install discovery ignoring foreign files & shortcuts, missing-file reconciliation, restore-from-trash, retention preview & apply. |
| Next | M3 — Claim guard, local admin + Argon2id sessions + CSRF + rate limiting, Pocket ID OIDC, LAN TLS local CA & SAN certs, Google OAuth wizard, encrypted config export/import, full REST API + SSE hub, wire dual listeners (`:8080` mgmt, `:9000` S3) in `cmd/havnbyte`. |
| Evidence | M0 CI run `52846757748` PASSED (Web + Go `-race` + `CGO_ENABLED=0` + `govulncheck` + cross-builds). Local `go test -v ./internal/transfer/...`: 5/5 PASSED (remote/local ack, resumable drop/readback/corrupt digest, multipart/replace/trash/eviction, fresh-install discovery/missing/restore, crash-restart/quota/lease-eviction/retention/local-multipart). |
| Independent review | Pending (scheduled at M7). |
| Blockers | None for automated development. Live Proxmox/Google Drive/AMP/Coolify/50 GB acceptance pending disposable targets. |
| Pending decisions | No open product decisions. See `DECISIONS.md` (`D-M0-01`..`D-M0-03`). |

## Clean clone resume

```sh
git clone https://github.com/alexdev240/Havnbyte.git
cd Havnbyte
./scripts/check.sh   # or: powershell -ExecutionPolicy Bypass -File .\scripts\check.ps1
```
