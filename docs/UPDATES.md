# Signed Updates and Automatic Rollback

## Update Policy Defaults
- **Channel:** `stable` (configurable to `preview`)
- **Patch versions (`1.0.x`):** Automatic under default policy
- **Minor versions (`1.x.0`):** Explicit owner upgrade
- **Major versions (`x.0.0`):** Manual owner upgrade
- **Offline mode:** Supported; verified manual binary import available

## Verification Before Applying
Before touching the running binary or SQLite database, `havnbyte updater` checks:
1. Ed25519 signature over the canonical manifest JSON against the **compiled-in** trust root public key (`internal/updater.PinnedPublicKeyB64`, injected at release build time via `-ldflags`). Development builds leave this empty so no fake production key is ever checked into Git. Passing `--pubkey` at runtime requires explicit `--allow-custom-pubkey` for disposable tests.
2. Exact OS and architecture match (`linux/amd64` or `linux/arm64`).
3. SHA-256 digest match of the candidate binary.
4. Version monotonicity: downgrades relative to the running version are rejected unless `--allow-downgrade` is explicitly passed.

Tampered manifests, bad signatures, wrong architectures, mismatched hashes, or unexpected downgrades are rejected immediately with zero changes.

## Safe Stop, Atomic Swap & Rollback Transaction
1. Stops the live service (`--stop-cmd`, defaulting to `systemctl stop havnbyte` on Linux) **before** taking backups or swapping files so no writer holds SQLite `-wal`/`-shm`.
2. Backs up the running binary to `<backup-dir>/havnbyte.prev`.
3. Creates a transactionally consistent SQLite WAL snapshot via `VACUUM INTO` (temp file + atomic rename) at `<backup-dir>/havnbyte.prev.db`.
4. Atomically replaces the binary via temp file + `rename(2)`.
5. Starts the service (`--restart-cmd`, defaulting to `systemctl restart havnbyte` on Linux) and probes local `/readyz`.
   - **Cloud outage tolerance:** A `503` response with `status: "degraded"` caused solely by a Google Drive outage does **not** trigger a rollback loop. Only database/cache/process failures trigger rollback.
6. On failure, stops the failed candidate, restores both the previous binary and the consistent SQLite snapshot atomically (reporting any rollback error explicitly), and restarts the previous version.

## Generating Release Signing Keys (Maintainer Setup)
Never commit private signing keys. Generate a real Ed25519 key pair offline when preparing a public release:

```sh
openssl genpkey -algorithm ed25519 -out havnbyte-release-private.pem
# Extract raw 64-byte Go ed25519 private key & 32-byte public key as base64 using a short offline script, then:
# - Store base64 PUBLIC key in GitHub Actions Repository Variable: HAVNBYTE_RELEASE_PUBLIC_KEY
# - Store base64 PRIVATE key in GitHub Actions Repository Secret:  HAVNBYTE_RELEASE_SIGNING_KEY
```

When both are configured, `.github/workflows/release.yml`:
- Injects `HAVNBYTE_RELEASE_PUBLIC_KEY` into both `linux/amd64` and `linux/arm64` binaries via `-ldflags`.
- Runs `havnbyte sign-manifest` to produce `havnbyte-linux-amd64.manifest.json` and `havnbyte-linux-arm64.manifest.json`.
- Includes binaries, installer, and signed manifests in `SHA256SUMS` and attaches them to the draft GitHub Release.

When unset, the release workflow still builds reproducible binaries and `SHA256SUMS`, logs a clear notice, and never invents a signing key.

## Key Rotation
1. Build and ship a transitional release signed by the **old** key that embeds the **new** public key as the compiled-in trust root (or verify out-of-band with `sha256sum -c SHA256SUMS`).
2. After verifying installations migrated, update `HAVNBYTE_RELEASE_PUBLIC_KEY` and `HAVNBYTE_RELEASE_SIGNING_KEY` and retire the old private key offline.

## Offline Verification
```sh
sha256sum -c SHA256SUMS
```

For narrowly scoped non-root service restarts on Debian, see `packaging/systemd/havnbyte-updater.sudoers` (install to `/etc/sudoers.d/havnbyte-updater` mode `0440` only after configuring a real pinned trust root).
