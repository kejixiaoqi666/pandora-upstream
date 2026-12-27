---
globs:
  - "panel/internal/module/payment/service/intent*.go"
  - "panel/internal/module/payment/service/surcharge*.go"
  - "panel/internal/module/payment/service/min_amount_pg_test.go"
  - "panel/internal/module/payment/service/display_qr.go"
  - "panel/internal/module/payment/service/onchain_reissue_pg_test.go"
  - "panel/internal/module/payment/service/provider_settings.go"
  - "panel/internal/module/payment/service/site_url_pg_test.go"
  - "panel/internal/module/payment/service/providers.go"
  - "panel/internal/module/payment/repo/intents.go"
  - "panel/internal/module/payment/handler/public.go"
  - "panel/internal/module/payment/handler/handler_fee_test.go"
---

# 支付与渠道模块：发起支付

`module-payment.md` 的子领域（全模块共用的安全与查单约定、索引在那份）。

- 用户端聚合同一种付款方式，微信、支付宝各一个入口，USDT 由用户选网络；优先成功率而非低价，付款区只显示含手续费的实付总额。不要把未付款、缺回调或重复点击当渠道故障。换同方式的通道先在事务外核对原付款，锁内再核对原意图和确认金额；不要自动换链或涨价。原渠道查回「没有这笔单」（`ChannelNotFound`，易支付 code≠1）与未付一样放行，更早已取消的意图查回没有也不挡（xiaobai 12-25 定：渠道没建单就不可能已收款，漏网的迟到款照旧进挂账）；查单出错、状态不明（易支付 status 不是 0/1、回了别的商户单号）照旧拒绝。守卫 `TestPayReplaceVerifiesOriginal`、`TestPayReplaceOlderNotFound`、`TestRoutingCooldown`。
- 用户手续费（代码里叫 surcharge，区别于渠道成本 `Fee`）：
  - 每个在线渠道「固定 + 比例」（`fee_fixed` 元、`fee_percent` 百分比），缺省 0；线下渠道库里 CHECK 不许设。公式 `Surcharge(应付) = 应付 × 比例 / 100 + 固定`，向上取整到分（`service/surcharge.go`）。
  - 发起支付时意图金额 = 订单应付 + surcharge，`surcharge_amount` 记在意图和收款上；最低付款额按应付判断。入账时 `SettleInput.Amount = 实收 − surcharge`（等于订单应付，订单那边的核对不变），`SettleInput.Surcharge` 交给账本单独贷记 `platform_revenue / payment_surcharge`，不计入佣金基数、不改订单总额。
  - 迟到进挂账时只有 `实收 − surcharge` 进 `late_payment_suspense` 和挂账案金额（以后转余额只转这部分），surcharge 照记手续费收入。
  - 用户端 `GET /v1/payment-methods?amount=<分>` 每种方式带这张单的 `fee` 与 `total`；用余额付不收手续费。
- 最低付款额两套口径：报价、建单、后台开单预览按「启用且收新单的在线渠道里最小的 `min_amount`」判能不能下单（`MinPayment` / `repo.MinAcceptingAmount`，线下渠道不算）；发起支付 `BeginIntent` 按所选渠道判（按订单应付、不含手续费），低于回 409 `below_method_minimum`（`errBelowMethodMinimum`：「这个付款方式最低付 ¥X，请换一种付款方式」）。用独立码而不是普通 `conflict`：用户端对普通 409 会刷新订单、仍待付就报「被新的发起取代」让用户重试。`GET /v1/payment-methods` 每种方式恒带 `min_amount`（分），用户端据此把付不了的方式置灰。
- 回调地址：`notifyBase` 优先用 settings 的 `payment.notify_base_url`（后台 `GET/PUT /v1/payment-settings`，生产只收 https，`AllowPrivateHosts` 时也收 http），存的值不可用就回退站点地址（settings 的 `SiteURL`，后台可改的主域名）；回调地址 = 前缀 + `/v1/webhooks/payments/<渠道代码>`。验签候选 `notifyURLCandidates` = [当前前缀拼的, 再按 `SiteURLAliases` 逐个拼：当前主域名、改之前的那个、配置的]，去重；改前缀或改主域名前建的发票仍能验过。回调地址只进 CoinPayments 的签名（易支付按商户密钥签参数、BTCPay 按 Webhook 密钥签请求体，都不含地址），所以候选只在 CoinPayments 的 `adapterFor` 里算。回跳地址：用户端传来的地址在任一别名下就用，否则当前站点的 `/#orders`。后台 `GET /v1/payment-settings` 的 `public_base_url` 回显当前生效的站点地址。
- 发起支付两段式（`intent.go`），渠道调用不在数据库事务里：
  - `BeginIntent` 在调用方事务里（order.Pay 持订单行锁）：校验、锁在途意图；同渠道同方式同金额、未过期且已建好收银台的直接复用；另一张**占位意图**（`requires_action` 且 `redirect_url = ''`）建单还不到 `intentCreatingWindow`（30 秒）时回 409 `payment_in_progress`（「支付正在发起，请稍候」，订单仍可付，前端退避重发）；其余在途意图作废，插一条新的占位意图。不调渠道。
  - 「建单中」一律按库时钟判断：`payment_intents` 的 `created_at` / `updated_at` 由库默认值 `now()` 写（`InsertIntent` 不传；PG 的 `now()` 是 BeginIntent 那笔事务开始的时刻，比插入早毫秒级），窗口在 SQL 里比（`repo.IntentCreatedWithin`），不拿应用机时钟和库里的时间比。`TestBeginIntentWindowUsesDBClock` 断言 `created_at = now()` 并把应用时钟拨慢 5 分钟来钉这两点。
  - 调用方提交后，`CompleteIntent` 在事务外调渠道 `CreatePayment`，再开短事务按 `WHERE status = requires_action AND redirect_url = ''` 回写收银台信息和 `provider_ref`。
    - 入口断言不在事务里：`pkgtx.InTx(ctx)`（只在 `tx.Manager.Do` 回调里为真；测试的 `testkit.TxCtx` 不算）为真时记 Error、回 `internal_error`，不联网。
    - 总时长 `completeIntentBudget` 15 秒 = 渠道 12 秒 + 落库 `completeIntentPersistTimeout` 3 秒。必须低于 nginx 的 `proxy_read_timeout`（20 秒，`deploy/nginx-pandora.conf`）和面板请求超时：否则 nginx 先给用户回 504，用户以为失败再点，后端这次其实建好了，白白多出一张作废的发票。`safehttp.Timeout` 单请求 6 秒，CoinPayments 冷缓存（先查法币 ID 再建发票）两次请求也在 12 秒内。
    - 0 行 = 占位已被作废（并发再点、订单取消或超时），回 409 `conflict`；渠道已返回发票号的，仍另开短事务把 `provider_ref` 记到那条已作废的占位上（`repo.SetIntentProviderRef`，只在为空时写），以后这张发票被付了能按单号找回来源。前端收到 `conflict` 先刷新订单再判断能不能付。
    - 渠道失败或返回不合格时作废占位、回 503，再点支付会以 `订单号-序号` 重建。落库用 `context.WithoutCancel` 加 3 秒超时，用户断开也不留半状态。
  - 链上 USDT 一类渠道给页内付款信息（`provider.Display`）时，意图的 `expires_at` 收紧到渠道锁定期限；过了它再调 `POST /v1/orders/:id/pay` 不复用，作废旧意图、以 `订单号-序号` 重新建单，拿到新地址（用例 `TestOnChainPayAfterExpiryGetsNewAddress`）。`IntentResult.DisplayQR` 是收款地址的 PNG 二维码 data URL（`service/display_qr.go`，boombuler/barcode，同两步验证 setup 的做法；内容只有地址），新建与复用都现画；画不出来记 Warn、为空串不拦付款。复用时 `refreshDisplay` 对实现了 `provider.Displayer` 的渠道都重取一次：同一渠道里不出页内信息的方式（易支付普通方式存的是 submit.php 跳转地址）回 `provider.ErrNoDisplay`，不记日志（用例 `TestNonUSDTPaymentDisplayIsNoDisplay`）；别的失败记 Warn「重取页内付款信息失败」、回 nil 退回收银台地址。order 的 `payDisplay` 把它放在 `display.qr`（omitempty）。已知缺口：渠道在锁定期限前就判了超时（`Display.Expired`）时，期限到之前再点仍复用、回 `expired: true`。
  - 进程在两段之间退出留下的占位意图，30 秒后再点支付时被作废重建；巡检照常会查它。
  - 产品代码里只有 `CompleteIntent` 调 `CreatePayment`；测试用的一步建单 `CreateIntent` 只在 `helpers_pg_test.go` 里。
- 商户单号（`outTradeNo`）：
  - 订单首次支付使用订单号；后续重新发起支付使用 `订单号-序号`（`CountIntents` + 1，上限 64 字符）。
  - 回调与查单优先按 `out_trade_no` 查找对应的在途支付意图（`IntentRequiresAction`），意图记录对应渠道与方式快照。
