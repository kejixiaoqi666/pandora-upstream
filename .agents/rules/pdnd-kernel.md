---
globs:
  - "pdnd/kernel/**"
  - "pdnd/core/mieru/**"
  - "pdnd/route/**"
  - "pdnd/sniff/**"
---

# NativeCore 数据面（pdnd/kernel）

协议以 Adapter 注册进 `AdapterRegistry`，只经 `DataPlane` 拨号与监听，流量在此按用户计量。增删协议另见 `pdnd/AGENTS.md`。

本文件只放各协议共用的小约定：转发空闲回收、连接失败观测链、在线设备、传输与订阅的对口、互操作测试门。其余按子领域拆在下面几份，改到对应代码时自动加载；要用到某一节而它没加载时，直接打开那份。

| 文件 | 管什么（原来这份里的哪几节） |
| --- | --- |
| `pdnd-kernel-accept.md` | 接客骨架（accept 循环、认证前名额、握手限时、HTTP 承载）、认证失败的回落、防重放 |
| `pdnd-kernel-conn-quota.md` | 按用户的连接数上限 |
| `pdnd-kernel-protocols.md` | 协议实现约定：UDP 中继解耦、fraw / fless、mux、流量计数器生命周期、sing-mux、XHTTP、Vision、VMess |
| `pdnd-kernel-shadowsocks.md` | 协议实现约定里的 Shadowsocks：分块、同端口 TCP+UDP、UDP 会话转发、SS2022 多用户 |
| `pdnd-kernel-quic-udp.md` | Hysteria2 / TUIC 的 UDP 收发效率（DATAGRAM、GSO、收包缓冲、冷热态、每用户 UDP 会话上限） |
| `pdnd-kernel-udp-dest.md` | UDP 域名目标的解析（`resolveUDPAddr`）、UDP over TCP |
| `pdnd-kernel-route.md` | 分流规则匹配（`pdnd/route`） |
| `pdnd-kernel-sniff.md` | 按需嗅探（应用层协议） |
| `pdnd-kernel-egress.md` | 节点总带宽、出站组与出站源 IP |

## 转发的空闲回收

- `core.Relay` 两个方向都没有数据超过 `runtime.connection_idle_seconds`（默认 1800 即 30 分钟，用户 10-08 定；与 Xray connIdle 同义但 Xray 默认 300；0 不回收）即断开，整段无数据的长连接（iperf3 的控制连接、不发保活的 SSH）也在此列。

## 连接失败观测链

- 适配器在失败点经 `connErrorReporter` 调 OnConnError；`reportAdapterConnError(Addr)` 统一跳过 `io.EOF`、`net.ErrClosed`、`context.Canceled`，不要在适配器里各自过滤。
- 日志里不落完整用户 IP 与凭据：`base.MaskRemoteAddr` 把对端截到 IPv4 /24、IPv6 /48（与面板 `middleware.ByIPPrefix` 同粒度；口径只有 `core.MaskIP` 一份，node 记规则包断路器拒收时也用它，守卫 `TestDefenseRulesBreakerLogMasksSourceIPs`），`sanitizeConnErrorReason` 抹掉 UUID、IP、域名、长 hex/base64 并截断。用户 UUID 就是口令，日志只记内部 ID（`core/mieru` 同此）。
- `connerror_log.go` 按 (入站, 协议, 阶段, 分类) 固定窗口限流，锁内只计数、日志写在锁外。
- 新增协议要在 `connerror_hook_test.go` 或 `connerror_hook_client_test.go`（真实 QUIC / mieru 客户端）补至少一条失败路径真的到达 OnConnError。

## 在线设备与设备数限制

- 各适配器内嵌一份 `online_devices.go` 的 `onlineDevices`（零值可用），不要再各写 `map[用户]map[IP]struct{}`。按设备键记引用计数：同一设备多条连接只占一个名额，计数到 0 才离线；设备上限按不同设备数判。
- 设备键是 `core.DeviceKey`（用户 10-09 定）：IPv4 与 IPv4 映射地址按单个地址，IPv6 按 /64 网段（写成 `2001:db8:1:2::/64`）。OnlineIPs 上报的就是设备键；面板取哈希前再按同一口径归一（`panel/internal/module/usage/service/online.go` 的 `DeviceKey`），新旧节点混跑也不多算。两边各有一张用例表（pdnd `core/device_key_test.go` 与面板 `panel/internal/module/usage/service/online_test.go` 的 `TestDeviceKey`），不互相读，改口径要两边一起改。mieru 的 `core/counter.OnlineTracker` 也用它。
- 写法固定为 `if !a.online.enter(user, ip) { 拒绝 }` 紧跟 `defer a.online.leave(user, ip)`，异常退出也经 defer 撤销。新增协议要进接线用例：TCP 进 `online_devices_wiring_test.go`（同 IP 两条关一条仍在线、全关才离线、别的设备占满名额时被拒），有 UDP 路径的再进 `online_devices_wiring_udp_test.go`。
- 例外：mieru 用 `core/counter.OnlineTracker`（最后活跃时间 + 5 分钟 TTL，不按连接计数）；ShadowTLS 委托内层适配器。

## 传输与订阅的对口

- gRPC 的 gun Hunk 帧（`transport/httpstream/grpc.go`）与 Host / `:authority` 比较不比端口（`base/host_match.go` 的 `RequestHostMatches`）都要和订阅渲染保持同一口径：写法与守卫测试见 subscription-render 规则文件。改了这两处，跑 subscription-e2e skill 实连一遍。

## 互操作测试门

- 三个构建标签都不进默认套件：`interop`（外部 Xray 的 xhttp/mkcp、sing-anytls 客户端）、`interop_mihomo`（需 `MIHOMO_BIN` 与 `MIHOMO_SHA256`）、`interop_external`（sing-box / Juicity / Naive，各需钉住哈希的外部二进制，`*_BIN` + `*_SHA256`）。
- CI 只以非 race 方式跑 `interop` 里的 Xray（XHTTP、VMess、REALITY+Vision）与 AnyTLS 两组：外部客户端自带数据竞争，Xray 在 -race 下还会崩在自己的 checkptr 上，不能进 race 套件（原因见 `anytls_client_interop_test.go` 文件头）。新加 Xray interop 测试要同步 `pandora-native.yml` 的 `-run` 正则。
