---
globs:
  - "panel/frontend/src/ui/**/*.tsx"
  - "panel/frontend/src/ui/**/*.css"
  - "panel/frontend/src/components/**"
  - "panel/frontend/src/shell/**/*.tsx"
  - "panel/frontend/src/shell/**/*.css"
  - "panel/frontend/src/customer/**/*.tsx"
  - "panel/frontend/src/customer/**/*.css"
  - "panel/frontend/src/admin/**/*.tsx"
  - "panel/frontend/src/admin/**/*.css"
  - "panel/frontend/src/styles/**"
---

# 设计系统（用户端与后台共用一份）

xiaobai 12-24 定：原来的规范把字号、字重、颜色、间距、框的用法卡死，又不许装组件库，现成的好设计进不来，页面也没因此变好看。那些规定连同守卫已删。现在的目标只有两个：**好看**，**同类的东西长得一样**。下面没写的都不是约束，按设计判断来。

用户端独有的在 `design-spec-customer.md`（第 9 节），后台独有的在 `design-spec-admin.md`（第 10 节）。有哪几套长相、各给谁用、现在是什么样，见第 17 节；间距、表单、图标、页面怎么搭在第 18 到 21 节。

## 1. 原则

1. 先找参考再动手：重做页面、区块、组件之前，照 finding-design-resources skill 去 Mobbin、ReUI、Shadcnblocks、Shadcn UI Kit、21st 找成熟产品的做法，挑一个装进来改，不凭空画。
2. 同类的东西长得一样：见第 5 节。这是现在最大的毛病，比任何一条样式规定都重要。
3. 少写字：见第 8 节。
4. 改完看渲染结果：浅色、深色、375 与 1280 都截图自己看过，丑就接着改，不以「守卫过了」为完成。

## 2. 怎么做界面

- 技术栈：Tailwind v4 工具类加 shadcn（`components.json` 的 `base-nova`，原语是 Base UI）。用户端、后台、Storybook 可用；订阅导入页、兑换页是每次整页下发的内联单页，还没接（要用时照 `src/styles/tailwind.css` 文件头接）。
- 装现成的：`cd panel/frontend && npx shadcn@latest add <组件或区块> --dry-run` 看它写哪些文件，再去掉 `--dry-run`。组件落在 `src/components/ui/`，工具函数 `src/lib/utils.ts` 的 `cn()`，别名 `@/` 指 `src/`。Shadcnblocks 这类带密钥的 registry 照各自 skill 往 `components.json` 的 `registries` 加一条。
- 装完要收拾：
  - CLI 会写 `import { cn } from "cn"` 并往 `package.json` 加 `cn` 包：`npm uninstall cn`，import 改成 `@/lib/utils`。`package.json` 里不该多出 `shadcn`、`lucide-react`、`@hugeicons/core-free-icons`，`src/styles/tailwind.css` 不该被 CLI 改（要的变体手写进去）。
  - 颜色换成第 3 节的语义色；图标的 import 换成 Hugeicons Pro（`@hugeicons-pro/core-stroke-rounded`，`HugeiconsIcon` 从 `@hugeicons/react` 引）；文案换成我们的叫法（`docs/glossary.md`）。
- 手写的 Tailwind 区块在最外层加 `data-slot`（如 `data-slot="plans"`）：shadcn 组件要的那部分重置（margin 归零、`border` 缺省用边框色、链接不带品牌色）只对带 `data-slot` 的元素和它里面生效，旧页面不受影响。shadcn 组件自带 `data-slot`。
- 工具类的来源：每端一份全局样式，后台的入口是 `src/admin/tailwind.css`、用户端是 `src/customer/home.css`，各扫共用目录加自己的页面。类名只写在 `.ts`、`.tsx` 里才扫得到；`src/components/ui/` 整个目录都扫，装进来的组件不管有没有页面在用都进两端首屏的 CSS（首屏上限在 `panel/web/app_test.go`）。
- 尺寸：用户端 1rem = 16px，shadcn 组件是原尺寸；后台 1rem = 14px（`html` 的字号取 `--body-size`），同一个组件在后台是 87.5% 大，`text-sm` 只有 12.25px。后台用新组件时字号写 `text-[13px]` 这类定值，或先把后台根字号改回 16px（`RequestLookup.module.css`、`downloads.module.css` 各有一处 rem 要先换成 px）。
- 加依赖不用问：UI 原语、动效（`motion` 整套可用）、图表、表单库都可以装，版本精确锁定。只有两种不能装：要 `eval` / `new Function` 的，运行时往页面注入 `<style>` 又关不掉的（见 `panel/frontend/AGENTS.md`「CSP」）。Base UI 的 `ScrollArea`、`Select`、`PasswordField` 缺省会注入 `<style>`，已由 `shell/runtime.tsx` 的 `CSPProvider disableStyleElements` 关掉，它们要的规则在 `tailwind.css` 末尾；升级 `@base-ui/react` 时对一遍。
- 不必先做 HTML 原型：直接用真实组件做，把点开就登录好、直达那一页的预览链接（run-pandora skill「给用户一条登录好的预览链接」）和改前改后截图发给用户。方向拿不准时做两个版本让用户挑。

## 3. 颜色

颜色是唯一还管着的样式维度，因为后台主题编辑器和深色模式都靠它：写死一个 `#fff`，换主题和深色就在那一处失效。

- Tailwind 里用语义色：`bg-background`、`bg-card`、`bg-muted`、`bg-primary`、`text-foreground`、`text-muted-foreground`、`text-primary-foreground`、`border-border`、`ring-ring`、`bg-destructive`，另有 `brand`、`warn`、`success`、`chart-1…5`。它们在 `src/styles/tailwind.css` 里桥到我们的令牌（`--bg`、`--surface`、`--text`、`--brand`…），主题一改全跟着变；`dark:` 跟 `<html data-theme="dark">`。
  - `secondary`、`muted`、`accent` 都是 `--surface-2`，浅色下和页面底色 `--bg` 几乎同色：它们放在卡片（`bg-card`）上才看得出，直接放在页面底色上要加边框或换 `bg-card`。
  - 第三方区块里直接写的 `var(--accent)` 拿到的是我们的品牌色（`roles.css` 的 `--accent`），改成工具类 `bg-accent`。
- CSS Modules 里用令牌 `var(--*)`。
- 要一种现有令牌给不了的颜色，就加令牌（四处同源，做法在 `frontend-ui-styles.md`），不写色值。第三方品牌色行尾注「固定色」。
- 图表、数据条、图标块可以上色，渐变可以用：只要走令牌，深色下也看过。
- 文字对背后底色 ≥ 4.5:1，状态不只靠颜色（要有文字或图标）。

### 语气与状态

一屏的颜色分三层：灰阶打底（底色、卡片、文字、边框）；品牌色只给主操作、选中项和链接；语气色只给状态和提醒。一屏里实心品牌色按钮至多一个。

- 语气五种，每种三档：文字、浅底、描边。Tailwind 写 `text-<语气>`、`bg-<语气>-soft`、`border-<语气>-line`，语气名是 `brand`、`success`、`info`、`warn`、`destructive`；CSS Modules 里对应 `--brand*`、`--ok*`、`--info*`、`--warn*`、`--danger*`。另有压低一层的底 `bg-sunken`、`bg-sunken-2` 和加重的边 `border-border-strong`。
- 状态固定五种颜色，两端相同，都带文字：

| 颜色 | 什么状态 | `ui/Tag` 的 tone | `ui/Status` 的 tone |
| --- | --- | --- | --- |
| 绿 | 正常、在线、已完成、已支付 | `ok` | `ok` |
| 蓝 | 进行中、处理中、等对方 | `info` | `progress` |
| 橙黄 | 要人处理、快到限、快到期 | `warn` | `warn` |
| 红 | 出错、离线、失败、已封禁 | `danger` | `danger` |
| 灰 | 关闭、已结束、未接入、草稿 | `neutral` | `off` |

- `Tag` 是表格和卡片里的状态标签；`Status` 是「圆点 + 文字」，给一个对象的运行状态（服务器、节点、渠道）。同一列只用其中一种。
- 一种对象的哪个状态用哪种颜色，只写在那个对象的一个文件里（如订单在 `billing/order-view.ts`），页面只传状态值，不各配各的。

## 4. 新旧两套写法并存

`src/ui/` 与 `src/customer/kit/`、`src/admin/kit/`（CSS Modules，角色令牌）是旧的一套，`src/components/ui/`（Tailwind + shadcn）是新的一套。

- 重做到哪一页，哪一页换成新的；没重做的页面照旧，不为了统一写法去改没人看得出差别的代码。
- 一个页面里同一种东西只用一套：按钮不混用旧 `Btn` 和新 `Button`。
- 旧组件里有新组件没有的行为（长按确认 `HoldButton`、`DangerConfirm`、原生 `<dialog>` 的弹层、`QueryView` 的加载与出错、`Region`、状态的 `Tag` 与 `Status`）继续用，外观不搭就改它的样式。
- 旧组件被新组件完全替掉、没有调用方时当场删（根 `AGENTS.md`「不留死代码」）。
- CSS Modules 不分层，工具类在 `utilities` 层：同一个元素上两者冲突时 Modules 赢。新组件只用工具类，不在同一个元素上混写。
- 各页面规则文件（`screens-*.md`、`customer-kit.md`、`frontend-shells-*.md`）里描述外观的句子（照样稿 v4 / v5、几栏、装不装盒、用哪个令牌、行高多少）只是现状记录，不是约束，重做页面时把它们改成新的样子。功能、数据口径、地址、叫法的句子照旧是约束。

## 5. 同类的东西长得一样

- 同一种对象在各页用同一个展示组件：套餐、独立节点、订单、订阅各有一种卡片或行，选购页、我的套餐、确认页看到的是同一个东西。
- 同一页里并列的页签用同一种容器：不能一个页签是卡片网格、另一个是无框列表。页签、筛选、时长这类「一组里选一个」用 `components/ui/segmented.tsx` 的 `Segmented`（radiogroup，选中块滑动）。
- 同一种动作用同一种入口：「续费」不在这页是按钮、那页是整行可点、另一页是文字链接。
- 发现不一致就在这次改动里收掉，或在结尾说明里列出来，不新增第三种样子。

## 6. 公共约定

- 页面状态（页签、筛选、选中项、分页）写进地址，切页签时别的筛选保留。
- 加载、出错、空状态经 `ui/QueryView`（或同样三态的新组件）：加载画占位（第 14 节），出错给重试，空数据写「一句现状 + 一句能做什么」。
- 列表行在手机上不截断长标题（没有悬停，截掉就看不到），放不下就折行。
- 每个能点的东西有无障碍名称，键盘走得完主流程。浏览器用例按角色和可见文字找元素，名称同时是测试入口。

## 7. 确认方式

每个写操作先归一档（两端同一个口径）：

| 档 | 怎么做 |
| --- | --- |
| 普通（保存、新建、改名） | 直接执行，按钮转圈，成功给提示条 |
| 可撤销（隐藏、停售、排序） | 直接执行，提示条给「撤销」 |
| 高风险：不可撤销、影响他人或大范围、删数据、踢人下线、动钱，命中任一条 | 确认框一句话写清后果，确认键写「按住<动作>」，按满 `HOLD_CONFIRM_MS` 才执行（`ui/HoldButton`；要列影响、填原因用 `ui/DangerConfirm`）。不要求输入名称，不再输口令 |

- 只影响自己、随时能改回、只读导出的不算高风险，不长按。
- 键盘按住空格或回车计时；读屏点两次；减少动态效果时进度分段显示。
- 单击没按满：按钮文字换成「按住 1.2 秒确认」2 秒，读屏同时读出；按钮事先按这句的宽度留好，换字时不变宽、不挤旁边的「取消」。理由：只给读屏提示时，不知道要按住的人会以为按钮坏了。
- 删除、停用、吊销、销毁的按钮用危险样式。
- 两端各自的清单见第 9、10 节（`design-spec-customer.md`、`design-spec-admin.md`）。

## 8. 文字

用户的原话：页面上有很多多余的小字赘述。

- 能用布局、图标、数字、控件本身说清的，不再写一行小字解释。写之前问：删掉这行，用户会做错吗？不会就删。
- 规则类的长说明（怎么计费、什么时候清零、有什么后果）不常驻在页面上：放进点开后的弹层、确认页里那一步、或帮助文章，页面上至多留四五个字的要点。
- 一处只说一次：标题说过的说明不重复，列名说过的单元格不重复，卡片上写了的行下面不再写。
- 留下的说明放在会产生疑问的地方：置灰项旁一句原因、确认框里一句后果、出错提示里写下一步。
- 叫法见 `docs/glossary.md`；用户端禁用词见 `screens-customer.md`「叫法」。数字、金额、时间、空值用现成的组件和函数，页面不自己拼「¥」「GB」「%」「—」，对照表在 `docs/style/display.md`「总表」。

## 11. 守卫

留下的守卫只管会出事的，不管好不好看：

| 守卫 | 管什么 |
| --- | --- |
| `tests/tokens.test.ts` | 颜色令牌四处同源、浅深两组同键；间距、圆角、字号、动效令牌与 `design-tokens.ts` 逐值一致，两个密度块同键；组件样式不写死色值（行尾注「固定色」的与 `mask-image` 放行）；样式表不引外部来源、字体只用随包文件；`ui/*.module.css` 只引用声明过的变量；图表分类色在色弱下分得开；减少动态效果的降级 |
| `eslint.config.js` 的 `no-restricted-syntax` | 数字、金额、时间只经 `core/format.ts` 格式化 |
| `tests/admin-style.test.ts` | 后台删除类按钮用危险样式、空值写「—」 |
| `tests/admin-copy.test.ts` | 后台设置说明的字数上限（第 10 节） |
| `tests/high-risk-confirm.test.ts`、`tests/customer-high-risk-confirm.test.ts` | 高风险写操作登记并长按（第 7、9、10 节） |
| `tests/ui/`（CI 的 `ui-guard`） | 运行时（每页与打开状态，含订阅导入页、兑换页，一处违例都不许有）：文字对比 ≥ 4.5:1、筛选选中项与未选中项分得开（对比 ≥ 1.35）；专项：长按单击提示、列表行与工单标题不截断、勾选一行后列表不挪位、⌘K 弹窗收放、冷启动画外框剪影、减少动态效果下加载占位看得见、手机上弹窗不比屏幕宽；改前改后两端逐页截图对比 |

截图对比：哪一端的页面变了，提交说明里要写 `UI-Changed: customer` / `UI-Changed: admin`，没写就红。它拦的是没打算改却改到了的页面（改共用组件、令牌、全局样式时波及另一端），不是不许改。用户端的截图含订阅导入页（`customer-import-*`）。

## 12. 字号与层级

字号只有七个角色，各自带好行高、字距和字重，数值随端变（`tokens.css` 的 `--fs-*`）。Tailwind 写下面的工具类，CSS Modules 写对应令牌；不写 `text-sm`、`text-[15px]` 这类定值（后台 1rem 是 14px，`text-sm` 会变成 12.25px）。

| 工具类 | 用户端 / 后台 | 给什么 |
| --- | --- | --- |
| `text-figure-lg` | 56 / 32 | 一屏的主数字：余额、剩余流量、可用佣金 |
| `text-figure` | 26 / 22 | 一排指标里的每个值 |
| `text-title` | 24 / 24 | 页标题 |
| `text-heading` | 18 / 16 | 卡片、区块、弹窗的标题 |
| `text-body` | 16 / 14 | 正文、按钮、输入框、表格单元格 |
| `text-label` | 14 / 13 | 次要文字：说明、表头、时间 |
| `text-caption` | 12 / 13 | 只有数字和英文的最小字 |

- 一屏只有一个最大的：用户端是主数字或页标题，后台是页标题。别的都不许和它一样大。
- 同一级的信息用同一个角色。要强调就换字重或换颜色（`text-foreground` 对 `text-muted-foreground`），不再加一档字号。
- 次要信息一起降：`text-label` 加 `text-muted-foreground`。一块里主次只分两层，分到第三层就是字太多，按第 8 节删。
- 金额、流量、数量、时间用等宽数字（`tabular-nums`），上下行对齐。

## 13. 动效

两端两档（xiaobai 12-24 定：用户端要丝滑、优雅；后台重布局效率，动效少、重细节）。时长、曲线、位移都取动效令牌 `--motion-*`，它们按端取值：用户端 140 / 220 / 300ms、有回弹、退出 180ms；后台都不超过 140ms、没有回弹、不播退出。

- **用户端**先用 CSS，CSS 做不了的才用 `motion`（12-24 改：选购页的进场和滑块原来由 motion 逐帧算，xiaobai 在 90Hz 的手机上看到换页签像 30 帧；换页面内容的那一刻主线程正忙，只有浏览器合成线程播的动画不受影响）。
  - 只动位移和透明度的用 CSS，它们由合成线程播：单个元素进场加 `animate-enter`，一组卡片或列表行在容器上加 `stagger-enter`（子元素依次进场），都在 `styles/tailwind.css`；数字或文字换内容时用 `key` 重挂触发 `animate-enter`；选中块滑动照 `components/ui/segmented.tsx`（量出位置，`transform` 加 CSS `transition`）。不动 `height`、`width`、`top`、`left` 这类会重排的属性来做进场。
  - CSS 做不了的才用 `motion`：退出动画（元素移除前播完）、跟手的拖拽与手势、元素在布局里换位置。写 `import * as m from 'motion/react-m'` 的 `m.div`，不写 `motion.div`；引擎（约 105KB）由 `customer/Shell.tsx` 的 `LazyMotion`（`strict`）随登录后的外框分包下载，`motion.*` 在 `strict` 下一渲染就报错。引擎不要改成异步取：起始透明的进场在引擎晚到时内容看不见。数值取 `src/lib/motion.ts`（`DUR`、`EASE`、`SHIFT`，与令牌同值）。不用 `AnimatePresence mode="popLayout"`（它往页面注入 `<style>`）。用了 motion 的页面，换内容那一下不能同时跑它的动画。
  - 守卫：`tests/ui/runtime.spec.ts`「选购页换页签不逐帧改写样式」。新页面有同类切换时照它量一次（一次切换 `style` 被改写不超过 10 次）。
  - 加在哪里见 `design-spec-customer.md`。
- **后台**不装动画引擎（外框不包 `LazyMotion`，省下登录后 38KB），只用 CSS `transition`。只做状态反馈：悬停、聚焦、开关、选中、展开收起（用 `ui` 的 `Reveal`，见第 16 节）、保存成功。不做进场错峰、数字滚动、页面切换。理由：管理员一天开几十次同一页，每一段进场都是在等。
- 一次交互的动效在 300ms 内结束，退出比进场短；动效播的时候控件已经可以点。
- 减少动态效果：全局降级在 `styles/base.css`（把时长压到 0.01ms），页面和组件不再写关动画的全局规则。内容看不看得见不能靠动画：起始透明、靠动画显形的，在 `prefers-reduced-motion: reduce` 下直接显形（守卫：`tests/ui/runtime.spec.ts`「减少动态效果下加载占位看得见」）。

## 14. 加载

从打开到看到内容有三段，每段都画和接下来内容同形状的占位，不出现整屏空白，数据回来页面不跳。

1. **首帧**（脚本还没下载完）：入口页 `index.html` 里静态的 `.boot-skel` 外框剪影，只在这台设备登录过时显示（`core/theme-boot.js` 写 `data-boot`）。共用机制在 `styles/boot.css`，形状在 `admin/boot.css`、`customer/boot.css`；改外框布局时同步改形状。
2. **页面分包**：`shell/ScreenFrame` 的占位，页面不用管。
3. **数据**：`QueryView` 的 `shape` 照加载完的内容选：`rows` 列表行（缺省）、`table` 表格、`detail` 详情页、`settings` 设置页、`thread` 对话；不经 `QueryView` 时直接用 `ui` 的 `SkeletonView`。新做的 Tailwind 页面要形状完全对上，用 `components/ui/skeleton-of.tsx` 的 `SkeletonOf`：把加载完会出现的组件用样例数据放进去（里面的进场动效关掉），它量出每行字、每个控件的位置画灰条；例子是选购页的 `PlansSkeleton`。

- 灰条颜色用 `var(--skeleton)`，晚 0.3 秒出现（数据回来得快就不闪）。
- 已经有数据、只是在刷新时保留旧数据，不换回占位。
- 按钮触发的写操作用按钮转圈，不用占位。

## 15. 共用件放哪

- 做之前先在 `src/ui/`、`src/components/ui/`、两端的 `kit/` 里找有没有同类的；有就用它，不够就改它，不在页面目录里另写一份。
- 新的共用件放 `src/components/ui/`，一件一个文件，用 Tailwind 与第 3、12 节的工具类；旁边放同名的 `<名>.stories.tsx`（标题「新组件/<名>」），把各种状态摆出来。只有一个页面组用的留在那个页面目录里，第二个页面组要用时再挪出来。
- 现有的共用件：按钮、输入、选择、开关、勾选、弹窗与抽屉、菜单、提示条、表格、分页、页签、筛选、标签与状态、空状态、占位在 `src/ui/`；选购卡 `OfferCard`、分段选择 `Segmented`、量出来的占位 `SkeletonOf` 在新的一套里；后台的详情页骨架、行列表、底部保存条、批量条在 `admin/kit/`。

## 16. 操作时页面不挪位

点一下之后，除了点的那个东西，页面上别的东西不换位置（xiaobai 12-24 录屏：后台用户列表勾选一行，批量条顶替筛选条，整张表下移 24px，再点就点到别的行）。勾选、切换、报错、加载完都算。

- 只在某个状态才有的工具条浮着、不占版面：后台的批量条 `BulkBar` 贴在内容面板底部，筛选条原地不动。不写「有勾选就把筛选条换成另一条」。
- 二选一的内容占同一个格子，两样一样高；做不到一样高就两样都留着。
- 一个状态下才出现的说明、横幅，出现在触发它的控件下面或页面末尾，不插在用户正在看的内容上面；已经在上面的，状态变了也留着。
- 数据回来页面不跳：占位和内容同形状（第 14 节）。
- 点一下展开一段是允许的挪位，但要平滑：展开收起包在 `ui` 的 `Reveal` 里（`<Reveal open={…}>`，高度在 `--motion-dur-base` 内变过去，收起时不挂载内容，要留草稿给 `keepMounted`）。内容和上一项之间的间距写在 `Reveal` 的 `className` 里（`padding-top`；`className` 落在被裁切那层的里面，收起时连内边距一起压到 0），不靠父容器的 `gap`：`gap` 会在展开的第一帧先跳出来，收起后（`keepMounted`）还留着。输入框的报错（`ui` 的 `Field`）、后台的折叠组（kit `Fold`）已经用它。
- 弹窗（`ui` 的 `Modal`，用户端的 `Sheet` 也是它）打开时居中，之后顶边钉住：里面长出报错、换一步，只往下长，正在点的控件不跟着上移；长到碰底就在内容区里滚动，不往上让（12-25「添加到 App」碰底上移 136px）。手机上是贴底的抽屉，不钉。标题与副标题里的长邮箱、长名称折行，不把弹窗撑宽。后台页头的页签，当前页签不带数，但数字的位置留着（`Tabs` 的 `badgeHidden`），换页签时其余页签不横移。
- 会在有和没有之间变的小东西先留位：`FilterTabs` 的 `count: null` 留出一位数的宽度不显示数字（数据没回来，或这个数会回到 0）。
- 浮着的条自己也不能挪：批量条居中，里面的字一变宽整条横移。「已选 N」用等宽数字并留两位数的宽度；只在某种勾选下才有的一句话交给 `BulkBar` 的 `note`（浮在条的上方），不写进条里。
- 守卫：`tests/ui/steady.spec.ts`「勾选一行后列表不挪位」。新页面有同类操作时照它量一次：记下被点元素的位置，点完再量，位移不到 1px。量的时候用 `page.mouse.click`，`locator.click` 会自己滚动。
- 手上要量一串操作、要录屏时用 `node .agents/skills/flow-walk/steady.mjs`（flow-walk skill「操作后挪没挪」）：逐帧量被点的和其余元素的位移，假后端、真面板都能量。

## 17. 长相：两套（森林绿、分销蓝）

一共两套长相，令牌和组件是同一份，换的是品牌色和底色：

| 套 | 给谁用 | 规范在哪 |
| --- | --- | --- |
| 森林绿 | 用户端与后台（两端故意有区别，后台更极简，见第 10 节） | 本节下面，加 `design-spec-customer.md`、`design-spec-admin.md` |
| 分销蓝 | 分销商发给客户看的两页：订阅导入页、分销分站 | `design-spec-blue.md`（主题来源 `src/customer/blue-theme.ts`） |

分销礼品卡兑换页（`src/customer/redeem/`）还没套用蓝色主题，是森林绿的缺省样子。下面讲的是森林绿。

xiaobai 12-25 定：在真页面上并排看过「现状」「素白（黑白灰打底、黑色主按钮、小圆角）」「暖绿（暖纸色底、更亮的绿、大圆角）」三种，保持现状。不另起整体风格；要调长相就改令牌（`src/styles/tokens.css`，值与 `design-tokens.ts` 同源），不在页面里各写各的。

- 底：页面底色是带一点绿的暖灰（`--bg`），内容放在白卡片（`--surface`）上。层次靠底色差和一圈极淡的描边阴影（`--lift`），不用重阴影。
- 品牌色：森林绿（`--brand`，深色下换成亮绿），只给主按钮、选中项、链接（第 3 节「语气与状态」）。站点能在后台「主题与品牌色」换成自己的颜色，用户端每次加载把生效主题写到 `<html>` 上（`customer/appearance.ts`），所以页面不假设品牌色是绿的，也不拿它表示「成功」。
- 圆角一条刻度：标签 6、菜单项与分段选项 8、按钮与输入框 10、卡片 12、弹窗与抽屉 16、胶囊 999（`--radius-*`）。用户端的主卡片更圆（我的套餐首卡 28、用量卡 22、选购卡 16），写在各自的样式里；新做用户端的大卡片照同类那张取值，后台只用刻度。
- 字体：Geist 加系统中文字体；等宽的 Geist Mono 只给机器标识（订单号、令牌、地址）。
- 后台：浅色侧栏、白色内容面板，颜色几乎只有灰阶，彩色留给状态和要处理的事（第 10 节）。
- 给人看的样子在 Storybook（`cd panel/frontend && npm run storybook`）：「设计规范」几页直接读令牌画出颜色、字号、间距，`src/ui/` 的旧组件和「新组件」一组（`src/components/ui/`）各有故事。

## 18. 间距与版式

间距只有七档（`tokens.css` 的 `--space-*`），按两样东西的关系选，不按「看着差不多」选：

| 档 | 给什么 |
| --- | --- |
| 2 | 控件内的细缝：分段外框与选项、标签上下 |
| 4 | 图标与文字 |
| 8 | 一组里的并列项：按钮组、标签组 |
| 12 | 表单字段之间；后台筛选条、已选条件、表格之间 |
| 16 | 卡片之间、列表行左右 |
| 24 | 一张卡片或一个区块里的分组之间、卡片内边距 |
| 32 | 区块与区块之间、页面顶部 |

- 关系越近间距越小：标签贴着它的输入框（4 到 8），字段之间 12，分组之间 24，区块之间 32。同一层的东西用同一档；一屏里超过四档就是层次分多了。
- Tailwind 的间距类按根字号算：用户端一格 4px（`gap-2` 是 8px），**后台一格 3.5px**（`gap-2` 是 7px、`gap-3` 是 10.5px，对不上刻度）。后台新写的间距用令牌：`gap-(--space-8)`、`p-(--space-16)`；后台现有的一百多处数字类不批量改，改到那个区块时顺手换。
- 页面宽度与留白由外框管，页面自己不再限宽、不再加外边距：

| | 用户端 | 后台 |
| --- | --- | --- |
| 侧栏 | 232 | 232 |
| 内容列 | 960，所有页面一样 | `--col-max`，1120 到 1680 随窗口变 |
| 内容四周 | 32；手机上 24、左右 16，底部给标签栏留 110 | 上 24、左右 32；手机上 24、左右 16 |
| 控件高 | 50 / 44 / 32 | 32 / 28 / 24 |
| 行列表的行高（表格两端都是 44，两行内容约 60） | 56；两行内容 72 | 40；两行内容 56 |

- 断点两个：960（侧栏收成手机导航）和 640（多栏并成一栏）。Tailwind 里 640 写 `sm:`、`max-sm:`，960 写 `min-[960px]:`、`max-[959px]:`；不用 `md:`、`lg:`（768、1024 不是我们的断点）。CSS Modules 里写 `max-width: 959px`、`max-width: 639px`。
- 对齐：一列里的文字左边对齐同一条线，数字列右对齐；卡片里的内容不比卡片标题更靠左。

## 19. 表单

- 标签在输入框上面，说明和报错在下面：用 `ui` 的 `Field`，它管好了标签关联、报错的读屏与展开过渡（第 16 节）。不用占位文字当标签。
- 选填的在标签后写「（选填）」，必填的不标星号。
- 报错标在出错那一格的下面（服务端退回的字段错误也标到那一格），不只弹一条提示；提交没过把焦点放到第一个报错的格（`ui` 的 `focusFirstError`）。报错写「哪里不对、怎么改」，不写「输入有误」。
- 一个值有上限、格式、单位的，用控件表达（数字框带单位后缀、选择、分段），不写一行小字解释（第 8 节）。
- 按钮：「取消」在左、主按钮在最右，一张表单只有一个主按钮；主按钮写动作本身（「保存」「创建套餐」「提交工单」），不写「确定」。提交中按钮转圈并禁用，表单不清空。
- 弹窗里的表单一列排。整页上输入框不拉满整页：设置行的名称列宽 19rem、控件列最宽 28rem，两列隔 `--space-24`，整组只有这么宽（`SettingLines` 已限好）。
- **设置页**（开关与取值的长列表）：每项一行 `components/ui/setting-line.tsx` 的 `SettingLine`（名称与一句说明在左，控件紧跟在右），整组包在 `SettingLines` 里；输入框、下拉、开关、分段选择的左缘都落在同一条线上，页面里不再把控件推到最右（`ml-auto`、`justify-end`），也不自己另定列宽；单选卡片放进同一个 `SettingLines`，和下面的行一样宽；手机上名称在上、控件在下，只有开关仍靠右；改动攒在页面底部的保存条里一起存（`components/ui/save-scope.tsx` 的 `SaveScopeProvider`、`useSaveForm`），带着没存的改动换页、关页面会先问一句。新的设置表单不做「改完即存」：同一页里有的即存、有的要点保存，管理员分不清哪些已经生效。

## 20. 图标

- 只用一套：Hugeicons Pro 的 stroke-rounded（引法见第 2 节）。不混别的图标库，不用 emoji 当图标；第三方品牌标（支付渠道、App）用它们自己的图。
- 尺寸与描边按端取一个值：

| | 尺寸 | 描边 |
| --- | --- | --- |
| 后台 | 16；按钮里 15 | 1.6 |
| 用户端 | 20；列表行里 18 | 1.7 |

  用户端经 `customer/kit` 的 `Icon` 引，尺寸与描边已是这组值。空状态、主卡片上的大图标按版面取，不在这张表里。后台现有的 13、14 和 1.5 到 2 的描边不批量改，改到那一处时换成表里的值。
- 图标配文字时间距 4（第 18 节）；只有图标的按钮必须有无障碍名称（`ui` 的 `IconButton` 的 `label`，悬停时显示同一句）。
- 图标不单独表示状态，旁边要有文字（第 3 节）。

## 21. 页面模板

新页面先归到下面一种，照样板搭，不另起版式。

**后台**

| 模板 | 什么时候用 | 骨架 | 样板 |
| --- | --- | --- | --- |
| 列表页 | 一类对象的清单 | 页头（标题、右上角主操作）、顶上一行（第 10 节）、表格、分页；勾选后的批量条浮在底部 | `admin/screens/users/` |
| 详情页 | 有自己的地址、下面还挂着别的东西的对象（用户、订单、节点、套餐、服务器） | kit `DetailPage`：返回、标题行与操作、详情页签；要点放右栏 `SideFacts`，键值用 `KvList`，少用的收进 `Fold` | `admin/screens/users/UserDetail.tsx` |
| 设置页 | 开关与取值 | 第 19 节「设置页」 | `admin/screens/system/RetentionTab.tsx` |
| 仪表盘 | 一屏看现状 | 指标带、图、排行，不套框（第 10 节） | `admin/screens/dash/` |

- 从列表里做一件事，按做完要不要留在列表选容器：

| 容器 | 什么时候用 | 宽 |
| --- | --- | --- |
| 确认框 `ConfirmModal` | 只问一句「做不做」；要填原因用 kit `ActionModal` | 400 |
| 弹窗 `ui` 的 `Modal` | 新建、编辑，字段一屏放得下 | `md` 560；字段少用 `sm` 400，带表格或预览用 `lg` 720 |
| 抽屉 `ui` 的 `Drawer` | 对着列表看一条的详情、诊断、筛选，看完还回列表 | 480 |
| 详情页 | 上面「详情页」那几种对象；字段一屏放不下的新建也用整页（`plans/PlanCreate.tsx`） | — |

  弹窗上不再开弹窗（确认框除外）。弹窗宽度先用这三档，内容确实要别的宽度才传数值。

**用户端**

| 模板 | 什么时候用 | 骨架 | 样板 |
| --- | --- | --- | --- |
| 主页面 | 侧栏里的每一项 | 一张主卡（kit `Hero`：这页最要紧的数字或状态，加一个主按钮），下面是行列表（kit `Rows`） | `customer/screens/subs/` |
| 选购与结算 | 挑一样、付钱 | 分段选择、同一种卡片的网格、确认页 | `customer/screens/plans/` |
| 子页 | 从行点进去的详情与记录 | 返回、标题、行列表或对话 | `customer/screens/tickets/` |
| 弹层（kit `Sheet`） | 一步做完的事：填一个值、确认、看一段规则 | 标题、内容、底部主按钮；电脑上居中宽 440，手机上贴底 | `customer/screens/subs/RenameSheet.tsx` |

- 用户端一步能做完的用弹层，要两步以上或要对着看的用子页。
- 登录、注册、找回密码在外框之外（`customer/AuthPage.tsx`、`admin/LoginPage.tsx`），不套上面的模板。
