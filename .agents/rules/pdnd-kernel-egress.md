---
globs:
  - "pdnd/kernel/node_bandwidth*.go"
  - "pdnd/kernel/outbound_group*.go"
  - "pdnd/kernel/send_through_test.go"
  - "pdnd/kernel/nativecore.go"
  - "pdnd/outbound/direct*.go"
  - "pdnd/outbound/send_through_test.go"
---

# NativeCore 数据面：节点总带宽与出站组

`pdnd-kernel.md` 的子领域（总则与其余子领域的索引在那份）。

## 节点总带宽（`node_bandwidth.go`）

- 配置文档顶层 `bandwidth_limit_mbps` 在 `routedDataPlane`（统一出口）上给这个入站拨出的上游 TCP 连接与 UDP 会话套一个共用令牌桶（`nodeBandwidth`），上下行合计；与按用户限速叠加。桶在装入站时建（`applyInbound`、回滚的 `restoreInbound` 各一处），热换分流不换桶；`closeNativeInbound` 先 `bw.close()` 叫醒所有在等令牌的读写。
- 桶容量是 50 ms 的量（至少 16 KiB），低速率下也不攒出秒级突发。任意时长 T 内放出的字节不超过 rate·T + 2·容量 + 一个最大 UDP 包。
- UDP 从不等令牌：SS 经典与 2022 的 UDP 上行在全入站共用的读循环里同步写（`shadowsocks_udp_uplink.go`），在那里睡会卡住所有人的 UDP（实测 UDP 也等令牌时，16 条 TCP 压满 8 Mbps，SS UDP 往返 p50 18 秒、SS2022 一个都回不来）。令牌不够时最多欠一个容量，再欠就丢包：丢掉的上行包 `WriteTo` 返回 0、不报错（与按用户限速丢包同口径；调用方按返回值记流量，丢的不计费），`ReadFrom` 丢掉接着收。
- TCP 一次取一块（step = 容量/4，上限 256 KiB），按到达顺序排队（`queue`，`bwTicket`）：只有队首按欠账算好的时长睡、醒来看余额，余额 ≥ 0 就整块扣下（可以扣成负数）、出队、叫醒下一个当队首；其余的只等「轮到自己」（`turn`），不睡定时器。所以 TCP 合计最多欠一个 step，与连接数无关；先来先得，最长等待是队里各块之和除以速率，一次写得多的不会被写得少的挤掉。队列空且余额 ≥ 0 时直接取、不排队。排队可被连接 `Close`、读写截止时间（含进行中改截止时间）、入站关闭打断，被打断的出队（不出队的话后面的永远轮不到）；每一轮先看连接或入站是否已关、截止时间是否已过，已终止就不取额度（入站关闭也在取之前查：只在等过一轮后才查的话，余额够时走快路径，入站关了照样交出 held、照样写出去）。
  - 对照「所有在等的连接按同一时长睡、一起醒、抢锁先扣」（每轮等于抽签）：8 Mbps、64 条各写 12,500 字节时单次写最长等 4.7–6.7 秒，1000 条连接唤醒开销 4.5 核；排队后 64 条最长等 0.80 秒、256 条 3.2 秒，与 x/time/rate 相同，1000 条 0.15 核。
  - 不用 x/time/rate：它的预约把 TCP 排到未来，UDP 只能跟着排（探针：16 条 TCP 排队时 UDP 最多等 50 ms 只收下 1/192 个包）或不排却仍按原定时间放行已排好的 TCP（超出上界），守不住「UDP 从不等、有 TCP 在等时拿一半」。
- 写先取后写，被打断时这一段没写出去也没扣。读先从底层读最多一个 step，再取额度；被打断时这次 `Read` 返回 0 和错误，读到的数据留在连接里（`held`，连同底层那次的错误），下次 `Read` 先取额度再按顺序交出（缓冲比 held 短时分几次交、每次前移），不丢不重复。连接关掉、入站关闭时 held 直接丢：没扣额度、没交给调用方，不计费；截止时间已过时不交出，撤掉截止时间后照常交。并发的 `Read` 由 `readMu` 串行（net.Conn 允许并发 Read），改截止时间、`Close` 不拿它，照样叫得醒在等额度的 Read。被打断时若照样交出读到的，反复设截止时间就能绕过上限（实测 32 条连接交出 1 MiB，上界约 20 KiB）。
- 有 TCP 在排队时，UDP 另受一个按 rate/2 回填的份额约束，单个用户灌 UDP 不能把整入站的 TCP 饿死。份额上下行共用：同一个用户把上行灌满时，回包也被份额挡掉大半（实测下行只剩约 0.01 Mbps），与拥塞丢包同语义，可以接受。
- 没配时 `limitTCP` / `limitUDP` 原样返回。包装故意不实现 `core.TransparentConn` 与 `RawUDPConn`：实现了 splice 和批量收发就会绕过桶。UDP 包装不实现 `DomainResolver()`：`resolveUDPAddr` 先剥掉它再看底下的租约。代价只落在配了上限的入站上：TCP 不 splice；hy2、TUIC 的上游不再是 `*net.UDPConn`，下行退回逐包 ReadFrom、没有 `udprecv` 的批量收包，每个 UDP 会话常驻一块 64 KiB 收包缓冲。实测（本机回环，200 个会话）：hy2 每会话堆 16 KiB → 79 KiB，TUIC 5 KiB → 35–68 KiB；单会话回显吞吐 hy2 约 710 → 720 Mbps（不变）、TUIC 约 645 → 555 Mbps（约 -15%）。
- `fless`、`fraw` 的严格白名单经 `base.IsConfigEnvelopeKey` 放行这个键（`TestStrictAdaptersAcceptPanelConfigEnvelope`）；旧节点端会整份拒收，所以面板对没声明 `bandwidth_limit_v1` 的服务器去掉这个键。
- 守卫：`TestNodeBandwidthSharedAcrossConnections`（经真实 `ApplyInbound` 的 Trojan，两条连接合计受限，配与不配两种）、`TestNodeBandwidthSurvivesRestore`（回滚恢复的入站照样限速）、`TestNodeBandwidthWaitInterrupted`、`TestNodeBandwidthDelInboundNotStuck`（等令牌能被打断）、`TestNodeBandwidthPacketConnNeverBlocks`、`TestNodeBandwidthSSUDPUnderTCPLoad`（经典与 2022：TCP 压满时 UDP 送达 ≥ 80%、p90 ≤ 200 ms、TCP 不超上限）、`TestNodeBandwidthSharedByTCPAndUDP`（TCP 与 UDP 同一个桶、TCP 不被饿死）、`TestNodeBandwidthCanceledReadsStayInBudget` 与 `TestNodeBandwidthCanceledReadDeliveredLater`（被打断的读不交出、下次按序交出）、`TestNodeBandwidthLargeWritesNotStarved`（大块写不被小块写挤掉）、`TestNodeBandwidthDroppedUDPNotBilled`（丢的 UDP 包不计流量，限与不限两组）、`node_bandwidth_wait_test.go`（按到达顺序取额度、队首在等时余额回到 0 新来的也不插队 `TestNodeBandwidthNoCutInWhenBalanceZero`、被打断的出队、每条连接反复读并被打断时总量不超上界、连接关闭、入站关闭、截止时间已过时不交出 held，入站关闭后不写，并发 Read）。`TestNodeBandwidthWaitInterrupted` 的桶欠着 1 秒，去掉任一处唤醒（改截止时间、`Close`、入站关闭）都会红。

## 出站组与出站源 IP（`outbound_group.go`、`outbound/direct.go`）

- 出站组 `type=group`：在成员（同一份分流里的普通出站或内建 direct，不含 block 与别的组）里选；`Build` 先建全部普通出站再建组，组的标签交给 `CompileStrict` 当合法目标。settings 是严格白名单 `members`（1–16）、`strategy`（fallback 按顺序 / hash 按用户号 rendezvous，成员变化只挪走落在变化成员上的用户）、`probe_url`（只 http，≤256 字符，主机是 IP 时只收 `core.IsPublicAddr`）、`probe_interval_s`（5–600，经 confnum）。取值与面板 `node/service/routing_group.go` 两边各写一份。
- 上下线**只看主动检查**：经成员发 GET 到检查地址，回 204 算成功；在线成员连续 3 次失败下线，下线后连续 2 次成功恢复。真实拨号失败只把这条连接换到下一个成员，并叫醒那个成员的检查（每个成员同时至多一个待办，两次叫醒至少隔 `groupKickGap`），失败的在线成员按 `groupRetryGap` 连查。不按拨号失败计数：否则任何用户反复连一个不通的目标就能把整组首选成员踢下线（守卫 `TestOutboundGroupBadTargetDoesNotDownMember`）。
- 检查是节点按面板配置自己发起的：direct 成员（含内建 direct）经 `Direct.DialTCPPublic` 拨，口径同 `core.DialPublic`（预检只连公网、不连本机，连上再核对，域名按解析出的每个 IP 拦），不看 `allow_private_destinations`（那是用户目标的开关），源 IP 照旧（`TestGroupProbeDirectIgnoresAllowPrivate`、`outbound/direct_public_test.go`）。代理成员把检查地址原样交给代理，探的是代理那一侧的网络，设计之内；`parseProbeURL` 拒非公网 IP 字面量与 `localhost`、`*.localhost`（不分大小写、去末尾点），与面板 `groupProbeURLOK`、前端 `groupSettingsError` 同口径。只有 204 算成功（别的 2xx 多半是被劫持的跳转页，`TestGroupProbeOnlyAccepts204`）。叫醒检查的最小间隔 `TestGroupProbeKickGap`，调用方取消不换成员 `TestGroupDialStopsOnCallerCancel`。组与同名普通出站整份拒（组排在前面时也拒）。
- `groupDial` 遇到调用方取消、`ErrPrivateDestination`、`ErrBlocked` 不换成员（换了就等于从代理成员绕过 direct 的私网保护，守卫 `TestOutboundGroupPrivateDestinationDoesNotFailOver`），`ErrUDPNotSupported` 不算故障。每个被引用的成员一个检查循环，`Runtime.Close` 先停检查再关出站（`TestRuntimeProbesLifecycle`）。入站的运行时所有权跟着热换走：`SetRouting` 在 `in.mu` 下把 `in.runtime`、`in.routing` 换成新一代，删入站、重建、停内核关的都是当前这一代，重建失败恢复旧入站时按热换后的分流重建（`TestHotRoutingRuntimeClosedWithInbound`、`TestHotRoutingKeptWhenRebuildRestores`；只换 plane 时热换上来的检查循环永远不停）。`NativeCore.GroupHealth(tag)` 读入站当前那一代运行时，退役或没有组返回 nil；`core.ScopedCore` 加前缀转发。
- 出站源 IP `settings.send_through`（`outbound.SendThrough`：IP 字面量，映射地址按 IPv4，拒通配、组播、zone，空值不绑）：direct 自己读，TCP 与 UDP 都绑在它上面，只按它的地址族拨（IP 目标族不同直接报错，域名只解析这一族，压过 domain_strategy）；代理类出站由 `upstreamDialer` 另建一个绑了它的 direct 当连上游的拨号器，并把这个键从交给出站构造的 settings 里去掉（fless、fraw 严格解析会拒）。绑了 IPv6 源 IP 的 UDP socket 只发得出 IPv6：各 UDP 路径解析域名目标时 `pickUDPAddrFor` 挑同族（见 `pdnd-kernel-udp-dest.md`「UDP 域名目标的解析」，`TestPickUDPAddrForBoundSocket`）。守卫 `outbound/send_through_test.go`、`kernel/send_through_test.go`（127.0.0.2 当源 IP，对照组证明不是巧合；代理上游的 UDP 也绑源 IP，Shadowsocks 与 SOCKS5 各一遍 `TestRuntimeProxySendThroughBindsUDPUpstream`）。
- 监听 IP `listen_ip` 经 `base.IsConfigEnvelopeKey` 放行（`TestStrictAdaptersAcceptPanelConfigEnvelope`）；mieru 与 SOCKS UDP 关联套接字的绑定见 pdnd-node-panel-config-keys 的键表，守卫 `TestNativeMieruListensOnListenIP`、`TestNativeSOCKS5UDPAssociateBindsListenIP`。
