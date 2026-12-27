---
globs:
  - "panel/internal/module/reseller/service/gift_*.go"
  - "panel/internal/module/reseller/repo/gift_cards.go"
  - "panel/internal/module/reseller/handler/gift_cards.go"
  - "panel/internal/module/order/service/reseller_gift_card.go"
  - "panel/internal/module/subscription/service/gift_card.go"
  - "panel/internal/module/subscription/repo/gift_card.go"
  - "panel/internal/app/reseller_gift_pg_test.go"
  - "panel/db/migrations/00231_reseller_gift_cards.sql"
  - "panel/frontend/src/customer/redeem/**"
  - "panel/frontend/src/customer/screens/reseller/Gift*"
  - "panel/frontend/src/customer/screens/reseller/gift-*"
---

# 分销礼品卡（00231，功能来源 PR #228，xiaobai 12-13 定）

决策原文：artifact「分销礼品卡 决策调研」的「决定」一节。普通分销订阅的规则不变，见 `module-reseller.md`、`module-order-reseller.md`。

## 表与属主

- `reseller_gift_card_batches`、`reseller_gift_cards` 归 reseller；`subscriptions.gift_card`（CHECK 只能在分销订阅上为真）归 subscription；`resellers.tagline`（≤60）、`intro`（≤500）归 reseller。
- 卡的形状由 `reseller_gift_cards_shape` 钉住（00234）：兑换前必有取出；本店管理码一定是兑换时扣款，兑换后有 `retry_hash`（12-20 起只为满足约束照写、不再核对，删列与约束要另写迁移）；兑换或作废后 `code_sealed` 清空，库里不留可还原的卡密。
- 卡密只存 HMAC（`crypto.InfoHMACResellerGiftCard`，按用途加前缀做域分隔）与封存的明文。审计、日志、错误里都不出现卡密。

## 旧密码卡已下线

- 00234 之前发的卡 `shop_managed` 为假：兑换时客户设管理密码、凭管理编号查询与换链接，兑换出的订阅标 `gift_card`。12-19 生产上只剩两张测试卡且已在后台终止，整套流程删掉：兑换页不认它（预览、兑换都回 `ErrGiftCodeUnusable`），`/v1/redeem/holder` 两个接口、管理密码哈希、试错计数、旧卡退款一并删除。
- 分销商名下的旧卡只剩历史记录（列表、开卡记录照常显示，作废记录按 `pay_on_redeem` 显示成「已退款」）；取卡密、作废碰到旧卡整批回 409「旧密码卡已停用」（`lockOwnGiftCards`），repo 的作废、兑换也只认 `shop_managed`。
- 标 `gift_card` 的遗留订阅继续对分销中心隐藏（`lockReseller` 与 repo 的 reseller 查询排除 `gift_card`，回 404），要停只能在后台终止。
- 表结构（`holder_*` 列、`gift_card` 列、约束里的旧卡分支）这次不动，回滚到旧程序照样能跑；清理要另写迁移。

## 发布开关（oracle 合入前审查定）

- `release.reseller.gift_cards`（00231 种成关，`settingssvc.SwitchReleaseResellerGiftCards`，读出错按关）只管开新卡，按分销商账号读（全站关着时后台名单里的分销商照样能开，见 `module-settings.md`「发布开关按账号先开」）：关着时 `OpenGiftCards` 回 503，已开出的卡照常取卡密、作废、兑换。总览 `GET v1/me/reseller` 带 `gift_released` 与 `gift_any`，页面据此显示或置灰生成入口与兑换码标签。
- 回滚前的核对见 RUNBOOK 第 10 章（分销礼品卡几条）。

## 分销商一侧（`service/gift_cards.go`）

- 开卡 `OpenGiftCards`：请求必须带 `pay_on_redeem: true`（旧客户端 409）。只记套餐与价格档位和参考价，不开订阅、不扣款、不占每天上限；生成卡密、记批次。路由挂幂等 `ScopeGiftOpen`。
- 取卡密 `RevealGiftCards`：按张取，第一次取出记 `revealed_at`；已兑换或已作废的不给。不挂幂等（响应里有完整卡密，不能录进幂等表），响应 `no-store`，按账号每分钟 30 次。
- 作废 `VoidGiftCards`（`POST /v1/me/reseller/gift-cards/void`）：没兑换的都能作废（取没取出都行），还没扣款，不动钱。路由挂幂等 `ScopeGiftVoid`；前端是长按确认的高风险操作。审计沿用 `reseller.gift_cards_refunded`。
- 互斥：取卡密、作废、兑换都先 `FOR UPDATE` 锁卡行。锁序：用户行 → 分销商行 → 卡（按 id）→ 订阅 → 账务科目。取卡密时核对实际记上的张数，挡住锁外的状态变化。
- 暂停的分销商不能开卡、取卡密、作废（`requireActive` / `lockActive`），已取出的卡也兑换不了（兑换要从他的余额扣款）；已兑换的客户照常用。
- 卡列表只给卡密末 4 位（`code_tail`）、状态、时间和实扣单价，兑换后带 `subscription_id`（分销商点「管理订阅」）；`redeem_url` 是绑定的店铺域名或分销专用订阅域名加 `/redeem`。卡密前缀是 settings 的 `reseller.gift_card_prefix`（0–8 位大写字母与数字，后台「分销设置」改）。
- 用完整卡密查订阅 `GiftSubscriptionID`（`/gift-cards/lookup`）：只认本店、已兑换的卡。
- 简介与介绍 `SetIntro`（暂停中 403）：显示在兑换后那份订阅的导入页；后台 `PATCH /v1/resellers/:id` 的 `clear_intro: true` 只能清不能代填。审计 `reseller.intro_changed`。

## 客户一侧（`service/gift_redeem.go`，公共兑换页）

- 页面 `GET /redeem`（`src/customer/redeem/`，`vite --mode redeem` 构建成自包含的 `redeem.html`，nonce CSP，无站点品牌，免注册）；接口 `POST /v1/redeem`、`/v1/redeem/preview`，按 IP 与网段严格限频（Redis 故障拒绝）。domainrole 把它们归订阅类；nginx 只在订阅域名上放行这两条（`deploy-scripts-nginx.md`）。
- 兑换：卡密 + 页面生成的 64 位十六进制重试令牌（只校验格式），免密码。锁分销商与卡，按当时价格与折扣经 `OpenResellerBatch` 开一份普通分销订阅并扣款，当场给链接（店铺域名上另给导入页短地址）。
- 凭码取回（xiaobai 12-20 定，客户兑换后退出、换设备就再也拿不到链接）：已兑换的卡再走 `POST /v1/redeem`（`redeemAgain`）不扣款、不另开，给回那份订阅**当前**的链接，不限时间、不看令牌；卖家换过链接给新的，销毁或已停用（`GiftCardView` 没有链接）回 `errGiftSubscriptionStopped`「已被卖家停用」。店铺域名上照旧只认本店。代价是卡密长期等于这份订阅：卖家换链接挡不住拿着卡密的人，要断只能销毁。兑换页预览到 `redeemed` 就直接取回。
- 导入页短地址的封存 cookie 只有 10 分钟、只在兑换的那个浏览器里；过期或换了浏览器时 `shopImport` 303 回 `/redeem#expired`，兑换页提示再输一次兑换码（守卫 `shop_import_test.go`）。不是店铺域名的 `/import` 照旧伪装 404。
- 卡密不存在、已作废、没取出过、旧密码卡一律回同一句 `ErrGiftCodeUnusable`，不让人借报错探卡密；店铺域名上只认本店的卡。
- 卡密永不过期；那份订阅第一次 App 拉取才开始计时（与普通分销订阅同一条 `activateOnFirstUse`）。兑换后订阅归本店管理：分销商能查、换链接、销毁；客户链接丢了回兑换页再输一次卡密。

## 守卫

- app 层真栈 `internal/app/reseller_gift_pg_test.go`：`TestResellerGiftCardPath`（开、取、作废、兑、重试、跨商户 404、遗留 `gift_card` 订阅走旧入口 404、暂停规则、审计不含卡密、账本平衡）、`TestResellerGiftCardRaces`（并发作废只成一次、同一张卡上兑换与作废互斥、两人抢兑只开一份扣一次、都拿到同一条链接）、`TestResellerGiftReleaseSwitch`（开关关着不能开卡、已开的照常）；`reseller_gift_settlement_pg_test.go` 管兑换扣款、余额不足重试、凭码取回（隔天、换链接后、销毁后）、店铺管理与旧密码卡拒绝；`rollback_gift_pg_test.go` 只在回滚兼容检查里跑。
- 前端：`customer/redeem/logic.test.ts`、`customer/screens/reseller/gift-logic.test.ts`、假后端守卫 `tests/mock-customer-reseller-gift.test.ts`；界面守卫带着兑换页首屏（`tests/ui/pages.ts` 的 `openRedeem`，运行时检查与导入页同一条）；`web/app_test.go` 的 `checkSinglePage` 核 `redeem.html` 自包含。
- 兑换页文案不写「导入」（用户端叫法），说「在 App 里添加订阅时粘贴进去」。
