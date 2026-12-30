#!/usr/bin/env bash
set -euo pipefail

# Mock Proxmox host CLI harness for testing scripts/install-proxmox.sh safety invariants
# including SHA256SUMS verification (both valid and tampered binary paths).
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
INSTALLER="${ROOT}/scripts/install-proxmox.sh"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

bash -n "$INSTALLER"

mkdir -p "$TMP/bin" "$TMP/mock-root/usr/local/bin" "$TMP/mock-root/etc/systemd/system" "$TMP/mock-release"
export PATH="${TMP}/bin:${PATH}"
export HAVNBYTE_ALLOW_NONROOT_TEST=1
export MOCK_ROOT="${TMP}/mock-root"

# Prepare fake release binary + SHA256SUMS.
printf '#!/bin/sh\necho havnbyte-mock\n' > "$TMP/mock-release/havnbyte-linux-amd64"
(cd "$TMP/mock-release" && sha256sum havnbyte-linux-amd64 > SHA256SUMS)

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
cmd="$1"
shift
if [[ "$cmd" == "status" ]]; then
  if [[ "$1" == "${MOCK_EXISTING_CTID:-999}" ]]; then
    echo "status: running"
    exit 0
  fi
  exit 1
fi
if [[ "$cmd" == "create" ]]; then
  exit 0
fi
if [[ "$cmd" == "exec" ]]; then
  shift # CTID
  shift # --
  if [[ "${1:-}" == "uname" ]]; then
    echo "x86_64"
    exit 0
  fi
  if [[ "${1:-}" == "hostname" ]]; then
    echo "192.0.2.10"
    exit 0
  fi
  if [[ "${1:-}" == "cat" ]]; then
    echo "mock-claim-token"
    exit 0
  fi
  if [[ "${1:-}" == "bash" && "${MOCK_RUN_PROVISION:-0}" == "1" ]]; then
    # Run the provisioning script in-place with mocked system commands (no root required).
    while [[ $# -gt 0 && "$1" != "--" ]]; do shift; done
    shift # --
    script="$(cat)"
    script="${script//\/usr\/local\/bin\/havnbyte/${MOCK_ROOT}/usr/local/bin/havnbyte}"
    script="${script//\/etc\/systemd\/system\/havnbyte.service/${MOCK_ROOT}/etc/systemd/system/havnbyte.service}"
    script="${script//\/var\/lib\/havnbyte/${MOCK_ROOT}/var/lib/havnbyte}"
    script="${script//\/var\/cache\/havnbyte/${MOCK_ROOT}/var/cache/havnbyte}"
    printf '%s\n' "$script" | bash -euo pipefail -s -- "$@"
    exit $?
  fi
fi
exit 0
EOF

# Mock side-effecting system commands used inside provisioning script.
for noop in apt-get id useradd systemctl; do
  printf '#!/usr/bin/env bash\nexit 0\n' > "$TMP/bin/${noop}"
done
cat > "$TMP/bin/chown" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
recursive=0
args=()
for arg in "$@"; do
  case "$arg" in
    -R|--recursive) recursive=1 ;;
    -*) ;;
    *) args+=("$arg") ;;
  esac
done
if [[ "${#args[@]}" -gt 1 ]]; then
  for p in "${args[@]:1}"; do
    if [[ "$recursive" -eq 1 && -d "${p}/lost+found" ]]; then
      echo "chown: cannot read directory '${p}/lost+found': Permission denied" >&2
      exit 1
    fi
  done
fi
exit 0
EOF
cat > "$TMP/bin/curl" <<'EOF'
#!/usr/bin/env bash
url=""
out=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    -o) out="$2"; shift 2 ;;
    -*) shift ;;
    *) url="$1"; shift ;;
  esac
done
if [[ "$url" == file://* ]]; then
  cp "${url#file://}" "$out"
  exit 0
fi
echo "unexpected mock curl URL: $url" >&2
exit 1
EOF
chmod +x "$TMP/bin/"*

echo "==> Test 1: default dry-run succeeds"
out="$(bash "$INSTALLER" --default --dry-run)"
echo "$out" | grep -q "CT ID:         205"
echo "$out" | grep -q "2 cores, 1024 MB RAM"
echo "$out" | grep -q "Cache volume:  100 GB"
echo "$out" | grep -q "verify against SHA256SUMS on install"
if echo "$out" | grep -q "SHA256SUMS verified"; then
  echo "FAIL: dry-run output must not claim checksums are already verified" >&2
  exit 1
fi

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

echo "==> Test 5: mocked install handles lost+found, verifies valid SHA256SUMS, and installs binary"
mkdir -p "$TMP/mock-root/var/cache/havnbyte/lost+found"
MOCK_RUN_PROVISION=1 bash "$INSTALLER" --default \
  --binary-url "file://${TMP}/mock-release/havnbyte-linux-amd64" \
  --checksums-url "file://${TMP}/mock-release/SHA256SUMS" >/dev/null
test -x "$TMP/mock-root/usr/local/bin/havnbyte"
test -f "$TMP/mock-root/etc/systemd/system/havnbyte.service"
test -d "$TMP/mock-root/var/cache/havnbyte/lost+found"

echo "==> Test 6: mocked install rejects tampered binary failing SHA256SUMS"
rm -f "$TMP/mock-root/usr/local/bin/havnbyte"
printf 'tampered-binary\n' > "$TMP/mock-release/havnbyte-linux-amd64"
if MOCK_RUN_PROVISION=1 bash "$INSTALLER" --default \
  --binary-url "file://${TMP}/mock-release/havnbyte-linux-amd64" \
  --checksums-url "file://${TMP}/mock-release/SHA256SUMS" >/dev/null 2>&1; then
  echo "FAIL: should have rejected tampered binary!" >&2
  exit 1
fi
test ! -e "$TMP/mock-root/usr/local/bin/havnbyte"

echo "==> Test 7: regression guard rejects recursive chown over ext4 lost+found"
if "$TMP/bin/chown" -R havnbyte:havnbyte "$TMP/mock-root/var/cache/havnbyte" >/dev/null 2>&1; then
  echo "FAIL: mock chown should reject recursive traversal of lost+found" >&2
  exit 1
fi

echo "==> All installer mock & checksum tests passed"
