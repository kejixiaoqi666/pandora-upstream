---
globs:
  - "panel/internal/module/node/service/rule_sets*.go"
  - "panel/internal/module/node/service/geosite*.go"
  - "panel/internal/module/node/service/geo.go"
  - "panel/internal/module/node/service/geo_*.go"
---

# 节点模块：分流规则集

属于 `module-node-routing.md`「生效路由与配置文档」。

- 分流规则集（`service/rule_sets.go`、`service/geosite.go`，能力 `rule_sets_v1`）：路由条件 `geoip`（两位国家代码或 `private`）与 `geosite`（v2fly 分类名，可带一个 `@属性`）只在面板展开，`serverConfigsWithSkips` 在链式段之后、能力门之前经 `applyRuleSets` 把它们改写成 `rule_set: ["geoip-cn", …]`，写 `rule_sets`（名字 → 摘要）并按新 JSON 重算摘要；没有这两类条件的文档逐字节不变。内容挂在 `NodeConfigDoc.RuleSets`，会话（`session_queue.go` 的 `putConfigLocked`）只把节点还没有的（Hello 的 `RuleSetSHA256` 与已出队的）挂在同一条配置上，传输层先每份一条 `RuleSets` 再发配置（`wire/convert.go`）；节点回执 `rule_set_missing` 时 `resendRuleSets` 把这个节点引用的当成没有、补发一条（普通消息，计入队列上限）。
  - 能力门：用了规则集的节点要服务器全部在线机器都报 `rule_sets_v1`，否则跳过并写 `nodeRuleSetsUnsupportedMsg`（`gatedFeatures` 已含它，能力翻转重算）。门在 `withRuleSets` 里、展开之前判（`routesUseRuleSets`）：旧服务器不去取数据，也不会因为数据没备好被记成暂缓、看不出是版本问题。
  - 暂缓（`errRuleSetPending` → `configSkip.Hold`）：国家网段还在后台算、或域名表还没下载到时，下发路径给一条 `Hold` 文档，只冻住这个节点（已定：别的节点照常，不改成超时后跳过）：会话的 `heldDocsLocked` 先看这条会话里节点端（将）有什么（`cfgWant`：Hello 报的加本会话排过的）：没有这个节点就不带（不在新机器上拉起没在跑的节点）；摘要与 `Sessions.lastDocs`（`rememberDocs` 记的每台服务器上一份整份文档）里那份相同才沿用，别的节点照新的全量增删改；重现不出节点端那份（面板重启后、缓存已淘汰、重连后报的是另一版）才整台这一轮不发、记 Warn，不拿缓存把节点退回旧版。`lastDocs` 在 `Tombstone`（删除、退役、整台吊销）时清掉，全部机器断线超过 `lastDocsOfflineTTL`（30 分钟）的在下一次有服务器断线时清掉。只读路径经 `configSkipState` 记成 `pending` 加 `phase=held`，后台节点列表显示「暂缓下发」与原因（域名表的带 `ip_intel_status.last_error`）。数据备好后国家网段经 `UseGeoIPSets` 登记的回调调 `Sessions.ConfigChanged`，域名表入库时推配置纪元。算失败（遍历出错）、没有城市库（`geoip.ErrNoCityDB`；城市库之后放上的，`External.Reload` 接上后回调 `CountrySets` 重算再通知）、国家没有网段、分类不存在、超过 `maxRuleSetBytes`（3 MiB，与 pdnd `route.MaxRuleSetBytes` 同值）都是普通跳过，不暂缓。
  - 国家网段来自 `pkg/geoip` 的 `CountrySets`（外部城市库，只算被问到的国家，后台算、换库重算）；规则集按（值, 库版本 / 数据摘要）缓存编码结果。
  - 域名表：`RefreshGeoSite`（任务 `node:geosite_refresh` 每 10 分钟）先查 `repo.RoutesUseGeoSite`（有启用的规则、且节点私有规则的节点没删），没有就不出网；有数据后距上次尝试不到 `geoSiteRefreshEvery`（6 小时）也不出网。拉取跟 https 跳转（GitHub 发布附件要跳两次，最多 5 次），下载错误过 `plog.StripURL`（跳转地址的签名查询串不进 `last_error` 与日志），核 `.sha256sum`、完整解析、分类数 ≥ 500、条目缩水 ≤ 30%（整数比较，正好三成照收）才存进 `ip_intel_datasets`（source = `geosite`），同事务推配置纪元。app 的 `ipIntelGate.RefreshGeoSite` 再按开关 `node.geosite_fetch`（00206 种为开）拦。组装配置时第一次遇到 geosite 条件才 `syncGeoSite` 比对库里的生效版。写路由（`validateRouting`）在已有数据时核对分类存在，拼错的回 422；没数据时不拦。
  - 守卫：`rule_sets_test.go`（改写、暂缓与跳过的区分、上限、会话补发与旧会话不变、`TestSessionHoldOnlyFreezesHeldNode`：B 暂缓时 A 改端口 / 停用照发、新服务器上 A 的第一份照发；`TestSessionHeldDocsAfterReconnect`：重连后同一版沿用、另一版整台不发、没报不带；`TestSessionHeldAtOpen`：建流就暂缓且重现不出时整台不排、B 仍在 cfgWant；`TestSessionRemembersAlignedDocs`：与节点端一致时也记文档；`TestSessionsLastDocsBounded`）、`rule_sets_pg_test.go`（能力门在暂缓之前、Hold、域名表下载的出网条件、校验和、跨进程加载、写路由 422）、`rule_sets_guard_pg_test.go`（各道闸的边界：499/500 个分类、缩水 30%/30.1%、跳 5/6 次、跳到 http、超大小上限（`geoSiteRT.maxDownload` 测试注入 1 MiB，生产 16 MiB）、读回摘要不符退上一版；拒收时旧数据留着、失败记状态、暂缓原因带上次失败）、`pkg/geoip` 的 `TestCountrySetsCityArrivesAfterStart`、`wire/convert_test.go` 的 `TestRuleSetsToProto`。
