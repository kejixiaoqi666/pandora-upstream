---
globs:
  - "pdnd/kernel/shadowsocks*.go"
  - "pdnd/kernel/ss_uot_test.go"
  - "pdnd/outbound/shadowsocks*.go"
---

# NativeCore 数据面：Shadowsocks（经典 AEAD 与 2022）

`pdnd-kernel.md` 的子领域（总则与其余子领域的索引在那份），原属「协议实现约定」。

## 协议实现约定：Shadowsocks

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
