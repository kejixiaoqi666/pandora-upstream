---
globs:
  - "panel/internal/module/subscription/service/serving*.go"
  - "panel/internal/module/subscription/repo/serving*.go"
  - "panel/internal/module/subscription/service/nodes*.go"
  - "panel/internal/module/subscription/service/node_reads*.go"
  - "panel/internal/module/subscription/repo/node_reads*.go"
  - "panel/internal/module/subscription/service/admin_nodes*.go"
---

# 订阅模块：谁能连、能拉哪些线

## 谁能连、能拉哪些线（与 node 分工）
- 节点名单：`Service.ServingSubscriptions` + `repo.ServingSubscriptions`（生效且未耗尽流量：本期窗口里没有 `remaining <= 0` 的限额行，remaining 含送的量；一次性套餐流量用完后订阅仍 active 但不进名单；账号、套餐绑池、池用户组不在这里判）（`service/serving.go`）；结果带 `PlanID`，node 按套餐取线路（catalog `PlanPools`）
  - 订阅过期或停用、只靠独立节点授权保活（grant_only）时，流量按冻住的最后一期算（用户 12-01 定：用完就停，与普通订阅一样）：过期后配额不再滚动（`repo/quota_roll.go` 只滚生效中的），每种周期只有一行，这一行就是最后一期。口径只在 `repo/quota_window.go` 的 `trafficQuotaSubCond`：生效中的订阅等于本期窗口，不在生效期的算它已开始的每一行；名单资格（`repo/serving.go`，grant_only 一支与生效那一支同一个用尽条件；grant_only 一支不看续费窗口：买了独立节点，订阅关窗不影响它，用到授权到期或冻住的流量用完（待拍板第 97 项 Puck 12-01 代定 B）；条件只在 `grantOnlyCond`，拉取、换链接（`rotateLocked`）、「我的独立节点」、用户端链接列表都经 service 的 `grantOnlyServing` → `repo.GrantOnlyServing`（批量，一条 SQL）用同一个条件，名单里有它拉取就能拉（链接列表先由 `repo.LinksByUser` 取出窗口没关的与关窗还绑着有效授权的候选，再对关窗的候选经 `grantOnlyServing` 筛）；`grantOnlyServing` 先不带管理员名单查，有查不到的再看主人是不是管理员、是就带上重查，普通用户的拉取不多读管理员名单（守卫 `TestPullGrantOnlyReadsAdminsOnlyWhenNeededPG`）；关窗扫描 `closeBatch` 提交后通知名单，守卫 `TestCloseBatchNotifiesRosterPG`；整链守卫 `TestGrantOnlyAfterWindowCloseServesUntilExhaustedPG`）、扣量（`repo/charge.go` 的 `LockTrafficQuotas`，`FOR UPDATE OF qb` 只锁配额行）、拉取展示（`repo/credentials.go`）都用它。用到 0 时扣量的 Exhausted 照常让名单秒级摘人。拉取：生效中的订阅不因用尽拒绝（照常拉到配置，节点上已被名单摘掉）；只靠独立节点授权服务的（grant_only）用尽后拉取被拒，与名单同一个判断（`grantOnlyCond`，守卫 `TestGrantOnlyAfterWindowCloseServesUntilExhaustedPG`）。守卫 `service/grant_only_quota_pg_test.go`
    - 各周期的行怎么冻住：滚动只看生效中的订阅，过期那一刻每种周期的行都停在当时那一期，之后不再按日、按月重置。日行（`day`）冻的是过期那一天的日额度，月行（`month`）冻的是过期那个月的额度，整期行（`cycle`）冻的是最后一个计费周期的总额度；这几行同时算数、扣量每行都加，任一行用到 0 就停。所以带日限额的套餐过期后最多再用完过期那天剩下的日额度，即使月额度或总额度还剩很多也一样（用户 12-01 定的「冻住、用完就停」照字面执行，不另给日行续期）。
- 订阅里的线路列表：`NodeSource.DeliverableNodes` 由 node 实现（`node/service/node_source.go`），`NodeQuery` 带 `PlanID`（线路池按套餐绑定），subscription 经 `UseNodeSource` 注入；没装配拉取/预览回 `ErrDeliveryUnavailable`（503）（`service/nodes.go`、`service/pull.go`）
- `DeliverableNodes` 的结果按（套餐版本, 用户组）在 node 进程内缓存 5 秒、被所有命中者共享：拉取与预览只读不改返回的切片和 `Config`（`node/service/delivery_cache.go`）
- 拉取路径先判主人 `identity` 账号 `active`、再调 `DeliverableNodes`，用户组取自同一次 `Owners.Get`（`identitysvc.User.UserGroupID`），不另读；用户端预览 `MyNodes` 还要求 `StateLive` + 有效凭据，只给名称、协议、倍率（节点标签只在后台用，用户端不显示，用户 10-14 定）（`service/pull.go`、`service/nodes_preview.go`）
- 池用户组限定：node 侧只有 `poolAdmits`（`node/service/delivery.go`）；默认组（`user_group_id` 为空）进不了限定了组的池
- 没划进池的节点不服务任何人（fail closed）；心跳超时、运行异常不在 SQL 里硬删，线路侧用 `preferFresh` 分层（`node/service/delivery.go`）
- 影响名单的事实变了：写路径里调 `notifyRoster` → 提交后 `RosterNotifier.SubscriptionsChanged`（node 注册）（`service/service.go`、`service/rotate.go`）；换备注名 `SetMyLabel` **不**通知名单
