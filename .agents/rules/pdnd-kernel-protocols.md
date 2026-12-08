---
globs:
  - "pdnd/kernel/udp_relay*.go"
  - "pdnd/kernel/fraw*.go"
  - "pdnd/kernel/fless*.go"
  - "pdnd/frawwire/**"
  - "pdnd/flesswire/**"
  - "pdnd/kernel/vless*.go"
  - "pdnd/kernel/vmess*.go"
  - "pdnd/kernel/vision*.go"
  - "pdnd/kernel/user_sessions*.go"
  - "pdnd/kernel/user_kick_test.go"
  - "pdnd/kernel/singmux*.go"
  - "pdnd/kernel/mux_relay.go"
  - "pdnd/kernel/xhttp_*.go"
  - "pdnd/kernel/transport/xhttp/**"
  - "pdnd/kernel/hysteria2_masque*.go"
  - "pdnd/internal/nativewire/hysteria2/hy3_masque*.go"
---

# NativeCore 数据面：协议实现约定

`pdnd-kernel.md` 的子领域（总则与其余子领域的索引在那份）。Shadowsocks（经典 AEAD 与 2022）的约定在 `pdnd-kernel-shadowsocks.md`。

## 协议实现约定

- UDP 中继的上下行必须解耦，各一个 goroutine 阻塞读，收尾走 `udp_relay.go` 的 `relayUDPDirections`（SOCKS5、Trojan、VMess command=UDP 共用）。下行不能与上行在同一循环轮询，否则回程被限成几包每秒（`*DownlinkBurstWithoutUplink` 系列测试）。
- fraw 信令（`frawwire/signal_admission.go`）：挑战无状态（到期时间 ‖ 随机数 ‖ 本入站随机密钥的 HMAC），发挑战不进任何表；用过的挑战只在用户证明核对通过后记，每用户 1024、全部 65536，用满只拒这个用户。认证之前的请求（读请求体、WebSocket 交换）按来源占名额（全部 1024、同源 8，满了拒），认证通过即归还；拿到名额后认证前的读限 5 秒（HTTP 用 `http.ResponseController.SetReadDeadline`，认证通过时撤掉；WebSocket 的问候与报价用单独的 5 秒上下文，`signalPreauthReadTimeout`，`TestSignalPreauthReadIsBounded`）；建会话与预共享操作另占认证之后的 `inflight`（32）。守卫 `TestSignalChallengeStatelessExpiredAndSingleUse`、`TestSignalUsedChallengesPerUser`、`TestSignalPreauthSlotsPerSource`。
- fless 非对称（`flesswire/direction_owner.go`）：票据 nonce 留到票据过期（≤30 秒），结束的会话留墓碑到创建后 30.5 分钟，两张表各有每用户上限 512（`directionNoncesPerUser`、`directionRetiredPerUser`，墓碑份额连同在用的会话一起算），用满只拒这个用户；全局 65536 只管内存。守卫 `TestDirectionOwnerPerUserBudgetsRejectOnlyThatUser`。已准入的路径没能接上（准入应答没写出去、收尾或 confirm 失败）一律经 `directionOwner.abandon`：它仍是该方向的当前路径才结束整个会话（客户端可能已当它接好）；已被更新的代次替换时只关它自己，并返回 `net.ErrClosed`（正常结局，宿主上报时跳过，不在正常用户的来源上记 protocol_garbage）。客户端读到准入应答就算迁移完成、可以接着再迁，服务端的旧代可能还没收尾，结束会话会杀掉正常续接的流；服务端的逻辑流因此允许跳代接上（`attachDownlink` 只要求代次递增，逐代 +1 由 owner 准入保证）；客户端仍只接下一代。守卫 `TestAsymmetricServerSupersededDownlinkKeepsSession`、`TestDirectionStreamGenerationRules`、`TestAsymmetricMigrationDuringContinuousDuplex`。
- fless 内部链的 `relay` 来自面板下发的入站配置，不是本机运维配置：入口拨 owner 用 `flessAdapter.relayDial`（`core.DialPublic`，只连公网、不连本机），owner 监听在哪个地址不限。守卫 `TestFlessRelayEntryDialsOnlyPublicOwner`；测试里 owner 在回环地址上，由测试把 `relayDial` 换成普通拨号。
- VLESS / VMess 的 mux（XUDP）在 NativeCore 内实现。
- 流量计数器的生命周期（`user_sessions.go`）：
  - `userSessions.snapshot` 取走增量时，把 refs 为 0 的计数器退役：先置 `retired`、再从表里删、再 Swap 取走余额。所以会比外层会话活得久的子流，不能直接用外层会话的 `sess.up()` / `sess.down()`，要在转发期间自己 `retain(user)`、结束时 `release`。已经这样做的：VLESS / VMess mux 的 TCP 子流（`relayMuxTCP`）、Fraw 的流（`handleFrawStream`）、sing-mux 的 TCP 与 UDP 子流（sing-mux 不等子流结束就让外层处理返回）、Juicity 的 TCP 流（会话按整条 QUIC 连接登记，`handleConn` 不等流结束就注销）。不登记会话、逐笔记的路径（UDP 逐包、XUDP、SOCKS5 UDP 等）走 `sessions.add`，它把累加放在取计数器的同一个临界区里。
  - 拿不起锁或引用、累加又可能落在 `close` 之后的路径用 `sess.addUp`：SS / SS2022 的 UDP 上行在 hub 共用的读循环与慢路径 worker 里，`finishUDPSession` 不等它们就 `sess.close()`。`addUp` 先 Add、再读 `retired`，读到真就在锁内用 Swap 把余额挪到表里同一个键的计数器（没有就新建）。原子操作全序：读到假说明这笔排在退役的 Swap 之前、已被那次快照带走；读到真就由挪回带走；每个字节只被一次 Swap 取走，不重记。正确性与上报周期、快照频率、累加迟到多久都无关，不靠时间余量。
  - 守卫 `TestUserCounterLateUplinkAfterRetire`（退役后迟到、退役后同一用户又连上）、`TestUserCounterLateUplinkConcurrentWithRetire`（迟到累加与退役交错，总数守恒；退役顺序换成先 Swap 再置 `retired` 时只是有时红，靠调度运气，不是固定的守卫）、`TestSSUDPUplinkInFlightCountedAfterDelUser`（经典与 SS2022 真适配器，上行卡在 WriteTo 时删人并连取两次快照）、`TestUserSessionsAddConcurrentWithSnapshot`、`TestSingMuxSubStreamCountedAfterOuterClose`、`TestSingMuxUDPSubStreamCountedAfterOuterClose`、`TestJuicityTCPStreamCountedAfterOuterClose`（子流用例都断言转发结束后计数器归还、被快照删掉），基准 `BenchmarkUserSessionsAdd`、`BenchmarkSingMuxSubStream`、`BenchmarkSS2022UDPFastPath`。
- sing-mux（v0.3.7 `server.go`）用裸 `go func()` 起子流，不经适配器的连接 goroutine。两个回调入口（`NewConnectionEx`、`NewPacketConnectionEx`）经 `singMuxEnv.track`（`singMuxTrack`，与适配器 `Close` 用同一把锁、同一个 `closed`）进入站的 wg；入站已关就直接关掉新子流，不拨号。适配器 `Close` 等完这个 wg 才返回，所以 Close 正常等完时，之后的快照晚于子流的计数；关停、换代经 `closeAdapterBounded` 至多等 `adapterCloseTimeout`（缺省 3 秒），超时就不再等，那时还在转发的子流记不全。带 sing-mux 的入站：VLESS、VMess、Trojan、Shadowsocks、SS2022，以及 ShadowTLS 经内层 SS（track 接的是内层 SS 的 wg，`shadowTLSAdapter.Close` 末尾关内层）。两个入口都 `defer recoverConnPanic`；UDP 喂包协程用 `goGuarded`，且「关两端、等喂包协程退场」放在必经的 defer 里、排在 release 计数器与 `wg.Done` 之前，下行回写 panic 也不会让喂包协程在计数器交还之后再 Add。UOT 路由建上游时先占的名额，入表之前任何退出（含 `ListenUDP` panic）都还掉。`uotRoutedPacketConn.readUpstream` 仍是裸 `go`（与 XUDP、AnyTLS / SS UoT 共用），没有 recover。守卫 `TestSingMuxCloseWaitsInFlightSubStream`（真适配器、真 smux 客户端，六个入站各一遍，接错 wg 或 Close 不等都是上行 0）、`TestSingMuxSubStreamTrackedByInboundWG`、`TestSingMuxSubStreamPanicRecovered`、`TestSingMuxUDPDownlinkPanicWaitsFeed`。
- XHTTP 按请求判定角色（`xhttp.go` 的 `classifyRequest`），适配器只按 `XHTTPSession.Kind` 分派。auto（节点缺省）照 Xray 服务端逐请求收：不带会话的上行请求是 stream-one；带会话的 GET 是下行；带会话与序号的是 packet-up；带会话无序号的是 stream-up。Xray 的 auto 在 REALITY 上选 stream-one（有 downloadSettings 时选 stream-up），其余选 packet-up。
  - 会话型请求共用 `transport/xhttp/session.go`：一个会话只许一种上行，第二条 stream-up 回 409。
  - 未认证会话（协议层还没清掉读截止）按 `transport/xhttp/budget.go` 限会话数与待读字节，超出回 503。
  - 出错只回状态码，不写错误文本。
  - HTTP/3（`ServeH3` 普通 TLS、`ServeH3Reality`）的处理器外面套 `rejectH3RequestTrailers`（`transport/xhttp/server.go`）：读请求体时读到请求 trailer 就丢掉并报 `errH3RequestTrailer`，请求结束。quic-go 的 http3 在请求体的 Read 里解 trailer，只按压缩长度（`server_max_header_bytes`，缺省 8KB、可配到 1MB）设限（GHSA-vvgj-x9jq-8cj9）：实测 VLESS 认证之前每条流 8KB 的 trailer 解出约 150KB、不发 FIN 就一直占着，16 条连接 1440 条流 +215MB，随连接数线性涨；修后与不带 trailer 的对照持平。XHTTP 客户端不发请求 trailer。守卫 `transport/xhttp/h3_trailer_test.go` 的 `TestXHTTPH3RequestTrailerEndsRequest`（tls、reality 两个子用例）。
    - 这层只管占多久，管不了解码那一下占多大（trailer 解完它才看得到）。REALITY 一路的 fork 已有解码后上限（pdnd-forks 规则文件）；普通 TLS 一路走 apernet/quic-go 模块，v0.59 线没有修复：缺省 8KB 时峰值小，`server_max_header_bytes` 调到 1MB 时实测认证之前 16 条流 HeapInuse 峰值涨约 1.7GB（GC 后 1.4MB）。补上要升到 apernet 的 `v0.60.0-mod-rename` 及以后的分支（带解码后上限，见 deps-upgrade skill 第 9 节）；在那之前不收紧 `server_max_header_bytes` 的可配范围（用户 11-30 定）。
    - 依赖 http3 的两处内部行为，升 quic-go（apernet、sagernet 与 realityquic fork）时都要复核，hy2 MASQUE 的 `masqueTrailerGuard` 同理：一是 `RawServerConn` 处理请求时 `req = req.WithContext(ctx)` 在第一次读请求体之前，解 trailer 的闭包写的 `req.Trailer` 正是交给处理器的那个请求；二是 trailer 在 `Stream.Read` 里同步解码，那次 Read 返回 `(0, nil)` 时 `req.Trailer` 已填好。任一条变了，guard 会看不到 trailer，回归用例会变红。
- Vision 直通（command=2）之后，读写都改走外层的底层连接，不再经外层加解密（`vision_direct.go`）。
  - 切读方向前要交出外层已缓冲的 input 与 rawInput：REALITY 经 fork 的 `TakeBufferedForDirect`，普通 TLS 经垫在 `tls.Server` 下的 `visionTLSTap`（`vision_tls_tap.go`），它在 Vision 会话期间按记录逐条交付。
  - 直通后 Close / CloseWrite 先作用于底层 TCP；踢人（`user_sessions.go` 的 `closeAbruptly`）先关底层 TCP 再关外层，避免外层 close_notify 卡 5 秒写截止或落进裸流。
  - 回归测试 `TestVLESSRealityVisionInnerTLS13Direct` 含合包变体。
  - 读侧确定不会再切直通（`releaseDirectWatch`）后才打开 REALITY 的机会式多读（fork 的 `SetReadCoalescing`：一次 Read 解出 rawInput 里已到齐的多条记录）；切直通之前打开会把对端的裸流量当记录解密、连接即断。守卫 `TestVLESSRealityVisionPlainPassthroughBulk`。
- VMess 照 Xray：响应头首字节回显请求头的 V 字节；aes / chacha / auto 默认带 GlobalPadding（0x08）。
  - 每块先从同一条 SHAKE128(IV) 流取填充长度（%64），再取长度掩码；读写两侧次序必须一致。
  - 终止空块的长度等于「标签 + 填充」，要整块读掉。
  - Xray 的 none 带 ChunkStream + ChunkMasking：TCP 不加填充，UDP 可加填充。
  - 回归测试用 Xray 的编码库（`vmess_xray_client_test.go`）。
