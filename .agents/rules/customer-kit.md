---
globs:
  - "panel/frontend/src/customer/**"
---

# 用户端视觉套件（src/customer/kit）

kit 是用户端旧的一套组件（CSS Modules，照样稿 `panel/frontend/dev/prototype/customer-v5.html` 做的）。还没重做的页面继续用它，页面只从 `src/customer/kit/index.ts` import（`'../../kit'`）；重做的页面换成新的一套（`src/components/ui/`，Tailwind + shadcn），见 `design-spec.md` 第 2、4 节。本文件里讲外观的句子（对应样稿哪个类、用哪个令牌、多宽多高）是现状记录，不是约束。

## 样式规则

设计系统只看 `design-spec.md`（用户端独有的在 `design-spec-customer.md` 第 9 节）。本文件只讲 kit 组件怎么用。

订阅导入页与分销分站（`src/customer/import/`、`src/customer/shop/`）也用 kit（`Btn`、`Hero` 的 `Bar` / `Meta`、`List`），因为单页构建不能带上 `ui/index.ts` 连出的 worker，它们直接引组件文件，不经 `kit/index.ts`。改 kit 组件时这两页跟着变：导入页看界面守卫里 `customer-import-*` 的截图对比，分站不在界面守卫里，要自己截图看。

## 什么时候用 kit、什么时候用 ui/

- 外框（`Shell.tsx`）已经画好：左侧窄导航 / 手机底部标签栏、顶部 Logo、内容列（960，所有页面一样）、页标题 h1、「‹ 返回」、进场动效、页面底色。页面**不要**再包 `.col`、不画 h1、不画 Logo。
  - 标题与返回：`usePageHead(标题, 返回落点)`（`customer/head.tsx`）。
  - 标题行右侧的控件（样稿 `.h-row`，如选购页的「按时间 / 一次性」）：`<PageHeadAside>…</PageHeadAside>`（`customer/head.tsx`，经 createPortal 放进外框的插槽）；不要经 usePageHead 传 ReactNode。
- 按钮：页面一律用 kit 的 `Btn`（能渲染成链接）。`ui/Button` 经角色令牌在用户端里与 `Btn` 同样外观，只在 ui 组件内部出现（`ConfirmModal`、`QueryView` 的重试、`Pager`）或必须用 ui 组件的地方。
- 弹层：kit 的 `Sheet`（= `ui/Modal` + 右上角圆形 ×）。只要「确认 / 取消」两个按钮的简单确认用 `ui/ConfirmModal`。不自己造弹层，不用 `position: fixed` 的 div 冒充。
- 分段控件（样稿 `.seg`）：`ui/Segmented`（radiogroup，方向键可用）。`size="md"` = `.seg`，`size="sm"` = `.me-theme`；角色令牌已把它变成样稿的样子。选项里要带计数（样稿订单页 `.seg em`）就把 label 写成 ReactNode。
- 输入框、下拉、开关、复选：`ui/Input` / `TextArea` / `Select` / `Switch` / `Checkbox`，表单字段 `ui` 的 `Field` 写法照旧。外观由角色令牌定（高 `--h-control`、圆角 `--radius-control`）。
- 提示条：`ui/useToast`（用户端在底部，959 以下自动抬到标签栏上方；后台在顶部正中）。加载、出错、空：`ui/QueryView`、`ui/Skeleton`、`ui/Empty`。
- 状态小标签（样稿 `.st`）：`ui/Tag`。档位名胶囊（样稿 `.chip`）：kit 的 `Chip`。

## 组件一览（样稿类 → 组件）

| 组件 | 样稿 | 用途与要点 |
|---|---|---|
| `Icon({ name, size=20, className, label })` | `svg.i` | Hugeicons 描边 1.7。`name` 是下面的语义名；没有 `label` 时 aria-hidden，有则 `role="img"` |
| `ICONS`、`type IconName` | `#i-*` | 语义名 → Hugeicons 组件的表（`kit/icons.ts`） |
| `Btn({ tone='primary', size='md', grow, full, href?, busy?, … })` | `.btn` `.hot` `.soft` `.danger` `.sm` `.grow` `.full` | tone：primary 实心（默认）、hot 外观同实心（语义：每屏最主要的一个动作，如「添加到 App」「充值」）、soft 白底、danger 红色实心、text 行内文字按钮（主题色字、无底，悬停浅底；`size="sm"` 是小号字，与 `ui/Button` 的 text 同一外观）。给 `href` 渲染 `<a>`，否则 `<button type="button">`；`busy` 时禁用并转圈。高度 md `--h-control`、sm `--h-control-sm` |
| `Hero({ tone='live', pill, pillTone, as, … })` | `.hero` `.hero.off` `.hero.empty` `.pill` `.pill.bad` `.balance` | 主卡（白卡，无渐变无彩边）：我的套餐每份一张（`as="article"`，浏览器测试按 article 找卡片）、钱包余额卡同款。off = 已到期，empty = 没有套餐。**不带外边距**，页面给 |
| `Eyebrow` | `.eyebrow` | 档位名上方的小字（站点名 · 档位） |
| `BigNumber({ value, unit, prefix, size='xl' })` | `.num.big` + `.unit`、`.balance .amt`、`.comm .amt` | 大数字一行。三档都是 56（手机不缩），「¥」与单位 24；`prefix` 是「¥」。size 参数待页面收拢完删掉 |
| `Meta({ size='md' })` | `.meta` | 卡片里的灰字说明，`<b>` 是正文色 600；md 与 sm 都是 14（`--fs-body-sm`），两档一样；页面收拢完再删 sm |
| `Bar({ value, low, label })` | `.bar` `.bar.low` | 进度条，value 0–1；进场从 0 长出、尊重减少动效；给 `label` 才是 progressbar |
| `LinkChip({ label, code, action })` | `.linkchip` | 链接尾号 + 右侧动作（传 `<button>`，自动是主题色 600 文字） |
| `Rows` / `Row(props)` | `.rows` `.row` `.ri` `.ico` `.rt small` `.rv` `.rv.num` `.rv.plus` `chev` `.row.static` | 白底列表卡与行。`href` → 链接行、`onClick` → 按钮行、都不给 → 静态行。`icon` + `iconStyle`（square=`.ri` / round=`.ico` / roundMuted=`.ico.out`）或 `lead`（头像等）；`title`、`sub`、`value` + `valueTone`（text / num / plus 入账 / action 主题色文字）、`end`（分段控件、小按钮）、`chevron`（链接与按钮行默认有） |
| `IconDisc({ name, tone })` | `.ico`、`.hg .ico` | 单独用的圆形图标（brand / muted / solid） |
| `SectionTitle({ aside, as='h2' })` | `h3`、`.h-row` + `h3` | 分区小标题（「这一份」「余额记录」）；`aside` 放右侧动作 |
| `Chip({ tone='soft' })` | `.chip` `.chip.rec` | 档位名小胶囊（菜单头、「我的」资料卡），灰底；solid = 推荐 |
| `Avatar({ name, size='sm', solid })` | `.avatar` `.acct .avatar` `.me-card .avatar` | 首字头像 34 / 48 / 52 |
| `Num({ as })` | `.num` | 加粗、收紧字距的数字（正文字体）：金额、流量、尾号 |
| `Sheet({ open, onClose, title, actions, size=440, dismissible })` | `.sheet` `.sh-card` `.sh-top` `.x` | 弹层，原生 `<dialog>`；遮罩模糊、圆角 `--dialog-radius`、手机（< 640）贴底；`actions` 放 `Btn`，用户端里平分整行 |
| `cx(...)` | | 拼 className |

套件之外、样稿里只有一个页面用的类（`.copies`、`.low-tip`、`.plans`、`.pend`、`.tk`、`.au-*` …）写在各页面自己的 module.css 里；第二个页面也要用时再提进 kit，并改本文件。

## 图标语义名（样稿 i-* → Hugeicons Pro stroke-rounded）

subs Layers01 · plans ShoppingBag01 · wallet Wallet01 · orders Invoice01 · gift Gift · bell Notification01 · chat BubbleChat · help HelpCircle · shield Shield01 · user User · chev ArrowRight01 · moon Moon02 · chart ChartHistogram · swap ArrowDataTransferHorizontal · edit PencilEdit01 · link Link01 · plus PlusSign · card CreditCard · in ArrowDownLeft01 · out ArrowUpRight01 · reset Refresh · renew CalendarAdd01 · search Search01 · key Key01 · desk Computer · phone SmartPhone01 · send Telegram · mail Mail01 · check Tick02 · updown UnfoldMore · logout Logout01 · image Image01 · camera Camera01 · store Store01 · download Download01

- 新图标先在 `kit/icons.ts` 加语义名再用。Pro 图标要授权、仓库公开：只经 npm 包在构建时引入，不把 SVG 路径抄进仓库。

## 令牌对照（样稿变量 → 我们的令牌）

| 样稿 | 令牌 |
|---|---|
| `--bg` | `--bg` |
| `#fff`（底） | `--surface`；白字用 `--on-brand` |
| `--paper-2` / `--paper-3` | `--surface-2` / `--surface-3` |
| `--ink` / `--text-2` / `--text-3` | `--text` / `--text-2` / `--text-2`（最少样式版不分第三级） |
| `--act` | `--brand` |
| `--deep` | `--brand`（最少样式版只有一种绿） |
| `--tint` / `--tint-line` / `--mark` | `--surface-2` / `--border` / `--brand-mark`（只给 Logo 圆点） |
| `--warn` `--warn-bg` / `--danger` `--danger-bg` | `--warn` `--warn-soft` / `--danger` `--danger-soft` |
| `--lift` | `--lift` |
| `--line`（8%）、`--dot`（7%） | `--border`（深色模式下阴影色的 8% 看不见，`--border` 浅色值与它几乎一样） |
| `rgba(var(--sh), a)`（阴影） | `color-mix(in srgb, var(--shade) a×100%, transparent)` |
| `rgba(255,255,255,a)`（半透明白底） | `color-mix(in srgb, var(--surface) a×100%, transparent)` |
| `--tw` / `--serif-zh` / `--sans` | 都用 `--font-ui`（不用展示字体） |
| 按钮 `--btn` / `--btn-border` / `--btn-glow` | 角色令牌 `--button-primary-bg`（纯 `--brand`）/ `--button-primary-border`（透明）/ `--button-primary-shadow`（none） |
| `--hot`、`--bar` | 不用渐变：hot 同实心，进度条纯 `--brand` |
| `body` 点阵底纹 | 不要；角色令牌 `--page-bg` = `--bg`（外框 `.app` 已用） |

- 不写死色值：样稿里写死的 `#fff` 一律 `--surface`，深色模式才成立。
- 动效（rise 进场、进度条）都要在 `prefers-reduced-motion: reduce` 下关掉。

## 角色令牌（ui/ 组件在用户端里的样子）

`ui/` 组件在用户端的样子全由 `styles/roles.css` 的 `[data-density='comfortable']` 块决定（与 `design-tokens.ts` 的 `DENSITY_ROLE_TOKENS` 同源），值看令牌，不在这里抄。改这些键要两个密度块、`ROLE_TOKENS` 一起改，并看两端的截图对比（`design-spec.md` 第 11 节）。
