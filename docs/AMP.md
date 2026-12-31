# Using Havnbyte with CubeCoders AMP

> **Status:** `PENDING` live AMP validation: a separate disposable AMP installation needs its own licence (automated AWS SDK v2 and MinIO Go v7 checks pass).

## 1. Create a Bucket and Scoped Key
1. In Havnbyte, create a bucket named `amp`.
2. Create an access key named `amp-backups` with **read**, **write**, and **delete** grants on `amp` only.
3. Keep acknowledgement mode set to **Remote verification** (default). If AMP's client timeout triggers before a very large backup finishes verifying on Google Drive, review the tradeoff carefully before switching the bucket to local acknowledgement.

## 2. Configure AMP S3 Storage
In AMP's backup configuration:
- **Service URL / Endpoint:** `https://havnbyte.yourdomain.tld:9000` (include the scheme `https://`).
- **Region:** `us-east-1`
- **Bucket:** `amp`
- **Access Key / Secret Key:** From step 1.

### Addressing Style Note
CubeCoders AMP has historically favored **virtual-hosted-style** URLs (`amp.havnbyte.yourdomain.tld:9000`). Havnbyte supports:
- **Path-style** by default (`https://host:9000/amp/...`).
- **Virtual-hosted-style** when started with `--s3-base-domain havnbyte.yourdomain.tld` and configured with a wildcard/SAN TLS certificate covering `*.havnbyte.yourdomain.tld` plus local DNS entries pointing `<bucket>.havnbyte.yourdomain.tld` to your LXC IP.

## 3. Verification Checklist (Live Acceptance)
- Run AMP storage validation against the disposable `amp` bucket.
- Create a small game backup, inspect it in Havnbyte **Files** (confirm `Verified` badge and SHA-256), and confirm it appears as an ordinary file in Google Drive under `Havnbyte/amp/...`.
- Restore to a disposable instance and compare representative files.
- Test AMP retention pruning and confirm deleted files move to Google Drive trash rather than being permanently purged.
