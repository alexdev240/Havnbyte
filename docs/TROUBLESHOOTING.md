# Troubleshooting

## Health Probes (Uptime Kuma)
- **Liveness:** `GET http://<host>:8080/healthz` -> `200 {"status":"ok"}`
- **Readiness:** `GET http://<host>:8080/readyz` -> `200 {"status":"ready"}` when DB, cache mount, and no critical incidents are open; `503` when unready or degraded. No secrets or personal paths are ever exposed on health endpoints.

## Common Issues

### Google Drive callback rejected (`redirect_uri_mismatch` or invalid URI)
- Google OAuth Web clients reject raw private IP addresses (`192.168.x.x`) and `.local` hostnames.
- `localhost` redirects back to the browser machine, not the LXC.
- Use a registered HTTPS hostname under a domain you own with local DNS pointing to the LXC LAN IP, or localhost through the SSH port forward described in [SETUP.md](SETUP.md#4-personal-google-drive-oauth-drivefile-only).
- Plain `http://` works only for localhost. Havnbyte refuses other `http://` callbacks because Google does.
- `redirect_uri_mismatch` means the callback in Google Cloud differs from the saved one. Copy the exact callback shown under **Settings → Connection**, including scheme and port.
- **Authorize Google Drive** stays disabled while the callback is invalid or has unsaved changes.

### Google Drive disconnects after 7 days
- Your Google Cloud OAuth consent screen is still in **Testing** mode. Publish it to **In production** (you can continue using it privately for your own account) and re-authorize under **Settings → Connection**.

### S3 client gets `AccessDenied` or `NoSuchBucket`
- Confirm the access key is active (not revoked) and holds the required `read`, `write`, or `delete` grant on that specific bucket.
- Confirm path-style addressing is enabled (or `--s3-base-domain` + DNS/SAN cert for virtual-hosted-style clients like AMP).

### Upload rejected with `InsufficientStorage`
- Check **Overview → Local cache** and ensure free space remains above the 2 GiB safety reserve headroom.
- Havnbyte will never discard the only copy of accepted pending bytes to make room for a new upload.

### Service refuses to start after reboot
- Verify the dedicated cache volume is mounted at `/var/cache/havnbyte` and owned by `havnbyte:havnbyte`. Havnbyte fails closed if the cache mount is missing.
- Inspect service logs: `journalctl -u havnbyte -n 100`.
