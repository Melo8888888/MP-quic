#!/usr/bin/env bash
# 指定脚本的解释器为 bash
set -euo pipefail
# 启用 "安全模式"：
# -e: 任何命令失败立即退出
# -u: 使用未定义变量时退出
# -o pipefail: 管道中任一命令失败，整个管道视为失败

# --- 环境变量与默认值 ---
# 脚本通过环境变量接收参数，并为它们设置默认值。
# -? 表示如果变量未设置(unset)，则使用冒号后的默认值。
SNIFFER_PHY="${SNIFFER_PHY:-}"        # 必需：嗅探网卡的物理名称 (e.g. phy1)
MON_IF="${MON_IF:-mon_sniff}"       # 监控接口的名称
CHANNEL="${CHANNEL:-}"                # 必需：要监听的频道 (e.g. 6, 149)
BANDWIDTH="${BANDWIDTH:-HT20}"        # 频道带宽 (HT20, HT40, VHT80...)
DURATION="${DURATION:-60}"            # 抓包持续时间 (秒)，0 = 无限期
OUT_DIR="${OUT_DIR:-./pcaps}"        # pcap 文件输出目录
FILE_PREFIX="${FILE_PREFIX:-air}"     # pcap 文件名前缀
DRY_RUN="${DRY_RUN:-0}"               # "演习"模式 (1=是)，只打印命令不执行
FIX_TXPOWER="${FIX_TXPOWER:-}"      # (可选) 固定发射功率
FOLLOW_STA="${FOLLOW_STA:-0}"        # =1 时与同 PHY 的主接口同频工作，不主动切频道
PCAP_SNAPLEN="${PCAP_SNAPLEN:-256}"  # L2 抓包snaplen，默认256足够Wi-Fi头+Radiotap

# --- 1. 输入验证 ---
# 检查两个必需的变量 SNIFFER_PHY 和 CHANNEL 是否已设置
if [[ -z "${SNIFFER_PHY}" ]]; then
  # 如果缺少任一变量，则向标准错误(stderr)打印用法提示并退出
  echo "[!] Must set SNIFFER_PHY (and CHANNEL unless FOLLOW_STA=1), e.g.: SNIFFER_PHY=phy1 CHANNEL=6 bash air_sniffer.sh" >&2
  exit 1
fi

# --- 2. 准备输出文件 ---
# 创建 pcap 文件的输出目录 (-p 确保父目录存在且不报错)
mkdir -p "${OUT_DIR}" || true
# 生成一个基于当前 Unix 时间戳的文件名，确保唯一性
TS=$(date +%s)
PCAP="${OUT_DIR}/${FILE_PREFIX}_${TS}.pcap"

# --- 3. 定义辅助函数 ---

# 'run' 函数：用于执行命令。
# 这是个好习惯，它集中处理 $DRY_RUN 逻辑。
run() {
  if [[ "${DRY_RUN}" == "1" ]]; then
    # "演习" 模式下：只打印将要执行的命令
    echo "[DRY-RUN] $*" >&2
  else
    # 实际执行命令
    eval "$@"
  fi
}

# 'run_bg' 函数：用于在后台执行命令 (DRY_RUN 模式下同样只打印)
run_bg() {
  if [[ "${DRY_RUN}" == "1" ]]; then
    echo "[DRY-RUN][BG] $*" >&2
    echo ""
  else
    # eval "$@ &" 在后台运行命令，echo $! 打印出后台进程的 PID
    eval "$@ &"; echo $!
  fi
}

# 'cleanup' 函数：用于在脚本退出时自动清理资源
cleanup() {
  echo "[*] Cleanup monitor IF" >&2
  # 检查监控接口是否存在
  if ip link show "${MON_IF}" &>/dev/null; then
    # 如果存在，则删除它，以防残留。
    # 2>/dev/null 隐藏错误（例如接口已不存在），|| true 确保即使删除失败脚本也不会退出
    run sudo ip link del "${MON_IF}" 2>/dev/null || true
  fi
  echo "[*] Done." >&2
}

# --- 4. 设置退出陷阱 (Trap) ---
# 'trap' 是一个 shell 内置命令，用于"捕获"一个信号或事件 (这里是 EXIT)。
# EXIT 事件在脚本因任何原因退出时都会触发 (无论是正常结束、出错退出还是按 Ctrl-C)。
# 这行代码保证了无论脚本如何结束，'cleanup' 函数都会被调用，从而清理监控接口。
trap cleanup EXIT

# --- 5. 创建和配置监控接口 ---
echo "[*] Creating monitor interface ${MON_IF} on ${SNIFFER_PHY}" >&2
# 检查接口是否已存在 (例如，如果用户想重用一个已存在的接口)
if ! ip link show "${MON_IF}" &>/dev/null; then
  # 如果不存在，在创建时就请求 control / otherbss / fcsfail 标志，以便尽可能抓到 ACK/RTS/CTS 等控制帧
  run sudo iw phy "${SNIFFER_PHY}" interface add "${MON_IF}" type monitor control otherbss fcsfail
else
  # 如果接口已存在，尝试在已有接口上补齐 monitor 标志（部分驱动支持 set monitor）
  run sudo iw dev "${MON_IF}" set monitor control otherbss fcsfail 2>/dev/null || true
fi
# 启动 (up) 该接口
run sudo ip link set "${MON_IF}" up || true

# --- 6. 设置频道和带宽 ---

# 辅助函数：将用户友好的带宽名 (如 VHT80, 40+) 映射为 'iw' 命令可接受的参数
map_bw_for_iw() {
  local bw="${1}"
  # case 语句用于多条件匹配
  case "${bw}" in
    HT20|VHT20|20|20MHz)
      echo "HT20" ; return 0 ;;
    HT40+|40+|HT40PLUS)
      echo "HT40+" ; return 0 ;;
    HT40-|40-|HT40MINUS)
      echo "HT40-" ; return 0 ;;
    HT40|40|40MHz)
      # 注意：如果只指定 HT40，不确定是 + 还是 -，后续逻辑会处理
      echo "HT40" ; return 0 ;;
    VHT80|80|80MHz)
      # iw 命令需要 '80MHz' 格式
      echo "80MHz" ; return 0 ;;
    VHT160|160|160MHz)
      echo "160MHz" ; return 0 ;;
    5|5MHz)
      echo "5MHz" ; return 0 ;;
    10|10MHz)
      echo "10MHz" ; return 0 ;;
    *)
      # 默认回退到 HT20
      echo "HT20" ; return 0 ;;
  esac
}

# 调用函数获取 'iw' 格式的带宽
IW_BW=$(map_bw_for_iw "${BANDWIDTH}")

# --- 频道设置的健壮性 (Robust) 逻辑 ---
if [[ "${FOLLOW_STA}" == "1" ]]; then
  echo "[*] FOLLOW_STA=1 -> not changing channel; monitor will follow primary interface on same PHY" >&2
else
  if [[ -z "${CHANNEL}" ]]; then
    echo "[!] CHANNEL not provided and FOLLOW_STA=0; cannot set channel" >&2
  else
    # 尝试设置频道和带宽。
    set_channel_ok=0
    # 特殊情况：如果用户只指定了 "HT40"，脚本会尝试 "HT40+"，如果失败再尝试 "HT40-"。
    if [[ "${IW_BW}" == "HT40" ]]; then
      if run sudo iw dev "${MON_IF}" set channel "${CHANNEL}" HT40+ 2>/dev/null; then
        set_channel_ok=1
      elif run sudo iw dev "${MON_IF}" set channel "${CHANNEL}" HT40- 2>/dev/null; then
        set_channel_ok=1
      fi
    else
      # 对于所有其他情况 (HT20, VHT80 等)，直接设置
      if run sudo iw dev "${MON_IF}" set channel "${CHANNEL}" "${IW_BW}" 2>/dev/null; then
        set_channel_ok=1
      fi
    fi
    # 回退机制：如果带带宽设置失败 (set_channel_ok 仍为 0)
    if [[ "${set_channel_ok}" != "1" ]]; then
      if ! run sudo iw dev "${MON_IF}" set channel "${CHANNEL}" 2>/dev/null; then
        echo "[!] Failed to set channel; continuing (capture may be on wrong channel)" >&2
      fi
    fi
  fi
fi

# 打印当前监控接口的频道信息以便诊断
run sudo iw dev "${MON_IF}" info 2>/dev/null || true

# (可选) 设置发射功率 (在被动嗅探中很少需要)
if [[ -n "${FIX_TXPOWER}" ]]; then
  echo "[*] Setting sniffer txpower (rarely needed) to ${FIX_TXPOWER} mBm" >&2
  run sudo iw dev "${MON_IF}" set txpower fixed "${FIX_TXPOWER}" 2>/dev/null || true
fi

# --- 7. 启动 tcpdump 抓包 ---
echo "[*] Starting passive capture -> ${PCAP}" >&2
PID_TCPDUMP=""
# 同样，根据 $DRY_RUN 决定是打印还是执行
if [[ "${DRY_RUN}" == "1" ]]; then
  echo "[DRY-RUN] sudo tcpdump -i ${MON_IF} -s 0 -w ${PCAP}" >&2
else
  # 首次调试时使用 -s 0 抓取完整数据包，确保 ACK 等控制帧和 Radiotap 头不会被截断。
  # 如果后续确认 ACK 可见且希望减小文件体积，可以将 -s 0 改回使用 PCAP_SNAPLEN。
  sudo tcpdump -i "${MON_IF}" -s 0 -w "${PCAP}" &
  # 保存 tcpdump 的进程 ID (PID)，以便后续可以停止它
  PID_TCPDUMP=$!
fi

# --- 8. 处理抓包时长 ---
# 根据 DURATION 变量的值，决定是定时抓包还是无限期抓包
if [[ "${DURATION}" != "0" ]]; then
  # --- 定时抓包 ---
  if [[ "${DRY_RUN}" == "1" ]]; then
    echo "[DRY-RUN] sleep ${DURATION}" >&2
  else
    # 脚本在此 "sleep" (暂停) $DURATION 秒
    sleep "${DURATION}" || true
  fi
  echo "[*] Timed capture complete" >&2
  # sleep 结束后，如果 $PID_TCPDUMP 变量有值 (非DRY_RUN模式)
  # 则 'kill' 掉 tcpdump 进程，停止抓包
  [[ -n "${PID_TCPDUMP}" ]] && run sudo kill "${PID_TCPDUMP}" 2>/dev/null || true
else
  # --- 无限期抓包 (DURATION=0) ---
  echo "[*] Running until Ctrl-C ..." >&2
  if [[ "${DRY_RUN}" != "1" ]]; then
    # 'wait' 命令会暂停脚本，直到 $PID_TCPDUMP 进程结束
    # 这个进程会一直运行，直到被 Ctrl-C (触发trap) 或被 kill
    wait "$PID_TCPDUMP" || true
  fi
fi

# --- 9. 结束并提示 ---
echo "[*] Capture file: ${PCAP}" >&2
if [[ "${DRY_RUN}" == "1" ]]; then
  echo "[DRY-RUN] (no file actually created)" >&2
fi

# 给出 Wireshark 分析提示
echo "[*] Tip: In Wireshark filters: wlan.fc.retry == 1" >&2