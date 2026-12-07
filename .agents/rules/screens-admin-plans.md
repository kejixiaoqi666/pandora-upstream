---
globs:
  - "panel/frontend/src/admin/screens/plans/**"
---

# 后台 · 套餐

- 样稿 admin-v4 还原：列表是一张装盒的表（搜索、类型页签 全部 / 订阅 / 一次性、状态下拉靠右；「新建」经 kit `PageActions` 进外框页头；归档行用 `rowClassName` 整行半透明；手机只留名称、价格、状态三列，其余 `hideOnMobile`）+ 新建弹窗（先选类型）。详情是整页（kit `DetailPage`，外框 `DETAIL_ROUTES` 已登记 `plans`）：返回「套餐」（带回列表查询串）、标题 + 状态 / 推荐标签 + 副行 `planSubtitle`（类型 · N 个有效订阅，不含代码）、有草稿时页头右侧「发布 vN」；页签 概览 / 价格 / 线路 / 版本（计数用页签的 `badge`）；右栏「基本资料」（`basicFacts`：名称、代码、说明、类型，「编辑」开 `BasicModal`）。概览顶部是 `overviewNotes` 的 Callout（草稿带「去发布」跳版本页签，没线路 / 没节点带「去线路」），下面用量、流量重置、销售（新购 / 续费〔仅订阅〕/ 从其他套餐变更分行）各一组 KvList，各组「编辑」开对应小弹窗，最后是归档 DangerRow。价格行补「折合每月 ¥x，省 y%」（`perMonthNote`，相对当前在售月付价）。地址：`/plans`、`/plans/<id>`、`/plans/<id>/<prices|pools|versions>`，查询串 `kind`、`status`、`q`。列表一次取全量（不分页），搜索与筛选在前端做，类型页签的计数只按状态筛（与设计稿一致）。
- 类型筛选最后一项「独立节点」（`/plans?kind=nodes`，`PlanList.tsx` 的 `ListKind` / `isListKind`）不是套餐的一类：选它时整页换成 `nodes/ProductsTab`（不给 `planId`），列出全部独立节点商品，多一列「卖给」（不挂套餐写「有套餐的用户」，挂了写套餐名，套餐名取 `usePlans` 的缓存）；在这里上架的不带 `plan_id`，后端按不挂套餐处理（持有任一生效套餐的用户都能买，一次性也算，用户 2026-12-02 定，catalog `CreateNodeProduct`）。商品表单有「每月流量（GB）」（`products.ts` 的 `trafficGb`，新建缺省 100，0 = 不限、1–102400，请求体 `traffic_bytes` 按 GiB 换算，与后端 `nodeTrafficValue` 同范围），列表的商品格写「每月 100 GB」或「流量不限」（`trafficText`）；改了只影响之后的新购与续费，已买的本期不变。套餐详情的「独立节点商品」页签仍只管挂在本套餐下的。能选哪些节点按范围算占用（`products.ts` 的 `sellableNodes`：同一套餐，或都不挂套餐，已有在售商品的节点不给选），与库里两条部分唯一索引同口径（迁移 00114）。
- 两类套餐的口径见 `redesign-2026-10-16.md`「套餐」。一次性套餐没有「价格」页签，价格与有效天数在概览的「价格与有效期」组里改；销售设置里一次性套餐没有「允许续费」，请求体 `allow_renewal` 恒 false。归档后整个详情只读（不给编辑、发布、开关），文案写明老用户不能续费。
- 详情整张表单一次保存 `PUT v1/plans/:id`（`write.ts` 的 `useSavePlan`，回 `{plan, synced_subscriptions}`）；列表行内的销售开关 `PUT v1/plans/:id/sales`、排序 `PUT v1/plans/order`、删除 `DELETE v1/plans/:id`（回 `mode`：没用过 `purge` 物理删除、用过 `soft` 转为已删除；确认框写明不能恢复、已买的用户用到到期但不能续费、只想暂时不卖用「销售」开关，PR #79 审查应改 5）。写都带幂等键，保存与销售开关带套餐的 `expected_row_version`；写后先用 `queries.ts` 的 `useApplyPlan` 把响应写回详情缓存（下一次写拿到新 row_version），再按前缀失效。带 `{plan}` 回执的写统一走 `write.ts` 的 `usePlanRequest`（`usePlanWrite` / `useSavePlan`）。
- 新建是一步 `POST v1/plans`：订阅只带填了的档（`prices`），一次性只带 `unit_amount` + `validity_days`，另一类型的键不出现；`publish: true` 时发布失败（没有可服务节点、没有在售价）整单不建。422 的 `prices.<i>` 指的是**发出去的第 i 档**，经 `createFieldKey` 映射回表单的 `tier.<周期>`。套餐代码由后端按名称生成，前端 `autoCode` 只做预览，规则与 Go `catalog/service/code.go` 逐条相同，改一边要改另一边（假后端 `dev/mock/admin/plans-store.ts` 也有一份）。
- 订阅改价按档发：停售 = 该档 `unit_amount: null`，添加 = 该档新金额（已有在售价时替换）；在售套餐至少留一档由后端 422 拒绝，前端不另拦。
- 价格页签（10-21 体验核对：测试员分不清「停售」是状态还是按钮）：状态与动作分开写。每行先是状态标签「在售」（ok）/「已停售」（neutral），再是金额与灰字；动作是描边小按钮——在售行「停售」，这一档现在没有在售价时、该档最新一条已停售价格给「恢复售卖」（用那条的金额重新添加这一档，同一个 `PUT prices`）。被新价替换掉的旧价也标「已停售」，灰字「已换成新价」，不给恢复。行的形状与规则在 `logic.ts` 的 `priceListRows`（`PriceListRow`）。
- 「新建版本」没有单独接口：改用量（`PUT usage`）就是写进草稿（没有就新建），所以「新建版本」打开用量弹窗，已有草稿时禁用。
- 线路开关以详情里的 `pool_ids` 为准算新集合（选择器只列未停用的池，已绑但停用的池不在里面，不能从选择器的 `bound` 反推，否则会被悄悄解绑）；改动立即生效。绑池选择器的数字显示 `deliverable_nodes / active_nodes`；「0 节点」提示（`poolBindingWarning`）只按 `deliverable_nodes` 求和。
- 写失败走 `failure.ts` 的 `useCatalogFailure`：只有 422 的 `fields` 给表单（没有表单可标的写把 fields 的话 Toast 出来）；409 的 `fields` 是乐观锁现值，Toast 信封原文，并重拉数据。不要直接用通用 `useFailure`。
- 文案、换算、校验、请求体都在 `logic.ts`（配 `logic.test.ts`），组件只摆放。金额只有人民币；界面的 GB 是 GiB（与后端一致），限速按 Mbps 填、发 kbps（×1000）。
- 用量里的「同时连接数上限」发 `max_conns`（X3-7）：留空 = 不限、发 `null`；填了必须是正整数，填 0 前端就拦（「填正整数，或留空为不限」），后端同样 422。编辑时从草稿（没有草稿取当前版本）带出原值，新建弹窗与复制套餐都带上；只在后台显示，用户端不显示。
- 别的模块在用：`queries.ts` 的 `usePlans`（订单页人工开单）、`planOptionsKey`（用户、内容）、`logic.ts` 的 `periodLabel(interval: string, count)`（订单页）、`schemas.ts` 的 `PlanRow` / `PriceRow`（订单页）。改这些先看引用方。
