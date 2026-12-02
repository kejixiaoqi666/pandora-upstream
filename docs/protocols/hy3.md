# HY3 线协议与实现基线

状态：2026-11-14，按 `feat/hy3` 代码核对。固定当前格式，不趁写规范改变线上字节；目标要求和缺口单列。

## 1. 名称、版本与承载

- 产品协议类型：`hy3`，与 `fless`、`fraw` 分别命名。面板当前是 `reserved`。
- 当前服务端实现仍注册为 `hysteria2`，通过 HY3 扩展字段增强；独立 `hy3` 入站未接线。不要求重新复制 HY2 服务端。
- turbo 基础沿用 HY2：QUIC + TLS 1.3，HTTP/3 `/auth` 认证，独立 QUIC TCP 流和 QUIC DATAGRAM。
- HY3 的名字不是 QUIC v3，也不是 HTTP/3 新版本。当前不存在总的 HY3 版本字节；各扩展的现有字节为本基线，不能新增一个未实现的魔数作为事实。
- `hy3_mode` 是服务端配置：`turbo`（缺省）/ `masque` / `auto`。`auto` 只表示同一监听可接受两种请求，不是客户端自动切换、不保证同连接互换。
- 下文固定长度整数使用网络字节序；`varint` 为 QUIC 变长整数。

## 2. turbo 认证

实现：`pdnd/internal/nativewire/hysteria2/internal/protocol/http.go`、`hy3_negotiate.go`，客户端 `hy3wire/client/client.go`。

请求：HTTP/3 `POST`，`:authority = hysteria`，`:path = /auth`。

| 请求头 | 语义 |
|---|---|
| `Hysteria-Auth` | 用户口令，不是本地 SOCKS5 随机密码 |
| `Hysteria-CC-RX` | 客户端声明的接收 bit/s；0 为未知/请求带宽检测 |
| `Hysteria-Padding` | HY2 填充，不作为凭据 |
| `Hysteria-Caps` | 客户端扩展能力，逗号分隔 |
| `Hysteria-FEC` | `k=2..32`，缺省 8；当前服务端将选出的同一 k 用于双向 |
| `Hysteria-Join` | 加入已有 MP 组的令牌 |
| `Hysteria-MP` | `redundant` 请求冗余模式，否则失效切换模式 |

首次成功返回状态 **233**：

| 响应头 | 语义 |
|---|---|
| `Hysteria-UDP` | `true` / `false`，是否允许代理 UDP |
| `Hysteria-CC-RX` | 服务端接收 bit/s，或 `auto` |
| `Hysteria-Padding` | HY2 填充 |
| `Hysteria-Caps` | 生效扩展 = 两端交集；服务端配置能力为 0 时不输出此头 |
| `Hysteria-BW` | 现有实现写入的带宽提示；**不能视作实时 Brutal 用户份额或速率遥测** |
| `Hysteria-FEC` | 当前选出的 k，客户端按它编码上行 |
| `Hysteria-PortPool` | 分配的端口子集与间隔 |
| `Hysteria-Session` | MP 组的随机令牌，16 字节随机数的无填充 base64url |
| `Hysteria-MP` | 组为冗余模式时返回 `redundant` |

线上的未知能力按交集忽略，显式配置的未知能力应严格报错（`ParseCapsStrict`）；不能拿宽松线解析替代配置校验。

身份在连接级绑定。重复认证不代表可以换用户或重新配置已经生效的 FEC/MP；当前重复 `/auth` 的响应不应被客户端当作新的协商提交。认证失败由伪装处理器响应，不承诺一定为 404；客户端以非 233 作为认证未成功，不能循环重试猜密码。

## 3. turbo TCP

一条 TCP 代理请求占一条 QUIC 双向流：

```text
varint(0x401) | varint(address_length) | address | varint(padding_length) | padding | TCP payload
```

- address 是 `host:port`，IPv6 用 `[addr]:port`；长度 1–2048 字节。
- padding 最长 4096 字节。
- 返回：`status:u8 | varint(message_length) | message | varint(padding_length) | padding | TCP payload`。
- status=0 成功；非 0 失败；message 最长 2048 字节。
- 底层参考客户端 `DialTCP` 保留首次 Read 解析响应的模式；统一出站使用 `DialTCPConfirmed`，在最长 15 秒或请求期限内等服务端状态后才返回。旧版仅首次下行写才响应的服务端不保证兼容 confirmed 模式，不能超时后回假成功。
- 当前 NativeCore 在目标拨号成功后主动发送响应。客户端与服务端都有 CloseWrite（仅 FIN），完整 Close 才打断读写；转发使用 core.Relay 的半关闭空闲收尾。
- MP 连接断开时，属于该连接的 TCP 流会断；没有跨连接续传。

## 4. turbo UDP

每个逻辑 UDP 消息（分片后每片）在线上为：

```text
session_id:u32 | packet_id:u16 | fragment_id:u8 | fragment_count:u8
| varint(address_length) | address | payload
```

- fragment_id 从 0 开始；不分片为 `(0, 1)`；fragment_count 最大 255。
- session_id 在客户端会话范围内标识 UDP 关联，MP 成员共用其命名空间；不跨用户共享。
- address 使用与 TCP 相同的字符串表示，最大 2048 字节；每个报文保留其目标/来源地址。
- 当前服务端协议常量 `MaxUDPSize=4096`；客户端最大可接受应用数据报、重组长度与过期回收仍须统一，不能因 SOCKS5 可收 65535 字节就宣称端到端全支持。
- 发送上限按 QUIC DATAGRAM 当前可用空间减去地址头、FEC 开销；不使用固定“MTU=1500 就一定能发”的推断。
- 参考客户端 UDP Close 只本地注销；服务端依空闲超时/连接组结束回收，没有 UDP 关闭控制帧。

## 5. 扩展能力

### 5.1 FEC：当前是 XOR，不是 Reed-Solomon

能力 `fec` 生效后，每个 turbo UDP DATAGRAM 外包：

```text
group_id:u16 | index:u8 | count:u8 | body
```

- 数据包 index=0..k−1，count=0，body 是完整 UDP 消息/分片。
- 校验包 index=255，count=n（实际数据包数 1..k）。
- 校验 body 为每个数据包的 `length:u16 | data` 补到相同长度后 XOR。
- 组满 k 立即发校验；当前计时器在组首包设置，约 20ms 后冲刷未满组，不是“最后一个包之后 20ms”。
- 数据包立即交付、不等校验；一组丢 1 个且校验/其它数据收到时可恢复。多丢不能保证恢复。
- 单个 DATAGRAM 预算额外留 6 字节：数据头 4 字节，校验长度再占 2 字节。
- 当前实现最大保护负载为 1494 字节，收端跟踪 16 个组；这些是资源上限，不是传输可靠性保证。
- FEC 只保护代理 UDP；不替 TCP/QUIC 可靠流重复做重传。MP 时 FEC 按每条物理 QUIC 连接独立。

### 5.2 MP：应用层多连接组

能力 `mp` 生效，首连接获 `Hysteria-Session`；其它连接提供同用户凭据和 `Hysteria-Join`，最多 4 个成员。

- 当前服务端对未知令牌、不同用户、满组请求会另建组，不把连接合入原组。
- 客户端必须核对返回组令牌；不同即加入失败，不能误认为原 UDP 会话已迁入。
- 冗余模式同包可走多个成员，接收端按包号/分片号去重；当前是 256 槽去重表，不是严格滑动窗口。
- 服务端普通模式下行优先最近收到上行的成员；参考客户端普通上行优先第一条活跃路径。
- 最后一个成员离开才清掉服务端组内 UDP 会话；没有断线后的组保留/跨进程恢复保证。
- 不等于 QUIC 原生多路径，不保证零丢包/零时延切换，也不隐藏流量关联。

### 5.3 portpool：分配不等于执行跳跃

响应：`ports=a,b,c;interval=30`，间隔单位秒。

- 候选为节点实际监听的主端口及跳跃端口；按进程随机密钥 + 用户口令经 HMAC 选最多 8 个端口，返回升序列表。
- 同一进程内同一用户重复连接稳定；进程重启、候选修改可变。
- 子集可能重叠，不是每用户独占端口或端口级授权；仍靠协议认证。
- 参考客户端 `PortPool()` 只解析并返回列表，未实现自动轮换。
- 不存在旧草图中的时间片推导序列或固定 5 秒宽限协议。轮换时 socket、QUIC 路径验证、回包源地址语义须实现并验收后再声明支持。

### 5.4 obfs2：QUIC 之外的预共享包封装

```text
nonce[24] | XChaCha20-Poly1305(timestamp:u32 | pad_length:u16 | QUIC packet | zero_padding)
```

- HKDF-SHA256，输入为混淆口令原字节，salt 为空，info=`hy3 obfs2 v1`，输出密钥 32 字节；AEAD 无额外关联数据。
- nonce 每包安全随机，标签 16 字节，最小额外开销 46 字节。
- 短于 1200 字节的 QUIC 包可以补长，最多 255 字节且不补过 1200；服务端批量/GSO 路径可不补长，不能强求完全相同的包长分布。
- 服务端在通过 AEAD 后，对 QUIC 长包头检查 ±120 秒及 nonce 重放表；短包不经该表，仍由 QUIC 包保护处理。表有界，不能宣称无限制的永久防重放。
- obfs2 在握手之前，必须预配置，与 salamander 互斥；不能靠认证后能力协商启动混淆。
- 不能把 salamander 密码写进 Obfs2Password；两种格式不可互通。

### 5.5 TCP fallback

先建立 TCP，TLS 1.3（同节点证书，普通 Web ALPN），发送 8 字节 ASCII `HY3TCP/1`，之后双向为：

```text
length:u16 | QUIC packet[length]
```

- length 最大 16384；流读取必须支持拆读/合读，不以 TCP segment 划帧。
- 外层没有 obfs2；内层仍执行 QUIC 握手与 turbo 用户认证。
- 当前参考客户端由显式 `TCPFallback` 选择；没有“UDP 一失败便自动无损切 TCP”的实现。
- 包装层空闲 90 秒关闭，QUIC 自身另有空闲与保活。
- 有双层拥塞控制和队头阻塞，不承诺与 UDP 性能相同；不能中途迁移已有 TCP 代理流。

### 5.6 adaptive-cc 与带宽

服务端的 `bandwidth_cap_mbps`、`adaptive_brutal`、`ignore_client_bandwidth` 是服务端政策，不是客户端可随意覆盖的字段。

- 强制带宽检测与 Brutal 参数有互斥校验；用户限速与拥塞控制不同。
- 自适应控制主要读取实测 RTT，不应继续引用旧草图“固定按丢包率全速灌”的描述。
- 参考客户端只声明 RxBPS/能力，不等于已经实现对称的 Brutal 发端控制或完整响应速率策略。

## 6. MASQUE 模式：明确当前子集

实现 `hy3_masque.go`，参考 RFC 9298、9297。请求：

```text
:method = CONNECT
:protocol = connect-udp
:path = /.well-known/masque/udp/{encoded_host}/{port}/
Proxy-Authorization = Bearer <credential>
```

- 也收 Basic 的口令部分；同 QUIC 连接只能绑定同一个用户。
- 一条请求流对应一个固定 UDP 目标；两端须支持 HTTP Datagram，服务端最多等对端 SETTINGS 3 秒。
- 成功状态 200，`Capsule-Protocol: ?1`；本实现经 http3 Stream API 收发 `Context ID varint(0) | UDP payload`。底层 HTTP/3 还负责请求流标识，不能把上述简写当成裸 QUIC DATAGRAM 完整字节。
- 非 0 Context ID 不交付；流结束关该关联。超大下行数据报按 UDP 丢包处理。
- 当前不实现 DATAGRAM Capsule 的可靠流回退，不完整解析/处理全部 Capsule；**不能宣称完整标准符合性或所有 MASQUE 客户端互通**。
- CONNECT-UDP 不是通用 TCP CONNECT；masque-only 不提供 turbo TCP 代理路径。
- 一条 QUIC 连接只能由 turbo UDP 或 HTTP Datagram 机制拥有数据报读取权；不能混用两者。masque 与 auto 配置不允许任何 obfs。
- 不协商 turbo 的 FEC/MP/portpool；不存在额外 0x01/0x02 模式字节。
- 普通 CDN 的 HTTP/3 支持不等于允许 CONNECT-UDP。网关需显式支持并开放转发，第三方网关互操作尚未验证。

## 7. 配置组合与客户端发布缺口

| 组合 | 当前含义 / 处理 |
|---|---|
| turbo + 无混淆 | HY2 兼容基线与扩展协商；不承诺所有第三方组合 |
| turbo + obfs2 | 只允许实现该包封装的客户端 |
| masque/auto + obfs | 服务端拒绝配置 |
| masque-only + TCP 代理需求 | 当前不支持，应明确报能力错误 |
| MP + TCP 流 | 流固定到所选连接，不能宣称跨路径续传 |
| 客户端要求 portpool 自动跳跃 | 参考客户端尚未完成，不发布该执行能力 |
| 客户端要求 MASQUE | 参考客户端未实现，不静默改 turbo |
| 独立 node_type=hy3 | 面板预留，服务端注册/翻译尚未接线 |

定稿前阻塞：认证重复请求与协商提交一致性；`Hysteria-BW` 精确定义；UDP 应用上限/重组时限；路径完全断开通知；平台网络钩子；salamander 独立支持；MASQUE 标准符合性；Golden 二进制向量及独立实现互通。

规范禁止凭本文件新增不存在的功能。

## 8. 实施验收

- 线格式：FEC/obfs2/UDP/TCP fallback 黄金向量（含端序、上限、损坏与回绕）；仅跑同一个编解码器互逆不足以证明互通。
- 认证：正常/拒绝、未知能力、重入认证、跨用户 MP、满组、模式互斥。
- 数据：TCP 双向/半关闭策略、UDP 多目标/分片/队列、MP 单路径断开与全断、FEC 单丢/多丢、超时清理。
- 平台：真实 Mihomo SOCKS5 TCP/UDP/测速，Windows 绕行和 Android protect，第三方 MASQUE 实现独立验证。
- 服务端原 HY2 行为与现有分层守卫不退化；不在本轮改线上服务。
