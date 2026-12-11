---
globs:
  - "panel/frontend/src/admin/screens/**"
  - "panel/frontend/src/admin/kit/**"
---

# 后台页面通用约定

## 样式规则

字号、字重、颜色、间距、框、左缘对齐、按钮与切换类怎么用、确认方式（高风险长按）、设置说明的字数：只看 `design-spec.md`（两端共用一份，后台独有的在 `design-spec-admin.md` 第 10 节）。本文件只讲后台页面的结构、数据与 kit 组件。

- 深链定位：带 `?focus=<锚>` 进页时外框（`focus-param.ts`）找 `data-focus="<锚>"` 的那一块，滚到中间、描边约 1.6 秒、聚焦里面第一个控件。`modules.ts` 的 `PALETTE_SETTINGS` 每个锚都要在该模块页面里有 `data-focus`（`admin.test.ts` 核对）。

- 页面只改自己模块目录。`admin/screens/index.ts` 的 `SCREENS` 登记表：新建模块在这里登记，其余情况不动；后台权限只分有和没有，页面不按权限隐藏入口或按钮，新模块只在 `admin/modules.ts` 的 `MODULES` 登记（见 frontend-shells-admin.md）。
- 页面内接口回 404 统一显示「不存在或已删除」（`ui/QueryView`），不提权限。
- 加新的写操作先按 `design-spec.md` 第 7 节归档，高风险的登记进 `tests/high-risk-confirm.test.ts`（做法见那份文档第 10 节）。
- 选中项、筛选、搜索、分页、抽屉标签都放在地址上（`rest` 路径段 + 查询串），刷新、分享、前进后退要落在同一处；改地址用 `core/router` 的 `navigate` / `href`，筛选类回写用 `replace`。
- 「打开某一条」的地址被外框引用，改路径时同步改外框：`/users/list/<用户id>`、`/billing/orders/<订单id>`、`/nodes/nodes/<节点id>`、`/security/todo/trace?…`（⌘K 实体搜索，`admin/entity-search.ts`）
- 模块内分层沿用：schemas（zod）→ queries / api（查询键前缀，写后按前缀整体失效）→ logic / model（纯函数，配单测）→ 组件；新逻辑放进纯函数层并补测试，组件只负责摆放。
- zod schema 按 Go 实际编码写严：无 omitempty 的字段必填，指针字段 nullable，omitempty 字段 optional，nil 切片 nullable 后归一成 `[]`；后端恒回的字段不要为它写降级分支，也不要为了「兼容」放宽 schema。
- 各模块的 schema（`schemas.ts` / `queries.ts`）同时被 `panel/frontend/tests/mock-admin-<模块>.test.ts`（核对 dev 假后端）与 `tests/smoke/`（对真实网关冒烟）引用，改 schema 要连这两处一起跑、一起改。
- 写失败一律走 `admin/actions.ts` 的 `useFailure`，带幂等键的写把 `intent` 一并交进去；自己先处理某些 4xx（如 409 标到表单）的分支，在 catch 开头用 `endsIntent` 定键的去留。后台没有再输一次口令的步骤，页面不要加。
- 幂等键一次用户意图一把（`useIntentKey().keyFor(指纹)`），改了请求体自然换新键；没挂幂等中间件的接口不带键。
- 跨模块共用的东西改之前先看引用方：
  - `billing/schemas.ts` 的订单列表行也是用户详情「最近订单」的形状（`users/queries.ts` 从这里取）
  - 订单的叫法（`ORDER_STATUS_VIEW`、`orderWhat`、`orderCycle`、`orderKindLabel`）在 `billing/order-view.ts`，用户详情的订单表也用它；`users/logic.ts` 的 `parseYuan` 与 `plans/logic.ts` 的周期文案被订单页复用
  - `plans/queries.ts` 的 `planOptionsKey` 给用户、内容两个模块各自查套餐目录，挂在 `PK` 下，套餐页写后一并失效
  - `users/queries.ts` 的 `useUserGroups` 被套餐页（可见用户组）借用
- 按设计稿显示效果还原：设计稿没显示的功能前后端一起删，安全项保留（见 redesign-2026-10-16.md）。
- 外框（样稿 admin-v4，详见 frontend-shells-admin.md）：外框画页头——页标题（模块名）+ 可选计数 + 操作插槽，下面是页签栏。页面不做页面级「?」帮助，说明放在控件旁或确认框里，不写说明段落。
  - 页头按钮用 kit 的 `PageActions`（经 createPortal 放进外框插槽，手机上外框自动换到顶栏右侧；按钮可随页签变：按 `tab` 决定渲染哪些），标题后的数字用 `PageCount value={n}`。页面不要自己再画模块标题。
  - 详情页（打开某一条）用 kit 的 `DetailPage`，并在 `admin/modules.ts` 的 `DETAIL_ROUTES` 登记（`isDetailRoute(module, tab, rest)`：登记的「模块:页签」且 rest 非空才算详情；现有 `users:list`、`billing:orders`、`nodes:nodes`、`servers`、`plans`）。详情模式下外框不画页头和页签栏，返回链接、标题、操作、详情页签都由 `DetailPage` 画。没登记的路径 rest 非空也照常画页头（如路由页把 rest 当范围用）。
  - 全幅模式：`MODULES` 上的 `fullBleed: true`（只有工单）——外框不画页头和页签栏、内容区无边距不限宽，页面拿到一块 `height: 100vh`（窄屏减去 52 顶栏）的纵向 flex 容器，自己画栏头铺满。
  - 自画页头：`ownHead: true`（只有仪表盘）——外框不画标题行，页面自己画问候语。
- 套餐模块没有页签，详情路径是 `/plans/<id>`（详情整页的页签接在后面：`/plans/<id>/<prices|pools|versions>`）。
- kit 组件（后台专用，`admin/kit/index.ts`，页面 `import { … } from '../../kit'`；样稿类名写在各组件注释里；index 只导出页面用到的，props 类型要用时再加，否则 knip 报未用导出）：
  - `DetailPage<T>({ back: {href, label}, title, lead?, meta?, actions?, tabs?: {label, items: {value, label, badge?}[], value, onChange}, side?, children })`：详情页骨架。返回链接 + 标题行（`lead` 是标题前的头像 / 地区码，`meta` 是标题下一行的状态、ID、复制按钮），右侧 `actions`；有 `side` 时两栏（右栏 300 宽、贴顶），窄于 960 变单栏
  - `SideFacts({ label?, children })` + `SideFact({ label, children, action? })`：详情右栏的条目（dl）
  - `KvList({ boxed?, labelWidth = 120, children })` + `KvRow({ label, children, action?, muted? })`：左标签右值的键值行；`boxed` 装进带框盒子
  - `StatusDot({ tone: 'ok'|'warn'|'off'|'bad', children })`：带圆点的状态文字
  - `SectionTitle({ children, hint?, action?, variant?: 'block'|'group', as?: 'h2'|'h3' })`：块标题（block）/ 设置分组标题（group）
  - `Avatar({ text, size?: 'sm'|'lg' })`：首字头像
  - `useNow(intervalMs = 60_000): Date`（实现在 `core/useNow.ts`，用户端直接从 core 引）：按间隔走的当前时刻；相对时间、等待时长、到期天数都用它，不在渲染里调 `Date.now()`（react-hooks/purity），不各页自写
  - `ActionModal({ open, title, busy, confirm, tone?, holdButton?, disabled?, onCancel, onConfirm, children })`：「取消 + 主按钮」的弹窗骨架，进行中不可关；高风险的确认键用 `holdButton` 传 `HoldButton`
  - `Callout({ children, action? })`：灰底提示条；`DangerRow({ title, description?, actionLabel, onAction, busy?, disabled? })`：红框危险操作行；`CopyButton({ value, label })`：复制图标按钮（成功 toast「已复制」）
  - `SettingRow({ icon?, title, description?, checked, onChange, disabled?, tone?, children? })`：（图标 +）说明 + 开关的设置行，不传 `icon` 就不画图标列；`children` 是打开后展开的子设置
  - `RadioCards<T>({ label, options: {value, title, description?, disabled?}[], value, onChange, columns?: 2|3 })`：单选卡片（radiogroup，方向键跳过禁用项）
  - `RowList({ label?, children })` + `Row({ lead?, title, meta?, extra?, value?, actions?, onClick?, align? })`：表格之外的逐行列表；给 `onClick` 整行可点（键盘 Enter / 空格），行里就不要再放按钮
  - `BulkBar({ count, onClear, children })` + `BulkAction({ onClick, disabled?, busy?, children })`：勾选后出现的墨色批量条，`count` 为 0 不渲染
  - `SaveBar({ dirty, onSave, onReset, busy?, message?, hint?, saveLabel?, resetLabel? })`：有未保存改动时吸底的保存条（现在只有防御中心的设置页在用）
  - `useAutoSave({ saved, build, send, fail })`：简单设置「改完即存」（逻辑在 `kit/autosave.ts`，有单测）：文本框失焦或 Enter 存、Esc 还原，开关与下拉选中即存；返回 `form`、`errors`、`dirty`、`isBusy(key)` 与给控件铺属性的 `text` / `toggle` / `row` / `pick` / `commit`。每次只提交改过的键，请求串行；422 带 fields 的标到字段下、保留输入，其余失败回滚并经 `fail` 提示。用在站点、首页、通知渠道、Telegram、佣金、订阅域名、注册设置、设备策略这些设置卡上（没有保存按钮）；域名、密钥、涉钱的设置仍用保存按钮
  - `Fold({ title, hint?, open, onToggle, children })`：「高级」折叠组，受控；折起时内容仍挂载（草稿不丢），有已配置内容或校验错误时页面自己展开。不画框，算分组不算框（设计规范 §10）
  - `StatusBanner({ tone, title, body?, action? })`：详情页顶部的状态横幅，一句话说现状、右边给下一步
  - `IpLink({ ip })` / `AccountLink({ id?, email? })`：IP 与账号邮箱一律用它们显示，点一下在原地弹出溯源卡（xiaobai 12-11）：外框 `Shell.tsx` 经 `TraceProvider` 挂 `guard/ProfileDrawer`（IP 画像：归属、名单、关联账号、「最近操作」〔访问日志 `category=audit`〕、防御事件；账号画像：行为判定、来源，标题行「打开用户详情」），卡里的链接在卡内前进、「返回上一个」退回。`href` 仍是「安全 › 溯源」（`#/security/todo/trace?ip=` / `?account=`，只有邮箱时 `?q=`，只有邮箱的只能跳页）：带修饰键点击、没有外框、身处别的弹层里时照旧跳页（弹窗上不开弹窗）。非链接的入口（排行条）用 `useOpenTrace()`，为 null 时跳页；掩码、回环、占位不链
  - `EmptyArt({ module })`：首屏空状态的插图（侧栏同一枚模块图标），交给 ui `Empty` 的 `icon`；筛选不中、读取失败不用
  - `cx(...names)`：拼 className，与 ui 的 cx 同，页面只从 kit 取
  - `PageActions({ children })` / `PageCount({ value })`：见上面「外框」
- 共用组件（都从 `ui/index.ts` 取）：
  - `Modal`：`size` 取 `'sm'|'md'|'lg'`（400 / 560 / 720）或 `ModalWidth` 数值（400、440、480、520、560、640、680、720、760），另有 `subtitle`、`headExtra`、`footerStart`、`tall`、`divided`、`bodyClassName`；结构是头 / 体 / 底，体内滚动
  - `Select`：自绘 listbox，`onChange` 的 `e.target.value` 可用；不要往里塞 `<option>`
  - `FilterTabs`（带计数的筛选页签，`items: {value,label,count?}[]`）、`Toolbar` + `SearchField`（列表上方的筛选条，`SearchField` 必须给 `aria-label`）
  - `Button` 可给 `icon`（文字前 15px 图标，样稿「新建」的加号、详情页头操作的图标）
  - `Table`：列可设 `sortable`，配 `sort` / `onSortChange`；另有 `footer`、`stickyHeader`、`boxed`（装进带框盒子，样稿 `.box` 里的表）、`rowClassName(row)`；列可设 `hideOnMobile`（≤639 整列隐藏，对应样稿 `.h-m`；有列收起的表在手机上撤掉 560 最小宽），手机上一律只留两三列、不靠横向滚动；收起列里要紧的信息补在留下的格里，用全局类 `m-only`（另起一行）/ `m-only-inline`（接在同一行），定义在 `styles/base.css`，对应样稿 `.m-only`，只在 ≤639 出现，不在模块 CSS 里各写一份；分页放进表尾用 `<Pager inline>`
  - `Card({ title?, subtitle?, extra?, footer?, tint?, flush? })`：头 48 高带底线、`footer` 是带顶线的底栏（说明 + 保存按钮）；表格、行列表放进去用 `flush`
  - 图标按钮用 `IconButton({ label, icon, size?: 'md'|'sm'|'xs' })`（`label` 同时是 aria-label 与 title）
  - `Switch` 另有 `tone="danger"`（打开是红色，危险开关用）；`Checkbox`、`Tabs`、`Segmented`、`Tag`、`StatStrip` 的外观已按样稿，页面不要再覆盖它们的颜色与尺寸
- 金额只有人民币：`formatMoney(minor)` 只收一个参数；带币种的两参写法是过渡用的 `@deprecated` 重载，改到哪个模块就去掉哪里的第二个参数，全部改完删重载。
