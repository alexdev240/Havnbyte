# Havnbyte Compatibility Matrix & Library Evaluation

This document records tested tool versions, S3 library evaluation results, Google OAuth LAN constraints, and client compatibility notes. Unverified live behaviors are marked `PENDING`.

## Pinned Toolchain

- Go: `1.27.5` (`CGO_ENABLED=0`, pure Go static binaries)
- Node.js: `26.x` (pinned in `.nvmrc`, `engines: >=22.0.0`)
- SQLite driver: `modernc.org/sqlite` (pure Go, WAL mode, `synchronous=FULL`)
- Frontend: React 19, Vite 8, strict TypeScript 6, Tailwind CSS v4, local `@fontsource-variable/inter` and `@fontsource/jetbrains-mono`

## Google OAuth on a Private LAN (Verified Constraints)

Havnbyte uses the owner's personal Google Cloud OAuth 2.0 Web Application client restricted strictly to `https://www.googleapis.com/auth/drive.file`.

| Callback Pattern | Accepted by Google OAuth? | Works from a Second LAN PC? | Notes |
| --- | --- | --- | --- |
| `https://havnbyte.yourdomain.tld:8080/api/auth/google/callback` | Yes | Yes | **Recommended.** Registered hostname on an owned domain with local DNS/split-horizon pointing to the LXC LAN IP and trusted TLS certificate. No public inbound port forwarding required. |
| `http://192.168.1.50:8080/...` or `https://192.168.1.50:8080/...` | No | No | Google OAuth Web client rejects raw private IP addresses as authorized redirect URIs. |
| `http://havnbyte.local:8080/...` | No | No | Google requires a domain with a valid public top-level domain (`.local` is rejected). |
| `http://<public-hostname>/...` | No | No | Google requires HTTPS for every callback except localhost. |
| `http://localhost:8080/...` | Yes (special rule) | Only on the same machine | `localhost` redirects back to the **browser's** computer, not the LXC. Only works if using an SSH local port forward or local browser on the container host. |

### Refresh Token Lifetime Caveat
Google OAuth apps left in **"Testing"** publishing status issue refresh tokens that expire after **7 days** (for non-internal personal Gmail accounts). The setup wizard warns about this explicitly. To obtain long-lived offline refresh tokens, publish the personal OAuth app to "In production" (still usable solely by your own account without Google verification if restricted to your own user under the unverified app screen). Losing the original OAuth client ID prevents `drive.file` access to previously created files after a fresh reinstall.

## S3 Server Library Evaluation (M0 Completed)

| Candidate | Version Tested | Outcome | Rationale |
| --- | --- | --- | --- |
| `github.com/versity/versitygw` | `v1.12.0` | Rejected | 61-method backend interface, unrelated transitive deps (Azure, LDAP, Vault, Kafka, NATS, RabbitMQ, DataDog, Fiber v3/fasthttp, `pkg/xattr`), package-level globals disallowing concurrent test instances, and IAM model misaligned with simple per-bucket grants. |
| `github.com/johannesboyne/gofakes3` | Evaluated via docs | Rejected | Designed as a test mock; documented XML/presigned edge cases (`IsTruncated` omission, partial presigned multipart coverage). |
| `internal/s3gw` (stdlib `net/http` + SigV4) | Go `1.27.5` | **Selected** | Zero bloat deps, bounded 256 KiB streaming, zero package globals, strict per-bucket `read/write/delete` grants, path-style + optional virtual-hosted-style routing. Passes `aws-sdk-go-v2/service/s3 v1.119.6` and `minio-go/v7 v7.4.1` signed round-trip tests. |

## Client Compatibility (AMP & Coolify)

| Client | Configuration Notes | Status |
| --- | --- | --- |
| AWS SDK for Go v2 (`service/s3`) | Path-style (`UsePathStyle: true`), SigV4, region `us-east-1` | Automated tests (M0–M2) |
| MinIO Go SDK (`minio-go/v7`) | `BucketLookupPath`, SigV4, region `us-east-1` | Automated tests (M0–M2) |
| CubeCoders AMP | See [docs/AMP.md](AMP.md) — **Note:** AMP natively leans on virtual-hosted-style URLs (`bucket.endpoint`). Havnbyte supports both path-style (default) and virtual-hosted-style routing (via wildcard/SAN TLS cert + Host header). | Manual backup and restore passed live with AMP 2.8.0.12, path-style. Schedules, retention and AMP 3 are `PENDING`. |
| Coolify (DB & Instance Backups) | See [docs/COOLIFY.md](COOLIFY.md) — Supports `use_path_style_endpoint: true`; enter host without bucket name. | `PENDING` live Coolify validation |
