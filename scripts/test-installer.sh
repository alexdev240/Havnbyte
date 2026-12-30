#!/usr/bin/env bash
set -euo pipefail

# Mock Proxmox host CLI harness for testing scripts/install-proxmox.sh safety invariants.
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
INSTALLER="${ROOT}/scripts/install-proxmox.sh"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

bash -n "$INSTALLER"

mkdir -p "$TMP/bin"
export PATH="${TMP}/bin:${PATH}"
export HAVNBYTE_ALLOW_NONROOT_TEST=1

cat > "$TMP/bin/pvesh" <<'EOF'
#!/usr/bin/env bash
echo "205"
EOF
cat > "$TMP/bin/pveam" <<'EOF'
#!/usr/bin/env bash
echo "system debian-12-standard_12.7-1_amd64.tar.zst"
EOF
cat > "$TMP/bin/pvesm" <<'EOF'
#!/usr/bin/env bash
echo "Name Type Status Total Used Available %"
echo "local-lvm lvmthin active 500000000 200000000 ${MOCK_FREE_KB:-400000000} 40%"
EOF
cat > "$TMP/bin/pct" <<'EOF'
#!/usr/bin/env bash
if [[ "$1" == "status" && "$2" == "${MOCK_EXISTING_CTID:-999}" ]]; then
  echo "status: running"
  exit 0
fi
if [[ "$1" == "status" ]]; then
  exit 1
fi
exit 0
EOF
chmod +x "$TMP/bin/"*

echo "==> Test 1: default dry-run succeeds"
out="$(bash "$INSTALLER" --default --dry-run)"
echo "$out" | grep -q "CT ID:         205"
echo "$out" | grep -q "2 cores, 1024 MB RAM"
echo "$out" | grep -q "Cache volume:  100 GB"

echo "==> Test 2: advanced dry-run respects flags"
out="$(bash "$INSTALLER" --advanced --ctid 301 --hostname hb-nas --cores 4 --memory 2048 --root-size 16 --cache-size 250 --bridge vmbr1 --vlan 20 --ip 192.168.20.50/24,gw=192.168.20.1 --onboot 0 --dry-run)"
echo "$out" | grep -q "CT ID:         301"
echo "$out" | grep -q "hb-nas"
echo "$out" | grep -q "4 cores, 2048 MB RAM"
echo "$out" | grep -q "tag=20"

echo "==> Test 3: refuses to overwrite existing CT ID"
if MOCK_EXISTING_CTID=205 bash "$INSTALLER" --default --ctid 205 --dry-run >/dev/null 2>&1; then
  echo "FAIL: should have refused existing CT ID 205" >&2
  exit 1
fi

echo "==> Test 4: refuses insufficient storage capacity"
if MOCK_FREE_KB=1048576 bash "$INSTALLER" --default --dry-run >/dev/null 2>&1; then
  echo "FAIL: should have refused insufficient storage" >&2
  exit 1
fi

echo "==> All installer mock tests passed"
