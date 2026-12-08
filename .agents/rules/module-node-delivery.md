---
globs:
  - "panel/internal/module/node/service/delivery*.go"
  - "panel/internal/module/node/service/roster*.go"
  - "panel/internal/module/node/service/node_source*.go"
  - "panel/internal/module/node/service/session_roster*.go"
  - "panel/internal/module/node/service/pool_live_plans*.go"
  - "panel/internal/module/node/service/grant_nodes*.go"
  - "panel/internal/module/node/service/sale_nodes*.go"
  - "panel/internal/module/node/service/node_list_delivery*.go"
  - "panel/internal/module/node/repo/roster*.go"
  - "panel/internal/module/node/repo/delivery*.go"
  - "panel/internal/module/node/repo/sale_nodes*.go"
  - "panel/internal/module/node/repo/online*.go"
---

# 节点模块：名单与订阅线路

## 名单与线路资格
- 名单 `Rosters`、订阅线路 `node_source.go` 共用 `poolAdmits`（`service/delivery.go`）；池限组时空名单 = 不限，默认组用户进不了限组池。
- subscription 扣量判独立节点授权的尾量要问「节点在不在这份订阅的套餐池里」，经 `PlanPoolAdmits`（`service/grant_nodes.go`，实现 subscription 的 `GrantNodes` 端口，固定 5 次读、不加锁）：与 `poolRosters` 同一套判断，改名单按池放行时一起改，守卫 `TestPlanPoolAdmitsMatchesRosterPG` 逐例对名单。
- 后台节点列表 `state=cert` 与仪表盘 `CertAttentionNodes` 共用 `repo.CertAttentionBaseCond` / `CertFailingCond` / `CertExpiringCond`（`repo/report_reads.go`，两个占位符依次是 IP 证书、域名证书的门槛，service 按 `CertExpiringIP` / `CertExpiringDomain` 算好传入）；别在别处另写一份证书门槛。
- 「节点自己能不能下发」只有 `repo.DeliverableNodeCond`；「服务器上该跑哪些节点」只有 `repo.ServedOnServerCond`（`repo/repo.go`）。订阅拉取、后台列表「是否下发」都引用前者，不另写 SQL 变体。
- 心跳超时不写进 `DeliverableNodeCond`；从没心跳过的服务器不满足条件。运行异常只降级：`repo.NodeDegradedCond`，`preferFresh` 先摘降级节点，全是降级时仍下发（`repo/delivery.go`、`service/delivery.go` 的 `HeartbeatFreshWindow`）。
- 会话里的名单状态跟着配置里的节点集合走（`service/session_roster.go` 的 `realignRostersLocked`、`rosterState.needFull`）：节点从下发配置里拿掉（能力门跳过、文档生成失败）时，节点端停掉入站、连内核用户表与本地镜像一起丢掉；加回来时节点端是空名单、不会自己要，名单没变时 `applyRosters` 也不会再发。所以拿掉和加回时都置 `needFull`（作废确认版本、撤掉没发出的名单），加回时先撤后排一份最新名单的全量，保证排在这次配置后面；名单还没算过就清掉 `latestVersion`，让下一次计算发全量。`needFull` 要等一份全量在节点已在已发配置（`cfgSent`）里时真正出队才清（拿掉期间发出的全量只落进节点端的占位节点，不算）；期间 ok 回执不写 `confirmed`，所以名单怎么变都只排全量，既不降成增量，也不因「回到已确认版本」被撤掉。awaitFull 同时清掉 `sentAt`，补发的全量出队时重新起算；会话诊断（`session_diagnostics.go`）只数 `cfgWant` 里的节点，被拿掉的节点等不到回执，不算在等。不对齐的后果是全体用户认证失败、恢复配置也不自愈。守卫 `session_roster_realign_test.go`（`rosterPeer` 照节点端的做法收消息，增量开关两种会话各跑一遍，含迟到的旧回执、加回后名单又变或回退、占位节点）。
- 名单版本 `rosterVersion` 前缀 `u1-`（`service/delivery.go`）；同池节点共用一份 `Users` 切片，不要改切片。
- 连接数上限：`RosterUser.ConnLimit` 取订阅当前版本的 `max_conns`（catalog 的 `PlanUsage.MaxConns`，空 = 0 = 不限），管理员订阅不限（`roster.go`），经 `wire/convert.go` 写进 `User.conn_limit`。规范编码只在上限 > 0 时给这个用户追加第 5 段，没配上限的名单版本与之前相同，升级面板不触发全量重发（守卫 `delivery_test.go` 里钉住编码的用例）。不设能力门：旧节点把这个字段当未知字段忽略（`nodeapi/pandora/node/v1/compat_test.go` 的 `TestNewFieldsInExistingMessagesKeepOldFields`），新节点声明 `conn_limit_v1` 只用于实例页的能力说明（`capabilities.go`）。用例 `TestRosterConnLimitPG`、`admin_delivery_pg_test.go`。
- 账号须 `identity` 的 `ActiveUserGroups`（封禁即断）；可服务订阅来自 `subscription.ServingSubscriptions`。

## 订阅线路缓存
- `DeliverableNodes` 的结果按（套餐版本, 用户组）在进程内缓存 5 秒（`service/delivery_cache.go`：expirable LRU 1024 个键 + singleflight 合并同键并发未命中，出错不缓存）。订阅 id、用户 id 不进键，现算也不能依赖它们；要加新输入就得同时改键。
- 失效：本进程推进下发纪元时（`epoch.go` 的 `bumpErr`）整份清空，后台改了线路下一次拉取就是新的；心跳失联等别的变化最多晚 5 秒进订阅。缓存第一次用到时才建（库的清理 goroutine 停不掉）。不是安全边界：能不能连看节点名单（纪元推送），订阅与账号资格由拉取路径每次现查。
- 返回的切片与 `render.Node.Config` 被所有命中者共享：调用方只读不改；不要在事务里调（事务内的读会经缓存给到别人）。测分层、过滤逻辑用不经缓存的 `loadDeliverableNodes` / `deliverableFromRows`（`service/node_source.go`）。

- 订阅线路的能力门（`service/node_source.go` 的 `deliverableFromRowsLoc`）：端口跳跃（`gateHy2Hop`）与 Shadowsocks UoT（`gateSSUoT`，`client_udp_over_tcp`，能力 `ss_uot_v1`）在服务器不是每台在线机器都支持、或服务器不在线时，从候选行的协议配置里去掉对应键，节点照常进订阅。两个能力都在 `gatedFeatures` 里，集合翻转时 `markDirty` 只重推节点配置，不清订阅线路缓存（`lineCache`），订阅最多晚 `deliveryCacheTTL`（5 秒）跟上。混着新旧机器的残留窗口：客户端拉到带 UoT（或跳跃端口）的订阅之后，同一服务器上才上线的旧机器不认，这期间客户端 UDP 不通，直到下次刷新订阅（客户端缺省约 12 小时）；端口跳跃是同一取舍，升级节点端时先把整台服务器的机器升齐。守卫 `ss_uot_gate_pg_test.go`（不在线、全部支持、混进旧机器、旧机器离线、全部离线）。
