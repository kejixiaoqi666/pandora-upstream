---
globs:
  - "panel/internal/module/node/**"
---

# 节点模块：编排、下发与会话

节点授权、删节点与删服务器的退款预检、流量入账与链式倍率的改动先逐条对照 `money-checklist.md`（动钱代码自查清单）。本文件里同类的零散说法照旧有效。

## 通道与装配
- 签安装令牌（`IssueBootstrapToken`）带幂等认领时在业务事务里 `CompleteUnreplayable(201)`：响应含令牌明文，不许落进幂等表；端口经 `UseIdempotency` 装配，没装配时带认领的签发失败关闭。
- 节点通道有三种传输，业务共用一份（`wire.Enroll`、`wire.Driver`，业务在 `service/session*.go`、`session_store.go`、`session_inbound.go`）；不再有 UniProxy HTTP、Ed25519 签名心跳、节点 SSE：
  - gRPC（主通道，`grpc/`，`grpc.node.addr` 缺省 :9443）：`EnrollmentService.Enroll`（首次接入）与 `ControlService.Session`（mTLS 双向流）。
  - WebSocket（备用，`channel/ws.go`，与下一种同在 `channel.node.addr` 缺省 :9444 的一个 TLS 监听上）：`/pandora/node/v1/ws/session` 帧内再跑一层 TLS 1.3 + 客户端证书（内层 mTLS），外层 TLS 可以由 CDN 终结，CDN 只见密文；`/pandora/node/v1/ws/enroll` 接入，内层只有服务端 TLS、节点钉 CA 指纹。经 CDN 时对端地址是 CDN 边缘，所以 WebSocket 接入标 `ViaProxy`：对端地址只用于限流、审计与机器记录，不回填 `servers` 的公网 IP 与地区（链式落地 `chainLinkHost` 会拿公网地址去连）；机器记录另存 `server_instances.remote_via_proxy`（迁移 00191，存量行为 false），后台机器列表回 `remote_via_cdn`、在地址旁标「经 CDN，不是机器地址」，换机弹窗不拿它预填新地址（用例 `TestEnrollPublicIPFillPG` 末段）。
  - HTTPS 长轮询（备用，`channel/poll.go`，直连、外层 mTLS）：`/pandora/node/v1/poll/{open,send,recv,close}`，每个请求都按 mTLS 客户端证书现判身份，会话绑 server_id 与实例（证书序列号对应的机器），换机器的请求拒绝；`/pandora/node/v1/enroll` 是 HTTPS 接入。
  - 路径常量在 `channel/server.go`，节点端 `pdnd/panel/transport_*.go` 与 `release/acceptancepanel` 按同样的字面量实现，改了一起改。
- 会话管理器在启动时装配：`NewSessions` → `UseSessions`；`serve` 里 `go m.Run(ctx)`，gRPC `GracefulStop` 前先 `Sessions.Shutdown`（`service/session.go` 文件头注释）。
- 访问留证 `access_v1` 在建流时按 access 的开关协商（`service/access.go`，读开关出错按声明）；会话记下节点有没有提供（`accessOffered`）。开关切换后 `Sessions.RenegotiateAccess` 只给提供过且协商结果与新值不同的会话错开发 `OutReconnect`（`ErrSessionRenegotiate`，gRPC 映射 Unavailable）；实例页的能力原因按协商结果写。正在建流、还没登记的流由 Open 登记时按协商代数（`Sessions.accessGen`）补判，代数变了且协商结果与新值不同就同样让它重连。读开关失败时建流按声明 access_v1 处理，实例页会显示支持，直到下次重连。开关变化只在执行 `SetSwitch` 的那个 serve 进程里触发重协商（进程内的 `SwitchChangeListener`），多 serve 实例时要改成经 Redis 广播。
- 前缀名单分两路刷新：`RefreshIPLists` 只拉缺省的 Tor / 云名单（app 的 `ipIntelGate` 按开关 `security.ip_intel_fetch` 拦），`RefreshGreyLists` 只拉配置里的灰名单（不归开关管）；任务 `ipListsRefresh` 两路都调，一路失败不耽误另一路。
- 节点日志的 `server_id` 只由鉴权拦截器挂到流 ctx 的 logger 上（`grpc/interceptors.go` 的 `authorize`）；`control.go` 的 `withStreamLogger` 只管 req_id，会话层只加 `session_id`，不要再 `With` 一次 server_id。

## 下发纪元（Redis）
- 会影响名单的写：事务里 `MarkUsersChanged`；会影响节点配置文档的写：`MarkConfigChanged`（`service/epoch.go`）。提交后 `INCR node:users_epoch` / `node:config_epoch` 并 `PUBLISH node:changed`；丢通知时 `EpochPoll`（缺省 5s）与 `FullResync`（缺省 15s）兜底（`service/session.go`）。
- 订阅侧影响名单的事实经 `SubscriptionsChanged` 直接 bump，不经过 `MarkUsersChanged` 登记（`epoch.go`）。
- 改协议/端口/路由/删除等具体入口以代码里是否调 `MarkConfigChanged` / `MarkUsersChanged` 为准；`PatchNode`（事务内主体是 `patchNodeTx`，批量修改复用它）只在 `protocolChanged` 时推配置纪元、换池推名单纪元、超限标记变了两个都推，每次都 `MarkLinesChanged`（`service/nodes.go`）。
- 只影响订阅线路、不影响节点端配置与名单的写（中转、标签、倍率）用 `MarkLinesChanged`：提交后只清本进程的线路缓存，不推纪元（`epoch.go`）。

## 名单与线路资格
- 名单 `Rosters`、订阅线路 `node_source.go` 共用 `poolAdmits`（`service/delivery.go`）；池限组时空名单 = 不限，默认组用户进不了限组池。
- 后台节点列表 `state=cert` 与仪表盘 `CertAttentionNodes` 共用 `repo.CertAttentionBaseCond` / `CertFailingCond` / `CertExpiringCond`（`repo/report_reads.go`，两个占位符依次是 IP 证书、域名证书的门槛，service 按 `CertExpiringIP` / `CertExpiringDomain` 算好传入）；别在别处另写一份证书门槛。
- 「节点自己能不能下发」只有 `repo.DeliverableNodeCond`；「服务器上该跑哪些节点」只有 `repo.ServedOnServerCond`（`repo/repo.go`）。订阅拉取、后台列表「是否下发」都引用前者，不另写 SQL 变体。
- 心跳超时不写进 `DeliverableNodeCond`；从没心跳过的服务器不满足条件。运行异常只降级：`repo.NodeDegradedCond`，`preferFresh` 先摘降级节点，全是降级时仍下发（`repo/delivery.go`、`service/delivery.go` 的 `HeartbeatFreshWindow`）。
- 会话里的名单状态跟着配置里的节点集合走（`service/session_roster.go` 的 `realignRostersLocked`、`rosterState.needFull`）：节点从下发配置里拿掉（能力门跳过、文档生成失败）时，节点端停掉入站、连内核用户表与本地镜像一起丢掉；加回来时节点端是空名单、不会自己要，名单没变时 `applyRosters` 也不会再发。所以拿掉和加回时都置 `needFull`（作废确认版本、撤掉没发出的名单），加回时先撤后排一份最新名单的全量，保证排在这次配置后面；名单还没算过就清掉 `latestVersion`，让下一次计算发全量。`needFull` 要等一份全量在节点已在已发配置（`cfgSent`）里时真正出队才清（拿掉期间发出的全量只落进节点端的占位节点，不算）；期间 ok 回执不写 `confirmed`，所以名单怎么变都只排全量，既不降成增量，也不因「回到已确认版本」被撤掉。awaitFull 同时清掉 `sentAt`，补发的全量出队时重新起算；会话诊断（`session_diagnostics.go`）只数 `cfgWant` 里的节点，被拿掉的节点等不到回执，不算在等。不对齐的后果是全体用户认证失败、恢复配置也不自愈。守卫 `session_roster_realign_test.go`（`rosterPeer` 照节点端的做法收消息，增量开关两种会话各跑一遍，含迟到的旧回执、加回后名单又变或回退、占位节点）。
- 名单版本 `rosterVersion` 前缀 `u1-`（`service/delivery.go`）；同池节点共用一份 `Users` 切片，不要改切片。
- 账号须 `identity` 的 `ActiveUserGroups`（封禁即断）；可服务订阅来自 `subscription.ServingSubscriptions`。

## 订阅线路缓存
- `DeliverableNodes` 的结果按（套餐版本, 用户组）在进程内缓存 5 秒（`service/delivery_cache.go`：expirable LRU 1024 个键 + singleflight 合并同键并发未命中，出错不缓存）。订阅 id、用户 id 不进键，现算也不能依赖它们；要加新输入就得同时改键。
- 失效：本进程推进下发纪元时（`epoch.go` 的 `bumpErr`）整份清空，后台改了线路下一次拉取就是新的；心跳失联等别的变化最多晚 5 秒进订阅。缓存第一次用到时才建（库的清理 goroutine 停不掉）。不是安全边界：能不能连看节点名单（纪元推送），订阅与账号资格由拉取路径每次现查。
- 返回的切片与 `render.Node.Config` 被所有命中者共享：调用方只读不改；不要在事务里调（事务内的读会经缓存给到别人）。测分层、过滤逻辑用不经缓存的 `loadDeliverableNodes` / `deliverableFromRows`（`service/node_source.go`）。

- 订阅线路的能力门（`service/node_source.go` 的 `deliverableFromRowsLoc`）：端口跳跃（`gateHy2Hop`）与 Shadowsocks UoT（`gateSSUoT`，`client_udp_over_tcp`，能力 `ss_uot_v1`）在服务器不是每台在线机器都支持、或服务器不在线时，从候选行的协议配置里去掉对应键，节点照常进订阅。两个能力都在 `gatedFeatures` 里，集合翻转时 `markDirty` 只重推节点配置，不清订阅线路缓存（`lineCache`），订阅最多晚 `deliveryCacheTTL`（5 秒）跟上。混着新旧机器的残留窗口：客户端拉到带 UoT（或跳跃端口）的订阅之后，同一服务器上才上线的旧机器不认，这期间客户端 UDP 不通，直到下次刷新订阅（客户端缺省约 12 小时）；端口跳跃是同一取舍，升级节点端时先把整台服务器的机器升齐。守卫 `ss_uot_gate_pg_test.go`（不在线、全部支持、混进旧机器、旧机器离线、全部离线）。

## 生效路由与配置文档
- 合并只有 `mergeRouting`（`service/routing.go`）：层序节点私有 → 各路由组（`sort_order, id`）→ 全局；规则按层拼接，出站从低到高同 tag 覆盖且保留首次位置。读层用 `nodeRoutingLayers`（`service/routing_layers.go`）。下发配置用 `ServerConfigs`（`service/config_docs.go`），不要另写合并。
- 内置出站 `direct` / `block` 保存时经 `canonicalRouteTag` 规范成小写；自定义 tag 大小写敏感。
- 写路由用 `refuseNewDangling`：只拒本次新造成的悬空引用（`service/routing_write.go`）。
- 出站类型表 `routingOutboundTypes`（`service/routing.go`）与库里 `node_outbounds_type_check`（迁移 00207 加了 `group`）、前端 `OUTBOUND_TYPES` 三处一起改；节点端先实现并注册再放开。
- 出站组 `type=group`（`service/routing_group.go`，X3-6）：settings 只认 `members`（1–16 个，规范成内建小写，不能是 block、自己、重复）、`strategy`（fallback / hash）、`probe_url`（只 http，主机是 IP 时只收公网，`safehttp.IsPublicAddr`；主机名不能是 localhost、*.localhost。别的域名不在面板解析：direct 成员的检查在节点端按 `core.DialPublic` 口径拨，代理成员探的是代理那一侧，设计之内）、`probe_interval_s`（5–600），取值与 pdnd `kernel/outbound_group.go` 两边各写一份。保存时 `checkRoutingRefs` 查成员在本次可见的出站里、本范围内不嵌套、同一成员在几个组里的检查地址相同（节点上一个成员只用一个检查地址；比较前空串换成缺省地址 `defaultGroupProbeURL`，与 pdnd `defaultProbeURL` 同值）；别的范围同名出站后来被删或换成组，保存挡不住（`refuseNewDangling` 只看规则），下发前 `docGroupState` 按合并后的文档再查（含跨范围的检查地址冲突），不可用就跳过这个节点并写 `nodeGroupInvalidMsg`。
- 出站源 IP `settings.send_through`（`service/routing_send_through.go` 的 `normalizeSendThrough`）：IP 字面量、映射地址写成 IPv4、拒通配 / 组播 / zone / IPv6 链路本地（fe80::/10，不带网卡名绑不上），空值去键；block 与组不能带。与 pdnd `outbound.SendThrough`、前端 `sendThroughProblem` 三处各一张用例表（节点端不拒链路本地：旧数据不因此整份分流作废，绑不上只是那个出站连不出去）。下发门只算「用得到」的出站（`docUsesSendThrough`：被规则、final 引用的，与被引用的组的成员），闲置出站带了源 IP 不让旧服务器上的节点被跳过。
- 心跳里的出站组健康（`NodeRuntime.OutboundGroups`）只放会话内存（`service/session_groups.go`）：每拍整份替换，只留这条会话下发了名单的节点，至多 512 条、名字超长或空的丢掉，经 `TransportFacts` → `InstanceView` → 机器列表 DTO `outbound_groups`；不落库、不参与下发判断。
- 分流规则审计（`service/audit.go`，能力 `audit_v1`，迁移 00178 的 `node_routes.audit_id` 归 node，外键指 access 的 `audit_names`，ON DELETE RESTRICT）：
  - 规则可带审计名（`RoutingRule.Audit`，handler DTO `audit`，空 = 不审计）。`validateRouting` 用 access 的 `CleanAuditName` 校验并清掉调用方带来的编号；三个写路由入口（全局、节点私有、路由组）在事务里、`ReplaceScopeRouting` 之前调 `resolveAudit`，经 `AuditSink.EnsureAuditNames` 把名字换成编号写进 `audit_id`；`loadScope` 读出后 `fillAuditNames` 补名字，生效预览另由 `fillEffectiveAuditNames` 补。没装审计端口时带审计名的保存回 422，不静默丢掉。路由的 revision 按编号算（`revRule.AuditID`），改审计名就改了版本。不直接读写 `audit_names`。
  - 配置文档 `routes[].audit` 只在编号 > 0 时写，不按 `audit_v1` 分文档：旧版节点端忽略不认识的键，所以同一服务器上新旧机器拿到的文档一样，不进 `gatedFeatures`。
  - 会话：节点 Hello 声明 `audit_v1`、面板装了审计端口（`UseAudit`，没有开关）才协商；`HandleAudit` 收 `AuditReport` 转给 access 的 `IngestAudit`，成功或 `ErrAuditInvalid` 回 `OutAuditAck`（传输层 `AuditAck`），临时失败不回，节点 2 分钟后按同一 report_id 重发。没协商的流发来的忽略。
  - 守卫：`session_audit_test.go`（协商、ack 的三种结果）、`routing_audit_pg_test.go`（登记、大小写沿用、伪造编号不认、revision、配置文档带编号、预览补名、节点私有、422、没装端口）。
- 降级门（`serverConfigsWithSkips` 末尾、`dropDocKeys`）：端口跳跃（`hop_ports` / `hop_interval`，只 hysteria2、hy3）与节点总带宽（`bandwidth_limit_mbps`，所有协议）在服务器不是每台在线机器都声明对应能力（`hy2_hop`、`bandwidth_limit_v1`，判定同 `featureSupported`）时，下发前去掉这些键照常下发，摘要按实发字节重算，存储不变。不要改成跳过节点：跳过会让这台服务器的全部机器停掉这个入站（朋友那边一台新机六台旧机、加上总带宽后整个节点下线就是这样）。这两个能力都在 `gatedFeatures` 里，旧机器上线、下线时重算下发。守卫 `TestHy2HopConfigDowngradeAndAckPG`、`TestBandwidthLimitDowngradeNotSkipPG`（含没设上限的节点下发字节不随能力变）。
- 跳过门（`serverConfigsWithSkips` 的能力门那一段）：三协议之外，出站组、出站源 IP、监听 IP（`outbound_group_v1`、`send_through_v1`、`listen_ip_v1`，`docFeatureProblem`）在服务器不是每台在线机器都声明时**跳过用了它的节点**并写原因，存储不变。与降级门相反，这三项不能去键照发：去掉组整份分流都变了，去掉源 IP、监听 IP 管理员配的出口与入口悄悄换成别的 IP；旧节点端对它们也不报错（fless、fraw 的严格入站则整份拒收 listen_ip）。没用的节点文档逐字节不变。三个能力都在 `gatedFeatures` 里，旧机器上线、下线时重算下发。守卫 `TestRoutingFeatureGatesSkipNotDropPG`（每次只缺一个能力只跳过对应节点、旧机器离线恢复原摘要、合并后成员被删跳过）。 被这三项跳过的节点也不进订阅（`node_source.go` 调 `dropFeatureSkipped`，同三协议门）：对全部候选节点批量读一次分流（`nodeRoutingLayers`），按下发同一份写法（`routingDocPart`）组装分流，与节点自己的协议配置（监听 IP）各过一遍下发门同一个 `docFeatureProblem`。不能只读缺能力的服务器上的节点：组成员不可用（合并后成员被删、两个范围给同一成员配了不同检查地址）与能力无关，服务器全是新机器也跳过（#121 复审 R1，原先只看 `uses` 丢了 `valid`，用户拿到死线路）。订阅侧跳过与下发门共用 `docFeatureProblem`，改门只改这一处，不在订阅侧另写判断。规则集（geoip / geosite）的能力门在下发时由 `applyRuleSets` 在改写之前判，订阅侧用同一个 `routesUseRuleSets` 加 `featureSupported(FeatureRuleSets)`，只拿掉「不支持」的；规则集数据还没备好（`errRuleSetPending`，暂缓下发）的节点照旧跑现有配置，留在订阅里，所以订阅侧不取规则集数据（#121 第三轮复审，#119 留下的缺口）。服务器支持规则集、但取数据出错（没装城市库 `ErrNoCityDB`、国家不在库里、网段计算失败）被下发跳过的节点不从订阅拿掉，与其他生成失败（ECH、自签证书、派生密钥）同口径：订阅不现算整份文档，后台节点列表显示「面板生成配置失败」（协调线程 12-01 定）。不现算整份配置文档：`serverConfigsWithSkips` 还要读 ECH、自签证书、派生密钥，那些出错不该连累订阅（试过，测试环境没装 ECH 封存器时订阅整份失败）；多出的这趟读有订阅线路缓存（5 秒）兜着。守卫 `TestRoutingFeatureGatesLeaveSubscriptionPG`：每个阶段（全部支持、混进旧机器、旧机器离线、各缺一项能力，含 `rule_sets_v1`）同一份数据比「下发跳过」（不含暂缓）与「订阅缺少」两个集合，要求相等；暂缓下发的规则集节点在支持时留在订阅里。
- 单个节点的文档生成失败只跳过该节点（`assembleServerConfigs` 返回跳过集合），同批其余服务器与节点照发；不要改回整批失败。被跳过的节点不在下发的文档里，节点端会停掉它的入站直到配置修好。ERROR 只在下发路径记（`ServerConfigs`，供配置纪元与建流对齐）；只读路径（节点列表、`ConfigLaggingCount`）调 `serverConfigsWithSkips` 不记日志：列表把这些节点显示为 failed（「面板生成配置失败：…」），落后计数算上它们。
- 分流规则集（`service/rule_sets.go`、`service/geosite.go`，能力 `rule_sets_v1`）：路由条件 `geoip`（两位国家代码或 `private`）与 `geosite`（v2fly 分类名，可带一个 `@属性`）只在面板展开，`serverConfigsWithSkips` 在链式段之后、能力门之前经 `applyRuleSets` 把它们改写成 `rule_set: ["geoip-cn", …]`，写 `rule_sets`（名字 → 摘要）并按新 JSON 重算摘要；没有这两类条件的文档逐字节不变。内容挂在 `NodeConfigDoc.RuleSets`，会话（`session_queue.go` 的 `putConfigLocked`）只把节点还没有的（Hello 的 `RuleSetSHA256` 与已出队的）挂在同一条配置上，传输层先每份一条 `RuleSets` 再发配置（`wire/convert.go`）；节点回执 `rule_set_missing` 时 `resendRuleSets` 把这个节点引用的当成没有、补发一条（普通消息，计入队列上限）。
  - 能力门：用了规则集的节点要服务器全部在线机器都报 `rule_sets_v1`，否则跳过并写 `nodeRuleSetsUnsupportedMsg`（`gatedFeatures` 已含它，能力翻转重算）。门在 `withRuleSets` 里、展开之前判（`routesUseRuleSets`）：旧服务器不去取数据，也不会因为数据没备好被记成暂缓、看不出是版本问题。
  - 暂缓（`errRuleSetPending` → `configSkip.Hold`）：国家网段还在后台算、或域名表还没下载到时，下发路径给一条 `Hold` 文档，只冻住这个节点（协调线程定：别的节点照常，不改成超时后跳过）：会话的 `heldDocsLocked` 先看这条会话里节点端（将）有什么（`cfgWant`：Hello 报的加本会话排过的）：没有这个节点就不带（不在新机器上拉起没在跑的节点）；摘要与 `Sessions.lastDocs`（`rememberDocs` 记的每台服务器上一份整份文档）里那份相同才沿用，别的节点照新的全量增删改；重现不出节点端那份（面板重启后、缓存已淘汰、重连后报的是另一版）才整台这一轮不发、记 Warn，不拿缓存把节点退回旧版。`lastDocs` 在 `Tombstone`（删除、退役、整台吊销）时清掉，全部机器断线超过 `lastDocsOfflineTTL`（30 分钟）的在下一次有服务器断线时清掉。只读路径经 `configSkipState` 记成 `pending` 加 `phase=held`，后台节点列表显示「暂缓下发」与原因（域名表的带 `ip_intel_status.last_error`）。数据备好后国家网段经 `UseGeoIPSets` 登记的回调调 `Sessions.ConfigChanged`，域名表入库时推配置纪元。算失败（遍历出错）、没有城市库（`geoip.ErrNoCityDB`；城市库之后放上的，`External.Reload` 接上后回调 `CountrySets` 重算再通知）、国家没有网段、分类不存在、超过 `maxRuleSetBytes`（3 MiB，与 pdnd `route.MaxRuleSetBytes` 同值）都是普通跳过，不暂缓。
  - 国家网段来自 `pkg/geoip` 的 `CountrySets`（外部城市库，只算被问到的国家，后台算、换库重算）；规则集按（值, 库版本 / 数据摘要）缓存编码结果。
  - 域名表：`RefreshGeoSite`（任务 `node:geosite_refresh` 每 10 分钟）先查 `repo.RoutesUseGeoSite`（有启用的规则、且节点私有规则的节点没删），没有就不出网；有数据后距上次尝试不到 `geoSiteRefreshEvery`（6 小时）也不出网。拉取跟 https 跳转（GitHub 发布附件要跳两次，最多 5 次），下载错误过 `plog.StripURL`（跳转地址的签名查询串不进 `last_error` 与日志），核 `.sha256sum`、完整解析、分类数 ≥ 500、条目缩水 ≤ 30%（整数比较，正好三成照收）才存进 `ip_intel_datasets`（source = `geosite`），同事务推配置纪元。app 的 `ipIntelGate.RefreshGeoSite` 再按开关 `node.geosite_fetch`（00206 种为开）拦。组装配置时第一次遇到 geosite 条件才 `syncGeoSite` 比对库里的生效版。写路由（`validateRouting`）在已有数据时核对分类存在，拼错的回 422；没数据时不拦。
  - 守卫：`rule_sets_test.go`（改写、暂缓与跳过的区分、上限、会话补发与旧会话不变、`TestSessionHoldOnlyFreezesHeldNode`：B 暂缓时 A 改端口 / 停用照发、新服务器上 A 的第一份照发；`TestSessionHeldDocsAfterReconnect`：重连后同一版沿用、另一版整台不发、没报不带；`TestSessionHeldAtOpen`：建流就暂缓且重现不出时整台不排、B 仍在 cfgWant；`TestSessionRemembersAlignedDocs`：与节点端一致时也记文档；`TestSessionsLastDocsBounded`）、`rule_sets_pg_test.go`（能力门在暂缓之前、Hold、域名表下载的出网条件、校验和、跨进程加载、写路由 422）、`rule_sets_guard_pg_test.go`（各道闸的边界：499/500 个分类、缩水 30%/30.1%、跳 5/6 次、跳到 http、超大小上限（`geoSiteRT.maxDownload` 测试注入 1 MiB，生产 16 MiB）、读回摘要不符退上一版；拒收时旧数据留着、失败记状态、暂缓原因带上次失败）、`pkg/geoip` 的 `TestCountrySetsCityArrivesAfterStart`、`wire/convert_test.go` 的 `TestRuleSetsToProto`。

## 节点补齐 Xboard（迁移 00045）
- 标签 `nodes.tags`（jsonb 字符串数组）：规范化只有 `NormalizeNodeTags`（去首尾空白、非空、无控制字符、≤`NodeTagMaxRunes` 字、不分大小写去重留首次、≤`NodeTagsMax` 个，`service/node_xb_fields.go`）；库里 `nodes_tags_shape` 钉数组、≤10 个、元素都是字符串；后台列表 `?tag=` 按 `n.tags @> jsonb_build_array(?)` 精确筛；标签只在后台用（筛选、批量修改），订阅线路（`repo.DeliveryNodes`、`render.Node`）不取标签，用户端与订阅文件都不出（用户 2026-10-14 定）；中转没有自己的标签。
- 每周期流量上限：`traffic_used_bytes` 是实际字节（不乘倍率），在 `IngestTraffic` 同一事务由 `repo.AddNodeUsage` 累加（一条语句，CTE 按 id 升序 `FOR NO KEY UPDATE`，PG18 `RETURNING old/new` 判新超限），新超限推配置与名单纪元。超限只写 `traffic_exceeded_at`，不改 `serving_status`；它已并入 `DeliverableNodeCond` 与 `ServedOnServerCond`，库里 `nodes_traffic_exceeded_shape` 钉住它与「有上限且已用 >= 上限」同真同假：改上限的写（`patchNodeTx`）按锁住的行用 `nodeExceededAt` 重算，不要只改上限不改标记。
- 清零：任务 `node:traffic_reset`（每 5 分钟，`task/task.go`）按站点时区 `trafficPeriodStart`（短月取月末）清到期节点；后台手动重置 `ResetNodeTraffic` 要幂等、审计 `node.traffic_reset`。原来超限的清零后推两个纪元恢复下发。设或改重置日不清零已用（用户 2026-10-14 定）：`patchNodeTx` 在同一事务里把 `traffic_reset_at` 推到 max(原值, 按新重置日算的本周期起点)（`UpdateNodeSpec` 写 `GREATEST`，只推后不前拨），定时任务只在下一个重置日清零；重置日没变不推；批量修改走同一段；超限标记按锁住的行照常重算。例：9-01 上线、10-14 已用 600 GB 时设上限 1 TB、重置日 20 → 600 GB 照算，10-20 清零（`traffic_reset_day_pg_test.go`，含短月）。
- 时段倍率 `traffic_rate_schedule`：站点时区半开区间 `[start, end)`，不跨零点、不重叠、≤`NodeRateScheduleMax` 段（`ParseRateSchedule`）。扣量按面板收到上报的时刻取 `effectiveRate`（proto 的流量上报没有时间戳，收到时刻即窗口结束时刻），没命中用 `traffic_rate`；规则坏了记 Warn 按基础倍率。节点端断线后补报的流量按面板收到补报（重连后）那一刻的倍率计，是已定口径不是缺陷。站点时区只在本份上报（或本次装载的候选节点）里有节点配了时段时才读（`rateScheduleSet`），没配的不多一次读库。订阅与用户端显示的倍率是线路装载时刻的生效倍率。
- 中转节点 `node_relays`（Xboard `parent_id` 的等价物）：独立表，只出现在订阅里，紧跟父节点、继承父节点的协议配置、倍率、ECH、池与资格、分层事实，只换名称/地址/端口，可选 SNI / Host 覆盖（`relayRenderNode`，`service/node_source_relay.go`；父节点的 Config 被缓存共享，只能浅拷贝后改）。中转不占端口、不进配置文档与名单、没有状态机；父节点只能是 nodes 里的节点，天然不能挂中转；每个父节点最多 `relaysPerNodeMax`（20）条。REALITY 父节点的中转 SNI 只能填父节点 `server_names` 之一（否则握手必败，新建与修改回 422 `sni`，`relayCheckSNI`）；父节点地址是 IP、开了 TLS 又没配 server_name 时，列表接口的 `sni_hint` 提示给中转填 SNI（`relaySNIHint`，`service/relays_sni.go`）。改父节点的 server_names 不回头校验已有中转。与「自定义出站链式转发」（`node_outbounds`，节点出口再经别的代理）是两回事：那个改节点的出站，这个改用户的入口。订阅线路的中转与 ECH 都在 `repo.DeliveryNodes` 那一条 SQL 里用标量子查询取，不加往返。
- ECH `node_ech_keys`：密钥由 `protocol.GenerateECHKey` 生成（与 Xboard 同格式），私钥经 Sealer 封存（AAD `node_ech_key:<节点 id>`），审计、日志、错误里不出现私钥。每节点至多一把当前钥；轮换后旧钥再下发 `ECHRetiredKeyGrace`（7 天）供拿着旧订阅的客户端解密；满期只由任务 `node:ech_purge`（每小时）判定，它删行并推配置纪元，读路径（`ECHKeysByNodes`、`GetNodeECH`）不按时间过滤，库里还有的旧钥照常下发与计数（文档最多 `echDocKeysMax` 把），期望文档与节点端手里的才不会错开；停用 `DisableNodeECH` 立即删光。配置文档键 `ech_keys`（当前钥在前、`send_as_retry` 只有当前钥为 true），只在 `protocol.ECHCapable`（按翻译后的内核配置判）时写；订阅只用当前钥。不支持 REALITY 与 QUIC 类协议；开了 ECH 的节点只收 TLS 1.3。
- 批量修改 `BatchEditNodes`（`service/nodes_batch.go`）：白名单字段（池、倍率、标签、服务状态、流量上限与重置日、时段倍率），一个事务，按 id 升序锁全部节点，状态先走 `BatchNodeStatus`，其余逐个走 `patchNodeTx`；任一失败整批回滚，错误带 `node_id`；上限 `NodeBatchEditMax`；接口要幂等，审计 `node.batch_update`。

## Shadowsocks 2022 服务端身份密钥（共用约定 2026-10-14）
- 每个 2022 节点一把 iPSK，不存库：`HKDF-SHA256(主密钥, info = crypto.InfoSS2022ServerPSK || 0x00 || 方法名 || 0x00 || 节点 id 的 16 字节)`（带方法名：同一节点 128 与 256 两把彼此独立，不是前缀关系），长度按方法（`protocol.SS2022KeyLen`）；派生只有 `service/ss2022.go` 的 `applySS2022ServerPSK`（端口 `PSKDeriver` = `*crypto.Keys`，`UsePSKDeriver` 装配，进 `MissingPorts`）。向量钉在 `service/ss2022_test.go`。
- 配置文档（`buildNodeConfigDoc`）与订阅线路（`deliverableFromRows`）都在 `protocol.KernelConfig` 之后调它：2022 方法写 `password` = base64(iPSK)，其它 shadowsocks 删掉 `password`；没装配派生器时文档只跳过该节点、线路装载回错误。中转经 `relayRenderNode` 浅拷贝父节点 Config，自然用父节点那把。
- 换主密钥会让全部 2022 节点的 iPSK 一起变（节点与订阅同时变，客户端重新拉订阅），是接受的代价；iPSK 只取决于节点 id，线路缓存键不用改。

## 同机端口（先到先得）
- L4 唯一口径：`protocol.ListenL4` = 写入 `nodes.listen_l4` = pdnd `kernel/port_claims.go`（`protocol/port_l4.go`、`protocol/port_l4_test.go`）。
- L4 三种取值 `tcp` / `udp` / `tcp+udp`；shadowsocks 无条件 `tcp+udp`（同端口 TCP、UDP 都听，用户 2026-10-14 定）。冲突口径 `protocol.L4Conflicts`：相等，或一方是 `tcp+udp`；`tcp` 与 `udp` 同端口可共存。门禁按 `protocol.ConflictingL4s` 查占用者（`repo.NodePortHolder`），提示标签 `443/TCP+UDP`。
- 库里兜底是两条部分唯一索引 `nodes_listen_tcp_claim_key`（`listen_l4 IN ('tcp','tcp+udp')`）与 `nodes_listen_udp_claim_key`（`IN ('udp','tcp+udp')`），都译成 `repo.ErrListenClaimTaken`（00038）。改 L4 规则时两条索引、`repo.inventoryErrs` 映射、pdnd 用例表一起改。
- 建（绑了服务器时）、改、绑定 / 改绑都在服务器行锁内 `claimNodePort`；冲突 409。锁序：节点行 → 服务器行（`PatchNode`、`BindNode`）。没绑服务器的节点不占端口：端口唯一索引带 `server_id IS NOT NULL`，端口值只是配置。

## 节点与服务器的绑定（用户 2026-10-20 定）
- 节点是配置，可以不绑服务器（`nodes.server_id` 可空，不用迁移）：新建时 `NodeInput.ServerID` 为 nil 即「暂不绑定」，不锁服务器、不查端口，端口与地址都可以先空着；绑了服务器时端口必填。地址只在在役时必填（`nodeValidateProtocol` 的 `nodeEndpointNeed`：在役要地址，绑了服务器要端口；端口留空时丢掉 protocol 包的端口范围错误）。PATCH 不能把端口清成 0。
- 绑定 / 改绑 `BindNode`、解绑 `UnbindNode`（`service/nodes_binding.go`，接口 `POST /nodes/:id/bind`、`/unbind`，取代旧的 `/move`）：只许草稿或已停用（`nodeMovableState`，列表的 `movable` 也用它），在役 409「节点在役，先停用再改绑 / 解绑」，退役 409。绑定要有端口（请求可带 `server_port`），换服务器走 `lockServerForNodes`（容量、退役），同一台只锁行；都过 `claimNodePort`。解绑只把 `server_id` 置空（端口释放，端口值留着）。两者都经 `repo.SetNodeServer` 一并清掉运行状态与配置回执（上一台报的不算数），推进配置与名单纪元，审计 `node.server_bind` / `node.server_unbind`。
- 改绑不吊销任何身份（11-30 定）：节点没有身份，身份与机器（`server_identities`、`server_instances`）都属于服务器；旧服务器下一份配置文档里就没有这个节点，节点端自己停掉它的入站。吊销旧服务器的身份会断掉它上面别的节点。
- 换机 `CutoverServer`（`service/servers_cutover.go`，`POST /servers/:id/cutover`）只切所选节点的对外地址；请求可带 `revoke_instance_ids`（管理员勾选，11-30 定），在同一个事务里经 `revokeInstanceLocked`（与单台吊销 `RevokeInstance` 共用，`service/instances.go`）吊销这几台的有效与待生效身份，每台一条审计 `server.instance.revoke`（带 `via: server.cutover` 与 `target_instance_id`），提交后只断这几台的流。不能含目标机器（422 `revoke_instance_ids`），任一台不属于这台服务器或已没有有效身份整笔回滚（409，地址也不切）；响应回 `revoked_instance_ids`（没有为 []）。不自动猜旧机器：多机并行可能是有意的，换完常要留着旧机器验收回滚；后台弹窗也默认不勾，由运营按需勾选。守卫 `servers_cutover_pg_test.go`。
- 上线与批量启用：没绑服务器回 409 `fields.server_id`（`nodeUnboundActivateMsg`），先于协议就绪的检查；库里 `nodes_active_shape` 兜底。
- 后台「是否下发」第一项就是绑没绑（`nodeDeliveryFacts.Bound` → `nodeNoteUnbound`）。下发、名单、配置文档天然排除未绑节点（只取在役节点、INNER JOIN servers），不改那些 SQL。
- 删服务器（`DeleteServer` → `repo.DetachServerNodes`）：名下没删、没退役的节点（草稿、在役、已停用都查，`ServerLiveNodes`）里有还在单独卖的（有在售节点商品，或有有效的付费授权：付费段还没用完的（第 86 项的「付费授权」按这个口径，协调线程 12-01 定；付费部分已用完、只剩赠送时间的不挡，照第 32 项作废），不看退款是否为正，按分截断后退 0 元的也算；00205 之前履约、回填恢复不了的付费单估不准，授权还有效时多半会挡，409 原话写明「升级前买的分不清用没用完，也按没用完算」；`NodeSalesImpact.sold()`，经 `NodeSales.PreviewNodeSales` 逐个判，`soldNodes`；PR #79 补审应改 2）就回 409（`fields.reason = nodes_sold`、`fields.nodes` 列节点名），让管理员到节点页逐个删；不在一个事务里替多个节点批量下架退款（PR #79 审查应改 3）。只作废不退的后台赠送不挡：过了这一关，名下会退役的在役节点（退役是终态）逐个经 `NodeSales.WindDownNodeSales`（退款合计 0）在同一事务里作废授权，收尾重算的结果再按同一个 `sold()` 判一次（预检不加锁，期间有人买了或商品又上架就整笔回滚、同样 409），同删节点（第 32 项，协调线程 12-01 定「前提是删的时候确实作废」）；只解绑的草稿与已停用节点留作配置，授权跟着节点走、不动（协调线程 12-01 定）。锁序服务器 → 节点，同心跳（`RecordBeat` 一条语句先改 servers 再改 nodes；反过来强制交错必 40P01，C2f 第二轮审查应改 4，用例 order 的 `TestServerDeleteVsHeartbeatNoDeadlockPG`）：先 `serverLockForWrite`，再 `repo.LockServerLiveNodes` 按 id 升序给名下没删、没退役的节点加 `FOR NO KEY UPDATE`（不挡结算插授权要的 KEY SHARE，理由同删节点）。锁住服务器后绑定、改绑（要服务器行锁）进不来，名下节点不会再多。与 `PatchNode`、`BindNode`、换机（节点 → 服务器）反序：同一台服务器上同时删服务器与改它名下节点的端口或绑定会有一方 40P01（心跳每拍都写，必须与它同序）。所以 `DeleteServer` 在 service 层整笔重试：事务遇 40P01 / 40001（`repo.IsRetryable`）整笔重来，总共最多 `serverDeleteAttempts`（3）次，还不行回 409「服务器或名下节点正在被修改，请稍后再试」（`serverDeleteBusyMsg`），不再是 500（C2f 第三轮审查应改 3，只改这一个入口、不动 httpx；用例 order 的 `TestServerDeleteRetriesDeadlockPG`（重试后 `server.delete` 审计只有 1 条）、`TestServerDeleteRetryExhaustedConflictPG`，强制交错让删服务器连续成为死锁的牺牲方；node 的 `TestServerDeleteRetryAfterWritesPG`：写完数据、只差最后一条审计时才遇 40001，重来后只留一条审计、推送一遍）。在已有事务里调时（`tx.InTx`）只试一次、把原始错误交给外层：出错的是外层事务、已中止，重试只会拿到 25P02（第四轮审查建议）。反过来的几条路（`PatchNode`、`BindNode`、换机、上线）没有重试，被选为死锁牺牲方时仍回 500，后台重试一次即可。核对、收尾、退役都在节点锁下，期间上架商品（`LockSaleNode` 的 FOR UPDATE）等删除提交后读到节点已退役回 422，不会留下挂在退役节点上的在售商品（C2f 审查应改 2，用例 order 的 `TestServerDeleteVsCreateNodeProductPG`）。然后：名下在役节点退役；草稿与已停用的只解绑、留作配置（同 `SetNodeServer` 清运行状态与配置回执，端口值留着），能再绑到别的服务器（用户 2026-10-20 定）；已退役的只清 `server_id`。审计 `server.delete` 带 `silenced_nodes`（退役数）与 `unbound_nodes`（解绑数）。退役且没服务器的节点「是否下发」照「未在役」说，不引导去绑定。

## 服务状态与运行态
- 只有 `serving_status`（`draft` / `active` / `disabled` / `retired`），边表在 `nodeServingTransitions`（`service/node_status.go`）；无旧版 17 态生命周期触发器。
- 给后台看的 409 文案不出英文状态码，用 `statusLabel(nodeStatusLabels / serverStatusLabels, …)` 换成中文状态名（与前端 `infra.ts` 的 `SERVER_STATUS` 同一组说法），并写明下一步；`fields` 里的 `"<from> -> <to>"` 与错误码照旧给前端判断（uxfix-node 10-21）。服务器进 ready 没有在役节点用 `serverNoActiveNodeMsg`（`fields.nodes: requires_valid_active_node` 不变）。
- 上线结果的 `warnings`（`activationWarnings`，`service/nodes_lifecycle.go`）：无池 `nodeNoPoolWarning`；池没绑在用套餐 `nodePoolUnboundWarning`（与列表下发说明同一口径：`poolLivePlans` / `livePlansFromUsage`，`service/pool_live_plans.go`，列表的 `nodeListExtrasFor` 也调它）；读 catalog 出错只记警告、不挡上线。前端 `logic.activationHint` 按这两句原文匹配，改文案两边一起改。
- 服务器 DTO 的 `enrolled`：有没有有效接入身份（`HasActiveIdentity` 口径；列表一次 `ActiveIdentitySeqs` 批量读，详情 `HasActiveIdentity`）。后台据此区分「还没接入」与「已接入」，不要按心跳猜。`heartbeat_online` 只对 ready 为真，草稿的心跳新鲜与否前端按 `last_heartbeat_at` 自己判。
- 上线时服务器没接入回 409 `serverNotEnrolledMsg`（「先到「服务器」页签发安装令牌，在机器上用 root 执行安装命令」；叫法与后台一致，假后端 `nodes.ts` 有逐字副本）。
- 接入时按对端地址（gRPC 与 HTTPS 接入；WebSocket 接入不回填，见「通道与装配」）回填空的 `servers.public_ipv4` / `public_ipv6`（`enrollPublicIP`：只认公网地址，内网、回环、链路本地、CGNAT 不填；按族各填各的列；管理员填过的不覆盖，`repo.FillServerPublicIPIfEmpty`，推进 row_version）。只在接入时填，之后换 IP 不跟（Hello 不改），重新接入也不覆盖已填的值。对端地址是节点连面板的出口地址，可能与用户该连的入口不同（WARP、NAT64、负载均衡、IPv6 临时地址），回填的值只当预填，管理员上线前核对节点地址。双栈机器多半只填到 IPv6，前端预填用 `infra.serverPublicIp`（v4 优先，没有用 v6）。后台「添加服务器」不让填 IP、新建节点地址框按服务器 IP 预填都依赖它（10-22 实装验收发现原先只填地区）。
- 服务器地区分开存（迁移 00189，显示规范「旗 + MY 马来西亚」）：`servers.region_code`（ISO 两位，认不出为 NULL）与 `servers.city`（空串为没有，≤64 字）；库里 `servers_region_shape` 钉住没代码就没城市。旧的自由文本 `servers.region` 留在库里只给 00189 的 Down 还原用，代码不读不写，下一个版本另写迁移删掉。
  - 规整只有 `parseServerRegion`（`service/server_region.go`）：空白按 Unicode 空白折叠（含不换行空格、全角空格，SQL 侧把 `unicode.IsSpace` 全集写进正则）；首词是正式两位代码（UK 记 GB）→ 代码，否则按中英文国家名取最长前缀（英文要落在词边界，India 不吃 Indiana）；剩下的去首尾分隔符；首词是代码时后面照写的整段就是城市，不再动（「US New York City」→ New York City，「CN 广东省 深圳市」→ 广东省 深圳市，Down 拼回的「代码 城市」再 Up 不丢字，12-01 定）；按国家名认出来的，全是汉字的多段只留最后一段，否则去掉打头的州 / 省英文名（「United States California Los Angeles」→ US / Los Angeles）；城市就是国家本身（「Hong Kong」）不存。三张表（代码、国家名、州名）与 00189 的回填逐条一致，`TestServerRegionTablesMatchMigration` 钉住，改一边改另一边；同一批输入在 `TestParseServerRegion` 与 `db/migrations` 的 `TestServerRegionBackfill` 各钉一份。
  - 后台写（`CreateServer` / `PatchServer`）经 `serverRegionResolve`：请求体照旧收 `region` 文本（前端表单是一个文本框），另收 `region_code` + `city`，给了就以它们为准（PATCH 只给城市沿用原代码，清代码连城市一起清）；认不出的文本 422 标 `region`（不静默丢掉），非正式代码标 `region_code`，有城市没代码、控制字符、超长标 `city`。PATCH 的地区要按锁住的行合并，在事务里算。
  - 接口：服务器 DTO 返回 `region_code`（null）与 `city`（""），不再有 `region`；节点列表与详情另返回 `region_code`（= `country_code`）与 `city`（所在服务器的城市，只在服务器 `region_code` 与节点 `country_code` 相同时给，`service/node_list.go` 的 `nodeCity`），`country_code` 照旧（订阅、表单在用）。
- 接入时按公网 IP 回填还没有地区（`region_code` 为空）的服务器：`regionText`（`service/geo.go`）拼国家、省 / 州、城市（相邻两段相同只留一段），再经 `parseServerRegion` 规整成代码与城市（`repo.FillServerRegionIfEmpty`，推进 row_version）；认不出国家就不填；存量数据由 00189 一次回填。
- 服务器心跳在 `servers.last_heartbeat_at`；后台失联 `NodeStaleAfter`（90s，`service/node_types.go`）。`RecordHeartbeat` 每拍写服务器心跳，节点 `runtime_status` 只在变化时写（`service/session_store.go`）。
- 配置回执 `RecordConfigAck`：`switched`/`health_passed` 写 `applied_config_*` 并清 `apply_failed_*`；`failed` 只写失败台账，已应用版本不动。

## 流量上报
- 入口 `IngestTraffic`（`service/traffic_ingest.go`）只管编排：`report_id` 必填，开事务后经 `usage_port.go` 调 usage 的 `RecordTraffic` 入账（留档去重、按名单分类、调 subscription 扣量、写小时汇总都在 usage，见 `module-usage.md`），同一事务里再累加节点自己的周期用量（`repo.AddNodeUsage`）；遇 `40P01`/`40001` 整笔重试最多 `trafficRetryAttempts`（3）次，重试在 node。同 id 不同摘要是 `usagesvc.ErrTrafficReportConflict`，仍 ack，防死循环。
- 入口链式成员线路的计费（用户 2026-12-01 定）：节点按成员分开报（`chain_group` + `chain_code`），入账前经 `repo.ChainMemberFactors` 按组 ID 读成员倍率（只在上报里有带编号的条目时读），只认挂在上报那个入口名下的组，按 入口倍率 × 成员倍率 扣，与订阅里显示的倍率一致（`node_source.go`）。成员停用后，已经走过它的流量照它的倍率计（实际用了就照实算），所以读倍率不看组与成员的启停；成员删除后查不到，按 1 计，即只按入口倍率（宁少扣不多扣）。老节点不报编号，也只按入口倍率。守卫 `TestChainMemberRateChargedPG`。
  - 成员编号只在组内单调（`chain_groups.next_code`），删组重建后从 1 重来：倍率按 (组, 编号) 查，不按 (入口, 编号)，旧组断线几小时后才到的上报查不到新组的成员、按 1 计（审查在 PG18 上实测按入口查时 100 字节被记成 400，守卫 `TestChainRebuiltGroupLateReportChargedAtOnePG`）。不加迁移：组 ID 本来就随配置文档 chain 段下发，节点派生别名凭据时已经在用。
  - 节点端为此按 (uid, 组, 编号) 分开计数（`pdnd-node-panel.md`「流量不丢」）：mieru 的计数器每个用户最多 1 + 成员数个，成员多的入口内存线性涨，可接受。
- 链式组的路由组（迁移 00180、00181、00182，朋友生产库已应用、原样收编、文件冻结；功能代码 Y1 摘自朋友 be278a918、a51855f85、3225686c7、a0977d4af、2f0226159，`service/chain_route.go`、`chain_route_rules.go`、`route_exit_health.go`、`route_exit_probe.go`）归 node，与 `chain_groups`、`chain_members`、`route_groups` 同一属主：
  - 选在落地上（用户 2026-12-01 定「给什么地区就用什么解锁出口，不在地区的默认不开路由」）：`chain_members.route_group_id`（删路由组时外键置空，`DeleteRouteGroup` 在删之前经 `markChainRouteUsers` 推配置纪元），组上只留总开关 `chain_groups.route_enabled`（从关到开要至少一个落地选了路由组，否则 422 `route_enabled`）。成员 PATCH 选的路由组要存在（`checkRouteGroupExists` 先锁再查，422 `route_group_id`）。`ChainEntries` 只在开关开着时带出 `route_group_id`。
  - 注入（用户定「只换命中的」）：`applyChainRouteGroups`（`service/chain_config.go`）按成员编号首次出现的顺序逐个注入路由组：出站改名接在出站末尾（第一个注入成功的前缀 `cr-`，之后 `cr2-`、`cr3-`，`chainRoutePrefix`；出站组成员同步改名），每条启用规则复制一份、matcher 加 `chain_code` = 选了这个组且没关掉这条规则的成员编号，排在链式兜底规则前面：命中走路由组出站，没命中照旧去落地。没选路由组的入口文档逐字节不变。某个路由组出错、引用了入口上没有的出站、或过不了能力门，只跳过它（选它的落地照旧原链式），原因写进组的 `route_note`（`serverConfigsBuild` 的第三个返回值，后台 GET 组时按入口所在服务器现算一遍），不跳过整个入口。
  - 注入里的 geoip / geosite 由 `chainRouteSections` 先改写成 `rule_set`（`rewriteRuleSetMatcher`），规则集的能力门在取数据之前判（`serverConfigsBuild` 给每台服务器包一层解析器，不支持 `rule_sets_v1` 直接回 `errRuleSetsUnsupported`），其余能力门用 `docFeatureProblem`。之后入口自己的 geoip / geosite 由 `withRuleSets` 改写时并进已有的 `rule_sets` 与内容，不覆盖（`TestWithRuleSetsKeepsInjected`）。数据还没备好时这个路由组先不注入（原因写「算好后自动生效」），不暂缓整个入口。
  - 组内规则可勾选（00182，用户定）：`chain_members.route_rules_off`（text[]，repo 读写成逗号串）存这个落地关掉的规则键。规则键只有 `RouteRuleKey`（出站名 + 规范化 matcher 的 sha256 前 16 位，路由组整体重存不变；改了条件或出站算新规则、默认开），路由组 GET 每条规则带只读 `key`；成员 PATCH 的键须属所选组当前启用规则（`normalizeRulesOff`，否则 422「规则已变化，请刷新后重新勾选」），换路由组清空。全部落地都关掉的规则不注入，一条不剩的路由组整个不注入。
  - 解锁出口兜底（2f0226159，用户定「按出口切」）：任务 `node:route_exit_probe`（worker 每分钟）经 shadowsocks 出口取 `generate_204`，拨号只连公网（`safehttp.CheckDialAddr`，出口地址是后台填的），同时至多 `routeExitProbeParallel`（16）个；连续 3 次失败判故障、2 次成功恢复，状态整份存 Redis 哈希 `node:route_exit_health`（读不到当全部正常、照旧注入），翻转时推配置纪元。注入跳过故障出口与指向它的规则（命中的流量照旧去落地），出站组剔除故障成员、成员全故障的组按故障处理。非 shadowsocks 出口不探测。后台组上 `route_exits` 列各出口状态（同名取最坏）。依赖 `sing-shadowsocks2` 与 pdnd 同版本。
  - 节点批量修改可加入 / 移出路由组（`route_groups_add`、`route_groups_remove`，同一个组不能既加又移），在批量事务里逐个走 `SetNodeRouteGroups`。
  - 守卫：`TestChainRouteGroupPG`（开关与 422、按落地注入、两个路由组各管自己的落地、出站组能力门只跳过一个路由组、规则集不支持的原因、关规则、删路由组回原链式）、`chain_route_test.go`、`route_exit_health_test.go`、`TestRouteExitFallbackPG`、`TestBatchEditNodeRouteGroupsPG`。

## 设备窗口与 strict 名单
- 改设备策略（`SetDevicePolicy`）只在 settings 报告值真的变了时 `MarkUsersChanged`；在线设备总览 `OnlineDevices` 只统计 active 订阅。
- 在线统计窗口只读 `settings` 的 `DevicePolicy` / `ValidDeviceWindow`（`service/devices.go`）；strict 超限集合只由任务 `RecheckStrictDevices` 写 Redis `node:devices_strict_set`，`poolRosters` 只读，不在会话里按在线表现算。

## 数据巡检（`service/integrity.go`、`repo/integrity.go`）
- 给 report 的三项只读检查，都只报警、不改状态：`CheckRetiredRuntime`（退役节点还有运行状态）、`CheckLongOfflineServers`（ready 且有在役节点的服务器超过 `ServerOfflineAlertAfter` 30 分钟没心跳）、`CheckZeroTrafficNodes`（在役节点长时间零流量，12-01 起）。
- 零流量的口径：候选是 `repo.ZeroTrafficCandidates`（`DeliverableNodeCond`、至少在一个 status = 'active' 的权限组里、服务器心跳晚于 now − `ServerOfflineAlertAfter`、`created_at` ≤ now − `ZeroTrafficAlertAfter`（48 小时）），流量经 usage 的 `NodeTrafficSince` 只按候选读小时汇总（不用 `NodeLiveStats`：它连带按 `onlineSince` 扫在线来源表，审查造数据量到 852ms 对 5ms；小时桶起点 ≥ 窗口起点取整到整点，含窗口起点那个桶，宁可少报）；合计为 0 的算违例，样例是节点 id、新的在前。只看启用的权限组是已知范围（协调线程 12-01 定，与朋友版同口径）：停用的权限组照样给已有绑定下发，但只在停用组里的节点这一项不查。按创建时刻算，不看上线或改绑的时刻；冷门线路两天没人用也会报，由管理员「确认」。用例 `integrity_pg_test.go` 的 `TestCheckZeroTrafficNodesPG`（建满 48 / 47 小时、心跳 29 / 31 分钟、草稿、只在停用池、窗口外的旧流量与窗口第一个桶的流量）。

## 并发与单进程假设
- `Sessions` 的纪元轮次、`MinRoundGap`（缺省 1s）合并推送；发送队列满则 `ErrSessionOverflow` 断流重连。心跳合写、PG LISTEN 纪元、多实例分流尚未做：会话状态在进程内，按单 `serve` 实例设计。
- 全量名单按 `UsersChunkSize`（500 人，一块编码后不到 32 KB）分块，发送循环逐块现转现发（`wire/convert.go` 的 `UsersFullChunks`），不要改回先转整份再发：gRPC 发送缓冲 32 KB 以上直接占 1 MB 一档，合批对齐后几百条流同时发全量，块大或整份先转就是几百 MB 的瞬时内存（10-14 闸门量到，守卫 `TestUsersFullChunkFitsSendBuffer`）。增量上限是另一个常量 `UsersDeltaMax`（5000），增量不分块。
- 建流对齐合批（`service/session_align.go`）：同一时段到达的建流共用一次 `ServerConfigs` + `Rosters`，批串行（同时只有一批读库）、一批一对序号（先配置后名单）；批的 ctx 用 `context.WithoutCancel` 派生，单条流断开不连累同批。`AlignTimeout`（缺省 10s）既是等待者的总时限（到期 `ErrAlignBusy`）也是一批读库的时限；没有并发数参数，不要再加逐流的对齐读。

## 在线升级
- 面板侧的发布包检查、能不能升、任务状态机与 `server_upgrades` 在 fleet 模块（`module-fleet.md`）。node 只管会话那一侧：Hello 时记下 `build_serial` 与 arch（只在会话状态里，不落库）、经会话排 `Command.upgrade`、把 `UpgradeReport` 与 Hello 自报的结果交给 fleet（`service/session_upgrade.go`、`service/fleet_port.go`）；任务 `node:upgrade_watch` 仍挂在 node 的 `task/task.go`，调 fleet 标超时。

## 保留期
- 任务 `retention:node`（`task/task.go`）按 `service/retention.go` 的 `RetentionTables` 逐表分批清（一张表出错接着清后面的，删到批数上限的照样记积压，错误最后 `errors.Join` 一起返回；只有 ctx 取消或到期才停，守卫 `TestRetentionContinuesAfterTableError`），任务名不变但表分属三个模块：流量留档、在线来源、小时汇总、在线设备每日历史交给 usage 按它的保留期删（`module-usage.md`），三张防御上报表交给 security，node 自己只有指标（`metrics_days`，缺省 31 天）、链式成员小时用量（`traffic_rollup_days`，缺省 400 天）与安装令牌（30 天）；天数每次现读后台「数据保留」设置（B1 起）。
- 安装令牌（`bootstrap_tokens`）只删没用过、且过期或作废满 30 天的（`repo/bootstrap_retention.go`，也排除被身份引用的）；用过的跟身份走，永远不删（`server_identities.enroll_token_id` 以 RESTRICT 引用）。
- 库里 `bootstrap_tokens_guard`（迁移 00037）对 DELETE 只放行同一类行，30 天写死在函数体里：改保留期要同时改 `BootstrapTokenRetentionDays` 并另写迁移改函数。
- 截止时刻在库里按 `now()` 算（`make_interval`），不用进程时钟，免得面板时钟快于库时被 guard 拒掉整批。
- 删掉之后再拿这枚令牌来登记，拒绝原因从 `token_expired` 变成 `token_unknown`（行已不在）；面板与节点端都不该依赖这两个原因的区别。

## 删节点、删服务器（C2，规划第 5 节）
- 后台只有「删除」，没有单独的退役动作（`POST /nodes/:id/retire` 与 `RetireNode` 已删，审计动作 `node.retire` 不再写，前端 `ACTION_NAMES` 留着中文名显示存量行，登记在 audit 的 `frontendOnlyActions`）。`DeleteNode`（`service/nodes_lifecycle.go`，路由挂幂等 `node_delete`）任何状态都能删，节点行只拿 `FOR NO KEY UPDATE`（`repo.LockNodeNoKey`，锁序见 `module-order.md`「删节点时的节点授权退款」）：没退役的在同一事务里先转 retired（撤链路、推名单与配置纪元），再软删（库里 `nodes_deleted_shape` 要求删的是 retired）。
- 预检（`service/delete_preview.go`，只读）：
  - `GET /nodes/:id/delete-preview`：在线人数（只提示，不挡删，第 37 项）；删后会没有在役节点、且绑着在用套餐的权限组与套餐名；会断的链式组（`entry` 整组断、`landing` 某个成员断）；会下架的在售节点商品、会退款的人数与合计（整数分）、只作废不退的人数。
  - `GET /servers/:id/delete-preview`：名下每个节点的名称、协议、去向（`retire` 在役的下线、`unbind` 草稿与已停用的解绑留作配置）、`sold`（还在单独卖，挡着删服务器），以及这些节点在线人数之和。
- 单独卖的这个节点经 `NodeSales` 端口（app 适配到 order 的 `PreviewNodeSales` / `WindDownNodeSales`，`internal/app/node_sales_adapters.go`）：删节点请求带 `expected_refund`（分，预检的 `refund_total` 原样放回），order 在删除事务里重算，对不上回 409 带新数；一致就下架商品、退款、收回授权。退款口径见 `module-order.md`「删节点时的节点授权退款」。审计 `node.delete` 带 `archived_products`、`refund_users`、`refund_total`、`void_only_users`。
- 用例 `TestNodeDeletePreviewPG`（含删服务器被还在卖的节点挡住）；测试要退役节点用 `retireNodeForTest`（`service/retire_helpers_pg_test.go`）。

## 删权限组
- `DeletePool`（`service/pools.go`）：锁池行 → 没有未删节点 → catalog `PoolUsage` 的 `Plans`（只算没删除的套餐）为 0 → 调 catalog `ReleaseDeletedPoolBindings` 删掉已删除套餐对这个池的绑定 → 删池；审计 `node_pool.deleted` 带 `released_deleted_plans`。已删除套餐的绑定不挡删池（用户 2026-10-16 定的归档口径沿用）；不推纪元（能删的池已没有在役节点）。node 只经 `Catalog` 端口调，不碰 `plan_node_pools`。

## 发布检查的提示
- `CheckPublishable`（`service/plan_pools.go`）三种拒绝分开写：没绑池 `poolNoteUnbound`、绑的池都停用 `poolNoteAllDisabled`、池里没有可服务节点；后台据此排查（用户 2026-10-14 定）。用户端侧不暴露原因。池状态只管能不能再绑，不影响已有绑定的下发。
