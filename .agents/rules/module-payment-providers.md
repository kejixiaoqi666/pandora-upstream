---
globs:
  - "panel/internal/module/payment/provider/**"
  - "panel/internal/module/payment/service/provider_*.go"
  - "panel/internal/module/payment/service/providers.go"
  - "panel/internal/module/payment/repo/providers.go"
  - "panel/internal/module/payment/repo/provider_delete.go"
---

# 支付与渠道模块：渠道适配器与删渠道

`module-payment.md` 的子领域（全模块共用的安全与查单约定、索引在那份）。

- 易支付（EPay）约束：
  - 支付方式是渠道自己的代号（不写死）：小写字母开头、只含小写字母数字下划线、至多一个点（`epayMethodPattern`，如 alipay、wxpay、qqpay、usdt.binance）；`methods` 为空时用 `default_method`。
  - 以 `usdt` 开头的是链上 USDT（`epay.OnChainMethod`，前缀不收紧，11-30 定），归发布开关 `release.billing.onchain` 管（按付款人读，全站关着时后台名单里的账号照样能选，见 `module-settings.md`「发布开关按账号先开」）：关着时 `providerMethods` 不列、`BeginIntent` / `resolveMethod` 点名用它回 422 `method`；在途意图、回调入账与已收的钱不看开关。Coinbase 等别的渠道不归它管。开关初值由迁移 00210 按升级时是否在用种（启用的易支付渠道能选到 usdt* 方式即开，否则关）。
  - 协议规范：金额为元单位十进制字符串（`money.FormatProvider`）；MD5 签名参数名 ASCII 升序拼接，末尾直接拼商户密钥（不做 URL 编码）；异步通知为 GET 请求，处理成功必须回纯文本 `success`；无渠道事件 ID，以 `trade_no:TRADE_STATUS` 合成幂等键。
- 加密货币渠道（适配器在 `provider/btcpay`、`provider/coinpayments`，外部 HTTP 一律走 `internal/pkg/safehttp`）：
  - BTCPay Server（Greenfield）：凭据 = Store ID（商户号位）+ API Key（密钥位）+ Webhook 密钥，都封存。按人民币（`provider.FiatCurrency` = CNY，全系统只此一处写币种代码）建发票、跳 `checkoutLink`；人民币发票要商店的汇率源支持 CNY，属商店配置；Webhook 在 BTCPay 商店里配（后台渠道卡显示回调地址），`BTCPay-Sig: sha256=hex(HMAC-SHA256)` 常数时间比对，验签通过后按发票号回查，金额币种状态一律以回查为准。只有 `Settled` 且附加状态不是手动标记（`Marked`）或部分付款（`PaidPartial`，商店开了付款容差时出现）才算成功；`Expired` / `Invalid` 算失败；部分付款不算成功，留证据给后台线下处理。事件 ID = `发票号:状态[:MARKED|:PARTIAL]`。
  - CoinPayments（新版 v2 REST，`https://a-api.coinpayments.net`）：凭据 = Client ID + Client Secret。请求与回调同一种签名：`base64(HMAC-SHA256(secret, BOM + 方法 + 完整 URL + ClientID + 时间戳 + 请求体))`，回调还核对 `X-CoinPayments-Client` 与时间窗（±5 分钟），URL 用建发票时登记的回调地址（`NotifyURLs` 候选）。只有 `completed` 算成功；`cancelled` / `timedOut` / `deleted` 算失败；任一笔付款实收低于应收按待定（部分付款不算成功）。法币 ID 按 `provider.FiatCurrency` 从公开接口查，包级缓存 24 小时；查不到 CNY 时建单直接报错，不做换算。
  - 两个适配器都：渠道回传的法币币种须等于 `provider.FiatCurrency`、金额与意图一致，不符拒绝；不跟随跳转；Raw 与日志里不出现 API Key、密钥。

- 删渠道（`service/provider_delete.go`，`DELETE /payment-providers/:code`、预检 `GET /payment-providers/:code/delete-preview`）：锁渠道行 FOR UPDATE（挡住同时插进来引用它的意图与事件），在保存点里试删；从没有过支付意图、收款、回调事件的物理删除，外键拦下的软删：`deleted_at` / `deleted_by` 并停收新单（CHECK `payment_providers_deleted_closed`），从后台默认列表与用户端付款方式里消失，订单与收款记录照常显示原名。`BeginIntent` 先给渠道行加 FOR KEY SHARE（`repo.KeyShareProvider`）：与删除的 FOR UPDATE 互斥，删除提交后读到的是停收新单、回 `ErrProviderPaused`，不在删掉的渠道上新开意图；与后台改渠道的 FOR NO KEY UPDATE 相容（用例 `TestBeginIntentWaitsForProviderDeletePG`）。「启用」原样保留：在途支付、迟到款、退款回调照常按这把密钥核对入账（停用会让回调被拒）。线下收款是内置渠道，删不掉（`Blocked`，`Fix = billing.providers`）。预检用同一条 DELETE 试删再撤回，返回删除方式、意图数（其中还在等付款的）、收款数、回调事件数。列表 `deleted=1` 只列已删除的，带删除时间与删除人邮箱；已删除的不能再启停、编辑、删除（`ErrProviderDeleted`）。审计 `payment_provider.delete` 不记凭据。
