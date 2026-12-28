---
globs:
  - "panel/frontend/dev/mock/customer/**"
  - "panel/frontend/tests/mock-customer*.ts"
---

# 假后端：用户端

- 用户端场景（`customer/scenario.ts` 的 `SCENARIOS`，`POST /v1/__mock/customer-scenario` 一切换就重建全部状态）：
  - 基础六个：`default` / `empty` / `multi` / `legacy` / `error` / `slow`（说明在 `fixtures.ts` 文件头）
  - `proto-*`（`customer/proto.ts`、名单在 `customer/scenario.ts` 的 `PROTO_SCENARIOS`）：购买流程原型的场景，给首次点击测试用，数据照原型 SCENARIOS、套餐换成原型的三档目录，「今天」换成相对天数
    - `proto-s1`…`proto-s8`（含 `s5a` / `s5b`、`s7b` / `s7c`）照原型；`proto-s7d` 是余额 ¥0.20 加优惠码 `LUCKY99`，续费应付低于最低额下不了单
    - `proto-s9`：标准版那份锁定旧用量（`SubFixture.oldUsage` 50G / 2 台，目录 100G / 3 台），卡上写「下期起每期 100G，3 台设备同时用」；另一份是注册试用（`trial`）的基础版。`next_usage` 照 Go `nextUsageOf` 由 `oldUsage` 与目录现算；续费恢复、叠加、换套餐清掉 `oldUsage`（`billing.ts`）
    - 每个场景的起始页在 `proto.ts` 的 `PROTO_START`，加场景要同时登记 `PROTO_SCENARIOS` 与 `PROTO_START`
  - 测试用的两个接口（都只在假后端里，不进 Go）：
    - `GET /v1/__mock/proto?s=<proto-场景>&to=<用户端地址>`：匿名可调，切到该场景（重建状态）后 302 跳到 `/#<to>`，不带 `to` 跳场景的起始页；`to` 只收 `/` 开头的用户端地址。登录态在浏览器里，切场景不登出，测试员每个任务开一次这个地址就从头来
    - `POST /v1/__mock/expire-orders`：要登录，把本人所有待支付单的付款期限拨到一分钟前（不关单），走「超过付款期限」的两条 409：发起支付回 `order_lapsed`，同款再买回 `order_pending` 带 `fields.lapsed`
    - `POST /v1/__mock/purchase-limits` `{max_subscriptions}`：要登录，设本人的每人份数上限（`CustomerState.maxSubscriptions`，缺席或 0 = 不限，缺省不限；切场景复原）；测试里也可直接改 `customerState(userId).maxSubscriptions`
  - 付款方式各带 `min_amount`（`catalog.ts` 的 `PAY_METHODS`：易支付三种（支付宝、微信支付、链上 USDT `usdt.tron`）与 QQ 钱包 ¥1、BTCPay ¥20）；`usdt.*` 发起支付照 Go 多回 `display`（`checkout.ts` 的 `onChainDisplay`，地址是占位串），跳转仍是假收银台；`MIN_PAYMENT` 是其中最小的（Go `MinAcceptingAmount` 取最小，不是最大），报价的 `min_payment` 与建单按它判；发起支付按所选方式自己的 `min_amount` 判，低于回 409 `below_method_minimum`（原话同 Go）。`proto-s3` 里 ¥15 的基础版选 BTCPay 就能走到这条
  - 每人份数上限照 Go `subscriptionCap` 计数（手里的份：生效的加过期但还能续费的，再加全部待付新购单），`quote.ts` 的 `subscriptionCapRefusal` 一份给三处用：落点新开那项带 `disabled_reason`，报价 `action: 'new'` 与新购建单回 409 `subscription_limit_reached`
  - 查单（`orders.ts` 的 `POST /v1/orders/:id/query`）：在假收银台点「模拟支付成功但回调丢失」后订单被取消或超时（`expire-orders` 后查单会先扫超时），第一次查照 Go 回 `quarantine_kind: released_order` 并把应付转进余额（`late_payment_applied`），再查是 `already_recorded`、同样带 `released_order`（同 Go 读那笔收款的挂账案）；关单 1 分钟内的自动重买不模拟
  - 后端会原样显示给用户端用户的错误原话（同款再买、续费窗口关了、过期换链接等），假后端里的副本跟 Go 逐字同步
  - 发起支付：渠道是 `btcpay` 且这张单还没有它的意图时，第一次 `POST /v1/orders/{id}/pay` 回 409 `payment_in_progress`（模拟真后端 30 秒建单窗口），紧接着再发就建好（`checkout.ts` 的 `creatingByState`，按 CustomerState 挂在 WeakMap 上）
  - 新增响应字段时照 Go 有没有 omitempty，决定 `legacy` 场景里它是否缺席
  - 页面读接口要先过 `gate`，`error` / `slow` 场景才对它生效；外框读的余额、佣金也算在内
  - 按用户挂的模块状态放在 `WeakMap<CustomerState, …>` 里，才能随切换场景一起重建
- 用户端的独立节点（`customer/nodes.ts` 与 `customer/node-orders.ts`，照 Go `order/handler/node_shop.go`、`subscription/handler/node_grants.go`、`order/service/node_order.go`）：商店、我的独立节点、换一份放、报价 `action=node`（`quote.ts` 调 `nodeQuoteRows`）、建单（幂等 `node_order_create`，不收优惠码）；履约经 `billing.ts` 的 `setNodeFulfiller` 登记（nodes.ts 要 import billing，反向会成环），续费顺延到期日、只同步限额、已用与清零日不动。清零日 `nextTrafficEnd` 与 Go `nextGrantTrafficEnd` 同口径（1/31 → 3/3）。状态挂在 `WeakMap<CustomerState, …>`；种子只在 `default`（买的「香港 IPLC」本期 37.4G / 100G、后台加的不限额「洛杉矶 01」）与 `multi`（香港 IPLC 已用完、暂停）里有。守卫 `tests/mock-customer-nodes.test.ts`。后台假后端 `admin/node-shop.ts` 的商品带 `traffic_bytes`（校验照 Go，PATCH 先校验再改）、授权带 `traffic`，种子有一条 k.liu 买的授权。
- 用户端的分销中心（`customer/reseller.ts`，照 Go reseller handler 的 RegisterPublic）：总览、申请、品牌名、TG 群链接、可选套餐、列表、用量摘要、批量开 / 续（幂等 `reseller_open` / `reseller_renew`）、销毁预估与销毁（`reseller_destroy`）、换链接（`reseller_rotate`），状态挂在 `WeakMap<CustomerState, …>`、开续销毁动 `CustomerState.balance`。演示账号缺省是 active 的分销商、总开关开着、8 折；名下五份固定 id（`…d001`–`…d005`）：前三份各演示一种销毁退款（7 天内全退、过了 7 天不退、按用量），另有待激活与已过期各一份。只在假后端里的 `POST /v1/__mock/reseller` `{enabled?, status?}` 切总开关与身份（status 取 active / suspended / pending / rejected / none，后三种是「还不是分销商」加对应的申请），切场景复原。守卫 `tests/mock-customer-reseller.test.ts`
- 分销礼品卡（`customer/reseller-gift.ts`，照 Go reseller 的 `gift_cards.go`）：卡列表、开卡记录、开卡（幂等 `reseller_gift_open`）、取卡密、作废（`reseller_gift_void`）、简介与介绍、公共兑换两个接口；兑换动 `CustomerState.balance`。演示卡密 `PD-7K3M-Q9XA-2BHC-W5RT`（演示卡不扣款），旧密码卡只剩历史记录。兑换页开发期在用户端 vite 的 `/redeem/redeem.html`。守卫 `tests/mock-customer-reseller-gift.test.ts`
- 分销商分站（`customer/storefront.ts`，照 Go reseller 的 `storefront.go` 与 `storefront_public.go`）：分销中心的分站读写与最近订单、分站首页、续费查询、支付方式、下单、付款、查单；演示分站 `k3f9q2xa` 开着，不带 `s` 的请求当作店铺自有域名。假收银台 `/v1/__mock/shop-cashier`，`POST /v1/__mock/storefront {released}` 切发布开关；付款后在 `referral.ts` 记一条分站收益。守卫 `tests/mock-customer-reseller-storefront.test.ts`
- 外框顶栏读的余额、订阅、佣金、未读数按契约归各页面，所以住在对应页面的模块文件里（`wallet` / `subs` / `referral` / `messages`）；页面扩充这些接口时外框直接沿用
- 用户端的注册与发信配置在 `customer/signup.ts`（`site-config`、`signup-config`、注册 / 找回 / 邮件登录第 1 步、`GET v1/me/invite` 的 `single_use` 都按它回）：
  - 缺省同 Go：开放注册、不验证邮箱、邀请码永不失效、两个降级开关都没停用；演示环境另外当作已配好发信、开着邮件链接登录（Go 缺省关），好走找回与邮件登录
  - 后台假后端是另一个进程，后台里改注册方式、降级开关、注册设置传不到用户端（三项分在 `admin/system.ts`、`admin/security.ts`、`admin/signup-settings.ts`，不做文件共享）；测试与演示用只在假后端里的 `POST /__mock/customer-signup`（匿名，只改给出的键，`reset: true` 先复原，多余键或类型错 422 什么都不改），切用户端场景时复原
  - 演示里唯一有效的邀请码是 `PANDORA`（开放注册时选填、填了要有效，同 Go `resolveInviteAtStart`）；要验证邮箱时 `dev_code` 固定 123456
