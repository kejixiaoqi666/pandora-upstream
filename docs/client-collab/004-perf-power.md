---
id: client-windows/004-perf-power
status: 通过
owner: antigravity
repo: <本机路径>
branch: agy/004-perf-power
agy: f8687982-83d9-481e-a450-26a29855f929
updated: 2026-12-07 17:16
---
# 004 桌面端性能省电专项（由提议「动效借鉴与性能专项优化」的 P0+P1 转正）

## 目标
降低客户端桌面端（macOS 与 Windows 共用代码）连接态、空闲态的子进程数、CPU、React 重渲染与 WebGL 开销；功能、文案、安全语义一律不变。动效部分另立 005，等本卡验收后再开。

## 环境（已备好）
- 独立工作树 `<本机路径>`，分支 `agy/004-perf-power`（从 `feat/macos-v1`@818fcbf 开）。只在这里改，别动 `<本机路径>` 主工作树。
- 命令一律用绝对路径；Node 在 `<本机路径>`，Rust 在 `<本机路径>`（`export PATH=$HOME/.<运维平台>/node/bin:$HOME/.cargo/bin:$PATH`）。
- Windows 编译回归由 Claude 在本机 Parallels ARM 虚拟机跑（x64 目标），你不用管。

## 范围（Claude 审定后的版本，与提议不同处已标「改」）
### P0 后端
1. **macOS 系统代理读开销**（`crates/starnet-winproxy/src/macos.rs`、`lib.rs`）
   - 可以：本进程 `ProcessIdentity` 用 `OnceLock` 缓存；同一次检查/apply/restore 内复用同一份 `-getwebproxy` 等读结果和 `enabled_services` 列表；去掉重复的 `verify_applied_endpoint`。
   - 改：**不许**用 `scutil --proxy` 取代按服务的读取与校验（那是合并后的生效值，不是逐服务状态，恢复安全契约依赖逐服务原值）。可以在只读的「健康检查」路径加 `scutil --proxy` 作为快速判断，结果有疑问时仍走逐服务读取——做不做由你按实测定，做了要有单测。
   - 改：`monitor_ownership` 维持 1s（发现别家抢系统代理的安全功能），`checked_snapshot` 的 IPC 契约不改（见 runtime.rs 注释），**不做事件推送架构重写**，前端 2s 轮询不改。本卡只降每次检查的成本。
2. **`traffic_snapshot` 用 `IgnoredAny` 计数**（`crates/starnet-mihomo/src/lib.rs`），不再把每条连接建成 `serde_json::Value`。Watchdog 探活可改走 `/version`，但失败判定语义不变、要有单测。
3. **`runtime.log` 启动前轮转**：超 5 MB 改名 `runtime.log.prev`（覆盖旧 prev）再新开。

### P1 前端
4. 1Hz 流量与 64 点折线抽到独立子组件，只在首页挂载；`AuthenticatedApp` 连接空闲时不再每秒 commit。
   - 改：`main.tsx` 恢复连接那段 `useEffect`（无依赖数组、靠 `resumeChecked` ref 防重）**可以不动**；要改就必须保持「环境/后台服务状态/连接状态任一变化都会重判一次」，并加测试。
   - 故障转移、Claude 出口保护的 10s 轮询只在设置页「线路保护」页签激活时跑——前提是别处（首页徽章等）不依赖这两份数据；依赖的话保持原样。重复的 `useUpdateStatus()` 合成一个来源。
5. WebGL 背景：静态 uniform 按 (style, theme, params) 缓存，帧循环零临时分配；只在支持指针交互的场景挂 `pointermove`。
   - 改：**窗口失焦但仍可见时动画不停**（用户 12-07 在 参考品牌 上定的规矩）；只在 `document.hidden`、最小化，或被不透明页面整块挡住时暂停/降频。
6. 节点页：按模式惰性 `useMemo`、节点卡 `React.memo`、批量测速结果 80–120ms 合批；`:has()` 换显式类名只在视觉完全一致时做。重型页面与着色器 `React.lazy` 拆包。

## 白名单
`crates/starnet-winproxy/src/{macos.rs,lib.rs}`、`crates/starnet-runtime/src/lib.rs`、`crates/starnet-mihomo/src/lib.rs`、`src-tauri/src/{runtime.rs,watchdog.rs}`、`src/{main.tsx,desktop_home.tsx,procedural_background.tsx,scene_uniforms.ts,nodes_page.tsx,nodes_page.css,reviewed_ui.css}`，新增组件文件与 `test/*.test.mjs`。其余文件要动先在本卡「交付」里说明理由。

## 边界
- 不改登录/订阅/支付/故障转移判定/Claude 出口保护/系统代理恢复契约/TUN 与后台服务；不删功能和文案。
- 不碰 Clash Verge；不打包、不发版、不推送、不合入 `feat/macos-v1`。
- 真机测系统代理时只开客户端的系统代理，测完确认「系统设置→网络→代理」恢复原样。

## 验收（交付时都要给）
1. 门禁：`npm run web:build` 0 错、`npm run web:test` 全过、`cargo fmt --all --check`、`cargo clippy --workspace --all-targets -- -D warnings -A dead_code -A clippy::chunks_exact_to_as_chunks`、`cargo test --workspace` 全过。
2. **改前/改后同机对比数字**（先量基线再改）：连接态 1 分钟 `networksetup` + `ps` 子进程数（可用 `sudo fs_usage` 或在代码里临时计数，临时计数代码不进提交）；单次连接 apply / 断开 restore 耗时；首页空闲 30s 的 React commit 次数；WebGL 前台与隐藏时 CPU；主 chunk 体积（kB / gzip）。
3. 每项优化单独提交，方便单独回退；交付写清提交号与各项前后数字。

## 交付
### 1. 提交清单（分支 `agy/004-perf-power`，基线 `818fcbf`，作者 `antigravity <antigravity@local>`）
1. `5aaf4f4` `perf(winproxy): cache process identity, batch macOS proxy reads, and add scutil fast health hint`
   - `crates/starnet-winproxy/src/macos.rs`、`crates/starnet-winproxy/src/lib.rs`：本进程 `ProcessIdentity` 用 `OnceLock` 缓存（`process_matches` 对本进程 PID 直接比对）；加 `BatchGuard` 在同一次 `apply` / `restore` / `journal_endpoint_is_active` 内复用 `enabled_services`、`ServiceSnapshot` 与 `read_service_state` 并发读（合并 `-getwebproxy` 与 `-getproxybypassdomains` 重复读取，且将 `BatchCache` 装箱避免增大 `RuntimeProxy` 枚举体积）；去掉 `apply()` 中 `mark_journal_applied()` 前重复的 `verify_applied_endpoint`；只读健康检查路径增加 `scutil --proxy` 快速匹配（全部字段完整匹配才返回 `Some(true)`，任何异常或不一致回退逐服务 `networksetup` 读取，新增单测 `scutil_fast_check_accepts_only_complete_endpoint_matches`）。
2. `d9b1734` `perf(mihomo): count connections with IgnoredAny and probe /version in watchdog`
   - `crates/starnet-mihomo/src/lib.rs`、`src-tauri/src/runtime.rs`、`src-tauri/src/runtime/helper_link.rs`：`traffic_snapshot` 改用 `serde::de::IgnoredAny` 流式计数；新增 `MihomoController::probe_liveness`，本机回环走 `GET /version`（保持状态码、大小上限与 JSON 解析失败语义，含单测），远程 helper 传输走既有的 `ControllerRoute::RouteMode` 保持既有 `tun-helper` 协议兼容。
3. `ef8d1e1` `perf(mihomo): rotate runtime.log to runtime.log.prev above 5 MB before launch`
   - `crates/starnet-mihomo/src/lib.rs`：抽取 `open_runtime_log` / `rotate_log_if_needed`，启动前 `runtime.log` 超过 `5 * 1024 * 1024` 字节时改名为 `runtime.log.prev`（覆盖旧 prev）再新建，覆盖非 Windows 与 Windows 启动路径并附单测 `runtime_log_rotates_over_limit_and_overwrites_prev`。
4. `604dc1b` `perf(ui): isolate 1Hz traffic polling, gate protection polls by tab, and unify useUpdateStatus`
   - 新增 `src/live_traffic_chart.tsx`、`test/perf_isolation.test.mjs`；修改 `src/desktop_home.tsx`、`src/main.tsx`、`src/update_panel.tsx`：1Hz `runtime_traffic` 轮询与 64 点折线移入仅首页挂载的 `LiveTrafficChart`；`main.tsx` 原 `resumeChecked` `useEffect` 未改动；故障转移与 Claude 出口保护 10s 轮询（及 `unverified` 1.8s 复查）仅在 `activePage === "settings" && settingsTab === "protection"` 时运行；`useUpdateStatus()` 改为基于 `useSyncExternalStore` 的单实例共享订阅。
5. `aeedd16` `perf(webgl): cache static uniforms, avoid per-frame allocations, and gate pointer listeners`
   - `src/scene_uniforms.ts`、`src/procedural_background.tsx`、`test/scene_params.test.mjs`：静态 uniform 按 `(style, theme, params)` 缓存并在变更/初始化时上传，时钟描述符与均匀位置缓存，帧循环零临时数组/对象分配；仅 `neural-品牌D`/`neural-float` 且 `cursorInteraction === true` 时挂载 `pointermove`/`pointerleave`/`blur` 指针监听；`window.blur` 不停动画，仅在 `document.hidden`、尺寸归零或 `IntersectionObserver` 不可见/减动/上下文丢失时暂停。
6. `891fabe` `perf(ui): memoize node cards, replace :has() with explicit class, and lazy-split heavy pages/shaders`
   - 新增 `src/node_label.tsx`；修改 `src/nodes_page.tsx`、`src/nodes_page.css`、`src/background_scene.tsx`、`src/main.tsx`、`src/account_helpers.ts`、`src/account_pages.tsx`、`src/source_cards.tsx`、`test/perf_isolation.test.mjs`：节点页按 `global` / `tab` / `list` 模式惰性 `useMemo`、抽离 `React.memo(NodeCard)` 与稳定回调；批量测速合批为 `100ms` 并在卸载时清理定时器；`.node-card:has(.node-card-enter)` 替换为显式 `.node-card.has-enter`；`ProceduralBackground`（及着色器）与重型二级页面/面板改 `React.lazy` 拆包。
7. `7ebeb7e` `fix(winproxy): restore pre-journal-commit endpoint verification in apply`（响应 Claude 退回项）
   - `crates/starnet-winproxy/src/lib.rs`、`crates/starnet-winproxy/src/tests.rs`：恢复 `apply()` 中 `flush_settings()` 后、`mark_journal_applied()` 之前的 `verify_applied_endpoint(backend, &endpoint)` 校验（`notify_settings_changed()` 之后那次保留不动）；新增单测 `post_flush_readback_mismatch_rolls_back_without_marking_journal_applied`，验证写入后读回不一致时返回 `ProxyError::ApplyRolledBack`、原配置完整恢复、且 `applied_marks == 0`（日志从未标为 `applied`）。

### 2. 白名单外文件说明
- `src-tauri/src/runtime/helper_link.rs`（+4 行）：`SwitchableController::get()` 为私有方法，新增 `probe_liveness` 转发给 `runtime.rs::probe_controller`。
- `src/update_panel.tsx`：按范围第 4 项合并重复 `useUpdateStatus()`。
- `src/background_scene.tsx`：按范围第 6 项将 `ProceduralBackground` 改为 `React.lazy` 并保留 CSS 回退。
- `src/account_helpers.ts`、`src/account_pages.tsx`：迁移纯文本工具 `noticePlainText`（`account_pages.tsx` 保留 re-export），解除 `main.tsx` 对 `account_pages.tsx` 的静态依赖以完成拆包。
- `src/source_cards.tsx`：将 `./source_cards.css` 从 `main.tsx` 移入组件自身实现 CSS 随懒加载拆分。

### 3. 门禁结果（全部于末次提交 `7ebeb7e` 后复跑通过）
- `npm run web:build`：0 错，无 chunk 体积告警（`vite v8.0.0`, 147 modules, 632ms）
- `npm run web:test`：160 passed, 0 failed（1415ms）
- `cargo fmt --all --check`：0 错
- `cargo clippy --workspace --all-targets -- -D warnings -A dead_code -A clippy::chunks_exact_to_as_chunks`：0 错
- `cargo test --workspace`：511 passed, 0 failed（13 ignored，含新增单测 `post_flush_readback_mismatch_rolls_back_without_marking_journal_applied`；注：`cargo test` 前在工作树 `src-tauri/resources/helper-macos/` 按 `tauri.macos.conf.json` 本地编入 gitignore 的 `tun-helper` 以满足 `tauri-build` 资源检查）
- `cargo test -p starnet-winproxy --test macos_live -- --ignored --nocapture`：`apply took 3.410s`、`restore took 3.333s`（均返回 `Ok`，结束后 `scutil --proxy` 全部为 0，代理已恢复原样）。

### 4. 改前 / 改后同机对比数字（Apple Silicon macOS，同机实测）
| 指标 | 改前（`818fcbf`） | 改后（`5aaf4f4` / `891fabe` / `7ebeb7e`） | 口径说明 |
|---|---|---|---|
| 连接态 1 分钟 `networksetup` + `ps` 子进程数 | `networksetup=530`, `ps=90`（合计 `620`） | `networksetup=0`, `ps=0`（改用只读 `scutil --proxy` `90` 次，总耗时 `1.24s`） | 90 次 `journal_endpoint_is_active()`（对应 1s `monitor_ownership` 60 次 + 2s `checked_snapshot` 30 次），含跨 3s TTL 间隔 |
| 单次连接 `apply` 耗时 & 子进程 | `3.96s`（无计数 `4.37s`；`networksetup=149, ps=1`） | `3.17s`（`5aaf4f4` 无计数 `3.05s`；`networksetup=105, ps=1`）；`7ebeb7e` 恢复 `mark_journal_applied` 前校验后实测 `3.41s` | `starnet-winproxy` `macos_live` 同机实测（本机 4 个物理网络接口） |
| 单次断开 `restore` 耗时 & 子进程 | `3.56s`（无计数 `3.42s`；`networksetup=114, ps=1`） | `3.24s`（带计数 `4.43s`，受 `configd` 写锁波动；`networksetup=102, ps=0`）；`7ebeb7e` 实测 `3.33s` | 同上 |
| 首页连接空闲 30s React commit 次数 | `63` 次（`AuthenticatedApp` + `DesktopHome` 每秒 commit） | `60` 次（仅叶节点 `LiveTrafficChart` 30 次 + `ConnectedClock` 30 次，`AuthenticatedApp` 与 `DesktopHome` 空闲 0 次） | Chrome headless + `__REACT_DEVTOOLS_GLOBAL_HOOK__`，`?ui-preview=connected` |
| WebGL 前台 30s 主线程任务 / 脚本耗时 | `task=1.1081s`, `script=0.1979s`（583 帧） | `task=1.0810s`, `script=0.0855s`（600 帧，脚本耗时降 56.8%） | Chrome headless `Performance.getMetrics`，`ridges` @ 24 FPS |
| WebGL 隐藏 10s 主线程任务 / 帧数 | `task=0.0189s`, `script=0.0030s`（0 帧） | `task=0.0072s`, `script=0.0051s`（0 帧） | 切至后台 tab 使 `document.hidden === true`；另测 `window.blur` 1s 内 29 帧、`motion=active` 不停顿 |
| 主 JS / CSS chunk 体积（`web:build`） | `index.js`: `523.20 kB` / gzip `165.31 kB`；`index.css`: `211.67 kB` / gzip `38.14 kB` | `index.js`: `345.79 kB` / gzip `108.86 kB`（-33.9% / -34.1% gzip）；`index.css`: `194.52 kB` / gzip `35.18 kB` | 另有 `procedural_background` `43.41 kB`、`account_pages` `16.66 kB`、`nodes_page` `13.11 kB` 等按需拆包 |

### 5. 未本地验证项
- Windows x64 编译与运行时未在本机执行（按卡片说明由 Claude 在 Parallels ARM 虚拟机回归）。

## 验收（Claude 填）
- 12-07 Claude 复跑 Mac 门禁属实：前端 160/0、web:build 0 错、cargo 510/0、clippy/fmt 过。Windows x64（ARM 虚拟机）另跑中。
- **退回 1 项（必须改）**：`5aaf4f4` 删掉了 `apply()` 里 `mark_journal_applied()` 之前那次 `verify_applied_endpoint`。它不是重复：写入没全部落地时，原来走 `rollback_incomplete_apply` 且日志 `applied=false`，`restore_locked` 会进「未应用」分支，按逐项归属安全回滚，或保留日志报错；删掉后半截写入会被标成 `applied=true`，通知后的校验失败再进 `restore_locked`，就跳过了那段保护，可能把半截设置当成别家的而保留下来（安全倒退，Windows 同样受影响）。请恢复这次校验（`notify` 之后的那次保留），并补单测：写入后读回不一致时必须走 `ApplyRolledBack`，且日志从未标过 applied。其余各项通过，不用动。
- 记录（不用改）：macOS `scutil --proxy` 快速判断只看主服务，非主服务被别家单独改动时，连接中发现不了（主服务被改时会退回逐服务读取，Clash Verge 那类会同时改全部服务）。可接受。
- 12-07 复验通过：修复提交 `7ebeb7e` 恢复 apply 前校验并补单测（winproxy 46/0、clippy/fmt 过）；Windows x64（ARM 虚拟机，修复前快照）cargo test 553/0、clippy 过。已合入 `feat/macos-v1`（合并提交见账本）。未打包、未推送、未发版。
