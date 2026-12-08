---
globs:
  - "pdnd/kernel/datagram_udp.go"
  - "pdnd/kernel/udp_domain_family_test.go"
  - "pdnd/kernel/uot_*.go"
  - "pdnd/kernel/stream_uot.go"
  - "pdnd/kernel/ss_uot_test.go"
  - "pdnd/outbound/direct*.go"
---

# NativeCore 数据面：UDP 目标的解析与 UDP over TCP

`pdnd-kernel.md` 的子领域（总则与其余子领域的索引在那份）。

## UDP 域名目标的解析（`resolveUDPAddr`）

- 所有 UDP 路径的域名目标都经 `resolveUDPAddr(ctx, upstream, destination)`：hy2、TUIC、Juicity、VLESS、Trojan、Shadowsocks（经典与 2022）、UoT、SOCKS5 UDP ASSOCIATE、VMess UDP 与 VMess mux（XUDP）。例外是 Mieru：`core/mieru/mieru.go` 的 UDP 还自己调 `net.DefaultResolver.LookupNetIP(ctx, "udp", …)`（网络名不对，域名目标一直解析失败），而且先解析后分流、meta 不带域名（已知缺陷，待修）。必须传这个包要走的上游 socket，不传 nil，也不在别处另调 `net.ResolveUDPAddr`（它总是先 IPv4、不看出站策略）。SOCKS5 先分流、再解析：被拦的目标不先去查一次 DNS（守卫 `TestSOCKSUDPBlockedDomainNotResolved`：假 DNS 接管 `net.DefaultResolver`，按域名拦截的包一次都不问）。总带宽的 `bandwidthPacketConn` 先剥掉再看（它只限速，不改上游是哪一种）。按需嗅探的 `sniffPacketConn` 在最外：定下来了换成它的真上游再看；还在嗅探时出站没选，域名原样（`M.Socksaddr`）交给包装，包装建好上游后在 connect 的 goroutine 里按选中的出站解析排队的包，并缓存一份（TTL 同 hy2）；定下来以后调用方缓存着的原样域名照样写进来，命中缓存直接发，没命中另起 goroutine 解析后发这一包（同一时刻只解一个，期间别的包丢，同 SS 读循环），不让调用方等 DNS。hy2 / TUIC 上行换成真上游时一并重建 `hy2UDPResolver`，不然缓存着的原样域名直接写进裸 socket（invalid argument，上行收尾）。单元守卫 `TestSniffPacketConnResolvesDomainAfterSettled`（定下来后缓存没命中的域名照样解析后发出；定下来后 `resolveUDPAddr` 返回按真上游解析出的地址，不再把域名交给包装）。`resolveUDPAddr` 只认得这两种内核包装，在租约外面再套别的包装要在那里一并剥掉，否则中转退回本机解析、直连不再按策略挑族。上游分三种：
  - 直连出站的租约（`outbound.DomainResolverProvider` 交出非 nil 的 `Direct`）：按它的 `domain_strategy` 解析（`Direct.ResolveDomain`，与它的 TCP 同口径：only 系只留那一族，prefer 系稳定排序），分流为这个名字解析过时不再解析、用分流判过的地址（`outbound.Routed`，见 `pdnd-kernel-route.md`「分流规则匹配」），再挑本机 socket 发得出去的第一个（`pickUDPAddrFor`：只绑了 IPv4 的 socket 只挑 IPv4，绑在具体 IPv6 地址上的（IPv6 的 `send_through`）只挑 IPv6，[::] 当双栈），交 `*net.UDPAddr`。
  - 中转出站的租约（交出 nil：SS、SOCKS5、hy3、Fless、Fraw 这些，目标由远端去解析、去发）：域名原样交给远端（交带 Fqdn 的 `M.Socksaddr`），与 TCP 把域名交给中转同一个口径。本机不解析：只有远端解析得了的域名（内网域名、远端的 hosts、两地 DNS 结果不同）否则发不出去或发错目标。批量发包只走直连的 IPv4 `*net.UDPAddr`（`hy2BatchWriter.add`），中转的域名目标逐包 `WriteTo`。
  - 不经出站租约的裸 socket（只有测试替身）：ctx 里有分流结果就取它的 `Use` 的第一个，否则系统解析取第一个（守卫 `TestResolveUDPAddrBareSocketUsesRouted`）。
- 直连出站给目标建 socket（`Direct.ListenPacket`）：IPv4 字面量、ipv4_only 与「prefer_ipv4 且有 A 记录」绑 udp4（hy2 的上行批量只走 IPv4 socket）；IPv6 字面量、prefer_ipv4 下只有 AAAA 的域名、prefer_ipv6、ipv6_only 绑双栈 "udp"。IPv6 字面量不绑 "udp6"：它设 IPV6_V6ONLY，会话首包发往 IPv6 字面量、后面再发往有 A 记录的域名时，prefer_ipv4、ipv4_only 挑到的 IPv4 报 network is unreachable。建 socket 时的解析走带缓存的解析器，随后挑地址时命中同一条缓存；prefer_ipv4 下这次解析失败照样绑 udp4，之后同一会话里只有 AAAA 记录的域名挑不到地址（报错丢包）。hy2、TUIC 一个会话共用一个上游，族由首包定：首包是 IPv4 地址时，后面发往域名的包只挑 IPv4。
- 守卫 `udp_domain_family_test.go`：`TestResolveUDPAddrFollowsDomainStrategy`（真实 `outbound.Set` 与 `Direct`、假解析器，四种策略 × 两族记录，另有首包 IPv4、首包 IPv6 字面量的上游，每格真的 WriteTo 一次，再套总带宽包装跑一遍）、`TestResolveUDPAddrRelayKeepsDomain`（真实 SS 出站经租约，目标是本机解析不了的域名，假服务端回送密文，出站解出的目标仍是域名；也套总带宽跑一遍）、`TestUDPDomainFollowsDomainStrategy`（真实 NativeCore 与 hy2、TUIC、SOCKS5、VMess、VMess XUDP、Trojan、VLESS、SS、Juicity 客户端发往 localhost，回显报来源族；任一处改成传 nil，prefer_ipv4、ipv4_only 两格变红；每格另加一条拦 QUIC 的 `app_protocol` 规则再跑一遍，让上游是嗅探包装，第二包等定下来后只发一次，守的是嗅探期间与定下来后的两段解析；`TestResolveUDPAddrRelayKeepsDomain` 也套嗅探包装跑一遍）。

## UDP over TCP（`uot_serve.go`）

- AnyTLS 子流与 Shadowsocks（经典、2022）TCP 连接请求 sing UoT 魔术地址（v2 `sp.v2.udp-over-tcp.arpa`、v1 `sp.udp-over-tcp.arpa`）时，共用 `serveUOT` 桥到按包路由的 UDP（`uot_bridge.go`）；Fless / Fraw 的 UDP 子流（`relayStreamUOT`）读完自己的请求头后走同一个 `relayUOT`。流量按 UDP 负载记在这条连接的会话上，UDP 目标名额与 sing-mux 的 UDP 子流共用，限速用这个用户的桶，客户端关流即结束会话。Shadowsocks 的 TCP 请求头里魔术地址可带端口 0（sing、mihomo 都这么发），UDP 包里的目标照旧不许端口 0（`parseSSAddrOpt`）。Hello 声明 `ss_uot_v1`，面板据此决定订阅写不写客户端 UoT。
- 帧自己读，不用 sing 的 `uot.NewServerConn`：它先用 `net.ResolveUDPAddr` 把域名解析成 IP 再交出去，分流层拿不到域名（按域名拦截、按域名选出站都不生效）；域名解析失败时跳过还没读的长度与负载，整条流错帧断开；16 KiB 缓冲装不下的包让流悄悄结束。目标原样（保留 Fqdn）交给 `uotRoutedPacketConn`，Network 是 udp，先分流、再解析、再过私网拦截，与普通 TCP、UDP 一致；一帧整个读完才决定丢不丢，坏目标只丢这一个包；负载最长 65535。按 IP 写的规则（`ip_cidr`、`geoip`）对域名目标按需解析后再比，同 TCP（见 `pdnd-kernel-route.md`「分流规则匹配」）。解析域名同其余 UDP（见上一节「UDP 域名目标的解析」）。
- 期限与回收：v2 请求头最多等 `uotRequestTimeout`（10 秒，到点关连接）；上行空闲 `uotDeviceIdleTimeout`（60 秒）先让出在线设备（`streamDevice`，再有上行重新占，占不到关流），空闲 `uotIdleTimeout`（5 分钟）关整条流，同原生 SS UDP。关流时同时关 `uotRoutedPacketConn`：取消上行在等的用户限速令牌与域名解析、关掉各目标的上游，否则上行卡在等令牌时 `relayUOT` 等它等完才返回；收尾时发不出去的包不当丢包上报。让出设备前在 `streamDevice` 的锁里按 lastUp 再（`uotRelay.stillIdle`）查一次（上行先记 lastUp 再 `hold`），中间来了上行就不让，设备数满时正在用的流不会被别的地址挤掉。在线设备由调用方 enter 后建 `streamDevice`、defer `release`。
- 返回值：帧开头（一个字节都没读到）结束是正常收尾，返回 nil（Fraw 的承载流此时报 ErrUnexpectedEOF，同样算正常）；帧读到一半断开是 truncated，不认识的地址族是 protocol，请求头超时是 timeout，都交给 connErr；空闲回收与这边自己关连接不报。
- 守卫：`ss_uot_test.go`（经典 v1、v2，2022 v2，端口 0 边界）、`uot_route_test.go`（经真实 NativeCore：按域名拦截、按域名选出站、私网拦截、解析失败只丢一个包、v1 与 v2 及 v2 的 connect 模式、空闲先让设备再关流，AnyTLS、Shadowsocks 经典与 2022 各一遍）、`uot_serve_test.go`（坏帧、截断、16385 字节的包、请求头超时、等令牌时空闲照样收回 `TestServeUOTIdleWhileWaitingTokens`、Fless / Fraw 子流的 connect 模式与无目标拒绝 `TestRelayStreamUOTConnect`）、`TestStreamDeviceReleaseIdleRechecks`（让出设备前复查）、`TestUOTRelayStillIdle`（复查按 lastUp 现查，恒真即红）。
