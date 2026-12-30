#!/usr/bin/env bash
set -euo pipefail

# Havnbyte Proxmox VE unprivileged Debian LXC installer.
# Default allocation: 2 cores, 1024 MB RAM, 8 GB root disk, separate 100 GB cache volume.
# Preflights privileges, Proxmox tools, storage capacity, and CT ID conflicts.
# Never overwrites an existing guest.

VERSION="${HAVNBYTE_VERSION:-latest}"
MODE="default"
CTID=""
HOSTNAME="havnbyte"
CORES=2
MEMORY=1024
ROOT_SIZE=8
CACHE_SIZE=100
ROOT_STORAGE="local-lvm"
CACHE_STORAGE="local-lvm"
BRIDGE="vmbr0"
VLAN=""
IP_CFG="dhcp"
ONBOOT=1
BINARY_URL=""
DRY_RUN=0

usage() {
  cat <<'EOF'
Usage: install-proxmox.sh [options]

Options:
  --default                 Use default allocation (2 cores, 1 GB RAM, 8 GB root, 100 GB cache)
  --advanced                Enable advanced customization flags
  --ctid <id>               LXC container ID (defaults to next free ID)
  --hostname <name>         Container hostname (default: havnbyte)
  --cores <n>               CPU cores (default: 2)
  --memory <mb>             RAM in MB (default: 1024)
  --root-size <gb>          Root disk size in GB (default: 8)
  --cache-size <gb>         Separate cache mount size in GB (default: 100)
  --root-storage <pool>     Proxmox storage pool for root disk (default: local-lvm)
  --cache-storage <pool>    Proxmox storage pool for cache volume (default: local-lvm)
  --bridge <name>           Network bridge (default: vmbr0)
  --vlan <tag>              Optional VLAN tag
  --ip <dhcp|CIDR,gw=IP>    Network addressing (default: dhcp)
  --onboot <0|1>            Start container on boot (default: 1)
  --binary-url <url>        Override release binary tarball URL
  --dry-run                 Validate preflight and print planned actions without modifying host
  -h, --help                Show help
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --default) MODE="default"; shift ;;
    --advanced) MODE="advanced"; shift ;;
    --ctid) CTID="$2"; shift 2 ;;
    --hostname) HOSTNAME="$2"; shift 2 ;;
    --cores) CORES="$2"; shift 2 ;;
    --memory) MEMORY="$2"; shift 2 ;;
    --root-size) ROOT_SIZE="$2"; shift 2 ;;
    --cache-size) CACHE_SIZE="$2"; shift 2 ;;
    --root-storage) ROOT_STORAGE="$2"; shift 2 ;;
    --cache-storage) CACHE_STORAGE="$2"; shift 2 ;;
    --bridge) BRIDGE="$2"; shift 2 ;;
    --vlan) VLAN="$2"; shift 2 ;;
    --ip) IP_CFG="$2"; shift 2 ;;
    --onboot) ONBOOT="$2"; shift 2 ;;
    --binary-url) BINARY_URL="$2"; shift 2 ;;
    --dry-run) DRY_RUN=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "Unknown argument: $1" >&2; usage >&2; exit 2 ;;
  esac
done

# Preflight: root privilege and Proxmox CLI tools.
if [[ "$(id -u)" -ne 0 && "${HAVNBYTE_ALLOW_NONROOT_TEST:-0}" != "1" ]]; then
  echo "ERROR: Must be run as root on the Proxmox VE host." >&2
  exit 1
fi

for cmd in pct pvesm pveam pvesh; do
  if ! command -v "$cmd" >/dev/null 2>&1; then
    echo "ERROR: Required Proxmox command '$cmd' not found. Run this on a Proxmox VE host." >&2
    exit 1
  fi
done

# Determine & check CT ID (never overwrite an existing guest!).
if [[ -z "$CTID" ]]; then
  CTID="$(pvesh get /cluster/nextid)"
fi

if ! [[ "$CTID" =~ ^[0-9]+$ ]] || [[ "$CTID" -lt 100 ]]; then
  echo "ERROR: Invalid CT ID '$CTID'." >&2
  exit 1
fi

if pct status "$CTID" >/dev/null 2>&1; then
  echo "ERROR: Container ID $CTID already exists. Refusing to overwrite an existing guest." >&2
  exit 1
fi

# Preflight: verify storage pools exist and have enough free space (when reported).
for pool in "$ROOT_STORAGE" "$CACHE_STORAGE"; do
  if ! pvesm status --storage "$pool" >/dev/null 2>&1; then
    echo "ERROR: Storage pool '$pool' not found on this host." >&2
    exit 1
  fi
done

check_pool_bytes() {
  local pool="$1"
  local need_gb="$2"
  local avail_kb
  # pvesm status columns: Name(1) Type(2) Status(3) Total(4) Used(5) Available(6) %(7)
  avail_kb="$(pvesm status --storage "$pool" | awk 'NR==2 {print $6}')"
  if [[ "$avail_kb" =~ ^[0-9]+$ ]]; then
    local need_kb=$((need_gb * 1024 * 1024))
    if [[ "$avail_kb" -lt "$need_kb" ]]; then
      echo "ERROR: Storage '$pool' has ${avail_kb} KiB free, need at least ${need_kb} KiB (${need_gb} GB)." >&2
      exit 1
    fi
  fi
}
check_pool_bytes "$ROOT_STORAGE" "$ROOT_SIZE"
if [[ "$ROOT_STORAGE" == "$CACHE_STORAGE" ]]; then
  check_pool_bytes "$ROOT_STORAGE" "$((ROOT_SIZE + CACHE_SIZE))"
else
  check_pool_bytes "$CACHE_STORAGE" "$CACHE_SIZE"
fi

NET0="name=eth0,bridge=${BRIDGE},ip=${IP_CFG}"
if [[ -n "$VLAN" ]]; then
  NET0="${NET0},tag=${VLAN}"
fi

echo "Havnbyte LXC plan (mode=${MODE}):"
echo "  CT ID:         ${CTID}"
echo "  Hostname:      ${HOSTNAME}"
echo "  Compute:       ${CORES} cores, ${MEMORY} MB RAM"
echo "  Root volume:   ${ROOT_SIZE} GB on ${ROOT_STORAGE}"
echo "  Cache volume:  ${CACHE_SIZE} GB on ${CACHE_STORAGE} -> /var/cache/havnbyte"
echo "  Network:       ${NET0}"
echo "  Auto-start:    ${ONBOOT}"
echo "  Version:       ${VERSION}"

if [[ "$DRY_RUN" -eq 1 ]]; then
  echo "Dry run complete — no changes made."
  exit 0
fi

# Select latest Debian 12 template.
pveam update >/dev/null
TEMPLATE="$(pveam available --section system | awk '/debian-12-standard/ {print $2}' | sort -V | tail -n1)"
if [[ -z "$TEMPLATE" ]]; then
  echo "ERROR: Could not locate Debian 12 LXC template." >&2
  exit 1
fi
pveam download local "$TEMPLATE" >/dev/null

# Create unprivileged Debian LXC with separate cache mount volume.
pct create "$CTID" "local:vztmpl/${TEMPLATE}" \
  --unprivileged 1 \
  --features nesting=0 \
  --hostname "$HOSTNAME" \
  --cores "$CORES" \
  --memory "$MEMORY" \
  --swap 512 \
  --rootfs "${ROOT_STORAGE}:${ROOT_SIZE}" \
  --mp0 "${CACHE_STORAGE}:${CACHE_SIZE},mp=/var/cache/havnbyte,backup=0" \
  --net0 "$NET0" \
  --onboot "$ONBOOT" \
  --start 1

# Wait briefly for networking inside container.
sleep 3

# Provision havnbyte user, directories, binary, and systemd unit inside the LXC.
ARCH="$(pct exec "$CTID" -- uname -m)"
case "$ARCH" in
  x86_64) GOARCH="amd64" ;;
  aarch64|arm64) GOARCH="arm64" ;;
  *) echo "ERROR: Unsupported architecture: $ARCH" >&2; exit 1 ;;
esac

if [[ -z "$BINARY_URL" ]]; then
  if [[ "$VERSION" == "latest" ]]; then
    BINARY_URL="https://github.com/alexdev240/Havnbyte/releases/latest/download/havnbyte-linux-${GOARCH}"
  else
    BINARY_URL="https://github.com/alexdev240/Havnbyte/releases/download/${VERSION}/havnbyte-linux-${GOARCH}"
  fi
fi

pct exec "$CTID" -- bash -euo pipefail -c "
  apt-get update -qq
  apt-get install -y -qq ca-certificates curl >/dev/null
  id -u havnbyte >/dev/null 2>&1 || useradd --system --home /var/lib/havnbyte --shell /usr/sbin/nologin havnbyte
  mkdir -p /var/lib/havnbyte /var/cache/havnbyte
  chown -R havnbyte:havnbyte /var/lib/havnbyte /var/cache/havnbyte
  chmod 0700 /var/lib/havnbyte /var/cache/havnbyte
  curl -fsSL '${BINARY_URL}' -o /usr/local/bin/havnbyte
  chmod 0755 /usr/local/bin/havnbyte
  cat > /etc/systemd/system/havnbyte.service <<'UNIT'
[Unit]
Description=Havnbyte — Self-hosted S3 gateway for Google Drive
After=network-online.target local-fs.target
Wants=network-online.target
RequiresMountsFor=/var/cache/havnbyte

[Service]
Type=simple
User=havnbyte
Group=havnbyte
ExecStart=/usr/local/bin/havnbyte serve --data-dir /var/lib/havnbyte --cache-dir /var/cache/havnbyte --mgmt-addr :8080 --s3-addr :9000
Restart=on-failure
RestartSec=5
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ProtectHome=true
ReadWritePaths=/var/lib/havnbyte /var/cache/havnbyte
CapabilityBoundingSet=
AmbientCapabilities=
LimitNOFILE=65536
MemoryMax=950M

[Install]
WantedBy=multi-user.target
UNIT
  systemctl daemon-reload
  systemctl enable --now havnbyte
"

sleep 2
IP_ADDR="$(pct exec "$CTID" -- hostname -I | awk '{print $1}')"
CLAIM_TOK="$(pct exec "$CTID" -- cat /var/lib/havnbyte/claim.token 2>/dev/null || echo 'check: journalctl -u havnbyte')"

echo ""
echo "================================================================"
echo "Havnbyte installed in Debian LXC ${CTID} (${HOSTNAME})"
echo "  Management URL:  http://${IP_ADDR}:8080"
echo "  S3 Endpoint:     http://${IP_ADDR}:9000"
echo "  One-time claim:  ${CLAIM_TOK}"
echo "Finish setup in your browser. No config file edits required."
echo "================================================================"
