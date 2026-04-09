# Receiver-Driven Multipath QUIC 无缝路径切换

基于 [multipath-quic-go](https://github.com/lucas-clemente/quic-go) 实现的**接收端驱动多路径切换方案**，用于研究 WiFi/蜂窝异构网络下的无缝切换。

## 分支说明

| 分支 | 调度策略 | 说明 |
|------|----------|------|
| `baseline` | Round-Robin | 原始代码，未修改（仅留档） |
| `mpquic-minrtt` | **MinRTT** | 普通 MPQUIC baseline（论文对照组） |
| `main` | Receiver-Driven | 接收端驱动方案（论文实验组） |

> **为什么普通 MPQUIC 用 minRTT？** 原始代码默认是 round-robin，但学术界公认的标准 MPQUIC 调度策略是 minRTT（也是 MPTCP Linux 默认策略）。论文对比应使用 `mpquic-minrtt` 分支。

### 切换分支

```bash
git checkout mpquic-minrtt   # 切到普通 MPQUIC（minRTT）
go build -o bin/receiver ./cmd/receiver/ && go build -o bin/sender ./cmd/sender/

git checkout main            # 切到 Receiver-Driven 方案
go build -o bin/receiver ./cmd/receiver/ && go build -o bin/sender ./cmd/sender/
```

## 对比方案

论文需要对比三种方案：

```
方案 A: 单路径 WiFi       → (任意分支) ./bin/receiver -mp=false
方案 B: 普通 MPQUIC        → (mpquic-minrtt 分支) ./bin/receiver -mp=true
方案 C: Receiver-Driven   → (main 分支) ./bin/receiver -mp=true -rd=true -rhw=true
```

## 快速开始

### 1. 编译

```bash
cd /home/cc3/mp-quic-project/multipath-quic-go

# 编译 receiver（本地运行）
go build -o bin/receiver ./cmd/receiver/

# 编译 sender（交叉编译后部署到服务器）
GOOS=linux GOARCH=amd64 go build -o bin/sender_linux ./cmd/sender/
```

### 2. 部署发送端（远程服务器）

```bash
# 上传到服务器
scp bin/sender_linux root@123.56.254.178:/root/sender

# SSH 登录后启动
/root/sender -addr 0.0.0.0 -port 4242 -mp=true -rd=true -size 52428800
```

发送端参数：

| 参数 | 默认值 | 说明 |
|------|--------|------|
| `-addr` | `0.0.0.0` | 监听地址 |
| `-port` | `4242` | 监听端口 |
| `-mp` | `true` | 启用多路径 |
| `-rd` | `false` | 启用接收端驱动 |
| `-size` | `10MB` | 随机数据大小（字节） |
| `-file` | 空 | 发送指定文件（优先于 -size） |

### 3. 运行接收端（本地）

```bash
# 方案 A：单路径 WiFi
./bin/receiver -addr 123.56.254.178:4242 -mp=false -rd=false -out /tmp/test_single

# 方案 B：普通 MPQUIC（round-robin 调度）
./bin/receiver -addr 123.56.254.178:4242 -mp=true -rd=false -out /tmp/test_mpquic

# 方案 C：Receiver-Driven（本方案）
QUIC_RD_CELL_SUBNET="10.85." \
./bin/receiver -addr 123.56.254.178:4242 -mp=true -rd=true -rhw=true \
  -wifi wlp0s20f3 -cell wwan0 -out /tmp/test_rd
```

接收端参数：

| 参数 | 默认值 | 说明 |
|------|--------|------|
| `-addr` | `123.56.254.178:4242` | 服务器地址 |
| `-mp` | `true` | 启用多路径 |
| `-rd` | `false` | 启用接收端驱动 |
| `-rhw` | `true` | 启用 R_hw 硬件速率监测 |
| `-wifi` | `wlp0s20f3` | WiFi 网卡名 |
| `-cell` | `wwan0` | 蜂窝网卡名 |
| `-out` | `/tmp/recv_test` | 输出目录（含日志） |

### 4. 环境变量

| 变量 | 说明 |
|------|------|
| `QUIC_RD_ENABLED=1` | 协议层启用接收端驱动（等同 `-rd=true`） |
| `QUIC_RD_WIFI_SUBNET=10.29.` | WiFi 子网前缀（用于路径分类） |
| `QUIC_RD_CELL_SUBNET=10.85.` | 蜂窝子网前缀（**随运营商 DHCP 变化，每次确认**） |
| `QUIC_GO_LOG_LEVEL=DEBUG` | 输出详细协议日志 |

## 蜂窝网络注意事项

**极其重要：每次实验前必须确认蜂窝网络可用！**

1. **蜂窝 IP 会变**：运营商 DHCP 每次分配不同 IP，需动态获取：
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

3. **验证蜂窝 UDP 连通性**：
   ```bash
   ping -c 3 -I wwan0 123.56.254.178
   ```
   如果不通，可能是：
   - **话费不足** → 运营商会劫持 HTTP 到认证门户
   - **策略路由未配置** → 上面第 2 步
   - **SIM 卡信息**：运营商=中国电信，ICCID=`89861124167312490730`

4. **一键初始化脚本**：
   ```bash
   # 每次开机/网络变化后执行
   CELL_IP=$(ip -4 addr show wwan0 | awk '/inet /{print $2}' | cut -d/ -f1)
   CELL_GW=$(ip route show dev wwan0 | awk '/default/{print $3}')
   sudo ip rule add from $CELL_IP table 100 2>/dev/null
   sudo ip route replace default via $CELL_GW dev wwan0 table 100 2>/dev/null
   echo "蜂窝就绪: IP=$CELL_IP GW=$CELL_GW"
   ping -c 1 -W 2 -I wwan0 123.56.254.178 && echo "UDP 连通 ✓" || echo "UDP 不通 ✗"
   ```

## 核心代码结构

```
├── receiver_driven.go     # 核心：RD 状态机 + 四机制协调器
├── rhw/
│   ├── monitor.go         # 机制①：R_hw 硬件接收速率监测
│   └── logger.go          # R_hw 日志记录（CSV）
├── scheduler.go           # 机制②③：ACK路由 + 探测调度
├── session.go             # 机制④：RD控制器集成 + 隐式信号检测
├── pconn_manager.go       # 路径发现（扫描网卡创建 pconn）
├── path_manager.go        # 多路径管理
├── conn.go                # 底层连接抽象
├── interface.go           # 公开配置（Config.ReceiverDriven）
├── cmd/
│   ├── sender/main.go     # 发送端程序
│   └── receiver/main.go   # 接收端程序（含 R_hw 集成）
└── scripts/
    ├── deploy_sender.sh   # 一键部署发送端到服务器
    ├── run_receiver.sh    # 一键运行接收端
    └── run_baseline_test.sh # 对比实验脚本
```

### 四机制概览

| 机制 | 位置 | 功能 |
|------|------|------|
| ① R_hw 监测 | `rhw/monitor.go` | 读取 `/sys/class/net/<iface>/statistics/rx_bytes`，滑动窗口平滑，EWMA 计算 R_target，检测劣化/恢复 |
| ② ACK 路由 | `scheduler.go` `ackRemainingPaths()` | WiFi 劣化时，将 WiFi 数据的 ACK 改走蜂窝路径发送，隐式激活蜂窝 |
| ③ 小批量探测 | `scheduler.go` `selectPathReceiverDriven()` | 发送端收到蜂窝 ACK 信号后，先发少量探测包验证蜂窝质量 |
| ④ 协调框架 | `receiver_driven.go` + `session.go` | 五状态机（WIFI_ONLY→DEGRADING→PROBING→CELL_ACTIVE→RECOVERING） |

### 状态机

```
WIFI_ONLY ──R_hw下降30%──→ DEGRADING ──蜂窝ACK到达──→ PROBING
    ↑                                                    │
    │                                              探测成功(延迟OK)
    │                                                    ↓
RECOVERING ←──R_hw恢复80%── CELL_ACTIVE ←──────────────┘
    │
    └──稳定──→ WIFI_ONLY
```

## 运行对比实验

```bash
# 确保发送端在服务器运行，蜂窝策略路由已配置

# 获取蜂窝子网（用于方案 C）
CELL_SUB=$(ip -4 addr show wwan0 | awk '/inet /{print $2}' | cut -d. -f1-2)
export QUIC_RD_CELL_SUBNET="${CELL_SUB}."

# ===== 方案 A: 单路径 WiFi (任意分支均可，-mp=false 即禁用多路径) =====
for i in 1 2 3; do
  ./bin/receiver -addr 123.56.254.178:4242 -mp=false \
    -out /tmp/exp/single_$i
  sleep 5
done

# ===== 方案 B: 普通 MPQUIC (需先切到 mpquic-minrtt 分支编译) =====
# git checkout mpquic-minrtt && go build -o bin/receiver ./cmd/receiver/
for i in 1 2 3; do
  ./bin/receiver -addr 123.56.254.178:4242 -mp=true \
    -out /tmp/exp/mpquic_$i
  sleep 5
done

# ===== 方案 C: Receiver-Driven (需先切到 main 分支编译) =====
# git checkout main && go build -o bin/receiver ./cmd/receiver/
for i in 1 2 3; do
  ./bin/receiver -addr 123.56.254.178:4242 -mp=true -rd=true -rhw=true \
    -wifi wlp0s20f3 -cell wwan0 -out /tmp/exp/rd_$i
  sleep 5
done
```

> **注意**：方案 B 和 C 需要先切换到对应分支并重新编译，因为调度策略是编译时确定的。
> 发送端也需要对应编译部署（方案 B 无 `-rd` 参数，方案 C 有）。

## 输出文件

每次运行在 `-out` 目录下生成：

| 文件 | 说明 |
|------|------|
| `received_data.bin` | 接收到的数据 |
| `rhw_log.csv` | R_hw 监测日志（时间戳, R_hw, R_target, isDegrading） |

## 服务器信息

| 项目 | 值 |
|------|------|
| 地址 | `123.56.254.178` |
| 用户 | `root` |
| QUIC 端口 | `4242/UDP` |
| 安全组开放 | `22, 80, 4242, 5201-5203` |

## 本地环境

| 项目 | 值 |
|------|------|
| WiFi 网卡 | `wlp0s20f3`（子网 `10.29.x.x`） |
| 蜂窝网卡 | `wwan0`（子网随 DHCP 变化） |
| 蜂窝运营商 | 中国电信 |
| Go 版本 | 1.12 |
