---
globs:
  - "panel/internal/module/node/service/delete_preview*.go"
  - "panel/internal/module/node/service/nodes_lifecycle*.go"
  - "panel/internal/module/node/service/servers.go"
  - "panel/internal/module/node/service/servers_*.go"
  - "panel/internal/module/node/service/pools*.go"
  - "panel/internal/module/node/service/plan_pools*.go"
  - "panel/internal/module/node/handler/delete_preview.go"
  - "panel/internal/module/node/handler/pools.go"
  - "panel/internal/module/node/handler/plan_pools.go"
  - "panel/internal/module/node/repo/delete_preview*.go"
  - "panel/internal/module/node/repo/pools*.go"
---

# 节点模块：删除与发布检查

## 删节点、删服务器
- 后台只有「删除」，没有单独的退役动作（`POST /nodes/:id/retire` 与 `RetireNode` 已删，审计动作 `node.retire` 不再写，前端 `ACTION_NAMES` 留着中文名显示存量行，登记在 audit 的 `frontendOnlyActions`）。`DeleteNode`（`service/nodes_lifecycle.go`，路由挂幂等 `node_delete`）任何状态都能删，节点行只拿 `FOR NO KEY UPDATE`（`repo.LockNodeNoKey`，锁序见 `module-order-node-refund.md`「删节点时的节点授权退款」）：没退役的在同一事务里先转 retired（撤链路、推名单与配置纪元），再软删（库里 `nodes_deleted_shape` 要求删的是 retired）。
- 预检（`service/delete_preview.go`，只读）：
  - `GET /nodes/:id/delete-preview`：在线人数（只提示，不挡删）；删后会没有在役节点、且绑着在用套餐的权限组与套餐名；会断的链式组（`entry` 整组断、`landing` 某个成员断）；会下架的在售节点商品、会退款的人数与合计（整数分）、只作废不退的人数。
  - `GET /servers/:id/delete-preview`：名下每个节点的名称、协议、去向（`retire` 在役的下线、`unbind` 草稿与已停用的解绑留作配置）、`sold`（还在单独卖，挡着删服务器），以及这些节点在线人数之和。
- 单独卖的这个节点经 `NodeSales` 端口（app 适配到 order 的 `PreviewNodeSales` / `WindDownNodeSales`，`internal/app/node_sales_adapters.go`）：删节点请求带 `expected_refund`（分，预检的 `refund_total` 原样放回），order 在删除事务里重算，对不上回 409 带新数；一致就下架商品、退款、收回授权。退款口径见 `module-order-node-refund.md`「删节点时的节点授权退款」。审计 `node.delete` 带 `archived_products`、`refund_users`、`refund_total`、`void_only_users`。
- 用例 `TestNodeDeletePreviewPG`（含删服务器被还在卖的节点挡住）；测试要退役节点用 `retireNodeForTest`（`service/retire_helpers_pg_test.go`）。
- 删服务器（`DeleteServer` → `repo.DetachServerNodes`）：名下没删、没退役的节点（草稿、在役、已停用都查，`ServerLiveNodes`）里有还在单独卖的（有在售节点商品，或有有效的付费授权：付费段还没用完的（第 86 项的「付费授权」按这个口径，12-01 定；付费部分已用完、只剩赠送时间的不挡，照第 32 项作废），不看退款是否为正，按分截断后退 0 元的也算；00205 之前履约、回填恢复不了的付费单估不准，授权还有效时多半会挡，409 原话写明「升级前买的分不清用没用完，也按没用完算」；`NodeSalesImpact.sold()`，经 `NodeSales.PreviewNodeSales` 逐个判，`soldNodes`）就回 409（`fields.reason = nodes_sold`、`fields.nodes` 列节点名），让管理员到节点页逐个删；不在一个事务里替多个节点批量下架退款。只作废不退的后台赠送不挡：过了这一关，名下会退役的在役节点（退役是终态）逐个经 `NodeSales.WindDownNodeSales`（退款合计 0）在同一事务里作废授权，收尾重算的结果再按同一个 `sold()` 判一次（预检不加锁，期间有人买了或商品又上架就整笔回滚、同样 409），同删节点（第 32 项，12-01 定「前提是删的时候确实作废」）；只解绑的草稿与已停用节点留作配置，授权跟着节点走、不动（12-01 定）。锁序服务器 → 节点，同心跳（`RecordBeat` 一条语句先改 servers 再改 nodes；反过来强制交错必 40P01，用例 order 的 `TestServerDeleteVsHeartbeatNoDeadlockPG`）：先 `serverLockForWrite`，再 `repo.LockServerLiveNodes` 按 id 升序给名下没删、没退役的节点加 `FOR NO KEY UPDATE`（不挡结算插授权要的 KEY SHARE，理由同删节点）。锁住服务器后绑定、改绑（要服务器行锁）进不来，名下节点不会再多。与 `PatchNode`、`BindNode`、换机（节点 → 服务器）反序：同一台服务器上同时删服务器与改它名下节点的端口或绑定会有一方 40P01（心跳每拍都写，必须与它同序）。所以 `DeleteServer` 在 service 层整笔重试：事务遇 40P01 / 40001（`repo.IsRetryable`）整笔重来，总共最多 `serverDeleteAttempts`（3）次，还不行回 409「服务器或名下节点正在被修改，请稍后再试」（`serverDeleteBusyMsg`），不回 500（只改这一个入口、不动 httpx；用例 order 的 `TestServerDeleteRetriesDeadlockPG`（重试后 `server.delete` 审计只有 1 条）、`TestServerDeleteRetryExhaustedConflictPG`，强制交错让删服务器连续成为死锁的牺牲方；node 的 `TestServerDeleteRetryAfterWritesPG`：写完数据、只差最后一条审计时才遇 40001，重来后只留一条审计、推送一遍）。在已有事务里调时（`tx.InTx`）只试一次、把原始错误交给外层：出错的是外层事务、已中止，重试只会拿到 25P02。反过来的几条路（`PatchNode`、`BindNode`、换机、上线）没有重试，被选为死锁牺牲方时仍回 500，后台重试一次即可。核对、收尾、退役都在节点锁下，期间上架商品（`LockSaleNode` 的 FOR UPDATE）等删除提交后读到节点已退役回 422，不会留下挂在退役节点上的在售商品（用例 order 的 `TestServerDeleteVsCreateNodeProductPG`）。然后：名下在役节点退役；草稿与已停用的只解绑、留作配置（同 `SetNodeServer` 清运行状态与配置回执，端口值留着），能再绑到别的服务器（10-20 定）；已退役的只清 `server_id`。审计 `server.delete` 带 `silenced_nodes`（退役数）与 `unbound_nodes`（解绑数）。退役且没服务器的节点「是否下发」照「未在役」说，不引导去绑定。

## 删权限组
- `DeletePool`（`service/pools.go`）：锁池行 → 没有未删节点 → catalog `PoolUsage` 的 `Plans`（只算没删除的套餐）为 0 → 调 catalog `ReleaseDeletedPoolBindings` 删掉已删除套餐对这个池的绑定 → 删池；审计 `node_pool.deleted` 带 `released_deleted_plans`。已删除套餐的绑定不挡删池（10-16 定）；不推纪元（能删的池已没有在役节点）。node 只经 `Catalog` 端口调，不碰 `plan_node_pools`。

## 发布检查的提示
- `CheckPublishable`（`service/plan_pools.go`）三种拒绝分开写：没绑池 `poolNoteUnbound`、绑的池都停用 `poolNoteAllDisabled`、池里没有可服务节点；后台据此排查（用户 2026-10-14 定）。用户端侧不暴露原因。池状态只管能不能再绑，不影响已有绑定的下发。
