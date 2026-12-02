# Fless 设计收敛与定稿条件

状态：用户已确认完整功能方向，工程 wire v1 尚未冻结。本工作树已有开发中的 standard/asymmetric 三carrier共享层、入站与出站，同owner显式下行迁移已有真实安全链路证据；跨机等完整目标未完成，面板仍预留，不能称为全功能落地。

2026-11-14 用户要求优先完整开发 Fless/Fraw；历史账本已核实设计定稿 `d9cc19377` 与下行补充 `e5e230c29`。完整目标保留 TCP 443 + REALITY、ftps/webdav/direct、AnyTLS/UoT、standard/asymmetric、上下行独立票据、下行迁移及可选首包分写。工程上须纠正旧文档的 HMAC/HKDF 混称、HTTP 207 升级和绝对抗关联保证，不能因此擅自删减功能目标。

## 0. 已核实的设计与源码来源（补充核对）

本仓库历史分支 `refs/heads/claude/nervous-noyce-e608a3`，核对时 HEAD=`06ffcfda4`，包含：

- `docs/fless-reality-asymmetric-design.md`：Fless 专项设计，强调双端 REALITY 443、carrier 收编和非对称上下行；是功能设计来源，不等于无歧义的可互通 wire 规范。
- `pdnd/kernel/fless.go`：早期 FTPS 文本外壳 + AnyTLS 服务端适配器。
- `pdnd/kernel/fless_relay.go`、`pdnd/cmd/fless-lab/main.go`：独立实验用的连接配对与双向桥。
- `fless_loopback_test.go` 等测试源码：有 explicit TLS + AnyTLS 回环测试及实验室路径；本次只读检查，未重跑该分支测试，不声称现阶段仍通过。

### 源码与新设计的差异

| 项 | 已读源码行为 | 规范处理 |
|---|---|---|
| 端口 | 接受 1–65535，不强制 443 | 与设计冲突保留待定，不能借文档改现有规则 |
| 外层 | `security=tls`（缺省）或 `reality` | 后续目标为 REALITY，但旧样稿不等于该目标已收敛 |
| TLS 模式 | `mode=explicit` 缺省；REALITY 只收 implicit | 与面板 `ftps_mode`/缺省需明确转换及迁移 |
| carrier | `handleAccepted` 总进入 `ftpSession` | 尚未看到 direct/webdav 的选择分支，不宣布支持 |
| FTP 文本 | USER/PASS 回固定应答，PROT P 后交 AnyTLS | 文本 USER/PASS 不是用户认证；真实用户认证由内层 AnyTLS 完成 |
| 用户凭据 | AnyTLS 的 Name/Password 均使用用户 UUID | 不能改写成 PASS(DeviceKey) 已认证；需锁定 AnyTLS 字节协议 |
| 目标与计量 | AnyTLS 子流经 DataPlane.DialTCP、用户会话/限速/在线计量 | 可复用服务端薄适配思路；不据此宣称 UDP/UoT 已接通 |
| UDP | 未见专门 UoT 处理分支 | 需补独立 UDP 接线与互通证据 |
| 配对 | Relay 按 sessionID 等另一连接，再双向 io.Copy | 不等于带方向票据的上下行拆分/下行迁移 |
| 实验入口 | `fless-lab` relay 从一行文本读 ID 后 Pair | 非生产认证通道，不用于证明安全票据实现 |
| 非对称扩展 | 未见 UpTicket/DownTicket 验证、carrier/topology 调度 | 不能将后期设计功能标为代码已实现 |

未合入本分支、不直接迁入历史代码，也不改其它工作树。复用前需按当前服务端的握手限时、资源上限、分层与用户撤销约束重新审查。

## 1. 已有意图，不等于已验证实现

现有面板预留/历史设计表达了：

| 维度 | 已有意图 | 尚不能据此承诺 |
|---|---|---|
| 产品名 | `fless` | 官方 Mihomo/sing-box/Xray 原生识别 |
| 基础承载 | 用户已定 TCP + REALITY，产品端点 443 | 端口本身获得特殊 QoS，或所有目标站都兼容 |
| 会话复用 | 旧设计倾向复用 AnyTLS 会话 | 自定义载荷天然兼容原版 AnyTLS |
| carrier | `direct` / `ftps` / `webdav` | 后两者属于标准 FTP/HTTP 隧道且与任意服务互通 |
| topology | `standard` / `asymmetric` | 上下行跨地址自动配对、无损迁移或不可关联 |
| fragment | 客户端首包分写开关 | TCP Write 与线上分段一一对应、避免网卡合并或普遍有效 |

历史已确认的产品目标是 443，并非仅推荐。现有预留表单及旧样稿仍允许普通端口，属于待修正差异；正式实现时同步 schema/服务端/客户端，并明确回环测试的独立端口装配，不能用测试端口放宽产品配置规则。

## 2. 实施顺序（不缩减完整交付范围）

先定义并打通 **standard + direct**：

```text
TCP -> REALITY 已认证连接 -> 已选定的会话协议 -> 目标 TCP/UDP
```

- 先明确复用哪一个 AnyTLS 版本/实现，还是定义自有会话；两者只能选一种权威 wire contract。
- 若复用现有 AnyTLS：引用具体 upstream/fork 基线与帧定义、padding、认证、UoT 版本、握手顺序，不复制改造出一个同名不兼容版本。
- REALITY 只负责外层握手，不能用它替代多用户身份与面板账户授权；用户认证、设备键、计量仍走现有节点数据面。
- `ftps/webdav/asymmetric/fragment` 与下行迁移均属于完整目标；对应语义和测试完成前不得宣称支持，也不能以首条 direct 路径通过替代完整交付。

## 2.1 本批共享编解码契约（开发中，尚未接入产品）

- carrier 在 REALITY 认证后的流内执行，握手总期限默认 10 秒，受调用方更短截止/取消约束；失败关闭该物理连接。FTP 外壳行 ≤4096 字节，HTTP 头总计 ≤16384 字节，均要求 CRLF。
- direct 不添加外壳字节。ftps 固定 `220 Service ready` → `USER anonymous`/331 → `PASS anonymous`/230 → `PBSZ 0`/200 → `PROT P`/200；匿名文本不是用户认证，随后仍由 AnyTLS 验证用户凭据。
- webdav 先 `OPTIONS /webdav/ HTTP/1.1`，服务端回 204、`DAV: 1`、空正文，再 `CONNECT /webdav/ HTTP/1.1`，服务端回 200 后进入隧道。双方拒绝非空正文、Transfer-Encoding、错误方法/路径/版本；207 不表示隧道成功。这是有 WebDAV 能力发现的私有 CONNECT 承载，不宣称标准 WebDAV 服务器原生支持 Fless。
- 目标确认/方向 FIN 使用 AnyTLS 子流内的 Fless v1 封装，不改 AnyTLS 的 cmdFIN：服务端在目标拨号成功后发送 `[version=1:1B][status:1B]`（0 成功、1 拒绝），失败不带远端错误文本；UDP 的确认仅表示允许进入 UoT 桥，不证明目标在线。无初始目标的多目标关联规范化为0.0.0.0:0（只作关联标记，不拨号）；UoT IsConnect及实际每包目标仍要求有效地址和非零端口。
- 确认后的两个方向各自发送 `[kind:1B][length:2B big-endian][payload]`：kind=1 为 1–16384 字节数据；kind=0 为 length=0 的方向 FIN。其它 kind、长度和 FIN 后的数据均非法。底层在 FIN 之前 EOF 视为截断；完整 Close 中止整条 AnyTLS 子流，CloseWrite 只发方向 FIN。两端必须明确使用 Fless v1，不自动探测或退回未封装的 AnyTLS。
- 上述仅是开发中共享层契约；产品端点 443、用户认证、会话资源、三模式真实双端与非对称/迁移仍须后续集成验收。

## 3. carrier 必须补齐的语义

### direct

必须确定 REALITY 之后的首个字节是谁、何时认证用户、何时确认目标、如何检测错误与超时。
若不增加自有前言，就用已选协议的完整版本/认证格式；不能同一端口用未认证的模糊猜测在多种帧格式间切换。

### FTPS

旧草图 `USER -> PASS -> PBSZ/PROT -> 任意二进制` 不足以构成 FTPS 文件传输规范：

- FTP 控制与数据连接有明确语义，不能只用几条文本命令就宣称是标准 FTPS。
- 必须确定隐式/显式 TLS 与 REALITY 的顺序。显式 AUTH TLS 不能直接套在现有“先 REALITY 握手”的端口上当作同一种路径。
- 写清命令行上限、CRLF、命令/响应顺序、拒绝状态、二进制切换边界、管线请求和超时。
- 明确此 carrier 是私有隧道外壳，还是要与标准 FTPS 对端互通；两种验收标准不同。
- USER/PASS 字段不得放“客户端自报 DeviceKey 即可信”的身份判断。设备来源由服务端现有事实计算。

### WebDAV

HTTP `207 Multi-Status` 仅是 WebDAV 响应状态，不会自动升级双向任意字节通道。

必须先选实际传输机制：标准 CONNECT、经过明确定义的请求/响应流、或现有受支持的 HTTP 传输；再定义 method/path/headers/body/结束方式、HTTP/1 与 h2 的差别。
不能复用“207 后直接裸二进制”的草图，也不自动新写一套 HTTP 解析器绕过现有长度/超时约束。

## 4. asymmetric 不是两个地址字段就能完成

这是独立的高风险协议扩展，先与 standard 分开验收。

### 会话绑定的最低要求

票据必须具备：
- 认证用户与服务端可验证的密钥来源；不能只有未认证 SessionID。
- 随机会话标识、方向、版本、目标服务/实例作用域、过期时间的明确绑定。
- 规范化编码和 MAC 输入边界、长度、端序、域分离，以及恒定时间认证比较。
- 重放窗口、重复上/下行、配对超时、待配对数量与内存上限。
- 密钥轮换与撤销、同用户多会话、跨用户碰撞和错误票据拒绝语义。

历史设计存在 `FL-REALITY-UP-443` 与 `FLESS-UP-V1` 两套 HMAC 标签，且把 HMAC 写成 HKDF。它们不是同一公式，不能任选一套当成已定协议。

### 拓扑与迁移的最低要求

- 两个地址是同一进程多监听，还是跨进程/跨机器？后者没有共享内存，必须另定义可信内部转发与配对架构。
- “上下行分离”指应用载荷，不意味着 TCP ACK、TLS 握手和控制消息是物理单向。
- 下行替换需要旧/新路径代次、字节偏移、确认/去重、在途缓存、重传与窗口预算；只换 socket 会丢失/重复数据。
- 如果第一版没有上述机制，必须明确“不支持迁移，重连会断开现有流”。
- 不承诺多 IP + 方向 Ticket 能抵御时序/流量大小关联分析。

### 4.1 方向票据 v1（开发中）

非对称链路在完成REALITY和所选carrier后，先验证方向票据，再进入逻辑会话；票据不是标准模式的AnyTLS认证替代品。工程格式与旧草图不兼容，不接受历史两套标签。所有整数使用大端、时间为Unix秒：

```text
version:u8=1 | direction:u8(1=up,2=down) | scope:16B
user_id:u64(1..MaxInt64) | session_id:16B | generation:u64(>=1)
issued_at:u64 | expires_at:u64 | nonce:16B | mac:32B
```

共114字节，长度必须完全匹配。scope由部署显式配置的128位服务作用域拥有，同一逻辑owner的入口可共享，不能跨服务复用；session_id和nonce各由crypto/rand生成16字节非零随机数。票据最多30秒有效，允许签发时钟最多快5秒，到期即拒绝；只用于新路径认证，已建逻辑会话另有生命周期上限。上行初建代次固定1，下行初建代次1、迁移严格递增；代次不得回绕。

方向密钥用HKDF-SHA256（IKM=用户当前UUID原字节，salt=scope，info=`pandora/fless/direction-key/v1`+NUL+direction）派生32字节，再HMAC-SHA256覆盖完整前82字节。验证须匹配版本、方向、scope、用户ID、会话、代次、时效并恒定时间比较MAC；改UUID/撤销时旧票据失效，错误统一拒绝、不输出票据或身份明细。票据本身不提供重放保护：逻辑owner仍须原子消费nonce、限制方向/代次并拒绝过期后重复建会话；该配对/重放及迁移机制尚未完成，不能仅因MAC验证通过宣称非对称可用。

### 4.2 非对称owner的准入与重放（开发中）

方向配对的事实只由逻辑owner持有：键为用户ID+随机session_id，存当前凭据摘要、上行与下行连接、已接受下行代次。上下行均须完成各自REALITY/carrier后提交114字节票据；owner按票据用户ID读取当前凭据并验证MAC，然后在同一临界区消费nonce与占用方向。共享scope不表示任意两个进程自动共享状态；跨机必须将认证方向经受信链路交给同一个owner，不能各建本地表。

每owner最多256个活动/待配对逻辑会话、每用户16个；重放表最多8192条，直到票据到期才删除，满时拒新，不踢有效旧条目。每会话初始只接受上行代次1和下行代次1；下行先到可等待，但必须30秒内补齐上行。已配对后下行只允许严格的next generation，拒绝回绕/跳代；换下行时先完成认证与边界检查，再由owner替换并关闭旧连接。上行断开不能以同会话新上行自动重放业务，必须结束逻辑会话。结束后保留该用户/session_id墓碑直到创建后30分钟再加30秒票据寿命，活动会话+墓碑合计最多8192项，容量不足拒新；该期限内即使用新nonce也不能重建同ID。客户端每次新逻辑会话必须生成新随机ID，不能在墓碑过期后重放旧业务。未配对30秒、无下行30秒或逻辑会话30分钟上限到期则回收。凭据更换/删用户立即关闭两个方向。

准入/替换只解决授权和资源归属；在字节offset、ACK、缓存回放接入前，不代表迁移已无损可用。

开发中配置：服务端 `topology=asymmetric` 必须配非零32位hex `scope`，standard不接受scope；客户端同样显式topology/scope，另含正数 `user_id` 与独立 `downlink` 对象（server/server_port=443/server_name/public_key/short_id/carrier，每个安全参数独立校验）。不从上行公钥或地址推导下行身份。同进程可用 `additional_listeners` 追加1–3个入口；主入口与附加入口必须是不同的显式IP（不接受通配、组播、域名、带zone或IPv4映射后的重复地址），均监听443。附加入口各自配置 `listen/carrier/dest/server_names/private_key/short_ids`，可选 `max_time_diff/xver`；安全参数不继承主入口，carrier缺省ftps，未知字段与任意层显式null拒绝。所有入口共用同一适配器的用户表、owner、回放预算与计量；任一入口监听失败关闭本次已开的入口，取消/Close关闭全部入口并等待处理者。standard不接受附加入口。端口登记仍以443/TCP整体占用，暂不承诺同进程其它节点可在同端口的不同IP上共存。

受信内部转交链已接开发中适配器：`relay.role=entry` 只转交方向流、不新建逻辑owner或拨业务目标；`relay.role=owner` 复用本适配器的用户表、方向owner、撤销及应用流量账目。`relay.address` 为独立显式IP端口（非443、非通配/组播/链路本地）；entry为拨号目标，owner为额外监听并占用进程级TCP端口登记。文件字段 `cert_path/key_path/ca_path` 指本机专用内部PKI，各文件最多64KiB；`peer_pins` 为1–4个非零叶证书DER SHA256摘要。双方必须同时通过TLS1.3证书链与叶摘要白名单、ALPN `pandora-fless-owner/1`，entry另须 `server_name` 验证owner主机名；owner不收server_name。不可复用面板节点身份或用户UUID作内部信任根。

内部握手最长10秒，认证后固定44字节前言：version1、地址族4/6、保留零2B、scope16B、IP16B、端口大端2B、保留零6B；IPv4使用映射IPv6表示且族必须吻合。scope必须等于owner作用域，来源只取受信入口观察到的外层socket，不能从用户数据或票据自报。之后原样传方向票据与帧，由同一owner再次验证用户。内部断开不是业务FIN；关闭直接打断物理连接，不等对端读取TLS关闭告警。owner内部链活动上限512、entry转交上限256，方向准入仍受32并行/256会话/每用户16约束。证书、监听等装配失败整体回收公开入口。

当前已验同进程两个独立适配器通过真实mTLS互通；另有owner独立子进程16会话并发迁移的本机三轮与Linux三轮race证据，结束后活动会话/回放预算归零。完整NativeCore双进程另经三carrier×16会话真实REALITY/AnyTLS/TCP迁移、目标不重建、UDP64/1200/3000原关联迁移、撤销及两用户精确计量验证，Linux三轮race通过；owner记应用字节，转交入口不重复记业务流量，关闭后会话/设备清零。以上不代替跨机器或长期资源验收。面板仍reserved，内部端口的面板保存门禁/能力投放尚未接，不允许据此上线。客户端提供显式迁移调用，不自动切换节点。

方向入口固定读取114字节票据，再读8字节恢复offset（大端）；上行offset必须0，下行offset须通过回放窗口边界验证。两者都在已认证REALITY内传输。准入成功返回 `[version=1,status=0]`，拒绝返回 `[1,1]` 后关闭；响应之前不读写逻辑数据帧。请求阶段10秒限时，清理须覆盖未配对入口、协商写失败和父上下文取消。该入口不是standard模式的自动探测前言，只能显式配置asymmetric后使用。

### 4.3 逻辑字节流与下行回放（开发中）

非对称路径承载的是同一条AnyTLS会话的有序字节流，不按目标重拨。每帧使用 `[kind:u8][offset:u64][length:u16][payload]`，大端，总头11字节。kind=1为1–16384字节数据，offset为本方向首字节的绝对位置；kind=2为累计ACK，length必须0，offset为已交给本地逻辑流读者的下一字节位置；kind=3为方向FIN，length必须0，offset为本方向总字节数；kind=4为下行FIN确认，length必须0且offset与已发送FIN一致。客户端消费完全部下行字节并收到FIN后才发FIN确认。服务端CloseWrite必须等此确认后才返回，最多30秒并受更短写截止约束；超时失败结束会话，不能宣称已完整交付。未知kind/超长/溢出/前跳/FIN冲突都终止逻辑会话，不能重试目标请求。

上行连接只发送上行数据/FIN；下行连接正向发送下行数据/FIN，反向只发送累计ACK。下行ACK有独立读取循环，不能排在上行数据后面：目标暂不读取上传时，ACK仍须推进，避免双向传输互锁。两条TCP连接都是物理全双工，分方向仅指应用数据。迁移下行必须先带新代次票据和客户端累计接收offset，owner在同一临界区检查offset处于已确认至已发送范围，再替换旧路径；新的下行从该offset回放。客户端丢弃已接收重复前缀，只把连续新字节交给AnyTLS，不能跳过缺口。ACK不能确认尚未发送的字节，也不能使已确认位置倒退；重复ACK可忽略。

每逻辑会话未确认下行负载最多1MiB、最多256个记录，单条最多16384字节，整个owner最多32MiB；发送方等ACK背压，不淘汰未确认字节。等待可被关闭、上下文或30秒恢复截止打断；无下行超过恢复窗口即关闭，不无限缓存。FIN保留其绝对offset直到会话结束，不能把下行socket的EOF当成逻辑FIN。上述已接开发中入站/出站的同owner路径；缓存单测不代替真实安全链路、跨机或资源验收。

客户端显式迁移使用可取消的串行准入；排队、等待旧路径读任务退出、新路径安全握手和票据协商共用15秒总期限。排队期间请求取消或到期不关闭原路径；会话关闭中断所有排队等待。取得准入后先关闭旧下行、等其消费任务退出，再读取累计offset并协商下一代路径；换路后的不确定错误终止逻辑会话，不能自动跳代或重拨目标。迁移不会重建内层AnyTLS处理者，也不代表自动节点切换。

### 4.4 可选ClientHello首写分写（开发中）

客户端主路径及非对称 `downlink` 各有独立布尔字段 `fragment`，缺省false；显式null、字符串或数字拒绝。启用后在REALITY的底层连接上检查首写为完整TLS握手记录且首消息为ClientHello，将相同记录分为前64字节与余下字节两次Write；之后写入不再拆分。不延时、不补随机载荷、不改变TLS记录或认证内容，任一段写失败/短写即失败，不重拨或关闭认证校验。取消与截止仍由原握手guard控制。

此能力只保证客户端受控的Write调用边界，不能保证线上TCP分包，也不承诺规避识别、QoS或可用性收益。标准三carrier不开启、非对称三carrier的上下行都开启，均须经过真实握手、目标流量与迁移回归。

## 5. 规范冻结前必须填写

| 问题 | 需要的产物 |
|---|---|
| 源码迁入基线 | 历史分支来源已核实（第 0 节）；继续固定复用提交、依赖与许可证，重新审查/跑测试 |
| 外层 REALITY | 实现基线、SNI、公钥/short-id、时钟及握手错误语义 |
| 用户认证 | 凭据字节格式、服务端查找、撤销与重放处理 |
| 会话协议 | 固定版本、首包、控制帧、开/关流、最大帧、流控、padding |
| TCP/UDP | 地址格式、目标确认、半关闭、UoT 或原生包通道、最大数据报 |
| 扩展 | carrier/topology 的协商或配置一致性，不能静默换 direct |
| 外部参数 | Mihomo/sing-box/Xray 字段映射及错误组合 |
| 安全与资源 | fd/会话/队列/握手/配对/票据预算、取消和清理 |
| 独立向量 | 首包与帧 Golden、正确/错误票据、边界与跨端互通 |

没有冻结线上字节前，不编造 `FLESS/1` 前言、Ticket 算法或所谓官方客户端格式。

## 6. 验收顺序

1. standard/direct 双端真实往返、认证失败、删用户、计量/设备/路由原有守卫。
2. 已选会话协议的对照实现；若有私有扩展，要明确与上游不兼容的边界。
3. 各 carrier 单独验收，不能用 direct 路径测试替代。
4. asymmetric：错误配对/跨用户/超时/满额/重放/替换中断等故障测试。
5. Windows/Android 低权限网络路径与平台 protect，Mihomo 经 SOCKS5 TCP/UDP。

用户已授权按完整计划开发；standard/asymmetric三carrier真实REALITY/AnyTLS/NativeCore回环已有三轮race证据，含TCP持续下载迁移、UDP原关联迁移、身份绑定和撤销；共享层另有4MiB持续双向八次迁移与八路并发迁移三轮race证据。完整NativeCore双进程三carrier、TCP/UDP迁移及撤销已验；统一客户端核心与两种扩展导入已通过真实链路三轮race。跨机器、长期资源门、独立Mihomo及面板完整装配仍未完成，面板占位状态尚未改变。
