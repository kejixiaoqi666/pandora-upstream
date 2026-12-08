---
globs:
  - "pdnd/node/status*.go"
  - "pdnd/node/report*.go"
  - "pdnd/node/reality_probe*.go"
  - "pdnd/node/certs*.go"
  - "pdnd/node/listen_group_test.go"
  - "pdnd/panel/heartbeat_metrics*.go"
  - "pdnd/panel/status*.go"
---

# 节点端与面板 · 心跳与运行状态

通道总述与分层在 `pdnd-node-panel.md`。

## 心跳与运行状态

- 心跳带 `HostMetrics`（整数口径：CPU 万分比、负载 ×100、字节）与每个节点的 `NodeRuntime`：RUNNING；DEGRADED（新配置装不上、旧配置在服务：`config_apply_failed` 或内核原因；靠缓存服务：`serving_cached_config`）；DOWN（入站没起来：`not_started` 或内核原因）。证书：`cert_pending`（acme 证书还没到：没在服务就 DOWN，旧配置在服务就 DEGRADED）、`cert_expired`（DEGRADED：在服务的证书过期了，继续服务、只如实上报，用户 10-20 定）。
- `NodeRuntime.cert`（`CertStatus`）：acme 节点报证书管理器的状态（标识符、到期、最近失败的原因码与详情、下次尝试），因 cert_pending 装不上时报新配置的标识符；file 节点报内核正在用的那张的到期时间：每拍问 `core.Core.InboundCertNotAfter(tag)`（`node/certs.go` 的 `fileCertNotAfter`），不另读文件。心跳和握手用同一个状态：问的时候到了检查间隔，内核先查一次文件（同握手），没有连接的空闲入站也按间隔换证书，两边不会分叉（自己读文件、和自己上次报的值比，会在「先放有效的、又换成过期的」时分叉任意久，守卫 `TestFileCertNotAfterFollowsKernel`、kernel 的 `TestFileCertKernelTimeline`）。不用证书的不带。
- 内核端口冲突原因 `port_in_use:<端口>/<tcp|udp>:<占用者节点 id 或 other>` 上报时拆成 `reason=port_in_use:<端口>/<L4>`与 `reason_node_id`（同一台服务器的节点才写得出 id：入站归属按服务器身份哈希登记）。
- `NodeRuntime.outbound_groups`：只对已起来的节点（`n.started`）每拍问 `core.Core.GroupHealth(tag)`，报每个出站组成员的上下线（按组、成员在配置里的顺序）；没起来、回滚也失败（`markInboundLost`）的节点不报，免得面板拿内核残留的状态当现状。守卫 `node/listen_group_test.go` 的 `TestHeartbeatCarriesGroupHealthOfStartedNodes`。
- 在线地址按 (节点, uid) 上报，设备键口径由内核保证（IPv4 按地址、IPv6 按 /64，`core.DeviceKey`）；一条消息至多 5000 条。
- REALITY 目标站自测（`node/reality_probe*.go`）拨的 dest 来自面板配置，只连公网、不连本机：拨号走 `core.DialPublic`，两道检查。预检是 `core.PublicDialControl`（`net.Dialer.ControlContext`），DNS 解析后、建连前检查（先去掉 IPv6 zone 再判：带 zone 的地址前缀匹配与 `IsUnspecified` 都不命中，`::%lo` 会连到本机；回环、私网、链路本地、CGNAT 共享地址等都拒；本机地址也拒，报 `ErrLocalTarget`：连过去就是本机，只听 0.0.0.0、只靠云安全组挡外网的服务都连得到）。本机地址是网卡上的地址（含节点自己的公网 IP）加上 Linux 本地路由表（table local）里 RTN_LOCAL 的前缀（AnyIP 整段，如 `local 198.51.100.0/24 dev lo`、`-6 local 2001:db8::/64 dev lo`，按前缀包含判断；`core/publicdial_linux.go` 经 netlink 读，其他系统只有网卡地址；策略路由表里的 local 路由不算；IPv6 的 local 路由放在 table local 以外时，包括写进 main 表、或放进被不带 fwmark 的策略规则选中的表，预检和连后核对都认不出，要管理员显式这么配，面板配置做不到），两样一起缓存 5 秒，刷新在锁外做（路由表要整份 dump，大表上一次上百毫秒），已有一份的拨号不等、先用旧的。查失败不改成拒绝：沿用上一份；还没有上一份、只是路由表读不到时先存网卡地址那份；失败不算刷新过、下次拨号再查，限频（每分钟一条）记 warn。连上后再兜底核对，只为缓存期内新加的地址与路由：本端是回环（`local … src 127.0.0.1`，或 IPv6 local 路由而别的网卡上没有全局地址时选了 `::1`）或本端 IP 等于对端 IP（IPv4 不带 src 的 local 路由）就带 RST（SO_LINGER 0）关掉、报 `ErrLocalTarget`。IPv6 按 RFC 6724 从网卡上已配的地址里选源地址，别的网卡上有全局地址时连后核对认不出，只能靠预检。云上 1:1 NAT 经网关绕回本机的连接两道都认不出（本端是内网地址、对端是公网地址），靠面板「dest 填公网站点」的规则。被拒按 `dial_failed` 报。面板下发、节点主动去连的新目标同样走它，不要只挂 `PublicDialControl`；用户代理流量的出站不走。守卫 `TestProbeRealityTargetOnlyDialsPublic`、`core/publicdial_test.go`（`TestPublicDialControlRejectsLocalInterfaceAddrs`、`TestDialNotSelfRejectsLoopbackOrSameIP`、`TestLocalRoutePrefixesReadsLocalTable`、`TestLocalAddrsFirstLoadKeepsInterfaceAddrsAndWarns`、`TestLocalAddrsRefreshDoesNotBlockDialers`；要 root、CI 跳过的 `TestPublicDialControlRejectsAddrOnRealInterface`、`TestDialPublicRejectsLocalRoutes`（A–D 四种 local 路由））。`PublicOrLoopbackDialControl` 不查本机。
- 数据面里认证不过的连接会被转发过去的目标同样不信任面板（与面板的校验同口径）：REALITY 的 dest（TCP 与 xhttp-h3 两路的缺省拨号器直接用 `core.DialPublic`，不留可改的包级变量）只连公网、不连本机；回落站点（`probeFallbackDialer`，TCP 透传与 HTTP 反代共用）和 ShadowTLS 握手站点（`shadowTLSDialer`：经数据面拨号看不到套接字，域名先解析、逐个核对，再按核对过的 IP 拨）只连公网或本机回环（`core.PublicOrLoopbackDialControl` / `IsPublicOrLoopbackAddr`）。测试里的 dest 在回环上：kernel 包内经不导出的 `testRealityDestDial`（`TestMain` 设）放开，`reality` 包的用例给 `Listen` 传 dial，进程内嵌入 NativeCore 的 subscription-e2e 工具经 `NativeCore.SetRealityDestDial`（落到 `AdapterHooks.RealityDestDial`；pandora-native 不调用，面板配置到不了）；守卫 `TestRealityDestDialsOnlyPublic`、`TestProbeFallbackDialsOnlyPublicOrLoopback`、`TestShadowTLSHandshakeDialsOnlyPublicOrLoopback`。
