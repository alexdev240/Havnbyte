# Installing and Configuring Havnbyte

> **Status note:** Automated tests and mocked Proxmox installer checks pass. Owner setup, Google Drive authorization, the installer, a 5 GiB interrupted backup and restore, a Coolify database restore, an AMP 2 backup and restore, and fresh-guest recovery passed live. AMP scheduled backups and retention, Coolify instance backup, local CA TLS and the 50 GB run are `PENDING` — see [TESTING.md](../TESTING.md).

## 1. Proxmox VE LXC Installation

Download `install-proxmox.sh` from a qualified release (or from this repository once verified) and run it on your Proxmox VE host as `root`:

### Default installation
Creates an unprivileged Debian 12 LXC with **2 CPU cores, 1 GB RAM, 8 GB root disk, a separate 100 GB cache mount (`/var/cache/havnbyte`), hostname `havnbyte`, DHCP, and auto-start**:

```sh
bash scripts/install-proxmox.sh --default
```

Use `--dry-run` first to verify preflight checks (storage capacity, CT ID availability, Proxmox CLI tools) without modifying your host.

### Advanced installation
Customize container ID, hostname, compute, storage pools, VLAN, or static IP:

```sh
bash scripts/install-proxmox.sh --advanced \
  --ctid 205 \
  --hostname havnbyte \
  --cores 2 \
  --memory 1024 \
  --root-size 8 \
  --cache-size 100 \
  --root-storage local-lvm \
  --cache-storage local-lvm \
  --bridge vmbr0 \
  --vlan 20 \
  --ip 192.168.20.50/24,gw=192.168.20.1 \
  --onboot 1
```

The installer never overwrites an existing container ID. At completion it prints:
- Management URL (`http://<ip>:8080`)
- S3 endpoint (`http://<ip>:9000`)
- One-time claim token (stored at `/var/lib/havnbyte/claim.token`, mode `0600`, deleted once claimed)

## 2. Browser Setup Wizard

Open the management URL from any browser on your LAN:
1. Paste the one-time claim token and create your single administrator login.
2. Create your first bucket (e.g. `amp` or `coolify`). Leave acknowledgement mode on **Remote verification** (default) unless you explicitly accept local-cache data-loss risk.
3. Generate a named S3 access key scoped only to that bucket. Copy the secret key immediately — it is displayed once and stored encrypted at rest.

## 3. LAN HTTPS / Trusted TLS

Under **Settings → Network & TLS**, generate a local private ECDSA P-256 Root CA and SAN certificate covering your LAN hostname and IP address, or upload your own PEM certificate/key pair. Download `havnbyte-local-ca.crt` and trust it on your browser and backup client machines. Restart Havnbyte after applying a new certificate.

## 4. Personal Google Drive OAuth (`drive.file` only)

1. In Google Cloud Console, create a personal project, enable the **Google Drive API**, and create an **OAuth 2.0 Web Application** client.
2. Add your exact authorized redirect URI (example: `https://havnbyte.yourdomain.tld:8080/api/auth/google/callback`).
   - **Important:** Google rejects raw private LAN IPs (`192.168.x.x`) and `.local` hostnames. A `localhost` redirect points back to your browser's PC, not the LXC. Use a registered hostname under a domain you own with local DNS pointing to the LXC and trusted HTTPS — no public port forwarding is required.
   - **If you open the dashboard by LAN IP** (`http://<container-ip>:8080`), **Settings → Connection** warns you before authorization and shows both working options. A reverse proxy with a trusted certificate also works: use its public hostname in the callback, for example `https://backup.example.com/api/auth/google/callback`.
   - **Without a hostname**, forward a port through the Proxmox host. Run this on the computer with your browser and keep it open until Drive is connected:

     ```sh
     ssh -N -L 8080:<container-ip>:8080 root@<proxmox-host>
     ```

     Open `http://localhost:8080`, sign in, and register and save `http://localhost:8080/api/auth/google/callback`. The tunnel is needed again only when you re-authorize. If Havnbyte serves HTTPS, use `https://` in both addresses.
3. Leave the scope limited strictly to `https://www.googleapis.com/auth/drive.file`.
4. **Testing-mode warning:** Apps left in Google's "Testing" status issue refresh tokens that expire after **7 days** for personal Gmail accounts. Publish your personal app to "In production" for long-lived offline access.
5. Enter the Client ID, Client Secret, and Redirect URI under **Settings → Connection**, validate, and click **Authorize Google Drive**.

## 5. Optional Pocket ID (OpenID Connect)

Under **Settings → Auth**, enter your Pocket ID issuer URL, client ID, client secret, redirect URI, and the exact approved `sub` claim to bind to your single owner account. Local recovery login always remains available.
