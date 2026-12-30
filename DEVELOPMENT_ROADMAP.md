# Implementation sequence

Proceed automatically when a milestone passes. If a live dependency is unavailable, mark the affected gate pending and continue everything else. Track actual progress in PROGRESS.md.

| Stage | Deliverable | Exit evidence |
| --- | --- | --- |
| M0 · Foundation | Pin tools, local bootstrap, CI checks, Go module, web build, embedded assets, SQLite migration and disposable test infrastructure. Evaluate mature S3 libraries and Google callback constraints. | Clean checkout builds with one documented command. Signed probe exercises a real library. Document compatibility gaps and tested versions. |
| M1 · Durable vertical slice | A scoped bucket, signed upload, persisted cache, resumable Drive adapter, digest verification, listing and download. Define S3 errors and UI event contracts. | Byte comparison after process interruption, no early remote success, bounded memory and clean retry. |
| M2 · S3 and recovery | Complete multipart, presigning, ranges, grants, retries, replacement, trash, discovery, quotas, retention, disk pressure and cache policies. | Protocol matrix and crash injection pass. Rebuild the catalog without the original database. |
| M3 · Ownership and setup | Secure claim, local owner, Pocket ID, Google wizard, protected credentials, web-only settings, encrypted export and import. | Setup from a second LAN machine, access isolation and a recovery rehearsal. |
| M4 · Product interface | Deliver every page in DESIGN_SYSTEM.md, reactive transfers, mobile layouts, actionable failures, file recovery and accessibility. | Browser checks in both themes and screenshots from the actual build. |
| M5 · Operations | Schedules, bandwidth and concurrency control, events, SMTP and Discord, reports, health endpoints, forecasting, history rollups and recovery automation. | Clock-controlled tests, outage drills, notification deduplication and recovery signals. |
| M6 · Distribution | Native installer, default and advanced flows, signed updates, state backup and rollback, AMD64 and ARM64 artifacts. | Disposable installation, tampered update rejection, simulated migration failure and clean rollback. |
| M7 · Qualification | Real client matrix, 50 GB interrupted restore, independent review, clean-machine handoff, documentation and release. | TESTING.md gates and recorded limitations, validated GitHub release assets, checked README install command. |

After M0, the frontend, protocol integration and installer may progress in parallel against agreed contracts. Use isolated worktrees when parallel agents are available. Merge small reviewed changes continuously. Avoid test suites that require private credentials to run in public CI.

## Automation

Run essential checks on changes, cancel obsolete runs, use standard public Linux GitHub runners and short-lived workspaces. Keep large files, real customer data and 50 GB soak tests out of hosted CI. Pin actions, restrict workflow grants and separate untrusted pull request checks from trusted publishing. Add grouped dependency update proposals, lint, type checks, tests, security and secret scanning, compatibility jobs and generated release notes. Do not execute untrusted PR code with release secrets.

Build and test locally as well as in CI. On a qualified version, publish release binaries, checksums, verifiable signatures, installation scripts and release notes directly to GitHub Releases. Document reproducibility, offline recovery and key rotation. Do not commit generated binaries, retain unnecessary Actions artifacts, run paid jobs or require a developer-hosted service. Keep stable releases gated on evidence even when autonomous.
