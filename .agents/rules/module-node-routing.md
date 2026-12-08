---
globs:
  - "panel/internal/module/node/service/routing*.go"
  - "panel/internal/module/node/service/route_groups*.go"
  - "panel/internal/module/node/service/config_docs*.go"
  - "panel/internal/module/node/service/audit*.go"
  - "panel/internal/module/node/service/*_gate*.go"
  - "panel/internal/module/node/service/capabilities*.go"
  - "panel/internal/module/node/service/hy2_hop*.go"
  - "panel/internal/module/node/repo/routing*.go"
  - "panel/internal/module/node/handler/routing.go"
  - "panel/internal/module/node/handler/route_groups.go"
  - "panel/internal/module/node/handler/routes_routing.go"
  - "panel/internal/module/node/handler/dto_routing.go"
  - "panel/internal/module/node/model/routing.go"
---

# 节点模块：生效路由与配置文档

分流规则集在 `module-node-rulesets.md`，链式组的路由组在 `module-node-traffic.md`。

## 生效路由与配置文档
- 合并只有 `mergeRouting`（`service/routing.go`）：层序节点私有 → 各路由组（`sort_order, id`）→ 全局；规则按层拼接，出站从低到高同 tag 覆盖且保留首次位置。读层用 `nodeRoutingLayers`（`service/routing_layers.go`）。下发配置用 `ServerConfigs`（`service/config_docs.go`），不要另写合并。
- 内置出站 `direct` / `block` 保存时经 `canonicalRouteTag` 规范成小写；自定义 tag 大小写敏感。
- 写路由用 `refuseNewDangling`：只拒本次新造成的悬空引用（`service/routing_write.go`）。
- 出站类型表 `routingOutboundTypes`（`service/routing.go`）与库里 `node_outbounds_type_check`（迁移 00207 加了 `group`）、前端 `OUTBOUND_TYPES` 三处一起改；节点端先实现并注册再放开。
- 出站组 `type=group`（`service/routing_group.go`）：settings 只认 `members`（1–16 个，规范成内建小写，不能是 block、自己、重复）、`strategy`（fallback / hash）、`probe_url`（只 http，主机是 IP 时只收公网，`safehttp.IsPublicAddr`；主机名不能是 localhost、*.localhost。别的域名不在面板解析：direct 成员的检查在节点端按 `core.DialPublic` 口径拨，代理成员探的是代理那一侧，设计之内）、`probe_interval_s`（5–600），取值与 pdnd `kernel/outbound_group.go` 两边各写一份。保存时 `checkRoutingRefs` 查成员在本次可见的出站里、本范围内不嵌套、同一成员在几个组里的检查地址相同（节点上一个成员只用一个检查地址；比较前空串换成缺省地址 `defaultGroupProbeURL`，与 pdnd `defaultProbeURL` 同值）；别的范围同名出站后来被删或换成组，保存挡不住（`refuseNewDangling` 只看规则），下发前 `docGroupState` 按合并后的文档再查（含跨范围的检查地址冲突），不可用就跳过这个节点并写 `nodeGroupInvalidMsg`。
- 出站源 IP `settings.send_through`（`service/routing_send_through.go` 的 `normalizeSendThrough`）：IP 字面量、映射地址写成 IPv4、拒通配 / 组播 / zone / IPv6 链路本地（fe80::/10，不带网卡名绑不上），空值去键；block 与组不能带。与 pdnd `outbound.SendThrough`、前端 `sendThroughProblem` 三处各一张用例表（节点端不拒链路本地：旧数据不因此整份分流作废，绑不上只是那个出站连不出去）。下发门只算「用得到」的出站（`docUsesSendThrough`：被规则、final 引用的，与被引用的组的成员），闲置出站带了源 IP 不让旧服务器上的节点被跳过。
- 心跳里的出站组健康（`NodeRuntime.OutboundGroups`）只放会话内存（`service/session_groups.go`）：每拍整份替换，只留这条会话下发了名单的节点，至多 512 条、名字超长或空的丢掉，经 `TransportFacts` → `InstanceView` → 机器列表 DTO `outbound_groups`；不落库、不参与下发判断。
- 分流规则审计（`service/audit.go`，能力 `audit_v1`，迁移 00178 的 `node_routes.audit_id` 归 node，外键指 access 的 `audit_names`，ON DELETE RESTRICT）：
  - 规则可带审计名（`RoutingRule.Audit`，handler DTO `audit`，空 = 不审计）。`validateRouting` 用 access 的 `CleanAuditName` 校验并清掉调用方带来的编号；三个写路由入口（全局、节点私有、路由组）在事务里、`ReplaceScopeRouting` 之前调 `resolveAudit`，经 `AuditSink.EnsureAuditNames` 把名字换成编号写进 `audit_id`；`loadScope` 读出后 `fillAuditNames` 补名字，生效预览另由 `fillEffectiveAuditNames` 补。没装审计端口时带审计名的保存回 422，不静默丢掉。路由的 revision 按编号算（`revRule.AuditID`），改审计名就改了版本。不直接读写 `audit_names`。
  - 配置文档 `routes[].audit` 只在编号 > 0 时写，不按 `audit_v1` 分文档：旧版节点端忽略不认识的键，所以同一服务器上新旧机器拿到的文档一样，不进 `gatedFeatures`。
  - 会话：节点 Hello 声明 `audit_v1`、面板装了审计端口（`UseAudit`，没有开关）才协商；`HandleAudit` 收 `AuditReport` 转给 access 的 `IngestAudit`，成功或 `ErrAuditInvalid` 回 `OutAuditAck`（传输层 `AuditAck`），临时失败不回，节点 2 分钟后按同一 report_id 重发。没协商的流发来的忽略。
  - 守卫：`session_audit_test.go`（协商、ack 的三种结果）、`routing_audit_pg_test.go`（登记、大小写沿用、伪造编号不认、revision、配置文档带编号、预览补名、节点私有、422、没装端口）。
- 降级门（`serverConfigsWithSkips` 末尾、`dropDocKeys`）：端口跳跃（`hop_ports` / `hop_interval`，只 hysteria2、hy3）与节点总带宽（`bandwidth_limit_mbps`，所有协议）在服务器不是每台在线机器都声明对应能力（`hy2_hop`、`bandwidth_limit_v1`，判定同 `featureSupported`）时，下发前去掉这些键照常下发，摘要按实发字节重算，存储不变。不要改成跳过节点：跳过会让这台服务器的全部机器停掉这个入站。这两个能力都在 `gatedFeatures` 里，旧机器上线、下线时重算下发。守卫 `TestHy2HopConfigDowngradeAndAckPG`、`TestBandwidthLimitDowngradeNotSkipPG`（含没设上限的节点下发字节不随能力变）。
- 跳过门（`serverConfigsWithSkips` 的能力门那一段）：三协议之外，出站组、出站源 IP、监听 IP（`outbound_group_v1`、`send_through_v1`、`listen_ip_v1`，`docFeatureProblem`）在服务器不是每台在线机器都声明时**跳过用了它的节点**并写原因，存储不变。与降级门相反，这三项不能去键照发：去掉组整份分流都变了，去掉源 IP、监听 IP 管理员配的出口与入口悄悄换成别的 IP；旧节点端对它们也不报错（fless、fraw 的严格入站则整份拒收 listen_ip）。没用的节点文档逐字节不变。三个能力都在 `gatedFeatures` 里，旧机器上线、下线时重算下发。守卫 `TestRoutingFeatureGatesSkipNotDropPG`（每次只缺一个能力只跳过对应节点、旧机器离线恢复原摘要、合并后成员被删跳过）。 被这三项跳过的节点也不进订阅（`node_source.go` 调 `dropFeatureSkipped`，同三协议门）：对全部候选节点批量读一次分流（`nodeRoutingLayers`），按下发同一份写法（`routingDocPart`）组装分流，与节点自己的协议配置（监听 IP）各过一遍下发门同一个 `docFeatureProblem`。不能只读缺能力的服务器上的节点：组成员不可用（合并后成员被删、两个范围给同一成员配了不同检查地址）与能力无关，服务器全是新机器也跳过，否则用户拿到死线路。订阅侧跳过与下发门共用 `docFeatureProblem`，改门只改这一处，不在订阅侧另写判断。规则集（geoip / geosite）的能力门在下发时由 `applyRuleSets` 在改写之前判，订阅侧用同一个 `routesUseRuleSets` 加 `featureSupported(FeatureRuleSets)`，只拿掉「不支持」的；规则集数据还没备好（`errRuleSetPending`，暂缓下发）的节点照旧跑现有配置，留在订阅里，所以订阅侧不取规则集数据。服务器支持规则集、但取数据出错（没装城市库 `ErrNoCityDB`、国家不在库里、网段计算失败）被下发跳过的节点不从订阅拿掉，与其他生成失败（ECH、自签证书、派生密钥）同口径：订阅不现算整份文档，后台节点列表显示「面板生成配置失败」（12-01 定）。不现算整份配置文档：`serverConfigsWithSkips` 还要读 ECH、自签证书、派生密钥，那些出错不该连累订阅；多出的这趟读有订阅线路缓存（5 秒）兜着。守卫 `TestRoutingFeatureGatesLeaveSubscriptionPG`：每个阶段（全部支持、混进旧机器、旧机器离线、各缺一项能力，含 `rule_sets_v1`）同一份数据比「下发跳过」（不含暂缓）与「订阅缺少」两个集合，要求相等；暂缓下发的规则集节点在支持时留在订阅里。
- 匹配条件 `app_protocol`（应用层协议，节点端按需嗅探认出）：取值只收 `appProtocols`（tls、http、quic、bittorrent，大小写不限，`service/routing.go`）。旧节点端见到不认识的匹配器会整表拒收分流，所以有能力门（`service/sniff_gate.go`）：配置文档的规则里有 `app_protocol` 的节点，要服务器全部在线实例都报了 `sniff_v1`（`FeatureSniff`，在 `panelFeatures`、`gatedFeatures`、`nodeCapabilities` 里）才下发，否则跳过整个节点并写 `nodeSniffUnsupportedMsg`，存储不变、能力齐了照常下发；保存不拦。不走降级门（去掉那条规则再下发）：app_protocol → block 被去掉会悄悄放行本该拦的流量。判断在上一条跳过门同一个 `docFeatureProblem` 里，所以被跳过的节点同样不进订阅（`dropFeatureSkipped`）。域名条件不设门。守卫 `sniff_gate_pg_test.go`（下发与原因）、`TestRoutingFeatureGatesLeaveSubscriptionPG`（缺 `sniff_v1` 一轮）。
- 单个节点的文档生成失败只跳过该节点（`assembleServerConfigs` 返回跳过集合），同批其余服务器与节点照发；不要改成整批失败。被跳过的节点不在下发的文档里，节点端会停掉它的入站直到配置修好。ERROR 只在下发路径记（`ServerConfigs`，供配置纪元与建流对齐）；只读路径（节点列表、`ConfigLaggingCount`）调 `serverConfigsWithSkips` 不记日志：列表把这些节点显示为 failed（「面板生成配置失败：…」），落后计数算上它们。
