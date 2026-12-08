---
globs:
  - "pdnd/kernel/accept_*.go"
  - "pdnd/kernel/source_slots.go"
  - "pdnd/kernel/source_guard*.go"
  - "pdnd/kernel/fless*.go"
  - "pdnd/flesswire/**"
  - "pdnd/kernel/hysteria2_tcpfallback*.go"
  - "pdnd/kernel/hy3_tcpfallback_test.go"
  - "pdnd/kernel/native_transport_server.go"
  - "pdnd/kernel/inbound_*.go"
  - "pdnd/kernel/probe_*.go"
  - "pdnd/kernel/*_fallback.go"
  - "pdnd/kernel/naive*.go"
  - "pdnd/kernel/reality_*.go"
  - "pdnd/kernel/shadowtls*.go"
  - "pdnd/kernel/replay_filter*.go"
  - "pdnd/kernel/vmess_auth*.go"
  - "pdnd/kernel/shadowsocks2022_tcp.go"
  - "pdnd/core/mieru/listener.go"
---

# NativeCore 数据面：接客、认证失败的回落与防重放

`pdnd-kernel.md` 的子领域（总则与其余子领域的索引在那份）。

## 接客骨架

- TCP 类入站的 accept 循环一律走 `accept_loop.go` 的 `runAcceptLoop`（RealityListener 也是）。传进去的 handle 必须立刻返回：循环里只登记连接、起 goroutine，TLS / REALITY 握手一律放在连接自己的 goroutine 里。否则一条只连不说话的连接能让整个入站在握手超时内接不进新连接（`accept_silent_test.go`）。
- Accept 出错：done 关或 `net.ErrClosed` 即退出，其余一律退避重试（5ms 起翻倍、封顶 1 秒，不区分 Temporary）。不退避会在 EMFILE 时空转跑满一核，出错即退会让入站永久停止接客（`TestAdapterAcceptLoopsBackOffOnEMFILE`、`TestRealityListenerSurvivesEMFILE`）。
- 认证前名额（`source_slots.go` 的 `sourceSlots`，满了踢最老的，同源先于全局）：fless 用户入口每个入站 1024 条、同一来源（IPv4 地址、IPv6 /64）64 条（`flessPreauthMax`、`flessPreauthPerSource`）：全局是同源的 16 倍，占满全局至少要 16 个来源；不按 /24、/48 再聚合一级（会连累同一 CGNAT 段里的正常用户，与面板挑战接口同一取舍）。实测每条认证前连接约 27KB（堆加协程栈），占满约 28MB。认证完成即归还：对称模式在首个子流认过用户时（`fless_session.go`），非对称在票据准入后，内部链入口看不到票据，在 owner 回出准入应答 `{1,0}` 时归还（`EntryRelay.Forward` 的 `admitted`；拒绝的应答 `{1,1}` 不归还），已在收发数据的转交会话不在名册里、挤不掉（`TestFlessRelayEntryKeepsAdmittedSessionUnderFlood`）。已认证的连接不占名额、入口不设总数（`active` 只给 Close 用）。内部链 owner 端口不占这份名额，另有两份全局 1024、满了踢最老的名额：`ownerPreauth` 管 mTLS 握完之前，按对端地址，同源 256（`flessOwnerPreauthPerSource`：经入口转来的连接对 owner 都是入口这一个地址，节点重启或抖动后大批客户端同时重连，同源 64 会让它们在握 mTLS 时互相踢掉；全局不变，不给不带凭据的人新口子）；`ownerPending` 管握完、读到转交头之后到准入之前，按转交头里的原始来源，同源 64（`OwnerRelayHooks.Pending`）。回出 `{1,0}` 才计入 `OwnerRelay` 的 512（`ownerRelayMax`，只数已准入的）；不靠调大 512 来补，入口一多它总会小于各入口认证前名额之和。owner 端口要公网可达，不带凭据的连接、经入口转来不发票据的空连接都挤不掉已准入的路径（`TestFlessOwnerRelayHandshakeSlotsPerSource`、`TestFlessOwnerRelayAdmitsUserUnderRelayedFlood`）。已知取舍：转交连接到 owner 都来自入口这一个地址，同一入口同时在握 mTLS 的超过 256 条时会互相踢掉握手。flesswire 非对称协商另有兜底：全局 4096、同源 256、拒新（`asymmetricPendingMax`、`asymmetricPendingPerSource`）；入口转交 `EntryRelay` 总数 4096。拒新的兜底都要大于宿主踢最老的名额之和（一个来源可同时占用户入口与 owner 未准入各 64 条）并留余量：被踢的连接要等它的协商退出才归还，同源兜底与宿主同源上限相等时，新来的会在踢掉最老的同时自己被拒。同源 64 是每用户会话上限 16 的 4 倍：一个客户端一下开满会话、每条还有上行与迁移，NAT 后面还有别人，同源 16 没有余量；这个数暂时没有实测数据支撑。守卫 `TestFlessPreauthSlotsEvictOldestPerSource`、`TestFlessRealTCPUDP`（会话建立后名额为 0）、`TestAsymmetricServerPendingPerSource`。
- HY3 tcp-fallback 的 TCP 入口（`hysteria2_tcpfallback.go`）分认证前、认证后两段计名额：认证前每入站 1024 条、同源 16 条（`hy3TCPFallbackMax`、`hy3TCPFallbackPerSource`），满了踢最老的（前言公开、TLS 不要凭据，拒新会被不带凭据的人锁死）；QUIC 之上的 Hysteria 认证成功时，hysteria2 服务经 `ServeTCPFallback` 的回调（只对这一路、对端是 `*net.TCPAddr` 的连接）把这条 TCP 连接挪出认证前名册，改按用户计，每用户至多 16 条（`hy3TCPFallbackPerUser`），多出的当场关。每条连接的 goroutine 经 `goGuardedConn`。`hy3wire.TCPPacketMux` 收到的帧一概不续空闲期限（90 秒），只有服务端往这条连接回包（`WriteTo`）才续：这一层解不开 QUIC，QUIC 服务端只给认得的包回包，空帧、垃圾都不回。守卫 `TestHY3TCPFallbackPerSourceCap`、`TestHY3TCPFallbackPerUserCap`、`TestTCPPacketMuxEmptyFramesDoNotExtendIdle`。
- `core/mieru/listener.go` 有一份同值的退避参数：kernel 依赖 core/mieru，那边不能反向引用，改一处要同步另一处。
- 握手限时：普通 TLS 用 `inboundHandshakeTimeout`（10 秒，`withHandshakeDeadline` / `serverTLSHandshake`），REALITY 握手 worker 15 秒。Close 打断的握手不算失败、不上报。ShadowTLS 组合入站把 `inboundHandshakeTimeout` 显式传给 `nativewire/shadowtls`，只限认证判定之前，判定后的诱饵中继不限时（原则见 pdnd-forks 规则文件）。
- 全部 HTTP 承载（WebSocket、HTTP Upgrade、gRPC、XHTTP、Naive）的 `http.Server` 只经 `newInboundHTTPServer` 构造，靠它的 `ReadHeaderTimeout` 给 TLS 握手与请求头限时；不要直接 `&http.Server{}`（`TestInboundHTTPServerBoundsHandshake`）。它还设 `IdleTimeout`（`inboundHTTPIdleTimeout`，取回落的 `neutralHTTPIdleTimeout` 即 nginx 缺省 keepalive_timeout 75 秒，探测方看不出入站与回落的差别；不做配置项）：只在没有在途请求时计时（HTTP/1 两个请求之间、h2 没有活动流时，到时发 GOAWAY 再关），gRPC / Naive CONNECT / XHTTP 的长流与劫持后的 WebSocket / HTTP Upgrade 会话不受影响。不设时握完不开流的 h2 连接与 keep-alive 连接永不回收。守卫 `inbound_http_idle_test.go`、`TestInboundHTTPIdleTimeoutMatchesFallback`。
- HTTP/2 一律用 net/http 自带的实现，协议集经 `http.Server.Protocols` 设：gRPC 与 XHTTP 用 `inboundH2Protocols`（TLS 上按 ALPN 走 h2；明文与 REALITY 解出的流按 prior knowledge 认 h2 前言；不认 `Upgrade: h2c`），Naive 开 HTTP/1 与 h2。明文 h2 要求连接不是 `*tls.Conn`、也没有返回 `tls.ConnectionState` 的 `ConnectionState()`：fork 的 `reality.Conn` 返回的是自己的类型，给它加这种方法会让 REALITY 上的 gRPC / XHTTP 全断（守卫 `reality_grpc_test.go` 的 `TestNativeRealityGRPCXrayClient` 与 `reality_xhttp_interop_test.go`）。唯一例外是探测回落的 h2（`serveFallbackHTTP`）仍用 x/net 的 `ServeConn`：net/http 对非 `*tls.Conn` 只能走明文 h2，要等齐客户端的 24 字节前言才发 SETTINGS，与真 Go 服务端（握完就发 SETTINGS）不同，探测方发半截前言就分辨得出。net/http 的 h2 不带 `NO_RFC7540_PRIORITIES` 设置项（与 Go 1.26 标准库服务端一致），回落仍带，升 Go 1.27 时一并收敛。守卫 `inbound_h2_fingerprint_test.go`（TLS 入站与回落先发 SETTINGS、明文不认 h2c 升级）。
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
- SS2022 的 UDP 不查 salt（每包没有 salt），按 SIP022 每个会话一个客户端 packet id 滑动窗口（sing-shadowsocks2 导出的 `SlidingWindow`，读循环与慢路径 worker 都会查同一会话，`winMu` 保护），每包另查时间戳 ±30 秒；窗口拒的包计 `udpDrops.replay`。会话按 session id 路由（见 `pdnd-kernel-shadowsocks.md` 的 UDP 一条）：会话在时，伪造来源重放一个合法包会落到同一个会话的窗口上被拒，不会另建会话；会话因任何原因结束后重建，窗口从空开始（见 `pdnd-kernel-shadowsocks.md` 的 SS2022 一条的已知取舍）。
- 旧版 Shadowsocks AEAD 的 UDP 每个认证通过的包都查 salt，用单独一张同类型的表（`shadowsocks_udp_replay.go` 的 `sharedSSUDPSaltBloom`，块 1<<12 起、上限 1<<21，总量约 15MB）：UDP 每包一条，与 TCP 共用会把 TCP 的保留期挤短。1 万包/秒时保留约 7 分钟，估算写在常量注释里。
