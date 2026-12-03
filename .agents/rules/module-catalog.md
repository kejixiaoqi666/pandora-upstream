---
globs:
  - "panel/internal/module/catalog/**"
---

# 套餐与目录模块

- 两类套餐（`plans.kind`，建好后不可改，价格经复合外键 `(plan_id, plan_kind)` 钉住）：
  - 订阅套餐 `subscription`：只有 (month,1) (month,3) (month,6) (year,1) 四档价；版本的流量配额 period = `cycle`（每周期一份、新周期清零）。
  - 一次性套餐 `one_time`：只有一个在售价 (one_time,1) + `validity_days`（空 = 永久）；流量配额 period = `total`；`allow_renewal` 恒 false（库里 CHECK）。
  - 配额 period 由 `trafficQuotas(kind, bytes)` 按类型落，不让人选；不限流量就没有配额行。
- 后台写接口按块拆（基本信息、销售、流量重置、价格、线路、用量、发布、归档），每块都以**套餐的 row_version** 做乐观锁：改价、改线路、改用量这些不落在 plans 行上的改动也经 `bumpPlanRow` 推进它。所有写用例第一步 `lockEditablePlan`（FOR UPDATE、未删除、row_version 对上；已删除回 `ErrPlanDeleted`）。
- 新建（`CreatePlan`）一个事务建成：套餐 → 草稿版本 1（用量）→ 线路 → 价格 → 可选发布（`publishTx`）。code 由名称自动生成（`code.go`，与设计稿 autoCode 同一套词表与规则，重名加 `-2`、`-3`），之后不改。
- 用量（流量、设备、连接数上限、限速）改动写进草稿版本（没有就新建，权益从当前版本复制），发布后成为当前版本：新购用新版本；订阅老用户下个周期切换（subscription 的周期滚动做）；一次性老用户不受影响。发布要求至少一档在售价，并经 node 的 `PublishGate.CheckPublishable(planID)` 确认线路里有可服务节点。首个版本发布即上架（draft → active）。
- 价格只追加：改价 = 归档旧价、建新价（`UpdatePrices`，先归档再插，唯一索引保证同档只有一个在售）；在售套餐至少保留一档。价格行不可删（守卫 `catalog_guard_price`）。
- 流量重置挂在套餐上：`plans.reset_price`（空 = 不卖，> 0）与 `reset_limit`（空 = 不限，1–1000；订阅按每周期、一次性按有效期内，计数在 subscription）。订单行快照了金额，所以直接可改、不随版本冻结。
- 线路按套餐绑定（`plan_node_pools(plan_id, pool_id)`），**改动立即生效**：绑池前由 node 的 `PoolGuard.LockAssignablePools` 在同一事务内按 id 升序锁池（存在且未停用），改完调 `PoolGuard.MarkUsersChanged` 由 node 在提交后推进名单纪元。节点下发与名单经 `PlanPools(planIDs)` 取线路（订阅按版本找到套餐）。`PoolUsage` 按套餐统计：`Plans` / `PlanNames` 只算没删除的套餐（挡删池、后台权限组列表「被 N 个套餐使用」都用它），`Bindings` 含全部绑定（带 `OnSale` 与套餐全部版本 id，供 node 判断有没有人在用）。删套餐不解绑（老用户到期前照常用节点），但已删除套餐的绑定不占池：删池时 node 在同一事务里调 `ReleaseDeletedPoolBindings(poolID)` 把它们删掉（用户 2026-10-16 定的归档口径沿用到删除；用例 `TestDeletedPlanPoolBindingsPG`）。改绑的写接口只有 catalog 的 `PUT /plans/:id/pools`；node 只注册绑池选择器 `GET /plans/:id/pools`。order 结算与发起付款查订单行套餐是否已删除用 `PlanDeleted`（见下面「删套餐」）。
- 下单快照（`Offer` / `PlanOffers` / `ListOffers`）：
  - `UseNew`：在售、可见、接受新购；`UseStack`：同上且必须是一次性套餐；`UseChange`：在售、可见、允许变更（可跨类型）；`UseRenewal`：只许订阅套餐（一次性回 `ErrChangeNotAllowed`），关了续费回 `ErrRenewalNotAllowed`，已删除回 `ErrPlanDeletedRenewal`。已删除的套餐其余用途一律当不存在（后台开单也不行）。后台开单（Manual）跳过可见性。
  - 没有上架时间窗、价格时间窗、用户组专属价、库存、限购、排序、卖点；目录顺序是推荐在前、再按 created_at。
- 已发布版本及其权益、配额冻结不可变（触发器兜底，撞上转 `ErrSnapshotFrozen`）。
- 连接数上限 `plan_versions.max_conns`（迁移 00179，朋友生产库已应用；X3-7 收编，协调线程 12-01 定规则卡）：每个用户在一台机器上同时打开的上游连接数上限，与设备数同属版本用量（`UsageInput.MaxConns`、`PlanUsage.MaxConns`），写进草稿、发布后冻结，套餐改了上限只对之后切到新版本的订阅生效。
  - 空 = 不限；填了必须 > 0（`validateUsage` 回 422 `max_conns`「必须为正整数；不限连接数请留空」，库里 CHECK 兜底）。没有按订阅的单独覆盖，用户端不显示。
  - 草稿的用量整份由表单写（`UpdateVersionUsage` 连 `max_conns` 一起写，不用 COALESCE：没上架的草稿要能清回不限，守卫 `TestSavePlanDraftClearsMaxConns`；handler 映射守卫 `TestSavePlanMapping`）；后台表单从当前版本带出原值，所以发新版本不会把它弄丢。不带 `max_conns` 的请求按不限处理，与设备数一样。
  - 名单经 node 的 `roster.go` 按订阅当前版本读出、随 `User.conn_limit` 下发（管理员订阅不限），节点端的计数与超限做法见 `pdnd-kernel.md`「按用户的连接数上限」。
  - 已有这一列数据的库（朋友生产库）升级：收编之后这个值照朋友的口径照常生效，节点端版本不支持的机器上不生效（旧节点忽略、照旧不限）。RUNBOOK 第 10 章的 00179 预检只用于提示（列出设了上限的套餐版本，升级后告诉运营），不为 0 也不停下；只有升到还没收编这个功能的版本时才要停下问用户（那种版本不下发它，下次发布新版本会变空）。
- 改线路（`SetPlanPools`）：只对新加的池检查存在、未停用，原来就绑着、后来停用的池照样保留；已发布过的套餐（`current_version_id` 非空）改完在同一事务里过 `PublishGate.CheckPublishable`，不能一步改成没有可服务节点（审查 1016-A1）。
- 审计对象可读名：`service/audit_labels.go` 的 `PlanLabels`（plan → 套餐名）与 `PlanVersionLabels`（plan_version → 「套餐名 · v版本号」，版本号是 `plan_versions.version`），各一条 SQL（`repo/audit_labels.go`），在 `wire.go` 经 audit 的 `UseResourceLabeler` 登记；查不到的 id 不放进返回值。守卫 `service/audit_labels_pg_test.go` 的 `TestAuditLabelsPG`。
- 删套餐（`service/plan_delete.go`，`DELETE /plans/:id`、预检 `GET /plans/:id/delete-preview`；C2，用户 11-30 定，待拍板清单第 35、36 项）：
  - 没用过的由 `purge_plan`（00175，按外键逐条核对，以后新加引用套餐的表自动算进去）物理删除连同子表；用过的软删：`deleted_at` / `deleted_by`（迁移 00194），关掉新购、续费、换入并隐藏（CHECK `plans_deleted_closed` 钉住），老用户跑到到期、不能续费；订单与账本照常显示原名。注册试用套餐两种都不行（`ErrPlanIsTrial`，`Fix` 指向注册设置）。`PlanDeleted(ctx, planID)`（`service/plan_delete.go`）FOR SHARE 读删除状态，给 order 结算与付款前判停售、giftcard 兑换套餐卡用，与删套餐互斥。
  - 预检在事务里用同一个 `purge_plan` 试删再撤回，口径与真删一致；返回删除方式，删不掉时给原因与 `Fix`。
  - 列表 `deleted=1` 只列已删除的，带 `deleted_at` 与删除人邮箱（`fillDeletedBy`，一条 SQL）；默认列表、排序（`ReorderPlans`）、在售判定都不含已删除的。00194 把 00113 留下的「带 current_version_id 的草稿」（原来的归档套餐）转成已删除（第 36 项）。
  - 已删除的套餐不能再挂新的独立节点商品（`CreateNodeProduct` 回 422 `plan_id`「套餐已删除，换一个套餐」）；注册试用指着已删除的套餐时 subscription 的 `GrantSignupTrial` 跳过开通（注册设置不校验试用套餐还在不在）。套餐码、券码、渠道编码、礼品卡名在库里的唯一约束含已删除的行，撞上时文案写「可能是已删除的」。
  - 独立节点商品的每月流量 `node_products.traffic_bytes`（00183，用户 2026-12-02 定「100G的」）：新建不填按 `DefaultNodeTraffic`（100G），填 0 = 不限（存 NULL），其余 1G–100T（`nodeTrafficValue`，422 `traffic_bytes`）；改了只影响之后的新购与续费（续费同步限额，已用与清零日不动，见 `module-subscription.md`「独立节点单独计流量」）。一次性套餐也能挂（用户 2026-12-02 定「有套餐就能买」，取代 11-11 的「一次性不算」），已删除的套餐照旧不能挂。
  - 独立节点商品：`NodeProductsOfNode(nodeID)` 给 node 删除预检列出，`ArchiveNodeProductsOfNode(ctx, nodeID)` 在删节点的事务里（经 order 的 `WindDownNodeSales`）把这个节点的商品下架（`service/node_products_delete.go`）。
