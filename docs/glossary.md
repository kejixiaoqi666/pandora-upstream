# 术语表

界面上的叫法和代码里的名字对不上、或者一个词有几种意思时，查这张表。只收容易混的词，不做大全。

- 「界面叫法」是用户或管理员在页面上看到的字。用户端页面的禁用词由 `panel/frontend/tests/mock-customer-wording.test.ts` 守着（`BANNED`、`BANNED_1016`）。
- 「代码」写模块、表、目录或常量。表的属主见 `docs/architecture.md` 4.1。
- 两个入口在代码里只有两个名字：用户端 = `customer`，管理后台 = `admin`。旧名 `portal`、「门户」在 2026-11-30 的改名批次 N1 里全部换掉，只在已执行过的旧迁移、审计里已存的值等处留着，清单与守卫见 `.github/scripts/legacy-names.sh`。

## 两个入口

| 界面叫法 | 代码 | 说明 |
| --- | --- | --- |
| 用户端 | 前端 `panel/frontend/src/customer/`、假后端 `panel/frontend/dev/mock/customer/`、嵌入目录 `panel/web/customer/`、`npm run dev:customer`（`vite --mode customer`） | 买服务的人用的那一端。界面、文档、注释里都叫「用户端」，代码里叫 `customer` |
| 用户端（认证受众） | `authn.AudiencePublic`，值 `public`（`panel/internal/pkg/authn`） | 令牌、会话、审计里记的受众，和目录名不是一回事。不改名：它在令牌、会话和审计的约束里，改了所有人掉线 |
| 用户端（落库与浏览器里的值） | 插槽键 `customer.login.notice` 等 5 个（`site_slots`，appearance 模块，CHECK 约束见迁移 00187）；localStorage `pandora-customer-session`、`pandora-customer-appearance`；刷新锁 `pandora-customer-refresh`；`<html data-app="customer">`；登录失败原因 `staff_portal_blocked`（Go 常量 `reasonStaffCustomer`） | 已经存在库里或用户浏览器里。插槽键由迁移 00187 从 `portal.*` 改来；localStorage 旧键 `pandora-portal-*` 由 `theme-boot.js` 一次性搬迁（2027-01-29 起删）；`staff_portal_blocked` 存在只追加的审计里，值不改 |
| 管理后台（简称后台） | `admin`：前端 `src/admin/`、`authn.AudienceAdmin`、嵌入目录 `panel/web/admin/`、admin 引擎（缺省 127.0.0.1:9001） | 管理员用的那一端，代码里叫 `admin` |

## 业务对象

| 界面叫法 | 代码 | 容易混在哪 |
| --- | --- | --- |
| 套餐 | catalog 模块的 `plans`（加 `plan_versions`、`prices`） | 店里卖的商品。用户端说「选购套餐」「套餐价格」「换套餐」；用户买下的那份叫「订阅」（见下一行），不叫「套餐」。只分订阅套餐（按时间）和一次性套餐（按流量）两类 |
| 订阅（后台与用户端） | subscription 模块的 `subscriptions` | 用户买下、手里持有的那一份服务。用户端说「我的订阅」「订阅到期」「续费这份订阅」（2026-12-01 用户定，推翻了原先「用户端不许出现「订阅」二字」）。「一份」可作口语量词，不作正式叫法。代码里的「订阅套餐」又是套餐的一种类型（按时间），不是订阅本身 |
| 链接、订阅链接 | `subscription_credentials`；拉取入口 `panel/internal/module/subscription/handler/subscribe.go` | 订阅地址。用户端与后台都可以说「链接」或「订阅链接」，两种都允许；换新链接就是换一枚凭据 |
| 订阅域名 | subscription 模块的 `subscription_domains`、`subscription_domain_groups` | 订阅链接用的域名，和后台的站点主域名（settings 的 `site.url`）是两样东西 |
| 节点 | node 模块的 `nodes` | 一个入站（协议 + 端口），不是一台机器。一台服务器上可以有多个节点 |
| 服务器 | node 模块的 `servers`（身份在 `server_identities`） | 跑节点端 pdnd 的那台机器，一台一个身份、一条会话 |
| 节点端 | `pdnd/`（发布物 `pandora-native`），数据面 NativeCore（`pdnd/kernel/`） | 文档里也叫 pdnd。代码目录 `pdnd/panel/` 是节点端里「连面板」的那一层，不是面板 |
| 权限组（旧称节点池） | node 模块的 `node_pools`；套餐绑定是 catalog 的 `plan_node_pools`；池限定用户组是 `node_pool_user_groups` | 节点归进权限组，套餐绑定权限组，买了套餐的用户才拿到组里的节点。界面上节点页、套餐页都叫「权限组」（照 Xboard），代码叫 pool。原来界面叫「节点池」，套餐页那一栏叫「线路」，新写的说明一律叫权限组 |
| 用户组 | identity 模块的 `user_groups` | 给用户分组，被权限组、套餐的可见范围（`plan_visible_groups`）、优惠券引用。和后台权限无关：后台不分权限，登录的管理员什么都能做 |
| 管理员 | auth 模块的 `admins` | 管理员名单。管理员和用户不是同一张表 |
| 路由组、路由 | node 模块的 `route_groups`、`node_routes`、`node_outbounds` | 节点出站的分流规则（节点出口再走哪），不是用户端的线路 |
| 中转 | node 模块的 `node_relays` | 给用户换一个入口（名称、地址、端口），只出现在订阅里。和「自定义出站链式转发」（`node_outbounds`，改节点的出口）是两回事 |
| Webhook | webhook 模块（`panel/internal/module/webhook`，原 plugin 模块）；表 `plugin_hooks`、`plugin_hook_deliveries`；事件口 `panel/internal/pkg/webhookevents` | 界面和模块都叫 Webhook。表名、任务名（`plugin:dispatch`、`retention:plugin`）、接口路径 `/v1/plugin-hooks`、审计代号 `plugin.hook.*` 沿用旧名 plugin，不改 |
| 余额、钱包 | ledger 模块，科目 `user_balance` | 用户端叫「钱包」，余额是账本科目的缓存，变动只走账本分录 |
| 佣金 | commission 模块 | 邀请返利。可提现佣金和余额是两个科目，转余额要记一笔分录 |
| 公告与知识库；设置 › 主题与插槽 | content（公告、知识库）、appearance（主题、插槽 `site_slots`） | 11-10 起后台分在两处：「公告与知识库」菜单，和「设置」下的「站点」「主题与插槽」页签（页面代码都在 `admin/screens/content/`） |
| 网络类型（住宅宽带、移动网络、机房、教育网、扫描器、Tor 出口、内网、本机、未识别） | 前端只有 `panel/frontend/src/admin/network-kind.ts` 的 `NETWORK_KIND_LABEL` 一张表；后端两套代号：geoip 的 `residential` 等与节点防御归类的 `isp` 等 | 来源 IP 的网络性质。`residential` 与 `isp` 都叫「住宅宽带」；不写「家宽」「运营商」「机房与云厂商」「机房网络」（12-07 统一，整理第 6 批） |

## 前端与设计

写法见 [前端风格指南](style/frontend.md) 和 [显示规范](style/display.md)。标了「还没做」的是已经定了、代码里没有的东西。

| 叫法 | 代码 | 容易混在哪 |
| --- | --- | --- |
| 外框 | `admin/Shell.tsx`、`customer/Shell.tsx`，底座在 `src/shell/` | 侧栏、页头、手机顶栏或底部标签栏这一圈。页面只画内容区，不画标题和 Logo |
| 颜色令牌 | `styles/tokens.css`、`design-tokens.ts` 的 `COLOR_TOKENS`（48 个） | 用户端主题只能覆盖这一组；字号、间距、圆角不进主题 |
| 角色令牌 | `styles/roles.css`、`design-tokens.ts` 的 `ROLE_TOKENS` | 共用的键两端相同；随密度变的键（控件高度、内边距、表格行高、按钮外观）按 `<html data-density>`（用户端 `comfortable` / 后台 `compact`）取值。和颜色令牌不是一回事 |
| 密度：舒适、紧凑 | `<html data-density="comfortable">` / `"compact"` | 用户端舒适、后台紧凑。密度只管尺寸和疏密，不管颜色、字体、圆角、图标 |
| 样稿 | `panel/frontend/dev/prototype/`（后台 `admin-v4.html`、用户端 `customer-v5.html`） | 旧的一套组件当初照它做，只在开发期存在，不进产物；现在的外观依据是 `.agents/rules/design-spec.md` |
| 假后端 | `panel/frontend/dev/mock/`，`vite serve` 时挂上 | 照 Go 的 handler 写的内存版接口，不要数据库；不是测试替身，页面在它上面走通即按契约走通 |
| 套件（kit） | `admin/kit/`、`customer/kit/` | 只给一个入口用的组件；两个入口共用的在 `ui/` 与 `components/ui/` |
| 操作三档 | — | 普通（直接执行）、可撤销（执行后给「撤销」）、高风险（长按确认）；口径见 `.agents/rules/design-spec.md` 第 7 节 |
| 长按确认、危险确认弹窗 | `ui/HoldButton`、`ui/DangerConfirm` | 只给高风险操作用，按满 `HOLD_CONFIRM_MS`；两端各自怎么用见 `design-spec-customer.md`、`design-spec-admin.md` 第 9、10 节 |
| 预检 | 还没做：各对象的删除预检接口 | 删除前列出这次删除的影响和风险，弹窗只显示真有的风险 |
