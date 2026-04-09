# Multipath QUIC 远端连通性与双路径实验记录（客户端侧发送）

> 本记录汇总了从初始连通性验证到最终在公网端口 5203/udp 上跑通 QUIC（含 multipath 开关）的全过程：做了什么、在哪做、用什么命令、命令含义、判定标准与问题排查。

## 实验结论（当前状态）

- 在云服务器 123.56.254.178 上运行 example QUIC 服务，监听 5203/udp，客户端使用 `quic_post` 连续发送 ~10s 数据；握手成功、进入 forward-secure 阶段，双向数据与 ACK 正常往返。
- 端口 6121/udp 与 443/udp 的公网连通在云侧安全策略拦截下最初失败（服务器 tcpdump 观察为 0 入站包），调整云侧放行后改用 5203/udp 成功。
- 本次公网实验仅建立了默认路径（PathID=0）。要在公网实机启用多路径，需要客户端具备至少两条上行链路并配置策略路由与 rp_filter；本地 netns/veth 实验先前已验证多路径逻辑可用。

### 新增：2025-10-23 公网 Wi?Fi+蜂窝 双路径实测（客户端本机具备两条上行）

- 客户端同时具备 Wi?Fi（wlp0s20f3）与蜂窝（wwan0）两条上行，配置策略路由（按源地址分流）与 rp_filter=loose 后，启用 multipath 的 `quic_post` 访问服务器 5203/udp，日志显示同一连接下多条 PathID 并行收发：

  证据片段（节选）：

  ```
  <- Reading packet ... on path 1, forward-secure
  -> &wire.AckFrame{PathID: 0x1, ...}
  <- Reading packet ... on path 3, forward-secure
  -> &wire.AckFrame{PathID: 0x3, ...}
  -> &wire.PathsFrame{... PathIDs:{0x0, 0x1, 0x3}, RemoteRTTs:{...}}
  ```

  - 上述“on path 1 / on path 3”同时出现，并有相应 PathID 的 AckFrame 往返，表明双路径均建立且在承载数据。
  - 这次实测前，修复了服务端一次潜在崩溃（详见下文“稳定性修复”），避免 PathsFrame/ACK 引用未知 PathID 时触发空指针导致会话中断。

---

## 环境与组件

- 仓库：`/home/cc3/mp-quic-project/multipath-quic-go`
- 服务端：云主机（ECS 类），公网 IP `123.56.254.178`
- 客户端：本机 Linux，使用仓库内生成的 `bin/quic_post`
- 关键组件：
  - 服务器进程：`go run example/main.go`（或已编译 `bin/quic_server`）
  - 客户端工具：`/home/cc3/mp-quic-project/bin/quic_post`
  - 抓包：`tcpdump`
  - 端口管理：主机 UFW、防火墙；云侧安全组/网络 ACL/云防火墙（如有）

---

## 服务端操作（云主机）

1. 放行主机防火墙（仅示例 UFW）

```bash
# 保留 SSH 放行
sudo ufw allow OpenSSH
# 放行 5203/udp（实验端口）
sudo ufw allow 5203/udp
# 可查看当前规则
sudo ufw status verbose
```

2. 运行 QUIC 示例服务器

```bash
cd ~/multipath-quic-go
# 开启 verbose 便于观测握手/路径日志
sudo -E $(which go) run example/main.go -v -bind 0.0.0.0:5203 -www /var/www
```

- 参数含义：
  - `-v`：输出详细日志
  - `-bind 0.0.0.0:5203`：监听 UDP 5203（>1024 无需特权）
  - `-www /var/www`：静态资源根目录（本实验不依赖）

3. 验证监听与抓包

```bash
# 监听校验（应见 *:5203 与对应进程）
sudo ss -ulpn | grep :5203
# 观察是否有入站/回包（客户端发起时使用）
sudo tcpdump -ni any udp port 5203 -vv -c 20
```

4. 云侧策略（必要时）

- 在“安全组 入方向”添加：协议 UDP、端口 5203/5203、来源 0.0.0.0/0（验证用，后续收敛）、策略 允许、优先级高于拒绝规则。
- 若启用网络 ACL/云防火墙/高防/经由 SLB：需同步放行 UDP 5203（SLB 需建立 UDP 监听）。

---

## 客户端操作（本机）

使用仓库侧预置的长时发送工具 `quic_post`（HTTP/2-over-QUIC POST 持续写入零数据），并可打开 multipath：

```bash
/home/cc3/mp-quic-project/bin/quic_post -m -v -seconds 10 -url https://123.56.254.178:5203/demo/echo
```

- 参数含义：
  - `-m`：启用 multipath（CreatePaths），具备多条源地址/接口时会尝试建多路径
  - `-v`：输出详细 QUIC 帧级日志
  - `-seconds 10`：大约发送 10 秒数据
  - `-url`：目标 URL，使用 example 服务内置的 `/demo/echo` 回显接口

- 成功判据：
  - 客户端日志出现 “forward-secure” 阶段、连续 `Reading packet ... forward-secure` 与 `AckFrame` 往返；
  - 服务器 `tcpdump` 可见入站与回包；
  - 关闭 `-v` 时会打印 `Status: 200 OK` 汇总行。

### 双路径（Wi?Fi+蜂窝）配置与实测

1) 应用策略路由（按源地址分流）与宽松反向路径过滤：

```bash
sudo /home/cc3/mp-quic-project/bin/dualpath_policy.sh -a wlp0s20f3 -b wwan0 -r loose
# 若之前做过“仅蜂窝单测”的目的规则，请删除以便双方路径都可用：
sudo ip -4 rule del to 123.56.254.178 table 200 2>/dev/null || true
ip -4 rule show
```

- 作用说明：
  - 为 Wi?Fi（表100）与蜂窝（表200）分别设置默认路由与本地子网；
  - 按“源地址”匹配将各自流量发回原接口，避免路径回程错乱；
  - 将 `rp_filter` 设为 loose，避免多路径/非对称路由被内核丢弃。

2) 运行 multipath 客户端访问服务器（12 秒）：

```bash
cd /home/cc3/mp-quic-project/multipath-quic-go
bin/client_quic_post.sh -H 123.56.254.178 -p 5203 -s 12 -M on
```

- 作用说明：
  - `-M on` 打开多路径；
  - 默认 URL 指向 `https://<HOST>:<PORT>/demo/echo`；
  - 打开 `-v` 可查看每条 PathID 的帧与 ACK 日志，确认双路径并行。

3) 观察到的关键日志（节选）：

```
<- Reading packet ... on path 1, forward-secure
-> &wire.AckFrame{PathID: 0x1, ...}
<- Reading packet ... on path 3, forward-secure
-> &wire.AckFrame{PathID: 0x3, ...}
-> &wire.PathsFrame{... PathIDs:{0x0, 0x1, 0x3}, ...}
```

> 结论：上述片段表明同一连接在 PathID=1 与 PathID=3 上均有数据与 ACK 往返，双路径收发成功。

---

## 调试时间线（关键节点）

- 早期公网端口（6121/udp、443/udp）连通失败：
  - 服务器 `tcpdump -ni any udp port 6121|443` 为 0 包；
  - 判定为云侧安全策略（安全组/NACL/云防火墙/SLB）拦截；
  - UFW `allow` 无法改变云侧丢弃现象。
- 切换端口并放行：
  - 服务器监听 `0.0.0.0:5203/udp`；
  - 云侧放开 UDP 5203 入方向（必要时 Cloud Firewall/NACL/SLB 同步）；
  - 客户端重新发起，tcpdump 可见往返包，握手成功，进入 forward-secure，持续数据传输。

### 稳定性修复（2025-10-23）

- 背景：服务端在处理 `PathsFrame` 或 `AckFrame` 时，若对端上报了本端尚未登记/已关闭的 PathID，会出现对 `s.paths[pid]` 的未判空访问，导致 panic 并中断会话。
- 修复要点（`multipath-quic-go/session.go`）：
  - `PathsFrame` 分支为 `s.paths[pid]` 增加判空，未知 PathID 仅更新 `remoteRTTs`，不再解引用；
  - `AckFrame` 处理为未知/已关闭 PathID 直接忽略，避免空指针。
- 验证：重新构建 `cmd/quic-post` 与 `example` 成功；随后公网双路径实测，客户端再未出现“未确认包堆积导致关闭”，服务端稳定不再 panic。

---

## 常见问题速查

- 抓不到任何入站包（服务器 tcpdump 0 包）：
  - 优先检查“云安全组/云防火墙/NACL/SLB”是否放行当前 UDP 端口与回包；
  - 若经由 SLB，需创建 UDP 监听并指向后端实例 5203/udp。
- 监听失败：`listen tcp 0.0.0.0:6060: bind: address already in use`
  - example 内置 pprof 在 6060/tcp，已有进程占用时可更换/关闭该监听，或结束占用进程。
- 未建立多路径：
  - 需客户端具备≥2 条可达的上行为源地址，不同接口/链路；
  - 关闭 rp_filter、配置策略路由（按源地址分流）；
  - 公网多路径需两条真实上行，或可先用 netns/veth 本地双路径小实验复现。

---

## 后续建议

- 继续使用 5203/udp 作为验证端口，并在云侧仅保留该端口入站规则以收敛暴露面；
- 若要公网多路径：梳理客户端两条上行（例如有线+蜂窝/第二 ISP），按源地址添加 `ip rule` 与 `ip route`，并在 `sysctl` 关闭 `rp_filter`；
- 若要更“干净”的终端输出，可去掉 `-v` 再次执行以打印 `Status: 200 OK` 汇总。

---

## 一键脚本（可选）

已提供便捷脚本，帮助快速启动与发起流量：

- 服务端脚本：`multipath-quic-go/bin/server_quic.sh -p 5203` （可加 `-b 0.0.0.0` 指定绑定地址，`-w` 指向静态目录）
- 客户端脚本：
  - 指定主机与端口：`multipath-quic-go/bin/client_quic_post.sh -H 123.56.254.178 -p 5203 -s 10`
  - 或给出完整 URL：`multipath-quic-go/bin/client_quic_post.sh -u https://123.56.254.178:5203/demo/echo`
  - 关闭 multipath：`-M off`；静默（非 verbose）：`-q`
  - 首次运行若缺少二进制，将自动构建 `bin/quic_post`

示例（非 verbose，5 秒，multipath 开启）：

```bash
multipath-quic-go/bin/client_quic_post.sh -H 123.56.254.178 -p 5203 -s 5 -M on -q
```

## 快速复现清单（最少命令）

服务器：
```bash
sudo ufw allow OpenSSH
sudo ufw allow 5203/udp
cd ~/multipath-quic-go
sudo -E $(which go) run example/main.go -v -bind 0.0.0.0:5203 -www /var/www
# 另开终端观察：
sudo tcpdump -ni any udp port 5203 -vv
```

云侧（控制台）：
- 安全组入方向：允许 UDP 5203，来源 0.0.0.0/0（验证用）；如启用 NACL/云防火墙/SLB，同步放行。

客户端：
```bash
/home/cc3/mp-quic-project/bin/quic_post -m -v -seconds 10 -url https://123.56.254.178:5203/demo/echo
```

> 如需仅打印最终状态行：把 `-v` 去掉，并把 `-seconds` 改为较短（如 5）。