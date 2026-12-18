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
- 管理员收款提醒的读口 `PaidForNotify`（`service/notify_reads.go`）：按 (FulfilledAt, OrderID) 游标翻页取已履约订单，渠道名、支付方式、渠道单号一页一条 SQL 从 payment 的 `OrderSummaries` 取，不在 order 的 repo 里连 payments、payment_providers（模块边界）。
- 用户端售卖入口的发布开关（`service/feature_release.go`，端口 `FeatureSwitches`，`UseSwitches` 注入、进 `MissingPorts`）：`release.billing.node_shop` 管独立节点（商品列表为空，报价 `action=node` 与 `POST /me/node-orders` 回 503「这项功能暂未开放」），`release.billing.traffic_boost` 管流量加油包（报价 `action=boost` 回空数组，`POST /me/subscriptions/:id/boost` 回 503）。建单在开事务之前判，关着不落单、不占幂等键；已建的单照常付款、结算、履约，后台的商品与档位照常可改。报价的 action 在请求体里，路由中间件管不到，所以在 service 判。迁移 00210 按升级时是否在用来种（用户 11-30 定：在用的升级后保持开，新装和没用过的种成关）：上架的节点商品或买来的、有效未到期的节点授权 → node_shop 开；套餐配了加油包档位或有过加油包订单 → traffic_boost 开；判定写在迁移文件头，用例 `TestReleaseBillingSwitchesSeed`。开关关着时用户端「我的套餐」的 `boosts` 回空数组（subscription 的 `MySubscriptions` 读同一个开关，守卫 `TestMySubscriptionsBoostsFollowSwitchPG`），三处入口就不显示。
- 下单来源（12-18）：列表行与详情带 `source`、`source_detail`；后台列表 `?source=` 逗号多值，白名单 `FilterSources`（不含旧单的空串），不认识的回 400 `ErrUnknownSource`，repo 用 `source IN ?`。收款提醒的 `PaidNotice` 带来源与券码（券码经 promo 的 `Codes` 一页一次换），另有 `FulfilledRetailBetween` 按 `orders_fulfilled_idx` 读一段时间内仍是已履约的零售单，给收款提醒算「今日第几单、今日累计」。
