---
globs:
  - "panel/frontend/src/customer/**"
---

# 用户端视觉套件（src/customer/kit）

用户端 10-16 起按样稿 `panel/frontend/dev/prototype/customer-v5.html`（森林绿）换了外观。12-05 起样稿只当结构参考：它的字号（12.5、13.5、14.5…）与圆角不在令牌刻度上，
数值一律以令牌为准，规则以下面「用户端规范」为准。能用套件的一律用套件，页面自己的 `*.module.css` 只写本页独有的布局与间距。页面只从 `src/customer/kit/index.ts` import（`'../../kit'`）。

## 用户端规范 · 最少样式版（12-05，xiaobai 确认）

规范文档：https://ampcode.com/artifacts/ui-9c019640-3172-45b7-a29d-b9dcfbbb3faf（与本节同源，令牌表以本节为准）。

- **维护顺序：先改文档，再改令牌，最后改页面。** 任何样式变化（加一级字号、换一种颜色用法、加一种按钮）先改规范文档与本节，写清它表达什么；再改 `styles/tokens.css`、`styles/roles.css`、`styles/design-tokens.ts` 与守卫测试的允许清单；页面只引用令牌。守卫的允许清单与本节的令牌表必须一致。
- 字号只有 3 级 + 1 个大数字：`--fs-h1` 24 页标题、档位名、大数字的「¥」与单位；`--fs-body` 16 正文、列表行、按钮、分区标题、卡片标题（加粗区分）、弹窗标题；`--fs-body-sm` 14 说明、时间、组头、标签、字段名；大数字只有 `56px` 一档（手机不缩），行尾注「展示尺寸」；新写的大数字用 `BigNumber`，钱包、邀请返利页里自写的 56 待换成 `BigNumber`。不用 `--fs-display`、`--fs-h2`、`--fs-h3`、`--fs-caption`、`--fs-micro` 与其他 px 字号（36 → 56 或 24；20、18 → 16 加粗；13、12 → 14）。
- 字重 2 种：`--fw-regular`、`--fw-semibold`（按钮经 `--button-strong-weight`）。不写数字字重（500 → 常规；700、900 → 加粗）。`<b>` / `<strong>` 经角色令牌 `--strong-weight` 是 600，不是浏览器缺省的 700。选中的页签不靠字重区分：`--text` 加下划线、常规字重（角色令牌 `--tab-on-weight`）。
- 文字 2 级灰：`--text` 正文与数字、`--text-2` 说明。不用 `--text-3`。
- 绿色只有一种用法：能点的，含控件的选中态与焦点圈（`--brand` / `--link`，悬停 `--brand-hover`，实心按钮上的字 `--on-brand`）。不用 `--brand-ink`、`--brand-deep`、`--brand-soft`、`--brand-tint`、`--brand-line`：浅绿底换 `--surface-2`，绿线换 `--border`。`--brand-mark` 只给 `SiteBrand` 的 Logo 圆点。不能点的一律不用绿：数据条（流量条、统计柱、`Bar`）填充 `--text-2`、底 `--surface-3`，不够用了换 `--warn`；图标块与头像（`IconDisc`、`Row` 图标、`Avatar`）用 `--text`，弱化的（已取消）用 `--text-2`；入账金额靠「+」号，用 `--text`。
- 状态色 2 种：`--warn*`（要你处理）、`--danger*`（失败、不可撤销）。不用 `--ok*`、`--info*`；「已支付」「在用」「推荐」只写文字，`ui/Tag` 的 tone 只用 warn / danger / neutral。
- 面与线：`--bg`、`--surface`、`--surface-2`、`--surface-3`、`--border`、`--lift`、`--shade`。不写 `gradient`、不写色值（第三方支付品牌色行尾注「固定色」）。
- 按钮 3 种样子：实心（`primary`；`hot` 外观与实心相同，只留作「每屏最主要的动作」的语义，每屏最多一个）、白底 `soft`、`--link` 色文字按钮；`danger` 是红色实心，只给不可撤销。一排最多两种分量。页面不自己画按钮。
- 卡片只有白卡一种：主卡（`Hero`）也是白卡，无渐变、无彩色边；档位名（`Sticker`）是加粗标题，不是贴纸。页面底是纯 `--bg`，无点阵底纹。
- 分层少用框：只有一组同类行（`Rows`）、每页一张主卡（`Hero`）、整块可点的卡才用白底框；分区之间靠 `--space-32` 空白加 `SectionTitle`（16、加粗、`--text`），按月分组用 `GroupHeader`（14、`--text-2`）；说明文字不加底不加框；卡片里不套卡片；待支付、重要公告这类要处理的事放角落的堆叠提醒卡，页面里不加横条。
- 同一件事一屏只说一遍；页面看得出来的事不再用文字重复。每个元素过两问：一眼能看懂吗？去掉行不行？
- 还没收的（12-05）：页面里自画的数据条与统计柱（我的套餐用量周图、分销中心柱图）由页面线程换成 `--text-2`。
- 守卫：`tests/tokens.test.ts` 的 "customer/%s follows the minimal style spec"（外框、登录页、kit、`screens/common` 与已收拢的页面目录，登记在 `customerStyled`）；页面收拢完把目录加进去。

## 什么时候用 kit、什么时候用 ui/

- 外框（`Shell.tsx`）已经画好：左侧窄导航 / 手机底部标签栏、顶部 Logo、内容列（720，`pages.ts` 的 `WIDE_PAGES` 是 1040）、页标题 h1、「‹ 返回」、进场动效、页面底色。页面**不要**再包 `.col`、不画 h1、不画 Logo。
  - 标题与返回：`usePageHead(标题, 返回落点)`（`customer/head.tsx`）。
  - 标题行右侧的控件（样稿 `.h-row`，如选购页的「按时间 / 一次性」）：`<PageHeadAside>…</PageHeadAside>`（`customer/head.tsx`，经 createPortal 放进外框的插槽）；不要经 usePageHead 传 ReactNode。
- 按钮：页面一律用 kit 的 `Btn`（能渲染成链接）。`ui/Button` 经角色令牌在用户端里与 `Btn` 同样外观，只在 ui 组件内部出现（`ConfirmModal`、`QueryView` 的重试、`Pager`）或必须用 ui 组件的地方。
- 弹层：kit 的 `Sheet`（= `ui/Modal` + 右上角圆形 ×）。只要「确认 / 取消」两个按钮的简单确认用 `ui/ConfirmModal`。不自己造弹层，不用 `position: fixed` 的 div 冒充。
- 分段控件（样稿 `.seg`）：`ui/Segmented`（radiogroup，方向键可用）。`size="md"` = `.seg`，`size="sm"` = `.me-theme`；角色令牌已把它变成样稿的样子。选项里要带计数（样稿订单页 `.seg em`）就把 label 写成 ReactNode。
- 输入框、下拉、开关、复选：`ui/Input` / `TextArea` / `Select` / `Switch` / `Checkbox`，表单字段 `ui` 的 `Field` 写法照旧。用户端里输入框 50 高、圆角 `--radius-control`（10）、页面底色（角色令牌）。
- 底部提示：`ui/useToast`（959 以下自动抬到标签栏上方）。加载、出错、空：`ui/QueryView`、`ui/Skeleton`、`ui/Empty`。
- 状态小标签（样稿 `.st`）：`ui/Tag`，用户端只用 warn / danger / neutral（见上面的规范）。档位名胶囊（样稿 `.chip`）：kit 的 `Chip`。

## 组件一览（样稿类 → 组件）

| 组件 | 样稿 | 用途与要点 |
|---|---|---|
| `Icon({ name, size=20, className, label })` | `svg.i` | Hugeicons 描边 1.7。`name` 是下面的语义名；没有 `label` 时 aria-hidden，有则 `role="img"` |
| `ICONS`、`type IconName` | `#i-*` | 语义名 → Hugeicons 组件的表（`kit/icons.ts`） |
| `Btn({ tone='primary', size='md', grow, full, href?, busy?, … })` | `.btn` `.hot` `.soft` `.danger` `.sm` `.grow` `.full` | tone：primary 实心（默认）、hot 外观同实心（语义：每屏最主要的一个动作，如「添加到 App」「充值」）、soft 白底、danger 红色实心。给 `href` 渲染 `<a>`，否则 `<button type="button">`；`busy` 时禁用并转圈。md 50 高、sm 38 高 |
| `Hero({ tone='live', pill, pillTone, as, … })` | `.hero` `.hero.off` `.hero.empty` `.pill` `.pill.bad` `.balance` | 主卡（白卡，无渐变无彩边）：我的套餐每份一张（`as="article"`，浏览器测试按 article 找卡片）、钱包余额卡同款。off = 已到期，empty = 没有套餐。**不带外边距**，页面给 |
| `Eyebrow` | `.eyebrow` | 档位名上方的小字（站点名 · 档位） |
| `Sticker({ as='div', size='lg' })` | `.tag` | 档位名，加粗标题：lg 24（`--fs-h1`）、md 16（`--fs-body`）。要能被读屏当标题时 `as="h2"` |
| `BigNumber({ value, unit, prefix, size='xl' })` | `.num.big` + `.unit`、`.balance .amt`、`.comm .amt` | 大数字一行。三档都是 56（手机不缩），「¥」与单位 24；`prefix` 是「¥」。size 参数待页面收拢完删掉 |
| `Meta({ size='md' })` | `.meta` | 卡片里的灰字说明，`<b>` 是正文色 600；md 与 sm 12-05 起都是 14（`--fs-body-sm`），两档一样；页面收拢完再删 sm |
| `Bar({ value, low, label })` | `.bar` `.bar.low` | 进度条，value 0–1；进场从 0 长出、尊重减少动效；给 `label` 才是 progressbar |
| `LinkChip({ label, code, action })` | `.linkchip` | 链接尾号 + 右侧动作（传 `<button>`，自动是主题色 600 文字） |
| `Rows` / `Row(props)` | `.rows` `.row` `.ri` `.ico` `.rt small` `.rv` `.rv.num` `.rv.plus` `chev` `.row.static` | 白底列表卡与行。`href` → 链接行、`onClick` → 按钮行、都不给 → 静态行。`icon` + `iconStyle`（square=`.ri` / round=`.ico` / roundMuted=`.ico.out`）或 `lead`（头像等）；`title`、`sub`、`value` + `valueTone`（text / num / plus 入账 / action 主题色文字）、`end`（分段控件、小按钮）、`chevron`（链接与按钮行默认有） |
| `IconDisc({ name, tone })` | `.ico`、`.hg .ico` | 单独用的圆形图标（brand / muted / solid） |
| `SectionTitle({ aside, as='h2' })` | `h3`、`.h-row` + `h3` | 分区小标题（「这一份」「余额记录」）；`aside` 放右侧动作 |
| `GroupHeader({ aside })` | `.group-h` | 按月分组的组头 |
| `Note({ tag, tagTone, sub, go, href?/onClick? })` | `.note` `.k.warn` `.k.danger` `.go` | 横条提醒（待删，见上面「页面里不加横条」）（待支付、重要公告）；手机上隐藏 sub |
| `Chip({ tone='soft' })` | `.chip` `.chip.rec` | 档位名小胶囊（菜单头、「我的」资料卡），灰底；solid = 推荐 |
| `Avatar({ name, size='sm', solid })` | `.avatar` `.acct .avatar` `.me-card .avatar` | 首字头像 34 / 48 / 52 |
| `Num({ as })` | `.num` | 加粗、收紧字距的数字（正文字体）：金额、流量、尾号 |
| `Sheet({ open, onClose, title, actions, size=440, dismissible })` | `.sheet` `.sh-card` `.sh-top` `.x` | 弹层，原生 `<dialog>`；遮罩模糊、圆角 26、手机（< 640）贴底；`actions` 放 `Btn`，用户端里平分整行 |
| `cx(...)` | | 拼 className |

套件之外、样稿里只有一个页面用的类（`.copies`、`.low-tip`、`.plans`、`.pend`、`.tk`、`.au-*` …）写在各页面自己的 module.css 里；第二个页面也要用时再提进 kit，并改本文件。

## 图标语义名（样稿 i-* → Hugeicons Pro stroke-rounded）

subs Layers01 · plans ShoppingBag01 · wallet Wallet01 · orders Invoice01 · gift Gift · bell Notification01 · chat BubbleChat · help HelpCircle ·
shield Shield01 · user User · chev ArrowRight01 · moon Moon02 · chart ChartHistogram · swap ArrowDataTransferHorizontal · edit PencilEdit01 ·
link Link01 · plus PlusSign · card CreditCard · in ArrowDownLeft01 · out ArrowUpRight01 · reset Refresh · renew CalendarAdd01 · search Search01 ·
key Key01 · desk Computer · phone SmartPhone01 · send Telegram · mail Mail01 · check Tick02 · updown UnfoldMore · logout Logout01 · image Image01 · camera Camera01 · store Store01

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
| `--tw` / `--serif-zh` / `--sans` | 都用 `--font-ui`（展示字体已删） |
| 按钮 `--btn` / `--btn-border` / `--btn-glow` | 角色令牌 `--button-primary-bg`（纯 `--brand`）/ `--button-primary-border`（透明）/ `--button-primary-shadow`（none） |
| `--hot`、`--bar` | 不用渐变：hot 同实心，进度条纯 `--brand` |
| `body` 点阵底纹 | 不要；角色令牌 `--page-bg` = `--bg`（外框 `.app` 已用） |

- 不写死色值：样稿里写死的 `#fff` 一律 `--surface`，深色模式才成立。样稿的语义绿 `#e4f1e8 / #23603c`（已支付、成功）不再上色，只写文字。
- 断点只有 `max-width: 959px`（手机细节都写在这里）与 `639px`。
- 动效（rise 进场、进度条）都要在 `prefers-reduced-motion: reduce` 下关掉。

## 角色令牌（ui/ 组件在用户端里的样子）

`styles/roles.css` 的 `[data-density='comfortable']` 块与 `design-tokens.ts` 的 `DENSITY_ROLE_TOKENS` 同源：控件 50 / 38 高、按钮 `--button-*`（纯 `--brand` 底、无描边无投影、悬停换 `--brand-hover`、按下位移）、
输入框 `--control-border-color` 与 `--control-bg`、弹窗 `--dialog-*`（圆角 26、标题 16、遮罩模糊、按钮平分）、分段 `--segment-*`（小号 14）、标签与字段名 14、页面底 `--page-bg`（纯 `--bg`）。
后台块的同名键取值让后台外观不变；改这些键要两块、`ROLE_TOKENS` 一起改（`tests/tokens.test.ts`）。
