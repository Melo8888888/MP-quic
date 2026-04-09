# 接收端驱动 MP-QUIC 部署方案

## 一、架构总览

```
┌─────────────────────────────────────────────────────────────────────┐
│                      部署架构                                        │
│                                                                     │
│  ┌──────────────────────┐          ┌──────────────────────────┐     │
│  │   远程服务器 (发送端)   │   UDP    │   本地设备 (接收端)        │     │
│  │   123.56.254.178      │◄────────►│                          │     │
│  │                       │  :4242   │   WiFi: wlp0s20f3        │     │
│  │   运行: sender        │          │         10.29.47.220     │     │
│  │                       │          │                          │     │
│  │   职责:               │          │   蜂窝: wwan0            │     │
│  │   - 数据发送          │          │         10.108.203.90    │     │
│  │   - Probe 响应        │          │                          │     │
│  │   - 速率控制 + CC     │          │   运行: receiver          │     │
│  │                       │          │                          │     │
│  │   后续改造:           │          │   职责:                   │     │
│  │   ③ 小批量先探后发    │          │   - R_hw 监测             │     │
│  │   ④ 协同框架(发送侧)  │          │   - ACK 路由控制          │     │
│  │                       │          │   - 切换决策              │     │
│  │                       │          │                          │     │
│  │                       │          │   后续改造:               │     │
│  │                       │          │   ① R_hw 早期预测         │     │
│  │                       │          │   ② 按需蜂窝 ACK 路由     │     │
│  │                       │          │   ④ 协同框架(接收侧)      │     │
│  └──────────────────────┘          └──────────────────────────┘     │
│                                                                     │
└─────────────────────────────────────────────────────────────────────┘
```

## 二、环境信息

| 项 | 本地 (接收端) | 远程服务器 (发送端) |
|---|---|---|
| IP | WiFi: 10.29.47.220 / 蜂窝: 10.108.203.90 | 公网: 123.56.254.178 |
| OS | Linux 6.5.13 | Ubuntu 24.04 |
| Go | 1.24.9 | 1.22.2 |
| 接口 | wlp0s20f3 (WiFi) + wwan0 (蜂窝) | eth0 |
| 用户 | cc3 | root |

## 三、文件结构

```
multipath-quic-go/
├── cmd/
│   ├── sender/main.go          # 发送端程序 (运行在服务器)
│   └── receiver/main.go        # 接收端程序 (运行在本地)
├── scripts/
│   ├── deploy_sender.sh        # 一键部署发送端到服务器
│   └── run_receiver.sh         # 一键启动本地接收端
├── scheduler.go                # 路径调度器 (核心修改点)
├── path.go                     # 路径结构体
├── path_manager.go             # 路径管理器
├── session.go                  # QUIC 会话
├── client.go                   # 客户端连接逻辑
├── server.go                   # 服务端监听逻辑
└── ackhandler/                 # ACK 处理 (ACK 路由修改点)
```

## 四、快速启动

### 4.1 部署发送端 (在本地执行)

```bash
# 方式一：一键脚本
./scripts/deploy_sender.sh

# 方式二：手动
GOOS=linux GOARCH=amd64 go build -o bin/sender_linux_amd64 ./cmd/sender/
# 通过 scp/sftp 上传到服务器 /root/sender
# 在服务器上运行:
# nohup /root/sender -addr 0.0.0.0 -port 4242 -mp=true -size 52428800 > /root/sender.log 2>&1 &
```

### 4.2 启动接收端 (在本地执行)

```bash
# 方式一：一键脚本
./scripts/run_receiver.sh          # 多路径模式
./scripts/run_receiver.sh -s       # 单路径模式 (对照组)

# 方式二：手动
go build -o bin/receiver ./cmd/receiver/
./bin/receiver -addr 123.56.254.178:4242 -mp=true
```

### 4.3 发送端参数

```
-addr string    监听地址 (default "0.0.0.0")
-port string    监听端口 (default "4242")
-file string    要发送的文件路径 (为空则发送随机数据)
-size int       随机数据大小 (default 10MB)
-mp             启用多路径 (default true)
```

### 4.4 接收端参数

```
-addr string    服务器地址:端口 (default "123.56.254.178:4242")
-mp             启用多路径 (default true)
-out string     输出目录 (default "/tmp/recv_test")
```

## 五、四个机制的实现路径

### 机制一：R_hw 监测 (接收端)

**修改位置:** `cmd/receiver/main.go` + 新增 `rhw/` 包

**实现方案:**
1. 读取 WiFi NIC 的接收字节数: `/sys/class/net/wlp0s20f3/statistics/rx_bytes`
2. 周期性采样 (如 50ms)，计算滑动窗口内的 R_hw
3. 检测 R_hw 下降趋势 → 触发切换准备
4. R_hw 稳定期平滑值 = R_target

```go
// rhw/monitor.go (待实现)
type RhwMonitor struct {
    iface       string          // "wlp0s20f3"
    sampleInterval time.Duration // 50ms
    windowSize  int             // 滑动窗口大小
    rhwHistory  []float64       // R_hw 历史
    rTarget     float64         // 稳定期平均值
    callback    func(event RhwEvent) // 劣化/恢复回调
}

type RhwEvent struct {
    Type    string  // "degrading" | "recovered"
    Rhw     float64
    RTarget float64
}
```

**Linux 数据源:**
```bash
# 实时读取 WiFi 接收速率
cat /sys/class/net/wlp0s20f3/statistics/rx_bytes
# 或使用 ethtool
ethtool -S wlp0s20f3
```

### 机制二：按需蜂窝 ACK 路由 (接收端)

**修改位置:** `ackhandler/` + `scheduler.go` + `path.go`

**实现方案:**
1. 正常情况：ACK 通过 WiFi 路径返回
2. R_hw 检测到劣化 → 将部分 ACK 路由到蜂窝路径 (wwan0)
3. 蜂窝 ACK 作为隐式信号告知发送端
4. 同时获取蜂窝基线延迟 D_min

**关键修改点:**
- `scheduler.go` 的 `ackRemainingPaths()`: 控制 ACK 发往哪条路径
- `path.go` 的 `GetAckFrame()`: ACK 帧的路径选择

### 机制三：小批量先探后发 (发送端)

**修改位置:** `scheduler.go` + `cmd/sender/main.go`

**实现方案:**
1. 发送端收到蜂窝 ACK → 识别为隐式切换信号
2. 从蜂窝路径发 3-4 个小批量数据包 (从 WiFi in-flight 复制)
3. 测量蜂窝排队延迟，与 D_min 比较
4. 确认蜂窝可用后，以安全速率切换

**关键修改点:**
- `scheduler.go` 的 `selectPath()`: 添加 probe 状态机
- `scheduler.go` 的 `sendPacket()`: 实现数据包复制和探测发送

### 机制四：收发协同框架

**修改位置:** 新增自定义帧或利用现有 QUIC 帧

**信令流:**
```
接收端                                发送端
  │                                    │
  │ R_hw↓ → 触发蜂窝 ACK 路由          │
  │────────── 蜂窝 ACK ──────────────►│
  │                                    │ 识别隐式信号
  │                                    │ 发送 probe 数据
  │◄────────── probe data ────────────│
  │ 测量蜂窝质量                        │
  │────────── 蜂窝 ACK (持续) ────────►│
  │                                    │ 排队延迟验证通过
  │                                    │ 正式切到蜂窝
  │◄────────── 蜂窝 data ─────────────│
  │                                    │
  │ R_hw↑ → WiFi 恢复                  │
  │────────── WiFi ACK 恢复 ──────────►│
  │                                    │ 切回 WiFi
  │◄────────── WiFi data ─────────────│
```

## 六、开发顺序建议

```
Phase 1: 基础设施 ✅ 已完成
  ├── sender/receiver 基础程序
  ├── 远程服务器部署
  └── 基本连通性验证

Phase 2: R_hw 监测模块
  ├── 创建 rhw/ 包
  ├── Linux /sys 数据采集
  ├── 滑动窗口 + 趋势检测
  └── 回调机制

Phase 3: ACK 路由控制
  ├── 修改 ackhandler 支持路径选择
  ├── receiver 集成 R_hw → ACK 路由联动
  └── 验证蜂窝 ACK 能到达发送端

Phase 4: Probe 机制
  ├── 修改 scheduler 添加 probe 状态
  ├── 实现数据包复制到蜂窝
  ├── 排队延迟验证逻辑
  └── 安全速率切换

Phase 5: 完整联调
  ├── 端到端切换测试
  ├── 性能对比 (vs MinRTT, vs BLEST)
  └── 各场景验证
```

## 七、当前状态

- [x] 本地环境就绪 (Go 1.24.9, WiFi + 蜂窝双网卡)
- [x] 远程服务器就绪 (Go 1.22.2, sender 已运行)
- [x] 服务器带宽升级到 50 Mbps
- [x] 基础连通性验证通过 (升级后 ~60 Mbps)
- [x] R_hw 监测模块 (`rhw/monitor.go`, `rhw/logger.go`)
- [x] R_hw 集成到 receiver，CSV 日志输出
- [ ] ACK 路由控制 (机制二)
- [ ] Probe 机制 (机制三)
- [ ] 收发协同框架 (机制四)

## 八、测试结果

### 基线测试 (2026-04-09)

| 测试 | 模式 | 吞吐量 | 备注 |
|---|---|---|---|
| 升级前 | 单路径 WiFi | ~2.2 Mbps | 受限于服务器 2Mbps 带宽 |
| 升级后 | 单路径 WiFi | ~60.6 Mbps | 50Mbps 带宽 + WiFi 无瓶颈 |

### R_hw 监测数据

R_hw 监测模块正常工作：
- 采样间隔: 50ms，日志间隔: 200ms
- R_hw 实时值: 50-130 Mbps (波动正常)
- R_target 平滑跟踪: EWMA α=0.2
- 劣化检测阈值: R_hw 下降 30% 触发
- 日志输出: `/tmp/recv_test/rhw_log.csv`
