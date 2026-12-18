---
globs:
  - "panel/internal/module/settings/**"
---

# settings 模块：主域名与快照失效

加设置项照 add-setting skill；这里只记两块已有机制的细节。消费方要遵守的那一句在 `.agents/rules/panel-go.md`「站点地址」。

## 主域名（`site.url`）

- 值：后台站点设置的 `site.url`（`settings/service/site_url.go`），空就回落配置的 `public_base_url`。只收 `scheme://host[:port]`，生产只收 https，开发环境也收 http；不支持子路径（用户端与后台都在根 / 下发、回调与订阅路径从根拼，nginx 不跟这个设置走，填子路径只会让链接 404）。主机名转小写、去末尾的点与默认端口，只收 IP 字面量或 `a-z0-9-.` 组成的名字（中文域名填 punycode）。
- 写：沿用 `POST /v1/settings/site`。新值非空且与存的不同时，事务外先经 `internal/pkg/safehttp`（生产拦内网与回环）GET `<新地址>/v1/site-config`：5 秒、不跟随跳转、200 + `application/json` + 带 `registration_mode`，不过回 422 `fields.url`「这个地址打不开本面板」；清空不核对。改动另写审计 `site.url_changed`（新旧值与生效值，域名不是秘密），同时把改之前的生效值写进 `site.url_previous`、把「认到什么时候」（改时 + 30 天，`siteURLPreviousFor`）写进 `site.url_previous_until`；过期或缺期限的旧值不进别名（旧域名停续后可能被别人注册）。
- 读：进程内快照，本进程提交后（`tx.AfterCommit`）立即失效，worker 等别的进程最多晚 30 秒（`siteURLTTL`）；读库失败回落配置值并 Warn，不缓存失败。用 `testkit.TxCtx` 的用例提交钩子不跑，改值之前别先读 `SiteURL`。

## 进程内快照的失效监听器

- `UseSiteChangeListener`：appearance 清入口页快照。
- `UseSubscriptionExtrasListener`：subscription 清拉取快照。
- `UseHomeChangeListener`：app 层 `customer_home.go` 清用户端首页快照；home 组、注册方式（`SetRegistration`）与注册总闸 `auth.registration`（`SetSwitch`，值变了才调）提交后调。套餐变动只靠 30 秒 TTL，站点名走 appearance 的快照、不重复失效。
- `UseSiteURLChangeListener`：主域名改了以后 notify 重新注册 Telegram webhook；settings 自己的主域名快照在同一个提交后钩子里先失效。
- 客户端 UA 规则（12-18，`order_source` 组，`service/order_source.go`，`GET/POST /v1/settings/order-source` 只挂 `RequireAuth`）：键 `order_source.client_ua_rules`，至多 50 条 `{name, keyword}`，名称 1–32 字、关键字 2–64 字、不能有控制字符、关键字不分大小写去重；整份提交，没变不写不审计，变了写 `settings.order_source_updated`。库里值非法时 Warn 后按空表。`MatchClientUA` 不分大小写包含匹配、第一条命中为准。消费方只有 order 建单记来源。
