# Fraw：WebRTC 隧道目标与工程定稿检查表

状态：2026-11-14，动态 HTTPS 信令与 DataChannel 基础双端开发中；完整 wire v1 尚未冻结，预共享/媒体等目标未完成。面板继续预留。

## 1. 权威来源与名称

用户明确确认 Fraw 就是历史提交 `1c12e10d2` 的 `docs/protocols-development-handbook.md` 第三篇「WebRTC 音视频隧道」。历史资料位于 `refs/heads/claude/nervous-noyce-e608a3`。

- 对外协议标识为 `fraw`，与 `hy3` / `fless` 分开；不是根据 raw 字样推导的 FakeTCP 或 Raw Socket。
- 历史 `webrtc` 名称及 `webrtc://` 示例是来源，不代表当前发布格式；`fraw` 的配置与分享字段需明确版本，不能静默混认。
- 本工作树已有开发中 `frawwire`、`outbound/fraw.go` 与 `kernel/fraw*.go`；动态 HTTPS → DataChannel → TCP/UDP、半关闭、计量和撤销已通过隔离回环测试。已接统一核心与显式扩展导入，动态HTTPS/WSS另经独立Mihomo进程验收；尚未接默认入站注册及面板上线，预共享宿主分发/媒体仍未完成；`network=tcp/udp` 仍是面板占位，不能据此下发。
- 来源确认取代此前「尚无已核实命名契约」的结论，但不把旧手册当作无歧义的可执行规范。

## 2. 完整开发目标

| 范围 | 历史目标 | 实施要求 |
|---|---|---|
| 基础传输 | WebRTC ICE / STUN / DTLS | 复用成熟实现，固定依赖、许可与协议版本；不重写加密栈 |
| 信令 | HTTPS / WebSocket 交换 SDP | 身份认证、服务端信任、指纹绑定、大小/并发/速率限制、超时及撤销 |
| 预共享路径 | 订阅预置 ICE 凭据与证书指纹，减少外部信令依赖 | 用真实栈验证候选、角色、凭据寿命及协商参数；共享 ICE 密码不能替代逐用户授权 |
| 数据通道 | SCTP DataChannel | TCP 使用可靠有序语义；UDP 的有序/可靠策略独立定义，保留报文边界 |
| 媒体承载 | SRTP 音视频路径 | 明确真实编解码或私有载荷边界、RTCP/拥塞/重传及包预算，不能只塞任意字节就宣称可解码音视频 |
| 用户流量 | TCP / UDP 代理 | 目标确认、半关闭、取消、关联关闭、认证/撤销、计量/限速/路由接现有数据面 |
| 整形 | 可配置心跳与发送节奏 | 明确上限、空闲耗费和关闭策略，不无界填充、不承诺特定网络 QoS |
| 接线 | 统一核心、NativeCore、面板 | 两端真实互通后才声明实际能力；客户端平台集成另验 |

DataChannel 先贯通只是实施顺序，不等于完整媒体目标已完成。当前仓库只有 Pion RTP/RTCP/SRTP 传输底座，没有已接入的真实编码器/解码器；现有 `webrtc_probe_test.go` 只发送虚构 VP8 payload 并验证字节到达，不能证明可解码视频。本机媒体工具探测也没有 ffmpeg、GStreamer、Opus 或 VPX 编解码器。因此真实可解码媒体是当前阻断：不新增伪造 codec 头、不把 RTP 回环列为媒体支持；预共享、DataChannel 代理、配置门禁与独立对端仍可继续验收。

## 3. 不沿用的技术保证

- WebRTC 并不自动得到视频会议白名单、最高 QoS、无丢包或不可识别保证。
- SRTP 是媒体安全传输，SCTP/DTLS 是 DataChannel 承载；它们不是随意替换的同一层。
- SDP、证书指纹与 ICE 候选不能因为使用加密数据通道就省掉认证与绑定。
- 预共享 ufrag/password/fingerprint 的草图不等于完整 ICE/DTLS/SCTP 或媒体协商；禁止把全用户长期共用凭据当生产方案。
- STUN/TURN 不默认连接第三方服务；TURN 的部署、费用、凭据与出口权限不因本设计自动获得授权。

## 4. 共用底座与安全边界

- Fraw 有独立协议配置与共享线协议包；服务端薄适配进入现有入站注册表，客户端薄适配复用 `outbound`。
- 不强制把 Fless 的 AnyTLS 放进全部 Fraw 模式；复用会话协议须有实际需求和清晰承载边界，不增加重复复用层。
- 本地 SOCKS5、Windows 网络绑定、Android protect、限额、取消与诊断沿用 [统一契约](shared-contract.md)。
- ICE、STUN/TURN、信令、DTLS 与媒体 socket 及 DNS 均必须能经过受控网络注入；库内绕开保护的路径不能算平台支持。
- 未支持的组合显式拒绝，不换 HY3/Fless、不直连目标。秘密不进日志。
- 未完成对应模式互通前，不列入实际 features；产品类型整体就绪前面板仍保留上线拦截。

## 4.1 开发中信令契约（v1）

信令只在已校验服务端证书或钉扎的 HTTPS 中运行；测试可注入回环 TLS。首版动态信令使用两次 POST：`/challenge` 接受 `{"version":1}`，返回32字节随机 challenge（base64url）；`/offer` 接受 version、user、challenge、sdp、proof。user 是配置中的不透明用户标识，不是客户端自报设备身份。proof 为 HMAC-SHA256，密钥为用户口令的 SHA-256，输入是 `pandora/fraw/signal/v1` + NUL + challenge原字节 + SHA-256(user原字节) + SHA-256(SDP原字节)，编码为base64url。该 MAC 仅用于将一次挑战、用户和 SDP 绑定，不能代替 HTTPS 或 DTLS 指纹校验。

WebSocket 信令使用同一 HTTPS 来源的 `/signal`（WSS，子协议 `pandora-fraw-signal/1`），出站显式 `signaling=websocket`，缺省为 `https`，不自动回退。依次传输文本JSON：版本问候 → challenge → 同一SignalOffer → 同一SignalAnswer；消息上限128KiB、整体15秒，与HTTP共享32在途额度，跨来源/重定向拒绝，不启压缩。交换完成关闭信令，不关闭由Peer拥有的认证会话。目前交换完整SDP，不表示trickle ICE已支持。

挑战仅内存保存、30秒有效，最多1024个；验证时原子取走，错误 proof 同样消耗该挑战，重复请求不能触发两次建会话。无效身份/挑战/证明统一拒绝，不返回明细。请求最大128KiB、SDP最大96KiB、user最大256字节，严格JSON拒绝未知/重复键。认证成功之后再次检查用户是否仍有效，由实际会话 owner 处理撤销与关闭；仅有信令 MAC 不算完成用户会话生命周期。

## 4.2 开发中 DataChannel 请求契约（v1）

每个目标使用可靠有序的二进制 DataChannel（label=`stream`、protocol=`pandora-fraw/1`），通道里先发送 `[version=1:1B][command:1B][SOCKS格式目标地址]`。command=1 是TCP目标，command=2是UoT v2关联；TCP目标必须有有效地址与非零端口；UDP多目标关联可用0.0.0.0:0表示尚无初始目标，该标记不可拨号，后续每个数据报仍必须有有效目标与非零端口。UoT IsConnect=true不接受此标记。读取请求头最长10秒；不支持的版本/命令拒绝。UDP进入桥只确认本地授权，不宣称目标在线。

目标拨号成功或UDP授权进入桥后发送 `[version=1:1B][status:1B]`，0成功、1拒绝；不发送内部失败文本。之后复用两协议共用的 `internal/streamframe` 契约：kind=1＋uint16大端长度＋1–16384字节数据；kind=0＋长度0为单方向FIN；完整关闭中止当前通道，不能用DataChannel reset代替FIN。UDP数据在该字节流里按既有UoT v2编码，不重写其地址/包长格式。

每个 Peer 最多64条构造中、活动或等待通道，出站在调用Pion构造前占名额，与入站共享上限；满额/关闭不再构造新对象，Close等待在途Open退出。SCTP接收缓冲1MiB、单消息16384字节。未在15秒内完成 ICE/DTLS 建立的 Peer 主动关闭；`WaitConnected` 只在真实连接事件后成功，不能把 SDP 交换完成当作健康。单个请求取消只停止自己的等待，出站关闭才取消共享握手并等待收尾。信令服务端最多128条建立中或活动Peer；认证后改凭据/撤销会关闭对应Peer。

客户端要求显式 WebRTC 网络能力与1–16个远端候选IP白名单，缺失即拒绝；候选先还原IPv4映射地址再拒绝通配/组播/链路本地及重复地址。中立配置与扩展导入均拒绝任意层显式null，不让其静默变成缺省信令或信任参数。信令 endpoint 只接受无路径、凭据、查询或片段的HTTPS来源，显式端口必须为1–65535；默认验证证书链/主机名，也可显式使用叶证书DER的SHA-256钉扎，错误信任不得发送认证请求。默认不连接公共STUN/TURN。

这只定义动态信令 DataChannel 数据路径；预共享、媒体和整形仍为独立必验目标。

## 4.3 开发中预共享完整参数与宿主接线

预共享不是省略协商参数或复用全局ICE口令。`PreparePreshared` 保留本次候选对应的真实socket与DTLS私钥，生成可提前分发的完整描述；双方可在不交换SDP的情况下由Pion ORTC启动ICE/DTLS/SCTP。NativeCore薄适配已接入准备表、握手前用户会话登记与设备/计量/撤销，直接预共享真实TCP/UDP隔离链路已验；HTTPS短期分发与出站已接入开发中路径并经隔离Linux race三轮验收，仍不能当成可直接投放的订阅格式。跨对象消费与撤销由PresharedRegistry准备表拥有。

描述含version=1、非零32位小写hex scope/session、user、role、issued_at/expires_at、完整ICE参数/候选、DTLS角色与SHA256指纹、SCTP最大消息16384及proof。role固定controlling+DTLS client或controlled+DTLS server；只接受full ICE、1–16个宿主策略允许的UDP host候选（component=1，显式IP，非通配/组播/链路本地，无相关地址或TCP字段），不默认使用公共STUN/TURN。有效期最多300秒，允许签发时钟快5秒，到期关闭准备对象及会话。

proof使用HMAC-SHA256，key=SHA256(当前用户口令)，输入为 `pandora/fraw/preshared/v1`+NUL+按结构字段顺序序列化且proof置空的JSON，输出base64url。接收先限16KiB、拒绝重复/未知键与任意层null，再进行类型/地址/时间校验及恒定时间MAC比较；MAC不替代DTLS实际证书指纹验证。固定公开MAC向量已由Node标准crypto独立计算并由Go测试核对，输入与生成器见[vectors](vectors.md#8-fraw-预共享认证描述固定向量开发中)。当前Pion的候选protocol与DTLS role按数字1/2序列化，不是udp/client字符串；type为host字符串。该单例不代表全部JSON规范化或整体wire已冻结。

`Start`必须匹配双方scope/user/session及互补角色，只能在单个准备对象上调用成功一次；已取消请求不占资格、不关闭未使用对象，进入建链后的失败或取消则关闭且不可复用。建链总限15秒，未使用对象到期回收；子流复用现有Peer的可靠有序二进制通道、64活动/等待上限与公共请求/FIN/UoT约定。PresharedRegistry按scope/session持有跨对象一次性消费事实：最多1024条活动与结束记录、128个准备中或活动对象、每用户4个；旧对象结束或撤销后，session保留到描述失效，不能换对象重用。凭据由宿主lookup实时读取，Prepare不接受调用方提供口令；改凭据/删用户后必须Revoke，Revoke关闭准备和活动Peer。查凭据前后用常数空间撤销纪元拒绝越过撤销的旧准备请求，其它用户同期准备可能保守拒绝一次；关闭等待准备、启动和Peer清理任务退出。NativeCore接线仍须将用户发布与Revoke合成串行批次，并共用其设备与计量约束。

### 开发中短期可信分发

出站显式 `signaling=preshared`、`mode=datachannel`。服务端提供专用HTTPS路径：`/preshared/challenge`签发单次30秒挑战；`/preshared/prepare`验证请求后准备60秒controlled描述但不启动ICE；`/preshared/start`接收同session的controlling完整描述，验证/原子消费后启动ORTC；客户端随后每500ms以新挑战查询准备记录，撤销/删除/过期返回关闭并主动终止本地Peer。双方无需交换SDP，但这仍需要一次提前分发和一次激活，**不是离线长期订阅或零信令**。不能用该路径替代尚未实现的面板订阅分发。

请求字段按顺序为version、action、user、challenge、session、description（prepare省略）、proof。proof为HMAC-SHA256，key=SHA256(当前用户口令)，输入为`pandora/fraw/preshared-request/v1`+NUL+按结构字段顺序序列化、proof置空的JSON，raw base64url输出。每个操作各取新挑战，操作、身份、session与完整描述均绑定；错误证明消耗挑战。专用处理器最多32在途、1024挑战，继续使用128KiB HTTP读取边界、16KiB描述边界和TLS服务端身份验证，禁止重定向。

scope在宿主由SHA256(`pandora/fraw/scope/v1`+NUL+已作用域化入站tag)前16字节转小写hex派生；是入站命名空间隔离，不是新授权凭据。重启后的socket/证书/准备表不复原，旧描述不能激活新对象。准备Peer与动态Peer共用128名额，不额外允许另一份128；Registry仍保留1024记录/每用户4限制。HTTP来源使用socket端点，不信任X-Forwarded-For或ICE候选自报身份。

`local_candidate_ips`可选，只筛选客户端本地公布的1–16个IP；`candidate_ips`继续仅表示允许的远端候选。两者均先Unmap再拒绝通配/组播/链路本地/重复/zone。未配置本地筛选时使用平台可用接口（不包括上述非法类别）；服务端仍严格验证描述中的**每个**候选，不能通过混入一个合法候选放过其它地址。多网卡或隔离回环需显式筛选，不能为走通测试放宽服务端策略。不自动连接公共STUN/TURN，不声称所有NAT条件可用。

## 5. wire v1 必须补齐

1. 原生客户端/服务端角色、ICE-lite/full 选择、候选与多网卡策略、NAT/TURN 边界。
2. 认证信令格式、版本、挑战/重放处理、SDP 指纹绑定与会话寿命。
3. 预共享模式需要的完整协商参数、独立凭据、过期/撤销和失败语义。
4. DataChannel 通道划分、流 ID、目标编码、确认/错误/FIN/关闭、TCP 背压与最大消息。
5. UDP 关联与来源、地址和包边界、最大包、分片/重组预算/过期。
6. 媒体模式的 codec/私有载荷、RTP 序号/时间戳/SSRC、RTCP、丢包重传、重排与拥塞限额。
7. 两模式的状态机、取消/重试/断连/更新/网络切换/回收和资源上限。
8. 独立字节向量、成熟对端互通、真实 Mihomo TCP/UDP、错误凭据/指纹、撤销与重复连接负例。
9. 面板到节点配置、用户同步/计量、能力过滤、外部节点字段与版本矩阵。

## 5.1 当前阶段结论

- Fraw 的预共享宿主和开发中 HTTPS 短期分发已具备真实 TCP/UDP 代理链路；撤销由服务端准备记录与客户端 watch 共同收尾。
- 真实音视频不做：用户 11-15 定不引入 codec；媒体模式（5.2）是 SRTP 承载 + 整形，不是可播放视频，不声明 QoS 或不可识别能力。
- 11-15 起面板 stable、NativeCore 默认注册（按 `proto_fraw_v1` 门禁）；预共享描述不写入长期订阅。
- 20 次重复启停资源测试已通过 Linux race 三轮；动态信令下的跨机与 30 分钟并发 FD/RSS 已验（见 5.2 末尾）；预共享模式的跨机与独立对端仍未验。

## 5.2 媒体模式 v1（11-15 用户定「SRTP 承载 + 整形」，11-15 实现）

- 定义：用户 11-15 定不引入 codec。媒体模式 = 把代理数据放进 SRTP 加密的 RTP 视频包，外部只看得到 RTP 头、RTCP 与包长 / 节奏；**不是可播放的视频**，对外如实说明。
- SDP：只协商一条 VP8 视频收发（sendrecv），**不带 DataChannel / SCTP 的 m-line**，抓包看到的是一条普通视频通话；DTLS-SRTP 由 WebRTC 完成，指纹、ICE 与现有信令（HTTPS/WSS 挑战认证、完整 SDP）不变。
- 承载：每个 RTP 包载荷 = 1 字节 VP8 载荷描述符 + 一个 SCTP 包。SCTP（pion/sctp）跑在这条 RTP 双向通道之上，MTU 1100，负责可靠、重传、拥塞控制；SCTP 之上照旧是 pion/datachannel 的 DCEP 通道，标签 `stream`、协议 `pandora-fraw/1`、64 名额、请求帧与 TCP/UDP 语义与 DataChannel 模式完全相同（复用 channelConn 与 streamframe）。
- RTP 头：PT 取协商的 VP8，SSRC 由轨道给，序号逐包递增，时间戳 90 kHz、按约 33 ms 一帧前进，一帧的最后一个包置 marker；描述符 S 位标帧首包。RTCP 用 Pion 缺省拦截器（SR/RR、NACK、TWCC）正常收发。
- 整形：每 Peer 一个有界发送队列（1024 包），按帧节拍发出；一帧没有数据时发一个小的填充包（描述符 N 位置 1，接收端丢弃），保持视频式的连续包流；队列满时写阻塞（背压给 SCTP），不丢 SCTP 包。11-16 起（用户定 B3，方案见 `docs/perf/2026-11-16-fraw-idle-power-plan.md`）：连续 1 秒没有数据，填充降到每秒 1 个（像关了摄像头的通话），一有数据立即发出并恢复 30 fps；只改本端发送节奏，线格式不变，新旧两端可混用。
- 空闲回收（11-16，两种模式都适用）：Peer 上通道数（活动、待打开、打开中）连续为 0 满时长就关闭整个 Peer，停掉 ICE 保活与 RTCP。客户端 1 分钟，下次请求重新信令建链（拿到会话正好被回收时换新会话重试一次）；服务端 5 分钟，兜住不回收的旧客户端。`PeerOptions.IdleTimeout`，不进面板。
- 能力：节点实现并验收后才报 `fraw_media_v1`；面板 `mode=media` 只在服务器全部在线实例报了它时可选；客户端 features 只在实现后列 media。没有该能力不得回落到 DataChannel 模式冒充媒体。
- 不保证：不保证任何 DPI 都识别为视频；包长分布只做帧节拍与填充，不模拟真实编码器的码率曲线。
- 实现（11-15）：`pdnd/frawwire/media.go`（VP8 MediaEngine + 缺省拦截器、`mediaConn` 包式 net.Conn 与帧节拍/填充）、`media_peer.go`（发起方 sctp Client / 应答方 Server，连接建立后 15 秒内建不成关联即回收；datachannel Dial/Accept 复用 64 名额与 channelConn；`sdpMatchesMode` 要求对端 SDP 与本端模式一致，媒体恰好一条视频、DataChannel 只有 application）。`PeerOptions.Media`；预共享路径拒绝 Media。节点 `mode=media` 入站只接媒体 offer；出站 `mode=media` 只许 https/websocket 信令；客户端 features 列 `media`；Hello 报 `fraw_media_v1`。
- 已验（11-15，Go 1.26.10）：两真 PeerConnection 媒体模式 8 路并发各 128KB 往返、SDP 无 application、两端都收到对端视频轨；模式不一致协商失败；kernel 真实 NativeCore `media-outbound`（HTTPS）与 `media-core-websocket`（统一核心 + WSS；11-16 统一核心删除后改为直接出站的 `media-websocket`）TCP FIN/拒绝/UDP 64/1200/3000/计量/撤销；frawwire 全包、kernel fraw 相关、outbound fraw Linux race 三轮 PASS（hk-bage9）。跨机（11-15，香港两台测试机，面板真实生成的配置与订阅）：DataChannel 与媒体模式 TCP/UDP 三轮 PASS；30 分钟每端点 2 路并发 TCP 成功率 99.94%（DataChannel）/ 99.62%（媒体），UDP 全通，结束后节点 FD/UDP 回到起始以下。失败都是下行提前结束：上行半关闭后转发的 1 秒单向收尾撞上 SCTP 最小重传 1 秒。已修：Fraw 子流向转发声明 5 秒单向收尾下限（`core.HalfCloseFloor`），节点与客户端两侧都生效，修后同条件 10 分钟 0/9420。独立对端（11-15）：aiortc 1.15.0（Python 的 ICE/DTLS/SCTP 实现）加按本合同自写的客户端，跨机连 DataChannel 模式节点，TCP 双向内容摘要、并发、UDP、目标拒绝通过。独立实现须遵守 answer 的 `a=max-message-size:16384`（帧头连负载整条消息不超过 16384，超出节点关通道）；aiortc 只等本端方向重置就复用流号（RFC 8831 §6.7 要求两向都重置完），偶发新通道打开超时，不复用流号即全部通过。媒体模式没有第三方实现可对。未验：浏览器对端（本机 Chromium 试过，被测试环境的本机 TUN 挡在 DTLS 阶段）、抓包形态评估。

## 6. 完成边界

协议来源已确认。上述模式分别完成实现、安全验证、真实流量与资源验收后，才能称 Fraw 完整落地。构建成功、WebRTC 连接建立或 DataChannel 回声单测都不能替代完整验收；平台 App、TUN、发布与线上部署须分别记录事实。
