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
