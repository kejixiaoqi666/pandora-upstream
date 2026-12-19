---
globs:
  - "panel/internal/module/settings/**"
---

# settings 模块：主域名与快照失效

加设置项照 add-setting skill；这里只记三块已有机制的细节。消费方要遵守的那一句在 `.agents/rules/panel-go.md`「站点地址」。

## 主域名（`site.url`）

- 值：后台站点设置的 `site.url`（`settings/service/site_url.go`），空就回落配置的 `public_base_url`。只收 `scheme://host[:port]`，生产只收 https，开发环境也收 http；不支持子路径（用户端与后台都在根 / 下发、回调与订阅路径从根拼，nginx 不跟这个设置走，填子路径只会让链接 404）。主机名转小写、去末尾的点与默认端口，只收 IP 字面量或 `a-z0-9-.` 组成的名字（中文域名填 punycode）。
- 写：沿用 `POST /v1/settings/site`。新值非空且与存的不同时，事务外先经 `internal/pkg/safehttp`（生产拦内网与回环）GET `<新地址>/v1/site-config`：5 秒、不跟随跳转、200 + `application/json` + 带 `registration_mode`，不过回 422 `fields.url`「这个地址打不开本面板」；清空不核对。改动另写审计 `site.url_changed`（新旧值与生效值，域名不是秘密），同时把改之前的生效值写进 `site.url_previous`、把「认到什么时候」（改时 + 30 天，`siteURLPreviousFor`）写进 `site.url_previous_until`；过期或缺期限的旧值不进别名（旧域名停续后可能被别人注册）。
- 读：进程内快照，本进程提交后（`tx.AfterCommit`）立即失效，worker 等别的进程最多晚 30 秒（`siteURLTTL`）；读库失败回落配置值并 Warn，不缓存失败。用 `testkit.TxCtx` 的用例提交钩子不跑，改值之前别先读 `SiteURL`。

## 进程内快照的失效监听器

- `UseSiteChangeListener`：appearance 清入口页快照。
- `UseSubscriptionExtrasListener`：subscription 清拉取快照。
- `UseHomeChangeListener`：app 层 `customer_home.go` 清用户端首页快照；home 组、注册方式（`SetRegistration`）与注册总闸 `auth.registration`（`SetSwitch`，值变了才调）提交后调。套餐变动只靠 30 秒 TTL，站点名走 appearance 的快照、不重复失效。
- `UseSiteURLChangeListener`：主域名改了以后 notify 重新注册 Telegram webhook；settings 自己的主域名快照在同一个提交后钩子里先失效。

## 发布开关按账号先开（00237，xiaobai 12-18 定方向）

- 规则：发布开关全站开着对所有人开；全站关着时只对 `feature_switch_accounts` 名单里还 active 的账号开（停用、封禁、注销的留在名单里但不算，最多晚 3 秒）。降级开关不收名单（库里 CHECK 只收 `release.%`）。每个开关最多 `SwitchAccountsMax`（50）个账号，在锁住开关行之后数。
- 收名单的只有判断时有登录用户的四个（`service/switch_accounts.go` 的 `accountScopedSwitches`）：`release.billing.node_shop`、`traffic_boost`、`onchain`、`release.reseller.gift_cards`。旧版订阅地址按令牌拉取、没有登录用户（为它先查令牌会让未登录请求在关着时也打到库），内鬼组与观察组是管理员对别人用的，三者只看全站值。新的发布开关要收名单就加进这张表，并让消费方带上用户。
- 读：消费方有当前用户时调 `SwitchEnabledFor(ctx, code, userID)`，名单与开关值同一套进程缓存（3 秒、同纪元、改名单提交后经 `SwitchChannel` 失效并广播）；没有当前用户的地方（回调、后台任务、已建订单的结算与履约、订阅拉取）照旧 `SwitchEnabled`。读出错返回错误，调用方按关。
- 写：后台「安全 → 开关」，`POST v1/switches/:code/accounts {email}`、`DELETE v1/switches/:code/accounts/:user_id`，都回这一项的最新状态；不收名单的码回 409。账号按邮箱经 identity 找（app 层 `switchAccountDirectory`，`AccountDirectory` 进 `MissingPorts`），不存在、不是 active 的回 422 `fields.email`。加入、移出各写一条审计（`feature_switch.account_added` / `account_removed`，带 code、user_id、email），已在 / 不在名单里不写。不在只读模式豁免表里。

## 客户端识别规则（`service/order_source.go`，`order_source.client_ua_rules`）

- 后台订单列表页头「客户端识别」，`GET/POST v1/settings/order-source`（只挂 `RequireAuth`），`client_ua_rules` 必填、整份写；每条 `{name, keyword}`，先去首尾空白再校验：最多 50 条，名称 1–32 字、关键字 2–64 字、都不能有控制字符，关键字不分大小写不重复；`fields` 键是 JSON 路径（`client_ua_rules.<i>.name` / `.keyword`）。有改动才写并记审计 `settings.order_source_updated`。
- 消费方只有 order 建单（`MatchClientUA`：按先后不分大小写包含匹配、第一条为准），每次现查、没有快照；库里的值解不开或不合规时 Warn 后按空表，不让下单失败。

