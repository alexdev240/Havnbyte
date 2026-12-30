# Recovery and Disaster Restoration

Havnbyte is designed so your verified backups stay readable ordinary files in Google Drive even if the entire gateway LXC disappears.

## Scenario A: Gateway Lost — Direct Restore from Google Drive
Open Google Drive and navigate to `Havnbyte/<bucket>/<nested-path>/`. Every verified backup is stored as an ordinary, unencrypted, unsplit file matching the original bytes and filename. Download directly in a browser and restore into AMP or Coolify.

## Scenario B: Rebuild on a Fresh Debian LXC (No Original Database)
1. Install Havnbyte on a fresh LXC and claim the new administrator account.
2. Under **Settings → Connection**, authorize the **same personal Google account** using the **original Google OAuth Client ID and Secret** (`drive.file` scope requires the original OAuth app to see previously created files).
3. Under **Settings → Export & Recovery**, click **Dry run** to preview discovered buckets, verified objects, ignored foreign files, and any ambiguous keys.
4. Click **Rebuild index** to populate the fresh SQLite catalog from the Drive recovery manifest (`.havnbyte-manifest.json`) and verified Drive `appProperties`.
5. Note: Pending bytes that only existed on the lost local cache disk (for example in opt-in local acknowledgement mode) **cannot** be recovered.

## Scenario C: Encrypted Configuration Export & Import
- **Export:** Under **Settings → Export & Recovery**, provide a separate export password (minimum 8 characters) to download `havnbyte-config.hbe` (Argon2id + AES-256-GCM, completely separate from the machine-local `master.key`).
- **Import:** Upload `havnbyte-config.hbe` and enter the export password. Havnbyte validates the password, authentication tag, and JSON schema completely before modifying the live SQLite database inside a single transaction.

## Scenario D: Accidentally Trashed File in Drive
1. Click **Check missing files** under **Settings → Export & Recovery** (temporary auth/network failures never flag files as missing).
2. In **Files**, select the object marked `trashed` and click **Restore from trash**.

## Local Administrator Lockout Recovery
If locked out of the management UI, run directly on the LXC host:
```sh
havnbyte reset-password --data-dir /var/lib/havnbyte --password "your-new-strong-password"
```
This resets the local owner password and invalidates all active web sessions.
