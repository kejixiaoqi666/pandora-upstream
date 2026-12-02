# pdnd 优化与协议模块化计划

2026-11-03 用户要求：节点端 pdnd 要二次开发，优化性能、负载能力、二进制体积、调度；协议参数补全（我们模仿 Xboard node，参数和性能不够）；每个协议模块化，增删改协议不影响底层，底层优化不影响协议；mihomo 兼容客户端是主要目标，参数要在面板下发订阅时实现、后端联动。本文是计划与基线，**还没改任何代码**。

决定（用户同日）：

- 先做第 1、2 步，再做第 3 步（见下面「阶段」）。
- 继续用 Go。Rust 版本（含面板）是**以后**的独立基线：等 Go 版本打磨好之后单独开发。所以协议的「单一事实源」要做成与语言无关的数据（见「模块化方案」），日后 Rust 版直接读同一份。

## 基线（2026-11-03 实测，Go 1.26.10，linux/amd64，`-trimpath -ldflags="-s -w"`）

| 项 | 数字 |
|---|---|
| 非测试 Go 代码 | 约 11.1 万行；测试约 6.5 万行 |
| `kernel` 包 | 109 个非测试文件（279 个含测试），协议、防御、传输同在一个包 |
| 二进制，默认构建 | 47.0 MB（`.text` 21.9 MB、`.gopclntab` 16.6 MB、`.rodata` 7.4 MB） |
| 二进制，`-tags slim`（去 5 家大 DNS SDK） | 32.2 MB |
| 依赖模块 | 108 个；包数最多：grpc 64、lego 59（slim 53）、protobuf 33、sing 29、mieru 22、两份 quic-go fork 各 21 |
| 常驻内存 | 约 26–30 MB（账本 V-03、V-13，未重测） |
| 吞吐与延迟 | 与同版本 xray-core 回环对比同量级、无赢家（账本）；hy2 的 GSO、recvmmsg、冷热缓冲等已做 |

### 微基准（2026-11-03，开发机 i7-13700K 24 线程，WSL2，`go test -run '^`go build -trimpath -ldflags="-s -w" -o pdnd .`（加 `-tags slim` 得瘦身版）；段大小用 `readelf -S -W`。`go tool nm -size` 的 `crypto/internal/fips140/drbg.memory` 33 MB 在 `.noptrbss`，不占文件体积，别被它带偏。

体积构成的判断：`.gopclntab` 占 35%，说明代码量本身（依赖）是主因，不是数据；去依赖比任何链接器参数都有效。UPX 不用（压缩后内存与启动更差、杀软误报）。

## 协议参数缺口（对照 mihomo 官方文档与我们的 schema / 下发 / 节点端）

mihomo 文档来源：wiki.metacubex.one 的 proxies 各页。分两类：

- **A 类：纯客户端参数**，只改面板订阅渲染与后台表单，节点端不动。
- **B 类：服务端也要支持**，节点端、面板 schema、订阅一起做。

| 协议 | mihomo 有、我们缺的 | 类 |
|---|---|---|
| VLESS | `encryption`（mlkem768x25519plus 后量子）| B |
| | `packet-encoding: xudp`（节点端已有 XUDP）、完整 `xhttp-opts`、`smux`、证书钉扎 `fingerprint`、`name-cert-verify` | A（xudp 先核对节点端口径） |
| Hysteria2 | 端口跳跃 `ports` + `hop-interval`（服务端要多端口监听或 DNAT） | B |
| | `obfs: gecko` + `obfs-min/max-packet-size` | B |
| | `bbr-profile`（standard/conservative/aggressive）、`up/down`、窗口参数、`alpn` | A |
| TUIC | `heartbeat-interval`、`reduce-rtt`、`udp-relay-mode`、`congestion-controller`、`bbr-profile`、`max-udp-relay-packet-size`、`fast-open`、`max-open-streams`、`request-timeout`、`disable-sni` | 大多 A，udp-relay-mode 等要核对服务端 |
| AnyTLS | `idle-session-check-interval`、`idle-session-timeout`、`min-idle-session`、`client-fingerprint`；mihomo 的 AnyTLS 没有 REALITY（已按此跳过） | A |
| **mieru** | 节点端写死 `trafficpattern.NewConfig(nil)`（缺省流量形态）、单端口绑定（`core/mieru/mieru.go`）；schema 只有 `transport`。mihomo 有：`port-range`（端口段）、`multiplexing`（OFF/LOW/MIDDLE/HIGH）、`handshake-mode`（STANDARD/NO_WAIT 即 0-RTT）、`traffic-pattern`（base64，服务端与客户端要一致） | `multiplexing`、`handshake-mode` 是 A；`port-range`、`traffic-pattern` 是 B |
| **naive** | 节点端只有 HTTPS CONNECT（HTTP/2）+ 回落；schema 只有 tls、证书、fallback。mihomo **没有 naive 出站**，Clash Meta 用户拿不到这类节点。sing-box 1.13 的 naive 出站有：`quic`、`quic_congestion_control`（bbr/bbr2/cubic/reno）、`extra_headers`、`insecure_concurrency`、`stream_receive_window`、`quic_session_receive_window`、`udp_over_tcp`；TLS 只认 `server_name`、`certificate`、`ech` | 客户端参数 A；`quic`（HTTP/3 naive）要节点端支持 B；对 mihomo 用户要给出替代协议（AnyTLS 等） |
| 通用 | `tfo`、`mptcp`、`ip-version`、`dialer-proxy`、`interface-name`、`routing-mark`、`smux` | A |
| **juicity** | 节点端已实现（`kernel/juicity*.go`，TCP 与 UDP 转发），schema 只有证书与 `congestion_control`。**mihomo 文档的协议列表里没有 juicity，sing-box 也没有**，订阅里 Clash Meta 与 sing-box 都只能跳过（现状已是），只剩 `juicity://` 分享链接与官方客户端。上游服务端有、我们没有的：`disable_outbound_udp443`（上游推荐开，挡掉 QUIC 对 CPU 与内存的消耗）、`fwmark`、`send_through`、`dialer_link`（出站走上游代理，我们路由里已有出站概念）。链接参数 `sni`、`allow_insecure`、`pinned_certchain_sha256`（证书链 SHA-256 钉扎，与自签加指纹钉扎的方案对口）我们没有下发 | 服务端参数 B；链接参数 A；要不要继续投入看有没有用户在用官方客户端 |
| Shadowsocks、Trojan、VMess、socks、http、shadowtls | 还没逐页读 mihomo / sing-box / Xray 对应文档 | 待补 |

**mihomo 文档列出、我们节点端没有的协议**（2026-11-03 读 wiki.metacubex.one 的 proxies 目录）：Sudoku、MASQUE、TrustTunnel、ShadowQUIC、Snell、WireGuard、ShadowsocksR、Hysteria（v1）等。我们服务的协议里 mihomo 没有的是 naive、juicity。主要客户端是 mihomo 系，所以这批协议里哪些值得做（候选：Sudoku、MASQUE、ShadowQUIC），在第 2 步之后单独评估，不在这一轮。

还要读的文档（逐协议核对，补全这张表）：mihomo 的 vmess、trojan、ss、transport、tls、smux、common 页；sing-box 与 Xray 的对应协议；Xboard node 的协议参数；各原生协议自己的文档（mieru、naive、hysteria2、tuic、anytls、REALITY）。

## 模块化方案

目标：增删改一个协议不影响底层，底层优化不影响协议；节点端、面板、订阅渲染共用一份协议定义。

- 每个协议一个目录，里面一份**协议描述**（与语言无关的数据，JSON 或 YAML，用 embed 读入）：名字、传输与安全能力、参数表（键、类型、枚举、提示、是否敏感、服务端参数还是客户端参数、适用的订阅格式与映射到的键名）。放进已经共用的 `nodeapi` 模块。
- 简单的字段映射用数据表达；复杂的推导（例如 REALITY 与 h2、SS2022 密码）留在各协议目录里的代码里，作为纯函数。
- 描述文件同时附一组**一致性向量**（给定节点配置，期望的 mihomo、sing-box 等输出），Go 版与以后的 Rust 版共用同一批向量。
- 底层只暴露稳定接口：数据面拨号与监听（`DataPlane`）、认证与用户表、计量、限速、在线设备、防御钩子。协议只依赖这些，用 depguard 钉住，反向也不许。
- 能力矩阵、面板 schema、下发名单、订阅渲染都从描述生成或读取，`check_native_panel_parity.py` 这类防漂移脚本随之删除（不留双轨）。
- 迁移按协议渐进：socks、http → trojan、shadowsocks → vless、vmess、anytls → hysteria2、tuic、juicity、mieru、naive、shadowtls；REALITY 与 QUIC 类最后。每一步都靠现有的互通测试门与 6.5 万行测试兜底。

## 阶段

1. **基线**：本文的数字入库；二进制体积预算（CI 里超预算报红）；用 `pdnd/tests/perf` 性能闸门记下当前数据，pprof 看 inuse 与分配，再决定性能优化项。不动功能。
2. **协议单一事实源与参数补全**：先建协议描述与向量，迁一两个协议验证；然后补 A 类纯订阅参数（hy2 的 `bbr-profile`、TUIC 与 AnyTLS 的客户端参数、通用 `tfo` 等），再补 B 类（mieru、hy2 端口跳跃、VLESS `encryption` 等，节点端与面板一起）。
3. **体积瘦身**：DNS 挑战中转（面板代写 TXT 记录，节点不再带 21 家 SDK 与托管商凭据，私钥仍只在节点）；合并两份 quic-go fork；清间接依赖。
4. **`kernel` 按协议拆目录**。
5. **性能与调度**：按基线数据优化；调度（节点上报负载、面板按负载权重与故障转移）等用户给出具体效果再设计。

## Rust 版本（以后）

Go 版打磨好之后，单独开发 Rust 版节点端与面板。先做一个只覆盖一个协议的小实验，用同一批一致性向量与互通测试对比，再决定范围。判断条件：大量机器小于 256 MB 内存，或实测 GC 抖动影响吞吐。Go 版的 slim 构建 32 MB、常驻约 28 MB，在 512 MB 机器上没有压力。

## 证书：自签为缺省，DNS 验证按需开启（用户 2026-11-03 定）

现状：新建节点缺省是自动申请（Let's Encrypt，HTTP-01）；没有节点自签的模式，只有「自动申请」与「手填路径」两种，自签证书只能手填、再在订阅里打开 `allow_insecure`（客户端跳过校验）。

要改成：

- **缺省是自签**：节点自己生成并保存自签证书，全程自动，用户什么都不填。
- **订阅里用证书钉扎代替跳过校验**：节点把证书指纹（SHA-256）经心跳或配置回报给面板，面板写进订阅的 `fingerprint`（mihomo 的证书钉扎，Clash Meta 与 sing-box 都有对应写法），客户端只信这张证书，比 `skip-cert-verify` 安全得多。这属于 B 类：节点端、面板 schema、订阅渲染联动。
- **自签证书要稳**：私钥与证书落盘持久化，有效期取长（例如 10 年）、到期前自动重生；重生会换指纹，客户端要更新订阅才能继续连，所以不能频繁重生。节点换 IP 或名字时才重生。
- **DNS 验证（ACME DNS-01）按需**：面板里单独开启或切换才生效，缺省不用；所以节点缺省构建不需要带 21 家托管商 SDK。开启时用「DNS 挑战中转」（面板代写 TXT 记录），这样开关只在面板上，节点不用换二进制，也不用下发托管商凭据。这使第 3 步的体积瘦身更顺：缺省构建直接是瘦身版，DNS 验证靠面板中转，不再有「完整版」与「瘦身版」两个制品。
- 现有 `cert_mode`（acme、file）加一项 `self`，成为新建节点的缺省；存量节点不动。
 -bench . -benchtime 300ms -benchmem ./kernel ./core/...`）

只能和**同一台机器**上改前改后的数字比，不是现网绝对值。

| 项 | 数字 |
|---|---|
| Shadowsocks 流写 / 读 32KB | 3.66 µs（8.9 GB/s）/ 4.55 µs（7.2 GB/s），每次 3、6 次分配 |
| VMess AEAD 流写 / 读 32KB | 3.60 µs（9.1 GB/s）/ 6.30 µs（5.2 GB/s），读每次约 6 KB、14 次分配 |
| Trojan 5000 用户查表 | 15.0 ns，0 分配 |
| VMess 5000 用户认证 | 138 µs / 次握手 |
| Shadowsocks 握手，5000 用户 | 稳定来源 2.2 µs；陌生来源 1.9 ms（扫描 5000 个用户，3.2 MB 分配）；4 路并行 0.69 ms |
| SS2022 UDP 快路径 | 2.1 µs，104 B、4 次分配；仅解包 133 ns、编码 129 ns，0 分配 |
| 来源防御：好来源握手 / 新来源 / 记一次失败 | 200 ns 0 分配 / 199 ns 1 次分配 / 824 ns |
| VMess authID 重放，1 万条 | 分桶 274 ns，对照旧的整表扫描 80.8 µs |

发现的问题：`BenchmarkShadowsocksHandshake` 的 `stable-ip` 子项在迭代次数大时失败（`shadowsocks salt replayed`，`shadowsocks_handshake_bench_test.go:118`）：基准里预生成的 salt 数不够，迭代超过后就重复、被防重放挡下，是基准自己的缺陷，不是数据面的 bug。后面改性能时顺手修。

**性能闸门**（`pdnd/tests/perf/gate`，同机 A/B、先量噪声）需要一台独占的测试机（systemd、root、命名空间；见 `gate/README.md`），本机没配（`ops-local` 里没有 `nodegate/gate.env`），所以现在没有端到端的吞吐、握手率与内存基线。要做性能优化（第 5 步）之前，需要你指定一台测试机，我再跑一遍 A/A 量噪声并记下数字。生产机不拿来跑闸门。

重测命令：`go build -trimpath -ldflags="-s -w" -o pdnd .`（加 `-tags slim` 得瘦身版）；段大小用 `readelf -S -W`。`go tool nm -size` 的 `crypto/internal/fips140/drbg.memory` 33 MB 在 `.noptrbss`，不占文件体积，别被它带偏。

体积构成的判断：`.gopclntab` 占 35%，说明代码量本身（依赖）是主因，不是数据；去依赖比任何链接器参数都有效。UPX 不用（压缩后内存与启动更差、杀软误报）。

## 协议参数缺口（对照 mihomo 官方文档与我们的 schema / 下发 / 节点端）

mihomo 文档来源：wiki.metacubex.one 的 proxies 各页。分两类：

- **A 类：纯客户端参数**，只改面板订阅渲染与后台表单，节点端不动。
- **B 类：服务端也要支持**，节点端、面板 schema、订阅一起做。

| 协议 | mihomo 有、我们缺的 | 类 |
|---|---|---|
| VLESS | `encryption`（mlkem768x25519plus 后量子）| B |
| | `packet-encoding: xudp`（节点端已有 XUDP）、完整 `xhttp-opts`、`smux`、证书钉扎 `fingerprint`、`name-cert-verify` | A（xudp 先核对节点端口径） |
| Hysteria2 | 端口跳跃 `ports` + `hop-interval`（服务端要多端口监听或 DNAT） | B |
| | `obfs: gecko` + `obfs-min/max-packet-size` | B |
| | `bbr-profile`（standard/conservative/aggressive）、`up/down`、窗口参数、`alpn` | A |
| TUIC | `heartbeat-interval`、`reduce-rtt`、`udp-relay-mode`、`congestion-controller`、`bbr-profile`、`max-udp-relay-packet-size`、`fast-open`、`max-open-streams`、`request-timeout`、`disable-sni` | 大多 A，udp-relay-mode 等要核对服务端 |
| AnyTLS | `idle-session-check-interval`、`idle-session-timeout`、`min-idle-session`、`client-fingerprint`；mihomo 的 AnyTLS 没有 REALITY（已按此跳过） | A |
| **mieru** | 节点端写死 `trafficpattern.NewConfig(nil)`（缺省流量形态）、单端口绑定（`core/mieru/mieru.go`）；schema 只有 `transport`。mihomo 有：`port-range`（端口段）、`multiplexing`（OFF/LOW/MIDDLE/HIGH）、`handshake-mode`（STANDARD/NO_WAIT 即 0-RTT）、`traffic-pattern`（base64，服务端与客户端要一致） | `multiplexing`、`handshake-mode` 是 A；`port-range`、`traffic-pattern` 是 B |
| **naive** | 节点端只有 HTTPS CONNECT（HTTP/2）+ 回落；schema 只有 tls、证书、fallback。mihomo **没有 naive 出站**，Clash Meta 用户拿不到这类节点。sing-box 1.13 的 naive 出站有：`quic`、`quic_congestion_control`（bbr/bbr2/cubic/reno）、`extra_headers`、`insecure_concurrency`、`stream_receive_window`、`quic_session_receive_window`、`udp_over_tcp`；TLS 只认 `server_name`、`certificate`、`ech` | 客户端参数 A；`quic`（HTTP/3 naive）要节点端支持 B；对 mihomo 用户要给出替代协议（AnyTLS 等） |
| 通用 | `tfo`、`mptcp`、`ip-version`、`dialer-proxy`、`interface-name`、`routing-mark`、`smux` | A |
| **juicity** | 节点端已实现（`kernel/juicity*.go`，TCP 与 UDP 转发），schema 只有证书与 `congestion_control`。**mihomo 文档的协议列表里没有 juicity，sing-box 也没有**，订阅里 Clash Meta 与 sing-box 都只能跳过（现状已是），只剩 `juicity://` 分享链接与官方客户端。上游服务端有、我们没有的：`disable_outbound_udp443`（上游推荐开，挡掉 QUIC 对 CPU 与内存的消耗）、`fwmark`、`send_through`、`dialer_link`（出站走上游代理，我们路由里已有出站概念）。链接参数 `sni`、`allow_insecure`、`pinned_certchain_sha256`（证书链 SHA-256 钉扎，与自签加指纹钉扎的方案对口）我们没有下发 | 服务端参数 B；链接参数 A；要不要继续投入看有没有用户在用官方客户端 |
| Shadowsocks、Trojan、VMess、socks、http、shadowtls | 还没逐页读 mihomo / sing-box / Xray 对应文档 | 待补 |

**mihomo 文档列出、我们节点端没有的协议**（2026-11-03 读 wiki.metacubex.one 的 proxies 目录）：Sudoku、MASQUE、TrustTunnel、ShadowQUIC、Snell、WireGuard、ShadowsocksR、Hysteria（v1）等。我们服务的协议里 mihomo 没有的是 naive、juicity。主要客户端是 mihomo 系，所以这批协议里哪些值得做（候选：Sudoku、MASQUE、ShadowQUIC），在第 2 步之后单独评估，不在这一轮。

还要读的文档（逐协议核对，补全这张表）：mihomo 的 vmess、trojan、ss、transport、tls、smux、common 页；sing-box 与 Xray 的对应协议；Xboard node 的协议参数；各原生协议自己的文档（mieru、naive、hysteria2、tuic、anytls、REALITY）。

## 模块化方案

目标：增删改一个协议不影响底层，底层优化不影响协议；节点端、面板、订阅渲染共用一份协议定义。

- 每个协议一个目录，里面一份**协议描述**（与语言无关的数据，JSON 或 YAML，用 embed 读入）：名字、传输与安全能力、参数表（键、类型、枚举、提示、是否敏感、服务端参数还是客户端参数、适用的订阅格式与映射到的键名）。放进已经共用的 `nodeapi` 模块。
- 简单的字段映射用数据表达；复杂的推导（例如 REALITY 与 h2、SS2022 密码）留在各协议目录里的代码里，作为纯函数。
- 描述文件同时附一组**一致性向量**（给定节点配置，期望的 mihomo、sing-box 等输出），Go 版与以后的 Rust 版共用同一批向量。
- 底层只暴露稳定接口：数据面拨号与监听（`DataPlane`）、认证与用户表、计量、限速、在线设备、防御钩子。协议只依赖这些，用 depguard 钉住，反向也不许。
- 能力矩阵、面板 schema、下发名单、订阅渲染都从描述生成或读取，`check_native_panel_parity.py` 这类防漂移脚本随之删除（不留双轨）。
- 迁移按协议渐进：socks、http → trojan、shadowsocks → vless、vmess、anytls → hysteria2、tuic、juicity、mieru、naive、shadowtls；REALITY 与 QUIC 类最后。每一步都靠现有的互通测试门与 6.5 万行测试兜底。

## 阶段

1. **基线**：本文的数字入库；二进制体积预算（CI 里超预算报红）；用 `pdnd/tests/perf` 性能闸门记下当前数据，pprof 看 inuse 与分配，再决定性能优化项。不动功能。
2. **协议单一事实源与参数补全**：先建协议描述与向量，迁一两个协议验证；然后补 A 类纯订阅参数（hy2 的 `bbr-profile`、TUIC 与 AnyTLS 的客户端参数、通用 `tfo` 等），再补 B 类（mieru、hy2 端口跳跃、VLESS `encryption` 等，节点端与面板一起）。
3. **体积瘦身**：DNS 挑战中转（面板代写 TXT 记录，节点不再带 21 家 SDK 与托管商凭据，私钥仍只在节点）；合并两份 quic-go fork；清间接依赖。
4. **`kernel` 按协议拆目录**。
5. **性能与调度**：按基线数据优化；调度（节点上报负载、面板按负载权重与故障转移）等用户给出具体效果再设计。

## Rust 版本（以后）

Go 版打磨好之后，单独开发 Rust 版节点端与面板。先做一个只覆盖一个协议的小实验，用同一批一致性向量与互通测试对比，再决定范围。判断条件：大量机器小于 256 MB 内存，或实测 GC 抖动影响吞吐。Go 版的 slim 构建 32 MB、常驻约 28 MB，在 512 MB 机器上没有压力。

## 证书：自签为缺省，DNS 验证按需开启（用户 2026-11-03 定）

现状：新建节点缺省是自动申请（Let's Encrypt，HTTP-01）；没有节点自签的模式，只有「自动申请」与「手填路径」两种，自签证书只能手填、再在订阅里打开 `allow_insecure`（客户端跳过校验）。

要改成：

- **缺省是自签**：节点自己生成并保存自签证书，全程自动，用户什么都不填。
- **订阅里用证书钉扎代替跳过校验**：节点把证书指纹（SHA-256）经心跳或配置回报给面板，面板写进订阅的 `fingerprint`（mihomo 的证书钉扎，Clash Meta 与 sing-box 都有对应写法），客户端只信这张证书，比 `skip-cert-verify` 安全得多。这属于 B 类：节点端、面板 schema、订阅渲染联动。
- **自签证书要稳**：私钥与证书落盘持久化，有效期取长（例如 10 年）、到期前自动重生；重生会换指纹，客户端要更新订阅才能继续连，所以不能频繁重生。节点换 IP 或名字时才重生。
- **DNS 验证（ACME DNS-01）按需**：面板里单独开启或切换才生效，缺省不用；所以节点缺省构建不需要带 21 家托管商 SDK。开启时用「DNS 挑战中转」（面板代写 TXT 记录），这样开关只在面板上，节点不用换二进制，也不用下发托管商凭据。这使第 3 步的体积瘦身更顺：缺省构建直接是瘦身版，DNS 验证靠面板中转，不再有「完整版」与「瘦身版」两个制品。
- 现有 `cert_mode`（acme、file）加一项 `self`，成为新建节点的缺省；存量节点不动。

## 一次性执行计划（2026-11-03，用户定：开发分步落实，验证整批一次做）

规矩：每批先全部写完，再统一验证一次（单测、对齐门、真 mihomo 与 sing-box 校验、必要时一台测试机互通），中途不为单步反复跑测试；一批一次发布，批与批之间各自可回滚。已完成：步骤 1 基线与体积预算，步骤 2 第一片（8 个 `client_*` 订阅参数，4dc0750b）。

### 批 1：自签证书加指纹固定，并补齐订阅参数（订阅用户能感知）
决定（理由：不用改 gRPC 协议和心跳，面板生成时就知道指纹，订阅立刻能写；复用已有的 Sealer 封存）：**由面板生成自签证书**，私钥封存入库，随配置文档内联下发给节点。
1. 迁移 `node_self_certs`（节点 id 主键、证书 PEM、封存私钥、SHA-256 指纹、到期时间；有 Down）。属 node 模块。
2. node service：保存节点且 `cert_mode=self` 时生成 ECDSA P-256 证书（有效期 10 年，主体取节点地址，地址变了才重生）；批量读指纹给线路装载。
3. protocol：`cert_mode` 加 `self` 并设为新建缺省（存量节点不动）；校验 self 不带路径与 DNS 凭据；`client_*` 之外订阅不再需要 `allow_insecure`。
4. 配置文档：self 时下发 `cert_pem` / `key_pem`（经 mTLS，与 REALITY 私钥同级）；pdnd 的 core、kernel 加载内联 PEM（`CertModeSelf`），所有带证书的协议都走同一个取证函数。
5. 订阅：线路 Config 带 `cert_fingerprint`；Clash Meta 写 `fingerprint`，sing-box 写证书公钥钉扎；有指纹就不再输出跳过校验。
6. 同批补订阅参数：sing-box 的 `client_*` 对应字段（tuic、anytls），mieru 的 `port-range` 与 `traffic-pattern` 里只含客户端部分的先不做（要节点同动，进批 3 评估）。
终止条件：新建 hy2、tuic、anytls、trojan 节点缺省自签，mihomo 真连通过；存量 acme/file 节点输出不变（黄金文件不变）。

### 批 2：二进制瘦身
1. DNS 挑战中转：面板代写 TXT，节点只带私钥与 ACME 流程，去掉 21 家托管商 SDK（要加 gRPC 消息，旧节点兼容）。
2. 缺省构建就是瘦身版，不再有两个制品；合并两份 quic-go fork；清间接依赖。
终止条件：缺省构建体积 ≤ 现瘦身版 33.2 MB，且 DNS-01 靠面板中转仍能签发；超过预算 CI 报红（已有）。

### 批 3：协议模块化
1. 协议描述（语言无关数据）进 `nodeapi`，附一致性向量；schema、能力矩阵、订阅映射从它读取，对齐脚本删除。
2. `pdnd/kernel` 按协议拆目录，depguard 钉住「协议只依赖数据面接口」。顺序：socks、http → trojan、shadowsocks → vless、vmess、anytls → hy2、tuic、juicity、mieru、naive、shadowtls。
3. 需要节点同动的参数一并在这里做：hy2 端口跳跃、mieru `port-range` / `traffic-pattern`、VLESS `encryption`、naive `quic`、juicity 选项。
终止条件：零行为变化——全部既有测试与互通门不变；每个协议目录自成一体。

### 批 4：性能与调度（需要你提供两样才能开工）
- 一台专用测试机（端到端性能闸门）；调度的具体效果（按什么指标、要什么行为）。
- 没有这两样之前只做 pprof 能直接看出的前三项热点，不做调度设计。终止条件：每项优化有改前改后数字，没有退化。

### 不在本轮
Rust 版（等 Go 版打磨完）、Hiddify 等其他客户端适配、规则集入库。

### 执行记录（2026-11-03）
- 批 1 完成（ba7cda56）：自签证书加指纹钉扎、`client_*` 订阅参数补 sing-box。
- 批 2 完成（da6419ca），**偏离原计划**：线上查到没有节点用 DNS-01，所以不做面板中转，直接删带云 SDK 的五家托管商，只留一种构建；二进制 46,993,570 → 32,161,954 字节。合并两份 quic-go fork 没做（apernet 供 hysteria2、sagernet 供 tuic，API 不兼容，收益约 1 MB）。
- 批 3 勘察（未动手）：`pdnd/kernel` 是一个包，109 个源文件、约 6.4 万行（含测试），协议文件与共用底层（accept_loop、connerror、defense_*、xhttp、grpc、h2、reality）互相直接用未导出符号；适配器注册表（`AdapterRegistry`）已经存在，协议已经是按名字注册的适配器。拆目录要先把共用底层抽成导出接口，再逐协议迁移，每一步都要过互通测试门（多数要 build tag 与外部客户端），不是一次改完能放心的量级。建议拆成：先抽共用底层接口（一批），再按“socks、http → trojan、shadowsocks → …”逐个协议迁（每个协议一批），协议描述数据化放最后。
- 批 3a 完成（2026-11-03，零行为改动）：UDP 转发热路径文件 `hysteria2_udp*` 改名 `datagram_*`（hy2 与 TUIC 共用）；共用声明搬出协议文件到 `adapter_registry.go`、`proxy_dest.go`、`quic_common.go`、`raw_config.go`、`xhttp_packet_conn.go`。协议文件之间的直接依赖基本清除，剩下 shadowtls→shadowsocks、xhttp→vless 两处都只是适配器类型。`pdnd` 全量 `go test` 通过；死代码检查本机离线跑不了（deadcode 工具未缓存），留给 CI。下一步 3b：把共用底层抽成导出接口再逐协议迁。
- 批 3b 第一步完成（2026-11-03，零行为改动，路线按用户选的“类型别名渐进拆包”）：新建 `pdnd/kernel/base`，放适配器契约类型和连接错误的分类/脱敏/对端地址纯函数（导出，kernel 包内 40 个文件改用 `base.X`，契约类型在 kernel 里用别名保持原名）。`go vet` 在 interop、interop_external、interop_mihomo、race、darwin 下干净；`pdnd` 全量 `go test` 通过。下一步：防御（defense_*、source_guard）与 user_sessions 搬到 base 之上，传输（xhttp、grpc、h2、mkcp、reality）再下一批，最后协议逐个迁。
- 批 3b 第二步完成（2026-11-03，零行为改动）：防御层评估后**留在 kernel 包**（用户选）——依赖图显示它不依赖任何协议或传输，搬独立包要连带改二十多个读写守卫内部状态的集成测试。改为加分层守卫 `kernel/layering_test.go`（底座←传输←协议，同包文件之间的方向由测试钉住）；顺带理顺的几处：vless 的 XHTTP 方法搬到 `vless_xhttp.go`，`proxy_dest.go` 改名 `dest_addr.go`，`proxyUser` 搬到 `user_password.go`，两个 CloseWrite 方法回到各自类型的文件。下一步：传输（xhttp、grpc、h2、mkcp、reality）逐个抽成 base 之上的包，再逐协议迁出。
- 批 3b 第三步（2026-11-03，零行为改动）：mKCP 传输拆成 `kernel/transport/mkcp` 包，配置取值小工具搬进 `kernel/base`。其余传输暂留 kernel：h2 与 grpc 的测试共用同一个 h2c 测试客户端，xhttp 与 reality 互相引用，需要成对拆；它们的方向已由分层守卫管着。
- 批 3b 第四步（2026-11-03，零行为改动）：h2 与 gRPC gun 拆成 `kernel/transport/httpstream`（只出 `http.Handler`，托管在内核的 `http_serve.go`），host 匹配、帧缓冲池搬进 `kernel/base`。传输还剩 xhttp 与 reality 要成对拆。
- 批 3b 第五步（2026-11-03，零行为改动）：reality 与 xhttp 拆成 `kernel/transport/reality`、`kernel/transport/xhttp`。reality 通过 `Host` 接口向内核要来源防御（握手名额、拖延）、回落转发、ClientHello 观测和接客循环，内核侧实现与别名在 `transport_glue.go`；xhttp 只出 `http.Handler`，托管在 `http_serve.go` 的 `serveXHTTP`。测试按需要分布：纯传输测试搬进包里（reality 的握手 Close 用例带一个无防御的测试宿主），用真协议入站当 harness 的留在 kernel（xhttp 内存封顶等，经 `PacketBroker.Stats()` 读账目，登记在 `.deadcode-ignore`）。传输只剩 websocket、httpupgrade 两个小文件还在 kernel 包内。
- 批 3 收尾（2026-11-03，零行为改动）：按用户选择，协议留在 kernel 包内（不物理拆），转做协议描述数据化——`nodeapi/protocols/protocols.json` 成为协议名单、能力矩阵、DNS 托管商的单一事实源，pdnd 与面板都读它，`check_native_panel_parity.py` 与对应 CI 作业删除。一致性向量（订阅输出）留作单独一批；账本见 DEV-LEDGER V-63。
- 批 3 追加（2026-11-03）：订阅渲染一致性向量搬到 `nodeapi/vectors/subscription`（README 写明格式），面板测试读它；Rust 版以后读同一批。
- 批 4 pprof 第一轮（2026-11-04，只取样，没改代码）：加了 `pdnd/kernel/profile_load_test.go`（`-tags profile`，不进默认套件）：真 Trojan 与 VLESS 入站、回环、上游回声，bulk（4 条长连接灌 64KB 块）与 churn（32 并发短连接）两种。本机 WSL（i7-13700K，24 线程）数字：Trojan bulk 2811 MB/s、churn 16014 连接/秒；VLESS bulk 2632 MB/s、churn 15836 连接/秒。**CPU 的 91% 在系统调用里**（回环的 read/write/connect），节点自己的 Go 代码扣掉系统调用后只剩调度（futex、findRunnable，约 6%）和零星分配；转发路径上能看到的 Go 侧开销只有：每条连接约 8 次可省的小分配（`core.copyRaw` 里 `bp/n/readErr/readCB` 四个变量因传给 `RawConn.Read` 逃逸到堆，每方向 4 次；`newRelayState` 与 `Relay` 的 channel/goroutine），换算不到 CPU 的 1%。基准里值得记下的是经典 Shadowsocks 的**新来源握手随用户数线性增长**：aes-128-gcm 100 用户 33 µs、1000 用户 344 µs、5000 用户 1.88 ms（每次握手分配 3.3 MB、5143 次，主要是每个用户一次 `aes.New`），已有的稳定来源缓存与活跃子集（5000 用户 180 µs）只在老来源上生效；VMess AEAD 认证 5000 用户 199 µs；Trojan 查表 16 ns。结论：回环上没有「前三热点」，终止条件（Go 代码里单项 ≥5% 的 CPU）未触发，**不做优化**；真正要看的是带 TLS/REALITY 的端到端和公网链路，需要专用测试机的闸门数据。另记一条已有基准的缺陷：`BenchmarkShadowsocksHandshake/*/stable-ip` 在 b.N 到百万级时会因共享 Bloom 的 1e-6 误报命中而 `salt replayed` 失败（与本批改动无关，100x 能过）。
- 批 4 SS 握手评估（2026-11-04，不改代码）：目标原定为 aes-128-gcm、5000 用户、新来源握手 ≥30% 更快且分配少一半。对 `BenchmarkShadowsocksHandshake/aes-128-gcm/users=5000/cold-ip`（1.66–1.79 ms，3.1 MB、约 4900 次分配/次，三次取样）取样，CPU 分布：HKDF-SHA1 派生子密钥约 32%（每个候选用户 6 次 SHA-1 压缩，已用 SHA-NI 与预计算的 salt 侧状态，剩下的 `digest.Sum/Write` 开销在标准库里）、`aes.NewCipher` + `cipher.NewGCM` 约 20%、GC 约 22–25%（每个候选约 660 B 分配，来自 AES 轮密钥与 GCM 表，标准库没有重设密钥的接口，无法复用）、其余是遍历用户与试解密。要再快 30% 只剩自己写 GCM 校验（GHASH）这条路：这是自研密码学，违反「安全不让步、不自研」，不做；并行试解密只降延迟、不降 CPU，而泛洪的代价在 CPU。已有的稳定来源缓存、活跃子集（5000 用户 180 µs）、来源防御的握手并发限制，已经覆盖真实场景。**结论：终止条件在不自研密码学的前提下不可达，不优化。**
- 批 4 pprof 第二轮（2026-11-05，用户定「用本地 Linux 测试，本地性能够」，不再等专用测试机；本机 WSL2，i7-13700K 24 线程、31 GB、内核 6.18，只测回环，测不了公网链路）：`profile_load_test.go` 加了带 TLS 的 Trojan（自签证书，`tls=true`；原生 VLESS 不接受纯 `tls` 安全层，只收 REALITY，所以没加）。数字：Trojan 明文 bulk 3079 MB/s、churn 16232 连接/秒；VLESS 明文 2979 MB/s、16623 连接/秒；**Trojan+TLS bulk 2336 MB/s、churn 14014 连接/秒**（TLS 比明文 bulk 低约 24%、churn 低约 14%）。CPU 分布（含同进程客户端）：系统调用 74.3%（回环的 connect/read/write），TLS 握手与加解密合计约 5%（x25519 + ML-KEM 混合密钥交换约 4%、AES-GCM 约 1.7%、P-256 签名 <1%），调度（futex、findRunnable）约 9%，节点自己的 Go 代码没有单项到 5%。**结论：终止条件（Go 代码里单项 ≥5% 的 CPU）仍未触发，不做优化。** 没测：REALITY / hy2 / tuic 的端到端（需要真客户端与公网链路，回环测不出路由与丢包），调度（用户没给具体效果与指标）。
