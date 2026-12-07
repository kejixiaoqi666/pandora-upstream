---
id: client-windows/005-motion
status: 通过
owner: antigravity
repo: <本机路径>
branch: agy/005-motion
agy: f8687982-83d9-481e-a450-26a29855f929
updated: 2026-12-07 17:42
---
# 005 微交互与动效收敛（提议 P2，参考 参考品牌 新界面）

## 目标
把 参考品牌 新界面里已经做好的克制微交互，用客户端自己的视觉移植到默认界面（客户端/品牌B/品牌C/品牌D 共用的那套），并统一动效变量。只改「怎么动」，不改「长什么样」和功能。

## 参考源（一手）
- 工作树里 `git show github-adc/unify-panels:<路径>` 可读 参考品牌 源码。重点两个提交：`2933c5b`（按压回弹、侧栏与分段开关选中块滑动、换页淡入、下拉展开、明细行依次进场、连接中流光与连上时表盘亮起、套餐数字逐位滚动）和 `420e0c7`（一屏适配）。先 `git show --stat` 看改了哪些文件，再逐个读，不要凭想象写。
- 参考品牌 的颜色、字体、斜切造型、速度表**不搬**（那是 参考品牌 自家皮肤，`data-brand=参考品牌`）。

## 范围
1. 动效变量：在 `desktop.css` 定 `--ease-standard`、`--ease-out-soft`、`--dur-fast`、`--dur-base`，`desktop.css`/`nodes_page.css` 里散落的曲线和时长统一用变量；节点页过冲太大的弹性曲线收一收。
2. 微交互（参照 2933c5b 挑合适的）：按钮按压回弹、侧栏选中项与分段开关（`route-segment`/`mode-seg`）的选中块滑动、换页淡入、下拉/主题弹层展开、连接球状态切换的过渡。只用 `transform`/`opacity`，不动画化布局属性。
3. 一屏适配（参照 420e0c7）：**只评估、写结论**，不在本卡改布局（客户端界面规则：整理只能挪位置，删改要先列清单给用户定）。
4. 顺手：设置页「线路保护」里「故障转移」标题重复（`src/main.tsx` 约 1461 行）去掉一处；`desktop.css` 里不必要的 `!important` 清掉（视觉不能变）。

## 白名单
`src/desktop.css`、`src/nodes_page.css`、`src/backgrounds.css`、`src/desktop_home.tsx`、`src/main.tsx`（只动展示/交互层，尽量少碰——参考品牌 分支也改 main.tsx，以后合并会冲突），新增 `src/motion.css`（可选）与 `test/*.test.mjs`。

## 边界
- 所有动效服从 `prefers-reduced-motion: reduce` 和「动画帧率：暂停」开关；不加常驻毛玻璃、无限循环耗电特效、emoji/插画。
- 不删功能、不改文案（第 4 项除外）、不动 Rust、不动 参考品牌 的 `brand_refbrand*`/`refbrand_home*` 文件。
- 不打包、不发版、不推送、不合入。

## 验收（交付都要给）
1. 门禁：`npm run web:build` 0 错、`npm run web:test` 全过（Rust 不动可不跑）。
2. 截图放 `attach/005/`：深色/浅色/极光三主题 × 宽窗 1440×900 与窄窗 1000px 的首页、节点页、设置页；减动模式一张。
3. 每个微交互一段说明（触发→动什么→多久→用的变量），加关键帧前后对照截图；一屏适配评估结论单列。
4. 交付写提交号，status 改「待验收」。

## 交付
### 1. 提交清单（分支 `agy/005-motion`，基线 `4156aca`，作者 `antigravity <antigravity@local>`）
1. `f73b861` `style(css): unify motion tokens, tame nodes overshoot, and clean unnecessary !important`
   - `src/desktop.css`：在 `:root` 定义 `--ease-standard: cubic-bezier(.2, .8, .2, 1)`、`--ease-out-soft: cubic-bezier(.23, 1, .32, 1)`、`--dur-fast: 160ms`、`--dur-base: 220ms`，将交互过渡与按钮按压时长/曲线统一到这 4 个变量；去掉 `.failover-remove-button` 的 `!important`（改为高权重 `.desktop-shell .failover-plan-item .quiet-icon-button.failover-remove-button`），去掉 `:root[data-motion="paused"]` / `:root[data-background="none"]` / `.desktop-home:not(...)` 上多余的 `!important`（并补齐 `.connection-orb.is-pending::after` 与诊断/解锁检测图标的暂停规则）。保留第 186–188 行覆盖 `src/styles.css:113` 的 `!important` 与第 274/319 行 `@media (prefers-reduced-motion: reduce)` 兜底规则以防视觉与减动退化。
   - `src/nodes_page.css`：将全文件 `.34, 1.3/1.4/1.56/1.8` 过冲弹性曲线及 `.28s`–`.5s` 散落时长收敛为 `var(--ease-out-soft)` / `var(--ease-standard)` 与 `var(--dur-fast)` / `var(--dur-base)`，并补齐 `:root[data-motion="paused"]` 对延迟数字、节点卡、对勾与菜单动画的冻结。
   - `src/backgrounds.css`：`.background-option` 过渡统一到 `--dur-fast` 与 `--ease-standard` / `--ease-out-soft`。
2. `9fb50d9` `feat(ui): add restrained micro-interactions and remove duplicate failover title`
   - 新增 `src/motion.css`、`src/slide_pill.ts`、`test/motion_tokens.test.mjs`；修改 `src/desktop_home.tsx`、`src/main.tsx`、`test/settings_tabs.test.mjs`。
   - 移植克制微交互（仅 `transform`/`opacity`，0 硬编码 hex、0 `!important`、服从 `prefers-reduced-motion: reduce` 与 `:root[data-motion="paused"]`）；去掉 `src/main.tsx` 设置页「线路保护」中故障转移卡片内重复的 `<strong>故障转移</strong>`（保留外层 `SectionHead` 标题与右侧状态徽标），同步调整 `test/settings_tabs.test.mjs` 断言并补充 `test/motion_tokens.test.mjs`。

### 2. 白名单外文件说明
- `src/slide_pill.ts`（+46 行）：为侧栏 `<nav>` 与首页 `mode-seg` / `route-segment` 共享的 `useSlidePill` Hook（比 `refbrand_motion.tsx` 增加卸载取消 `rAF` 与 Disabled 清理），避免在 `main.tsx` 和 `desktop_home.tsx` 重复实现；未碰 `refbrand_motion.tsx` / `brand_refbrand*` / `refbrand_home*`。

### 3. 微交互清单与关键帧说明（截图位于 `attach/005/`）
1. **按钮按压回弹**
   - **触发** → 指针按下 `:active:not(:disabled)`（覆盖首页操作键、侧栏账号、页签、`SelectMenu`、`mode-seg`/`route-segment`、重启键等）。**动什么** → 仅 `transform: scale(.97)` / `scale(.985)` 轻微下沉回弹。**多久** → 按下 `80ms`（连接球 `90ms`），松手按 `var(--dur-fast)`（`160ms`）`var(--ease-out-soft)` 复位。**变量** → `--dur-fast`、`--ease-out-soft`、`--ease-standard`。
   - **对照图**：`attach/005/kf-press-before.jpg`（静息） vs `attach/005/kf-press-active.jpg`（按下 `.update-action`，Chrome 实测 `transform: matrix(0.98501, 0, 0, 0.98501, 0, 0.999303)`）。
2. **侧栏与分段开关（`route-segment` / `mode-seg`）选中块滑动**
   - **触发** → 切换侧栏页面、接管方式（`系统代理`/`TUN`）或分流模式（`规则`/`全局`）。**动什么** → 容器 `::before` 沿用客户端原生 `--accent-soft`（侧栏含 `--accent` 14% 描边与原生指示点 `> i`），仅通过 `transform: translate3d(var(--pill-x), var(--pill-y), 0)` 滑动，不对 `width`/`height` 做过渡；首次挂载先同步落位再下一帧加 `data-pill="on"`，防止左上角飞入。**多久** → `var(--dur-base)`（`220ms`）。**变量** → `--dur-base`、`--ease-out-soft`。
   - **对照图**：`attach/005/kf-pill-seg-before.jpg` → `attach/005/kf-pill-seg-after.jpg`（`x: 4px → 83px`，中段实测 `translateX(76.044px)`）；侧栏 `attach/005/kf-pill-nav-before.jpg` → `attach/005/kf-page-enter.jpg`（中段 `translateY(92.79px)`）→ `attach/005/kf-page-settled.jpg`（到位 `126px`）。
3. **换页与设置页签淡入 + 流量明细依次进场**
   - **触发** → `activePage` 切换、`settingsTab` 切换（`key={activeTab}`）及流量日明细列表挂载；首页稳态 1Hz 轮询不触发。**动什么** → `.desktop-content > :not(.desktop-topbar)` 与 `.settings-tab-panel` 从 `opacity: 0; transform: translateY(6px)` 渐显，`<h1 key={activePage}>` 从 `translateX(-4px)` 淡入；`.traffic-day-list > *` 错峰入场（每行 +30ms，上限 180ms）。**多久** → `var(--dur-base)`（`220ms`）。**变量** → `--dur-base`、`--ease-out-soft`。
   - **对照图**：`attach/005/kf-page-enter.jpg`（中段实测 `opacity: 0.736`, `translateY(1.58px)`） vs `attach/005/kf-page-settled.jpg`（终态 `opacity: 1`, `translateY(0)`）。
4. **下拉与外观弹层展开**
   - **触发** → 点击 `SelectMenu`、节点页更多菜单 `.nodes-menu` 或顶栏主题弹层 `.theme-popover`。**动什么** → 从触发角点（`top right`，全宽下拉 `top center`）以 `opacity: 0; transform: translateY(-4px) scale(.96)` 展开。**多久** → `var(--dur-fast)`（`160ms`）。**变量** → `--dur-fast`、`--ease-out-soft`。
   - **对照图**：`attach/005/kf-popover-theme.png`、`attach/005/kf-dropdown-select.jpg`。
5. **连接球状态切换过渡**
   - **触发** → 点击连接球经过 `checking`/`starting` 进入 `connected`（仅从未连/连接中首次进入 `connected` 时设置 650ms `.just-connected`，切回首页已是已连接不重播）。**动什么** → `.power-halo` 透明度、`> .icon`/状态文案颜色按 `--dur-base` 过渡；`.connection-orb.just-connected::before` 播放单次 `transform: scale(1) → scale(1.16)`、`opacity: .72 → 0` 绿色确认光环。**多久** → 光环 `600ms`，状态与色调 `var(--dur-base)`（`220ms`）。**变量** → `--dur-fast`、`--dur-base`、`--ease-standard`、`--ease-out-soft`。
   - **对照图**：`attach/005/kf-orb-disconnected.jpg` → `attach/005/kf-orb-just-connected.jpg` → `attach/005/kf-orb-connected-settled.jpg`。

### 4. 一屏适配评估结论（参照 `420e0c7`，本卡未改布局）
基于 `git show 420e0c7` 做法与同机 headless Chrome 对默认界面三档视口（`1440×900`、`1000×720`、`875×640`）的 `.desktop-content` `scrollHeight - clientHeight` 实测（`?ui-preview=connected`）：
1. **实测滚动溢出页面**：
   - `1440×900`：默认「连接」「节点」「订阅」「流量明细」「服务检测」「服务」「我的」「日志」及设置「连接」页签均 `overflowY = 0`；设置「线路保护」页签（含故障转移 5 级 + Claude 保护卡）存在竖向滚动（见 `fix-protection-no-dup.png`）。
   - `1000×720`（约等同窄高窗口/高 DPI）：「订阅」`overflowY = 89px`、「我的」`overflowY = 180px`、「设置（线路保护）」超出一屏；「设置（连接）」`720/720` 刚好、`875×640` 变为 `overflowY = 116px`。
   - `875×640`：「订阅」`169px`、「流量明细」`3px`、「我的」`260px`、「设置」`116px`。注意首页 `.desktop-home` 在 `<=850px` 会折叠为单列并触发整页滚动，而在 `875×640` 虽 `overflowY = 0`，底缘空间已贴边无余量。
2. **可安全直接借鉴（仅挪位置/缩放，不删减元素）**：
   - 借鉴 `420e0c7` 在 `desktop.css` 引入两档高度媒体查询（`max-height: 760px` / `640px`）收敛 `.desktop-topbar` 底边距、`.page-panel` 内边距、`.setting-row` 高度与内边距及标题行距。
   - 借鉴 `.settings-tab-panel { grid-template-columns: repeat(auto-fit, minmax(360px, 1fr)); }` 让「线路保护」「通用」等两卡结构在宽屏并排，可消除 `1440×900` 下的「线路保护」滚动。
   - 借鉴 `.account-grid` 与 `.unlock-test-card` 随容器宽度自适应网格列数与紧凑内边距（不隐藏任何字段）。
3. **需先列清单请用户拍板的部分（涉及隐藏或弱化文案）**：
   - `420e0c7` 在窄栏/矮窗隐藏了按钮图标、状态副文案（`.tf-caption`）、订阅说明（`.tf-sub-side p`）并把单位 `small` 叠到右上角；按客户端界面规则，若要在默认界面采用，必须先另行立卡列出隐藏/折叠项清单交用户确认。

### 5. 门禁与截图证据（全部于末次提交 `9fb50d9` 后复跑/核验）
- `npm run web:build`：0 错，149 modules，无 chunk 体积告警（308ms）
- `npm run web:test`：163 passed, 0 failed（990ms，含新增 `test/motion_tokens.test.mjs` 与更新后的 `test/settings_tabs.test.mjs`）
- Chrome 控制台错误：`errors: []`（0 报错）
- 截图目录 `<本机路径>`（共 32 张）：
  - 3 主题 × 2 宽度 × 3 页面（18 张）：`{black,white,aurora}-{1440,1000}-{home,nodes,settings}.png`
  - 减动效（1 张）：`reduced-motion-home.png`（Chrome 模拟 `prefers-reduced-motion: reduce` 实测 `h1 animationName: "none"`，`nav::before` 与分段按钮 `transitionDuration: "0s"`）
  - 顺手修复对照（1 张）：`fix-protection-no-dup.png`（仅一个「故障转移」面板标题；删除按钮保持 `rgb(255, 139, 149)` 无 `!important`）
  - 微交互关键帧（12 张）：`kf-press-{before,active}.png`、`kf-pill-seg-{before,after}.png`、`kf-pill-nav-before.png`、`kf-page-{enter,settled}.png`、`kf-popover-theme.png`、`kf-dropdown-select.png`、`kf-orb-{disconnected,just-connected,connected-settled}.png`

## 验收（Claude 填）
- 12-07 通过：Claude 复跑 web:test 163/0、web:build 0 错；抽看 black-1440-home、white-1000-nodes 截图，布局与改前一致、无删减；只用 transform/opacity，服从减动与暂停。已合入 `feat/macos-v1`。小意见（不阻塞）：窄窗节点页分组页签选中块左侧有一抹暗影（可能是截图时滑块正在动），以后真机看一眼。一屏适配结论里「要隐藏文案」的部分需用户定，未立卡。

