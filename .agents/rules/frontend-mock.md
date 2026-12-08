---
globs:
  - "panel/frontend/dev/**"
  - "panel/frontend/tests/mock-*.ts"
  - "panel/frontend/tests/seed-emails.test.ts"
---

# 面板前端：开发期假后端（dev/）

这份是全假后端共用的契约。按子领域的细则在下面几份，改到对应文件时自动加载；要用到而没加载时直接打开。

| 文件 | 管什么 |
|---|---|
| `frontend-mock-browser-log.md` | 浏览器控制台转发 `dev/browser-log.ts` 与打码 |
| `frontend-mock-security.md` | 安全（审计、风控聚类、用户画像、溯源总览）的假数据 |
| `frontend-mock-nodes.md` | 节点、服务器、协议 schema、节点能力的假后端 |
| `frontend-mock-customer.md` | 用户端场景、测试用接口、付款与查单、独立节点、分销中心、外框顶栏、注册与发信 |
| `frontend-mock-api.md` | `dev/mock-api.ts`：SSE、首页片段、登录的设备与会话、演示账号 |

- 假后端只在 `vite serve` 时挂上，永不进产物（守卫：`tests/theme-boot.test.ts` 的 "mounts the dev mock API only while serving…"）
  - 设了 `PANDORA_API` 时 `/v1` 与开发构建的 `/__dev` 改为代理到真实网关，假后端不挂（dev-server skill 的 `customer-web`、`admin-web` 就是这样起的）
- 假后端的价值在于「页面在它上面走通 = 按契约走通」
  - 形状、错误码、`fields` 键名、中文文案都照 `panel/internal/module/*/handler` 的 Go 处理器与 DTO 写
  - 只有 Go 带 omitempty 的字段才可以缺席
  - 不要为了让页面好写而偏离 Go
- 后台不分权限，所有 admin 路由只要登录；Go 路由挂了幂等的写接口用 `types.ts` 的 `idempotent(scope, run)`，scope 照 Go 路由上的幂等 scope 写。后台没有再输一次口令的步骤，假后端也不模拟
- `idempotent` 与 Go 中间件一致：只重放 2xx，非 2xx 的同键同请求会重新执行。所以 `run` 里先校验，回 4xx 之前不要改任何状态
- 带 raw 的结果（CSV 等）重放时只回 `Content-Type` 与 `Cache-Control`，与后端一致；只在首次响应里带的头放进 `MockRaw.headers`
- 请求体照 Go 的 `DisallowUnknownFields` 拒绝多余字段，各模块已有现成的 `unknownField` / `readStrict` 辅助，前端字段拼错时能在这里暴露
- 后台的 `admin.writes` 只读门挂在整棵 `/v1` 上、先于认证。豁免表 `ADMIN_WRITE_ALLOWLIST`（`dev/mock-api.ts`）与 Go `panel/internal/module/settings/handler/middleware.go` 的 `adminWriteAllowlist` 逐条相同，守卫是同目录的 `TestAdminWriteAllowlistMatchesMock`
- 路由按 `ADMIN_MODULES` / `CUSTOMER_MODULES` 的登记顺序、模块内按键的顺序匹配，先匹配先得（`types.ts` 的 `findRoute`）。字面段路由要排在同形的 `:param` 路由之前，例如 `admin/tickets.ts` 的 `GET /v1/tickets/assignees` 在 `:id` 之前
- 跨模块的数据只有一份，各有属主：
  - 属主：用户与订阅归 `admin/users.ts`（`userStore`），订单归 `admin/billing-store.ts`，权限组与出站归 `admin/nodes-infra.ts`
  - 被依赖的一方要反过来取数时，经 `setOrderSource` / `setPoolSource` / `setDanglingSource` / `setProfileSource`（用户画像由 `admin/security-clusters.ts` 登记）登记，不要反向 import（会成环），也不要复制种子
  - 页面上「同口径」的数字靠这份共享数据成立：仪表盘的超时未支付 = 订单页待支付筛选（`stalePendingCount`），按池在线数 = 权限组列表（`activeNodesInPool`）
  - 套餐绑池的 `deliverable_nodes` 用 `admin/nodes-rules.ts` 的 `deliverableNodesInPool`，与节点列表「是否下发」共用同一个 `deliverable` 判定（`deliveryOf` 照 Go 的 `DeliveryState` 再 `Refine`）；改其一要两处一起对照 Go 的 `subscription.DeliverableNodeSQL`
- 种子都是确定性的（固定 id、按日期生成），`tests/mock-*.test.ts` 直接用种子里的 id 与数值，改种子要同步改测试
- 种子只造库里真有的状态与字段（迁移里的 CHECK）：订阅 active / expired，订单 5 态（不做退款，没有退款态与 refunded_amount），意图 requires_action / succeeded / cancelled / expired，收款只有 succeeded，节点服务状态没有 draining；Go 已删的键不吐。种子里的域名一律用保留域（`example.test`、`example.com`），IP 用文档段
  - 邮箱（含打码的 `k***@…`）只用 RFC 2606 / 6761 保留域：`example.com` / `.net` / `.org` 及其子域、`.example`、`.test`、`.invalid`、`.localhost`；dev/ 与 tests/ 下（含 `dev/prototype` 样稿）以及 src/ 下的单测（`*.test.ts(x)`）一律适用，守卫 `tests/seed-emails.test.ts`（白名单 `RESERVED`；例外表 `EXCEPTIONS` 只有样稿里「禁止 Gmail 别名」的说明示例）。注册邮箱后缀白名单（`signup-settings.ts` 的 `email_suffixes`）是照 Go `defaultSignupEmailSuffixes` 的产品缺省，不是邮箱，不在此列
- `dev:admin` 与 `dev:customer` 是两个 vite 进程，生效主题经 `appearance-share.ts` 写到 `node_modules/.cache/pandora-mock/appearance.json` 互通
- 内容与外观（`admin/content.ts`、`customer/help.ts`）照 Go：插槽目录 `SLOT_CATALOG` 与 `SlotCatalog` 逐字一致（5 个）；branding 只收标语；知识库没有语言、平台、客户端版本与反馈。种子主题的深色品牌色系用 `src/styles/brand-palette.ts` 的 `darkBrandTokens` 推，不手写
- 假后端里的「现在」一律经 `dev/mock/clock.ts` 的 `mockNow()` / `mockDate()`，不直接写 `Date.now()` / `new Date()`（带参的 `new Date(x)` 照常）：设了 `PANDORA_MOCK_NOW`（ISO 时间，写错启动即报错）时它们停在那一刻，`mockClock` 插件同时在页面首帧前把浏览器的无参 `Date` 停在同一刻，截图逐像素对比不被墙钟误报。不动 Node 进程的全局 `Date`（vite 热更新要它）。守卫 `tests/mock-clock.test.ts`
