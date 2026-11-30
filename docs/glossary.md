# 术语表

界面上的叫法和代码里的名字对不上、或者一个词有几种意思时，查这张表。只收容易混的词，不做大全。

- 「界面叫法」是用户或管理员在页面上看到的字。用户端页面的禁用词由 `panel/frontend/tests/mock-customer-wording.test.ts` 守着（`BANNED`、`BANNED_1016`）。
- 「代码」写模块、表、目录或常量。表的属主见 `docs/architecture.md` 4.1。
- 「N1 之后」一列给改名批次 N1（`portal` 改 `customer`、「门户」改「用户端」）用：写了新名字的会改，空着的不改。N1 做完后把这一列的值挪进「代码」列，并删掉这一列。

## 两个入口

| 界面叫法 | 代码 | 说明 | N1 之后 |
| --- | --- | --- | --- |
| 用户端 | 前端 `panel/frontend/src/customer/`、假后端 `panel/frontend/dev/mock/customer/`、嵌入目录 `panel/web/customer/`、`npm run dev:customer`（`vite --mode customer`） | 买服务的人用的那一端。界面和文档里叫「用户端」，不写「门户」；代码注释和规则里现在还有很多「门户」，N1 一起改 | `src/customer/`、`dev/mock/customer/`、`web/customer/`、`dev:customer`（`--mode customer`） |
| 用户端（认证受众） | `authn.AudiencePublic`，值 `public`（`panel/internal/pkg/authn`） | 令牌、会话、审计里记的受众。和目录名不是一回事 | 不改：它在令牌、会话和审计的约束里，改了所有人掉线 |
| 用户端（落库与浏览器里的值） | 插槽键 `customer.login.notice` 等 5 个（`site_slots`，appearance 模块，CHECK 约束见迁移 00062）；localStorage `pandora-portal-session`、`pandora-portal-appearance`；刷新锁 `pandora-portal-refresh`；`<html data-app="portal">` | 已经存在库里或用户浏览器里，改名要迁移 | 插槽键前缀改 `customer.`（迁移）；localStorage 键一次性搬迁到新名；登录失败原因 `staff_portal_blocked` 存下的值保持不变，只改 Go 常量名 |
| 管理后台（简称后台） | `admin`：前端 `src/admin/`、`authn.AudienceAdmin`、嵌入目录 `panel/web/admin/`、admin 引擎（缺省 127.0.0.1:9001） | | 不改 |

## 业务对象

| 界面叫法 | 代码 | 容易混在哪 | N1 之后 |
| --- | --- | --- | --- |
| 套餐 | catalog 模块的 `plans`（加 `plan_versions`、`prices`） | 用户端说「套餐」既指商品，也指自己买下的那一份（见下一行）。只分订阅套餐（按时间）和一次性套餐（按流量）两类 | 不改 |
| 订阅（后台）／套餐、「一份」（用户端） | subscription 模块的 `subscriptions` | 用户买下的一份服务。后台叫「订阅」，用户端不许出现「订阅」二字，说「套餐」「一份」。代码里的「订阅套餐」又是套餐的一种类型（按时间），不是订阅本身 | 不改 |
| 链接（用户端）／订阅链接（后台） | `subscription_credentials`；拉取入口 `panel/internal/module/subscription/handler/subscribe.go` | 用户端只叫「链接」；换新链接就是换一枚凭据 | 不改 |
| 订阅域名 | subscription 模块的 `subscription_domains`、`subscription_domain_groups` | 订阅链接用的域名，和后台的站点主域名（settings 的 `site.url`）是两样东西 | 不改 |
| 节点 | node 模块的 `nodes` | 一个入站（协议 + 端口），不是一台机器。一台服务器上可以有多个节点 | 不改 |
| 服务器 | node 模块的 `servers`（身份在 `server_identities`） | 跑节点端 pdnd 的那台机器，一台一个身份、一条会话 | 不改 |
| 节点端 | `pdnd/`（发布物 `pandora-native`），数据面 NativeCore（`pdnd/kernel/`） | 文档里也叫 pdnd。代码目录 `pdnd/panel/` 是节点端里「连面板」的那一层，不是面板 | 不改 |
| 节点池（套餐页叫「线路」） | node 模块的 `node_pools`；套餐绑池是 catalog 的 `plan_node_pools` | 同一个东西两种叫法：节点页叫「节点池」，套餐页那一栏叫「线路」 | 不改 |
| 权限组 | 本仓库没有 | Xboard 的叫法。本仓库里「谁能用哪些节点」由节点池加用户组决定（池可以限定用户组，`node_pool_user_groups`），别把「权限组」当成本仓库的对象 | 不改 |
| 用户组 | identity 模块的 `user_groups` | 给用户分组，被节点池、套餐的可见范围（`plan_visible_groups`）、优惠券引用。和后台权限无关：后台不分权限，登录的管理员什么都能做 | 不改 |
| 管理员 | auth 模块的 `admins` | 管理员名单。管理员和用户不是同一张表 | 不改 |
| 路由组、路由 | node 模块的 `route_groups`、`node_routes`、`node_outbounds` | 节点出站的分流规则（节点出口再走哪），不是用户端的线路 | 不改 |
| 中转 | node 模块的 `node_relays` | 给用户换一个入口（名称、地址、端口），只出现在订阅里。和「自定义出站链式转发」（`node_outbounds`，改节点的出口）是两回事 | 不改 |
| Webhook 钩子 | plugin 模块的 `plugin_hooks`、`plugin_hook_deliveries`；事件口 `panel/internal/pkg/pluginevents` | 界面叫 Webhook，代码叫 plugin。朋友版把模块改名为 webhook，那是面板核心批次的事，不归 N1 | 不改（N1 范围内） |
| 余额、钱包 | ledger 模块，科目 `user_balance` | 用户端叫「钱包」，余额是账本科目的缓存，变动只走账本分录 | 不改 |
| 佣金 | commission 模块 | 邀请返利。可提现佣金和余额是两个科目，转余额要记一笔分录 | 不改 |
| 内容与外观 | content（内容页、知识库）、appearance（主题、插槽 `site_slots`） | 后台一个菜单，背后两个模块 | 不改 |

## 前端与设计

写法见 [前端风格指南](style/frontend.md) 和 [显示规范](style/display.md)。标了「待落地」的是已经定了、代码里还没有的东西。

| 叫法 | 代码 | 容易混在哪 | N1 之后 |
| --- | --- | --- | --- |
| 外框 | `admin/Shell.tsx`、`customer/Shell.tsx`，底座在 `src/shell/` | 侧栏、页头、手机顶栏或底部标签栏这一圈。页面只画内容区，不画标题和 Logo | `customer/` 改 `customer/` |
| 颜色令牌 | `styles/tokens.css`、`design-tokens.ts` 的 `COLOR_TOKENS`（48 个） | 用户端主题只能覆盖这一组；字号、间距、圆角不进主题 | 不改 |
| 角色令牌 | `styles/roles.css`、`design-tokens.ts` 的 `ROLE_TOKENS` | 同一个键两个入口取值不同（控件高度、圆角、按钮外观），现在按 `<html data-app>` 切换。和颜色令牌不是一回事 | `data-app` 的值改名；D1 改成按密度切换 |
| 密度：舒适、紧凑 | 待落地（D1）：`<html data-density="comfortable">` / `"compact"` | 用户端舒适、后台紧凑。密度只管尺寸和疏密，不管颜色、字体、圆角、图标 | — |
| 样稿 | `panel/frontend/dev/prototype/`（后台 `admin-v4.html`、用户端 `customer-v5.html`） | 页面外观的依据，只在开发期存在，不进产物 | 不改 |
| 假后端 | `panel/frontend/dev/mock/`，`vite serve` 时挂上 | 照 Go 的 handler 写的内存版接口，不要数据库；不是测试替身，页面在它上面走通即按契约走通 | `dev/mock/customer/` 改 `dev/mock/customer/` |
| 套件（kit） | `admin/kit/`、`customer/kit/` | 只给一个入口用的组件；两个入口共用的在 `ui/`。D3 把重复的并进 `ui/` | `customer/kit/` 改 `customer/kit/` |
| 页面帮助（「?」） | `admin/page-help.ts` 的 `PAGE_HELP` | 后台页头右侧的说明，键是「模块:页签」。不是字段旁的就地提示 | 不改 |
| 操作三档 | — | 普通（直接执行）、可撤销（执行后给「撤销」）、不可撤销（长按确认） | — |
| 长按确认、危险确认弹窗 | 待落地（D2）：`HoldButton`、`DangerConfirm` | 只给不可撤销的操作用，按住 1.2 秒。现有的 `ConfirmModal` 是点一下的普通确认，以后按三档逐个换掉 | — |
| 预检 | 待落地（C2）：各对象的删除预检接口 | 删除前列出这次删除的影响和风险，弹窗只显示真有的风险 | — |
| 重认证 | 现有 `admin/ReauthDialog.tsx`、`admin/reauth.ts`（待删） | 后台敏感操作前重新输密码。11-30 定为彻底删除，新代码不要接 | — |
