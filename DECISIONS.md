# Approved decisions

The numbers trace the original design choices. Follow SPECIFICATION.md for behavior. Record subsequent implementation decisions with rationale, alternatives, consequences and evidence. Owner approval is required to change these commitments.

| Choices | Decision |
| --- | --- |
| 1–7 | Full web-only administration, hybrid caching, general S3 backup support, readable files, one Drive account, automatic Proxmox installation and a public low-maintenance project. |
| 8–15 | Remote verification by default with opt-in local acknowledgement, bounded outage queue, trash, optional retention, fresh discovery and encrypted export, checksum each upload, 5–50 GB target, S3 and web restores. |
| 16–24 | One administrator, local login plus optional Pocket ID, named scoped keys, LAN only, separate ports, own OAuth client, restricted file access, encrypted secrets and redacted operational audit. |
| 25–33 | Minimal monochrome interface, system theme, indigo, comprehensive dashboard, collapsible sidebar, full browser, responsive mobile, guided setup and premium motion. |
| 34–40 | Discord and SMTP only, event controls, bucket inactivity thresholds, HTTP health checks, aggregated history, customizable reports and scheduled bandwidth and concurrency limits. |
| 41–49 | One host command, default and advanced setup, 2 cores / 1 GB / 8 GB + 100 GB, update channels, automatic patches and rollback, conservative recovery, public GitHub automation within free resources and independent operation. |
| 50–58 | Go, React with TypeScript, Tailwind and shadcn/ui, SQLite WAL, one binary, official Drive API, maintained S3 components, separate cache mount, AMD64 and ARM64, simulated and live validation. |
| 59–67 | Root per installation with bucket subfolders, missing-file alert and recovery, ignore foreign additions, pressure cleanup, configurable cache lifetime, verified replacement then trash, quotas, durable resume and growth estimate. |
| 68–75 | Havnbyte, connected geometric mark, descriptive tagline, centered subtly animated login, English only, polished README, zero telemetry and MIT. |
| 76–86 | Autonomous implementation, sequential validation with parallel work where useful, persistent instructions, strict tests and independent review, no fake features, explicit remaining external validation, owner approves scope changes, autonomous Git and releases. Portable launch across agents. |

## Implementation defaults to verify

- Default to explicit minor upgrades alongside manual majors. Stable patches apply automatically. Keep channels and schedule configurable.
- The images illustrate layout. Device theme, real metrics and accessible controls govern the runtime.
- Prefer the shortest safe path to a verified remote copy. When a client's timeout conflicts with remote acknowledgement, surface the tradeoff. Never switch modes silently.
- For decisions that need owner review, record the affected requirement, impact, preferred resolution and pending status here. Continue unrelated work.

## Recorded implementation decisions

### D-M0-01 · S3 HTTP server architecture (focused `internal/s3gw` over `versitygw` / `gofakes3`)
- **Evaluated**: `github.com/versity/versitygw v1.12.0` (`embedgw` / `s3api`), `github.com/johannesboyne/gofakes3`, and a focused stdlib `net/http` S3 server (`internal/s3gw/`).
- **Evidence**:
  - `versitygw` requires implementing a 61-method `backend.Backend` interface, pulls heavy unrelated transitive dependencies (Azure Blob SDK, LDAP, Vault, DataDog, NATS, RabbitMQ, Kafka, ScoutFS, Fiber v3/fasthttp, `pkg/xattr`), enforces package-level globals preventing multiple concurrent instances per process, and models IAM via `RootUserConfig` + policy evaluator instead of direct per-bucket `list/read`, `write`, `delete` grants.
  - `gofakes3` is a test double with documented XML/presigned quirks (such as omitting `<IsTruncated>false</IsTruncated>`).
  - Our focused `internal/s3gw/` uses Go stdlib `net/http`, `encoding/xml`, and constant-time HMAC-SHA256 SigV4 verification (header, presigned query, and `aws-chunked` streaming decoder), zero package globals, zero extra runtime deps, and enforces exact per-bucket grants on every request. It passed `aws-sdk-go-v2/service/s3 v1.119.6` and `minio-go/v7 v7.4.1` round-trip tests in M0.
- **Tradeoff**: We own SigV4 canonicalization and S3 XML edge cases directly, mitigated by continuous cross-SDK tests against official AWS SDK v2 and MinIO Go SDK (plus AWS CLI in Linux/live validation).

### D-M0-02 · Pure Go SQLite driver (`modernc.org/sqlite v1.64.0`)
- **Choice**: `CGO_ENABLED=0` with `modernc.org/sqlite` configured for `WAL`, `synchronous=FULL`, `foreign_keys=ON`, and `busy_timeout=5000`.
- **Rationale**: Zero-CGO cross-compilation from any OS to `linux/amd64` and `linux/arm64` static binaries, single-writer pool avoiding `SQLITE_BUSY`, and native transactional snapshots via `VACUUM INTO`.

### D-M0-03 · Go toolchain `1.27.5` & frontend stack
- **Choice**: Go `1.27.5` (`go.mod`), Node `26.x` (`.nvmrc`), React 19, Vite 8, strict TypeScript 6, Tailwind CSS v4, Radix UI primitives (shadcn/ui pattern), local `@fontsource-variable/inter` and `@fontsource/jetbrains-mono`.
- **Note**: PowerShell 5.1 blocks `.ps1` wrappers; local Windows check script (`scripts/check.ps1`) invokes `npm.cmd`.

