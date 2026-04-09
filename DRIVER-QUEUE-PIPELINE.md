
# 从内核到用户空间的蜂窝队列观测全链路（MHI driver → debugfs → 用户态 provider → Active 观察器）

本文档说明我们如何在不修改内核主线源码的前提下，将蜂窝调制解调器（以 MHI 驱动为例）的“驱动层队列”指标导出到用户空间，并与 QUIC 客户端的被动观察器（Active Manager）集成，最终在日志中看到每个网卡的队列快照。

目录：
- 目标与整体架构
- 内核 sidecar 模块（mhi_queue_export）
- 用户态队列提供者（driver provider）
- 队列合并与优先级（QueueObserver）
- 被动观察器（Active Manager）输出
- 与 quic-post-cellular 的结合
- 使用与操作步骤（root / 非 root）
- 常见问题与排查
- 可扩展性与后续计划

---

## 目标与整体架构

目标：在不改动 Linux 内核主线或 MHI 驱动源码的情况下，从“驱动层队列”直接获取蜂窝上行/排队信息，并作为用户态观测输入，辅助理解蜂窝路径的排队与拥塞。

架构（数据流）：

```
[MHI 驱动: driver_queue/driver_queue_len]
        │ (内核内存中的变量)
        ▼
[内核 sidecar 模块: mhi_queue_export.ko]
  - 运行时解析符号地址 (kprobe→kallsyms_lookup_name)
  - 通过 debugfs 导出文本快照 /sys/kernel/debug/mhi_queue/stats
        ▼ (只读文本, key=value)
[用户态 driver provider]
  - 读取 QUIC_DRIVER_QUEUE_FILE 指向的文件
  - 解析 iface/current_queue/last_ten/last_twenty/backlog_bytes...
        ▼
[QueueObserver]
  - 先写入 driver 统计 (qdisc=driver)
  - 再 tc -s qdisc 兜底 (无 driver 时)
  - 维护滑动窗口 q10/q20, 提供趋势 trend
        ▼
[Active Manager]
  - 周期打印 [AMM/QUEUE] & [AMM/OBSERVE]
  - 映射 path.LocalIP → iface 名
        ▼
[控制台日志 / 采集系统]
```

---

## 内核 sidecar 模块（mhi_queue_export）

位置：`/home/cc3/mhi_queue_export/`

核心设计：
- 通过 kprobe 方式在加载时解析 `kallsyms_lookup_name`，避免直接依赖符号导出；
- 利用 `kallsyms_lookup_name("driver_queue")` 与 `kallsyms_lookup_name("driver_queue_len")` 获取 MHI 驱动内部的两个符号地址：
  - `driver_queue`（结构体指针，含 current_queue、last_ten、last_twenty、时间戳等）；
  - `driver_queue_`（无符号整型指针，按字节数表示 backlog 大小）。
- 通过 debugfs 暴露只读文本文件：`/sys/kernel/debug/mhi_queue/stats`，单行 key=value，示例：
  - `iface=wwan0 current_queue=2 last_ten=3 last_twenty=3 ts_ns=1761293044689475210 backlog_bytes=2 dropped=0 over=0`
- 模块参数：
  - `ifname`（默认 `wwan0`）：输出中的 iface 名称；
  - `dfs_dir`（默认 `mhi_queue`）、`dfs_file`（默认 `stats`）。

权限与安全：
- debugfs 目录通常对普通用户不开放（目录不可进入），读取需要 root；
- 模块导出的文件是只读的，用户态仅做读取，不修改内核状态。

---

## 用户态队列提供者（driver provider）

位置：
- `active/driver_queue_provider.go`（接口与构造）
- `active/driver_queue_provider_file.go`（文件型实现）

工作方式：
- 读取环境变量 `QUIC_DRIVER_QUEUE_FILE`（例如 `/sys/kernel/debug/mhi_queue/stats`）；
- 按行解析 key=value：
  - `iface|if|ifname` → iface 名；
  - `current_queue|qlen|backlog_pkts|pkts` → BacklogPkts；
  - `backlog_bytes|bytes` → BacklogBytes；
  - `dropped|drop` → Dropped；
  - `over|overlimits` → Overlimits；
  - `last_ten`、`last_twenty` → 窗口和（可选）；
- 返回 `map[string]DriverQueueStats` 给上层；未配置或读取失败返回空 map（上层自然跳过 driver 路径）。

---

## 队列合并与优先级（QueueObserver）

位置：`active/queue_observer.go`

职责：
- 周期（默认 300ms）采样队列：
  1) 先读取 driver provider：将其写入 `stats[iface]` 并标记 `Qdisc="driver"`，维护 20 长度的历史窗口，计算 `q10`/`q20`；
  2) 再进行 `tc -s qdisc` 采样（候选 iface：蜂窝优先 + 动态追踪）；
  3) 若该 iface 已存在 `Qdisc=driver`，跳过 tc 覆盖，确保驱动数据优先显示；
- 对外提供 `Get/ Snapshot / Ensure(iface)`，供 Active Manager 使用；
- 输出字段：`BacklogPkts/BacklogBytes/Dropped/Overlimits/LastTenSum/LastTwentySum/Qdisc/Timestamp`。

tc 解析：
- 通过正则抓取 `backlog <bytes>b <pkts>p` 与 `dropped N, overlimits M`；
- 支持多层 qdisc（如 mq/multiq/fq）累计。

趋势定义：
- `q10` 为最近 10 个 BacklogPkts 的和，`q20` 为最近 20 个的和；
- `trend = q20 - 2 * q10`（受 queue_lcc 思路启发）。

---

## 被动观察器（Active Manager）输出

位置：`active/manager.go`、`active/types.go`，由 `session.go` 在 `QUIC_ACTIVE_OBSERVE=1` 时挂载。

作用：
- `OnRecv(Telemetry)`：每次收包上报一次 path 快照（OWD 毫秒，SmoothedRTT，收发/重传/丢包计数，本地 IP）；
- 周期 `dump()`：
  - `[AMM/OBSERVE]` 每路径：`owd=... rtt=... sent=... retrans=... lost=... rcv=... ts=... iface=... [可含队列摘要]`
  - `[AMM/QUEUE]` 每网卡：`iface=... qdisc=... qlen=... q10=... q20=... trend=... ts=...`
- 通过 `ifaceForIP()` 将 `Telemetry.LocalIP` 映射到网卡名，自动把实际使用的网卡纳入观测。

---

## 与 quic-post-cellular 的结合

位置：`cmd/quic-post-cellular/main.go`（原型参考 `cmd/quic-post/main.go`）。

行为：
- 根据 `-bind-iface`/`-bind-ip` 设置 `QUIC_BIND_IFACE`/`QUIC_BIND_IP`，使 `client.go::DialAddr` 在发起 QUIC 前预绑定 UDP socket；
- `-bind-fallback=true`：若绑定路径握手 5s 超时，自动清空绑定并重试一次（通常走 Wi?Fi），保证仍能发出数据；
- `-mpm`：自动设置 `QUIC_ACTIVE_OBSERVE=1`，并默认观测到绑定 iface（`QUIC_ACTIVE_QUEUE_IFACES`）；
- HTTP/2 over QUIC 的 POST 客户端，持续写入 0 字节直到指定时长（`-seconds`，分片大小 `-chunk`）。

---

## 使用与操作步骤

### A. 以 root 直接读取 debugfs（推荐简单模式）

1) 确认驱动快照可读：
```bash
sudo cat /sys/kernel/debug/mhi_queue/stats
```

2) 运行客户端（绑定蜂窝，失败自动回退）：
```bash
sudo env QUIC_DRIVER_QUEUE_FILE=/sys/kernel/debug/mhi_queue/stats \
/ home/cc3/mp-quic-project/multipath-quic-go/bin/quic-post-cellular \
  -v \
  -bind-iface wwan0 \
  -bind-fallback=true \
  -m=false \
  -mpm -mpm-ifaces wwan0 \
  -seconds 12 \
  -chunk 131072 \
  -url https://<server>:<port>/demo/echo
```

3) 只看观测行：
```bash
... 2>&1 | egrep '\\[AMM/(OBSERVE|QUEUE)\\]' || true
```

4) 强制只走蜂窝（不回退）：
```bash
... -bind-fallback=false
```

### B. 非 root 读取（复制到 /tmp）

1) root 侧循环复制到可读路径：
```bash
sudo bash -lc 'while true; do cat /sys/kernel/debug/mhi_queue/stats > /tmp/mhi_queue_stats; sleep 0.2; done'
```

2) 普通用户运行客户端：
```bash
export QUIC_DRIVER_QUEUE_FILE=/tmp/mhi_queue_stats
/home/cc3/mp-quic-project/multipath-quic-go/bin/quic-post-cellular \
  -bind-iface wwan0 -bind-fallback=true -m=false \
  -mpm -mpm-ifaces wwan0 -seconds 12 -chunk 131072 \
  -url https://<server>:<port>/demo/echo
```

---

## 常见问题与排查

- [AMM/QUEUE] 仍显示 `qdisc=fq` 且全 0？
  - 多半是无法读取 debugfs（目录不可进入、需 root）或未设置 `QUIC_DRIVER_QUEUE_FILE`；
  - 用 `sudo cat /sys/kernel/debug/mhi_queue/stats` 验证；非 root 用“复制到 /tmp”方案。

- 绑定 wwan0 一直握手超时？
  - 蜂窝路径的 UDP/5203 可能被运营商/NAT/防火墙阻断；
  - 开 `-bind-fallback=true` 自动回退到未绑定（通常走 Wi?Fi）后成功；
  - 若要验证蜂窝纯路径连通性，可加 `-bind-fallback=false` 并检查云端是否在 UDP/5203 提供匹配的 QUIC 服务、放通安全组。

- 用 egrep 过滤后“看起来失败”？
  - 无匹配时 egrep 返回码为 1，容易误判失败；在管道末尾加 `|| true`。

---

## 可扩展性与后续计划

- provider 扩展：在 `newDriverQueueProviderFromEnv()` 引入 genetlink 提供者，内核模块也可换为 netlink 事件推送，减少轮询；
- 权限改进：用 systemd 服务把 debugfs 内容稳态复制到 `/run/` 并收紧权限，避免以 root 运行主客户端；
- 指标扩展：根据驱动可用性，补充 e.g. 丢包、重传触发、队列深度直方图等；
- 观测融合：将 driver 队列与 RTT/丢包事件进行相关性分析，形成更稳健的趋势判断与告警信号。

---

如需将本文档合并进主 README 或补充英文版，请告知我更新位置与格式偏好。