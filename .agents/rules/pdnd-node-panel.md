---
globs:
  - "pdnd/node/**"
  - "pdnd/panel/**"
  - "pdnd/release/acceptancepanel/**"
  - "pdnd/main.go"
  - "pdnd/panels.go"
  - "pdnd/tenants.go"
  - "pdnd/addpanel.go"
  - "pdnd/acme_config.go"
  - "pdnd/certs/**"
  - "pdnd/upgrade_cmd.go"
  - "pdnd/upgrade/**"
  - "pdnd/release/signmanifest/**"
  - "pdnd/release/pandora-native*.service"
  - "pdnd/release/pandora-native-upgrade.path"
  - "panel/internal/module/fleet/service/pdnd_install.sh.tmpl"
  - "proto/pandora/node/**"
---

# 节点端与面板的闭环（pdnd/node、pdnd/panel）

通道是一条 gRPC 双向流（`proto/pandora/node/v1/node.proto`，设计见 `docs/architecture.md` 第 11 节）：
`EnrollmentService.Enroll` 一次性接入换客户端证书，`ControlService.Session` 是 mTLS 长连接会话。
一台服务器一个身份、一条会话，名下多个节点（入站）在同一条流里。

## 分层

- `panel/` 只管协议与线格式，不做编排：接入（`enroll.go`）、身份目录（`identity.go`）、会话（`session.go`）。
  会话收到的配置、名单、流量回执经 `Events()` 交给编排层；编排层要发的心跳、流量、在线、回执经 `Send*` 交回来。
- `node/` 是编排，只认 `core.Core` 抽象，发布物里背后只有 NativeCore（`kernel.NativeCore`），测试里换成 fake。
  NativeCore 要提供的能力（整代装入站 `ApplyInbound` / `ApplyInboundWithUsers`、就绪探测 `InboundReady`、入站归属 `SetInboundOwner`）都是 `core.Core` 接口本身的方法，编排层不做可选接口断言；fake 实现完整接口（`node/fixture_test.go` 的 `fakeKernel`）。
- `release/acceptancepanel` 按面板契约独立实现 CA 指纹、证书签发与会话规则，刻意不 import `pdnd/panel`：
  夹具借用被测代码，两边一起错时验收照样变绿。只有它的 `main_test.go` 可以用 `pdnd/panel` 对打。

## 接入与身份

- `pandora-native enroll --panel <host:port> --ca-sha256 sha256:<hex> --token-file <文件>`（或 `--token-stdin`）；
  不接受命令行明文令牌。CA 指纹是 `sha256:` + 小写 hex(SHA-256(CA 证书 SPKI DER))。
- 接入时 TLS 只信指纹匹配的那张 CA（`verifyPinnedChain`：链里找 IsCA 且指纹相等的证书，再只用它验叶子的主机名与 serverAuth）；
  不过就中止握手，令牌不发出（`TestEnrollRejectsWrongFingerprint`、`TestEnrollRejectsWrongHost`）。
- 备用通道（`enroll --channel` 的 HTTPS、WebSocket）只在连不上时依次试：拨号或 TLS 失败、超时、面板答 Unavailable（`enrollUnreachable`）。
  面板明确回答了（令牌无效、请求不合法、限频、内部错误）就此结束，不换通道再发一遍令牌（`TestEnrollFallsBackOnlyWhenUnreachable`）。
  面板通道的 HTTP 客户端（接入与会话的 WebSocket、HTTPS 长轮询）不跟随跳转，3xx 当失败（`TestPanelHTTPClientsDoNotFollowRedirects`）。
- 私钥本地生成（P-256），不出机器。接入日志 `enroll.json`（request_id + 私钥 + 令牌哈希）在发请求之前落盘，
  崩溃或回包丢失后同令牌重跑沿用同一 request_id（`TestEnrollRetryReusesRequestID`）。
- 身份目录（缺省 `/var/lib/pandora-native/identity/`）：`ca.pem cert.pem key.pem server_id`，文件 0600、目录 0700。
  整套替换走 `next/` + `ready` 标记再逐个 rename（`stageAndPromote`），`LoadIdentity` 先补完或丢弃半截的 `next/`。
  不要另开写这几个文件的路径。目录须属运行用户（systemd 的 StateDirectory 会把 `/var/lib/pandora-native` 整个改给 `pandora`）。
- 证书剩余不到 10 天在会话里续期（RenewRequest → Certificate）：新私钥在内存里等证书到了再一起落盘；
  每条新流新建 ClientConn，下一条流就用新证书。

## 会话

- 第一条发 Hello（agent_version、二进制摘要、features、HostInfo、各节点已应用的配置摘要与名单版本），第一条收必须是 Welcome
  （Welcome 之前收到 Tombstone 也认）；Welcome 之前 `Send*` 一律返回 false。
- 每条流带 metadata `x-request-id`（新 UUID）。发送队列有界，满了就断流重连，不阻塞主循环。
- 断线全抖动退避 1s–30s，拿到过 Welcome 的流结束后复位。`Command.reconnect` 按 in_ms + [0, jitter_ms) 重连；
  Tombstone（或建流被拒并带重新接入 trailer）后 `Run` 返回 `ErrTombstoned`、不再重连；`Server.stopAllForTombstone` 立刻停掉全部入站并删掉落盘缓存，重启也不靠缓存恢复（用户 10-13 定）。
- UsersFull 分块在 `panel/` 里收齐（`usersAssembler`），不全就回 `UsersAck{ok:false, reason:incomplete_chunks}`。

## 编排不变式

- `node.Server` 是单 goroutine 主循环：会话事件、上报、心跳、内务（1 秒）节拍在同一个 select 里串行处理，节点状态不加锁。
  唯一例外是给 Hello 用的已应用版本快照（`Applied()`），改了 appliedSHA / started / userVersion 之后经 `publishApplied` 刷新。
- ServerConfig 是全量：按列表顺序装（同机端口先到先得，赢家固定），不在列表的节点停掉（先收最后一轮流量）。
  冷启动按缓存里记的顺序装。
- 配置版本身份只认 `content_sha256`（config_json 原字节的摘要）。坏版本台账每节点一个槽：旧配置在服务时按 1、2、4、5 分钟退避重试，
  节点已停时每分钟重试；面板重发同一个坏版本不重装，只补报 failed。
- 配置回执 switched / health_passed / failed 按「摘要 + 阶段」每条流各报一次（`n.acked` 每次 Welcome 复位），丢在断开的流上的由
  Hello 对齐兜底。health_passed 要切换后稳定 5 秒且内核 `InboundReady`。
- 用户镜像：`n.known` 与 `n.userVersion` 说的是同一件事「内核里已是这一版」，内核用户表被清空（入站重建失败、回滚失败、名单预装失败）
  时只能经 `resetUserMirror` 一起作废，并回 `UsersAck{ok:false, reason:resync}`。
- 名单增量只在本地确是 from_version 时打，否则回 `version_mismatch`；装不进内核回 `apply_failed`。面板对任何 ok=false 都应发全量。节点被面板从 ServerConfig 里拿掉时（`removeNode`）连用户表与缓存一起丢掉，再加回来时是空名单、不会主动要；补全量是面板的事（`module-node.md`「名单与线路资格」）。
- 先有名单、再开 accept：入站起来之前收到的全量存在 `n.staged`，装入站时经 `ApplyInboundWithUsers` 一起交给内核
  （名单来源依次是内核里现有的 `n.known`、`n.staged`、冷启动时的落盘缓存，都没有就带空名单）；入站起来了、名单没装上（`UsersPreloadFailed`）
  按内核用户表已空处理。只有回滚装回旧配置时走 `ApplyInbound`，随后 `AddUsers` 补回旧名单。
- 流量不丢：按 (节点, uid, 入口链式成员) 合并、排序，成员是 (组, 编号)，写进 `chain_group` / `chain_code`（面板按成员倍率计费；编号在组内单调、删组重建会重用，不带组会把旧组的迟到流量按新成员的倍率扣）。`trafficKey` 里的成员用线格式的值（`chainWire`：越界或非正的编号为 0、不带组），`seal` 按封好的条目删键，两边必须是同一个值，否则越界编号的键删不掉、每份重报一次（守卫 `TestTrafficSplitByChainMember`）。内核侧 `userSessions` 与 `core/counter.Registry` 同样按 (uid, 组, 编号) 分开计数，撤销与 `Remove` 仍按 uid 一起清；mieru 的计数器因此每个用户最多 1 + 成员数个（上报后不清，用户删了才清），成员多的入口内存随之线性涨，量级可以接受；inflight 收到 TrafficAck 才丢，每个上报节拍与每次 Welcome 原样重发（同一 report_id）；
  缓冲上限 2^17 条，超限先丢最旧的 inflight 并计数；inflight 封好超过 `maxInflightAge`（48 小时）还没确认也丢掉、计数、记 Error，不再重发（面板的去重行最少留 3 天，再晚重发会重复扣量；宁少扣不多扣，用户 2026-12-01 定；改时限要低于面板去重行的清理下限，守卫 `TestTrafficInflightDroppedAfterMaxAge`）。封好的时长按墙上时间（`Round(0)` 去掉单调钟读数）与单调时钟（`Options.Mono`）各量一遍，任一个到时限就丢（`sealedReport.expired`）：VM 挂起期间单调钟不走，只能靠墙上时间；墙钟回拨时只能靠单调钟，两把都要（B1f，守卫 `TestTrafficInflightDroppedByEitherClock`）。退出时先关内核让在途连接入账，再报最后一轮并等 ack。
- 落盘缓存（`<cache_dir>/nodes/`）：`server.json` 记身份与节点顺序，每节点 `config.json`（原字节 base64 + 摘要）与 `users.json`，
  0600 / 0700。读回时核对摘要，换了身份的缓存整个丢弃。冷启动先装缓存再连面板，心跳报 `serving_cached_config` 直到 Welcome。
  `users.json` 带每个用户的 `conn_limit` 和文件级的 `conn_limits: true`；没有这个标记的是认连接数上限之前的版本写的（丢了上限、版本却和面板算的一样），读回时名单照用、版本报空，让面板补发全量（守卫 `TestCachedUsersWithoutConnLimitsDropVersion`）。名单里的 `User.conn_limit` 由 `node/users.go` 读进 `core.User.ConnLimit`；Hello 声明 `conn_limit_v1`（`panel.FeatureConnLimit`），面板只拿它写能力说明，不设门。

## 在线升级（pdnd/upgrade、upgrade_cmd.go、node/upgrade.go）

两块共用的规格（文件格式、原因码、路径、能力名）以 `docs/architecture.md` 11.6 为准；面板侧在 `panel/internal/module/node/`。

- 信任根是二进制里 `go:embed` 的 `upgrade/keys/*.pub`：面板给的清单、签名、地址都只当搬运工。节点进程与 root 助手各验一遍（`upgrade.Check`：验签 → 解析 → 本机架构 → serial），
  助手用的是**已安装的 root 属主二进制自己的**公钥与 buildSerial。`keys/` 里没有 `.pub` = 一切升级 `signature_invalid`。
- `main.buildSerial` 由 `panel/deploy/build-release.sh` 以 `-X` 注入（提交时间）；缺省 `"0"` 是 dev 构建，不声明能力、助手也拒绝。
  `upgrade_v1` 只在四项都满足时声明（`upgradeEnv.upgradeUnsupported`）：serial > 0、内置公钥非空、二进制就是 `/usr/local/bin/pandora-native`、装了 `/etc/systemd/system/pandora-native-upgrade.path`。
- 节点进程（`upgrade.Agent`）只写 `/var/lib/pandora-native/upgrade/`：下载只走 https（`upgrade.allow_http` 只给验收），不跟随降到 http 的跳转，5 分钟、128 MiB；
  日志与回报里的地址去掉查询串。`next.tmp` 核过摘要才 rename，`request` 最后写；任一步失败不留半截。`request` 或 `applying` 已在 = `busy`。
- root 助手（`upgrade-apply`，`upgrade.Helper`）：单元平时跑装着的二进制，工作区有 `applying`（被打断要续做）且 `.prev` 可执行时改跑 `.prev`——续做时装着的是还没确认的新版，它一启动就崩的话回退跑不起来（10-21 真机测出）。所以续做与回退的逻辑以旧版为准：新版里对续做、回退的修复要到再下一次升级才生效。不收参数，路径全用固定值，不信 request 里的任何路径。暂存目录一律经 `os.Root`；每个文件 Lstat 只认普通文件、大小上限、
  `O_NOFOLLOW|O_NONBLOCK` 打开后 `SameFile` 核对、链接数必须为 1（防硬链接），先拷进 root 0700 工作区 `/var/lib/pandora-native-upgrade/` 再验，验过的那份才装。
  工作区 `applying` 记 installing / installed / rolling_back，被打断后按当前二进制摘要续做；只补一次确认窗口（`Resumed`），回退不来回循环；记录最后删。
  重启前必须写成暂存 `applying` 并删掉旧 `healthy`（`prepareMarker`）：写不了就不重启、直接装回 `.prev`，结局 `apply_failed`（否则新进程写不出 healthy、面板却在新 Hello 上记成功、随后必然回退）。删不掉暂存 `request` 时报错退出，免得 path 单元空转。
  节点安装器重跑时先停助手、清掉工作区与暂存件（`pandora_reset_upgrade`，`result` 留着），免得续做把 `.prev` 装回来盖掉新装的版本。
- 编排（`node/upgrade.go`）：只有本条流 Welcome 协商到 `upgrade_v1` 才接指令；暂存在 goroutine 里跑，结局经 `upgradeDone` 回主循环，主循环仍单 goroutine 无锁。
  同时只许一次。Welcome 时写 `healthy`（`applying` 的目标摘要等于自己的 binary_sha256 才写）；Hello 带上的 `last_upgrade` 内容一致才删结果文件；内务节拍把结果报出去后删。
  成功不写结果文件：面板看新 Hello 的 binary_sha256。`LastUpgrade()` 在会话 goroutine 里调，只读文件。
- systemd：`pandora-native-upgrade.path` 监视 `request` 与工作区 `applying`（后者让助手被打断后开机续做）；助手单元 oneshot、`TimeoutStartSec=600`，加固后只能写 `/usr/local/bin`、暂存目录与自己的工作区，只有 AF_UNIX、能力只剩 CAP_DAC_OVERRIDE、PrivateNetwork：助手要读写新路径、联网、chown 或用别的能力时，同时改发布包单元与安装器 HELPERUNIT，并上真机验证（单元测试不跑 systemd，挡不住 EPERM / EROFS）。助手单元写死 `/usr/local/bin/pandora-native`，不跟 `PANDORA_INSTALL_DIR`。
  主单元 `StartLimitIntervalSec=300` / `StartLimitBurst=10`，助手重启前先 `reset-failed`。三个单元由安装器内联生成，`TestInstallScriptUpgradeUnitsMatchPackaged` 逐行对照 `pdnd/release/`。
- 测试不需要 root 与 systemd：Agent / Helper 的根目录、二进制路径、`ServiceManager`、时钟、睡眠都可注入。

## 心跳与运行状态

- 心跳带 `HostMetrics`（整数口径：CPU 万分比、负载 ×100、字节）与每个节点的 `NodeRuntime`：
  RUNNING；DEGRADED（新配置装不上、旧配置在服务：`config_apply_failed` 或内核原因；靠缓存服务：`serving_cached_config`）；
  DOWN（入站没起来：`not_started` 或内核原因）。证书：`cert_pending`（acme 证书还没到：没在服务就 DOWN，旧配置在服务就 DEGRADED）、
  `cert_expired`（DEGRADED：在服务的证书过期了，继续服务、只如实上报，用户 10-20 定）。
- `NodeRuntime.cert`（`CertStatus`）：acme 节点报证书管理器的状态（标识符、到期、最近失败的原因码与详情、下次尝试），
  因 cert_pending 装不上时报新配置的标识符；file 节点报内核正在用的那张的到期时间：每拍问 `core.Core.InboundCertNotAfter(tag)`（`node/certs.go` 的 `fileCertNotAfter`），不另读文件。心跳和握手用同一个状态：问的时候到了检查间隔，内核先查一次文件（同握手），没有连接的空闲入站也按间隔换证书，两边不会分叉（自己读文件、和自己上次报的值比，会在「先放有效的、又换成过期的」时分叉任意久，守卫 `TestFileCertNotAfterFollowsKernel`、kernel 的 `TestFileCertKernelTimeline`）。不用证书的不带。
- 内核端口冲突原因 `port_in_use:<端口>/<tcp|udp>:<占用者节点 id 或 other>` 上报时拆成 `reason=port_in_use:<端口>/<L4>`
  与 `reason_node_id`（同一台服务器的节点才写得出 id：入站归属按服务器身份哈希登记）。
- `NodeRuntime.outbound_groups`：只对已起来的节点（`n.started`）每拍问 `core.Core.GroupHealth(tag)`，报每个出站组成员的上下线（按组、成员在配置里的顺序）；没起来、回滚也失败（`markInboundLost`）的节点不报，免得面板拿内核残留的状态当现状。守卫 `node/listen_group_test.go` 的 `TestHeartbeatCarriesGroupHealthOfStartedNodes`。
- 在线地址按 (节点, uid) 上报，设备键口径由内核保证（IPv4 按地址、IPv6 按 /64，`core.DeviceKey`）；一条消息至多 5000 条。
- REALITY 目标站自测（`node/reality_probe*.go`）拨的 dest 来自面板配置，只连公网、不连本机：拨号走 `core.DialPublic`，两道检查。预检是 `core.PublicDialControl`（`net.Dialer.ControlContext`），DNS 解析后、建连前检查（先去掉 IPv6 zone 再判：带 zone 的地址前缀匹配与 `IsUnspecified` 都不命中，`::%lo` 会连到本机；回环、私网、链路本地、CGNAT 共享地址等都拒；本机地址也拒，报 `ErrLocalTarget`：连过去就是本机，只听 0.0.0.0、只靠云安全组挡外网的服务都连得到）。本机地址是网卡上的地址（含节点自己的公网 IP）加上 Linux 本地路由表（table local）里 RTN_LOCAL 的前缀（AnyIP 整段，如 `local 198.51.100.0/24 dev lo`、`-6 local 2001:db8::/64 dev lo`，按前缀包含判断；`core/publicdial_linux.go` 经 netlink 读，其他系统只有网卡地址；策略路由表里的 local 路由不算；IPv6 的 local 路由放在 table local 以外时，包括写进 main 表、或放进被不带 fwmark 的策略规则选中的表，预检和连后核对都认不出，要管理员显式这么配，面板配置做不到），两样一起缓存 5 秒，刷新在锁外做（路由表要整份 dump，大表上一次上百毫秒），已有一份的拨号不等、先用旧的。查失败不改成拒绝：沿用上一份；还没有上一份、只是路由表读不到时先存网卡地址那份；失败不算刷新过、下次拨号再查，限频（每分钟一条）记 warn。连上后再兜底核对，只为缓存期内新加的地址与路由：本端是回环（`local … src 127.0.0.1`，或 IPv6 local 路由而别的网卡上没有全局地址时选了 `::1`）或本端 IP 等于对端 IP（IPv4 不带 src 的 local 路由）就带 RST（SO_LINGER 0）关掉、报 `ErrLocalTarget`。IPv6 按 RFC 6724 从网卡上已配的地址里选源地址，别的网卡上有全局地址时连后核对认不出，只能靠预检。云上 1:1 NAT 经网关绕回本机的连接两道都认不出（本端是内网地址、对端是公网地址），靠面板「dest 填公网站点」的规则。被拒按 `dial_failed` 报。面板下发、节点主动去连的新目标同样走它，不要只挂 `PublicDialControl`；用户代理流量的出站不走。守卫 `TestProbeRealityTargetOnlyDialsPublic`、`core/publicdial_test.go`（`TestPublicDialControlRejectsLocalInterfaceAddrs`、`TestDialNotSelfRejectsLoopbackOrSameIP`、`TestLocalRoutePrefixesReadsLocalTable`、`TestLocalAddrsFirstLoadKeepsInterfaceAddrsAndWarns`、`TestLocalAddrsRefreshDoesNotBlockDialers`；要 root、CI 跳过的 `TestPublicDialControlRejectsAddrOnRealInterface`、`TestDialPublicRejectsLocalRoutes`（A–D 四种 local 路由））。`PublicOrLoopbackDialControl` 不查本机。
- 数据面里认证不过的连接会被转发过去的目标同样不信任面板（与面板 10-07 的校验同口径）：REALITY 的 dest（TCP 与 xhttp-h3 两路的缺省拨号器直接用 `core.DialPublic`，不留可改的包级变量）只连公网、不连本机；回落站点（`probeFallbackDialer`，TCP 透传与 HTTP 反代共用）和 ShadowTLS 握手站点（`shadowTLSDialer`：经数据面拨号看不到套接字，域名先解析、逐个核对，再按核对过的 IP 拨）只连公网或本机回环（`core.PublicOrLoopbackDialControl` / `IsPublicOrLoopbackAddr`）。测试里的 dest 在回环上：kernel 包内经不导出的 `testRealityDestDial`（`TestMain` 设）放开，`reality` 包的用例给 `Listen` 传 dial，进程内嵌入 NativeCore 的 subscription-e2e 工具经 `NativeCore.SetRealityDestDial`（落到 `AdapterHooks.RealityDestDial`；pandora-native 不调用，面板配置到不了）；守卫 `TestRealityDestDialsOnlyPublic`、`TestProbeFallbackDialsOnlyPublicOrLoopback`、`TestShadowTLSHandshakeDialsOnlyPublicOrLoopback`。

## 自动申请入站证书（pdnd/certs、node/certs.go、acme_config.go）

产品规则与用户文档见 `docs/node-certificates.md` 第 1 节；排障见 `panel/deploy/RUNBOOK.md` 11.5。

- `certs.Manager` 用 lego v5 向 Let's Encrypt 申请（HTTP-01，本机 80 端口；IP 标识符带 `shortlived` 档，续期带 ARI 的 replaces），单 goroutine `Run` 逐件办：
  申请 / 续期 > 7 天闲置回收 > 每 6 小时查 ARI。失败退避 15 分钟起翻倍到 4 小时（±10%），`rate_limited` 按 Retry-After，80 被占每 5 分钟。
  原因码表在 `certs/reason.go`，面板前端 `runtime.ts` 的 `certReasonText` 与 RUNBOOK 11.5 跟着它改。
- 落盘 `<cache_dir>/acme/`（目录 0700、文件 0600，原子写）：`account.json` 与 `certs/<规整后的标识符>/`（`meta.json` 与 `bundle.pem`；私钥在前、证书链在后合成一个文件一次 rename，续期中途被杀不留不配对的一对）。账户无邮箱、注册即同意订户协议。
  回收在锁内复核「仍闲置满 7 天」再删；注册账户期间被 `Purge`（gen 变了）就不挂回账户、删掉写回的 account.json。
  读盘的证书冷启动即可用；`Certificate` 只做原子读（写时复制的 map），内核握手路径上不加锁。
- 编排（`node/certs.go`）：每次 ServerConfig（与冷启动的缓存）先把全部 acme 标识符整体交给 `Want`，不论这次能不能装上；
  装之前 `certPrecheck`：证书没到返回 `*core.CertPendingError`、不碰内核，走坏版本台账（日志只打 Info「等证书申请下来再装入站」，首次申请必经、不算故障；申请失败由 Manager 打 Warn）；`Updates()` 一到，因这个标识符 cert_pending 的节点立刻重装。
  `Want` 的集合 = 本次下发的标识符 ∪ 正在服务的旧版本的标识符（换标识符时新证书没到前旧证书不被回收），装上新版本后再同步一次。冷启动缓存装不上也记进坏版本台账，证书一到即装、不等面板。
  在服务的证书过期报 DEGRADED `cert_expired`。Tombstone 时 `Purge` 删掉账户与全部证书。node 包只认 `CertManager` 接口，不 import `certs` 与 `kernel`。
- 装配（`main.go`）：内核 `SetCertSource` 与 `node.Options.Certs` 在冷启动之前就位；Manager 建不起来只记错，手填证书的节点照常服务。
  config.json 的 `acme` 段（`directory_url` 只收 https、`http_port`、`ca_file`）只给验收与测试，生产不写。Hello 声明 `cert_acme_v1`。
- 测试：`certs/` 用进程内 pebble + 假 DNS（`testca_test.go`），不联网；`node/certs_test.go` 用 fake 管理器。

## 节点配置文档（NodeConfig.config_json）里节点端读取的键

面板按这张表组装文档；这里没有的键节点端不读。协议由 `NodeConfig.node_type` 决定（文档里的 protocol 不读）。
文档整份作为 `core.InboundConfig.Raw` 交给内核；内核的 `rawString` 类帮手对下划线与大小写宽容，面板一律用下划线小写。

通用（`node/config_apply.go`）：

| 键 | 类型 | 说明 |
|---|---|---|
| `server_port` | 整数 1–65535，必填 | 入站端口。 |
| `listen_ip` | 字符串，可选 | 入站监听地址（`node/config_apply.go` 的 `listenIPFrom` 填进 `InboundConfig.Listen`）：IP 字面量，映射地址按 IPv4，拒组播与 zone；没给、空串、0.0.0.0、:: 都是全部地址。不在 `routingKeys` 里，改了重建入站。mieru 经 `SetListenIP` 传给上游，SOCKS 的 UDP ASSOCIATE 关联套接字也绑在它上面。面板只给声明了 `listen_ip_v1` 的服务器下发（module-node「跳过门」）。 |
| `outbounds` | 数组，可选 | 每项 `tag`、`type`（字符串，必填）、`settings`（对象，可选，按出站类型解析）。`type=group` 是出站组、`settings.send_through` 是出站源 IP，见 pdnd-kernel「出站组与出站源 IP」；面板分别要 `outbound_group_v1`、`send_through_v1`。 |
| `routes` | 数组，可选 | 每项 `outbound`（必填，引用 outbounds 的 tag）、`matcher`（对象，可选）、`audit`（正整数，可选：分流规则审计编号，见下面「分流规则审计」；不是正整数整份拒收）。matcher 的键见 `route/rule.go` 的 `compileOne`（`app_protocol` 取 tls / http / quic / bittorrent，节点按需嗅探，见 pdnd-kernel 规则文件「按需嗅探」）；没有 `geoip` / `geosite`：面板把它们展开成规则集，改写成 `rule_set: [名字…]`（见下一行）。 |
| `rule_sets` | 对象，可选 | 名字 → 规则集摘要（64 位小写 hex），给 `rule_set` 匹配器引用；属分流键，只换它热换分流。规则集内容另走 `RuleSets` 消息（见下面「分流规则集」）。 |
| `final` | 字符串，可选 | 没命中规则时走的出站。outbounds / routes / final 都不给 = 没配分流（直出）；给了空的 = 清空已有规则。 |
| `speed_limit_kbps` | 整数 1–10000000，可选 | 节点级限速：每个用户在这个节点的速度上限（`kernel/limiter_scope.go`），与套餐限速取严。 |
| `bandwidth_limit_mbps` | 整数 1–100000，可选 | 节点总带宽：这个入站全部用户合计的上限，上下行合计（`kernel/node_bandwidth.go`）。面板只给声明了 `bandwidth_limit_v1` 的服务器下发，见 module-node「降级门」。 |
| `cert_mode` | 字符串，可选 | `acme`（节点端自动申请）/ `file`（缺省）。只对带证书的协议有意义（见下「TLS 证书」）。 |
| `cert_identifier` | 字符串，acme 时必填 | 证书名字：SNI，没有就用节点地址（面板 `config_docs.go` 写入，协议配置里夹带的会被删掉）。 |
| `ech_keys` | 数组，可选，≤8 项 | ECH 服务端密钥（迁移 00045）：每项 `config`（base64，单个 ECHConfig，版本 0xfe0d）、`private_key`（base64，32 字节 X25519）、`send_as_retry`（布尔，只有当前钥为 true）。面板只给能用 Go 标准库 TLS 的入站下发（vless/vmess/trojan 普通 TLS、AnyTLS、naive 等，不含 REALITY 与 QUIC 类）；节点端在 `loadInboundTLSConfig` 与 AnyTLS 的 TLS 配置上装 `EncryptedClientHelloKeys`，开了即只收 TLS 1.3（`kernel/inbound_tls_ech.go`）。轮换后旧钥在过渡期内仍下发，供拿着旧订阅的客户端解密。 |

共用块（`kernel/`）：

- `network`：tcp（缺省）/ ws / httpupgrade / grpc / xhttp / xhttp-h3 / mkcp / udp，按协议取值，见 `kernel/capabilities.go` 的能力矩阵。
  - ws、httpupgrade：`ws_path`（没有就读 `path`）、`host`（没有就读 `server_name`）。
  - grpc：`grpc_service_name` 或 `grpc_path`、`host`。
  - xhttp / xhttp-h3：`host`、`path`、`mode`、`sc_max_buffered_posts`、`sc_max_each_post_bytes`、`sc_min_posts_interval_ms`、
    `sc_stream_up_server_secs`、`server_max_header_bytes`、`uplink_http_method`、`uplink_chunk_size`、
    `session_placement` / `session_key`、`seq_placement` / `seq_key`、`uplink_data_placement` / `uplink_data_key`；
    xhttp-h3 不走 REALITY 时要 cert_path、key_path。
  - mkcp：`kcp_settings` 对象（`mtu`、`tti`、`uplink_capacity`、`downlink_capacity`、`congestion`、`read_buffer_size`、
    `write_buffer_size`、`seed`、`header.type`、`mask` / `mask_password`，或 mask 数组每项的 `type` 与 `settings.password`）。
- TLS 证书：`cert_mode` 为 `acme` 时要 `cert_identifier`（面板算好的证书名字，域名或 IP，已规整），不许带 `cert_path` / `key_path`；
  否则（`file` 或缺省）`tls`（布尔）为真时要 `cert_path`、`key_path`（节点机上的文件路径）。file 证书在握手时每 60 秒最多查一次两个文件的修改时间与大小，和当前证书加载时的不一样就重新加载；加载失败保留旧证书，且不把这版记成已看过，每个间隔再试到成功为止（修权限只改 ctime，记成已看过就永远换不上）；新的一对已过期而当前的还有效时保留当前的，当前的也过期才换；告警带 `cert_path`，同一版文件的同一种问题只记一次（`kernel/inbound_cert_reload.go`，守卫 `TestFileCertificateReload`、`TestFileCertificateReloadConcurrent`、`TestFileCertificateRetriesAfterLoadFailure`、`TestFileCertificateKeepsValidOverExpired`、`TestFileCertificateReloadOverTLS`）；入站不重建。「保留还有效的旧证书」只在同一个入站的生命周期内有效：面板推配置重建入站、新配置装不上时回滚恢复旧入站（`restoreInbound`）或 pdnd 重启时，直接装上文件里那一对，哪怕已过期。各入站用到的手填证书经 `AdapterHooks.FileCerts`（`base.FileCertSet`）登记在 `nativeInbound.certs`（回滚恢复的那一代同样登记，守卫 `TestRollbackKeepsCertRegistered`），`NativeCore.InboundCertNotAfter` 读它；加载时保证 `Leaf` 有值（`loadKeyPair`，`GODEBUG=x509keypairleaf=0` 时标准库不填，守卫 `TestFileCertLeafWithoutStdlibLeaf`）。检查与取证书在 `kernel/inbound_cert.go`，规整口径
  `core.NormalizeCertIdentifier` 与面板 `protocol.NormalizeCertIdentifier` 必须一致。vless / vmess 的 acme 由面板不开放（普通 TLS 未开放，xhttp-h3 只手填）；内核 `checkInboundCertificate` 本身接受，口径以面板 schema 为准。
- `security`：vless 是 none / reality（TLS 用 `tls` 键）；trojan 是 tls / reality；vmess 里是加密方式。
- REALITY（`security: reality`）：`dest`、`server_names`、`private_key`、`short_ids`、`max_time_diff`、`xver`。
- 探测回落 `fallback`：`"host:port"` 字符串（trojan、anytls、naive）。

按协议：

| 协议 | 读的键 |
|---|---|
| vless | network、security、tls / cert_path / key_path、REALITY 块、传输块 |
| vmess | network、security（加密方式）、tls / cert_path / key_path、`alterId`（只接受 0）、传输块 |
| trojan | network（tcp / ws / httpupgrade / grpc / mkcp）、security、tls / cert_path / key_path、REALITY 块、fallback、传输块 |
| shadowsocks | `method`（经典 AEAD 五种；2022 只认 `2022-blake3-aes-128-gcm` / `2022-blake3-aes-256-gcm`，`2022-blake3-chacha20-poly1305` 没有 SIP023 身份头，按「不支持的加密方式」拒绝启动入站）、`password`（只 2022 方法有：标准 base64 的服务端身份密钥 iPSK，解出长度必须等于方法的密钥长度，否则入站不启动；用户的 uPSK 由 UUID 算，见 pdnd-kernel 规则文件）；同端口总是 TCP+UDP，带 `network` 键即拒绝；`plugin` 非空即拒绝 |
| hysteria2 | network（只 udp）、cert_path、key_path（必填）、`obfs`（对象：`type: salamander`、`password`）、`up_mbps`、`down_mbps`、`udp_timeout`、`udp_queue_size` |
| tuic | network（只 udp）、cert_path、key_path（必填）、`congestion_control`（cubic / new_reno / bbr）、`alpn`、`zero_rtt`、`auth_timeout`、`heartbeat`、`udp_timeout`；出现 `udp_over_stream` 即拒绝 |
| anytls | network（只 tcp）、cert_path、key_path、`tls`、`padding_scheme`、fallback |
| juicity | network（只 udp）、cert_path、key_path（必填）、`congestion_control` |
| naive | network（只 tcp）、security、tls / cert_path / key_path、fallback |
| socks、http | network（tcp；socks 另可 udp）、security、tls / cert_path / key_path |
| shadowtls | network（只 tcp）、`password`、`version`（缺省 3）、`strict`、`server` 或 `handshake_server`（必须写成 host:port：配置文档摊平后 `server_port` 永远是入站端口）、`wildcard_sni`、`method`（内层 shadowsocks 方法） |
| mieru | `transport`（tcp / udp） |

数字一律经 `internal/confnum` 解析（JSON 数字与数字串都认）：gRPC 下发与冷启动读落盘缓存（`node/startup.go` 经 `installNodeConfig`）都按 UseNumber 解码，数字是 `json.Number`；回滚重装的 `activeConfig` 快照（`cloneConfigMap` 普通解码）是 float64，只认 float64 的 type switch 线上永远读不到（`speed_limit_kbps` 曾因此设了不生效，守卫 `TestNodeSpeedCapKbps`、`TestNodeCapEnforcedEndToEnd`）。两个限速键（`kernel/limiter_scope.go` 的 `envelopeLimit`）例外地不认字符串，写错的配置当不限；时长类键（udp_timeout、auth_timeout、heartbeat、max_time_diff）
接受秒数或 Go 时长串。改内核读的键要同步这张表与面板的配置组装。

## 分流规则集（node/rule_sets.go、route/ruleset.go，能力 `rule_sets_v1`）

- 面板把路由条件 geoip（国家网段）、geosite（域名分类）展开成规则集，按内容摘要经 `SessionResponse.rule_sets` 单独下发，排在引用它的 ServerConfig 之前；节点不带 geoip / geosite 库。内容是 JSON 对象，只认 `domain`、`domain_suffix`、`domain_keyword`、`ip_cidr` 四个字符串数组，未知键、空值、坏网段整份拒收；一份上限 `route.MaxRuleSetBytes`（3 MiB，面板 `maxRuleSetBytes` 同值，单帧 4 MiB 留余量）。`rule_set` 匹配器命中引用的任一规则集即可，规则集内是「域名命中任一域名类条目，或 IP 落在任一网段」，与同一条规则的其他条件仍是与。
- 存储按摘要一份、编译一次，节点之间共用；落盘 `<cache_dir>/rulesets/<摘要>.json`（原字节，0600 / 0700），冷启动的缓存配置靠它装上。Hello 的 `rule_set_sha256` 报盘上有的（没落盘时报内存里的），面板只补发缺的。落盘失败（`errRuleSetNotPersisted`）照样留在内存里用，只记 Warn；盘上没有那份时每次收到都补写（Hello 不报它，下一条流面板会重发）。摘要拼进落盘路径（还会删坏文件），`ruleSetStore.get` 自己核 64 位小写 hex，不只靠 `parseRuleSets`。
- 收不下（摘要对不上、超过上限、内容坏）只记 Warn、不存；引用了本机没有的、或盘上那份核对不过（删掉）的，配置报 `rule_set_missing`，旧配置照常服务。面板收到这个原因就把引用到的规则集当成节点没有、重发；规则集一到，因它失败的节点立即重装（`onRuleSets` 把重试点提到现在），不等退避。
- 清理（只留在服务与待重试的配置引用的）只在流断开、冷启动与吊销时做：面板在一条流里认为节点已有的，节点不能在同一条流里删掉，否则面板不会再发。
- 守卫：`node/rule_sets_test.go`（真 NativeCore、真 socks 入站：命中域名分类与国家网段被拦、只换规则集热换；摘要不符与超上限报缺、重发后立即重装；冷启动从盘上装、盘上坏的报缺；断流清理；`TestRuleSetStoreGuards`：`../` 摘要不碰别处的文件、落盘失败照用、恢复后补写）、`route/ruleset_test.go`。

## 分流规则审计（kernel/audit_hits.go、node/audit_report.go、route/audit.go，能力 `audit_v1`）

- 规则带 `audit` 编号时，内核在建上游处（与访问留证同一个点）用选出站的同一次匹配同时拿出站与首条命中规则的编号（`routedDataPlane.DialTCP` / `ListenUDP` 各一处经 `Runtime.route`，不另过一遍规则表：用不到按需解析时走 `Engine.MatchAudit`，域名目标遇到 IP 类条件时走 `Engine.Route`，同一次匹配还交回分流的解析 `outbound.Routed`，照样带到拨号，见 pdnd-kernel「分流规则匹配」），再经 `Runtime.dialTag` / `listenTag` 拨号（出站是组时照样按成员试，守卫 TCP `TestAuditedRuleToGroupDialsMember`、UDP `TestRuleToGroupListensViaMemberUDP`），给（入站, 账号, 编号）计一次；排在前面的规则先命中了就不算。带 IP 类条件的审计规则对域名目标按同一次按需解析判命中，只比域名字符串就永远计不到（守卫 `TestAuditedIPRuleCountsDomainTarget`；带 zone 的 IPv6 目标（`::1%lo`）同 Match 先去 zone，守卫 `route.TestMatchAuditZonedIPv6`；带审计的 IP 段规则命中时拨号只连 `Use`，守卫 `TestTCPDialUsesRoutedAddrs` 带审计的两格）。规则表里没有审计规则时 `MatchAudit` 就是 `Match`，计数直接返回，没有额外开销（基准 `kernel/audit_dial_bench_test.go` 的 `BenchmarkRoutedDialAudit`）。只记编号和次数，不记目标与来源；计数只在内存，全部入站合计至多 65536 个组合，超了新组合不计、丢掉的次数在下次取走时记一条 Warn；进程重启丢掉没取走的。守卫：TCP 与 UDP 各一条经真内核的上报用例（`TestAuditHitsReportedThroughRealKernel`、`TestAuditHitsCountUDPThroughRealKernel`）。
- 上报节拍取走计数，按（节点, 账号, 编号）并进待报（至多 65536 条，超了丢新的并计数）。一次只有一份在途（至多 5000 条，多的等这份确认再封）：收到 `AuditAck` 才丢，2 分钟没回执或换了新流原样重发（同一 report_id、同样内容）；封好超过 30 天（`auditMaxInflightAge`，墙钟与单调钟各量一遍，同流量报告的 `expired`）还没确认就丢掉、记 Warn、不再重发：面板的去重行 `purge_audit_reports` 留 35 天，过了再发就是同一份命中记第二次（守卫 `TestAuditInflightNotResentPastPanelDedupe`，写死 35 天）。面板 Welcome 没声明 `audit_v1`（旧面板）时取出即丢，免得越积越多；断线期间照常累加。
- 守卫：`node/audit_report_test.go`（真 Runtime：命中计数、上报、ack 后清、超时与新流重发、旧面板丢弃、条数上限分份）、`kernel/audit_hits_test.go`、`route/audit_test.go`（首条命中口径、无审计规则不过表）、`panel/session_audit_test.go`。

## 多面板（一个进程接多个面板）

- 主面板是 `config.json` 的 `panel` 段（安装器只管它）；其余面板写在 `panels` 数组或配置目录的 `panels.d/<名>.json`（`pandora-native add-panel` 写的就是这个，`addpanel.go`）。接入顺序固定：主面板、数组、抽屉文件按文件名；同机端口先到先得，顺序决定冲突时谁占端口（`panels.go` 的 `loadPanelDropins`）。名字与身份目录不许重（`validatePanels`），两个面板身份相同或 tag 前缀碰撞直接启动失败。
- 每个面板一个 tenant（`tenants.go`）：自己的身份、会话、`node.Server`、落盘缓存与证书目录（`<cache_dir>/panels/<名>/`），共用同一个内核。单面板时 `kernelFor` 给的就是内核本身，行为与加多面板之前一致；多面板时给加了 tag 前缀的视图，流量、在线人数按前缀拆分，两个面板碰巧用同一个节点 id、用户 id 也不串账。
- 身份读不到：单面板启动失败；多面板时只跳过那个面板、记 Error，全都不可用才失败（`loadTenantIdentities`）。证书来源拼成一份，同一域名取到期最晚的那张（`certSources`）。只有主面板声明在线升级。
- 关停（`shutdownTenants`）：先关内核取走最后一轮流量，再各面板并行把属于自己的那份报给自己的面板；某个面板卡住不拖累别的，总时限要落在 systemd 的 `TimeoutStopSec` 里。
- 面板之间互信、不做隔离（用户 2026-11-30 定）：记账隔开了，权限没隔开；加进来的面板一样能下发整机生效的防御设置与规则包、让本机替它申请入站证书。`add-panel --help`（`addPanelUsage`）与 `release/README.md`「多面板」一节写同样的话，改一处同步另一处。
- 守卫：`panels_test.go`（配置顺序与校验、身份跳过、证书取舍、关停分账）、`node/multipanel_kernel_test.go`（两面板一内核账目精确、端口冲突不泄露别的面板的节点 id、吊销一个面板不影响另一个、关停分账）。
