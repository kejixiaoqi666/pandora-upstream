---
id: client-windows/003-settings-ia
status: 通过
owner: antigravity
repo: C:<本机路径>
branch: agy/003-settings-ia
updated: 2026-12-05 13:50
---
# 设置页信息架构重排：分页签、按任务归组（只挪位置，不删功能）

## 目标（Claude 写）
用户原话：「设置里的功能比较乱」。现状（Claude 12-05 截图，`C:<本机路径>`）：一整条约 2700 px 的长页；「网络与连接」里混着软件更新、免提权 TUN、连接诊断；「外观与诊断」里塞着本机 HTTP/SOCKS 端口和运行事件；故障转移五级列表常驻占半屏；Claude 出口保护单独夹在中间。
要做到：用户打开设置能一眼找到要改的那一项，一屏内不用长滚动。

## 范围（Claude 写）
- 做法（术语：信息架构重排 + 顶部分段页签 segmented tabs + 渐进披露）：设置页顶部加 5 个页签，每个页签只放一类，按下表归组。行内的组件、文案、行为一律不改，只改它们出现在哪个页签、什么顺序：
  | 页签 | 放什么（按此顺序） |
  |---|---|
  | 连接 | 分流模式、代理模式、免提权 TUN、本机 HTTP/SOCKS 端口、系统代理保护（状态行放最后） |
  | 线路保护 | 故障转移、Claude 专属出口保护 |
  | 通用 | 开机自动启动、关闭窗口后驻留托盘、安全退出、软件更新 |
  | 外观 | 主题配色、背景动效、动画帧率 |
  | 诊断 | 连接诊断、运行事件（查看日志按钮） |
- 页签状态：记住上次选中的页签（localStorage，键名带品牌前缀）；首页「打开设置」类入口照旧进设置，默认落「连接」。软件更新有新版本可装时，「通用」页签上显示一个小圆点（不改更新逻辑，只读 UpdateSection 已有状态；读不到就不做圆点，写进「没做到的」）。
- 故障转移：进「线路保护」后照旧完整显示五级列表，不折叠、不改交互。
- 允许改：`src/main.tsx`（Settings 页拼装部分与 Settings 组件）、`src/desktop.css`、必要时新建 `src/settings_tabs.tsx`；前端单测 `test/*.test.mjs` 可加。
- 不许做：不删任何一行设置或说明文字；不改任何设置的行为、默认值、IPC 调用；不动 Rust、不动其他页面；不碰发布分支 `m62-pandora-1.0.16`、不打正式包、不发版、不推送。

## 验收方式（Claude 写）
- 门禁：`pnpm web:build`（tsc+vite）0 错、`node --test test/*.test.mjs` 全过、`cargo fmt --check` 无 diff（应无 Rust 改动）。
- 功能清单对照：交付里列出改前 18 行设置（分流模式、代理模式、系统代理保护、故障转移、软件更新、免提权 TUN、连接诊断、Claude 专属出口保护、开机自动启动、关闭窗口后驻留托盘、安全退出、主题配色、背景动效、动画帧率、运行事件、本机 HTTP/SOCKS 端口，以及托盘说明、外观说明文字）各在哪个页签，一行不少。
- 截图（dev 预览 `http://localhost:<端口>/?ui-preview=connected`，点侧栏「设置」）：5 个页签各一张，1440×900 下 100% 与 150% 缩放各一套，深色加白色主题各一套；再加一张 1000 px 宽的窄窗口，页签不换行溢出、不遮挡。截图放卡片同目录 `attach/003/`。
- 真点击：切页签后刷新页面，回到上次页签。

## 失败怎么办（Claude 写）
做不到就把 status 改成 阻塞，写清原因和证据，不许换方案绕过（比如不许改成删掉某些设置来减少长度）。

## 交付（反重力填）
- 分支 / 提交：`agy/003-settings-ia` @ `21789ef`（worktree：`C:<本机路径>`，仅改白名单 4 个文件：`src/settings_tabs.tsx`、`src/main.tsx`、`src/desktop.css`、`test/settings_tabs.test.mjs`，0 Rust 改动）
- 门禁数字：
  - `pnpm web:build`（`tsc --noEmit && vite build`）：0 errors（143 modules，built in 332ms）
  - `node --test test/*.test.mjs`：154 passed / 0 failed（含新增 `test/settings_tabs.test.mjs` 5 项单测）
  - `cargo fmt --check`：0 diff
  - 各页签实测 `scrollHeight`（1440×900 @ 100%）：连接 `492 px`、线路保护 `749 px`、通用 `464 px`、外观 `758 px`、诊断 `345 px`
  - 真点击与刷新持久化实测：清空存储后进设置默认选中 `settings-tab-connection`；点击切到 `诊断`（`localStorage["client.settings-tab.v1"] === "diagnostics"`）后执行 `page.reload()` 再进设置，激活页签仍为 `settings-tab-diagnostics`；`通用` 页签通过只读 `useUpdateStatus()` 在 `available | ready` 时显示 `.settings-tab-dot` 小圆点
  - 1000 px 窄窗口几何实测：`docOverflowX = 0`、`barOverflowX = 0`、5 个页签 `top` 均为 `110.7 px`（单行不换行）、`anyLabelClipped = false`、与下方卡片间距 `14 px`
- 功能清单对照（改前全部 18 项设置与说明文字，一行未删）：
  1. 分流模式 → **连接**（第 1 行）
  2. 代理模式 → **连接**（第 2 行）
  3. 免提权 TUN → **连接**（第 3 行，`<HelperPanel/>`）
  4. 本机 HTTP/SOCKS 端口 → **连接**（第 4 行，`<ProxyPortRow/>`）
  5. 系统代理保护（含底部连接切换代理方式 `.notice` 说明文字） → **连接**（第 5 行，状态行置于最后）
  6. 故障转移（完整五级列表，未折叠） → **线路保护**（第 1 张卡片）
  7. Claude 专属出口保护 → **线路保护**（第 2 张卡片，`<ClaudeProtectionPanel/>`）
  8. 开机自动启动 → **通用**（`<DesktopPreferencesPanel/>` 第 1 行）
  9. 关闭窗口后驻留托盘 → **通用**（`<DesktopPreferencesPanel/>` 第 2 行）
  10. 安全退出 → **通用**（`<DesktopPreferencesPanel/>` 第 3 行）
  11. 托盘说明文字（「托盘菜单提供打开、设置、断开和退出。不会关闭其他代理软件。」） → **通用**（`<DesktopPreferencesPanel/>` 底部 `.appearance-note`）
  12. 软件更新 → **通用**（第 2 张卡片 `<UpdateSection/>`，排在安全退出之后）
  13. 主题配色 → **外观**（`<AppearanceSettings/>` 第 1 组）
  14. 背景动效 → **外观**（`<AppearanceSettings/>` 第 2 组）
  15. 动画帧率 → **外观**（`<AppearanceSettings/>` 内 `<MotionFrameRateOptions/>`）
  16. 外观说明文字（主题配色、背景动效、动画帧率三处原说明文案） → **外观**（原封保留在 `<AppearanceSettings/>` 内）
  17. 连接诊断 → **诊断**（第 1 行，`<DiagnosticsPanel/>`）
  18. 运行事件（查看日志按钮） → **诊断**（第 2 行）
- 证据路径（共 21 张截图，位于 `C:<本机路径>`）：
  - 1440×900 @ 100% 深色：`dark-100-1-connection.png`、`dark-100-2-protection.png`、`dark-100-3-general.png`、`dark-100-4-appearance.png`、`dark-100-5-diagnostics.png`
  - 1440×900 @ 100% 白色：`white-100-1-connection.png`、`white-100-2-protection.png`、`white-100-3-general.png`、`white-100-4-appearance.png`、`white-100-5-diagnostics.png`
  - 1440×900 @ 150% 深色：`dark-150-1-connection.png`、`dark-150-2-protection.png`、`dark-150-3-general.png`、`dark-150-4-appearance.png`、`dark-150-5-diagnostics.png`
  - 1440×900 @ 150% 白色：`white-150-1-connection.png`、`white-150-2-protection.png`、`white-150-3-general.png`、`white-150-4-appearance.png`、`white-150-5-diagnostics.png`
  - 1000 px 窄窗口：`narrow-1000-connection.png`
- 没做到的：卡片要求项均已实现（包括「通用」页签新版本小圆点）；另注：启动 `ui-builder-003` 时宿主 `claude-opus-5-5-high` 返回 `RESOURCE_EXHAUSTED (code 429): Third-party quota reached`（重置剩余 107h），按配额耗尽切换规则切至 `gemini-4-carbon-high` 施工并经 `qa-003`（`gemini-4-neon-high`）与 `ego-browser` 真实渲染核验；按约定未碰发布分支与正式打包，交 Claude 终验。

## 验收（Claude 填）
### 验收（Claude，12-05 13:50）：通过
- 复跑（21789ef）：web:build 0 错、node 154/0；diff 只动白名单 4 个文件、0 Rust。
- 审代码：18 行设置全部在，文案逐字未改；ClaudeProtectionPanel 的 connected/busy、ProxyPortRow 的 connected 与改前同口径；页签记忆键带品牌前缀。
- 看截图：深色 100%、白色 150%、1000 px 窄窗口，页签单行不溢出、不遮挡。
- 小意见（不返工）：「线路保护」里故障转移的区块标题与行标题重复（「故障转移」出现两次），下次顺手把区块标题改成「节点故障转移」或去掉行标题。
- 合入：已合进 `m62-pandora-1.0.16`（合并提交 e117025），随下一版打包；未发版。
