---
globs:
  - "panel/frontend/src/admin/screens/nodes/**"
  - "panel/frontend/src/admin/screens/servers/**"
  - "panel/frontend/src/admin/screens/subscription/**"
---

# 后台 · 节点路由、路由组、权限组与订阅下发

- 生效顺序：规则 节点私有 → 所在各路由组（按 sort_order）→ 全局；出站同名时更具体的范围覆盖（节点 > 组 > 全局）。节点私有或组里的兜底规则会遮住全部全局规则，提示文案要按此写。
- 全局路由在本地编辑，「发布到全部节点」一次 PUT 带 `expected_revision`（全局配置没有行版本，revision 由后端给），带幂等键；revision 冲突时刷新。
- 全局与路由组共用 `ScopeRouting.tsx` 的 `ScopeRoutingEditor`，规则行编辑复用 `NodeRouting.tsx` 导出的 `RuleRows`，不要另写一套编辑器。
- 规则行的「审计名」列（`RuleRow.audit`，占位「不审计」，`maxLength` = `MAX_AUDIT_NAME` 32）：填了节点就按订阅统计命中这条规则的次数，在「安全 › 日志 › 高级 › 规则审计」与用户详情「节点访问」里看。`rowsToRoutes` 去首尾空白并按 `auditNameError` 校验（与 Go `CleanAuditName` 同口径）；后端不分大小写登记，回显的是先登记的写法。生效预览里带审计名的规则加一个「审计 <名>」标签。手机上审计名单独占一行。
- 出站引用按 tag 原样精确比较（区分大小写，与后端和 pdnd 同口径）：删出站前先拦仍被规则引用的；仍被节点私有规则引用的全局出站只有后端知道，靠 409 原文就地提示。
- 路由页：顶部范围页签（FilterTabs：全局 + 各组「名称 · 成员数」），「新建路由组」在页头 PageActions；下面上下两段，先「出站」（标签｜类型｜地址｜删除，地址由 `routing.ts` 的 `outboundAddress` 取 settings 的 server 与 server_port；出站组写成员「a → b」，直连写「源 IP x」，在 `ScopeRouting.tsx` 的 `addressOf` 里分支）再「规则」，底部发布行。生效顺序等说明放在控件旁。
- 出站只能添加（就地表单：标签、类型、settings JSON）和删除，没有编辑弹窗、不能改名；内置 direct / block 只读。
- 出站类型（`nodes/routing.ts` 的 `OUTBOUND_TYPES`，与后端 `routingOutboundTypes` 同表）含直连（direct，只有「源 IP」）与出站组（group：成员按顺序、策略 fallback / hash、探测地址与间隔，可写字段与范围由 `outbound-proxy.ts` 的 `groupSettingsError` 照后端 `validateGroupSettings` 白名单，检查地址的主机不能是 localhost；「主机是 IP 时只收公网」与同一成员几个组的检查地址要一致只在后端查，422 原文就地提示）。源 IP（`send_through`）除 block、group 外都能填，口径 `sendThroughProblem` 与后端 `normalizeSendThrough`、pdnd `outbound.SendThrough` 三处一张表（只认 IP 字面量，拒通配、组播、带 zone 或端口、IPv6 链路本地）。切类型进出 group 时 settings 从空开始，切到 direct 只保留源 IP。旧节点端不认的能力（出站组、源 IP、监听 IP）由后端在下发时整个跳过节点并给原因，前端表单只写一句提示，不做版本判断。
- 路由组只有名称：新建弹窗与「改名」只填名称，「删除路由组」在组页面底部发布行右侧；不做说明、排序、成员管理的前端入口；成员只在节点侧改（节点详情「设置 › 路由」的编辑弹窗，`PUT v1/nodes/:id/route-groups`），没有组侧整组替换成员的接口。
- 新规则插在兜底之前；兜底必须是最后一条启用的规则。匹配类型只给域名后缀、IP 段、国家/地区（`geoip`）、域名分类（`geosite`）、应用层协议（`app_protocol`，取值 tls、http、quic、bittorrent，与 Go `appProtocols` 同口径）、兜底；国家/地区、域名分类与应用层协议的值存小写，格式检查与 Go `validGeoIPValue` / `validGeoSiteValue` / `appProtocols` 同口径（`nodes/routing.ts` 的 `matchValueError`），输入框提示在 `MATCH_PLACEHOLDERS`；IP 段与国家/地区对按域名访问的目标由节点按需解析后再比，拦截从严（有一个地址在段内就拦），选直连的规则只连段内的地址（见 pdnd-kernel-route「分流规则匹配」）；库里旧类型（域名、端口、网络、来源）的规则只读显示、matcher 原样保存。启用与备注不在界面编辑，保存时原样带回。「添加规则」放段头（`AddRuleButton`，`RuleRows inlineAdd={false}`）。规则行有表头（# / 匹配类型 / 内容 / 出站 / 备注 / 顺序），备注列只读、≤639 隐藏。
- 路由组的写（改组内路由、删组、改名）影响多个节点：带幂等键，带组的 `row_version`，冲突刷新，引用冲突 409 原文就地提示。
- 节点详情里改所属组（`PUT v1/nodes/{id}/route-groups`）带节点 `row_version`，与单节点路由同级，不带幂等键。
- 权限组「仅限用户组」：名单变了才带 `allowed_user_group_ids`，存后连用户组列表一起失效。
- 权限组删除：有节点或套餐时前端直接禁用并说明，其余阻碍（模板、发布记录、未用令牌）只有后端知道，靠 409 文案。
- 权限组的 `region` 在界面上叫「备注」（卡片显示「标识 · 备注」）；编辑时保留状态下拉（启用 / 排空中 / 已停用）。线路按套餐绑定、在套餐页管，权限组页只读列出绑定的套餐名，不管套餐版本。

## 订阅下发
- 三段：附加设置（两个开关 + 每小时拉取上限输入 + 段内保存；部分更新只发改了的键，上限前端校验 `fetchLimitError` 与后端同文案，422 标在输入框上；保存后下一次拉取就生效）→ 订阅模板 → 订阅域名；
- 分流规则卡（`RuleGroups.tsx`，紧跟附加设置，没有样稿，做最朴素的一页）：`GET/POST v1/settings/subscription/rule-groups` 整份替换（`{rule_groups: [...]}`，没有重认证与幂等键），每组一块：组名、不进这组的落地国家（逗号分隔，缺省 HK）、开关、删除、规则文本框（一行一条），底栏「新加一组 / 还原 / 保存」；预置组标「预置」并说明改不了的特殊规则。纯函数与本地检查在 `rule-groups.ts`（`checkDrafts` 的键 `rule_groups.<序号>.<字段>` 与文案同后端 `settings/service/subscription_rule_groups.go`），422 的 fields 落回对应组的输入框；假后端 `dev/mock/admin/subscription.ts` 同规则（两条 IP 段换成文档保留地址）。保存后下一次拉取生效。
- Clash Meta 自定义 DNS 卡（`ClashMetaDNS.tsx`，模板与域名页、订阅模板与订阅域名之间）：一个文本框加「恢复内置 / 保存」，只发 `clash_meta_dns`；本地检查 `clashMetaDNSError` 只挡 Tab、`dns:` 行与 16 KB，其余 YAML 与键的校验在后端，422 的 `fields.clash_meta_dns` 标在框下；后端回的是整理过的写法，保存后框里换成它。填了时附加设置卡的 fake-ip 开关说明改成「不看这个开关」。
- 订阅模板与订阅域名都是 Card 里带表头的 Table（模板：客户端 / UA 关键词 / 格式；域名：域名 / 作用范围 / 移除）。
- 订阅模板只读：`subscription.ts` 的 `CLIENT_FORMATS` 列「客户端 → 格式」，与后端 `render.DetectFormat` 同口径（后端改判断顺序或关键词要同步）；不调模板接口，没有编辑、预览、恢复内置、设为默认，不出现 Surge。
- 订阅域名平铺：接口仍是分组整份替换（`PUT v1/subscription-domains`），`domain-groups.ts` 的 `flattenDomains` 按组展开、作用范围取所在组的用户组；添加框旁有「作用范围」下拉（`domainScopeOptions`：每个现有组一项；没有缺省组时最前面是「缺省（新建）」；初值 `defaultScopeValue`），选了组就加进那个组（`addDomainBody` 的 `groupId`），否则加进缺省组（没有就新建「缺省」组），权重 1；移除组里最后一个域名时整组删除，先确认。其余组的名称、缺省、权重、用户组原样带回。不显示权重、分数、健康状态。
