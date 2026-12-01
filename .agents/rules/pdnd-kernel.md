---
globs:
  - "pdnd/kernel/**"
  - "pdnd/core/mieru/**"
  - "pdnd/route/**"
---

# NativeCore 数据面（pdnd/kernel）

协议以 Adapter 注册进 `AdapterRegistry`，只经 `DataPlane` 拨号与监听，流量在此按用户计量。增删协议另见 `pdnd/AGENTS.md`。

## 接客骨架

- TCP 类入站的 accept 循环一律走 `accept_loop.go` 的 `runAcceptLoop`（RealityListener 也是）。传进去的 handle 必须立刻返回：循环里只登记连接、起 goroutine，TLS / REALITY 握手一律放在连接自己的 goroutine 里。否则一条只连不说话的连接能让整个入站在握手超时内接不进新连接（`accept_silent_test.go`）。
- Accept 出错：done 关或 `net.ErrClosed` 即退出，其余一律退避重试（5ms 起翻倍、封顶 1 秒，不区分 Temporary）。不退避会在 EMFILE 时空转跑满一核，出错即退会让入站永久停止接客（`TestAdapterAcceptLoopsBackOffOnEMFILE`、`TestRealityListenerSurvivesEMFILE`）。
- 认证前名额（`source_slots.go` 的 `sourceSlots`，满了踢最老的，同源先于全局）：fless 用户入口每个入站 1024 条、同一来源（IPv4 地址、IPv6 /64）64 条（`flessPreauthMax`、`flessPreauthPerSource`）：全局是同源的 16 倍，占满全局至少要 16 个来源；不按 /24、/48 再聚合一级（会连累同一 CGNAT 段里的正常用户，与面板挑战接口同一取舍）。实测每条认证前连接约 27KB（堆加协程栈），占满约 28MB。认证完成即归还：对称模式在首个子流认过用户时（`fless_session.go`），非对称在票据准入后，内部链入口看不到票据，在 owner 回出准入应答 `{1,0}` 时归还（`EntryRelay.Forward` 的 `admitted`；拒绝的应答 `{1,1}` 不归还），已在收发数据的转交会话不在名册里、挤不掉（`TestFlessRelayEntryKeepsAdmittedSessionUnderFlood`）。已认证的连接不占名额、入口不设总数（`active` 只给 Close 用）。内部链 owner 端口不占这份名额，另有两份全局 1024、满了踢最老的名额：`ownerPreauth` 管 mTLS 握完之前，按对端地址，同源 256（`flessOwnerPreauthPerSource`：经入口转来的连接对 owner 都是入口这一个地址，节点重启或抖动后大批客户端同时重连，同源 64 会让它们在握 mTLS 时互相踢掉；全局不变，不给不带凭据的人新口子）；`ownerPending` 管握完、读到转交头之后到准入之前，按转交头里的原始来源，同源 64（`OwnerRelayHooks.Pending`）。回出 `{1,0}` 才计入 `OwnerRelay` 的 512（`ownerRelayMax`，只数已准入的）；不靠调大 512 来补，入口一多它总会小于各入口认证前名额之和。owner 端口要公网可达，不带凭据的连接、经入口转来不发票据的空连接都挤不掉已准入的路径（`TestFlessOwnerRelayHandshakeSlotsPerSource`、`TestFlessOwnerRelayAdmitsUserUnderRelayedFlood`）。已知取舍：转交连接到 owner 都来自入口这一个地址，同一入口同时在握 mTLS 的超过 256 条时会互相踢掉握手。flesswire 非对称协商另有兜底：全局 4096、同源 256、拒新（`asymmetricPendingMax`、`asymmetricPendingPerSource`）；入口转交 `EntryRelay` 总数 4096。拒新的兜底都要大于宿主踢最老的名额之和（一个来源可同时占用户入口与 owner 未准入各 64 条）并留余量：被踢的连接要等它的协商退出才归还，同源兜底与宿主同源上限相等时，新来的会在踢掉最老的同时自己被拒。同源 64 是每用户会话上限 16 的 4 倍：一个客户端一下开满会话、每条还有上行与迁移，NAT 后面还有别人，同源 16 没有余量；这个数暂时没有实测数据支撑。守卫 `TestFlessPreauthSlotsEvictOldestPerSource`、`TestFlessRealTCPUDP`（会话建立后名额为 0）、`TestAsymmetricServerPendingPerSource`。
- HY3 tcp-fallback 的 TCP 入口（`hysteria2_tcpfallback.go`）分认证前、认证后两段计名额：认证前每入站 1024 条、同源 16 条（`hy3TCPFallbackMax`、`hy3TCPFallbackPerSource`），满了踢最老的（前言公开、TLS 不要凭据，拒新会被不带凭据的人锁死）；QUIC 之上的 Hysteria 认证成功时，hysteria2 服务经 `ServeTCPFallback` 的回调（只对这一路、对端是 `*net.TCPAddr` 的连接）把这条 TCP 连接挪出认证前名册，改按用户计，每用户至多 16 条（`hy3TCPFallbackPerUser`），多出的当场关。每条连接的 goroutine 经 `goGuardedConn`。`hy3wire.TCPPacketMux` 收到的帧一概不续空闲期限（90 秒），只有服务端往这条连接回包（`WriteTo`）才续：这一层解不开 QUIC，QUIC 服务端只给认得的包回包，空帧、垃圾都不回。守卫 `TestHY3TCPFallbackPerSourceCap`、`TestHY3TCPFallbackPerUserCap`、`TestTCPPacketMuxEmptyFramesDoNotExtendIdle`。
- `core/mieru/listener.go` 有一份同值的退避参数：kernel 依赖 core/mieru，那边不能反向引用，改一处要同步另一处。
- 握手限时：普通 TLS 用 `inboundHandshakeTimeout`（10 秒，`withHandshakeDeadline` / `serverTLSHandshake`），REALITY 握手 worker 15 秒。Close 打断的握手不算失败、不上报。ShadowTLS 组合入站把 `inboundHandshakeTimeout` 显式传给 `nativewire/shadowtls`，只限认证判定之前，判定后的诱饵中继不限时（原则见 pdnd-forks 规则文件）。
- 全部 HTTP 承载（WebSocket、HTTP Upgrade、gRPC、XHTTP、Naive）的 `http.Server` 只经 `newInboundHTTPServer` 构造，靠它的 `ReadHeaderTimeout` 给 TLS 握手与请求头限时；不要直接 `&http.Server{}`（`TestInboundHTTPServerBoundsHandshake`）。它还设 `IdleTimeout`（`inboundHTTPIdleTimeout`，取回落的 `neutralHTTPIdleTimeout` 即 nginx 缺省 keepalive_timeout 75 秒，探测方看不出入站与回落的差别；不做配置项）：只在没有在途请求时计时（HTTP/1 两个请求之间、h2 没有活动流时，到时发 GOAWAY 再关），gRPC / Naive CONNECT / XHTTP 的长流与劫持后的 WebSocket / HTTP Upgrade 会话不受影响。不设时握完不开流的 h2 连接与 keep-alive 连接永不回收。守卫 `inbound_http_idle_test.go`、`TestInboundHTTPIdleTimeoutMatchesFallback`。
- HTTP/2 一律用 net/http 自带的实现，协议集经 `http.Server.Protocols` 设：gRPC 与 XHTTP 用 `inboundH2Protocols`（TLS 上按 ALPN 走 h2；明文与 REALITY 解出的流按 prior knowledge 认 h2 前言；不认 `Upgrade: h2c`），Naive 开 HTTP/1 与 h2。明文 h2 要求连接不是 `*tls.Conn`、也没有返回 `tls.ConnectionState` 的 `ConnectionState()`：fork 的 `reality.Conn` 返回的是自己的类型，给它加这种方法会让 REALITY 上的 gRPC / XHTTP 全断（守卫 `reality_grpc_test.go` 的 `TestNativeRealityGRPCXrayClient` 与 `reality_xhttp_interop_test.go`）。唯一例外是探测回落的 h2（`serveFallbackHTTP`）仍用 x/net 的 `ServeConn`：net/http 对非 `*tls.Conn` 只能走明文 h2，要等齐客户端的 24 字节前言才发 SETTINGS，与真 Go 服务端（握完就发 SETTINGS）不同，探测方发半截前言就分辨得出。10-21 迁移前后逐入口采过帧（迁移后只少了 `NO_RFC7540_PRIORITIES` 设置项，与 Go 1.26 标准库服务端一致；回落仍带这一项，升 Go 1.27 时一并收敛）。守卫 `inbound_h2_fingerprint_test.go`（TLS 入站与回落先发 SETTINGS、明文不认 h2c 升级）。
- 它同时设 `ErrorLog`（`inbound_http_errorlog.go`）：net/http 缺省把「TLS handshake error from 完整IP」逐条写标准库 log、不限流。TLS 由 net/http 握手的入站（Naive）把 ErrorLog 换成带自己 connErr 的那份，握手失败走 OnConnError；panic（`http:` 与 `http2:` 两种前缀）按 Error 记；只丢 `httpPeerNoisePrefixes` 逐条列出的对端噪声，其余按 WARN 记（如 `http: Accept error … too many open files`）；记之前行内 ip:port 截网段。
- TCP 直连类 TLS 入站（Trojan、VLESS、VMess 的 tcp+tls 与 AnyTLS）每条连接握手用的 Web ALPN 派生配置走 `inbound_tls.go` 的 `inboundWebALPNConfig`：按 base `tls.Config` 的弱指针缓存，base 被回收时 `runtime.AddCleanup` 删条目（入站重建换证书即换新 base）。不要在握手路径上直接 `withInboundWebALPN`（每条连接一次 `Clone`）；交给握手之后不得再改 base 的字段。守卫 `TestInboundWebALPNConfigCacheHit`、`TestInboundWebALPNConfigAllocsOnCacheHit`、`TestInboundWebALPNCacheDroppedAfterBaseGC`。

## 认证失败的回落

- ECH 只经 `applyInboundECH`（`inbound_tls_ech.go`）装进 base `tls.Config`，在 `loadInboundTLSConfig` 返回前与 AnyTLS 构造 base 时各调一次；之后 Web ALPN 派生配置 `Clone` 会带上它。不要在握手路径上改 `EncryptedClientHelloKeys`。REALITY（`internal/reality/**`）与 QUIC 类入站不接 ECH。
- Trojan / AnyTLS / Naive 认证不过、或不是本协议客户端，一律交给 `probe_fallback*.go`：配了 `fallback` 由回落站点应答，没配是中性 404；不回 407、不带 realm。
- HTTP 承载的回落里，CONNECT 不走 `httputil.ReverseProxy`：Go 1.26.9 起它对 CONNECT 一律走 ErrorHandler（CVE-2026-56866），回成节点合成的 502 就是指纹。改由 `probeFallbackConnect` 发 `CONNECT /`：只转请求头、不带请求体（探测方在 CONNECT 后面带的字节一个也不进回落站点），专用 Transport 关 keep-alive，回落站点回 2xx 也只转这一个响应、不建隧道。守卫 `probe_resistance_connect_test.go`（h2 与 http/1.1 都带走私字节）。
- 这组测试依赖标准库的这批修复：Go 1.27.1 还没有（h1 服务端 CONNECT 后不关连接，会接着服务流水线请求），要用 go.mod 那个版本的 Go 跑（orb 与 CI 装的就是它）。
- Shadowsocks（经典 AEAD 与 2022）与 VMess 认证失败（含 salt / authID 重放、SS2022 的身份头查不到用户与时间戳超窗、请求头没读全）不立刻关，返回 `drainAfterReport`，上报之后由 `drainUntilPeerClose`（`replay_filter.go`）读到对端关（排空），关闭发 FIN 而不是带着未读字节的 RST。约束：
  - 读满 `drainMaxBytes`（16MB）即关；读缓冲 2KB（`TestDrainMemoryPerConn`）。
  - 全进程同时排空的上限 `drainMaxConcurrentDefault`（4096），名额满时踢最老的一条放新的进来，不拒新：拒新会让占满名额的一方把别的认证失败逼回 RST（`source_slots.go` 的 `drains`，一份 `sourceSlots`，守卫 `TestDrainFullEvictsOldestWithFIN`、`TestDrainRegistryCountUnderChurn`）。
  - 同一来源（IPv4 单个地址、IPv6 /64，`drainSource`）同时排空至多 `drainMaxPerSourceDefault`（16）条，同样踢本来源最老的；同源上限先于全局上限生效（`TestDrainPerSourceCap`、`TestDrainSourceKey`）。
  - 每条排空总时限在 [5, 10) 分钟里随机（`drainMaxDurationDefault` 加 `drainJitterDefault`），与对端行为无关，到点发 FIN 关（`TestDrainMaxDurationClosesWithFIN`）。
  - 各协议的排空用例：`TestShadowsocks*DrainsUntilPeerClose`、`TestSS2022TCP*DrainsUntilPeerClose`、`TestVMess*DrainsUntilPeerClose`。

## 防重放

- VMess 的 authID 用按时间分代的精确表 `replayFilter`（`replay_filter.go`）：整代丢弃，每代满 `replayFilterMaxPerGen` 提前换代。
- 旧版 Shadowsocks AEAD 的 TCP salt 用全进程共用的 `saltBloom`（`replay_filter_bloom.go`，误报 1e-6）：每 `ssSaltGenPeriod`（15 分钟）换一代、整代过期，一个 salt 至少记一代、至多两代；代内当前块写满就串一块翻倍的新块（不提前换代，爬坡时不丢已记的 salt），总容量超过两块最大块（约 7.2MB）才从最老的块起丢；整整两代没有写入全部丢掉。只记认证通过的 salt。SS2022 另有时间戳与精确表，不用 Bloom（SIP022），见下一条。守卫 `TestSaltBloom*`。
- SS2022 的 TCP salt 用全进程共用的精确表 `sharedSS2022SaltFilter`（`shadowsocks2022_tcp.go`，同 VMess 的 `replayFilter`）：SIP022 要求记 60 秒，30 秒一代、保留 3 代（至少 60 秒、至多 90 秒）；时间戳与当前差超过 30 秒直接按重放拒，所以不必记更久。只在身份头认出用户、固定头解开、时间戳合格之后才记（sing-shadowsocks 在认证前就记，乱发的 salt 也进表），每代上限 `ss2022SaltFilterMaxPerGen`（1<<17），满了提前换代。
- SS2022 的 UDP 不查 salt（每包没有 salt），按 SIP022 每个会话一个客户端 packet id 滑动窗口（sing-shadowsocks2 导出的 `SlidingWindow`，读循环与慢路径 worker 都会查同一会话，`winMu` 保护），每包另查时间戳 ±30 秒；窗口拒的包计 `udpDrops.replay`。会话按 session id 路由（见下文 UDP 一节）：会话在时，伪造来源重放一个合法包会落到同一个会话的窗口上被拒，不会另建会话；会话因任何原因结束后重建，窗口从空开始（见 SS2022 一节的已知取舍）。
- 旧版 Shadowsocks AEAD 的 UDP 每个认证通过的包都查 salt，用单独一张同类型的表（`shadowsocks_udp_replay.go` 的 `sharedSSUDPSaltBloom`，块 1<<12 起、上限 1<<21，总量约 15MB）：UDP 每包一条，与 TCP 共用会把 TCP 的保留期挤短。1 万包/秒时保留约 7 分钟，估算写在常量注释里。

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

## 协议实现约定

- UDP 中继的上下行必须解耦，各一个 goroutine 阻塞读，收尾走 `udp_relay.go` 的 `relayUDPDirections`（SOCKS5、Trojan、VMess command=UDP 共用）。下行不能与上行在同一循环轮询，否则回程被限成几包每秒（`*DownlinkBurstWithoutUplink` 系列测试）。
- fraw 信令（`frawwire/signal_admission.go`）：挑战无状态（到期时间 ‖ 随机数 ‖ 本入站随机密钥的 HMAC），发挑战不进任何表；用过的挑战只在用户证明核对通过后记，每用户 1024、全部 65536，用满只拒这个用户。认证之前的请求（读请求体、WebSocket 交换）按来源占名额（全部 1024、同源 8，满了拒），认证通过即归还；拿到名额后认证前的读限 5 秒（HTTP 用 `http.ResponseController.SetReadDeadline`，认证通过时撤掉；WebSocket 的问候与报价用单独的 5 秒上下文，`signalPreauthReadTimeout`，`TestSignalPreauthReadIsBounded`）；建会话与预共享操作另占认证之后的 `inflight`（32）。守卫 `TestSignalChallengeStatelessExpiredAndSingleUse`、`TestSignalUsedChallengesPerUser`、`TestSignalPreauthSlotsPerSource`。
- fless 非对称（`flesswire/direction_owner.go`）：票据 nonce 留到票据过期（≤30 秒），结束的会话留墓碑到创建后 30.5 分钟，两张表各有每用户上限 512（`directionNoncesPerUser`、`directionRetiredPerUser`，墓碑份额连同在用的会话一起算），用满只拒这个用户；全局 65536 只管内存。守卫 `TestDirectionOwnerPerUserBudgetsRejectOnlyThatUser`。已准入的路径没能接上（准入应答没写出去、收尾或 confirm 失败）一律经 `directionOwner.abandon`：它仍是该方向的当前路径才结束整个会话（客户端可能已当它接好）；已被更新的代次替换时只关它自己，并返回 `net.ErrClosed`（正常结局，宿主上报时跳过，不在正常用户的来源上记 protocol_garbage）。客户端读到准入应答就算迁移完成、可以接着再迁，服务端的旧代可能还没收尾，结束会话会杀掉正常续接的流；服务端的逻辑流因此允许跳代接上（`attachDownlink` 只要求代次递增，逐代 +1 由 owner 准入保证）；客户端仍只接下一代。守卫 `TestAsymmetricServerSupersededDownlinkKeepsSession`、`TestDirectionStreamGenerationRules`、`TestAsymmetricMigrationDuringContinuousDuplex`。
- fless 内部链的 `relay` 来自面板下发的入站配置，不是本机运维配置：入口拨 owner 用 `flessAdapter.relayDial`（`core.DialPublic`，只连公网、不连本机），owner 监听在哪个地址不限。守卫 `TestFlessRelayEntryDialsOnlyPublicOwner`；测试里 owner 在回环地址上，由测试把 `relayDial` 换成普通拨号。
- Shadowsocks AEAD 分块负载上限 0x3FFF（SIP004），读写两侧共用 `ssChunkLimit`；超长块规范客户端会断连（`shadowsocks_chunk_test.go`）。
- Shadowsocks（经典 AEAD 与 2022 方法）同一端口同时听 TCP 与 UDP，任一 bind 失败整体失败；配置带 `network` 键按配置错误拒绝（与面板的共用约定，面板 schema 不收 `network`）。端口登记因此占 `tcp+udp` 两个键（`port_claims.go` 的 `inboundPortKeys`：登记时全部检查、全部占上，任一冲突整体不启动，释放时全部释放；冲突文案写 `443/TCP+UDP`；单边 bind 撞上本机其他进程时报撞上的那一种，如 `443/UDP`）。面板 `protocol/port_l4_test.go` 的 `TestListenL4MatchesPdndPortClaims` 用正则读 `TestInboundPortKeyDerivation` 的用例表，行格式 `{"协议", nil 或 map[string]any{...}, "L4"}` 不要改。
- Shadowsocks 的 UDP 按会话转发，不逐包处理。会话表与生命周期（建会话、建上游、下行、限速、在线设备、空闲回收、收尾、慢路径 worker 池）是经典 AEAD 与 SS2022 共用的嵌入式 `ssUDPHub`（`shadowsocks_udp_hub.go` 与 `shadowsocks_udp_*.go`），表键 `ssUDPKey`：经典按 (客户端地址, 用户)，SS2022 按 (客户端 session id, 用户)。各适配器只提供解包、读循环快路径、慢路径处理函数与下行编码（`bindUDP` 绑定 `udpEncode`、协议名）。UDP 解目标用 `parseSSAddr`（IP 目标不填 Host，每包省一次 `IP.String()`），取目标一律经 `ssUDPTarget`；TCP 仍用填好 Host 的 `parseSSDestination`。下面以经典为准，SS2022 的差别见 SS2022 一条：
  - 入站只有一个读循环，不按包起 goroutine，里面只做快路径：同地址先用该会话的用户试解（用户记录 retired、会话 ctx 已取消就跳过），明文写进读循环独占的缓冲（GCM 失败会清零 dst，不能原地试解），上行同步写上游（非阻塞 UDP 写）。解不开或该地址没有会话的包复制进 sing 的池化缓冲，交给本入站的慢路径 worker 池（`shadowsocks_udp_pool.go`：GOMAXPROCS 个 worker、队列 `ssUDPSlowQueue` 256，满了丢）按 `findSSUser` 逐用户试解。灌垃圾包只占满这个池，已建会话不受影响（`TestShadowsocksUDPGarbageFloodKeepsEstablishedSessions`）；代价是被灌时新会话的首包可能被丢、靠客户端重发。
  - 认证通过的包每个都查 salt（`shadowsocks_udp_replay.go`，UDP 单独一张 `saltBloom`，块上限 1<<21、总量约 15MB，容量估算写在常量注释里），重放的包不转发、不建会话（`TestShadowsocksUDPReplayedPacketDropped`）。
  - 建会话只登记、不做 I/O：`getOrOpenUDPSession` 全程持 udpMu（查已有 → 名额 → 在线设备 → 用户会话表 → 入表），读循环与 worker 并发处理同一 (地址, 用户) 也只建一个。上游（`ListenUDP`，中转出站要握手、域名要解析）在会话自己的 goroutine 里建（`establishUDPSession`），建立期间到的包进会话的小队列（`ssUDPPendingMax` 8 个，满了丢），建好后按序发出；失败只走 `finishUDPSession` 一处收尾，名额、设备、用户会话表全部归还。守卫 `shadowsocks_udp_establish_test.go`（一个用户的 ListenUDP 卡住时别的用户照常往返、队列上限、失败归还）。
  - 每会话一个上游 socket 和一个下行 goroutine；下行直接调用 hy2 的 `hy2DownlinkUDP`（冷态不占收包缓冲、共用存货与名额），交给它的「客户端连接」`ssUDPClientWriter`（`shadowsocks_udp_downlink.go`）在 WritePacket 里经 hub 的 `udpEncode` 按真实来源地址加密（IP 按 ATYP 1/4，中转给的域名来源按 ATYP 3）、写回入站 socket，编码缓冲从池里借、返回前还。WritePacket 的错误会让 hy2DownlinkUDP 结束整个会话，所以只有 ctx 取消或 `net.ErrClosed` 才返回错误；编码失败、超出桶容量、ENOBUFS 之类只丢这个包（计 `udpDrops.downlink`）。
  - 路由：出站按首包目标选（建上游时记下 tag）；之后目标变化时按新目标再 `Select` 一次（`shadowsocks_udp_route.go` 的 `selectUDPRoute`：DataPlane 接口没有查询，对 `*routedDataPlane` 读 current 的 Runtime，对实现了 `Select` 的测试替身直接调），结果与会话的 tag 不一致（含 block）就丢这个包，不换上游；同一目标连续发包只查第一次。私网拦截仍由直连上游逐包判定。守卫 `TestShadowsocksUDPRouteCheckedPerDestination`、`TestShadowsocksUDPPrivateTargetDroppedAfterPublicFirst`。
  - 空闲只按客户端上行判断（下行不续期，上游一直推包也照样回收）：上行空闲 `ssUDPIdleTimeout`（5 分钟，与 juicity、UoT 同值）由 `udpJanitor` 关会话；在线设备在会话建立时 enter，上行空闲 `ssUDPDeviceIdleTimeout`（60 秒）先 leave（会话保留、下行照常），再有上行时重新 enter，被拒就关会话（设备数受限的用户切网络后，旧地址至多再占一分钟）；收尾在 `finishUDPSession` 里撤。删用户经 `userSessions.revoke` 踢；入站 Close 全关；名额按 `udpSessionsPerUser`。守卫 `TestShadowsocksUDPDownlinkOnlyReleasesDevice`、`TestShadowsocksUDPDownlinkOnlySessionReclaimed`。
  - 限速：同一用户的 TCP、UDP 下行在同一个桶上 `WaitN`（先预支、桶变负数再睡）；UDP 上行不能睡（读循环与 worker 全入站共用），用 `ReserveN`，要等不超过 `ssUDPUplinkMaxDebt`（50ms）就记债立即放行，超过才 `CancelAt` 并丢包。不要改回 `AllowN`：下行跑满时桶一直在 0 以下，上行（DNS、QUIC 的 ACK）几乎全丢（`TestShadowsocksUDPUplinkPassesWhileDownlinkSaturated`）。
  - 域名目标按会话缓存最近一次解析（`ssUDPResolveTTL`，与 hy2 同值），没命中时另起 goroutine 解析、同一会话同时只解一个，期间的包丢弃（计 `udpDrops.resolve`），触发解析的那个包解析完补发（`TestShadowsocksUDPDomainResolve`）。这与建立期小队列不冲突：小队列只管上游 socket 建好之前，解析发生在上游建好之后的写上游一步。
  - 丢包按原因计在 `a.udpDrops`（pending、queue、rate、route、replay、resolve、downlink），只作诊断与测试，不上报。
  - 其余守卫：`TestOnlineDevicesWiringSSUDP`、`TestShadowsocksSamePortTCPAndUDPInterop`、`TestShadowsocksUDPDownlinkBurstWithoutUplink`、`TestShadowsocksIdleUDPSessionHeap`（1000 个空闲会话每会话存活堆 ≤16KB）、`shadowsocks_udp_lifecycle_test.go`（上限、空闲回收、删用户、关入站不留 goroutine）、`shadowsocks_udp_gaps_test.go`（NAT 后两个用户不串、换用户记录换会话与限速）。
- SS2022 按 SIP022 + SIP023（EIH）多用户（`shadowsocks2022*.go`），与面板的共用约定：
  - 配置 `password` = 标准 base64 的服务端身份密钥 iPSK（面板按节点派生、不存库），解出长度必须等于方法密钥长度，否则入站不启动；只认 `2022-blake3-aes-128-gcm` / `aes-256-gcm`。`2022-blake3-chacha20-poly1305` 没有身份头（SIP023 只定义 AES，sing 客户端带多段密码直接报 ErrNoEIH），按「不支持的加密方式」拒绝启动入站（`parseSS2022Spec`）。
  - 用户的 uPSK = SHA-256(`pandora/ss2022/user-psk/v1` || 0x00 || 小写 UUID) 取前 keyLen 字节（`ss2022UserPSK`，面板同算法，两边各有一条用例钉住同一组向量 `TestSS2022UserPSKVectors`）；用户表键是 blake3(uPSK) 前 16 字节，快照 copy-on-write、收包不加锁。客户端密码 `base64(iPSK):base64(uPSK)`。用户增删、限速、设备、流量、删人踢线与经典同一套（`ssUser` 复用，MasterKey 存 uPSK）。
  - TCP：`salt | EIH | 固定头 | 变长头` 全用定长读（不经 bufio）；EIH 用身份子密钥解出用户 hash，会话与响应用 uPSK。读块上限 0xFFFF（SIP022；写仍按 0x3FFF 分块）。响应头懒发：第一次 Write 把 salt、固定头（长度 = 首块数据长度）与首块数据一次写出，与 sing-box、shadowsocks-rust 一致；没写过数据就半关时补长度 0 的固定头加一个空块（sing-shadowsocks2 客户端按声明长度总读一块）。`ss2022Conn` 自带 CloseWrite。
  - UDP：分离头与 EIH 用 iPSK 直接 AES 解，EIH 与分离头明文异或得用户 hash，认不出的包在读循环快路径就丢（两次分组解密加一次 map 查找，不复制、不进慢路径）；有会话的包用会话预建的 AEAD 解（`ss2022UDPState`），没有会话的进慢路径派生密钥、建会话。服务端按 session id 路由，验证通过（窗口接受）的包来自新地址时 `roam` 换回包地址并换设备键（SIP022：客户端换网络会话不断），占不到设备就关会话。回包分离头与 AEAD 用 uPSK、包号从 0 递增、不加填充。快路径解包与下行编码每包 0 分配（`TestSS2022UDPOpenAndEncodeZeroAllocs`；scratch 由读循环持有：栈上数组传进分组密码接口方法会逃逸）。
  - 已知取舍：防重放窗口跟着会话走。会话因任何原因结束（空闲回收、删人、UpsertUsers 换用户记录、建上游失败、roam 或重新占设备时设备超限被取消）后，同一 session id 的下一个合法包会重建会话，新窗口从空开始，±30 秒内重放旧会话的包可能被再转发一次；只有能截获流量的一方做得到，后果是 UDP 包重复投递（sing-shadowsocks 会话被 LRU 淘汰后相同），不留墓碑、不跨会话搬窗口。能力矩阵的 Features（如 `2022-multi-user`）面板目前不消费，仅供说明。
  - 守卫：`shadowsocks2022_test.go`（向量、配置、多用户互通、大块、空响应、排空（含别的节点的 iPSK、篡改身份头）、删人踢线）、`shadowsocks2022_udp_test.go`（多用户、未知用户、超窗、重放与伪造来源 `TestSS2022UDPReplayDropped`、换地址、删人同时踢 TCP 与 UDP、名额、灌垃圾 `TestSS2022UDPGarbageFloodKeepsEstablishedSessions`、别的节点的 iPSK 与篡改身份头丢包、`TestSS2022IdleUDPSessionHeap` 每会话存活堆 ≤16KB，与经典一样经真 NativeCore 数据面量：测试平面只给 `net.PacketConn`，下行会常驻 64KB 阻塞读）、`TestOnlineDevicesWiringSS2022UDP`、基准 `BenchmarkSS2022UDPFastPath` / `OpenOnly` / `Encode`。
- VLESS / VMess 的 mux（XUDP）在 NativeCore 内实现。
- XHTTP 按请求判定角色（`xhttp.go` 的 `classifyRequest`），适配器只按 `XHTTPSession.Kind` 分派。auto（节点缺省）照 Xray 服务端逐请求收：不带会话的上行请求是 stream-one；带会话的 GET 是下行；带会话与序号的是 packet-up；带会话无序号的是 stream-up。Xray 的 auto 在 REALITY 上选 stream-one（有 downloadSettings 时选 stream-up），其余选 packet-up。
  - 会话型请求共用 `transport/xhttp/session.go`：一个会话只许一种上行，第二条 stream-up 回 409。
  - 未认证会话（协议层还没清掉读截止）按 `transport/xhttp/budget.go` 限会话数与待读字节，超出回 503。
  - 出错只回状态码，不写错误文本。
  - HTTP/3（`ServeH3` 普通 TLS、`ServeH3Reality`）的处理器外面套 `rejectH3RequestTrailers`（`transport/xhttp/server.go`）：读请求体时读到请求 trailer 就丢掉并报 `errH3RequestTrailer`，请求结束。quic-go 的 http3 在请求体的 Read 里解 trailer，只按压缩长度（`server_max_header_bytes`，缺省 8KB、可配到 1MB）设限（GHSA-vvgj-x9jq-8cj9）：11-30 在 orb 里实测，VLESS 认证之前每条流 8KB 的 trailer 解出约 150KB、不发 FIN 就一直占着，16 条连接 1440 条流 +215MB，随连接数线性涨；修后与不带 trailer 的对照持平。XHTTP 客户端不发请求 trailer。守卫 `transport/xhttp/h3_trailer_test.go` 的 `TestXHTTPH3RequestTrailerEndsRequest`（tls、reality 两个子用例）。
    - 这层只管占多久，管不了解码那一下占多大（trailer 解完它才看得到）。REALITY 一路的 fork 已有解码后上限（pdnd-forks 规则文件）；普通 TLS 一路走 apernet/quic-go 模块，v0.59 线没有修复：缺省 8KB 时峰值小，`server_max_header_bytes` 调到 1MB 时独立审查实测认证之前 16 条流 HeapInuse 峰值涨约 1.7GB（GC 后 1.4MB）。补上要升到 apernet 的 `v0.60.0-mod-rename` 及以后的分支（带解码后上限），DU3 先做这一项（deps-upgrade skill 第 9 节）；在那之前不收紧 `server_max_header_bytes` 的可配范围（用户 11-30 定）。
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

## Hysteria2 / TUIC 的 UDP 收发效率

QUIC 栈是 sagernet/quic-go（经 sing-quic 与 `internal/nativewire` 的 hy2 / TUIC fork），不 fork quic-go：整份 fork 要给 `connection.go`（3000 多行）加 800 行豁免，需用户授权；实验里「同步发送」「ACK 抽稀」对 TCP 没有收益。效率改动都在 quic-go 的公开接口之外：

- DATAGRAM 分片按连接的实际上限（`nativewire/dgram`）：用必然超长的缓冲调 `SendDatagram` 问上限（只比长度、不发包），缓存 1 秒；实际只用上限减 `AckMargin`（64）。不留余量时贴上限的 DATAGRAM 碰上带 ACK 的包装不下，quic-go 试 10 次就丢（`TestLimitSizedDatagramsSurviveBidirectionalTraffic` 去掉余量即红）。不要改回上游固定的 1197。
- 上行 UDP 转发（`datagram_udp.go` / `datagram_gso.go` 的 `hy2BatchWriter`）：同一目标、等长的连续包合成一条 UDP_SEGMENT（GSO）消息，经 `WriteBatch` 的 OOB 交给内核；iovec 直接指向各包不复制。私网拦截仍逐消息判定（一条 GSO 消息同一目标），被拒（EIO / EINVAL 等）时本会话关 GSO、从失败那条起逐条重发。只在 Linux，回归测试 `datagram_gso_linux_test.go`。
- Salamander 混淆在 Linux 上走 `batchSalamanderConn`：自己实现 quic-go 认的 `OOBCapablePacketConn` 与 `ReadBatch`，quic-go 才会照常 recvmmsg 批量收、GSO 发；GSO 写时逐段加盐、段长改为原段长 + 8。它不内嵌 `*net.UDPConn`，未混淆的收发方法一个都不透出。它的 `SyscallConn()` 只是给 quic-go 读侧批量用的：sagernet/quic-go 的 `v0.61.0-sing-box-mod.*` 线见到 `syscall.Conn` 就直接对 fd 发包，会绕过混淆发明文 QUIC，所以 quic-go 最高到 `v0.59.0-sing-box-mod.5`（这条线的最后一个 tag，相对 mod.4 不碰发包路径）、sing-quic 停在 v0.6.1（用户 10-21 定、11-30 放到 mod.5，详见 pdnd-forks 规则文件 hysteria2 / tuic 那条）；守卫是 Linux CI 的 `TestHysteria2SalamanderBulkTCPAndUDP`，darwin 测不出来。
- hy2 / TUIC 入站起来后检查 UDP 收发缓冲（`quic_socket_linux.go`）：pdnd 无 CAP_NET_ADMIN，受 `net.core.rmem_max / wmem_max` 限制拿不到 quic-go 要的 8MB，不足一半就 Warn 一次并提示 sysctl。上限由面板的节点安装脚本写进 `/etc/sysctl.d/90-pandora-native.conf`（16MB，面板 `panel/internal/module/fleet/service/pdnd_install.sh.tmpl` 的系统参数段），手工安装见 `release/README.md`；不要给 unit 加 CAP_NET_ADMIN。
- UDP 转发的出站 socket（`newHy2UDPUpstream`）固定申请 `hy2UDPSocketBuffer`（106496，内核记账与读回 212992，即常见发行版的 rmem_default、官方 hysteria 与 sing-box 不调时的大小）。rmem_max 8MB 档下申请 4MB 让 hy2 UDP 下行输官方 hysteria 5–6 个百分点，只改这一项即拉平；持续过载时大缓冲只多收注定在 QUIC 发送侧被丢的包。数据与理由写在常量注释里，改值要带同口径的复测数据。上游 socket 每会话一个，固定申请也让每会话的 udp_mem 记账不随机器的 rmem_default 膨胀。默认拦私网时经 `outbound.UDPBatchConn` 调缓冲，不拿裸 socket。
- 空闲的 hy2 / TUIC UDP 会话不常驻收发缓冲。
  - 下行（`datagram_downlink.go`）：冷态经 `internal/udprecv` 的收包器等 socket 可读，等待期间不占缓冲：`RawConn.Read` 的第一次回调只用 1 字节 MSG_PEEK 看有没有包、不借组，没有就交给 netpoller 等；叫醒后才借 2 包小组、非阻塞 recvmmsg。每次醒来「窥视落空 + 收到」两次系统调用、借还一次，与持有缓冲阻塞读（sing-box）同形状。
    - 冷态借小组先占冷态名额 `hy2DownlinkColdSlots`（16×GOMAXPROCS，4 核 64 组 8MB）：借到组就被调度挂起的会话会偶发地一下堆到几百个（VPC 1024 冷会话：250–720 组，RSS +60–120MB），靠减少借还压不住。冷态小组还组前不等 I/O（两包总能整包复制，写回在还组之后），等名额的会话不会被卡住的写回连累。这个前提由 `datagram_downlink.go` 的编译期断言钉住（预算 ≥ 小组包数 × `hy2UDPMaxDatagram`，单包上限是 ≥64 的 2 的幂），运行期守卫 `TestHy2ProbeGroupAlwaysFullyCopied`、`TestHy2DownlinkColdSlotsSurviveStuckWriteback`（名额 +8 个会话卡在写回时名额全空、别的会话照常写回），名额上限守卫 `TestHy2DownlinkColdSlotsBoundProbeGroups`。等名额不带 ctx、发生在 `RawConn.Read` 回调里，正因为持有方不等 I/O 才有界，别为此去掉断言。热态持组不占冷态名额（另有热态名额）。
    - 第一次回调就借组收（落空再还）：每次醒来借还两次，VPC 1024 冷会话时存货表排队、小组存货涨到 450–514 组（RSS +70MB），守卫 `internal/udprecv` 的 `TestReadyHoldsNoBatchWhileWaiting`（等待期间借 0 次、一次醒来借 1 次）。
    - 「上次收空了就跳过第一次回调直接等」会漏包：Go 的 netpoller 在 `RawConn.Read` 开始时清掉就绪标记（`poll_runtime_pollReset`），之前到的包不再触发（Linux 实测一轮 120 包只收到 85 包）。
    - 不要改回「阻塞窥视等包、再借缓冲收」（每次醒来三次，每 Gbps 多约 10% CPU），守卫 `TestHy2DownlinkRecvSyscallsPerPacket`（真 socket 数 `Receiver.Recvs`，冷态与中速每包 ≤2.05）。不要在回调里嵌套 x/net 的 ReadBatch（同一个 fd 的读锁，死锁）。Linux 上窥视也用 recvmmsg（vlen 1、1 字节、MSG_PEEK），不用 recvfrom：linux/386 没有 `SYS_RECVFROM`；CI 的 linux-race job 有「Cross-platform build and vet」一步钉住 linux/386、linux/arm、darwin、freebsd 的 vet 与 windows 的 build。来源地址有意不带 IPv6 zone（改前的 x/net 路径同样丢，理由写在 `udprecv.addrPort`）。
    - 醒来后小组连收两次都满才借 32 包批量组（三五包的小串不占 2MB，守卫 `TestHy2DownlinkSmallBurstStaysOnProbeGroup`）。冷态每次收完先把包复制成按长度分配的小缓冲、归还收包组再写回：写回在 QUIC 的 DATAGRAM 队列满时阻塞，零拷贝时每个卡住的会话占着 128KB；复制按实际占用的块封顶 `hy2DownlinkCopyBudget`（128KB）：sing 的 `buf.NewSize` 按 2 的幂分档（64B 起，到 64KB），`Cap()` 报的是请求长度，记账用 `hy2CopyBlockSize`（4097×35、16385×11 两档守着）。一次收到的大包超出上限时，剩下的占着收包组零拷贝写回，写完才归还收包组（批量组连同名额与份额，守卫 `TestHy2DownlinkLargeOverflowIsolation`），小组与批量组走同一段代码。每个卡住的冷态会话的常驻上限：hy2 单包 ≤4096，32 包恰好 128KB，复制不会超出；TUIC 单包可到 0xffff，复制 ≤128KB，另有全进程至多「批量名额」个会话各占一个 2MB 批量组（守卫 `TestHy2DownlinkStuckLargePacketsBounded`、`TestHy2BlockedUDPSessionHeap`）。冷态每秒不到 500 包，复制开销可忽略，热态仍零拷贝。
  - 进出热态用同一把尺子：一段 `hy2DownlinkWarmIdle`（100ms）的平均速率到每秒 500 包（`hy2DownlinkWarmMinPackets` 50 包）。段长 20ms 时段的起点落在包上，音频（每 20ms 一包）加视频（每 33ms 一串 12 包，合计约每秒 410 包）常有一段折算超过每秒 500 包，名额被占满（实测平均 62/64；「连续两段 20ms 都够」仍有 20/64）。守卫 `TestHy2DownlinkMixedAVStaysCold`、`TestHy2DownlinkPacedBurstStaysCold`、`TestHy2DownlinkPairedLowRateStaysCold`、`TestHy2DownlinkStaleColdCountDoesNotWarm`。热态省的是借还与复制（零拷贝），系统调用次数与冷态相同。
  - 热态名额 `hy2WarmLimit`（全进程一份 `hy2DownlinkWarm`，64×GOMAXPROCS 个，每用户 1/4）由会话带着（`hy2Downlink.warmLimit`）：同时处在热态的会话有上限，热态小组的常驻（含还回后留在存货里的）才有界；占不到的会话照常冷态收包。测试注入自己的名额，不替换全局变量（替换时别的会话还占着旧名额，归还会永远阻塞）。守卫 `TestHy2DownlinkWarmSlotsCapped`；生产入口 `hy2DownlinkUDP` 必须用共享的那一份，守卫 `TestHy2DownlinkUDPUsesSharedWarmLimit`。
  - 每次改读截止后都再看一次 ctx：回冷态清截止会盖掉收尾时 AfterFunc 刚设的截止，只能靠这次复查结束（守卫 `TestHy2DownlinkClearDeadlineRacesCancel`）。非阻塞收报读截止到点不是会话结束（`TestHy2DownlinkDeadlineDuringDrainKeepsSession`；真 socket 上非阻塞收走 `RawConn.Control`、不看截止，守的是处理）。上行用 `WaitReadPacket` 零拷贝等首包，凑批才借缓冲。
  - 借还走存货表（`datagram_stock.go` 的 `hy2Stock`）：借时有就拿、没有才新分配，还时一律收下，闲置后由后台回收，回收时长每张表各自定：下行收包组 5 秒（组大，高峰过后不久留），上行凑批缓冲 30 秒（探针量到：5 秒时每 7 秒一阵的上行每阵都重新分配，TotalAlloc 多 2–3 倍；上行组逐条分配、高峰占用小）。守卫 `TestHy2StockJanitorPerStockIdle`、`TestHy2StockTrimKeepsRecent`。不用 sync.Pool（按 P 存放、换 P 拿不回，GC 清一半），也不用定长空闲表（表满即丢、表空即分配，审查探针里 2 秒新分配 2425 组）。守卫 `TestHy2DownlinkBuffersNotReallocated`。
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

## UDP over TCP（`uot_serve.go`）
- AnyTLS 子流与 Shadowsocks（经典、2022）TCP 连接请求 sing UoT 魔术地址（v2 `sp.v2.udp-over-tcp.arpa`、v1 `sp.udp-over-tcp.arpa`）时，共用 `serveUOT` 桥到按包路由的 UDP（`uot_bridge.go`）；Fless / Fraw 的 UDP 子流（`relayStreamUOT`）读完自己的请求头后走同一个 `relayUOT`。流量按 UDP 负载记在这条连接的会话上，UDP 目标名额与 sing-mux 的 UDP 子流共用，限速用这个用户的桶，客户端关流即结束会话。Shadowsocks 的 TCP 请求头里魔术地址可带端口 0（sing、mihomo 都这么发），UDP 包里的目标照旧不许端口 0（`parseSSAddrOpt`）。Hello 声明 `ss_uot_v1`，面板据此决定订阅写不写客户端 UoT。
- 帧自己读，不用 sing 的 `uot.NewServerConn`：它先用 `net.ResolveUDPAddr` 把域名解析成 IP 再交出去，分流层拿不到域名（按域名拦截、按域名选出站都不生效，AnyTLS 原来就是这样）；域名解析失败时跳过还没读的长度与负载，整条流错帧断开；16 KiB 缓冲装不下的包让流悄悄结束。现在目标原样（保留 Fqdn）交给 `uotRoutedPacketConn`，Network 是 udp，先分流、再解析、再过私网拦截，与普通 TCP、UDP 一致；一帧整个读完才决定丢不丢，坏目标只丢这一个包；负载最长 65535。按 IP 写的规则（`ip_cidr`、`geoip`）只看本身是 IP 的目标，域名目标不先解析，同 TCP（UoT 发 localhost 不命中 127.0.0.0/8 的拦截规则，发 127.0.0.1 命中）；要不要改成解析后再匹配，是 TCP、UDP 一起动的事。解析域名时挑上游 socket 发得出去的那一族（`resolveUDPAddrFor`：直连出站对域名目标绑 udp4，系统解析常把 ::1、AAAA 排在前面）。
- 期限与回收：v2 请求头最多等 `uotRequestTimeout`（10 秒，到点关连接）；上行空闲 `uotDeviceIdleTimeout`（60 秒）先让出在线设备（`streamDevice`，再有上行重新占，占不到关流），空闲 `uotIdleTimeout`（5 分钟）关整条流，同原生 SS UDP。关流时同时关 `uotRoutedPacketConn`：取消上行在等的用户限速令牌与域名解析、关掉各目标的上游，否则上行卡在等令牌时 `relayUOT` 等它等完才返回；收尾时发不出去的包不当丢包上报。让出设备前在 `streamDevice` 的锁里按 lastUp 再查一次（上行先记 lastUp 再 `hold`），中间来了上行就不让，设备数满时正在用的流不会被别的地址挤掉。在线设备由调用方 enter 后建 `streamDevice`、defer `release`。
- 返回值：帧开头（一个字节都没读到）结束是正常收尾，返回 nil（Fraw 的承载流此时报 ErrUnexpectedEOF，同样算正常）；帧读到一半断开是 truncated，不认识的地址族是 protocol，请求头超时是 timeout，都交给 connErr；空闲回收与这边自己关连接不报。
- 守卫：`ss_uot_test.go`（经典 v1、v2，2022 v2，端口 0 边界）、`uot_route_test.go`（经真实 NativeCore：按域名拦截、按域名选出站、私网拦截、解析失败只丢一个包、v1 与 v2 及 v2 的 connect 模式、空闲先让设备再关流，AnyTLS、Shadowsocks 经典与 2022 各一遍）、`uot_serve_test.go`（坏帧、截断、16385 字节的包、请求头超时、等令牌时空闲照样收回 `TestServeUOTIdleWhileWaitingTokens`、Fless / Fraw 子流的 connect 模式与无目标拒绝 `TestRelayStreamUOTConnect`）、`TestStreamDeviceReleaseIdleRechecks`（让出设备前复查）。

## 分流规则匹配（`pdnd/route`）
- 规则编译一次（`CompileStrict`），每条连接都过一遍规则表，所以匹配不许随规则条数线性变慢。后缀超过 `smallSuffixMax`（16）条时查 map，次数等于域名的标签数；网段编译成排序合并的闭区间，按 v4、v6 分开二分（`index.go`）。小表照旧逐个比较，常见的几条规则不变慢。面板下发的规则集（`ruleset.go`，国家网段与域名分类展开后动辄上万条）用同一套索引，守卫 `ruleset_test.go` 的 `TestRuleSetIndexMatchesNaive`。
- 语义必须与逐个比较一致：后缀落在标签边界上，v4 映射的 v6 地址先还原成 v4 再查（Unmap 去掉 zone，所以带 zone 的映射地址照样按 v4 命中），之后仍带 zone 的地址不命中任何网段（同 `netip.Prefix.Contains`）；这个次序与改前的逐个比较一致，来源网段直接调 `contains`，不能先查 zone。守卫 `index_test.go` 的 `TestSuffixSetMatchesNaive`、`TestIPSetMatchesNaive`（随机网段逐条比对参考实现，另查每个网段的两个端点与端点外侧一个地址，含 v6 /63、/64、/65、/127 与 v4 映射，以及带 zone 的地址）与 `TestBigRuleSetMemory`（10 万后缀加 1 万网段，堆增量 ≤30 MB）。改了索引结构，用 `.github/scripts/bench-compare.sh -k route/match_bench_test.go` 比改前改后（`match_bench_test.go` 只用公开接口，能拷进基线）。

## 节点总带宽（`node_bandwidth.go`）
- 配置文档顶层 `bandwidth_limit_mbps` 在 `routedDataPlane`（统一出口）上给这个入站拨出的上游 TCP 连接与 UDP 会话套一个共用令牌桶（`nodeBandwidth`），上下行合计；与按用户限速叠加。桶在装入站时建（`applyInbound`、回滚的 `restoreInbound` 各一处），热换分流不换桶；`closeNativeInbound` 先 `bw.close()` 叫醒所有在等令牌的读写。
- 桶容量是 50 ms 的量（至少 16 KiB），低速率下也不攒出秒级突发。任意时长 T 内放出的字节不超过 rate·T + 2·容量 + 一个最大 UDP 包。
- UDP 从不等令牌：SS 经典与 2022 的 UDP 上行在全入站共用的读循环里同步写（`shadowsocks_udp_uplink.go`），在那里睡会卡住所有人的 UDP（改前实测：16 条 TCP 压满 8 Mbps 时 SS UDP 往返 p50 18 秒、SS2022 一个都回不来）。令牌不够时最多欠一个容量，再欠就丢包：丢掉的上行包 `WriteTo` 返回 0、不报错（与按用户限速丢包同口径；调用方按返回值记流量，丢的不计费），`ReadFrom` 丢掉接着收。
- TCP 一次取一块（step = 容量/4，上限 256 KiB），按到达顺序排队（`queue`，`bwTicket`）：只有队首按欠账算好的时长睡、醒来看余额，余额 ≥ 0 就整块扣下（可以扣成负数）、出队、叫醒下一个当队首；其余的只等「轮到自己」（`turn`），不睡定时器。所以 TCP 合计最多欠一个 step，与连接数无关；先来先得，最长等待是队里各块之和除以速率，一次写得多的不会被写得少的挤掉。队列空且余额 ≥ 0 时直接取、不排队。排队可被连接 `Close`、读写截止时间（含进行中改截止时间）、入站关闭打断，被打断的出队（不出队的话后面的永远轮不到）；每一轮先看连接或入站是否已关、截止时间是否已过，已终止就不取额度（入站关闭也在取之前查：只在等过一轮后才查的话，余额够时走快路径，入站关了照样交出 held、照样写出去）。
  - 改前所有在等的连接按同一时长睡、一起醒、抢锁先扣，每轮等于抽签：8 Mbps、64 条各写 12,500 字节时单次写最长等 4.7 秒（审查实测 6.7 秒），1000 条连接唤醒开销 4.5 核。改后 64 条最长等 0.80 秒、256 条 3.2 秒，与 x/time/rate 相同；1000 条 0.15 核。
  - 不用 x/time/rate：它的预约把 TCP 排到未来，UDP 只能跟着排（探针：16 条 TCP 排队时 UDP 最多等 50 ms 只收下 1/192 个包）或不排却仍按原定时间放行已排好的 TCP（超出上界），守不住「UDP 从不等、有 TCP 在等时拿一半」。
- 写先取后写，被打断时这一段没写出去也没扣。读先从底层读最多一个 step，再取额度；被打断时这次 `Read` 返回 0 和错误，读到的数据留在连接里（`held`，连同底层那次的错误），下次 `Read` 先取额度再按顺序交出（缓冲比 held 短时分几次交、每次前移），不丢不重复。连接关掉、入站关闭时 held 直接丢：没扣额度、没交给调用方，不计费；截止时间已过时不交出，撤掉截止时间后照常交。并发的 `Read` 由 `readMu` 串行（net.Conn 允许并发 Read），改截止时间、`Close` 不拿它，照样叫得醒在等额度的 Read。改前被打断照样把读到的交出去，反复设截止时间就能绕过上限（实测 32 条连接交出 1 MiB，上界约 20 KiB）。
- 有 TCP 在排队时，UDP 另受一个按 rate/2 回填的份额约束，单个用户灌 UDP 不能把整入站的 TCP 饿死。份额上下行共用：同一个用户把上行灌满时，回包也被份额挡掉大半（实测下行只剩约 0.01 Mbps），与拥塞丢包同语义，可以接受。
- 没配时 `limitTCP` / `limitUDP` 原样返回。包装故意不实现 `core.TransparentConn` 与 `RawUDPConn`：实现了 splice 和批量收发就会绕过桶。代价只落在配了上限的入站上：TCP 不 splice；hy2、TUIC 的上游不再是 `*net.UDPConn`，下行退回逐包 ReadFrom、没有 `udprecv` 的批量收包，每个 UDP 会话常驻一块 64 KiB 收包缓冲。实测（本机回环，200 个会话）：hy2 每会话堆 16 KiB → 79 KiB，TUIC 5 KiB → 35–68 KiB；单会话回显吞吐 hy2 约 710 → 720 Mbps（不变）、TUIC 约 645 → 555 Mbps（约 -15%）。
- `fless`、`fraw` 的严格白名单经 `base.IsConfigEnvelopeKey` 放行这个键（`TestStrictAdaptersAcceptPanelConfigEnvelope`）；旧节点端会整份拒收，所以面板对没声明 `bandwidth_limit_v1` 的服务器去掉这个键。
- 守卫：`TestNodeBandwidthSharedAcrossConnections`（经真实 `ApplyInbound` 的 Trojan，两条连接合计受限，配与不配两种）、`TestNodeBandwidthSurvivesRestore`（回滚恢复的入站照样限速）、`TestNodeBandwidthWaitInterrupted`、`TestNodeBandwidthDelInboundNotStuck`（等令牌能被打断）、`TestNodeBandwidthPacketConnNeverBlocks`、`TestNodeBandwidthSSUDPUnderTCPLoad`（经典与 2022：TCP 压满时 UDP 送达 ≥ 80%、p90 ≤ 200 ms、TCP 不超上限）、`TestNodeBandwidthSharedByTCPAndUDP`（TCP 与 UDP 同一个桶、TCP 不被饿死）、`TestNodeBandwidthCanceledReadsStayInBudget` 与 `TestNodeBandwidthCanceledReadDeliveredLater`（被打断的读不交出、下次按序交出）、`TestNodeBandwidthLargeWritesNotStarved`（大块写不被小块写挤掉）、`TestNodeBandwidthDroppedUDPNotBilled`（丢的 UDP 包不计流量，限与不限两组）、`node_bandwidth_wait_test.go`（按到达顺序取额度、被打断的出队、每条连接反复读并被打断时总量不超上界、连接关闭、入站关闭、截止时间已过时不交出 held，入站关闭后不写，并发 Read）。`TestNodeBandwidthWaitInterrupted` 的桶欠着 1 秒，去掉任一处唤醒（改截止时间、`Close`、入站关闭）都会红。

## 传输与订阅的对口

- gRPC 的 gun Hunk 帧（`transport/httpstream/grpc.go`）与 Host / `:authority` 比较不比端口（`base/host_match.go` 的 `RequestHostMatches`）都要和订阅渲染保持同一口径：写法与守卫测试见 subscription-render 规则文件。改了这两处，跑 subscription-e2e skill 实连一遍。

## 互操作测试门

- 三个构建标签都不进默认套件：`interop`（外部 Xray 的 xhttp/mkcp、sing-anytls 客户端）、`interop_mihomo`（需 `MIHOMO_BIN` 与 `MIHOMO_SHA256`）、`interop_external`（sing-box / Juicity / Naive，各需钉住哈希的外部二进制，`*_BIN` + `*_SHA256`）。
- CI 只以非 race 方式跑 `interop` 里的 Xray（XHTTP、VMess、REALITY+Vision）与 AnyTLS 两组：外部客户端自带数据竞争，Xray 在 -race 下还会崩在自己的 checkptr 上，不能进 race 套件（原因见 `anytls_client_interop_test.go` 文件头）。新加 Xray interop 测试要同步 `pandora-native.yml` 的 `-run` 正则。
