---
globs:
  - "panel/internal/module/payment/**"
---

# 支付与渠道模块

这份只放全模块共用的安全与查单约定。其余按子领域拆在下面几份，改到对应代码时自动加载；要用到某一条而它没加载时，直接打开那份。动钱的改动另对照 `money-checklist.md`。

| 文件 | 管什么（原来这份里的哪几条） |
| --- | --- |
| `module-payment-providers.md` | 易支付与加密货币渠道的适配器约束、删渠道 |
| `module-payment-intent.md` | 用户手续费、最低付款额、回调地址、发起支付两段式、商户单号 |
| `module-payment-record.md` | 回调与查单入账主链（发票绑定、幂等、结算保存点、`archived_plan`）、渠道退款通知、给 order 的读接口、数据巡检 |

- 安全与查单约定：
  - 渠道凭据经 AAD 加密封存（`sealer.Seal` / `Open`），数据库不存明文密钥。
  - 密钥只写不读：后台渠道列表 `GET /v1/payment-providers` 不回 `key`、`webhook_secret`，只给 `has_credentials`、`has_webhook_secret` 和 `key_info` / `webhook_secret_info`（`last4` 末 4 位，密钥不足 8 个字符为空串，见 `crypto.SecretTail`；`updated_at` 与 `updated_by` 修改人邮箱，来自和凭据一起封存的 `*_changed_at` / `*_changed_by`，建渠道或真换了那一项时由 `stampChanged` 记登录主体；早于这项记录的凭据为 null；没设整项为 null）；`merchant_id`、`notify_domain` 不是秘密，照常回显。`PUT /v1/payment-providers/:code` 密钥留空表示不改；改了 `base_url` 又没给新密钥回 422（「改了站点地址，需要重新填写密钥」，防止把旧密钥发给新地址）。前端渠道弹窗同一口径（密码框、留空不改）。守卫 `TestListProvidersResponseHasNoSecretFields`（handler 字段白名单）、`TestListProvidersNeverReturnsSecrets`、`epay_e2e.sh` 第 7 节、`admin_e2e.sh` 第 10 节。
  - 测试连通 `POST /v1/payment-providers/:code/test`（`service/provider_test_conn.go`）：请求体 `{}` 用已保存的配置，`{"settings": {...}}`（形状同 PUT）用表单里没保存的值，合并与凭据齐全检查和保存共用 `missingCredentials`（改了站点地址没给新密钥照样 422 `key`，不把已保存的密钥发去新地址）；线下渠道 409。适配器实现 `provider.Pinger`，只发只读请求：易支付商户查询 `act=query`（响应里有商户资料，只取 `msg`；回 JSON 但 code≠1 时，如只实现了 `act=order` 的渠道回「不支持的 act」，改用订单查询核对：真密钥与两把只改一位、格式不变的错密钥并发查同一张不存在的单，两把错密钥回答相同且真密钥的回答与它们不同才算通，不比对各家文案，用例 `TestPingOrderOnlyChannel`）、BTCPay 列一张发票、Coinbase 列一条 charge、CoinPayments 列一张发票。连不上也回 200：`ok` false、`reason` 是我方一句话（去掉适配器前缀；拨号被 safehttp 拦下、超时单独说，不带地址）、`gateway_message` 是渠道原话（`provider.GatewayMessage`，只取 JSON 响应体里的 message / msg / error / detail / title，不是 JSON 回空串、不回显纯文本或 HTML 错误页，去控制字符、截到 200 字；要看对端回了什么另有 `provider.LogSnippet`，截到 200 字节、换行折成空格，只进日志，用在易支付链上建单、取收银台数据失败的错误里）、`latency_ms`。总时长 10 秒。不写库，每次真发出请求记审计 `payment_provider.test`（`ok`、`latency_ms`、`unsaved`、`reason`，不带密钥与原话）。用例 `TestTestProviderUsesSavedOrUnsavedValues`、`TestTestProviderRoute`、`TestPingMerchantQuery`、`TestGatewayMessage`。
  - 定时测连通 `PingAcceptingProviders`（同一文件，系统状态的 `payment_channels` 每小时调）：只测启用且收新单的在线渠道、只用已保存的配置，并发、每个各 10 秒；凭据解不开、不全、建不出适配器的直接算没连通，没有测试接口的不列；没连通的原因只给固定几类（`scheduledReason`：被拦、超时、HTTP 状态码、其他），不带底层错误原文（会进日志与告警，易支付的查询串里有商户密钥）；不记审计（只把已保存的凭据发往已保存的地址，同查单巡检）。结果记进选渠道（`routing.go` 的 `notePings`，记在表 `payment_provider_pings`，面板重启后照样生效；选渠道每 30 秒随到账证据重读一次，读失败沿用上次的）：连续 `PingDownAfter`（2）次没连通的整个渠道权重 0（`paused`），用户端不列、「换条线路」换不到，复测连通即恢复；这一轮没测到的（停收新单、删了、改成线下）清掉记录，停用或停收新单的不算暂停，最后一次没连通早于 `pingStale`（2 小时）的记录不算数、也不和新的一次连成两次；这个方式的常规渠道全被暂停时照旧保留兜底不删；ctx 被取消的一轮不记。用例 `TestPingAcceptingProvidersPG`、`TestRoutingPingPauseSurvivesRestartPG`。
  - 外部 HTTP 客户端统一用 `safehttp.Client(allowPrivate)`（包级两个共用客户端，适配器重建时复用连接）：不走环境代理、不跟随跳转、在拨号层执行 `safehttp.CheckDialAddr`，按解析后的真实 IP 拦截内网、环回与元数据地址（防 SSRF 与 DNS 重绑定），响应用 `safehttp.ReadBody` 限 256 KiB；单请求超时 `safehttp.Timeout` 6 秒（易支付与巡检查单也受它约束）；生产环境严禁开启 `AllowPrivateHost`。
  - 查单结果的 `QuarantineKind`（`query.go` 的 `quarantineKindOf`）：这次进了挂账用这次的；渠道说的那笔钱此前已入账（`AlreadyHandled`，回调先到或上一次查单已补记）时读那笔收款的挂账案（`repo.LateCaseKindOf`），正常结清的回空。用户端与后台据此分「订单关了才到账、已转余额 / 等后台处理」，不只说已入账（用例 `TestQueryAlreadyRecordedCarriesQuarantineKind`）。只改查单的结果，`RecordResult` 对回调、线下收款的含义不变。
  - 主动查单（`Query`）禁止在外部事务内或持有订单锁时调用，避免与回调入账加锁顺序交叉死锁。后台查单必须落审计记录。
