---
globs:
  - "panel/internal/module/reseller/service/storefront*.go"
  - "panel/internal/module/reseller/repo/storefront.go"
  - "panel/internal/module/reseller/handler/storefront.go"
  - "panel/internal/module/order/service/storefront.go"
  - "panel/internal/module/commission/service/accrue_shop.go"
  - "panel/internal/app/reseller_storefront_pg_test.go"
  - "panel/db/migrations/00262_reseller_storefront.sql"
  - "panel/frontend/src/customer/shop/**"
---

# 分销商分站（00262，发布开关 release.reseller.storefront）

分销商在分销中心开分站、给主站卖给他的每一档自定售价；客户免登录在分站下单，付款走主站渠道，付完自动开出（或续上）一份分销订阅。规则与分销完全一样，没有新的分钱或提现规则。多级代理不做。

## 表与属主

- `reseller_storefronts`（编号、分站名、开没开）、`reseller_storefront_prices`（每档售价，没有行 = 没上架）归 reseller。
- `orders.channel = 'shop'` 与 `orders.shop_cost`（下单时的拿货价，`orders_shop_shape` 钉住只有分站单有）归 order；`commission_entries.source`（`referral` / `shop`，`commission_entries_shop_shape` 钉住分站收益的形状）归 commission。

## 钱怎么走

- 分站单记在分销商名下：小计 = 分站售价，全部走渠道付款，不碰他的余额、不过用户端购买限制、不收券。拿货价 = `resellerPrice(零售价, 他的生效折扣)`，与分销中心自己开、续同一个口径。售价低于此刻的拿货价时这一档不列、下单回 409。
- 利润 = 小计 − 拿货价，经 PaidHook 由 `accrueShop` 记成一条佣金：受益人是分销商本人、rate_bp 10000、第 1 级、份额 100%；冻结、解冻、提现、转余额全套照邀请返利。利润为 0 不记。
- 订阅的付费基数只算拿货价（`basisOf`）：分销商销毁时按拿货价折算退回他的余额，利润不随销毁退回。用例 `TestResellerStorefrontPath` 的销毁一段守着它。
- 分站单不进分销商自己的「我的订单」、状态计数、待付提醒、迟到款重买。

## 客户一侧

- 分站按编号（分销专用订阅域名上 `/shop?s=<编号>`）或已核实的店铺域名找到；开关对他关着、分站没开、分销商不在 active 时一律 404。已下的单在分站关了以后照样能查。
- 查单凭据 = `HMAC(crypto.InfoHMACResellerStorefront, 订单 id)`，库里不存，只放在下单那个浏览器的 localStorage。付款回跳地址只带 `#order=<id>`，不带凭据（会经过支付渠道）。
- 下单不挂幂等（幂等认领要登录主体）：重复提交只多一张待付单、到期作废，不动钱；靠按 IP 与网段的严格限频兜底。
- 路径在订阅域名与店铺域名上的放行写在 `domainrole.Classify`、`app/shop_host.go`、`deploy/render-nginx.sh`、`deploy/shop-tls.sh` 与 RUNBOOK 第 14、21 章；加、改路径要同步这几处。
