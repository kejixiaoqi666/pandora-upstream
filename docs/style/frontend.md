# 前端风格指南

这篇讲面板前端（`panel/frontend`，React + TypeScript + Vite）为什么这么写、怎么写、常见写错的样子。读者是人；AI 读的硬约束在 `panel/frontend/AGENTS.md` 和 `.agents/rules/` 下的前端规则文件，那里只写「不许什么、守卫叫什么」。同一条约定只有一个家：规则文件里已有的硬约束，这里只给链接，不复述。两边说法对不上时以代码为准，并把文档改对。

- 两个入口叫「用户端」和「管理后台」（简称后台），界面和文档里不写旧称「门户」，代码里叫 `customer` 与 `admin`。叫法和代码名字的对应见 [术语表](../glossary.md)。
- 每条约定后面的「出处」是它的家：规则文件、AGENTS.md 的小节，或体现它的代码。
- 标「还没做」的是已经定了、代码里没有的东西。在它做出来之前照现有写法，不要自己先造一份。
- 显示规范（地区、数字、时间、金额、空值、状态、列表行）单独写在 [display.md](display.md)。

## 1. 目录结构

**约定。** `panel/frontend/src/` 下按职责分目录，依赖方向是 core → ui → shell → admin / customer，不许反向（`.agents/rules/frontend-core.md` 第一条）。

| 目录 | 放什么 | 规则文件 |
| --- | --- | --- |
| `core/` | 不含组件的底座：请求（`api.ts`）、令牌、幂等键（`intent.ts`）、查询与实时失效（`query.ts`、`sse.ts`）、路由、格式化（`format.ts`）、首帧脚本 `boot-guard.js`（启动哨兵，只写 ES5）与 `theme-boot.js` | `frontend-core.md` |
| `ui/` | 两个入口共用的基础组件，页面只从 `ui/index.ts` 引 | `frontend-ui-styles.md` |
| `shell/` | 两个入口共用的外框底座：`runtime.tsx`（`createAppRuntime`）、登录状态、分包加载 | `frontend-core.md` |
| `admin/` | 后台入口：外框文件在顶层，页面在 `screens/<模块>/`，后台专用组件在 `kit/` | `frontend-shells.md`、`frontend-shells-admin.md`、`screens-admin.md`、`screens-admin-<区>.md` |
| `customer/` | 用户端入口：外框文件在顶层，页面在 `screens/<页面>/`，多个页面共用的在 `screens/common/`，视觉套件在 `kit/` | `frontend-shells.md`、`frontend-shells-customer.md`、`customer-kit.md`、`screens-customer*.md` |
| `styles/` | 令牌（`tokens.css`、`roles.css`、`design-tokens.ts`）、字体、全局基础样式 | `frontend-ui-styles.md` |
| `components/ui/` | 新的一套共用组件（Tailwind 加 shadcn），两端都能用；和 `ui/` 怎么分工见 `design-spec.md` 第 2、4 节 | `design-spec.md` |

目录外还有：开发期假后端 `dev/mock/`（`frontend-mock.md`）、样稿 `dev/prototype/`（后台 `admin-v4.html`、用户端 `customer-v5.html`）、vitest 用例 `tests/`、浏览器用例 `tests/browser/`（`frontend-browser-e2e.md`）、对真实网关的冒烟 `tests/smoke/`（`frontend-smoke.md`）。

**为什么。** core 不碰组件、不持有单例，两个入口才能各建一份互不相通的令牌和查询缓存（`shell/runtime.tsx` 的 `createAppRuntime`），后台的令牌不会被用户端页面拿到。ui 不知道自己在哪个入口，两个入口的差别全部走令牌（第 4 节），组件只写一份。

**页面模块内部怎么分。** schemas（zod）→ queries / api（查询键前缀）→ logic / model（纯函数，配单测）→ 组件；新逻辑放进纯函数层并补测试，组件只负责摆放。出处：`.agents/rules/screens-admin.md`「模块内分层」；例：`admin/screens/nodes/logic.ts`、`customer/screens/subs/logic.ts`。

**一个文件一件事，大了就拆。** `src/` 下的 ts、tsx、css 不超过 500 行，测试、story 与 `dev/` 不超过 800 行。判断标准是能用一句话说清这个文件管什么：页面或页签加它独有的小组件放一个文件，弹窗多于两个就单独成文件，纯函数按主题分文件（同目录已有 `defense/exempt.ts`、`defense/rules.ts` 这样的先例），不是凡纯函数都进 `logic.ts`。拆的时候只搬不改：整块原样剪切，只改 import，同一个提交里不顺手改名或改逻辑，测试跟着按同样的主题拆、断言不动。两处以上要用的提到共用层（无组件的进 `core/`，两端组件进 `ui/`，单端组件进各自的 `kit/`，用户端多页面进 `screens/common/`），只有一处用的放回那一处。守卫：`panel/frontend/tests/layout.test.ts`（行数、命名、`common/` 的摆放，已超的登记在 `tests/layout-pending.json` 只许变少）与 `eslint.config.js` 的 `no-restricted-imports`（依赖方向、页面只经 `kit/index.ts` 引套件）。

**页面骨架。** 列表页、详情页、设置页、用户端主页面与弹层各有一个模板和样板，新页面先归到其中一种（`design-spec.md` 第 21 节）。后台一个模块一个目录，入口是目录里的 `index.tsx`，按页签分到各页面。

**常见写错。**

- 用户端页面去 import `admin/` 的东西，或反过来。两边都要用的提到 `core/` 或 `ui/`（`.agents/rules/screens-customer.md`「`common/` 只放…」一条）。
- 在登录前就会加载的文件里经 `ui/index.ts`、`kit/index.ts` 汇总出口 import，把整套组件拉进首屏（`.agents/rules/frontend-shells.md`「首屏分包」）。

## 2. 组件写法

**约定。**

- 只写函数组件。props 类型和组件写在同一个文件里，名字是 `<组件>Props`，需要时和组件一起从 `index.ts` 导出（例：`ui/Button.tsx` 的 `ButtonProps`，`ui/index.ts`）。
- 页面只从 `ui/index.ts` 引基础组件，后台页面另从 `admin/kit/index.ts`、用户端页面另从 `customer/kit/index.ts` 引套件。硬约束和「哪些不导出」见 `.agents/rules/frontend-ui-styles.md`、`screens-admin.md`「kit 组件」、`customer-kit.md`。
- 组件里的纯逻辑（键盘导航、定位、拆分规整）拆到同目录的 `<名字>-logic.ts` 或同名小写文件里，配单测，组件只管摆放和事件。例：`ui/select-logic.ts`（`Select` 的方向键、首字母、定位）、`ui/pager-logic.ts`、`admin/kit/autosave.ts`（`useAutoSave` 的控制器）。
- `ui/` 里能用浏览器原生元素就用：弹窗、抽屉基于 `<dialog>.showModal()`，按钮是 `<button>`，提示条容器是 popover（`.agents/rules/frontend-ui-styles.md`）。新的一套用 Base UI 的 Dialog、Popover、Menu。
- 渲染里不读时钟。相对时间、到期天数用 `core/useNow.ts` 的 `useNow`（后台页面经 kit 转出）（eslint 的 react-hooks/purity 会拦 `Date.now()`）。
- 组件有新旧两套：重做的页面用 Tailwind 加 shadcn（`src/components/ui/`，原语是 Base UI），没重做的继续用 `ui/` 与各端 `kit/`（CSS Modules）。怎么装现成组件、两套怎么并存见 `.agents/rules/design-spec.md` 第 2、4 节；加依赖的条件见 `panel/frontend/AGENTS.md`「CSP」。

**为什么。** 原生 `<dialog>` 自带焦点圈定、Esc 关闭、顶层渲染，自己用 `position: fixed` 的 div 模拟，这些都要重写一遍，而且总会漏掉一样。纯逻辑拆出来以后，键盘行为能用 vitest 测，不用起浏览器。

**按钮。** 没重做的用户端页面用 `customer/kit` 的 `Btn`，后台用 `ui/Button`；重做的页面用 `components/ui/button.tsx`。一个页面只用一种，页面里不直接写 `<button>` 再拼一套按钮样式（整行可点、图标热区这类不是按钮长相的除外）。

**常见写错。**

- 用 `position: fixed` 的 div 自己拼弹层（焦点圈定、Esc、顶层渲染总会漏一样），或者在弹窗上再开弹窗。
- 图标按钮不给名字。`IconButton` 的 `label` 必填，同时是 `aria-label` 和 `title`（`ui/Button.tsx`）。
- 组件里写入口分支（`if (app === 'admin')`）。差别走角色令牌（第 4 节）。

## 3. 命名

| 东西 | 写法 | 例子与出处 |
| --- | --- | --- |
| 组件文件 | 大驼峰，和组件同名 | `ui/Button.tsx`、`admin/kit/DetailPage.tsx` |
| 样式文件 | 和组件同名加 `.module.css` | `ui/Button.module.css` |
| CSS Modules 类名 | 小驼峰 | `ui/Table.tsx` 里的 `css.sortButtonRight`、`css.hideMobile` |
| 全局类 | 只在 `styles/base.css`：`mono`、`num`、`m-only`、`m-only-inline`；Tailwind 工具类全站可用；用户端首页片段自写的类统一 `ph-` 前缀 | `styles/base.css`；`.agents/rules/frontend-build.md`「用户端首页片段」 |
| hook | `use` 开头，文件名同 hook 名 | `ui/usePasswordReveal.ts`、`core/useNow.ts` |
| 其余 `.ts` 文件 | 小写短横线 | `core/error-ref.ts`、`admin/screens/security/access-presets.ts`；整理第 3 批（12-07）已把小驼峰统一改成短横线（如 `guard/behavior-logic.ts`），`tests/layout.test.ts` 守着 |
| 页面模块的纯函数层 | 两端统一：数据层（zod 之外的查询 hook、查询键）叫 `queries.ts`，纯函数层叫 `logic.ts`（整理第 3 批 12-07 落地，旧的 `api.ts`、`model.ts` 已全部改名） | `admin/screens/nodes/logic.ts`、`admin/screens/users/logic.ts` |
| 单测 | 和被测文件同名，`<名字>.test.ts(x)`，和被测文件放一起；跨模块、核对假后端的放 `tests/`，小写短横线 | `ui/select-logic.test.ts`、`ui/Modal.test.tsx`、`tests/mock-admin-nodes.test.ts` |
| 浏览器用例 | `tests/browser/<场景>.spec.ts` | `tests/browser/customer-buy.spec.ts` |
| story | `<组件>.stories.tsx`，和组件放一起 | `ui/Table.stories.tsx`、`components/ui/button.stories.tsx` |
| 查询键 | 数组，第一段是入口（`'admin'` / `'customer'`），第二段是模块 | `['admin', 'palette', 'users', term]`（`admin/entity-search.ts`） |
| zod schema | `<对象>Schema` | `core/api.ts` 的错误信封、`customer/queries.ts` 的 `commissionSchema` |

**常见写错。** 给同一个接口另起一个查询键。用户端同一接口同一查询键，外框和页面经 `select` 取自己的部分（`.agents/rules/screens-customer.md`、`frontend-shells-customer.md`「外框与页面共用同一个查询键」）。

## 4. 样式

**设计系统只有一份，这里不复述：** `.agents/rules/design-spec.md`（两端共用；各自独有的在 `design-spec-customer.md`、`design-spec-admin.md`，即第 9、10 节；分销商的订阅导入页、分站与礼品卡兑换页是蓝色一套，在 `design-spec-blue.md`）。xiaobai 12-24 定：字号、字重、间距、框、断点的规定连同守卫都删了，还管着的样式维度只有颜色。令牌四处同源、字体只用随包自带的文件见 `.agents/rules/frontend-ui-styles.md`；不许内联样式和运行时注入 `<style>`（CSP）见 `panel/frontend/AGENTS.md`。

**为什么颜色只用令牌。** 用户端主题只覆盖颜色令牌（`COLOR_TOKENS` 同时是主题的白名单），深色模式也是换一组令牌。页面里写死一个 `#fff`，深色模式和换主题就在那一处失效。Tailwind 的语义色（`bg-card`、`text-muted-foreground`…）桥到同一组令牌。字号、间距、圆角不进主题，免得换主题让排版走样。

**断点。** 外框在 960 以下换成手机布局（后台侧栏变抽屉、用户端换底部标签栏），640 以下再收列（`Table` 的 `hideOnMobile`）。页面可以按内容另加断点，加了要在 375、768、1280 都看过，别出现外框已是手机布局、页面还是桌面布局的中间态。

**两端的差别。** 旧的一套组件只差在密度（`<html data-density>`，用户端 `comfortable`、后台 `compact`），数值在令牌（`styles/design-tokens.ts`、`tokens.css`、`roles.css`）。

**字体。** 两个入口的正文都是 Geist 加系统中文字体（`--font-ui` = `--font-sans`），`styles/` 里现在只有 Geist 与 Geist Mono。要加字体（含展示字体）照 `frontend-ui-styles.md`「字体」放随包文件。

**图标。** 用 Hugeicons Pro，只经 npm 包在构建时引入，不把 SVG 路径抄进仓库（`.agents/rules/customer-kit.md`「图标语义名」）。用户端在 `customer/kit/icons.ts` 先登记语义名再用，后台模块图标在 `admin/nav-icons.ts`，ui 自己的几枚在 `ui/icons.tsx`。

**机器怎么守。** 见 `design-spec.md` 第 11 节：源码守卫 `tests/tokens.test.ts`，两端的运行时检查与截图对比在 `tests/ui/`（CI 的 `ui-guard`）。

**常见写错。**

- 把样稿里的 `#fff` 照抄进来。用 `--surface`，白字用 `--on-brand`（`customer-kit.md`「令牌对照」）。
- 为了让一个页面好看，只在这一页覆盖 `Tag`、`Switch` 这类共用组件的颜色和尺寸：要改就改组件本身，各页跟着一起变（`design-spec.md` 第 5 节）。
- 动效不处理 `prefers-reduced-motion: reduce`。

## 5. 数据

**硬约束在规则文件里：** 只经 `core/api.ts` 发请求、路径只写相对的 `v1/...`（`panel/frontend/AGENTS.md`）；401、刷新、重试、幂等键、SSE、令牌只在内存（`frontend-core.md`）；zod schema 按 Go 的实际编码写严（`screens-admin.md`、`screens-customer.md`）；假后端照 Go 写（`frontend-mock.md`）。

**怎么写。**

- 读：react-query 的 `useQuery`，响应过 zod schema。要随实时事件刷新就在查询的 `meta.topics` 里声明，不另开连接。
- 写：一次用户意图一把幂等键（`core/intent.ts` 的 `useIntentKey().keyFor(指纹)`），失败交给后台 `admin/actions.ts` 的 `useFailure`（有 `fields` 就标到表单，其余用提示条）；写成功后按查询键前缀整体失效。
- 筛选、选中项、分页、抽屉标签放在地址上（`screens-admin.md`）。
- 接口形状以 Go 的 handler DTO 为准；改形状时 Go 的 DTO、前端的 zod schema、假后端、`tests/mock-*.test.ts` 一起改（`docs/style/go.md` 第 3 节）。

**为什么。** 重试和刷新只在 `api.ts` 一处做，同一次调用里才能复用幂等键；页面或 query 层再加一层重试，就会出现同一个意图发出两把键、扣两次钱。schema 写严是为了契约漂移在假后端测试里就暴露，而不是上线后页面显示空白。

**乐观更新。** 可撤销的开关和排序先更新界面，失败回退并提示，同时给「撤销」；**动钱的操作不做乐观更新**，等服务器结果。样板是通知偏好开关 `customer/screens/account/queries.ts` 的 `onMutate`；后台的开关现在多数还是等服务器回了再变。重新拉数据时保留旧内容，不换回占位（`design-spec.md` 第 14 节）。

**常见写错。**

- 裸 `fetch` 下载 CSV（会丢 Bearer 和幂等键），用 `api.requestRaw`。
- 自建 `QueryClient`，退出登录时缓存不被清（`frontend-core.md` 最后一条）。
- 为了「兼容」放宽 schema，或为后端恒回的字段写降级分支。

## 6. 操作三档与确认

三档（普通、可撤销、高风险）的口径、长按确认怎么做、两端各自怎么落地，见 `.agents/rules/design-spec.md` 第 7 节与 `design-spec-customer.md`、`design-spec-admin.md` 第 9、10 节。这里只留两条写法：

- 后台没有「操作前再输一次口令」，新代码不要加回来。
- 确认按钮的文字写动作的结果，如「按住删除」，不写笼统的「确定」；原因框选填。

## 7. 显示

数字、时间、金额、容量、地区、空值、状态、截断、列表行和操作列怎么显示，写在 [display.md](display.md)。这里只写和组件写法相关的两条：

- `core/format.ts` 是唯一的格式化出处，页面不自己 `toFixed`、`toLocaleString`、不直接用 `Intl`。守卫：`eslint.config.js` 的 `no-restricted-syntax`。
- 加载、出错、空状态统一经 `ui/QueryView`：首次加载画骨架（`Skeleton`），出错给「读取失败」加「重试」，接口 404 显示「不存在或已删除」，空数据由 `empty` 给「一句现状 + 一句能做什么」（`ui/QueryView.tsx` 的注释）。按钮自己转圈，不用整页遮罩。用户端与后台的首屏空状态都可以配插图（后台用 kit 的 `EmptyArt`），筛选不中、读取失败不配。

表单的报错位置、焦点、按钮见 `design-spec.md` 第 19 节。写操作失败的提示经 `core/error-ref.ts` 的 `failureText`：服务端出错（5xx）时带「排障编号」，业务结论（4xx）不带。

## 8. 可访问性

**约定。**

- 能用原生元素就用（第 2 节）。原生 `<button>`、`<dialog>`、`<time>` 自带的键盘和读屏行为，自己用 div 拼不出来。
- 每个能操作的东西都有名字：`IconButton` 的 `label` 必填；`SearchField` 必须给 `aria-label`（`screens-admin.md`「共用组件」）；用户端 `kit` 的 `Icon` 没有 `label` 时 `aria-hidden`，有就是 `role="img"`（`customer-kit.md` 组件表）。
- 键盘能走完主流程。现成的做法：`FilterTabs` 是 radiogroup 加可移动的 tabindex，`Segmented` 方向键可用，`Select` 是自绘 listbox（方向键、首字母），`admin/kit` 的 `RowList` 整行可点时 Enter / 空格也能触发，`RadioCards` 方向键跳过禁用项。
- 状态不能只靠颜色：一律「圆点或色块 + 文字」（`ui/Status`、`ui/Tag` 都带文字；display.md「状态」）。
- 加载、提示要让读屏知道：`QueryView` 的加载区是 `role="status"`，`Button` 转圈时带 `aria-busy`。
- 动效在 `prefers-reduced-motion: reduce` 下关掉（`customer-kit.md`「令牌对照」末尾）。
- 文字对比度达标：文字色在所有浅底上 ≥ 4.5:1（`frontend-ui-styles.md`）。

**为什么。** 浏览器用例按角色和可见文字选元素（`.agents/rules/frontend-browser-e2e.md`），所以无障碍名称同时也是测试的入口：`<nav aria-label="主导航">` 改了，浏览器用例就找不到导航（`frontend-shells-admin.md`、`frontend-shells-customer.md`）。名字写对了，读屏能用，测试也稳。

**机器怎么守。** CI 把每个 story 在无头 Chromium 里渲染一遍并跑无障碍检查（`npm run test-storybook`），页面的对比度等由 `tests/ui/` 守（`design-spec.md` 第 11 节）。

**常见写错。**

- 导航徽标的数字进了链接的无障碍名称，浏览器用例按精确名点导航就点不到。数字要 `aria-hidden`，含义放 `title`（`frontend-shells-admin.md`「导航徽标」）。
- 整行可点的行里又放按钮，键盘和读屏都分不清点的是哪个（`screens-admin.md` 的 `RowList` 一条）。

## 9. 文案

**约定。**

- 两个入口叫「用户端」「管理后台」；对象的叫法和代码名字的对应见 [术语表](../glossary.md)。用户端有一份禁用词（不出现「客户端」和旧称「门户」等；「订阅」是用户端的正式叫法，不在禁用词里），清单和例外在 `.agents/rules/screens-customer.md`「叫法」，守卫是 `tests/mock-customer-wording.test.ts`。后台页面帮助里不出现旧称「门户」，守卫是 `admin/admin.test.ts`。
- 后台不放页面级说明（「?」帮助已删，12-06），说明放在控件旁或确认框里；字段旁的就地提示照常（`frontend-shells-admin.md`）。
- 确认按钮的文字写动作的结果，如「按住删除」，不写笼统的「确定」。
- 中文和数字、单位之间空一格：「3 分钟」「38 天后到期」「1.80 TB」（`core/format.ts` 的现有输出就是这样）。
- 出错提示写清下一步：去注册、找回密码、联系客服。服务端回的错误文案是给用户看的中性中文（`docs/style/go.md` 第 4 节），前端原样显示，不自己翻译错误码（`admin/actions.ts` 的注释：`ApiError.message` 是可直接展示的中文）。
- 例子、假数据、story 里只用保留地址和保留域名：IPv4 `192.0.2.x`、`198.51.100.x`、`203.0.113.x`，IPv6 `2001:db8::`，域名 `example.com` 一类。仓库是公开的（根 `AGENTS.md`「红线：仓库公开」）。守卫：IP 是 `tests/reserved-addresses.test.ts`，邮箱是 `tests/seed-emails.test.ts`。

**常见写错。** 把店里卖的商品叫成「订阅」，或把用户买下的那份叫成「套餐」：商品叫「套餐」，买下的那份叫「订阅」，订阅地址叫「链接」或「订阅链接」（术语表）。

## 10. 改完怎么验

- 本地检查和要等的 CI 见 verify skill（`.agents/skills/verify/SKILL.md`）；`make frontend-check` 跑 lint、typecheck、vitest 和两次构建。前端依赖里的 Hugeicons Pro 走私有源，orb 里没有令牌时 `npm ci` 会失败，那时以 CI（`panel-frontend.yml`）为准（根 `AGENTS.md`「开发环境」）。
- 页面要看渲染结果：在 Amp 的 orb 里 `amp orb services ensure` 起两个入口的假后端（`.amp/services.yaml`），用 agent-browser 截图。功能通不通用 flow-walk skill，新手看不看得懂用 ux-review skill。截图至少覆盖 375 和 1280 两个宽度、浅色和深色。
- 购买路径的页面文字或结构改了，同改 `tests/browser`（`screens-customer.md`）。

## 本文没写的

- 令牌的取值和组件的样子：看 Storybook（`npm run storybook`）的「设计规范」「显示规范」「新组件」几组，它们直接读 `styles/design-tokens.ts` 和真组件。
- 后台信息架构：侧栏分组、页签、⌘K 的登记在 `admin/modules.ts`，外框布局见 `.agents/rules/frontend-shells-admin.md`，列表页顶上一行见 `design-spec-admin.md` 第 10 节，仪表盘「要处理」见 `admin/tasks.ts`。
