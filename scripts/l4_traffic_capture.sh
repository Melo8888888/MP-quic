#!/usr/bin/env bash
set -euo pipefail

# L4 traffic + capture (IFB mirror) runner
# Env vars (override as needed):
#   STA_IF, PEER_IP, PEER_PORT, DURATION, SEG_LEN, PCAP_DIR
#   CAPTURE_MODE(=direct|ifb), USE_IFB(=1), CAPTURE_BIDIR(=1), MIRROR_MATCHALL(=0)
#   DISABLE_FEATURES(=1), DISABLE_AGG(=1)
#   NETEM_SPEC(="delay 150ms 40ms distribution normal"), NETEM_SCOPE_FLOW(=1)
#   CAPTURE_FILTER(optional)
#   REVERSE(=1 to use iperf3 -R), IPERF_EXTRA(extra flags for iperf3)

STA_IF="${STA_IF:-wlan0}"
PEER_IP="${PEER_IP:-}"
PEER_PORT="${PEER_PORT:-5203}"
DURATION="${DURATION:-15}"
SEG_LEN="${SEG_LEN:-500}"
PCAP_DIR="${PCAP_DIR:-./raw_pcaps}"
# Limit pcap size (bytes). 0 means full packets. 256 usually captures headers incl. SACK options.
PCAP_SNAPLEN="${PCAP_SNAPLEN:-256}"
# Delay (seconds) between tcpdump start and iperf start to ensure capture is ready
START_DELAY="${START_DELAY:-1}"
CAPTURE_MODE="${CAPTURE_MODE:-direct}"
USE_IFB="${USE_IFB:-1}"
CAPTURE_BIDIR="${CAPTURE_BIDIR:-1}"
MIRROR_MATCHALL="${MIRROR_MATCHALL:-0}"
DISABLE_FEATURES="${DISABLE_FEATURES:-1}"
DISABLE_AGG="${DISABLE_AGG:-1}"
NETEM_SPEC="${NETEM_SPEC:-}"
NETEM_SCOPE_FLOW="${NETEM_SCOPE_FLOW:-1}"
CAPTURE_FILTER="${CAPTURE_FILTER:-}"
REVERSE="${REVERSE:-0}"
IPERF_EXTRA="${IPERF_EXTRA:-}"

SUDO="sudo"; [[ $EUID -eq 0 ]] && SUDO=""

if ! ip link show "${STA_IF}" &>/dev/null; then
  if ip link show wlp0s20f3 &>/dev/null; then STA_IF="wlp0s20f3"; else
    echo "[!] STA_IF '${STA_IF}' not found" >&2; exit 1; fi
fi

mkdir -p "${PCAP_DIR}" || true
TS=$(date +%s)
L4_PCAP="${PCAP_DIR}/l4_${TS}.pcap"
IPERF_LOG="${PCAP_DIR}/iperf_${TS}.log"
META_FILE="${PCAP_DIR}/l4_${TS}.meta"

# Save + tune features
ORIG_FEATURES="${PCAP_DIR}/orig_features.txt"
ethtool -k "${STA_IF}" >"${ORIG_FEATURES}" 2>/dev/null || true
if [[ "${DISABLE_FEATURES}" == "1" ]]; then
  ${SUDO} ethtool -K "${STA_IF}" tso off gso off gro off lro off >/dev/null 2>&1 || true
fi
if [[ "${DISABLE_AGG}" == "1" ]]; then
  ${SUDO} iw dev "${STA_IF}" set tidconf tids 0xff amsdu off ampdu off >/dev/null 2>&1 || true
fi

# Decide capture mode (default: direct capture on STA_IF). If IFB is forced, warn about GRO/GSO aggregation risk.
L4_IF="${STA_IF}"
if [[ "${CAPTURE_MODE}" == "ifb" ]]; then USE_IFB=1; fi
if [[ "${CAPTURE_MODE}" == "direct" ]]; then USE_IFB=0; fi

# IFB mirror (optional)
if [[ "${USE_IFB}" == "1" ]]; then
  echo "[!] Using IFB mirroring. Note: some kernels may still expose GRO/GSO-sized packets on ifb0. Prefer CAPTURE_MODE=direct if sizes look abnormally large." >&2
  ${SUDO} modprobe ifb || true
  ip link show ifb0 &>/dev/null || ${SUDO} ip link add ifb0 type ifb
  ${SUDO} ip link set ifb0 up
  # Attempt to disable offloads on ifb0 if supported
  ${SUDO} ethtool -K ifb0 gro off gso off tso off lro off >/dev/null 2>&1 || true
  ${SUDO} tc qdisc add dev "${STA_IF}" clsact 2>/dev/null || true
  if [[ "${MIRROR_MATCHALL}" == "1" ]]; then
    ${SUDO} tc filter add dev "${STA_IF}" egress matchall action mirred egress mirror dev ifb0 2>/dev/null || true
    [[ "${CAPTURE_BIDIR}" == "1" ]] && ${SUDO} tc filter add dev "${STA_IF}" ingress matchall action mirred egress mirror dev ifb0 2>/dev/null || true
  else
    if [[ -n "${PEER_IP}" && -n "${PEER_PORT}" ]]; then
      ${SUDO} tc filter add dev "${STA_IF}" egress protocol ip flower ip_proto tcp dst_ip "${PEER_IP}" dst_port "${PEER_PORT}" action mirred egress mirror dev ifb0 2>/dev/null || true
      if [[ "${CAPTURE_BIDIR}" == "1" ]]; then
        ${SUDO} tc filter add dev "${STA_IF}" ingress protocol ip flower ip_proto tcp src_ip "${PEER_IP}" src_port "${PEER_PORT}" action mirred egress mirror dev ifb0 2>/dev/null || true
      fi
    else
      ${SUDO} tc filter add dev "${STA_IF}" egress matchall action mirred egress mirror dev ifb0 2>/dev/null || true
      [[ "${CAPTURE_BIDIR}" == "1" ]] && ${SUDO} tc filter add dev "${STA_IF}" ingress matchall action mirred egress mirror dev ifb0 2>/dev/null || true
    fi
  fi
  L4_IF="ifb0"
fi

# Optional netem (prio+scoped)
if [[ -n "${NETEM_SPEC}" ]]; then
  ${SUDO} tc qdisc replace dev "${STA_IF}" root handle 1: prio bands 3 2>/dev/null || true
  ${SUDO} tc qdisc add dev "${STA_IF}" parent 1:3 handle 30: netem ${NETEM_SPEC} 2>/dev/null || true
  if [[ "${NETEM_SCOPE_FLOW}" == "1" && -n "${PEER_IP}" && -n "${PEER_PORT}" ]]; then
    ${SUDO} tc filter add dev "${STA_IF}" protocol ip parent 1: prio 3 flower ip_proto tcp dst_ip "${PEER_IP}" dst_port "${PEER_PORT}" action skbedit priority 2 2>/dev/null || true
    ${SUDO} tc filter add dev "${STA_IF}" protocol ip parent 1: prio 3 flower ip_proto tcp src_ip "${PEER_IP}" src_port "${PEER_PORT}" action skbedit priority 2 2>/dev/null || true
  else
    ${SUDO} tc filter add dev "${STA_IF}" protocol all parent 1: prio 3 matchall action skbedit priority 2 2>/dev/null || true
  fi
fi

# Start tcpdump first
if [[ -z "${CAPTURE_FILTER}" ]]; then
  if [[ -n "${PEER_IP}" ]]; then CAPTURE_FILTER="tcp and host ${PEER_IP} and port ${PEER_PORT}"; else CAPTURE_FILTER="tcp"; fi
fi

echo "[*] tcpdump on ${L4_IF} -> ${L4_PCAP} (${CAPTURE_FILTER})" >&2
date +%s >"${META_FILE}.start_ts"
{
  echo "iface=${L4_IF}"
  echo "filter=${CAPTURE_FILTER}"
  echo "ts=${TS}"
  echo "duration=${DURATION}"
} >"${META_FILE}"
${SUDO} tcpdump -U -B 4096 -i "${L4_IF}" -s "${PCAP_SNAPLEN}" -w "${L4_PCAP}" ${CAPTURE_FILTER} &
PID_TCP=$!

# Then start iperf3 (if PEER provided)
PID_IPERF=""
if [[ -n "${PEER_IP}" ]]; then
  # small delay to ensure tcpdump is fully armed
  sleep "${START_DELAY}" || true
  local reverse_flag=""
  if [[ "${REVERSE}" == "1" ]]; then reverse_flag="-R"; fi
  echo "[*] iperf3 ${reverse_flag} -> ${PEER_IP}:${PEER_PORT} t=${DURATION} l=${SEG_LEN} ${IPERF_EXTRA}" >&2
  iperf3 -c "${PEER_IP}" -p "${PEER_PORT}" -t "${DURATION}" -l "${SEG_LEN}" -P 1 ${reverse_flag} ${IPERF_EXTRA} >"${IPERF_LOG}" 2>&1 &
  PID_IPERF=$!
fi

# Wait
REMAIN=${DURATION}
while [[ ${REMAIN} -gt 0 ]]; do sleep 1; REMAIN=$((REMAIN-1)); done

# Stop
[[ -n "${PID_IPERF}" ]] && kill "${PID_IPERF}" 2>/dev/null || true
[[ -n "${PID_TCP}" ]] && ${SUDO} kill "${PID_TCP}" 2>/dev/null || true
date +%s >"${META_FILE}.end_ts"

# Restore IFB
if [[ "${USE_IFB}" == "1" ]]; then
  ${SUDO} tc qdisc del dev "${STA_IF}" clsact 2>/dev/null || true
  ip link show ifb0 &>/dev/null && ${SUDO} ip link del ifb0 2>/dev/null || true
fi

# Restore features
for f in tso gso gro lro; do
  if grep -iq "${f}: on" "${ORIG_FEATURES}"; then ${SUDO} ethtool -K "${STA_IF}" "${f}" on 2>/dev/null || true
  elif grep -iq "${f}: off" "${ORIG_FEATURES}"; then ${SUDO} ethtool -K "${STA_IF}" "${f}" off 2>/dev/null || true; fi
done

echo "[*] L4 pcap: ${L4_PCAP}" >&2
[[ -f "${IPERF_LOG}" ]] && echo "[*] iperf log: ${IPERF_LOG}" >&2 || true
