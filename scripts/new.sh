#!/bin/bash
set -euo pipefail

# 设置变量
PEER=123.56.254.178
PORT=5203
PCAP_DIR=/home/cc3/mp-quic-project/multipath-quic-go/scripts/raw_pcaps
mkdir -p "$PCAP_DIR"
TS=$(date +%s)
PCAP="$PCAP_DIR/l4_direct_${TS}.pcap"
IPERF_LOG="$PCAP_DIR/iperf_direct_${TS}.log"
IFACE=$(ip route get "$PEER" 2>/dev/null | awk "/dev/ {for(i=1;i<=NF;i++) if(\$i==\"dev\") print \$(i+1)}" | head -n1)

# 如果找不到网络接口，默认使用wlp0s20f3
if [ -z "$IFACE" ]; then
    IFACE=wlp0s20f3
fi

# 打印信息
printf "[*] IFACE=%s, PEER=%s:%s\n" "$IFACE" "$PEER" "$PORT" >&2

# 禁用offload功能，避免GRO/GSO大包
sudo ethtool -K "$IFACE" gro off gso off tso off lro off >/dev/null 2>&1 || true

# 开始tcpdump进行抓包
sudo tcpdump -i "$IFACE" -s 0 -w "$PCAP" host "$PEER" and port "$PORT" &
PID=$!
#sudo tcpdump -i "$IFACE" -w "$PCAP" host "$PEER" and port "$PORT" &
#PID=$!
sleep 1

# 启动iperf3客户端进行测试，持续20秒
(iperf3 -c "$PEER" -p "$PORT" -t 60 -l 500 -P 1 >"$IPERF_LOG" 2>&1 || true)

# 停止抓包
sudo kill "$PID" 2>/dev/null || true
wait "$PID" 2>/dev/null || true

# 输出一些统计信息
printf "[*] capinfos: \n" >&2
(if command -v capinfos >/dev/null 2>&1; then capinfos -c -s "$PCAP"; else echo "capinfos not found"; fi) || true

printf "[*] tshark io,stat (1s bins):\n" >&2
(tshark -r "$PCAP" -q -z io,stat,1 | tail -n +1) || true

printf "[*] retrans count: " >&2
(tshark -r "$PCAP" -Y "tcp.analysis.retransmission || tcp.analysis.fast_retransmission || tcp.analysis.spurious_retransmission" -T fields -e frame.number | wc -l) || true

# 输出结果文件路径
printf "\n[*] PCAP: %s\n[*] IPERF LOG: %s\n" "$PCAP" "$IPERF_LOG" >&2
