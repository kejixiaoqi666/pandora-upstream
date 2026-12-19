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
- 卡的形状由 `reseller_gift_cards_shape` 钉住：作废的从没取出也没兑换；兑换前必有取出；兑换与管理凭证（`holder_id_hash`、`holder_id_sealed`、`holder_secret`）同生；兑换或作废后 `code_sealed` 清空，库里不留可还原的卡密。
- 卡密、管理编号只存 HMAC（`crypto.InfoHMACResellerGiftCard`，按用途加前缀做域分隔）与封存的明文；管理密码是 Argon2id（identity 的 `holder_secret.go`）。审计、日志、错误里都不出现卡密、管理编号和密码。

## 发布开关（oracle 合入前审查定）

- `release.reseller.gift_cards`（00231 种成关，`settingssvc.SwitchReleaseResellerGiftCards`，读出错按关）只管开新卡，按分销商账号读（全站关着时后台名单里的分销商照样能开，见 `module-settings.md`「发布开关按账号先开」）：关着时 `OpenGiftCards` 回 503「礼品卡暂未开放」，已开出的卡照常取卡密、退款、兑换。总览 `GET v1/me/reseller` 带 `gift_released` 与 `gift_any`，页面据此显示或置灰「开礼品卡」与礼品卡标签。
- 为什么：不认识礼品卡的旧程序把礼品卡订阅当普通分销订阅（能看链接、换链、销毁），开关关着时新版不写礼品卡订阅，只换程序回滚不留缺口。上线验收后在后台「安全 → 开关」打开；之后只换程序回滚前先看库里有没有 `subscriptions.gift_card`，有就不能回到 00231 之前的程序（RUNBOOK 第 10 章）。
- 00231 的 Down 在已有礼品卡时拒绝（丢管理凭证、把订阅交回分销商）。

## 分销商一侧（`service/gift_cards.go`）

- 开卡 `OpenGiftCards`：经 order 的 `OpenResellerBatch` 开待激活的分销订阅（折扣、每天上限与开订阅合计、余额扣款、审计、幂等都复用），同一事务里 `MarkGiftCard`、生成卡密、记批次。路由挂幂等 `ScopeGiftOpen`。
- 取卡密 `RevealGiftCards`：按张取，第一次显示、复制或导出完整卡密即记 `revealed_at`，之后这张不能自助退款（页面事先提示）；已兑换或已作废的不给。不挂幂等（响应里有完整卡密，不能录进幂等表），响应 `no-store`，按账号每分钟 30 次。
- 退款 `RefundGiftCards`：只退从没取出过的，按开卡价原数退回余额（order `RefundResellerGiftCard`，借平台收入 / 贷用户余额，同一份只退一次），卡作废、订阅停掉（`GiftCardVoid`，只许待激活）。路由挂幂等 `ScopeGiftRefund`；前端是长按确认的高风险操作。
- 取出过、没兑换的卡有争议（「已取未兑」）走人工核查，不做自助退款。
- 互斥：取卡密、退款、兑换都先 `FOR UPDATE` 锁卡行。锁序：用户行 → 分销商行 → 卡（按 id）→ 订阅 → 账务科目。取卡密时核对实际记上的张数，挡住锁外的状态变化。
- 暂停的分销商不能开卡、取卡密、退款（`requireActive` / `lockActive`）；已取出的卡照常能兑，已兑换的客户照常用。
- 卡列表只给卡密末 4 位（`code_tail`）、状态、兑换时间和单价，不给链接；`redeem_url` 是分销专用订阅域名加 `/redeem`。卡密前缀是 settings 的 `reseller.gift_card_prefix`（0–8 位大写字母与数字，后台「分销设置」改）。
- 简介与介绍 `SetIntro`（暂停中 403）：显示在兑换后那份订阅的导入页；后台 `PATCH /v1/resellers/:id` 的 `clear_intro: true` 只能清不能代填。审计 `reseller.intro_changed`。

## 客户一侧（`service/gift_redeem.go`，公共兑换页）

- 页面 `GET /redeem`（`src/customer/redeem/`，`vite --mode redeem` 构建成自包含的 `redeem.html`，nonce CSP，无站点品牌，免注册）；接口 `POST /v1/redeem`、`/preview`、`/holder`、`/holder/rotate`，按 IP 与网段严格限频（Redis 故障拒绝）。domainrole 把它们归订阅类；nginx 只在订阅域名上放行这几条（`deploy-scripts-nginx.md`）。
- 兑换：卡密 + 客户自设的管理密码；成功后原卡密失效，当场给订阅链接与管理编号。同一卡密 + 同一密码重试原样给回同一份结果（换机、误关页、网络重试），密码不对回 401「管理密码不对」。
- 卡密不存在、已退款、没取出过一律回同一句 `ErrGiftCodeUnusable`，不让人借报错探卡密。
- 试错：每张卡、每个管理编号 15 分钟错 5 次，从第 5 次起锁满 15 分钟（`Counter.Incr` 的阈值是 `giftAttemptsMax`，第 5 次就改期限；Redis 故障时拒绝）。守卫 `TestResellerGiftHolderLockout`。
- 卡密永不过期；那份订阅第一次 App 拉取才开始计时（与普通分销订阅同一条 `activateOnFirstUse`）。首版不续费，到期买新卡。

## 兑换后归客户

- 客户只凭管理编号 + 密码经 `GiftCardView`、`GiftCardRotate` 查询与换链接；分销商只看兑换状态与时间。
- 分销商原有的订阅入口（列表、用量、续费、销毁、换链接、暂停、恢复、挂靠账号）一律把礼品卡那份当作不存在（`lockReseller` 与 repo 的 reseller 查询排除 `gift_card`，回 404），不能泄露链接、提前使用、换链、暂停、销毁或续费。

## 守卫

- app 层真栈 `internal/app/reseller_gift_pg_test.go`：`TestResellerGiftCardPath`（开、取、退、兑、重试、查询换链、跨商户 404、旧入口 404、暂停规则、首次拉取才计时、审计不含凭证、账本平衡）、`TestResellerGiftCardRaces`（同一张卡上取卡密与退款、兑换互斥；去掉锁会红）、`TestResellerGiftReleaseSwitch`（开关关着不能开卡、已开的照常）。
- 前端：`customer/redeem/logic.test.ts`、`customer/screens/reseller/gift-logic.test.ts`、假后端守卫 `tests/mock-customer-reseller-gift.test.ts`；界面守卫带着兑换页首屏（`tests/ui/pages.ts` 的 `openRedeem`，运行时检查与导入页同一条）；`web/app_test.go` 的 `checkSinglePage` 核 `redeem.html` 自包含。
- 兑换页文案不写「导入」（用户端叫法），说「在 App 里添加订阅时粘贴进去」。
