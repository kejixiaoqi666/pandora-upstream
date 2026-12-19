---
globs:
  - "panel/internal/module/order/service/reads*.go"
  - "panel/internal/module/order/service/notify_reads*.go"
  - "panel/internal/module/order/service/feature_release*.go"
  - "panel/internal/module/order/service/report_reads*.go"
  - "panel/internal/module/order/service/ops_reads*.go"
  - "panel/internal/module/order/repo/list*.go"
  - "panel/internal/module/order/repo/notify_reads*.go"
  - "panel/internal/module/order/handler/admin.go"
  - "panel/internal/module/order/handler/dto_admin.go"
---

# 订单模块：读视图与发布开关

- 后台订单读视图（`service/reads.go` 的 `enrich` / `adminView`）：一页订单的订单行、支付摘要、邮箱各一条批量查询，不逐单查。列表行与详情的 `method` 是成功那笔收款的支付方式（取自 payment 的 `OrderSummaries`，原样给 alipay / wxpay / offline…，没有收款为 null，中文名由前端翻）；`GET /orders/:id/payments` 的意图也带 `method`（空串给 null）。
- 管理员收款提醒的读口 `PaidForNotify`（`service/notify_reads.go`）：按 (FulfilledAt, OrderID) 游标翻页取已履约订单，带下单来源与明细；渠道名、支付方式、渠道单号一页一条 SQL 从 payment 的 `OrderSummaries` 取，券码一页一次经 promo 的 `Codes` 取，不在 order 的 repo 里连 payments、payment_providers、coupons（模块边界）。
  - 「今日累计」的读口 `FulfilledRetailUpTo(from, toAt, toID, limit)`：零售已履约单，上界按 `(fulfilled_at, id) <= (toAt, toID)` 截，同一时刻履约的几张单不会把排在后面的算进前一张的累计（守卫 `TestFulfilledRetailUpToTieBoundPG`）。
- 后台列表按来源筛（`?source=web,client,...`，`FilterSources`：web / client / api / admin / reseller，旧单的空来源不单独筛，别的值回 400「不支持的下单来源」）；列表行与详情都带 `source`、`source_detail`。用户详情的 `recent_orders`（identity 的 `AdminOrderRow`，app 适配器映射）同样带这两个键，前端用同一个 `orderRowSchema`，少一个键用户详情就解析失败。
- 用户端售卖入口的发布开关（`service/feature_release.go`，端口 `FeatureSwitches`，`UseSwitches` 注入、进 `MissingPorts`；按买家读 `SwitchEnabledFor`，全站关着时后台名单里的账号照样能买，见 `module-settings.md`「发布开关按账号先开」）：`release.billing.node_shop` 管独立节点（商品列表为空，报价 `action=node` 与 `POST /me/node-orders` 回 503「这项功能暂未开放」），`release.billing.traffic_boost` 管流量加油包（报价 `action=boost` 回空数组，`POST /me/subscriptions/:id/boost` 回 503）。建单在开事务之前判，关着不落单、不占幂等键；已建的单照常付款、结算、履约，后台的商品与档位照常可改。报价的 action 在请求体里，路由中间件管不到，所以在 service 判。迁移 00210 按升级时是否在用来种（用户 11-30 定：在用的升级后保持开，新装和没用过的种成关）：上架的节点商品或买来的、有效未到期的节点授权 → node_shop 开；套餐配了加油包档位或有过加油包订单 → traffic_boost 开；判定写在迁移文件头，用例 `TestReleaseBillingSwitchesSeed`。开关关着时用户端「我的套餐」的 `boosts` 回空数组（subscription 的 `MySubscriptions` 读同一个开关，守卫 `TestMySubscriptionsBoostsFollowSwitchPG`），三处入口就不显示。
