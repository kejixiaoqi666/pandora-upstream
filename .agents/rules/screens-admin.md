---
globs:
  - "panel/frontend/src/admin/screens/**"
  - "panel/frontend/src/admin/kit/**"
---

# 后台页面通用约定

## 管理端规范（12-06 定稿，规范文档「管理端 UI 规范」第 3、4、8、11 节）

与用户端「最少样式版」同一套原则和令牌，只在密度上不同（`compact`）。改样式先改规范文档，再改令牌和公共组件，最后改页面；守卫在 `tests/tokens.test.ts` 的 `adminStyled`（外框、kit、页面的 CSS）与 `tests/admin-style.test.ts`（页面 TSX）。

- 字号五档，最小 13（12-06 第二轮按 xiaobai「该大的要大、该小的要小、标题大一点」拉开）：页标题 `--fs-h1` 24、区块标题 `--fs-h2` 20、卡片与弹窗标题 `--fs-h3` 16、正文 `--fs-body` 14、辅助文字 `--fs-body-sm` 13；仪表盘大数字 `--fs-h1` 24 加粗。紧凑密度下 `--fs-caption`、`--fs-micro` 也是 13，页面不用这两个名字。CSS 不写 `font-size: <数字>px`，TSX 不写行内 `fontSize`。
- 间距只用 `--space-{2,4,8,12,16,24,32}` 与角色令牌（`--pad-*`、`--row-h*`、`--panel-*`、`--card-*`、`--table-*`、`--tab-*`、`--row-pad-inline`、`--segment-*`）；行高只用 `1`、`--lh-body`、`--lh-heading`。组内紧、组间开：同一组里 4–12，组与组之间 24–32。不是间距的几何值（图标让位、发丝线、视觉隐藏）行尾注「几何」才放行。守卫：`tests/tokens.test.ts` 管理端那一条，刻度外 0 处。
- 外框与容器：侧栏放在页面底色上；右侧内容是一整块圆角面板（`--panel-*`），页面在面板里滚动。面板本身是一层容器，面板里的卡片、表格不画框、不画卡头分隔线（外框 `.main` 改写 `--card-*` / `--table-*`），靠区块标题与间距分层；每页最多再有一层容器，只给需要「成块」的东西：淡底提示（`Card tint`、Callout）、弹窗与抽屉。框套框不加。`Fold` 不画框，算分组不算框（见设计规范 §10）。
- 左缘一条线：页标题、页签文字、筛选栏、卡片标题、表格首列文字、设置行首字对齐在面板内边距上；页面 CSS 里行与区块的左右内边距用 `--row-pad-inline`（面板里是 0），不写死 16。
- 12-06 这一批布局规则（页与页同一左缘 L3、状态标签固定右端、批量勾选禁用占位、表格列宽 W1、区块平级切换、「输入框 + 按钮」L4、「名称 … 数值」小列表、菜单切换等宽、Fold 不画框）只写在设计规范 design-spec.md §10（docs/design-spec-unify 分支），这里不再重复；守卫名见那份规范 §11。
- 同一种东西全站一种样式：切换类按职责各一种（12-06 改）：`Segmented` 切视图，带框（`--segment-*`）；`FilterTabs` 筛列表，无外框的胶囊、选中浅品牌底，比分段弱一级；都只包住内容，不拉满整行；叠放时下一级比上一级弱（`frontend-ui-styles.md`）；表格只用 `ui/Table`；分隔只用 1px `--border`；删除与停用只在行尾「⋯」菜单里，红字，不常驻在行上；计数是正文字体的数字（`tabular-nums`），不用等宽字；空值只用「—」（不用「–」「-」）；等宽字只给机器标识（IP、令牌、哈希、配置键、请求号），金额、流量、个数不用。
- 设置说明（12-06，调研 artifact「后台设置说明文字怎么放」）：设置标题 ≤ 14 字；说明 0–1 句，开关说明 ≤ 30 字、输入框提示 ≤ 20 字，不超过一行。默认值、范围、格式、原理、例外分支、「会进审计」不写：范围格式交给控件与后端报错，单位用 `Input` 的 `suffix`。风险只写一句（≤ 25 字）且放进确认框；前置条件只在没满足时出现；改完要去别处同步的写进保存成功的提示；开启后才有意义的说明开启后再展开。不用「?」「ⓘ」。卡片副标题、页面段落、Callout 同样按这套写。守卫：`tests/admin-copy.test.ts`（开关 30、提示 20）。
- 同一种东西一种样式的守卫：`tests/admin-style.test.ts`——删除、停用、移除、吊销按钮一律 `variant="danger"`；空值不写单独的「–」；表格只用 `ui/Table`（例外登记在测试里，各带理由）。
- 列表行每件事只说一次：名称里不带状态后缀（草稿、未入池等交给状态列）；状态格一行，最多一个短标签（≤ 8 字），完整解释进详情或悬停；去处理的链接进行尾菜单，不在状态格里另起一行；国旗只画旗，不带国家代码与国名。
- 字重只用 `--fw-regular`（400）与 `--fw-semibold`（600）；不写 500、`bold`、`--fw-medium`。
- 文字两级灰：页面不用 `--text-3`，次要文字用 `--text-2`。
- 悬停只变颜色或底色，不加下划线（全站，`--link-hover-decoration: none`，CSS 里不写 `text-decoration: underline`）。
- 按钮 `variant` 只有 `primary`（每页最多一个）、`secondary`（缺省）、`text`（行内与段落里的操作，绿字、悬停浅底）、`danger`（后台是次按钮外观的红字，用户端实心红）。不再有 `outline`、`ghost`、`link`。
- 深链定位：带 `?focus=<锚>` 进页时外框（`focusParam.ts`）找 `data-focus="<锚>"` 的那一块，滚到中间、描边约 1.6 秒、聚焦里面第一个控件。`modules.ts` 的 `PALETTE_SETTINGS` 每个锚都要在该模块页面里有 `data-focus`（`admin.test.ts` 核对）。

- 页面只改自己模块目录。`admin/screens/index.ts` 的 `SCREENS` 登记表：新建模块在这里登记，其余情况不动；后台权限只分有和没有，页面不按权限隐藏入口或按钮，新模块只在 `admin/modules.ts` 的 `MODULES` 登记（见 frontend-shells.md）。
- 页面内接口回 404 统一显示「不存在或已删除」（`ui/QueryView`），不提权限。
- 高风险操作一律长按确认（12-06 xiaobai 定：「所有高风险操作，都加上长按确认」，没有例外）。高风险 = 命中任一条：不可撤销、影响他人或大范围、删数据、踢人下线、动钱。
  - 做法：危险确认框 `ConfirmModal tone="danger"` 在后台由外框（`Shell.tsx` 包的 `HoldDangerConfirms`）自动换成 `HoldButton`，确认键写「按住<动作>」，按满 `HOLD_CONFIRM_MS`（1200 毫秒，`styles/design-tokens.ts`）才执行；要列影响、填原因的用 `DangerConfirm`。用户端不包，危险确认照旧点一下。不另做输入名称、二次弹窗之类的确认；后台没有重认证（操作前再输一次口令），不加回来。
  - 不是高风险的（可随时改回、只影响自己、只读导出）用普通确认或直接执行，不用长按：放弃未保存的修改、工单升级、通过分销申请、保存设置都不长按。
  - 清单与守卫：`panel/frontend/tests/high-risk-confirm.test.ts` 的 `HIGH_RISK`（每项写接口、确认所在文件、确认文字）与 `NOT_HIGH_RISK`（每条写理由）。后台源码里看起来危险的写接口（DELETE，或路径带删除、吊销、停用、重置、动钱等字样）不登记就红；高风险项的确认不是长按就红；长按用在清单外也红。加新的写操作时先按上面五条判定，再登记。
- 选中项、筛选、搜索、分页、抽屉标签都放在地址上（`rest` 路径段 + 查询串），刷新、分享、前进后退要落在同一处；改地址用 `core/router` 的 `navigate` / `href`，筛选类回写用 `replace`。
- 「打开某一条」的地址被外框引用，改路径时同步改外框：`/users/list/<用户id>`、`/billing/orders/<订单id>`、`/nodes/nodes/<节点id>`、`/security/todo/trace?…`（⌘K 实体搜索，`admin/entity-search.ts`）
- 模块内分层沿用：schemas（zod）→ queries / api（查询键前缀，写后按前缀整体失效）→ logic / model（纯函数，配单测）→ 组件；新逻辑放进纯函数层并补测试，组件只负责摆放。
- zod schema 按 Go 实际编码写严：无 omitempty 的字段必填，指针字段 nullable，omitempty 字段 optional，nil 切片 nullable 后归一成 `[]`；后端恒回的字段不要为它写降级分支，也不要为了「兼容」放宽 schema。
- 各模块的 schema（`schemas.ts` / `api.ts`）同时被 `panel/frontend/tests/mock-admin-<模块>.test.ts`（核对 dev 假后端）与 `tests/smoke/`（对真实网关冒烟）引用，改 schema 要连这两处一起跑、一起改。
- 写失败一律走 `admin/actions.ts` 的 `useFailure`，带幂等键的写把 `intent` 一并交进去；自己先处理某些 4xx（如 409 标到表单）的分支，在 catch 开头用 `endsIntent` 定键的去留。后台没有再输一次口令的步骤，页面不要加。
- 幂等键一次用户意图一把（`useIntentKey().keyFor(指纹)`），改了请求体自然换新键；没挂幂等中间件的接口不带键。
- 跨模块共用的东西改之前先看引用方：
  - `billing/schemas.ts` 的订单列表行也是用户详情「最近订单」的形状（`users/api.ts` 从这里取）
  - `users/model.ts` 的 `ORDER_STATUS_VIEW` / `orderWhat` / `parseYuan` 与 `plans/model.ts` 的周期文案被订单页复用
  - `plans/api.ts` 的 `planOptionsKey` 给用户、内容两个模块各自查套餐目录，挂在 `PK` 下，套餐页写后一并失效
  - `users/api.ts` 的 `useUserGroups` 被套餐页（可见用户组）借用
- 10-16 起按设计稿显示效果还原：设计稿没显示的功能前后端一起删，安全项保留（见 redesign-2026-10-16.md）。
- 外框（样稿 admin-v4，详见 frontend-shells.md）：外框画页头——20px 标题（模块名）+ 可选计数 + 操作插槽，下面是页签栏。页面级「?」帮助已删（12-06），说明放在控件旁或确认框里。
  - 页头按钮用 kit 的 `PageActions`（经 createPortal 放进外框插槽，手机上外框自动换到顶栏右侧；按钮可随页签变：按 `tab` 决定渲染哪些），标题后的数字用 `PageCount value={n}`。页面不要自己再画模块标题。
  - 详情页（打开某一条）用 kit 的 `DetailPage`，并在 `admin/modules.ts` 的 `DETAIL_ROUTES` 登记（`isDetailRoute(module, tab, rest)`：登记的「模块:页签」且 rest 非空才算详情；现有 `users:list`、`billing:orders`、`nodes:nodes`、`servers`、`plans`）。详情模式下外框不画页头和页签栏，返回链接、标题、操作、详情页签都由 `DetailPage` 画。没登记的路径 rest 非空也照常画页头（如路由页把 rest 当范围用）。
  - 全幅模式：`MODULES` 上的 `fullBleed: true`（只有工单）——外框不画页头和页签栏、内容区无边距不限宽，页面拿到一块 `height: 100vh`（窄屏减去 52 顶栏）的纵向 flex 容器，自己画栏头铺满。
  - 自画页头：`ownHead: true`（只有仪表盘）——外框不画标题行，页面自己画问候语。
- `admin/modules.ts` 的 `PENDING_TABS` 是「还没按新设计做出来」的页签，外壳给它们显示空状态；页面接好后从集合里删掉那一项。套餐模块没有页签，详情路径是 `/plans/<id>`（详情整页的页签接在后面：`/plans/<id>/<prices|pools|versions>`）。
- 颜色：与用户端同一套令牌（D1 起后台不再另有覆盖）。品牌色 `--accent`（= `--brand`）只用在主按钮、选中态、链接与焦点，其余保持中性色；「进行中」用 `--info`；成功 / 警告 / 危险用 `--ok` / `--warn` / `--danger` 及其 `-soft` / `-line`。页面里要强调色写 `--accent`，不直接写 `--brand*`。层次：页面 `--bg`、卡片 `--surface`、悬停 `--surface-2`、选中 `--surface-3`；线 `--border` / `--border-strong` / `--border-hover`；圆角只用 `--radius-control` / `--radius-card` / `--dialog-radius`（刻度见 `frontend-ui-styles.md`）。
- kit 组件（后台专用，`admin/kit/index.ts`，页面 `import { … } from '../../kit'`；样稿类名写在各组件注释里；index 只导出页面用到的，props 类型要用时再加，否则 knip 报未用导出）：
  - `DetailPage<T>({ back: {href, label}, title, lead?, meta?, actions?, tabs?: {label, items: {value, label, badge?}[], value, onChange}, side?, children })`：详情页骨架。返回链接 + 标题行（`lead` 是标题前的头像 / 地区码，`meta` 是标题下一行的状态、ID、复制按钮），右侧 `actions`；有 `side` 时两栏（右栏 300 宽、贴顶），窄于 960 变单栏
  - `SideFacts({ label?, children })` + `SideFact({ label, children, action? })`：详情右栏的条目（dl）
  - `KvList({ boxed?, labelWidth = 120, children })` + `KvRow({ label, children, action?, muted? })`：左标签右值的键值行；`boxed` 装进带框盒子
  - `StatusDot({ tone: 'ok'|'warn'|'off'|'bad', children })`：带圆点的状态文字
  - `SectionTitle({ children, hint?, action?, variant?: 'block'|'group', as?: 'h2'|'h3' })`：块标题（block）/ 设置分组标题（group）
  - `Avatar({ text, size?: 'sm'|'lg' })`：首字头像
  - `useNow(intervalMs = 60_000): Date`：按间隔走的当前时刻；相对时间、等待时长、到期天数都用它，不在渲染里调 `Date.now()`（react-hooks/purity），不再各页自写
  - `Callout({ children, action? })`：灰底提示条；`DangerRow({ title, description?, actionLabel, onAction, busy?, disabled? })`：红框危险操作行；`CopyButton({ value, label })`：复制图标按钮（成功 toast「已复制」）
  - `SettingRow({ icon?, title, description?, checked, onChange, disabled?, tone?, children? })`：（图标 +）说明 + 开关的设置行，不传 `icon` 就不画图标列；`children` 是打开后展开的子设置
  - `RadioCards<T>({ label, options: {value, title, description?, disabled?}[], value, onChange, columns?: 2|3 })`：单选卡片（radiogroup，方向键跳过禁用项）
  - `RowList({ label?, children })` + `Row({ lead?, title, meta?, extra?, value?, actions?, onClick?, align? })`：表格之外的逐行列表；给 `onClick` 整行可点（键盘 Enter / 空格），行里就不要再放按钮
  - `BulkBar({ count, onClear, children })` + `BulkAction({ onClick, disabled?, busy?, children })`：勾选后出现的墨色批量条，`count` 为 0 不渲染
  - `SaveBar({ dirty, onSave, onReset, busy?, message?, hint?, saveLabel?, resetLabel? })`：有未保存改动时吸底的保存条（现在只有防御中心的设置页在用）
  - `useAutoSave({ saved, build, send, fail })`：简单设置「改完即存」（逻辑在 `kit/autosave.ts`，有单测）：文本框失焦或 Enter 存、Esc 还原，开关与下拉选中即存；返回 `form`、`errors`、`dirty`、`isBusy(key)` 与给控件铺属性的 `text` / `toggle` / `row` / `pick` / `commit`。每次只提交改过的键，请求串行；422 带 fields 的标到字段下、保留输入，其余失败回滚并经 `fail` 提示。用在站点、首页、通知渠道、Telegram、佣金、订阅域名、注册设置、设备策略这些设置卡上（没有保存按钮）；域名、密钥、涉钱的设置仍用保存按钮
  - `Fold({ title, hint?, open, onToggle, children })`：「高级」折叠组，受控；折起时内容仍挂载（草稿不丢），有已配置内容或校验错误时页面自己展开。不画框，算分组不算框（设计规范 §10）
  - `StatusBanner({ tone, title, body?, action? })`：详情页顶部的状态横幅，一句话说现状、右边给下一步
  - `IpLink({ ip })` / `AccountLink({ id?, email? })`：IP 与账号邮箱一律用它们显示，点一下跳「安全 › 溯源」（`#/security/todo/trace?ip=` / `?account=`，只有邮箱时 `?q=`）；掩码、回环、占位不链
  - `EmptyArt({ module })`：首屏空状态的插图（侧栏同一枚模块图标），交给 ui `Empty` 的 `icon`；筛选不中、读取失败不用
  - `cx(...names)`：拼 className，与 ui 的 cx 同，页面只从 kit 取
  - `PageActions({ children })` / `PageCount({ value })`：见上面「外框」
- 共用组件（都从 `ui/index.ts` 取）：
  - `Modal`：`size` 取 `'sm'|'md'|'lg'`（400 / 560 / 720）或 `ModalWidth` 数值（400、440、480、520、560、640、680、720、760），另有 `subtitle`、`headExtra`、`footerStart`、`tall`、`divided`、`bodyClassName`；结构是头 / 体 / 底，体内滚动
  - `Select`：自绘 listbox，props 与旧的原生版兼容，`onChange` 的 `e.target.value` 照旧可用；不要再往里塞 `<option>`
  - `FilterTabs`（带计数的筛选页签，`items: {value,label,count?}[]`）、`Toolbar` + `SearchField`（列表上方的筛选条，`SearchField` 必须给 `aria-label`）
  - `Button` 可给 `icon`（文字前 15px 图标，样稿「新建」的加号、详情页头操作的图标）
  - `Table`：列可设 `sortable`，配 `sort` / `onSortChange`；另有 `footer`、`stickyHeader`、`boxed`（装进带框盒子，样稿 `.box` 里的表）、`rowClassName(row)`；列可设 `hideOnMobile`（≤639 整列隐藏，对应样稿 `.h-m`；有列收起的表在手机上撤掉 560 最小宽），手机上一律只留两三列、不靠横向滚动；收起列里要紧的信息补在留下的格里，用全局类 `m-only`（另起一行）/ `m-only-inline`（接在同一行），定义在 `styles/base.css`，对应样稿 `.m-only`，只在 ≤639 出现，不在模块 CSS 里各写一份；分页放进表尾用 `<Pager inline>`
  - `Card({ title?, subtitle?, extra?, footer?, tint?, flush? })`：头 48 高带底线、`footer` 是带顶线的底栏（说明 + 保存按钮）；表格、行列表放进去用 `flush`
  - `Button` 的 `variant="danger"` 在后台是次按钮外观的红字（白底细边）；图标按钮用 `IconButton({ label, icon, size?: 'md'|'sm'|'xs' })`（`label` 同时是 aria-label 与 title）
  - `Switch` 另有 `tone="danger"`（打开是红色，危险开关用）；`Checkbox`、`Tabs`、`Segmented`、`Tag`、`StatStrip` 的外观已按样稿，页面不要再覆盖它们的颜色与尺寸
- 金额只有人民币：`formatMoney(minor)` 只收一个参数；带币种的两参写法是过渡用的 `@deprecated` 重载，改到哪个模块就去掉哪里的第二个参数，全部改完删重载。
