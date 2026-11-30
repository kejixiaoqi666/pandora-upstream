# 前端风格指南

这篇讲面板前端（`panel/frontend`，React + TypeScript + Vite）为什么这么写、怎么写、常见写错的样子。读者是人；AI 读的硬约束在 `panel/frontend/AGENTS.md` 和 `.agents/rules/` 下的前端规则文件，那里只写「不许什么、守卫叫什么」。同一条约定只有一个家：规则文件里已有的硬约束，这里只给链接，不复述。两边说法对不上时以代码为准，并把文档改对。

- 两个入口叫「用户端」和「管理后台」（简称后台），界面和文档里不写「用户端」。代码目录现在还是 `src/customer/`，改名批次 N1 会统一改成 `src/customer/`；本文写目录时用现名。叫法和代码名字的对应见 [术语表](../glossary.md)。
- 每条约定后面的「出处」是它的家：规则文件、AGENTS.md 的小节、体现它的代码，或「朋友版合并规划」里用户定下的决定（规划第 9、10 节，下文简称「规划」）。
- 标了 **待落地（批次）** 的是已经定了、代码里还没有的东西，由括号里的批次做出来。在它落地之前，新代码照现有写法，不要自己先造一份。批次名的含义：D1 设计令牌与两种密度，D2 Storybook 与基础组件（`HoldButton`、`DangerConfirm`、显示规范的组件和格式化函数），D3 组件合并、交互规则统一和格式化的 lint，IA1 后台信息架构，C2 删除能力，N1 改名，P3 面板核心合入。
- 显示规范（地区、数字、时间、金额、空值、状态、列表行）单独写在 [display.md](display.md)。

## 1. 目录结构

**约定。** `panel/frontend/src/` 下按职责分目录，依赖方向是 core → ui → shell → admin / customer，不许反向（`.agents/rules/frontend-core.md` 第一条）。

| 目录 | 放什么 | 规则文件 |
| --- | --- | --- |
| `core/` | 不含组件的底座：请求（`api.ts`）、令牌、幂等键（`intent.ts`）、查询与实时失效（`query.ts`、`sse.ts`）、路由、格式化（`format.ts`）、首帧脚本 `theme-boot.js` | `frontend-core.md` |
| `ui/` | 两个入口共用的基础组件，页面只从 `ui/index.ts` 引 | `frontend-ui-styles.md` |
| `shell/` | 两个入口共用的外框底座：`runtime.tsx`（`createAppRuntime`）、登录状态、分包加载 | `frontend-core.md` |
| `admin/` | 后台入口：外框文件在顶层，页面在 `screens/<模块>/`，后台专用组件在 `kit/` | `frontend-shells.md`、`screens-admin.md`、`screens-admin-<区>.md` |
| `customer/` | 用户端入口：外框文件在顶层，页面在 `screens/<页面>/`，多个页面共用的在 `screens/common/`，视觉套件在 `kit/`。N1 后改名 `src/customer/` | `frontend-shells.md`、`customer-kit.md`、`screens-customer*.md` |
| `styles/` | 令牌（`tokens.css`、`roles.css`、`design-tokens.ts`）、字体、全局基础样式 | `frontend-ui-styles.md` |
| `showcase/` | 令牌与组件的验收页（`npm run dev:showcase`），只在开发期存在。**待落地（D2）**：由 Storybook 取代并删除 | `frontend-ui-styles.md` |

目录外还有：开发期假后端 `dev/mock/`（`frontend-mock.md`）、样稿 `dev/prototype/`（后台 `admin-v4.html`、用户端 `customer-v5.html`）、vitest 用例 `tests/`、浏览器用例 `tests/browser/`（`frontend-browser-e2e.md`）、对真实网关的冒烟 `tests/smoke/`（`frontend-smoke.md`）。

**为什么。** core 不碰组件、不持有单例，两个入口才能各建一份互不相通的令牌和查询缓存（`shell/runtime.tsx` 的 `createAppRuntime`），后台的令牌不会被用户端页面拿到。ui 不知道自己在哪个入口，两个入口的差别全部走令牌（第 4 节），组件只写一份。

**页面模块内部怎么分。** schemas（zod）→ queries / api（查询键前缀）→ logic / model（纯函数，配单测）→ 组件；新逻辑放进纯函数层并补测试，组件只负责摆放。出处：`.agents/rules/screens-admin.md`「模块内分层」；例：`admin/screens/nodes/logic.ts`、`customer/screens/subs/model.ts`。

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
- 组件里的纯逻辑（键盘导航、定位、拆分规整）拆到同目录的 `<名字>-logic.ts` 或同名小写文件里，配单测，组件只管摆放和事件。例：`ui/select-logic.ts`（`Select` 的方向键、首字母、定位）、`admin/kit/tag-input.ts`。
- 能用浏览器原生元素就用：弹窗、抽屉基于 `<dialog>.showModal()`，按钮是 `<button>`，提示条容器是 popover。出处：`.agents/rules/frontend-ui-styles.md`「弹层用浏览器原生能力」。
- 渲染里不读时钟。相对时间、到期天数用 `admin/kit/useNow.ts` 的 `useNow`（eslint 的 react-hooks/purity 会拦 `Date.now()`）。
- 不引入任何 UI 组件库（`panel/frontend/AGENTS.md`「依赖」）。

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
| 全局类 | 只在 `styles/base.css`：`mono`、`num`、`m-only`、`m-only-inline`；用户端首页片段的类统一 `ph-` 前缀 | `styles/base.css`；`panel/frontend/AGENTS.md`（首页片段） |
| hook | `use` 开头，文件名同 hook 名 | `ui/usePasswordReveal.ts`、`admin/kit/useNow.ts` |
| 页面模块的纯函数层 | `logic.ts` 或 `model.ts` | `admin/screens/nodes/logic.ts`、`admin/screens/users/model.ts` |
| 单测 | 小写短横线，`<名字>.test.ts(x)`，和被测文件放一起；跨模块、核对假后端的放 `tests/` | `ui/select-logic.test.ts`、`tests/mock-admin-nodes.test.ts`。现有的 `ui/Modal.test.tsx` 是例外，不必改 |
| 浏览器用例 | `tests/browser/<场景>.spec.ts` | `tests/browser/customer-buy.spec.ts` |
| story | `<组件>.stories.tsx`，和组件放一起 | **待落地（D2）** |
| 查询键 | 数组，第一段是入口（`'admin'` / `'customer'`），第二段是模块 | `['admin', 'palette', 'users', term]`（`admin/entity-search.ts`） |
| zod schema | `<对象>Schema` | `core/api.ts` 的错误信封、`customer/queries.ts` 的 `commissionSchema` |

**常见写错。** 给同一个接口另起一个查询键。用户端同一接口同一查询键，外框和页面经 `select` 取自己的部分（`.agents/rules/screens-customer.md`、`frontend-shells.md`「外框与页面共用同一个查询键」）。

## 4. 样式

**硬约束在规则文件里，这里不复述：** 只用 CSS Modules 和令牌、不写色值、`style` 属性只给真正动态的尺寸、断点只有 960 和 640（写作 `max-width: 959px` / `639px`）、颜色令牌四处同源、字体只用随包自带的文件，见 `.agents/rules/frontend-ui-styles.md`；用户端样稿令牌对照、减少动效见 `customer-kit.md`；不许内联样式和运行时注入 `<style>`（CSP）见 `panel/frontend/AGENTS.md`。

**为什么只用令牌。** 用户端主题只覆盖颜色令牌（`COLOR_TOKENS` 同时是主题的白名单），深色模式也是换一组令牌。页面里写死一个 `#fff`，深色模式和换主题就在那一处失效。字号、间距、圆角不进主题，免得换主题让排版走样。

**为什么断点只有两个。** 外框在 960 以下换成手机布局（后台侧栏变抽屉、用户端换底部标签栏），640 以下再收列（`Table` 的 `hideOnMobile`）。页面再加自己的断点，就会出现外框已经是手机布局、页面还是桌面布局的中间态。现有 3 处不合规的写法（`admin/screens/marketing/Gifts.module.css` 与 `marketing.module.css` 的 `max-width: 640px`、`admin/screens/security/security.module.css` 的 `min-width: 640px`），由 D3 改掉。

**两种密度（待落地，D1）。** 规划定的方向：一套设计规范、一套组件，用户端宽松、后台紧凑，用两种密度的令牌实现。

- 现在两个入口的差别按 `<html data-app>` 切换（`styles/roles.css` 的角色令牌）。D1 把这根轴换成密度：`<html data-density="comfortable">`（用户端）和 `"compact"`（后台），由 `core/theme-boot.js` 按入口写上。
- 密度只管尺寸和疏密：控件高度、正文字号、间距刻度、表格行高、卡片内边距、插图和动效的开关。颜色、字体、圆角、图标不随密度变。
- 规划给的初值（正文 16 / 14、控件 44 / 32、表格行 56 / 40、卡片内边距 24 / 16）在 D1 里对着样稿定稿，定稿前不要照着写死。
- 字号收成一条刻度、圆角收成一条刻度。现在全站样式里写死 px 的字号有 717 处（11-30 在 dev 上数的）。

**颜色。**

- 现状：后台没有品牌色，`--brand` 在后台是墨色（`.agents/rules/screens-admin.md`「颜色」，`frontend-ui-styles.md` 的后台覆盖）。
- 已定（规划第 1 节，11-30）：后台主色跟站点的品牌色，只用在主按钮和选中态，其余保持中性色。**待落地（D1）**：删掉 `roles.css` 里后台那 37 个键的颜色覆盖。落地之前新代码照现有规则写（要墨色写 `--text` 或 `--accent`，要蓝写 `--info`）。

**字体。** 已定（规划第 1 节）：两个入口统一成 Geist 加系统中文字体，删掉用户端的展示字体。现状是后台正文用 Geist，用户端正文用系统字体栈、数字和档位名另有展示字体（`styles/display-fonts.css`）。**待落地（P3 第 8 步或 D1）**。

**图标。** 用 Hugeicons Pro（已定，规划第 1 节第 8 条），只经 npm 包在构建时引入，不把 SVG 路径抄进仓库（`.agents/rules/customer-kit.md`「图标语义名」）。用户端在 `customer/kit/icons.ts` 先登记语义名再用，后台模块图标在 `admin/nav-icons.ts`，ui 自己的几枚在 `ui/icons.tsx`。

**机器怎么守。** 现在只有 `tests/tokens.test.ts` 的 "ui/%s only references declared custom properties"，只管 `ui/*.module.css`。**待落地（D3）**：加 stylelint，禁止 `src/` 里（`styles/` 除外）写色值和 px 字号。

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

## 6. 操作三档

**约定（规划第 9 节「交互规则统一」，已定）。** 每个写操作先归到三档之一，再选组件：

| 档 | 例子 | 怎么做 | 用什么 |
| --- | --- | --- | --- |
| 普通 | 保存表单、新建、改名 | 直接执行；按钮自己转圈；成功给提示条 | `Button` 的 `busy`、`useToast` |
| 可撤销 | 隐藏或显示节点、停售、撤回公告、排序 | 直接执行，执行后提示条带「撤销」 | `useToast`。**待落地（D3）**：现在的提示条只有文字和颜色（`ui/Toast.tsx` 的 `ToastTone` 只有 `ok` / `danger`，2.6 秒消失），没有动作按钮 |
| 不可撤销 | 删除节点、服务器、套餐；注销、彻底删除用户；重置别人的两步验证；吊销节点身份；终止订阅；作废礼品卡；用户端分销中心的销毁订阅 | 危险确认弹窗，长按 1.2 秒确认 | **待落地（D2）**：`HoldButton`、`DangerConfirm` |

**为什么分三档。** 原版的问题是确认叠得太多：重认证、必填原因、确认框三道叠在日常操作上（规划第 4 节第 1 条）。可撤销的操作给「撤销」比事前确认更快也更安全；长按只给不可撤销的操作用，用多了人会麻木。

**删除的流程（待落地，D2 组件、C2 预检接口）。** 点「删除」→ 弹窗调预检接口，显示对象名和会发生什么、会保留什么、预检返回的风险（没有就不显示）、可选的原因框 → 按住确认按钮到进度走完 → 按钮转圈、弹窗不能关 → 成功关闭并提示，失败把错误留在弹窗里。按钮文字写结果，如「按住删除」。按钮不因为「现在不能删」而置灰不解释，点了告诉他为什么、可以怎么办（规划第 5 节「删除的统一做法」）。

**长按的可访问性（待落地，D2，规划「长按确认」）。**

- 键盘：弹窗打开时焦点在「取消」；Tab 到确认按钮后按住空格或回车同样计时，松开取消，系统的按键连发不算多次；Esc 关闭。
- 辅助技术发出的点击没有「按住」：改成两次点击，第一次按钮变成「再点一次确认删除」并读出来，第二次才执行。按钮带说明「按住 1.2 秒确认」。
- 系统开了减少动态效果时，进度不做填充动画，改成分段显示。
- 手机上按钮不矮于 44px，按住时不触发文字选中和系统长按菜单，手指滑出按钮算松开。

**后台没有重认证（已定，规划第 1 节）。** 新代码不要接 reauth，也不要加回来。现有的 `admin/ReauthDialog.tsx`、`admin/reauth.ts` 和规则文件里的 reauth 段落由 P3 第 1 步和 P5 删除。

**原因框。** 确认弹窗里的原因是可以不填的（规划第 1 节第 5 条的默认：后台写操作的原因改成选填），审计照记操作人和对象。

**现状。** 现在不分档：`ui/Modal.tsx` 的 `ConfirmModal`（`tone` 只有 `primary` / `danger`）在 34 个页面文件里用着，危险和不危险的都是点一下；后台详情页的危险操作行是 `admin/kit` 的 `DangerRow`。D2 的组件落地后，各 U 批逐个把 `ConfirmModal` 归到三档里。

**弹窗和抽屉（待落地，D3、IA1，规划「操作流畅度的规则」）。**

- 弹窗只用于两种情况：要用户做决定，或者不可撤销的确认。弹窗上不再开弹窗。
- 编辑用抽屉（`ui/Drawer`），列表留在背后；保存后不跳走，改过的那一行高亮一下。
- 能在列表行上做的不进详情：开关、改名、排序、行末菜单。

## 7. 显示

数字、时间、金额、容量、地区、空值、状态、截断、列表行和操作列怎么显示，写在 [display.md](display.md)。这里只写和组件写法相关的两条：

- `core/format.ts` 是唯一的格式化出处，页面不自己 `toFixed`、`toLocaleString`。现在 `src/` 里还有 25 处 `toFixed`、22 处 `toLocale*` / `Intl.`（11-30 在 dev 上数的）。**待落地（D3）**：ESLint 规则拦住 `core/format.ts` 以外的直接调用。
- 加载、出错、空状态统一经 `ui/QueryView`：首次加载画骨架（`Skeleton`），出错给「读取失败」加「重试」，接口 404 显示「不存在或已删除」，空数据由 `empty` 给「一句现状 + 一句能做什么」（`ui/QueryView.tsx` 的注释）。按钮自己转圈，不用整页遮罩。用户端的空状态可以配插图，后台只有文字（规划「交互规则统一」）。

**待落地（D3）**：表单失焦和提交时校验，错误写在字段下面，提交失败回到第一个出错字段；操作失败的提示带上服务端的请求号（`ApiError` 已经解析出 `requestId`，`core/api.ts`，但 `QueryView` 和 `useFailure` 现在都没显示它）。

## 8. 可访问性

**约定。**

- 能用原生元素就用（第 2 节）。原生 `<button>`、`<dialog>`、`<time>` 自带的键盘和读屏行为，自己用 div 拼不出来。
- 每个能操作的东西都有名字：`IconButton` 的 `label` 必填；`SearchField` 必须给 `aria-label`（`screens-admin.md`「共用组件」）；用户端 `kit` 的 `Icon` 没有 `label` 时 `aria-hidden`，有就是 `role="img"`（`customer-kit.md` 组件表）。
- 键盘能走完主流程。现成的做法：`FilterTabs` 是 radiogroup 加可移动的 tabindex，`Segmented` 方向键可用，`Select` 是自绘 listbox（方向键、首字母），`admin/kit` 的 `RowList` 整行可点时 Enter / 空格也能触发，`RadioCards` 方向键跳过禁用项。
- 状态不能只靠颜色：一律「圆点或色块 + 文字」（`admin/kit` 的 `StatusDot`、`ui/Tag` 都带文字；display.md「状态」）。
- 加载、提示要让读屏知道：`QueryView` 的加载区是 `role="status"`，`Button` 转圈时带 `aria-busy`。
- 动效在 `prefers-reduced-motion: reduce` 下关掉（`customer-kit.md`「令牌对照」末尾）。
- 文字对比度达标：后台 `--text-3` 的取值就是按「对比度够正文小字」选的（`frontend-ui-styles.md`）。

**为什么。** 浏览器用例按角色和可见文字选元素（`.agents/rules/frontend-browser-e2e.md`），所以无障碍名称同时也是测试的入口：`<nav aria-label="主导航">` 改了，浏览器用例就找不到导航（`frontend-shells.md`）。名字写对了，读屏能用，测试也稳。

**待落地（D2）。** Storybook 里每个 story 在无头 Chromium 里渲染一遍并跑无障碍检查，检查失败即红（规划「Storybook」的 CI 一条）。

**常见写错。**

- 导航徽标的数字进了链接的无障碍名称，浏览器用例按精确名点导航就点不到。数字要 `aria-hidden`，含义放 `title`（`frontend-shells.md`「导航徽标」）。
- 整行可点的行里又放按钮，键盘和读屏都分不清点的是哪个（`screens-admin.md` 的 `RowList` 一条）。

## 9. 文案

**约定。**

- 两个入口叫「用户端」「管理后台」；对象的叫法和代码名字的对应见 [术语表](../glossary.md)。用户端有一份禁用词（不出现「订阅」「客户端」「用户端」等），清单和例外在 `.agents/rules/screens-customer.md`「叫法」，守卫是 `tests/mock-customer-wording.test.ts`。后台页面帮助里不出现「用户端」，守卫是 `admin/admin.test.ts`。
- 后台的页面级说明只放页头的「?」帮助（`admin/page-help.ts` 的 `PAGE_HELP`），不写在页面里；字段旁的就地提示不受此限（`frontend-shells.md`）。
- 确认按钮的文字写动作的结果，如「按住删除」（规划「长按确认」），不写笼统的「确定」。
- 中文和数字、单位之间空一格：「3 分钟」「38 天后到期」「1.80 TB」（`core/format.ts` 的现有输出就是这样）。
- 出错提示写清下一步：去注册、找回密码、联系客服（规划「用户端也按这个原则查一遍」）。服务端回的错误文案是给用户看的中性中文（`docs/style/go.md` 第 4 节），前端原样显示，不自己翻译错误码（`admin/actions.ts` 的注释：`ApiError.message` 是可直接展示的中文）。
- 例子、假数据、story 里只用保留地址和保留域名：IPv4 `192.0.2.x`、`198.51.100.x`、`203.0.113.x`，IPv6 `2001:db8::`，域名 `example.com` 一类。仓库是公开的（根 `AGENTS.md`「红线：仓库公开」）。邮箱由 `tests/seed-emails.test.ts` 守着；IP 和域名的同类守卫 **待落地（D2）**。

**常见写错。** 在用户端写「订阅」：用户端说「套餐」「一份」，订阅地址叫「链接」（术语表）。

## 10. 改完怎么验

- 本地检查和要等的 CI 见 verify skill（`.agents/skills/verify/SKILL.md`）；`make frontend-check` 跑 lint、typecheck、vitest 和两次构建。前端依赖里的 Hugeicons Pro 走私有源，orb 里没有令牌时 `npm ci` 会失败，那时以 CI（`panel-frontend.yml`）为准（根 `AGENTS.md`「开发环境」）。
- 页面要看渲染结果：在 Amp 的 orb 里 `amp orb services ensure` 起两个入口的假后端（`.amp/services.yaml`），用 agent-browser 截图。功能通不通用 flow-walk skill，新手看不看得懂用 ux-review skill。截图至少覆盖 375 和 1280 两个宽度、浅色和深色（规划「要重做或补全的页面」末尾）。
- 购买路径的页面文字或结构改了，同改 `tests/browser`（`screens-customer.md`）。

## 本文没写的

- 令牌的具体取值和组件的逐个用法：**待落地（D2）** 放进 Storybook 的规范页，文档只讲为什么。在那之前看 `styles/design-tokens.ts` 和规则文件。
- 后台信息架构（侧栏分组、仪表盘待办、统一的列表骨架、命令面板）：由 IA1 定稿后补进来。
