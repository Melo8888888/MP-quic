# Receiver-Driven Multipath QUIC 无缝路径切换

基于 [multipath-quic-go](https://github.com/lucas-clemente/quic-go) 实现的**接收端驱动多路径切换方案**，用于研究 WiFi/蜂窝异构网络下的无缝切换。

## 调度器方案总览

所有调度策略通过 `-scheduler` 运行时参数切换，无需切换分支：

| 方案 | `-scheduler` | 论文来源 | 核心思想 |
|------|-------------|----------|----------|
| Round-Robin | `rr` | 原始代码 | 路径间轮流发送 |
| MinRTT | `minrtt` | 标准 baseline | 选 RTT 最小的路径 |
| BLEST | `blest` | CoNEXT 2016 | 估算队头阻塞，避免慢路径 |
| ECF | `ecf` | 经典 | 最早完成时间优先 |
| XLINK | `xlink` | SIGCOMM 2021 | QoE 驱动 + 冗余发送 + 包重注入 |
| MAMS | `mams` | IEEE/ACM ToN 2024 | 移动性感知 + 无线信号趋势预测 |
| **Ours (RD)** | `rd` | 本方案 | 接收端驱动 + R_hw + ACK路由 |

## 分支说明

| 分支 | 说明 |
|------|------|
| `baseline` | 原始 mp-quic 代码（留档） |
| `main` | 包含所有调度器 + 接收端驱动方案 |

## 快速开始

### 1. 编译

```bash
cd /home/cc3/mp-quic-project/multipath-quic-go
go build -o bin/receiver ./cmd/receiver/
go build -o bin/sender ./cmd/sender/
```

### 2. 部署发送端（远程服务器）

```bash
scp bin/sender root@123.56.254.178:/root/sender

# SSH 登录后启动（发送端和接收端的 -scheduler 需一致）
/root/sender -addr 0.0.0.0 -port 4242 -mp=true -scheduler=minrtt -size 52428800
```

### 3. 运行接收端

```bash
# 方案 A：单路径 WiFi
./bin/receiver -addr 123.56.254.178:4242 -mp=false -out /tmp/exp/single

# 方案 B：MinRTT（标准 MPQUIC baseline）
./bin/receiver -addr 123.56.254.178:4242 -mp=true -scheduler=minrtt -out /tmp/exp/minrtt

# 方案 C：BLEST
./bin/receiver -addr 123.56.254.178:4242 -mp=true -scheduler=blest -out /tmp/exp/blest

# 方案 D：ECF
./bin/receiver -addr 123.56.254.178:4242 -mp=true -scheduler=ecf -out /tmp/exp/ecf

# 方案 E：XLINK
./bin/receiver -addr 123.56.254.178:4242 -mp=true -scheduler=xlink -out /tmp/exp/xlink

# 方案 F：MAMS
./bin/receiver -addr 123.56.254.178:4242 -mp=true -scheduler=mams -out /tmp/exp/mams

# 方案 G：Receiver-Driven（我们的方案）
QUIC_RD_CELL_SUBNET="10.85." \
./bin/receiver -addr 123.56.254.178:4242 -mp=true -scheduler=rd -rhw=true \
  -wifi wlp0s20f3 -cell wwan0 -out /tmp/exp/rd
```

### 参数说明

发送端参数：

| 参数 | 默认值 | 说明 |
|------|--------|------|
| `-addr` | `0.0.0.0` | 监听地址 |
| `-port` | `4242` | 监听端口 |
| `-mp` | `true` | 启用多路径 |
| `-scheduler` | `rr` | 调度器类型 |
| `-size` | `10MB` | 随机数据大小（字节） |
| `-file` | 空 | 发送指定文件（优先于 -size） |

接收端参数：

| 参数 | 默认值 | 说明 |
|------|--------|------|
| `-addr` | `123.56.254.178:4242` | 服务器地址 |
| `-mp` | `true` | 启用多路径 |
| `-scheduler` | `rr` | 调度器类型 |
| `-rhw` | `true` | 启用 R_hw 硬件速率监测 |
| `-wifi` | `wlp0s20f3` | WiFi 网卡名 |
| `-cell` | `wwan0` | 蜂窝网卡名 |
| `-out` | `/tmp/recv_test` | 输出目录 |

### 环境变量

| 变量 | 说明 |
|------|------|
| `QUIC_SCHEDULER=minrtt` | 协议层调度器选择（等同 `-scheduler`，优先级更高） |
| `QUIC_RD_CELL_SUBNET=10.85.` | 蜂窝子网前缀（**随运营商 DHCP 变化，每次确认**） |
| `QUIC_RD_WIFI_SUBNET=10.29.` | WiFi 子网前缀 |
| `QUIC_GO_LOG_LEVEL=DEBUG` | 输出详细协议日志 |

## 蜂窝网络注意事项

**极其重要：每次实验前必须确认蜂窝网络可用！**

1. **蜂窝 IP 会变**：运营商 DHCP 每次分配不同 IP：
   ```bash
   CELL_IP=$(ip -4 addr show wwan0 | awk '/inet /{print $2}' | cut -d/ -f1)
   echo "当前蜂窝 IP: $CELL_IP"
   ```

2. **策略路由必须配置**（否则蜂窝流量走 WiFi 网关）：
   ```bash
   CELL_GW=$(ip route show dev wwan0 | awk '/default/{print $3}')
   sudo ip rule add from $CELL_IP table 100
   sudo ip route replace default via $CELL_GW dev wwan0 table 100
   ```

3. **一键初始化脚本**：
   ```bash
   CELL_IP=$(ip -4 addr show wwan0 | awk '/inet /{print $2}' | cut -d/ -f1)
   CELL_GW=$(ip route show dev wwan0 | awk '/default/{print $3}')
   sudo ip rule add from $CELL_IP table 100 2>/dev/null
   sudo ip route replace default via $CELL_GW dev wwan0 table 100 2>/dev/null
   echo "蜂窝就绪: IP=$CELL_IP GW=$CELL_GW"
   ping -c 1 -W 2 -I wwan0 123.56.254.178 && echo "OK" || echo "FAIL"
   ```

4. 如果 ping 不通：话费不足 / 策略路由未配 / SIM 卡=中国电信 ICCID=`89861124167312490730`

## 核心代码结构

```
├── scheduler.go           # 调度框架 + RR/MinRTT/BLEST/ECF + RD调度
├── scheduler_xlink.go     # XLINK: QoE驱动调度 + 冗余发送
├── scheduler_mams.go      # MAMS: 移动性感知 + 信号趋势预测
├── receiver_driven.go     # RD 状态机 + 四机制协调器
├── rhw/
│   ├── monitor.go         # R_hw 硬件接收速率监测
│   └── logger.go          # R_hw 日志记录
├── ackhandler/
│   └── interfaces.go      # 暴露 GetBytesInFlight/GetCongestionWindow
├── session.go             # 调度器初始化 + RD控制器集成
├── interface.go           # Config.Scheduler 配置
├── cmd/
│   ├── sender/main.go     # 发送端
│   └── receiver/main.go   # 接收端
└── scripts/
```

### 各调度器算法简述

**BLEST** (scheduler.go `selectPathBLEST`)
```
Lambda = (RTT_slow/RTT_fast - 1) * cwnd_fast / (cwnd_slow - inflight_slow)
若 Lambda > 0.5 → 跳过慢路径（会造成队头阻塞）
```

**ECF** (scheduler.go `selectPathECF`)
```
completionTime = RTT + max(0, inflight-cwnd) * RTT / cwnd
选 completionTime 最小的路径
```

**XLINK** (scheduler_xlink.go)
```
正常态: MinRTT 选路
劣化态: 吞吐量 < EWMA的70% → 冗余发送（所有路径分流）
恢复态: 吞吐量 > EWMA的90% → 回到单路径
```

**MAMS** (scheduler_mams.go)
```
quality = 0.6 * transportScore + 0.4 * signalScore
transportScore = (1/SRTT) * (cwnd-inflight)/cwnd
signalScore = normalize(WiFi RSSI from /proc/net/wireless)
信号快速下降时 quality *= 0.5（惩罚即将劣化的路径）
```

**Receiver-Driven** (receiver_driven.go + scheduler.go)
```
WIFI_ONLY → DEGRADING → PROBING → CELL_ACTIVE → RECOVERING
触发: R_hw监测 → ACK路由 → 小批量探测 → 切换 → 恢复
```

## 运行对比实验

```bash
# 确保发送端在服务器运行，蜂窝策略路由已配置
CELL_SUB=$(ip -4 addr show wwan0 | awk '/inet /{print $2}' | cut -d. -f1-2)
export QUIC_RD_CELL_SUBNET="${CELL_SUB}."

SCHEDULERS="minrtt blest ecf xlink mams"
for sched in $SCHEDULERS; do
  for i in 1 2 3; do
    echo "=== Running $sched trial $i ==="
    ./bin/receiver -addr 123.56.254.178:4242 -mp=true -scheduler=$sched \
      -out /tmp/exp/${sched}_$i
    sleep 5
  done
done

# 单路径对照
for i in 1 2 3; do
  ./bin/receiver -addr 123.56.254.178:4242 -mp=false \
    -out /tmp/exp/single_$i
  sleep 5
done

# 我们的方案
for i in 1 2 3; do
  ./bin/receiver -addr 123.56.254.178:4242 -mp=true -scheduler=rd -rhw=true \
    -wifi wlp0s20f3 -cell wwan0 -out /tmp/exp/rd_$i
  sleep 5
done
```

## 输出文件

每次运行在 `-out` 目录下生成：

| 文件 | 说明 |
|------|------|
| `received_data.bin` | 接收到的数据 |
| `rhw_log.csv` | R_hw 监测日志（仅 `-rhw=true` 时） |

## 服务器信息

| 项目 | 值 |
|------|------|
| 地址 | `123.56.254.178` |
| 用户 | `root` |
| QUIC 端口 | `4242/UDP` |
| 安全组开放 | `22, 80, 4242, 5201-5203` |
