# Signed Updates and Automatic Rollback

## Update Policy Defaults
- **Channel:** `stable` (configurable to `preview`)
- **Patch versions (`1.0.x`):** Automatic under default policy
- **Minor versions (`1.x.0`):** Explicit owner upgrade
- **Major versions (`x.0.0`):** Manual owner upgrade
- **Offline mode:** Supported; verified manual binary import available

## Verification Before Applying
Before touching the running binary or SQLite database, `havnbyte updater` checks:
1. Ed25519 signature over the canonical manifest JSON against the pinned trust root public key.
2. Exact OS and architecture match (`linux/amd64` or `linux/arm64`).
3. SHA-256 digest match of the candidate binary.

Tampered manifests, bad signatures, wrong architectures, or mismatched hashes are rejected immediately with zero changes.

## Atomic Swap & Rollback Transaction
1. Backs up the running binary to `<backup-dir>/havnbyte.prev`.
2. Creates a transactionally consistent SQLite WAL snapshot via `VACUUM INTO` at `<backup-dir>/havnbyte.prev.db`.
3. Atomically replaces the binary via temp file + `rename(2)`.
4. Restarts the service and probes local `/readyz`.
   - **Cloud outage tolerance:** A `503` response with `status: "degraded"` caused solely by a Google Drive outage does **not** trigger a rollback loop. Only database/cache/process failures trigger rollback.
5. On failure, restores both the previous binary and the consistent SQLite snapshot automatically and restarts the previous version.

## Offline Key Verification
Release assets include `SHA256SUMS` generated in `.github/workflows/release.yml`. Verify downloaded binaries locally with:
```sh
sha256sum -c SHA256SUMS
```
