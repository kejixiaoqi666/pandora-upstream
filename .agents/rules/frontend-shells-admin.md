---
globs:
  - "panel/frontend/src/admin/*"
---

# 面板前端外框 · 后台

两端共用的（首屏分包、常驻弹窗）在 `frontend-shells.md`。

## 后台（src/admin）

- 写失败统一交给 `actions.ts` 的 `useFailure`：有 `fields` 就标到表单，其余用 Toast
  - 带幂等键的写操作要传 `{ fields, intent }`，键的去留由这一处按 `endsIntent` 决定
  - 自己先处理 4xx 分支、不经 `useFailure` 的写操作，在 catch 开头直接调用 `endsIntent`
- 后台权限只分有和没有：登录了就是管理员，能做全部操作
  - 前端不按权限隐藏任何入口、按钮或页签；侧栏、⌘K、页签栏、仪表盘卡片全部照 `modules.ts` 的登记显示
  - 页面不等 `GET v1/me` 回来再渲染；me 只给头像与名字用（`me.ts`），身份一律显示「管理员」
- 外框布局（样稿 `dev/prototype/admin-v4.html`）：`Shell.tsx` 是两栏网格（侧栏 232 + 主区），页面随文档滚动；**桌面（≥ 960）没有顶栏**
  - 侧栏（`Sidebar.tsx`，`id="admin-sidebar"`，`position: sticky` 贴顶，z-index 20 让侧栏里的弹层盖住内容）自上而下：环形 Logo + 站点名 + 版本徽标（`__APP_RELEASE__`）；搜索框（点开 ⌘K，显示 ⌘K 提示）；`<nav aria-label="主导航">`（浏览器测试的入口，不要改）——照 `NAV_GROUPS` 分组（第一组标题为 null 不画组名：仪表盘 / 用户管理 / 订阅管理 / 节点管理 / 系统管理）（窗口矮时导航区自己滚动：留细滚动条，下面还有项时底部渐隐 `.more`；大屏侧栏多放大的 `sidebarBoost` 只在窗口够高时给，见 `scale.ts`）；账户区：头像 + 名字（ui `Menu` 向上弹出：名字 + 邮箱、修改密码、绑定 Telegram、外观「浅色 / 深色」choice、「界面大小」choice〔`scale.ts`〕、退出登录），旁边「打开用户端」（`../`，新标签）与主题切换两个图标按钮
  - 导航徽标（`navBadges`）：工单（红，`hot`）、订单 `orders_pending_stale`、支付 `withdrawals_pending`、节点 `nodes_offline`；数字 `aria-hidden`，不进链接的无障碍名称（浏览器用例按精确名点导航）；每个徽标带 `label`，挂在数字的 `title` 上写清数的是什么（「待处理工单 N 个」「超时未支付订单 N 个：下单超过 M 分钟还没到账，与「待处理到账」无关」「提现待审核 N 笔」「离线节点 N 个」）——订单与收款下的「待处理到账」是钱到了没对上订单，与徽标口径不同
  - 侧栏不做收起成图标栏（连同 `pandora-admin-sidebar` 存储键已删，不再恢复）
  - 侧栏底部不放工单提醒卡（12-06 删，不再加回）：和「工单」徽标、仪表盘「要处理」重复，又时有时无，窗口矮时还把「设置」「安全」挤出视野。待回复工单只看「工单」徽标与仪表盘
  - 窄于 960（`useMedia('(max-width: 959px)')`）：主区顶上一条 52 高的手机顶栏（`Topbar.tsx`：汉堡「打开导航」+ 页名 + 操作插槽），侧栏变成 272 宽的抽屉：遮罩、Esc、换页、点遮罩关闭，收着时 `inert`
  - 页头由外框画（`Shell.tsx`）：页标题（模块名，`--fs-h1`）+ 计数插槽 + 弹性空白 + 操作插槽；下面是页签栏（ui `Tabs`）。内容列最宽 1120、页边距 28 / 32 / 72（手机 24 / 16）
  - 插槽：外框把计数格与操作格的元素经 `kit/PageActions` 的 `PageActionsProvider` 交下去，页面用 `PageActions` / `PageCount` 经 createPortal 放进来（照用户端 `PageHeadAside` 的做法）。手机（≤ 639，`useMedia('(max-width: 639px)')`）页头标题行整行隐藏，操作格换成顶栏右侧那格（`Topbar` 的 `actionsRef`），按钮压到 30 高
  - 三种外框模式（`modules.ts`）：详情 `isDetailRoute(module, tab, rest)`（`DETAIL_ROUTES` 登记的「模块:页签」且 rest 非空；不能写成「任何 rest 非空」，路由页把 rest 当范围用）——不画页头与页签栏；全幅 `fullBleed`（工单）——不画页头与页签栏、内容区无边距，给页面一块 `100vh`（窄屏减 52）的纵向 flex 容器；自画页头 `ownHead`（仪表盘）——不画标题行
  - 模块图标与外框图标在 `nav-icons.ts`（Hugeicons Pro），新模块要同时登记图标
- 新增模块或页签：`modules.ts` 的 `MODULES` 与 `NAV_GROUPS`、`nav-icons.ts`；不再登记权限码
- ⌘K（`CommandPalette.tsx`）：候选来自 `modules.ts` 的 `paletteGroups(query)`——空查询一组「快速跳转」列全部模块，有查询一组「页面」列模块、「模块 › 页签」与 `PALETTE_EXTRAS` 深链；实体搜索经组件的 `sources` 传入，分组接在「页面」之后
  - 实体搜索：`entity-search.ts` 的 `useEntitySearch` 在有查询时并行查 `GET v1/users`、`v1/orders`、`v1/nodes`（`q`、`limit=4`），分「用户」「订单」「节点」三组接在「页面」之后、`sources` 之前；防抖 200ms，查询键带搜索词、`signal` 传给 `api.get`，搜索词变了旧请求由 react-query 取消；某组失败就不显示那组，不报错；没有结果且还在查时显示「正在搜索…」
  - 实体候选带 `path`（`EntityItem`），选中直接 `navigate` 到那一条：`/users/list/<用户id>`、`/billing/orders/<订单id>`、`/nodes/nodes/<节点id>`；只用本文件里的最小 schema 与状态文案，不 import `screens/**`（外框不把模块页面拉进主包）
- 实时事件只用来失效查询，后台没有事件列表。连接断了由 `RealtimeNotice.tsx`（纯函数 `realtime-notice.ts`）在外框顶部出一条提示：停止（4xx 不再重连）立刻提示，连接中 / 重连中满 `STALL_MS`（15 秒）才提示，旁边「刷新数据」只重拉当前在用的查询
- 接口回 404 时统一显示「不存在或已删除」（`ui/QueryView`），不提权限
- 与设计稿不同的产品命名：「欠费单」叫「待处理到账」（不再叫「挂账」）
- 改密码成功后，后端已在同一事务里吊销全部会话：前端直接清令牌回登录页，不再发任何请求
- 浏览器标题（`Shell.tsx`、`LoginPage.tsx`）、登录页页脚与侧栏品牌区随站点名：已登录读 `site.ts` 的 `useAdminSiteName()`（`v1/settings/site`，与内容页共用缓存），登录前读服务端写进入口页的 `<meta name="application-name">`（`documentSiteName()`，开发期没有就是 Pandora）；侧栏只画环形标记加站点名文字，不写死 Pandora
- 2 小时无操作自动退出（`idle.ts` 的 `startIdleWatch`，在 `Shell.tsx` 挂上）：后台有定时轮询，服务端按 last_seen 判的空闲在开着的标签页上永远不会触发，所以前端只把点击、按键、滚轮、触摸算作操作，多个标签页经 localStorage 共享最近操作时间
- 侧栏徽标与仪表盘「待办」共用 `tasks.ts` 的同一条查询和同一种缓存形状
- 后台两步验证弹窗（`TwoFactorDialog.tsx`）：已开启时多一步「重新生成恢复码」（填口令与一次动态码或恢复码，`POST v1/me/two-factor/recovery-codes`，新码只显示这一次）；剩余恢复码不到 3 个时，状态那句后面接「快用完了，建议重新生成」。
