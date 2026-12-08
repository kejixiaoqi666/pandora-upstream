---
globs:
  - "pdnd/kernel/datagram_*.go"
  - "pdnd/kernel/hysteria2*.go"
  - "pdnd/kernel/hy3_*.go"
  - "pdnd/kernel/tuic*.go"
  - "pdnd/kernel/quic_*.go"
  - "pdnd/kernel/juicity*.go"
  - "pdnd/kernel/anytls*.go"
  - "pdnd/kernel/udp_session_quota.go"
  - "pdnd/internal/nativewire/dgram/**"
  - "pdnd/internal/udprecv/**"
  - "pdnd/internal/nativewire/hysteria2/**"
  - "pdnd/internal/nativewire/tuic/**"
---

# NativeCore 数据面：Hysteria2 / TUIC 的 UDP 收发

`pdnd-kernel.md` 的子领域（总则与其余子领域的索引在那份）。

## Hysteria2 / TUIC 的 UDP 收发效率

QUIC 栈是 sagernet/quic-go（经 sing-quic 与 `internal/nativewire` 的 hy2 / TUIC fork），不 fork quic-go：整份 fork 要给 `connection.go`（3000 多行）加 800 行豁免，需用户授权；实验里「同步发送」「ACK 抽稀」对 TCP 没有收益。效率改动都在 quic-go 的公开接口之外：

- DATAGRAM 分片按连接的实际上限（`nativewire/dgram`）：用必然超长的缓冲调 `SendDatagram` 问上限（只比长度、不发包），缓存 1 秒；实际只用上限减 `AckMargin`（64）。不留余量时贴上限的 DATAGRAM 碰上带 ACK 的包装不下，quic-go 试 10 次就丢（`TestLimitSizedDatagramsSurviveBidirectionalTraffic` 去掉余量即红）。不要改回上游固定的 1197。
- 上行 UDP 转发（`datagram_udp.go` / `datagram_gso.go` 的 `hy2BatchWriter`）：同一目标、等长的连续包合成一条 UDP_SEGMENT（GSO）消息，经 `WriteBatch` 的 OOB 交给内核；iovec 直接指向各包不复制。私网拦截仍逐消息判定（一条 GSO 消息同一目标），被拒（EIO / EINVAL 等）时本会话关 GSO、从失败那条起逐条重发。只在 Linux，回归测试 `datagram_gso_linux_test.go`。
- Salamander 混淆在 Linux 上走 `batchSalamanderConn`：自己实现 quic-go 认的 `OOBCapablePacketConn` 与 `ReadBatch`，quic-go 才会照常 recvmmsg 批量收、GSO 发；GSO 写时逐段加盐、段长改为原段长 + 8。它不内嵌 `*net.UDPConn`，未混淆的收发方法一个都不透出。它的 `SyscallConn()` 只是给 quic-go 读侧批量用的：sagernet/quic-go 的 `v0.61.0-sing-box-mod.*` 线见到 `syscall.Conn` 就直接对 fd 发包，会绕过混淆发明文 QUIC，所以 quic-go 最高到 `v0.59.0-sing-box-mod.5`（这条线的最后一个 tag，相对 mod.4 不碰发包路径）、sing-quic 停在 v0.6.1（用户 11-30 定，详见 pdnd-forks 规则文件 hysteria2 / tuic 那条）；守卫是 Linux CI 的 `TestHysteria2SalamanderBulkTCPAndUDP`，darwin 测不出来。
- hy2 / TUIC 入站起来后检查 UDP 收发缓冲（`quic_socket_linux.go`）：pdnd 无 CAP_NET_ADMIN，受 `net.core.rmem_max / wmem_max` 限制拿不到 quic-go 要的 8MB，不足一半就 Warn 一次并提示 sysctl。上限由面板的节点安装脚本写进 `/etc/sysctl.d/90-pandora-native.conf`（16MB，面板 `panel/internal/module/fleet/service/pdnd_install.sh.tmpl` 的系统参数段），手工安装见 `release/README.md`；不要给 unit 加 CAP_NET_ADMIN。
- UDP 转发的出站 socket（`newHy2UDPUpstream`）固定申请 `hy2UDPSocketBuffer`（106496，内核记账与读回 212992，即常见发行版的 rmem_default、官方 hysteria 与 sing-box 不调时的大小）。rmem_max 8MB 档下申请 4MB 让 hy2 UDP 下行输官方 hysteria 5–6 个百分点，只改这一项即拉平；持续过载时大缓冲只多收注定在 QUIC 发送侧被丢的包。数据与理由写在常量注释里，改值要带同口径的复测数据。上游 socket 每会话一个，固定申请也让每会话的 udp_mem 记账不随机器的 rmem_default 膨胀。默认拦私网时经 `outbound.UDPBatchConn` 调缓冲，不拿裸 socket。
- 空闲的 hy2 / TUIC UDP 会话不常驻收发缓冲。
  - 下行（`datagram_downlink.go`）：冷态经 `internal/udprecv` 的收包器等 socket 可读，等待期间不占缓冲：`RawConn.Read` 的第一次回调只用 1 字节 MSG_PEEK 看有没有包、不借组，没有就交给 netpoller 等；叫醒后才借 2 包小组、非阻塞 recvmmsg。每次醒来「窥视落空 + 收到」两次系统调用、借还一次，与持有缓冲阻塞读（sing-box）同形状。
    - 冷态借小组先占冷态名额 `hy2DownlinkColdSlots`（16×GOMAXPROCS，4 核 64 组 8MB）：借到组就被调度挂起的会话会偶发地一下堆到几百个（VPC 1024 冷会话：250–720 组，RSS +60–120MB），靠减少借还压不住。冷态小组还组前不等 I/O（两包总能整包复制，写回在还组之后），等名额的会话不会被卡住的写回连累。这个前提由 `datagram_downlink.go` 的编译期断言钉住（预算 ≥ 小组包数 × `hy2UDPMaxDatagram`，单包上限是 ≥64 的 2 的幂），运行期守卫 `TestHy2ProbeGroupAlwaysFullyCopied`、`TestHy2DownlinkColdSlotsSurviveStuckWriteback`（名额 +8 个会话卡在写回时名额全空、别的会话照常写回），名额上限守卫 `TestHy2DownlinkColdSlotsBoundProbeGroups`。等名额不带 ctx、发生在 `RawConn.Read` 回调里，正因为持有方不等 I/O 才有界，别为此去掉断言。热态持组不占冷态名额（另有热态名额）。
    - 第一次回调就借组收（落空再还）：每次醒来借还两次，VPC 1024 冷会话时存货表排队、小组存货涨到 450–514 组（RSS +70MB），守卫 `internal/udprecv` 的 `TestReadyHoldsNoBatchWhileWaiting`（等待期间借 0 次、一次醒来借 1 次）。
    - 「上次收空了就跳过第一次回调直接等」会漏包：Go 的 netpoller 在 `RawConn.Read` 开始时清掉就绪标记（`poll_runtime_pollReset`），之前到的包不再触发（Linux 实测一轮 120 包只收到 85 包）。
    - 不要改回「阻塞窥视等包、再借缓冲收」（每次醒来三次，每 Gbps 多约 10% CPU），守卫 `TestHy2DownlinkRecvSyscallsPerPacket`（真 socket 数 `Receiver.Recvs`，冷态与中速每包 ≤2.05）。不要在回调里嵌套 x/net 的 ReadBatch（同一个 fd 的读锁，死锁）。Linux 上窥视也用 recvmmsg（vlen 1、1 字节、MSG_PEEK），不用 recvfrom：linux/386 没有 `SYS_RECVFROM`；CI 的 linux-race job 有「Cross-platform build and vet」一步钉住 linux/386、linux/arm、darwin、freebsd 的 vet 与 windows 的 build。来源地址有意不带 IPv6 zone（理由写在 `udprecv.addrPort`）。
    - 醒来后小组连收两次都满才借 32 包批量组（三五包的小串不占 2MB，守卫 `TestHy2DownlinkSmallBurstStaysOnProbeGroup`）。冷态每次收完先把包复制成按长度分配的小缓冲、归还收包组再写回：写回在 QUIC 的 DATAGRAM 队列满时阻塞，零拷贝时每个卡住的会话占着 128KB；复制按实际占用的块封顶 `hy2DownlinkCopyBudget`（128KB）：sing 的 `buf.NewSize` 按 2 的幂分档（64B 起，到 64KB），`Cap()` 报的是请求长度，记账用 `hy2CopyBlockSize`（4097×35、16385×11 两档守着）。一次收到的大包超出上限时，剩下的占着收包组零拷贝写回，写完才归还收包组（批量组连同名额与份额，守卫 `TestHy2DownlinkLargeOverflowIsolation`），小组与批量组走同一段代码。每个卡住的冷态会话的常驻上限：hy2 单包 ≤4096，32 包恰好 128KB，复制不会超出；TUIC 单包可到 0xffff，复制 ≤128KB，另有全进程至多「批量名额」个会话各占一个 2MB 批量组（守卫 `TestHy2DownlinkStuckLargePacketsBounded`、`TestHy2BlockedUDPSessionHeap`）。冷态每秒不到 500 包，复制开销可忽略，热态仍零拷贝。
  - 进出热态用同一把尺子：一段 `hy2DownlinkWarmIdle`（100ms）的平均速率到每秒 500 包（`hy2DownlinkWarmMinPackets` 50 包）。段长 20ms 时段的起点落在包上，音频（每 20ms 一包）加视频（每 33ms 一串 12 包，合计约每秒 410 包）常有一段折算超过每秒 500 包，名额被占满（实测平均 62/64；「连续两段 20ms 都够」仍有 20/64）。守卫 `TestHy2DownlinkMixedAVStaysCold`、`TestHy2DownlinkPacedBurstStaysCold`、`TestHy2DownlinkPairedLowRateStaysCold`、`TestHy2DownlinkStaleColdCountDoesNotWarm`。热态省的是借还与复制（零拷贝），系统调用次数与冷态相同。
  - 热态名额 `hy2WarmLimit`（全进程一份 `hy2DownlinkWarm`，64×GOMAXPROCS 个，每用户 1/4）由会话带着（`hy2Downlink.warmLimit`）：同时处在热态的会话有上限，热态小组的常驻（含还回后留在存货里的）才有界；占不到的会话照常冷态收包。测试注入自己的名额，不替换全局变量（替换时别的会话还占着旧名额，归还会永远阻塞）。守卫 `TestHy2DownlinkWarmSlotsCapped`；生产入口 `hy2DownlinkUDP` 必须用共享的那一份，守卫 `TestHy2DownlinkUDPUsesSharedWarmLimit`。
  - 每次改读截止后都再看一次 ctx：回冷态清截止会盖掉收尾时 AfterFunc 刚设的截止，只能靠这次复查结束（守卫 `TestHy2DownlinkClearDeadlineRacesCancel`）。非阻塞收报读截止到点不是会话结束（`TestHy2DownlinkDeadlineDuringDrainKeepsSession`；真 socket 上非阻塞收走 `RawConn.Control`、不看截止，守的是处理）。上行用 `WaitReadPacket` 零拷贝等首包，凑批才借缓冲。
  - 借还走存货表（`datagram_stock.go` 的 `hy2Stock`）：借时有就拿、没有才新分配，还时一律收下，闲置后由后台回收，回收时长每张表各自定：下行收包组 5 秒（组大，高峰过后不久留），上行凑批缓冲 30 秒（探针量到：5 秒时每 7 秒一阵的上行每阵都重新分配，TotalAlloc 多 2–3 倍；上行组逐条分配、高峰占用小）。守卫 `TestHy2StockJanitorPerStockIdle`、`TestHy2StockTrimKeepsRecent`。不用 sync.Pool（按 P 存放、换 P 拿不回，GC 清一半），也不用定长空闲表（表满即丢、表空即分配，实测 2 秒新分配 2425 组）。守卫 `TestHy2DownlinkBuffersNotReallocated`。
  - 批量组只在占到名额时借：全局 `hy2DownlinkBatchSlots`（8×GOMAXPROCS 组），每用户最多 1/4（`hy2DownlinkBatchPerUser`，`relayHy2UDP` 按 userID 认人）。写回在 QUIC 的 DATAGRAM 发送队列满时阻塞，借来的缓冲占到返回为止；名额或份额不够时用小组收，每个卡住的会话最多 128KB。守卫 `TestHy2DownlinkPerUserShare`、`TestHy2DownlinkSlotsExhaustedOthersStillForward`、`TestHy2DownlinkSlotReturnedOnPanic`。
  - 共享缓冲的前提：nativewire 的 hy2 / TUIC `WritePacket` 返回前同步编码并复制（`SendDatagram` 自带复制），返回后不再引用负载。改成异步持有负载，借来的缓冲还回后会被别的会话（别的用户）覆盖，等于串数据。守卫 `datagram_writecopy_test.go`（经真客户端，WritePacket 返回后涂掉缓冲、客户端仍收到原文）与 `TestHy2DownlinkCrossSessionIsolation`。
  - 其余守卫：`datagram_mem_test.go`（空闲、活跃、卡在写回的存活堆）、`datagram_recv_test.go`（真 socket 逐字节、IPv4 / IPv6 来源、收尾、不留 goroutine）、`TestHy2DownlinkMediumRateTwoRecvsPerPacket`。`datagram_share_test.go`、`datagram_warm_test.go` 用上游替身（按 udprecv 的语义实现 `Ready` / `Recv`：先窥视、空就等，`calls` 按系统调用计，窥视也算），一次收包能给多包，批量组、名额与热态在 darwin 上也走得到；真 socket 的用例在 darwin 上一次只收一包（recvfrom），recvmmsg 与批量路径只在 Linux CI 上走到。
  - 下行收包器不分协议族（IPv6 上游同样就绪收、在 Linux 上 recvmmsg 批量收）；默认拦私网时收包器由 `outbound.UDPBatchConn.Receiver()` 给出，只能收，裸 socket 不出 outbound 包；上行批量发送仍只在 IPv4 本地地址时。加密、封装类出站只有 `net.PacketConn`，下行退回阻塞 ReadFrom、常驻 64KB。
- hy2 / TUIC 与 Shadowsocks（经典与 2022）每用户在途 UDP 会话上限 `udpSessionsPerUser`（1024，`udp_session_quota.go`），挡 fd 与 udp_mem 被单个用户耗尽；超出拒新不踢旧，走 OnConnError 的 limit 分类。
  - Juicity 每个 UDP 目标一条路由（一个上游 socket），按同一上限计；路由没有上行也没有下行 `juicityUDPIdleTimeout`（5 分钟）即回收、归还名额（`juicity_udp.go`，守卫 `TestJuicityUDPRouteIdleReclaim`）。
  - AnyTLS 的 UoT 一个目标算一个会话，该用户在同一入站上的全部 UoT 流共用名额；超额或发往某个目标失败只丢那个包、经 onDrop 记一条，不关流；目标空闲 `uotUpstreamIdleTimeout`（5 分钟）回收（`uot_bridge.go`）。名额与该目标的 socket、读 goroutine、读缓冲同时释放：只有把目标移出表的一方归还名额，读 goroutine 靠 done 退出，客户端不读下行时也不滞留。守卫 `TestUOTTargetsBoundedByUserUDPQuota`、`TestUOTQuotaSharedAcrossStreamsOfOneUser`、`TestUOTReclaimedTargetsReleaseReaderWhenConsumerStalls`、`TestUOTIdleTargetsReclaimed`。
- Hysteria2 认证前的约束在 `internal/nativewire/hysteria2/service.go`（fork 改动明细见 pdnd-forks 规则文件）：认证前每条请求流读请求头限时 10 秒（`DefaultPreAuthHeaderTimeout`，超时只拒那条流，不关连接）；未认证且没有在途请求的连接空闲 75 秒关（`DefaultPreAuthIdleTimeout`，取 nginx keepalive_timeout，有请求在途不计时）；认证前在途请求至多 32 条（`preAuthMaxInflight`，多出的 H3_REQUEST_REJECTED）；HEADERS 声明长度超过 32KB 拒（`preAuthMaxHeaderBytes`，H3_EXCESSIVE_LOAD）。没有「握手后 10 秒未认证即关」：那样会误杀伪装站点的正常长连接（`TestPreAuthActiveMasqueradeConnSurvives`）。其余守卫 `preauth_test.go`、`preauth_idle_test.go`。
- `internal/nativewire` 的 hy2 / TUIC 服务端在 QUIC 连接断开时关掉其上全部 UDP 会话（`closeUDPSessions`）：会话 ctx 来自服务而非连接，不关要等 udpTimeout（5 分钟）才收尾，期间占着上游 socket、在线设备与会话名额（`TestOnlineDevicesWiringUDP` 守着）；置 `udpClosed` 与拷列表在同一把 `udpAccess` 里，之后到的包不再建会话（TUIC quic 中继模式会在单向流 goroutine 里建，`TestNoUDPSessionAfterClose`）。
- 内核里直接用包级 `slog.*` 的日志（缓冲告警、关停、panic）靠 main 的 `installLogger` 把进程 logger 设成 slog 默认才是 `level=` 格式、受 log_level 约束；标准库 log 包转进来的输出按 WARN 记，log_level=warn 时不被吞（`logger_test.go`）。能拿到注入 logger 的地方优先用注入的。
- 包装 quic-go 的监听 socket 时必须保留批量与 GSO：任何只实现 `net.PacketConn` 的包装都会让 quic-go 退回逐包 ReadFrom / WriteTo（每 Gbps 多约一核）。生产默认拦私网时走 outbound 的带检查批量接口，GSO 消息同样逐条过 guard。
