# Verification contract

A row passes only with recorded results. Include sanitized versions, OS and architecture, tested revision, commands, observed outcomes and unresolved gaps. Mark simulated, live, skipped and failed tests separately. Treat missing live targets as pending. Do not claim a restore based on upload logs alone.

## Automated checks

| Area | Exercise | Required result |
| --- | --- | --- |
| Code | Go formatting, vet, tests, race checks where supported, frontend strict typing, lint, component and browser tests, dependency scans | Reproducible checks and no unresolved release-blocking issues |
| S3 | AWS CLI and at least one independent SDK, signed and presigned operations, region, paging, multipart ordering, repeated completion, abort, invalid checksums, ranges and XML errors | Supported clients round-trip identical bytes and metadata. No grants leak across buckets |
| Failure injection | Network loss mid-chunk, stale offset, 429, 5xx, expired resumable session, revoked grant, process kill, reboot, stalled worker and missing cache mount | Bounded retries, offset reconciliation, safe pause, actionable alert and no lost pending bytes |
| Acknowledgement | Disconnect Drive before final response in both modes. Retry after ambiguous completion. Read a locally acknowledged key. | Remote mode never lies, local mode is durable and immediately readable, retry cannot duplicate a published generation |
| Replacement | Interrupt before and after each catalog commit and trash step. Overlap a retry, overwrite, read and delete. | Previous verified copy protected until new one verifies. No stale resurrection or accidental permanent deletion |
| Integrity | Corrupt a staged part or remote digest. Test missing digest and read-back. | Block verification and eviction, preserve recoverable data, notify and recover safely |
| Capacity | Nearly full disks, quota race, cache eviction under active reads, large concurrent reservations and unavailable Drive quota | Preserve headroom, reject or throttle excess safely, keep the service responsive |
| Recovery | Duplicate filenames, Unicode, nested prefixes, manually added objects, trashed objects, invalid export password and missing database | Exact key discovery, unrelated files ignored, recovery possible when accessible and bad import cannot corrupt live state |
| Identity | Claim expiry, session expiry, OIDC subject mismatch, key rotation, revoked access, role boundaries and secret redaction | One owner only. No secret exposure to logs, audit, CI or unauthenticated health probes |
| Operations | Time changes, daylight saving, inactivity, repeated outage, recovery, scheduled digests, cache pressure and bandwidth limits | Predictable scheduling, no notification storm, correct aggregation and meaningful estimates |
| UI | Desktop and mobile, both themes, keyboard, reduced motion, empty, degraded, reconnect, failed login and failed uploads | All actions work with real backend state, no clipped controls, failures remain visible |
| Lifecycle | Clean LXC, conflicting ID, unsupported storage, repeat install, offline restart, signed upgrade, invalid signature, health failure and rollback | No host damage, no lost queue or keys and a working prior version after failed upgrade |

## Live acceptance run

1. Use isolated test buckets and a disposable guest. Record actual client versions and parameters without secrets. Connect personal Drive through the UI from another LAN device. Exercise offline refresh, reconnect and trusted HTTPS.
2. In AMP run storage validation, create a game backup, retrieve it through the native workflow, restore to a disposable instance and compare representative files. Test client retention and Drive trash.
3. In Coolify run destination validation, back up and restore a disposable database, check a known dataset and test instance backup retrieval separately. Document required keys and any manual steps for instance recovery. Test access from the actual worker container.
4. Generate non-sensitive 5 GB and 50 GB fixtures outside Git. Record independent byte counts and SHA-256 digests. Run the default allocation with network interruption during Drive upload, gateway restart during recovery, then restore through S3, UI and direct Drive. Compare bytes and hashes on all paths. Measure RSS, disk high-water mark, throughput, retries, deadlines and number of published copies. Check real default client timeouts.
5. On a new guest reconnect the original OAuth client and account with restricted scope, rebuild the index, verify old objects and restore. Repeat with encrypted settings import. Demonstrate exactly what a lost pending cache cannot recover.
6. Have an independent reviewer examine auth, persistence, release inputs and rollback. Record issues and retest fixes. Verify native binaries on both architectures or explicitly report untested platforms. Reproduce the handoff from a separate clone.

Keep all destructive tests in disposable resources. Use controlled notification sinks. No live credentials in public workflows. A production-ready claim requires the relevant live evidence.
