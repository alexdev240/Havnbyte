# Using Havnbyte with CubeCoders AMP

> **Status:** A manual backup and restore passed live with AMP 2.8.0.12 and path-style addressing. Scheduled backups, retention pruning, deletion from S3, virtual-hosted-style addressing and AMP 3 are `PENDING`. See [TESTING.md](../TESTING.md).

## 1. Create a Bucket and Scoped Key
1. In Havnbyte, create a bucket named `amp`.
2. Create an access key named `amp-backups` with **read**, **write**, and **delete** grants on `amp` only.
3. Keep acknowledgement mode set to **Remote verification** (default). If AMP's client timeout triggers before a very large backup finishes verifying on Google Drive, review the tradeoff carefully before switching the bucket to local acknowledgement.

## 2. Configure AMP S3 Storage
Manage the instance, then open **Configuration → Backups → Cloud**:
- **Use S3 Storage for Backups:** On.
- **S3 Service URL:** `https://havnbyte.yourdomain.tld:9000`, or `http://<LAN IP>:9000` without TLS. Include the scheme.
- **S3 Authentication Region:** `us-east-1`
- **S3 Bucket Name:** `amp`
- **Force Path Style:** On, unless you set up virtual-hosted-style below.
- **S3 Access Key / S3 Secret Key:** From step 1.

In the live test a manual backup stayed local until it was selected under **Backups** and sent with **Upload to S3**.

### "Unable to upload backup to S3"
AMP's panel can show this with "An unknown error occurred" when an upload takes longer than about 30 seconds, even though the upload succeeds. Havnbyte confirms a backup only after Google Drive has verified it, so larger backups take longer than that. Leave the page and open **Backups** again: a lit cloud icon means that AMP found the backup in S3. In Havnbyte, **Files** should show it as `Verified`.

AMP leaves empty files out of its archives, so they do not come back after a restore.

### Addressing Style Note
CubeCoders AMP has historically favored **virtual-hosted-style** URLs (`amp.havnbyte.yourdomain.tld:9000`). Havnbyte supports:
- **Path-style** by default (`https://host:9000/amp/...`).
- **Virtual-hosted-style** when started with `--s3-base-domain havnbyte.yourdomain.tld` and configured with a wildcard/SAN TLS certificate covering `*.havnbyte.yourdomain.tld` plus local DNS entries pointing `<bucket>.havnbyte.yourdomain.tld` to your LXC IP.

## 3. Verification Checklist (Live Acceptance)
- Run AMP storage validation against the disposable `amp` bucket.
- Create a small game backup, inspect it in Havnbyte **Files** (confirm `Verified` badge and SHA-256), and confirm it appears as an ordinary file in Google Drive under `Havnbyte/amp/...`.
- Restore to a disposable instance and compare representative files.
- Test AMP retention pruning and confirm deleted files move to Google Drive trash rather than being permanently purged.
