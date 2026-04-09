#!/usr/bin/env bash
set -euo pipefail

if [[ $# -ne 2 ]]; then
  echo "Usage: $0 <air_pcap> <l4_pcap>" >&2
  exit 1
fi

AIR_PCAP="$1"
L4_PCAP="$2"

OUT_DIR="$(dirname "$AIR_PCAP")"

# 1) per-second L2 retry count (TX data_retries>0 or RX retry bit=1)
L2_PER_SEC="${OUT_DIR}/l2_retry_per_sec.txt"
tshark -r "$AIR_PCAP" \
  -Y "radiotap.data_retries > 0 || wlan.fc.retry == 1" \
  -T fields -e frame.time_relative 2>/dev/null \
  | awk '{t=int($1); cnt[t]++} END {for (i in cnt) print i, cnt[i]}' \
  | sort -n > "$L2_PER_SEC" || true

# 2) per-second TCP retrans count
L4_RETX_PER_SEC="${OUT_DIR}/l4_retx_per_sec.txt"
tshark -r "$L4_PCAP" \
  -Y "tcp.analysis.retransmission || tcp.analysis.fast_retransmission || tcp.analysis.spurious_retransmission" \
  -T fields -e frame.time_relative 2>/dev/null \
  | awk '{t=int($1); cnt[t]++} END {for (i in cnt) print i, cnt[i]}' \
  | sort -n > "$L4_RETX_PER_SEC" || true

# 3) per-second TCP bytes (throughput proxy)
L4_BYTES_PER_SEC="${OUT_DIR}/l4_bytes_per_sec.txt"
# io,stat 输出解析可能受版本影响，这里用 tshark 每帧 bytes 自己汇总

tshark -r "$L4_PCAP" -T fields -e frame.time_relative -e frame.len 2>/dev/null \
  | awk '{t=int($1); bytes[t]+=$2} END {for (i in bytes) print i, bytes[i]}' \
  | sort -n > "$L4_BYTES_PER_SEC" || true

# 4) 合并为一个表: second L2_retry L4_retx L4_bytes
CONFLICT_TAB="${OUT_DIR}/mac_tcp_conflict_summary.txt"
join -a1 -a2 -e 0 -o 0,1.2,2.2 "$L2_PER_SEC" "$L4_RETX_PER_SEC" 2>/dev/null \
  | awk 'NR==FNR {bytes[$1]=$2; next} {sec=$1; l2=$2; l4=$3; b=bytes[sec]; if (b=="") b=0; print sec, l2, l4, b}' - "$L4_BYTES_PER_SEC" \
  | sort -n > "$CONFLICT_TAB" || true

# 5) 打印若干最有代表性的秒: L2 retry 多且 L4 重传多
echo "[#] Top 10 conflict seconds (sec L2_retry L4_retx L4_bytes):" >&2
awk '{score=$2+$3; print score, $0}' "$CONFLICT_TAB" | sort -k1,1nr | head -n 10 | cut -d' ' -f2- >&2

echo "[#] Summary files:" >&2
echo "    L2 per-sec retry:   $L2_PER_SEC" >&2
echo "    L4 per-sec retrans: $L4_RETX_PER_SEC" >&2
echo "    L4 per-sec bytes:   $L4_BYTES_PER_SEC" >&2
echo "    Combined summary:   $CONFLICT_TAB" >&2
