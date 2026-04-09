#!/usr/bin/env bash
set -euo pipefail
# Dump current network/Wi?Fi baseline to a timestamped file for later restore reference.
# Usage: bash baseline_dump.sh [STA_IF]
# If STA_IF not provided, try to detect via nmcli.

STA_IF="${1:-}"
OUT_DIR="${OUT_DIR:-./pcaps}"
mkdir -p "${OUT_DIR}"
TS=$(date +%Y%m%d_%H%M%S)
OUT="${OUT_DIR}/baseline_${TS}.txt"

exec > >(tee -a "${OUT}") 2>&1

echo "# Baseline dump at $(date -Is)" 
uname -a

echo
echo "## Interface detection"
if [[ -z "${STA_IF}" ]]; then
  if command -v nmcli >/dev/null 2>&1; then
    nmcli -t -f DEVICE,TYPE,STATE device | sed 's/^/  /'
    STA_IF=$(nmcli -t -f DEVICE,TYPE,STATE device | awk -F: '$2=="wifi" && $3 ~ /connected/ {print $1; exit}')
  fi
fi
if [[ -z "${STA_IF}" ]]; then
  STA_IF=$(ip -br link | awk '$1 ~ /^wl/ && $2=="UP" {print $1; exit}')
fi
: "${STA_IF:=$(ip -br link | awk '$1 ~ /^wl/ {print $1; exit}') }"

echo "Detected STA_IF=${STA_IF}"

echo
echo "## ip -br link"
ip -br link | sed 's/^/  /'

echo
echo "## ethtool -i ${STA_IF}"
ethtool -i "${STA_IF}" 2>&1 | sed 's/^/  /'

echo
echo "## ethtool -k ${STA_IF}"
ethtool -k "${STA_IF}" 2>&1 | sed 's/^/  /'

echo
echo "## iwconfig ${STA_IF} (if present)"
if command -v iwconfig >/dev/null 2>&1; then
  iwconfig "${STA_IF}" 2>&1 | sed 's/^/  /'
else
  echo "  iwconfig not found"
fi

echo
echo "## iw dev ${STA_IF} info (if iw present)"
if command -v iw >/dev/null 2>&1; then
  iw dev "${STA_IF}" info 2>&1 | sed 's/^/  /'
else
  echo "  iw not found"
fi

echo
echo "## tc qdisc/filter on ${STA_IF}"
tc qdisc show dev "${STA_IF}" 2>&1 | sed 's/^/  /'
tc filter show dev "${STA_IF}" egress 2>&1 | sed 's/^/  /'

echo
echo "## ifb0 existence"
ip link show ifb0 2>&1 | sed 's/^/  /' || true

echo
echo "## TCP sysctls"
for k in net.ipv4.tcp_dsack net.ipv4.tcp_sack net.ipv4.tcp_timestamps net.ipv4.tcp_rmem net.ipv4.tcp_wmem; do
  sysctl "$k" 2>&1 | sed 's/^/  /' || true
done

echo
echo "## Core socket sysctls"
for k in net.core.rmem_default net.core.rmem_max net.core.wmem_default net.core.wmem_max; do
  sysctl "$k" 2>&1 | sed 's/^/  /' || true
done

echo
echo "## /proc/net/netstat (first lines)"
head -n 5 /proc/net/netstat 2>/dev/null | sed 's/^/  /' || true

echo
echo "Saved to ${OUT}"
