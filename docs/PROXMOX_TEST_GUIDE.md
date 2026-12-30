# Disposable Proxmox VE Live Test Guide

This guide walks through validating Havnbyte end-to-end on a **disposable** Proxmox VE LXC and **disposable** test accounts/buckets before tagging a stable `v1.0.0` release. **Never run these steps against production backups.**

> **Before starting:** No public `v1.0.0` release tag exists yet. Serve the locally built `bin/havnbyte-linux-amd64` (or `arm64`) and its `SHA256SUMS` from a temporary LAN HTTP server, or pass `--binary-url` and `--checksums-url` pointing at a verified prerelease/artifact host.

---

## 1. Prerequisites

- Proxmox VE host (`root` shell access) with `pct`, `pvesm`, `pveam`, and `pvesh`.
- At least **110 GB** free space on your target storage pool (default: `local-lvm`, 8 GB root + 100 GB cache).
- An **unused** disposable container ID (pick one you will delete at the end, e.g. `990`). Confirm with `pct status 990` (must fail with "does not exist").
- A second PC on the same LAN with a web browser (to prove setup works from another device).
- Optional for live Google Drive tests: a **disposable** personal Google Cloud project + OAuth 2.0 Web Application client (`drive.file` scope only) and a registered HTTPS hostname under a domain you own pointing to the LXC LAN IP.
- Optional for client tests: disposable CubeCoders AMP instance and/or Coolify instance with disposable test data (never real game worlds or production databases).

---

## 2. Build Artifacts & Generate `SHA256SUMS` (Developer Workstation)

```sh
git clone https://github.com/alexdev240/Havnbyte.git
cd Havnbyte
./scripts/check.sh
cd bin
sha256sum havnbyte-linux-amd64 havnbyte-linux-arm64 > SHA256SUMS
python3 -m http.server 8000 --bind 0.0.0.0
```

*Expected:* `check.sh` exits `0` and produces `bin/havnbyte-linux-amd64`, `bin/havnbyte-linux-arm64`, and `bin/SHA256SUMS`. (Replace `DEV_PC_IP` below with your workstation's LAN IP.)

---

## 3. Preflight Dry-Run & Disposable LXC Install (Proxmox Host Shell)

### 3.1 Verify preflight checks (no host changes)
```sh
bash scripts/install-proxmox.sh --advanced \
  --ctid 990 \
  --hostname havnbyte-test \
  --cores 2 \
  --memory 1024 \
  --root-size 8 \
  --cache-size 100 \
  --root-storage local-lvm \
  --cache-storage local-lvm \
  --bridge vmbr0 \
  --ip dhcp \
  --onboot 0 \
  --binary-url "http://DEV_PC_IP:8000/havnbyte-linux-amd64" \
  --checksums-url "http://DEV_PC_IP:8000/SHA256SUMS" \
  --dry-run
```

*Expected:* Prints planned CT ID `990`, compute (`2 cores, 1024 MB RAM`), separate cache volume (`100 GB -> /var/cache/havnbyte`), `Checksum: verify against SHA256SUMS on install`, and exits `0` with `Dry run complete — no changes made.`

### 3.2 Run negative safety checks (optional, read-only)
```sh
# Should fail refusing insufficient free space if pool cannot hold 99999 GB:
bash scripts/install-proxmox.sh --default --ctid 990 --cache-size 99999 --dry-run || echo "PASS: rejected oversized cache"
```

### 3.3 Create disposable LXC
Re-run the command from **3.1** without `--dry-run`.

*Expected:*
- Downloads Debian 12 template if absent.
- Creates unprivileged LXC `990` with `mp0` mounted at `/var/cache/havnbyte` (`backup=0`).
- Verifies `SHA256SUMS` inside the container (`havnbyte-linux-amd64: OK`).
- Enables and starts `havnbyte.service` as unprivileged user `havnbyte`.
- Prints Management URL (`http://<LXC_IP>:8080`), S3 endpoint (`http://<LXC_IP>:9000`), and one-time claim token.

---

## 4. Verify Systemd, Mounts & Redacted Health Endpoints

On the Proxmox host:
```sh
pct exec 990 -- systemctl status havnbyte --no-pager
pct exec 990 -- findmnt /var/cache/havnbyte
pct exec 990 -- curl -fsS http://127.0.0.1:8080/healthz
pct exec 990 -- curl -i -sS http://127.0.0.1:8080/readyz
pct exec 990 -- journalctl -u havnbyte -n 30 --no-pager
```

*Expected:*
- `havnbyte.service` is `active (running)` as user `havnbyte`.
- `/var/cache/havnbyte` is a separate mounted filesystem (not rootfs).
- `/healthz` returns `200 {"status":"ok"}`.
- `/readyz` returns `200 {"status":"ready"}` (zero secrets, no paths/tokens).

---

## 5. Browser Claim, TLS & Google Drive OAuth (Second LAN PC)

1. Open `http://<LXC_IP>:8080` from a **second PC** on your LAN.
2. Paste the one-time claim token, create a disposable admin username & password (>= 10 chars).
3. Create bucket `amp-test` (ack mode: **Remote verification**).
4. Issue access key `amp-test-key` (`read/write/delete` on `amp-test` only). Copy both keys immediately.
5. Under **Settings → Network & TLS**, generate a local private CA & leaf certificate covering your test hostname and `<LXC_IP>`. Download `havnbyte-local-ca.crt` and inspect it (or trust temporarily in your test browser/VM).
6. Under **Settings → Connection**, enter your disposable Google OAuth Client ID, Client Secret, and HTTPS redirect URI (`https://<your-hostname>:8080/api/auth/google/callback`), confirm validation passes with zero raw-IP/``.local`` errors, click **Authorize Google Drive**, grant `drive.file` access, and confirm badge turns **Connected**.
7. Test restart persistence: `pct exec 990 -- systemctl restart havnbyte` and verify **Settings → Connection** stays connected without re-authorizing.

---

## 6. S3 Round-Trip, AMP & Coolify Tests

### 6.1 Quick AWS CLI round-trip (disposable test file)
```sh
dd if=/dev/urandom of=/tmp/hb-probe.bin bs=1M count=16
sha256sum /tmp/hb-probe.bin
AWS_ACCESS_KEY_ID="<AK>" AWS_SECRET_ACCESS_KEY="<SK>" \
  aws --endpoint-url http://<LXC_IP>:9000 --region us-east-1 \
  s3 cp /tmp/hb-probe.bin s3://amp-test/probe/hb-probe.bin
AWS_ACCESS_KEY_ID="<AK>" AWS_SECRET_ACCESS_KEY="<SK>" \
  aws --endpoint-url http://<LXC_IP>:9000 --region us-east-1 \
  s3 cp s3://amp-test/probe/hb-probe.bin /tmp/hb-probe-restored.bin
sha256sum /tmp/hb-probe-restored.bin
```
*Expected:* Identical SHA-256 digests; file visible in Google Drive under `Havnbyte/amp-test/probe/hb-probe.bin`; Havnbyte **Files** shows `Verified`.

### 6.2 AMP & Coolify
- **AMP:** Follow [AMP.md](AMP.md) against disposable bucket `amp-test`. Verify storage check, game backup, restore to a disposable instance, and client retention moving deleted backups to Drive trash.
- **Coolify:** Follow [COOLIFY.md](COOLIFY.md) against disposable bucket `coolify-test` (`use_path_style_endpoint: true`). Verify destination check, DB backup & restore of known test rows, and instance backup retrieval separately from the worker container.

---

## 7. 5 GB & 50 GB Interrupted Soak Test

```sh
# Inside a test client with >= 55 GB free tmp space:
dd if=/dev/urandom of=/tmp/hb-5gb.bin bs=1M count=5120 status=progress
sha256sum /tmp/hb-5gb.bin > /tmp/hb-5gb.sha256
# Start upload, interrupt network briefly (e.g. pause firewall/egress for 15s) AND restart havnbyte:
pct exec 990 -- systemctl restart havnbyte
# Monitor RSS and cache disk high-water mark:
pct exec 990 -- ps -o pid,rss,vsz,comm -C havnbyte
pct exec 990 -- df -h /var/cache/havnbyte /
```
Repeat with a 50 GB fixture (`count=51200`). Restore through:
1. S3 client (`aws s3 cp`)
2. Havnbyte web dashboard download
3. Direct Google Drive browser download

*Expected:* All three restores match the original SHA-256 identically. Peak RSS stays well under 1 GB RAM (`MemoryMax=950M`), cache volume preserves the 2 GiB safety headroom, and Drive contains **one** verified copy (not duplicates).

---

## 8. Fresh-Guest Recovery Rehearsal

1. Create a second disposable LXC (`991`) or wipe `/var/lib/havnbyte/havnbyte.db` on `990` after exporting `havnbyte-config.hbe` (**Settings → Export & Recovery**).
2. Reconnect the **same Google account and original OAuth Client ID/Secret**.
3. Run **Dry run**, then **Rebuild index** under **Settings → Export & Recovery**.
4. Verify previously uploaded objects appear, unrelated manual Drive files are ignored, and restored bytes match original SHA-256.
5. Repeat with `.hbe` import and confirm an intentionally wrong password fails cleanly without corrupting live state.

Record all observed versions, timings, RSS, disk peaks, and pass/fail outcomes in [TESTING.md](../TESTING.md).

---

## 9. Safe Cleanup & Teardown

1. Stop the temporary Python HTTP server on your developer PC (`Ctrl+C`) and delete `/tmp/hb-*.bin` test fixtures.
2. Destroy the disposable Proxmox container(s):
   ```sh
   pct stop 990 && pct destroy 990 --purge
   # If you also created 991:
   pct stop 991 && pct destroy 991 --purge
   ```
3. In Google Drive, move the disposable `Havnbyte` test folder to trash (and empty trash only if you want to reclaim disposable test storage).
4. In Google Account → Security → Third-party access, revoke the disposable test OAuth grant if you do not plan to reuse it.
5. Remove `havnbyte-local-ca.crt` from any test PC trust store if you installed it.
