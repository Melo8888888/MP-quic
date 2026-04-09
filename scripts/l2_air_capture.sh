#!/usr/bin/env bash
set -euo pipefail

# Wrapper to run air_sniffer.sh for L2 monitor capture only
# Env vars:
#   STA_IF (to detect PHY), SNIFFER_PHY (optional), CHANNEL (optional), BANDWIDTH (default HT20)
#   DURATION (default 60), OUT_DIR (default ./raw_pcaps), FILE_PREFIX (default air)
#   FOLLOW_STA (auto|0|1). If auto and same PHY, enable FOLLOW_STA=1.

STA_IF="${STA_IF:-wlan0}"
DURATION="${DURATION:-60}"
OUT_DIR="${OUT_DIR:-./raw_pcaps}"
FILE_PREFIX="${FILE_PREFIX:-air}"
BANDWIDTH="${BANDWIDTH:-HT20}"
FOLLOW_STA_USER="${FOLLOW_STA:-auto}"
SNIFFER_PHY="${SNIFFER_PHY:-}"
CHANNEL="${CHANNEL:-}"

if ! ip link show "${STA_IF}" &>/dev/null; then
  if ip link show wlp0s20f3 &>/dev/null; then STA_IF="wlp0s20f3"; else
    echo "[!] STA_IF '${STA_IF}' not found" >&2; exit 1; fi
fi

MAIN_PHY=$(iw dev "${STA_IF}" info 2>/dev/null | awk '/wiphy/ {print "phy"$2; exit}')
if [[ -z "${SNIFFER_PHY}" ]]; then SNIFFER_PHY="${MAIN_PHY}"; fi

# FOLLOW_STA auto logic
FOLLOW_FLAG=0
if [[ "${FOLLOW_STA_USER}" == "1" ]]; then FOLLOW_FLAG=1; fi
if [[ "${FOLLOW_STA_USER}" == "auto" && -n "${SNIFFER_PHY}" && -n "${MAIN_PHY}" && "${SNIFFER_PHY}" == "${MAIN_PHY}" ]]; then
  FOLLOW_FLAG=1
fi

mkdir -p "${OUT_DIR}" || true
TS=$(date +%s)
META_FILE="${OUT_DIR}/air_${TS}.meta"
echo "sta_if=${STA_IF}" >"${META_FILE}"
echo "sniffer_phy=${SNIFFER_PHY}" >>"${META_FILE}"
echo "duration=${DURATION}" >>"${META_FILE}"
date +%s >"${META_FILE}.start_ts"

if [[ ${FOLLOW_FLAG} -eq 1 ]]; then
  echo "[*] L2 capture: PHY=${SNIFFER_PHY} FOLLOW_STA=1 DUR=${DURATION}" >&2
  SNIFFER_PHY="${SNIFFER_PHY}" FOLLOW_STA=1 DURATION="${DURATION}" OUT_DIR="${OUT_DIR}" FILE_PREFIX="${FILE_PREFIX}" bash "$(dirname "$0")/air_sniffer.sh"
else
  if [[ -z "${CHANNEL}" ]]; then
    echo "[!] CHANNEL not set and FOLLOW_STA=0; please provide CHANNEL/BANDWIDTH or set FOLLOW_STA=1" >&2
    exit 1
  fi
  echo "[*] L2 capture: PHY=${SNIFFER_PHY} CH=${CHANNEL} BW=${BANDWIDTH} DUR=${DURATION}" >&2
  SNIFFER_PHY="${SNIFFER_PHY}" CHANNEL="${CHANNEL}" BANDWIDTH="${BANDWIDTH}" DURATION="${DURATION}" OUT_DIR="${OUT_DIR}" FILE_PREFIX="${FILE_PREFIX}" bash "$(dirname "$0")/air_sniffer.sh"
fi
date +%s >"${META_FILE}.end_ts"
