---
globs:
  - "pdnd/kernel/conn_quota*.go"
  - "pdnd/kernel/nativecore.go"
  - "pdnd/core/mieru/mieru.go"
---

# NativeCore 数据面：按用户的连接数上限

`pdnd-kernel.md` 的子领域（总则与其余子领域的索引在那份）。

## 按用户的连接数上限

- `kernel/conn_quota.go`（规则卡由协调线程 12-01 定）：数的是一个用户同时打开的上游连接，每条 TCP、每个 UDP 会话各算一条，mux / QUIC 里的每个请求也各算一条，不按设备。同一面板的各入站共用一份名额（作用域同按用户限速，`connQuotaFor(tag)`），另一台机器各算各的。上限来自名单 `core.User.ConnLimit`，0 = 不限。
- 超限拒新连接（`errConnLimit`，分类 `ConnErrLimit`，防御层不计），已开着的不踢；一条会话里能发往多个目标的 UDP（mieru、Trojan、Juicity、SOCKS、UoT），新目标的上游建不起来（被上限拒、被拦截）只丢这一包、记 Debug，会话与已开着的目标照旧，不能 `return` 结束整条会话（守卫 `conn_quota_udp_session_test.go`，三个协议各一条）；上限调低、或由不限改成有限后，要等开着的降到上限以下才放行。
- 不论有没有上限，每个用户一直计数（不限期间不计数的话，改成有限后会在旧连接之外再放行一整份）：计数与上限是挂在用户条目上的两个原子量（`sync.Map` 按用户 ID），没有全局锁，上限只决定放不放行。条目只给名单里配了上限、或真连过的用户建，建了不删（协调线程 12-01 定）：每个约百字节，1 万个用户约 1 MB，节点端重启或升级时清空；归零时删条目会与同时到来的 `acquire` 竞争、丢掉开着的连接的计数，为这点内存处理这个竞争不划算。开销（同机微基准，含关闭钩子的 ctx 与闭包）：没人配上限时每条连接多约 145ns、84B、3 次分配。只在建上游时发生一次，和拨号相比可以忽略。
- 名额在 `routedDataPlane` 的 `DialTCP` / `ListenUDP` 最先占（要嗅探的也在嗅探之前占）：先占名额，再分流（`Runtime.route`，IP 类规则可能按需解析域名）并计审计命中，再带着分流结果（`outbound.WithRouted`）与关闭钩子拨号；被上限拒的连接不解析、不过规则表、不计命中。要嗅探的连接（`sniffConn` / `sniffPacketConn`）嗅探中就占名额，超限不进包装：包装里异步失败会让已收下的字节照计流量，让多目标 UDP 会话把被拒的目标当写错误收掉整条会话（守卫 `TestConnQuotaSniffedConnCountsBeforeSniff` 与 `conn_quota_udp_session_test.go` 的「先嗅探」子测试）；没建成上游就关掉的由包装的 Close 归还（`sniffGate.release`，可重复调用）。拨号失败当场还；拨号成功后「还名额」经 `outbound.WithCloseHook` 挂在 ctx 上，由 `Set.DialTCP` / `ListenUDP` 并进出站租约，连接关掉时随租约只调一次。不另包一层连接，splice 与 UDP 批量收发不受影响。新加的出站拨号路径要经过租约，否则名额还不回来；新协议建 `route.Meta` 时要带 `UserID`，否则这条连接不占名额。名额计数已为 0 还要归还时不减成负数、记一条 Debug（重复归还是缺陷，不能悄悄掩盖）。节点总带宽（`limitTCP` / `limitUDP`）包在租约连接外面，关闭照样归还。
- 按 `route.Meta.UserID` 计数，UserID 为 0 的当匿名、不计：认证后建上游的地方都要带用户 ID（mieru 自己管连接，`core/mieru` 的 `handleTCP` / `handleUDP` 收认证过的用户）。ShadowTLS 的握手拨号在认证之前、不是用户流量，不带。新协议要进 `conn_quota_protocols_test.go` 或同类的真客户端用例。
- 名单同步：`applyInbound`（预装名单之后、开 accept 之前）、`AddUsers`、`UpsertUsers`（在适配器认人之前，否则认到用户与写上限之间连上来的连接不受限）都把用户的上限写进名额表。名单只改了适配器不存的字段（连接数上限）时，适配器不该换用户记录：Shadowsocks 经典与 2022 换记录会作废它、取消已开的 UDP 会话，所以 `UpsertUsers` 遇到等价记录（`ssUser.sameRecord`）就留着原记录。
- 守卫 `kernel/conn_quota_test.go`：经真 Runtime 跑规则卡的例子 A（TCP + hy2 UDP 共用 64）、B（mux 子流各算）、D（调低不踢），不限改有限、并发不超限、反复连断不漂移、拨号失败归还、与节点总带宽叠加时照样归还（`TestConnQuotaWithNodeBandwidth`）；`kernel/conn_quota_protocols_test.go`：真 mieru 客户端的 TCP 与 UDP（上限 1 连开 3 条只放行 1 条）、SS 经典与 2022 只改上限不取消 UDP 会话、TCP 与 UDP 拨号失败当场还（`TestConnQuotaDialFailureReleasesTCPAndUDP`）、增量 `AddUsers` 新加的用户受限（`TestConnQuotaAddUsersNewUserLimited`）；名单映射在 node 层 `TestUsersConnLimitReachesKernel`。
