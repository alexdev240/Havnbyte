# Havnbyte progress

| Field | Current handoff |
| --- | --- |
| Branch | `feat/m0-foundation` (merging to `main` after CI passes) |
| Completed | Git synced to design commit `2559bcd`. M0 foundation complete: pinned Go `1.27.5` & Node `26`, `web/` Vite/React 19/strict TS 6/Tailwind v4 with embedded Go SPA handler & optimized icons from `design/havnbyte.png`, `internal/catalog` (`modernc.org/sqlite` WAL + `synchronous=FULL` + initial schema + `VACUUM INTO` snapshot), `internal/crypto` (machine-local AES-256-GCM keyring, Argon2id, password-sealed export), `internal/staging` (UUID paths, atomic reservation, fsync, reader leases, corruption check), `internal/drive` adapter contract, `internal/s3gw` (SigV4 header/presigned/chunked + S3 XML + per-bucket grants), GitHub Actions CI + Dependabot. |
| Next | M1 — Implement Drive v3 HTTP client + faithful fault-injecting fake Drive server, durable transfer worker pool with resumable offset probing and checksum gate, full S3-to-catalog-to-staging-to-Drive vertical slice, and remote/local ack durability tests. |
| Evidence | `scripts/check.ps1` passed on Windows amd64: web typecheck/lint/vitest/build, `gofmt`, `go vet`, `go test` (`catalog`, `crypto`, `staging`, `s3gw` cross-SDK test with `aws-sdk-go-v2/service/s3 v1.119.6` & `minio-go/v7 v7.4.1`), plus static builds for `windows/amd64`, `linux/amd64`, `linux/arm64`. |
| Independent review | Pending (scheduled at M7 for auth, durability, updater, rollback, and CI). |
| Blockers | None for automated development. Live Proxmox/Google Drive/AMP/Coolify/50 GB acceptance tests require disposable targets later. |
| Pending decisions | No open product decisions. Recorded `D-M0-01`..`D-M0-03` in `DECISIONS.md`. |

## Clean clone resume

```sh
git clone https://github.com/alexdev240/Havnbyte.git
cd Havnbyte
./scripts/check.sh   # or: powershell -ExecutionPolicy Bypass -File .\scripts\check.ps1
```
