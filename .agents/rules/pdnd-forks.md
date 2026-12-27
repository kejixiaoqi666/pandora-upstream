---
globs:
  - "pdnd/internal/reality/**"
  - "pdnd/internal/realityquic/**"
  - "pdnd/internal/nativewire/shadowtls/**"
  - "pdnd/internal/nativewire/anytls/**"
  - "pdnd/internal/nativewire/hysteria2/**"
  - "pdnd/internal/nativewire/tuic/**"
  - "pdnd/internal/nativewire/vlessvision/**"
---

# pdnd 里 fork 来的第三方代码

## 上游基点

基点 = 初次导入（f1390b3）时的 fork 文件与上游逐个候选 diff（只比 fork 里有的文件，先把上游 import 路径换成本仓库路径），差异最小的那个。go.mod 里同名模块只给对照测试用，版本**不等于**基点（anytls 即是反例）。合上游时从这里的基点取「基点..目标」的 diff，合完更新本表并在提交说明写上目标 commit。

| fork 目录（pdnd/internal/） | 上游 | 基点 | 导入时相对基点的差异 |
|---|---|---|---|
| `reality` | github.com/XTLS/REALITY | commit 9234c772ba8f（2026-03-22，即 go.mod 的 `v0.0.0-20260322125925-9234c772ba8f`）；下一个提交 393f8de 把 `tls.go` 的 8192 缓冲改成 17KiB，fork 仍是 8192 | 164 行：删 `config.Show` 调试打印、`config.Clone()`、伪造 NewSessionTicket 的 `pskModeDHE` 判断、原生 REALITY 客户端字段、`QUICServer` 构造；独有 `handoff.go`、`quic_reality.go`、`reality_client.go` 等 |
| `realityquic` | github.com/apernet/quic-go 的 `v0.59.0-mod-rename` 分支（无 tag；master 停在 v0.51） | commit db4786c77a22（2026-02-17，即 go.mod 的 `v0.59.1-0.20260217092621-db4786c77a22`）；下一个提交 20e2c69 在 `connection.go` 多一行 `SetMaxDatagramSize`，fork 没有 | 114 行：约 20 个文件把 `crypto/tls` 换成 `internal/reality`、`connection.go` 的 `mtuDiscoverer != nil` 判断、`http3/transport.go` 改用 `standardTLSState`；独有 `http3/tls_state.go`、README |
| `nativewire/shadowtls` | github.com/SagerNet/sing-shadowtls | commit fcd445d33c11（2025-05-03，`v0.2.1-0.20250503051639-fcd445d33c11`，sing-box v1.13.14 同版本） | 0 行（逐字节一致） |
| `nativewire/anytls` | github.com/anytls/sing-anytls | **v0.0.11**（130d2e61b889）。go.mod 的对照客户端是 v0.0.13；v0.0.12 起上游把 `pipe/`、`skiplist/` 挪进 `internal/`，fork 仍是旧布局 | 9 行：`service.go` 口令查找加 `userAccess` 读写锁 |
| `nativewire/hysteria2` | github.com/SagerNet/sing-quic 的 `hysteria2/` | v0.6.1（907fec5e8e6b，2026-03-30；与 go.mod 一致） | 11 行：`service.go` 用户表读写锁、import 排序。只保留服务端：上游的 `client*.go` 与 `internal/protocol` 里只给客户端用的函数已删，合上游时这部分 diff 跳过 |
| `nativewire/tuic` | github.com/SagerNet/sing-quic 的 `tuic/` | v0.6.1（同上；单看 tuic 与相邻的 ec3b222、2afc335 并列，按 hysteria2 定） | 8 行：`service.go` 用户表读写锁 |
| `nativewire/vlessvision` | [sing-vmess 上游 vless 目录](https://github.com/SagerNet/sing-vmess/tree/v0.2.8/vless) 的 vision.go 和 constant.go，只取出站侧 | v0.2.8（升级 go.mod 时同步对照） | `tlsRegistry` 换成显式列举的 `tlsInternals`，支持 REALITY 与 metacubex/utls；用 `reflect.NewAt` 和 `FieldByIndex` 取 `input`、`rawInput` 的地址并校验类型 |

导入之后本仓库在基点之上的改动（合上游时要保住）：

- reality：d3119d3（拒绝的握手转发到 dest）、eb24309（Vision 切原始 socket）、c6291f8、09317d5；新增 `coalesce_test.go`。专属 short_id：`Config.ShortIdMark` 与 `short_id_mark.go` 的 `ShortIdAccepted`（开着时另认「名单里某个不超过 4 字节的 short_id + 4 字节非零码」），`handoff.go`、`tls.go` 两处 short_id 判定都改调它、`Clone` 带上该字段；合上游时这两处判定保持调 `ShortIdAccepted`。`authenticateHandoff` 认证通过后补 `c.serverName`（handoff 不走 processClientHello），`ConnectionState` 加 `ClientShortId` 字段并在 `connectionStateLocked` 填上（QUIC 侧拿不到 *Conn，XHTTP HTTP/3 靠它记专属 short_id）；合上游时保留这三处。守卫 `short_id_mark_test.go`、`kernel/reality_h3_test.go`。
- realityquic：137dcf1、bad0abf 改注释与链接。摘上游 quic-go v0.59.1 的 438abf0e4673（GHSA-vvgj-x9jq-8cj9，HTTP/3 trailer 解码后大小按 MaxHeaderBytes 设限并校验字段）进 `http3/headers.go`，基点不变；摘完该文件与上游 v0.59.1 只差 import 路径。整体合到含 v0.59.1 的上游时这一处取上游。守卫在 `kernel/transport/xhttp/h3_trailer_test.go` 的 `TestRealityQUICH3TrailerDecodedSizeLimit`（不经 xhttp 的拦截层，单测 fork）。
- shadowtls：f8173f0（认证前限时）；新增 `service_test.go`。
- anytls：8da0e00（超 64KB 拆帧、控制帧 deadline）；其中 `stream.go` 的 FIN 与 dieHook 顺序、`util/version.go` 版本串是从 v0.0.13 手工同步的，不是整体升到 v0.0.13。ad189f58（`service.go` 子流目标地址读不出时回 cmdSYNACK 中性失败再关流，上游直接 return、流滞留到会话结束；失败文字与 kernel 的 `errAnyTLSStreamRefused` 同一句）；新增 `service_test.go`。
- hysteria2：0b8a840、d7991ac、c8b3871、b525f86、17f7af1、1acb247、5daa37c（UDP 热路径、增量用户表、`dgram` 分片、空闲回收）；新增 `idle.go`、`salamander_batch_*.go`。8350c9e（并发 /auth：`authenticated` 改 `atomic.Bool`，认证在 `connAccess` 内判定、只成功一次，之后的 /auth 照旧回 233 但不改 `authUser`，`loopMessages` 只起一个；回归用例 `kernel/quic_dualauth_test.go` 的 `TestHysteria2ConcurrentDualAuthKeepsFirstUser`，靠 -race 抓）。3e0b2ef（`MaxIncomingStreams` 由 1<<60 改为导出常量 `ServerMaxIncomingStreams` = 1024，挡认证前 http3 每流一个 goroutine 的放大；守卫 `kernel/quic_preauth_hy2_test.go`）。cb75d0f（认证前约束：`handleConnection` 不再调 `http3.Server.ServeQUICConn`，改用公开的 `NewRawServerConn` 自己收流——控制流与 SETTINGS 与原来一样，单向流照旧交 `HandleUnidirectionalStream`，双向流在 `serveStream` 里先 Peek 帧类型再走 `dispatchStream` / `HandleRequestStream`；认证前每条请求流读请求头限时 `ServiceOptions.PreAuthHeaderTimeout`（缺省 10 秒，超时只拒那条流，`ServeHTTP` 与 `dispatchStream` 进入后撤掉）、未认证连接按空闲关 `ServiceOptions.PreAuthIdleTimeout`（缺省 75 秒，取 nginx keepalive_timeout；没有在途请求才计时，有请求在途的不关）、认证前在途请求上限 `preAuthMaxInflight`（32，多出的流 H3_REQUEST_REJECTED）、认证前 HEADERS 声明长度上限 `preAuthMaxHeaderBytes`（32KB，H3_EXCESSIVE_LOAD）；守卫 `preauth_test.go`、`preauth_idle_test.go`）。合上游时若上游改了 http3 的 `handleConn`，对照 `serveStream` 同步。GHSA-vvgj-x9jq-8cj9（sagernet/quic-go 的 v0.59 线没有修复）：`hy3_masque.go` 读 CONNECT-UDP 流时经 `masqueTrailerGuard`，读到 trailer（http3 把 DATA 之后的 HEADERS 当 trailer 解码，只按压缩长度 1MB 设限，实测每条流约 17MB、随会话常驻）就丢掉、收尾会话，并按 RFC 9114 4.4 当连接错误以 H3_FRAME_UNEXPECTED 关掉整条 QUIC 连接（攻击方每批流都要重新握手）；守卫 `TestMASQUETrailerEndsSession`（断言会话收尾、连接由服务端以 H3_FRAME_UNEXPECTED 关闭）。这层只管占多久，**管不了解码那一下的峰值**：实测 16 条流各带 1MB trailer，HeapInuse 峰值涨约 1.9GB。现在接受，因为 MASQUE 只在 HY3（`hy3_mode` masque / auto）里用，HY3 是实验协议、后台缺省隐藏、线上没有启用，且要有效口令。**HY3 放开之前必须先补上 MASQUE 的 trailer 解码上限**：sagernet/quic-go 的 v0.59 线到 mod.5 为止没有带修复的版本，v0.61 以后又被 Salamander 发送路径卡住，升依赖补不上；做法是 fork 一份 http3 摘上游 438abf0e4673（同 realityquic），或等 sagernet 出带修复的版本。伪装站一路（认证前、口令不对）处理器不读请求体，http3 不解 trailer，打不到。不靠调小 `http3.Server.MaxHeaderBytes`：它会进 SETTINGS 的 MAX_FIELD_SECTION_SIZE（现在与官方 hysteria 同为 1MB），探测方看得出。guard 依赖的 http3 内部行为见 pdnd-kernel-protocols 规则文件 XHTTP 一条；升到含修复的 quic-go 后这层可以删。HY3 tcp-fallback 的认证回调（`ServeTCPFallback` 的 `authenticated`，存在 `Service.fallbackAuthenticated`；`ServeHTTP` 的 hy2 认证与 `bindMASQUEUser` 在置 `authenticated` 并放开 `connAccess` 之后调 `notifyFallbackAuthenticated`，只对对端是 `*net.TCPAddr` 的连接：先认对端地址再读字段，UDP 那一路在 `Start` 之后就在认证、`ServeTCPFallback` 稍后才写字段，先读字段就是数据竞争，守卫 `TestFallbackCallbackNotReadByUDPSessions`），合上游时这两处认证成功的位置要保留调用。
- tuic：74d7256、c8b3871、b525f86、1acb247、5daa37c；新增 `idle.go`。1281aac（认证前不放大：`MaxIncomingStreams` / `MaxIncomingUniStreams` 由 1<<60 改为 1024；认证完成前单向流在 `loopUniStreams` 里逐条只读 2 字节头、认证流当场校验、Packet / Dissociate 流暂存到认证后再起 goroutine，双向流认证后才 Accept；单向流头按字节读、不再借 32KB 缓冲）；新增 `preauth_test.go`。同一提交顺带消掉上游的并发认证 panic（两条认证流各起 goroutine、都过「未认证」检查，第二次 `close(authDone)` 即 panic；回归用例 `kernel/quic_dualauth_test.go` 的 `TestTUICConcurrentDualAuthDoesNotPanic`）。91b6eec 加认证前暂存上限 `preAuthMaxParkedUniStreams`（64，超出即关连接；读完 FIN 的暂存流不再占流额度，不设上限会涨到认证超时）。 9b28a93（认证失败「unknown user」不再带 UUID：用户 UUID 就是口令；守卫 `authlog_test.go`）。合上游时 `service.go` 的 `loopUniStreams`、`handleUniStream`、`loopStreams` 冲突要保住这几点。
- hysteria2 / tuic 从 sing-quic 摘的上游修复（基点仍是 v0.6.1，不整体升 0.7）：7db04f8d（两边 `serverConn.Close` 关流后设过去的写截止，解开被流控卡住的 Write）、55132c73（tuic `writePacket` 的 udpStream 分支：会话 ctx 结束时设写截止）、2afc335e（hysteria2 `salamander.go` 两处 `password` 封住容量）。以后整体升到 0.7.x 时这三处与上游一致，冲突取上游。暂不整体升的原因：sing-quic 0.7.0 要 quic-go `v0.61.0-sing-box-mod.6`，`v0.61.0` 这条线 conn 带 `syscall.Conn` 就用 fd 直接 sendmsg，绕过 `salamander_batch_linux.go` 的混淆写（`SyscallConn()` 正是给读侧批量用的），没有公开钩子。quic-go 最高到 `v0.59.0-sing-box-mod.5`：这条线上游只有 mod.1 到 mod.5，mod.5 相对 mod.4 只加 `OmitMaxDatagramFrameSize`、`AssumePeerMaxDatagramFrameSize` 两个配置项，不碰发包路径。越过 mod.5 之前先解决发送路径：上游给出发送钩子或出漏洞时再升（登记在 deps-upgrade skill 第 9 节「需要人工跟进的依赖」）。
- hysteria2 / tuic 共同的（12-20，热升级后上一代关空着的 QUIC 连接，kernel 的 `outer_idle.go`）：`service.go` 的 `handleConnection` 建会话时 `ctx` 换成 `quiclife.WithConn(s.ctx, connection)`，处理器经 ctx 认出流与 UDP 会话所在的 QUIC 连接；`idle.go` 加 `udpPacketConn.LastActive`（空闲计时记下的最后收发时刻）。合上游时保住这两处，守卫 kernel 的 `TestCloseIdleOuterQUIC`（去掉任一处都红：没有前者内核认不出连接，没有后者 UDP 会话一直算在用）。

## 共同约束

- 保持上游的文件划分，不按本仓库习惯拆分、合并或重命名文件：为了能对照上游、合上游。`internal/reality` 与 `internal/realityquic` 因此整目录豁免 800 行规则（pdnd 根 `linelimit_test.go` 的 `lineLimitExemptDirs`）；目录改名或删除要同步那张表。
- 许可证文件原样保留：`internal/reality` 的 `LICENSE`（MPL-2.0，fork 自 XTLS/REALITY）与 `LICENSE-Go`（它本身基于 Go crypto/tls）两份并存；`internal/realityquic` 保留 apernet/quic-go 的 MIT `LICENSE`；`internal/nativewire/shadowtls` 保留 sing-shadowtls 的 GPL-3.0 `LICENSE`，连同上游的 README、Makefile 不动；`anytls`、`hysteria2`、`tuic` 各自目录下的 `LICENSE` 同样保留。
- govulncheck 看不到 fork：上游（或 crypto/tls、quic-go）出公告时，要人工到对应目录查同样的代码（对照表见 deps-upgrade skill 第 1 节）。

## realityquic（fork 自 apernet/quic-go）

- 存在的理由是把 TLS 事件接到 `internal/reality` 而不是标准库 crypto/tls。
- 从上游同步时只改 Go import 路径与 `go:generate` 的包路径；指向上游 issue / PR / wiki 的网页链接保持指向 quic-go 原项目（细节见目录内 README）。
- 目录内不带测试；升级后要重跑 `kernel` 的 `TestNativeRealityH3RoundTrip`。

## nativewire/shadowtls（fork 自 sagernet/sing-shadowtls）

- 唯一生产调用方是 `kernel/shadowtls.go`，只走 v3；v1/v2 与客户端只留给测试与对拍，不对外暴露。
- 本仓库加的改动是认证判定前限时（`ServiceConfig.HandshakeTimeout`）。限时原则：认证判定之前等对端的步骤按 HandshakeTimeout 超时；回落到诱饵、以及对外看起来就是诱饵会话的中继（v2 握手中继、v3 等首个 HMAC 帧）一律不限时——真站点不会 10 秒掐断空闲 TLS 会话，掐了就是指纹。守卫在 `service_test.go`（`TestServiceDecoyRelayOutlivesHandshakeTimeout` 等）。
- `DefaultHandshakeTimeout` 只是兜底，口径以 kernel 显式传入的 `inboundHandshakeTimeout` 为准。

## anytls、hysteria2、tuic（nativewire 下的另三个 fork）

- 边界与 `dgram/` 等自研包的区别见 `internal/nativewire/README.md`；生产调用方是 `kernel/` 里对应的适配器。
- 共同的本仓库改动是用户表的同步发布（热更新用户与认证读不竞争）；hysteria2 / tuic 的 UDP 路径改动多，合上游时冲突主要在 `packet.go`、`service_packet.go`。
- 改完要跑 `internal/nativewire/...`、`-tags interop` 的 AnyTLS 组（`TestAnyTLSNativeClientTCPAndUOTUDP`），hysteria2 / tuic 还要在 Linux 上（orb 即可）复测 UDP：批量收发与 GSO 只有 Linux 实现。
- 这几个目录不进 lint 与死代码检查：`pdnd/.golangci.yml` 的 `exclusions.paths`、`pdnd/.deadcode-ignore` 与本文件头的 `globs:` 各有一份同样的清单，新 fork 一个目录三处一起加。
