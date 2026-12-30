# Using Havnbyte with Coolify

> **Status:** `PENDING` live Coolify database and instance backup validation.

## 1. Create a Bucket and Scoped Key
1. In Havnbyte, create a bucket named `coolify`.
2. Create an access key named `coolify-backups` with **read**, **write**, and **delete** grants on `coolify` only.

## 2. Add S3 Storage in Coolify
Navigate to **Storage → New Storage**:
- **Endpoint:** `https://havnbyte.yourdomain.tld:9000` (do **not** include the bucket name in the endpoint URL).
- **Bucket:** `coolify`
- **Region:** `us-east-1`
- **Use path-style URLs:** Enabled (`use_path_style_endpoint: true`).
- **Access Key / Secret Key:** From step 1.
- If using Havnbyte's local private CA, ensure the Coolify server/worker container trusts `havnbyte-local-ca.crt` rather than disabling TLS verification.

## 3. Restoring Database & Instance Backups
- **Database restore:** Locate the object key in Havnbyte **Files** (Coolify stores paths like `data/coolify/backups/databases/<team>/<db>/<file>.gz`), select **Import Backup → Select from S3** in Coolify, paste the key, click **Check File**, and restore.
- **Instance recovery:** Keep Coolify's own `APP_KEY` and recovery materials backed up separately — backup archives stored on Drive cannot decrypt Coolify secrets without Coolify's original `APP_KEY`.
- Files are also directly downloadable from Google Drive under `Havnbyte/coolify/...` or from the Havnbyte dashboard even if Coolify is offline.
