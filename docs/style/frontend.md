# 前端风格指南

这篇讲面板前端（`panel/frontend`，React + TypeScript + Vite）为什么这么写、怎么写、常见写错的样子。读者是人；AI 读的硬约束在 `panel/frontend/AGENTS.md` 和 `.agents/rules/` 下的前端规则文件，那里只写「不许什么、守卫叫什么」。同一条约定只有一个家：规则文件里已有的硬约束，这里只给链接，不复述。两边说法对不上时以代码为准，并把文档改对。

- 两个入口叫「用户端」和「管理后台」（简称后台），界面和文档里不写旧称「门户」，代码里叫 `customer` 与 `admin`。叫法和代码名字的对应见 [术语表](../glossary.md)。
- 每条约定后面的「出处」是它的家：规则文件、AGENTS.md 的小节、体现它的代码，或「朋友版合并规划」里用户定下的决定（规划第 9、10 节，下文简称「规划」）。
- 标了 **待落地（批次）** 的是已经定了、代码里还没有的东西，由括号里的批次做出来。在它落地之前，新代码照现有写法，不要自己先造一份。批次名的含义：D1 设计令牌与两种密度，D2 Storybook 与基础组件（`HoldButton`、`DangerConfirm`、显示规范的组件和格式化函数），D3 组件合并、交互规则统一和格式化的 lint，IA1 后台信息架构，C2 删除能力，N1 改名，P3 面板核心合入。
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
| `showcase/` | 令牌与组件的验收页（`npm run dev:showcase`），只在开发期存在。**待落地（D2）**：由 Storybook 取代并删除 | `frontend-ui-styles.md` |

目录外还有：开发期假后端 `dev/mock/`（`frontend-mock.md`）、样稿 `dev/prototype/`（后台 `admin-v4.html`、用户端 `customer-v5.html`）、vitest 用例 `tests/`、浏览器用例 `tests/browser/`（`frontend-browser-e2e.md`）、对真实网关的冒烟 `tests/smoke/`（`frontend-smoke.md`）。

**为什么。** core 不碰组件、不持有单例，两个入口才能各建一份互不相通的令牌和查询缓存（`shell/runtime.tsx` 的 `createAppRuntime`），后台的令牌不会被用户端页面拿到。ui 不知道自己在哪个入口，两个入口的差别全部走令牌（第 4 节），组件只写一份。

**页面模块内部怎么分。** schemas（zod）→ queries / api（查询键前缀）→ logic / model（纯函数，配单测）→ 组件；新逻辑放进纯函数层并补测试，组件只负责摆放。出处：`.agents/rules/screens-admin.md`「模块内分层」；例：`admin/screens/nodes/logic.ts`、`customer/screens/subs/logic.ts`。

**一个文件一件事，大了就拆。** `src/` 下的 ts、tsx、css 不超过 500 行，测试、story 与 `dev/` 不超过 800 行。判断标准是能用一句话说清这个文件管什么：页面或页签加它独有的小组件放一个文件，弹窗多于两个就单独成文件，纯函数按主题分文件（同目录已有 `defense/exempt.ts`、`defense/rules.ts` 这样的先例），不是凡纯函数都进 `logic.ts`。拆的时候只搬不改：整块原样剪切，只改 import，同一个提交里不顺手改名或改逻辑，测试跟着按同样的主题拆、断言不动。两处以上要用的提到共用层（无组件的进 `core/`，两端组件进 `ui/`，单端组件进各自的 `kit/`，用户端多页面进 `screens/common/`），只有一处用的放回那一处。守卫：`panel/frontend/tests/layout.test.ts`（行数、命名、`common/` 的摆放，已超的登记在 `tests/layout-pending.json` 只许变少）与 `eslint.config.js` 的 `no-restricted-imports`（依赖方向、页面只经 `kit/index.ts` 引套件）。

**待落地。**

- 页面区块（页头和操作区、筛选条加表格加分页、详情页骨架、表单分区和保存条、空状态、危险操作行）做成共用区块，story 跟着区块放（D2、D3）。区块放哪个目录由 D2 定。
- 后台「一个模块一个目录，不留分发壳」：现在「服务器」「订阅下发」「支付」只是分发壳，页面在别的目录（规划第 9 节「要重做或补全的页面」），由 IA1 和各 U 批对齐。

**常见写错。**

- 用户端页面去 import `admin/` 的东西，或反过来。两边都要用的提到 `core/` 或 `ui/`（`.agents/rules/screens-customer.md`「`common/` 只放…」一条）。
- 在登录前就会加载的文件里经 `ui/index.ts`、`kit/index.ts` 汇总出口 import，把整套组件拉进首屏（`.agents/rules/frontend-shells.md`「首屏分包」）。

## 2. 组件写法

**约定。**

- 只写函数组件。props 类型和组件写在同一个文件里，名字是 `<组件>Props`，需要时和组件一起从 `index.ts` 导出（例：`ui/Button.tsx` 的 `ButtonProps`，`ui/index.ts`）。
- 页面只从 `ui/index.ts` 引基础组件，后台页面另从 `admin/kit/index.ts`、用户端页面另从 `customer/kit/index.ts` 引套件。硬约束和「哪些不导出」见 `.agents/rules/frontend-ui-styles.md`、`screens-admin.md`「kit 组件」、`customer-kit.md`。
- 组件里的纯逻辑（键盘导航、定位、拆分规整）拆到同目录的 `<名字>-logic.ts` 或同名小写文件里，配单测，组件只管摆放和事件。例：`ui/select-logic.ts`（`Select` 的方向键、首字母、定位）、`ui/pager-logic.ts`、`admin/kit/autosave.ts`（`useAutoSave` 的控制器）。
- 能用浏览器原生元素就用：弹窗、抽屉基于 `<dialog>.showModal()`，按钮是 `<button>`，提示条容器是 popover。出处：`.agents/rules/frontend-ui-styles.md`「弹层用浏览器原生能力」。
- 渲染里不读时钟。相对时间、到期天数用 `core/useNow.ts` 的 `useNow`（后台页面经 kit 转出）（eslint 的 react-hooks/purity 会拦 `Date.now()`）。
- 不引入任何 UI 组件库（`.agents/rules/frontend-build.md`「依赖清单」）。唯一例外是 SEO 首页用 Tailwind，只准在首页里（`.agents/rules/design-spec-home.md`「SEO 首页例外」）。

**为什么。** 原生 `<dialog>` 自带焦点圈定、Esc 关闭、顶层渲染，自己用 `position: fixed` 的 div 模拟，这些都要重写一遍，而且总会漏掉一样。纯逻辑拆出来以后，键盘行为能用 vitest 测，不用起浏览器。

**现状和目标的距离。** 用户端页面几乎都用 `customer/kit` 的 `Btn`，`ui/Button` 只在 ui 组件内部出现（`customer-kit.md`「按钮」一条）；页面里直接写 `<button>` 的，后台 20 个文件、用户端 27 个文件（11-30 在 dev 上数的）。规划定的方向是一套组件、两种密度：**待落地（D3）** 合并成一套基础组件，`Btn` 这类重复组件并进 `ui/`，页面不再直接写 `<button>` 拼按钮样式。

**常见写错。**

- 自己造弹层，或者在弹窗上再开弹窗（第 6 节）。
- 图标按钮不给名字。`IconButton` 的 `label` 必填，同时是 `aria-label` 和 `title`（`ui/Button.tsx`）。
- 组件里写入口分支（`if (app === 'admin')`）。差别走角色令牌（第 4 节）。

## 3. 命名

| 东西 | 写法 | 例子与出处 |
| --- | --- | --- |
| 组件文件 | 大驼峰，和组件同名 | `ui/Button.tsx`、`admin/kit/DetailPage.tsx` |
| 样式文件 | 和组件同名加 `.module.css` | `ui/Button.module.css` |
| CSS Modules 类名 | 小驼峰 | `ui/Table.tsx` 里的 `css.sortButtonRight`、`css.hideMobile` |
| 全局类 | 只在 `styles/base.css`：`mono`、`num`、`m-only`、`m-only-inline`；用户端首页片段用 Tailwind 工具类，自写的类统一 `ph-` 前缀，两者都只准在首页里 | `styles/base.css`；`.agents/rules/frontend-build.md`「用户端首页片段」 |
| hook | `use` 开头，文件名同 hook 名 | `ui/usePasswordReveal.ts`、`core/useNow.ts` |
| 其余 `.ts` 文件 | 小写短横线 | `core/error-ref.ts`、`admin/screens/security/access-presets.ts`；整理第 3 批（12-07）已把小驼峰统一改成短横线（如 `guard/behavior-logic.ts`），`tests/layout.test.ts` 守着 |
| 页面模块的纯函数层 | 两端统一：数据层（zod 之外的查询 hook、查询键）叫 `queries.ts`，纯函数层叫 `logic.ts`（整理第 3 批 12-07 落地，旧的 `api.ts`、`model.ts` 已全部改名） | `admin/screens/nodes/logic.ts`、`admin/screens/users/logic.ts` |
| 单测 | 和被测文件同名，`<名字>.test.ts(x)`，和被测文件放一起；跨模块、核对假后端的放 `tests/`，小写短横线 | `ui/select-logic.test.ts`、`ui/Modal.test.tsx`、`tests/mock-admin-nodes.test.ts` |
| 浏览器用例 | `tests/browser/<场景>.spec.ts` | `tests/browser/customer-buy.spec.ts` |
| story | `<组件>.stories.tsx`，和组件放一起 | **待落地（D2）** |
| 查询键 | 数组，第一段是入口（`'admin'` / `'customer'`），第二段是模块 | `['admin', 'palette', 'users', term]`（`admin/entity-search.ts`） |
| zod schema | `<对象>Schema` | `core/api.ts` 的错误信封、`customer/queries.ts` 的 `commissionSchema` |

**常见写错。** 给同一个接口另起一个查询键。用户端同一接口同一查询键，外框和页面经 `select` 取自己的部分（`.agents/rules/screens-customer.md`、`frontend-shells-customer.md`「外框与页面共用同一个查询键」）。

## 4. 样式

**硬约束在规则文件里，这里不复述：** 只用 CSS Modules 和令牌、不写色值、`style` 属性只给真正动态的尺寸、断点只有 960 和 640（写作 `max-width: 959px` / `639px`）、颜色令牌四处同源、字体只用随包自带的文件，见 `.agents/rules/frontend-ui-styles.md`；用户端样稿令牌对照、减少动效见 `customer-kit.md`；不许内联样式和运行时注入 `<style>`（CSP）见 `panel/frontend/AGENTS.md`。

**为什么只用令牌。** 用户端主题只覆盖颜色令牌（`COLOR_TOKENS` 同时是主题的白名单），深色模式也是换一组令牌。页面里写死一个 `#fff`，深色模式和换主题就在那一处失效。字号、间距、圆角不进主题，免得换主题让排版走样。

**为什么断点只有两个。** 外框在 960 以下换成手机布局（后台侧栏变抽屉、用户端换底部标签栏），640 以下再收列（`Table` 的 `hideOnMobile`）。页面再加自己的断点，就会出现外框已经是手机布局、页面还是桌面布局的中间态。登记过的例外只有两种：后台页面可以用 `max-width: 1279px`（侧栏加右侧属性栏放不下时收栏，如工单、风控、IP 情报）；宽表的列隐藏档 `1699` / `1339`（`ui/Table` 的 `hideNarrow` / `hideTight`、优惠码表）要在 `@media` 那一行注明「列隐藏档」。守卫是 `tests/tokens.test.ts` 的 breakpoint 规则。

**样式规则只有一份。** 字号、字重、颜色、间距、框、公共组件怎么用、确认方式写在 `.agents/rules/design-spec.md`（两端共用；各自独有的在 `design-spec-customer.md`、`design-spec-admin.md`，即第 9、10 节，每条带理由），数值只在令牌（`styles/design-tokens.ts`、`tokens.css`、`roles.css`）。这篇不复述。两端的差别只在密度（`<html data-density>`，用户端 `comfortable`、后台 `compact`）。

**字体。** 已定（规划第 1 节）：两个入口统一成 Geist 加系统中文字体。用户端的展示字体已随面板核心删掉（`styles/` 里只剩 Geist 与 Geist Mono）；两端正文的 `--font-ui` 都是 `--font-sans`（D1）。

**图标。** 用 Hugeicons Pro（已定，规划第 1 节第 8 条），只经 npm 包在构建时引入，不把 SVG 路径抄进仓库（`.agents/rules/customer-kit.md`「图标语义名」）。用户端在 `customer/kit/icons.ts` 先登记语义名再用，后台模块图标在 `admin/nav-icons.ts`，ui 自己的几枚在 `ui/icons.tsx`。

**机器怎么守。** 见 `design-spec.md` 第 11 节：源码守卫 `tests/tokens.test.ts`，两端的运行时检查与截图对比在 `tests/ui/`（CI 的 `ui-guard`）。

**常见写错。**

- 把样稿里的 `#fff` 照抄进来。用 `--surface`，白字用 `--on-brand`（`customer-kit.md`「令牌对照」）。
- 为了让一个页面好看去覆盖 `Tag`、`Switch` 这类共用组件的颜色和尺寸（`screens-admin.md`「共用组件」）。
- 动效不处理 `prefers-reduced-motion: reduce`。

## 5. 数据

**硬约束在规则文件里：** 只经 `core/api.ts` 发请求、路径只写相对的 `v1/...`（`panel/frontend/AGENTS.md`）；401、刷新、重试、幂等键、SSE、令牌只在内存（`frontend-core.md`）；zod schema 按 Go 的实际编码写严（`screens-admin.md`、`screens-customer.md`）；假后端照 Go 写（`frontend-mock.md`）。

**怎么写。**

- 读：react-query 的 `useQuery`，响应过 zod schema。要随实时事件刷新就在查询的 `meta.topics` 里声明，不另开连接。
- 写：一次用户意图一把幂等键（`core/intent.ts` 的 `useIntentKey().keyFor(指纹)`），失败交给后台 `admin/actions.ts` 的 `useFailure`（有 `fields` 就标到表单，其余用提示条）；写成功后按查询键前缀整体失效。
- 筛选、选中项、分页、抽屉标签放在地址上（`screens-admin.md`）。
- 接口形状以 Go 的 handler DTO 为准；改形状时 Go 的 DTO、前端的 zod schema、假后端、`tests/mock-*.test.ts` 一起改（`docs/style/go.md` 第 3 节）。

**为什么。** 重试和刷新只在 `api.ts` 一处做，同一次调用里才能复用幂等键；页面或 query 层再加一层重试，就会出现同一个意图发出两把键、扣两次钱。schema 写严是为了契约漂移在假后端测试里就暴露，而不是上线后页面显示空白。

**乐观更新（待落地，D3、IA1）。** 规划「操作流畅度的规则」：可撤销的开关和排序先更新界面，失败回退并提示，同时给「撤销」；**动钱的操作不做乐观更新**，等服务器结果。现在只有 2 个文件用了 `onMutate`。重新拉数据时保留旧内容、不闪白；从详情返回列表，滚动位置和勾选还在；鼠标停在行上或键盘聚焦时预取详情。这些都由 IA1 的列表骨架统一做，页面不要各写一份。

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

- `core/format.ts` 是唯一的格式化出处，页面不自己 `toFixed`、`toLocaleString`。现在 `src/` 里还有 25 处 `toFixed`、22 处 `toLocale*` / `Intl.`（11-30 在 dev 上数的）。**待落地（D3）**：ESLint 规则拦住 `core/format.ts` 以外的直接调用。
- 加载、出错、空状态统一经 `ui/QueryView`：首次加载画骨架（`Skeleton`），出错给「读取失败」加「重试」，接口 404 显示「不存在或已删除」，空数据由 `empty` 给「一句现状 + 一句能做什么」（`ui/QueryView.tsx` 的注释）。按钮自己转圈，不用整页遮罩。用户端与后台的首屏空状态都可以配插图（后台用 kit 的 `EmptyArt`），筛选不中、读取失败不配。

**待落地（D3）**：表单失焦和提交时校验，错误写在字段下面，提交失败回到第一个出错字段；操作失败的提示带上服务端的请求号（`ApiError` 已经解析出 `requestId`，`core/api-error.ts`，但 `QueryView` 和 `useFailure` 现在都没显示它）。

## 8. 可访问性

**约定。**

- 能用原生元素就用（第 2 节）。原生 `<button>`、`<dialog>`、`<time>` 自带的键盘和读屏行为，自己用 div 拼不出来。
- 每个能操作的东西都有名字：`IconButton` 的 `label` 必填；`SearchField` 必须给 `aria-label`（`screens-admin.md`「共用组件」）；用户端 `kit` 的 `Icon` 没有 `label` 时 `aria-hidden`，有就是 `role="img"`（`customer-kit.md` 组件表）。
- 键盘能走完主流程。现成的做法：`FilterTabs` 是 radiogroup 加可移动的 tabindex，`Segmented` 方向键可用，`Select` 是自绘 listbox（方向键、首字母），`admin/kit` 的 `RowList` 整行可点时 Enter / 空格也能触发，`RadioCards` 方向键跳过禁用项。
- 状态不能只靠颜色：一律「圆点或色块 + 文字」（`admin/kit` 的 `StatusDot`、`ui/Tag` 都带文字；display.md「状态」）。
- 加载、提示要让读屏知道：`QueryView` 的加载区是 `role="status"`，`Button` 转圈时带 `aria-busy`。
- 动效在 `prefers-reduced-motion: reduce` 下关掉（`customer-kit.md`「令牌对照」末尾）。
- 文字对比度达标：文字色在所有浅底上 ≥ 4.5:1（`frontend-ui-styles.md`）。

**为什么。** 浏览器用例按角色和可见文字选元素（`.agents/rules/frontend-browser-e2e.md`），所以无障碍名称同时也是测试的入口：`<nav aria-label="主导航">` 改了，浏览器用例就找不到导航（`frontend-shells-admin.md`、`frontend-shells-customer.md`）。名字写对了，读屏能用，测试也稳。

**待落地（D2）。** Storybook 里每个 story 在无头 Chromium 里渲染一遍并跑无障碍检查，检查失败即红（规划「Storybook」的 CI 一条）。

**常见写错。**

- 导航徽标的数字进了链接的无障碍名称，浏览器用例按精确名点导航就点不到。数字要 `aria-hidden`，含义放 `title`（`frontend-shells-admin.md`「导航徽标」）。
- 整行可点的行里又放按钮，键盘和读屏都分不清点的是哪个（`screens-admin.md` 的 `RowList` 一条）。

## 9. 文案

**约定。**

- 两个入口叫「用户端」「管理后台」；对象的叫法和代码名字的对应见 [术语表](../glossary.md)。用户端有一份禁用词（不出现「客户端」和旧称「门户」等；「订阅」是用户端的正式叫法，不在禁用词里），清单和例外在 `.agents/rules/screens-customer.md`「叫法」，守卫是 `tests/mock-customer-wording.test.ts`。后台页面帮助里不出现旧称「门户」，守卫是 `admin/admin.test.ts`。
- 后台不放页面级说明（「?」帮助已删，12-06），说明放在控件旁或确认框里；字段旁的就地提示照常（`frontend-shells-admin.md`）。
- 确认按钮的文字写动作的结果，如「按住删除」（规划「长按确认」），不写笼统的「确定」。
- 中文和数字、单位之间空一格：「3 分钟」「38 天后到期」「1.80 TB」（`core/format.ts` 的现有输出就是这样）。
- 出错提示写清下一步：去注册、找回密码、联系客服（规划「用户端也按这个原则查一遍」）。服务端回的错误文案是给用户看的中性中文（`docs/style/go.md` 第 4 节），前端原样显示，不自己翻译错误码（`admin/actions.ts` 的注释：`ApiError.message` 是可直接展示的中文）。
- 例子、假数据、story 里只用保留地址和保留域名：IPv4 `192.0.2.x`、`198.51.100.x`、`203.0.113.x`，IPv6 `2001:db8::`，域名 `example.com` 一类。仓库是公开的（根 `AGENTS.md`「红线：仓库公开」）。邮箱由 `tests/seed-emails.test.ts` 守着；IP 和域名的同类守卫 **待落地（D2）**。

**常见写错。** 把店里卖的商品叫成「订阅」，或把用户买下的那份叫成「套餐」：商品叫「套餐」，买下的那份叫「订阅」，订阅地址叫「链接」或「订阅链接」（术语表）。

## 10. 改完怎么验

- 本地检查和要等的 CI 见 verify skill（`.agents/skills/verify/SKILL.md`）；`make frontend-check` 跑 lint、typecheck、vitest 和两次构建。前端依赖里的 Hugeicons Pro 走私有源，orb 里没有令牌时 `npm ci` 会失败，那时以 CI（`panel-frontend.yml`）为准（根 `AGENTS.md`「开发环境」）。
- 页面要看渲染结果：在 Amp 的 orb 里 `amp orb services ensure` 起两个入口的假后端（`.amp/services.yaml`），用 agent-browser 截图。功能通不通用 flow-walk skill，新手看不看得懂用 ux-review skill。截图至少覆盖 375 和 1280 两个宽度、浅色和深色（规划「要重做或补全的页面」末尾）。
- 购买路径的页面文字或结构改了，同改 `tests/browser`（`screens-customer.md`）。

## 本文没写的

- 令牌的具体取值和组件的逐个用法：**待落地（D2）** 放进 Storybook 的规范页，文档只讲为什么。在那之前看 `styles/design-tokens.ts` 和规则文件。
- 后台信息架构（侧栏分组、仪表盘待办、统一的列表骨架、命令面板）：由 IA1 定稿后补进来。
