---
globs:
  - "panel/frontend/src/ui/**/*.tsx"
  - "panel/frontend/src/ui/**/*.css"
  - "panel/frontend/src/shell/**/*.tsx"
  - "panel/frontend/src/shell/**/*.css"
  - "panel/frontend/src/customer/**/*.tsx"
  - "panel/frontend/src/customer/**/*.css"
  - "panel/frontend/src/admin/**/*.tsx"
  - "panel/frontend/src/admin/**/*.css"
  - "panel/frontend/src/styles/**"
---

# 设计规范（用户端与后台共用一份，xiaobai 12-06 定）

两端的样式规则只写在这里。每条规则只写一次；数值只认令牌（`src/styles/tokens.css`、`roles.css` 与 `design-tokens.ts`），这里只写令牌名，守卫用的清单（`SPACE_LADDER`、`FONT_WEIGHTS`、`APP_FONT_SIZES` / `allowedFontPx`、`FORBIDDEN_COLORS`）也在 `design-tokens.ts`。令牌的四处同源、密度块怎么写见 `frontend-ui-styles.md`；外框布局见 `frontend-shells.md`；组件的 props 见 `customer-kit.md` 与 `screens-admin.md`，那几份不再写样式规则。

**维护顺序**：先改这份文档，再改 `design-tokens.ts` 的清单与令牌，最后改组件和页面。CI 的界面守卫（`panel/frontend/tests/ui/`）两端逐页截图比对，哪一端变了而提交说明里没写 `UI-Changed: customer` / `UI-Changed: admin` 就红：只改了后台一个页面也要写 `UI-Changed: admin`；改了共用组件（`ui/`、`shell/`、`styles/`）还要看另一端是不是也变了。

**订阅导入页**（`src/customer/import/`，浏览器打开订阅链接时面板下发的单页，独立构建、平时点不到）算用户端的一页：令牌、kit 组件、App 列表（`screens/common/clients.ts`）都和用户端同一份，不另写数值和名单，本文件的规则同样适用。源码守卫、运行时检查与截图对比都带着它（场景在 `tests/ui/pages.ts` 的 `IMPORT_SCENES`，截图名 `customer-import-<场景>-<宽度>`），它变了算用户端变了。本地看：用户端假后端的 `/import/import.html?s=default`（另有 `expired`、`unlimited`、`reseller`）。

本文件是两端共用的部分（第 1–8 节与第 11 节守卫）。两端各自独有的与 SEO 首页例外拆在下面几份，改到对应目录时自动加载，也可以直接打开；章节号沿用原来的：

| 文件 | 管什么（原来这份里的哪几节） |
| --- | --- |
| `design-spec-customer.md` | 第 9 节 用户端独有：大数字、字号三档、危险按钮、框、长按确认清单、动效与退出动效、订阅导入页 |
| `design-spec-admin.md` | 第 10 节 后台独有：字号五档、内容面板、左缘、危险按钮、长按、设置说明上限、图表、涨跌、后台布局 |
| `design-spec-home.md` | SEO 首页例外：Tailwind / shadcn 只准用在首页，用户端其他页面与后台不许引 |

## 1. 原则

1. 先做减法：每个元素问两句——一眼能看懂吗？去掉行不行？
2. 每件事只说一次：标题说过的说明不重复，列名说过的单元格不重复，页面看得出来的事不再用文字说。
3. 用最少的样式：字号、字重、灰、颜色、按钮外观、框都按下面的数量来，不为一个页面加一种。
4. 两端只在**密度**上不同（`<html data-density>`：用户端 `comfortable`、后台 `compact`）。差别写进密度令牌；确实要不一样的，写在第 9、10 节（`design-spec-customer.md`、`design-spec-admin.md`）并写明理由。

## 2. 字号

- 页面只用 `--fs-*` 令牌，不写 px、不写行内 `fontSize`。每端能用哪几档在 `APP_FONT_SIZES`：

| 用途 | 令牌 | 用户端 | 后台 |
| --- | --- | --- | --- |
| 页标题 | `--fs-h1` | ✓（还有档位名、大数字的「¥」与单位） | ✓（还有仪表盘大数字） |
| 区块标题 | `--fs-h2` | 不用：分区标题用 `--fs-body` 加粗 | ✓ |
| 卡片、弹窗标题 | `--fs-h3` | 不用：用 `--fs-body` 加粗 | ✓ |
| 正文：列表行、表格、表单、按钮、导航 | `--fs-body` | ✓ | ✓ |
| 次要：说明、时间、字段名、标签、表头 | `--fs-body-sm` | ✓ | ✓ |

- `--fs-display`、`--fs-caption`、`--fs-micro` 页面不用（两端）。用户端另有一档展示数字 `DISPLAY_NUMBER_PX`，只经 `customer/kit` 的 `BigNumber`（行尾注「展示尺寸」）。
- 等宽字（`--font-mono`）只给机器标识：IP、令牌、哈希、订单号、邀请码、配置键、请求号；金额、流量、个数用正文字体，数字列加 `tabular-nums`。

## 3. 字重、灰与颜色

- 字重两种：`--fw-regular`、`--fw-semibold`；`<b>` / `<strong>` 经 `--strong-weight` 是 semibold。不写 500、700、`bold`、`--fw-medium`。
- 文字两级灰：`--text`（正文与数字）、`--text-2`（说明）。不用 `--text-3`。
- 淡显（不可用的行，如已过期、已用完的券）：文字整行用 `--text-2`，不叠 `opacity`；列表把它们排到最后（后端排序，跨页成立）。「不可用」按事实算（过了结束时间、次数用完），不只看状态字段。所有文字对背后底色 ≥ 4.5:1（运行时检查 `text-contrast`）。理由：半透明叠在灰字上只剩 2–3:1，看不清；状态本身由行里的标签说。
- 绿只给能点的东西：主按钮、链接、文字按钮、控件的选中态与焦点圈（`--accent` / `--brand`、`--link`、`--brand-hover`、`--on-brand`、`--focus-ring`）。浅绿底换 `--surface-2` / `--surface-3`，绿线换 `--border`；`--brand-mark` 只给 Logo 圆点。数据条、图标块、头像不用绿。
- 状态色两种：`--warn*`（要你处理）、`--danger*`（失败、离线、不可撤销）。正常、成功、进行中只写文字，不上色。后台同样适用（12-06 定）：仪表盘和列表里只有出问题的地方上色，扫一眼就能找到要处理的；「在线」「已支付」「进行中」照样有文字，状态不靠颜色。`FORBIDDEN_COLORS` 列出两端都不用的令牌（`--text-3`、`--brand-ink` 等浅绿深绿、`--ok*`、`--info*`）。
- 面与线：`--bg`、`--surface`、`--surface-2`、`--surface-3`、`--border`（分隔只用 1px `--border`）。不写渐变、不写色值；第三方品牌色行尾注「固定色」。图表分类色是唯一例外，见 `design-spec-admin.md` 第 10 节「图表」。
- 悬停只变颜色或底色，不加下划线（`--link-hover-decoration: none`）。

## 4. 间距、圆角、尺寸

- 浏览器算出的 padding / margin / gap 只落在 `SPACE_LADDER` 上，CSS 里写 `--space-{2,4,8,12,16,24,32}` 或角色令牌（`--pad-*`、`--row-*`、`--card-*`、`--table-*`、`--tab-*`、`--segment-*`、`--panel-*`）。组件默认值、`calc` 叠出来的值、元素自带的浏览器边距（`<p>`）都算。`--space-20`、`--space-64` 不在刻度上，换掉以后删。
- 不是间距的几何值（给图标让位、发丝线、读屏隐藏）行尾注「几何」才放行。
- 组内紧、组间开：同一组 4–12，组与组之间 24–32；用户端分区之间 `--space-32`。
- 两端要不一样的偏移写成密度角色令牌（如 `--button-strong-pad-extra`、`--pad-button-dialog`），不在组件里写入口分支。
- 圆角只用 `--radius-control`、`--radius-card`、`--dialog-radius`、`--radius-tag`、`--radius-pill`。控件高度只用 `--h-control*`、`--segment-h*`。

## 5. 框与层次

- 一层容器为限，卡片里不套卡片，框套框不加；能用间距和标题分层的不加框。
- 说明文字不加底、不加框。要处理的事（待支付、离线、要审核）用这一端的提醒位置说一次，不在页面里常驻横条（见 `design-spec-customer.md`、`design-spec-admin.md` 第 9、10 节）。
- 算「一层框」的只有弹窗、抽屉、要处理的状态横幅；可折叠的「高级」（`Fold`）不画框，只是标题行加箭头、内容接在下面，算分组不算框。

## 6. 公共组件怎么用

**按钮**（用户端页面用 `customer/kit` 的 `Btn`，后台用 `ui/Button`；外观经角色令牌 `--button-*` 一致）

| 作用 | 用户端 `Btn tone` | 后台 `Button variant` | 规则 |
| --- | --- | --- | --- |
| 本屏最主要的一个动作 | `primary` / `hot` | `primary` | 每屏最多一个 |
| 其他操作 | `soft` | `secondary`（缺省） | 不限 |
| 行内、段落里的操作 | `text` | `text` | 悬停浅底、无下划线 |
| 删除、停用、吊销、销毁 | `danger` | `danger` | 外观两端不同，见 `design-spec-customer.md`、`design-spec-admin.md` 第 9、10 节 |

- 页面不自己画按钮。同一排最多两种分量。删除、停用、移除、吊销的按钮一律 `danger`。

**切换类**：按职责各一种，叠放时下一级比上一级弱，都只包住内容、不拉满整行。

| 组件 | 职责 | 外观 |
| --- | --- | --- |
| `Tabs` | 切换一整块内容（页签） | 下划线；选中 `--text` 加下划线 |
| `Tabs variant="section"` | 页签下面的子页导航 | 同字号、无下划线，选中加粗 |
| `Segmented` | 切同一份数据的视图、表单里的单选 | 带框（`--segment-*`） |
| `FilterTabs` | 筛列表 | 无外框、常规字重，比分段弱一级；选中项 `--filter-on-bg`（半透明墨色），浅色、深色下对背后的底都 ≥ 1.35:1（运行时检查 `selected-state`，深色另在消息页查）。理由：深色下 1.33:1 时一眼看不出选了哪个 |

- 分段下面的筛选用 `FilterTabs`，不再叠一排带框分段。筛列表不用 `Segmented`。
- 页签、筛选项上只放需要处理的数（未读、离线、待审核），不放总数：一个光秃秃的总数看不出在数什么。当前页签不带数：同一个数侧栏和页里的筛选已经说了。
- 切页签时搜索框和其他筛选保留；筛选、页签、选中项都写进地址。
- 搜索框同一行的下拉和按钮与搜索框同高（`--h-control`，不传 `size="sm"`）。守卫：`tests/ui/` 运行时检查的 `control-height`。

**表格与列表**：后台多列数据只用 `ui/Table`；用户端没有表格，同类行用 `customer/kit` 的 `Rows`。列表行每件事只说一次：名称不带状态后缀，状态格一行、最多一个短标签。空值只写「—」（`docs/style/display.md`）。用户端的 `Row`（图标 + 标题 + 说明 + 右侧值）上下内边距 `--space-8`、最小高 62（单行与「标题 + 一行说明」都是 62，文字块居中，离上下边约 10），标题与说明间距 `--space-4`，标题与说明行高都是 `--lh-heading`；说明在 375 宽下一行放得下（约 10 个字），放不下就缩短，补充的话挪进点开后的弹层。一行说明的行 62、两行说明约 77，文字离上下边都 ≥ 8（xiaobai 12-06 定：说明不贴行的上下边）；不用上下 12 加 `--lh-body`：一行说明的行会变成 71、手机首屏少 1–2 行。守卫 `tests/ui/runtime.spec.ts`「列表行不挤也不浪费高度」。

**标签**：`ui/Tag` 只标例外（草稿、隐藏、待支付、失败），tone 只用 `warn` / `danger` / `neutral`；正常的行什么也不加。
- **位置固定**（xiaobai 12-06 定）：列表、表格、卡片里同一处的标签，各行在同一个位置，不跟在长短不一的文字后面。两端所有列表都适用：
  - 后台：标签固定在那一格（或那一行标题）的右端，各行右缘对齐。用全局类 `tag-end`（`styles/base.css`：文字吃掉剩下的宽度，标签或一组标签固定在右端）；kit 的 `RowList` 用 subgrid 让各行的值、操作格对齐，有的行少一个按钮也不错位。
  - 用户端：卡片右侧的按钮、价格宽度各行不同，标签放在第二行行首（`Chip` 改成右外边距）。
  - 类别不是例外（礼品卡的「通用卡」、换套餐的类型），写成第二行的文字，不用标签。
  - 守卫：`tests/ui/runtime.spec.ts`「列表里同一处的标签各行对齐（全站）」：后台按 `modules.ts` 展开每个页签、子页、「高级」面与详情页，用户端按 `pages.ts` 走每页 375 / 1280，加上打开状态；各行标签组左距、右距都不一致，或紧跟在按字宽排的文字后面，就红。

**弹层**：只用原生 `<dialog>`（`ui/Modal`、`ui/Drawer`，用户端 `Sheet`），弹窗上不再开弹窗。内容随输入变的弹层（后台 ⌘K 搜索）宽度、顶边与输入框固定，底边跟着结果平滑收放（`--motion-dur-fast` 过渡，最高到弹窗上限后结果区自己滚动），结果还在加载时不收：结果少、没有结果时不留空白，也不跳；输入法组字（拼音没上屏）时不搜（xiaobai 12-06 定：一下子变矮看起来在跳，固定高度又在结果少时留空白）。守卫 `tests/ui/runtime.spec.ts`「⌘K 搜索弹窗输入前后只有底边平滑收放」。

## 7. 确认方式

每个写操作先归一档（两端同一个口径）：

| 档 | 怎么做 |
| --- | --- |
| 普通（保存、新建、改名） | 直接执行，按钮转圈，成功给提示条 |
| 可撤销（隐藏、停售、排序） | 直接执行，提示条给「撤销」 |
| 高风险：不可撤销、影响他人或大范围、删数据、踢人下线、动钱，命中任一条 | 确认框一句话写清后果，确认键写「按住<动作>」，按满 `HOLD_CONFIRM_MS` 才执行（`ui/HoldButton`；要列影响、填原因用 `ui/DangerConfirm`）。不要求输入名称，不再输口令 |

- 只影响自己、随时能改回、只读导出的不算高风险，不长按。
- 键盘按住空格或回车计时；读屏点两次；减少动态效果时进度分段显示。
- 单击没按满：按钮文字换成「按住 1.2 秒确认」2 秒，读屏同时读出。理由：只给读屏提示时，不知道要按住的人会以为按钮坏了。守卫 `tests/ui/runtime.spec.ts`「长按确认按钮单击后看得见要按住」（两端各一个危险弹窗）。
- 两端各自怎么落地见第 9、10 节（`design-spec-customer.md`、`design-spec-admin.md`）。

## 8. 文字

- 页头只有标题，没有副标题；不放「?」「ⓘ」帮助。说明放在会产生疑问的地方：字段旁一行小字、确认框里一句后果、置灰项旁一句原因、保存成功的提示里一句「还要去哪同步」。
- 一句话，直接写结果；默认值、范围、格式、原理、「会进审计」不写（范围格式交给控件与报错，单位用 `Input` 的 `suffix`）。超出上限就砍内容，不靠缩小字号塞下。
- 叫法见 `docs/glossary.md`；用户端禁用词见 `screens-customer.md`「叫法」。

## 11. 守卫

| 守卫 | 管什么 | 范围 |
| --- | --- | --- |
| `tests/tokens.test.ts` | 令牌四处同源、两个密度块同键；CSS 里的字号、字重、禁用颜色、下划线、间距刻度（"<文件> follows the design spec"） | 用户端（首页片段 `home.css` 除外，见 `design-spec-home.md`「SEO 首页例外」）、后台、共用的 `ui/` 与 `shell/` |
| `tests/home-scope.test.ts` | SEO 首页例外：Tailwind 类名、指令与配套库不出现在首页以外（用 Tailwind 编译器判定类名）；`home.css` 编译后只作用在 `#ph-home` 内、不重设用户端令牌；品牌色只引品牌令牌、品牌名只经 `{{.SiteName}}` | 首页与两端全部前端代码、`panel/internal` 下的服务端模板 |
| `tests/admin-style.test.ts` | 后台 TSX：不写行内字号字重、删除类按钮 `danger`、空值「—」、表格只用 `ui/Table`、面板左缘归零 | 后台 |
| `tests/admin-copy.test.ts`、`tests/high-risk-confirm.test.ts` | `design-spec-admin.md` 第 10 节的设置说明上限与长按登记 | 后台 |
| `tests/browser/admin.spec.ts` | 后台布局：左缘 L1/L3、短列不折行 W1、输入框+按钮 L4（浏览器里量） | 后台 |
| `tests/ui/`（CI 的 `ui-guard`） | 浏览器里算出的间距、字号、字重、搜索行控件同高、筛选选中对比（`selected-state`）、文字对比 ≥ 4.5:1（`text-contrast`，叠上祖先 opacity；禁用控件、aria-hidden 的品牌标记、透明的不查）、手搭表头与数据列对齐（`column-align`，表头每格与各行同序号的格左缘、右缘或中线对上；`<table>` 不查）（运行时检查）；长按单击提示、列表行不截断、工单列表标题不截断、用户端列表行高、深色筛选选中、后台标题同一左缘、⌘K 弹窗只有底边平滑收放、标签位置固定（全站）（专项）；改前改后两端逐页截图对比 | 两端，用户端含订阅导入页 |

- 还没对齐的地方登记在守卫的待改清单里（源码 `tests/style-pending.json`，运行时 `tests/ui/pending.json`），清单只许变少：改好一处删一条，新增违例直接红。
