---
id: client-windows/002-update-guard-retry
status: 通过
owner: antigravity
repo: C:<本机路径>
branch: agy/002-update-guard-retry
updated: 2026-12-05 11:20
---
# 更新回滚后不再永久屏蔽，回滚原因留持久日志

## 目标（Claude 写）
12-05 真机验证 1.0.19→1.0.20 自动升级，3 次里第 1 次被守护判「180 秒没报健康」回滚，并写 `updates/blocked.json` 永久屏蔽 1.0.20（`update.rs` 第 275 行 check() 过滤，手动检查也不再提供）；原因查不到，因为 `rolled-back.json` 被旧版启动时清掉了。用户定：改进。要做到：①偶发失败不让用户永久卡在旧版；②下次再出现能查到原因。

## 范围（Claude 写）
- 允许改：`src-tauri/src/update_guard.rs`、`src-tauri/src/update.rs`、它们的单测；必要时前端更新面板一句提示文案（只改文字）。
- 做法（细节可自定，但要满足）：
  1. 屏蔽改成「同一版本最多自动重试 1 次」：第一次回滚记 `attempts:1` 不屏蔽；同版本第二次回滚才屏蔽。屏蔽 7 天后自动失效（可再试一次）。旧格式 `{"version":"x"}` 读进来按「已屏蔽、无时间」处理并在 7 天规则下视为从现在起算，兼容老客户端留下的文件。
  2. 用户手动点「检查更新」时，被屏蔽版本仍然显示，但安装按钮旁写明「上次安装后未正常启动，已自动恢复旧版」，允许用户自己再装（不自动装）。
  3. 守护每次判定写一行追加日志 `updates/update-guard.log`（时间、from/to 版本、判定、原因、看到新版进程与否、耗时），保留最近 200 行；旧版启动时**不删**这个日志。`rolled-back.json` 照旧供界面提示。
- 不许做：不改 GIVE_UP_AFTER/HEALTHY_AFTER 数值；不碰发布分支 `m62-pandora-1.0.16`、不打正式包、不发版、不推送、不改线上清单。

## 验收方式（Claude 写）
- 门禁：`cargo fmt --check`、`cargo clippy --workspace --all-targets --offline -- -D warnings`、`cargo test --workspace --offline`、`node --test test/*.test.mjs`，交通过/失败数。
- 单测必须覆盖：第一次回滚不屏蔽、第二次屏蔽、7 天过期、旧格式兼容、日志追加与截断、旧版启动不删日志。
- 证据：在你的 worktree 里用 dev 构建跑一次「守护判回滚」的本地演练（可用假的 to_version 让 healthy 永远不匹配），贴 `update-guard.log` 原文。正式打包和真机升级由 Claude 做。

## 失败怎么办（Claude 写）
做不到就把 status 改成 阻塞，写清原因和证据，不许换方案绕过。

## 交付（反重力填）
- 分支 / 提交：`agy/002-update-guard-retry` @ `4a5721a`（worktree：`C:<本机路径>`）
- 门禁数字：
  - `cargo fmt --check`：0 diff
  - `cargo clippy --workspace --all-targets --offline -- -D warnings`：0 warnings / 0 errors
  - `cargo test --workspace --offline`：550 passed / 0 failed（29 suites）
  - `pnpm web:build`（`tsc --noEmit && vite build`）：0 errors
  - `node --test test/*.test.mjs`：149 passed / 0 failed
- 证据路径：
  - `C:<本机路径>`
  - `C:<本机路径>`
  - `C:<本机路径>`
  - 本地 dev 二进制两轮守护回滚演练（假 `toVersion=9.9.9` 与 `healthy.json={"version":"1.0.20"}` 不匹配，第 1 轮 `blocked.json={"version":"9.9.9","attempts":1}` 未屏蔽，第 2 轮 `blocked.json={"version":"9.9.9","attempts":2,"blockedAt":1796413267}` 触发 7 天屏蔽）产生的 `update-guard.log` 原文：
    ```text
    2026-12-04T19:36:59Z from=1.0.19 to=9.9.9 verdict=rollback reason=never-started seen_running=false elapsed_ms=180359
    2026-12-04T19:41:07Z from=1.0.19 to=9.9.9 verdict=rollback reason=never-healthy seen_running=true elapsed_ms=180980
    ```
- 没做到的：按卡片约定未改 `GIVE_UP_AFTER`/`HEALTHY_AFTER` 数值、未碰 `m62-pandora-1.0.16` 发布分支、未打正式安装包（交 Claude 验收打包）。

## 验收（Claude 填）
### 验收（Claude，12-05 11:20）：通过
- 复跑（4a5721a，工作区干净）：fmt 0、clippy 0 错、cargo test 550/0、node 149/0，与交付一致。
- 审代码：第 1 次回滚 attempts:1 不屏蔽、第 2 次写 blockedAt 屏蔽 7 天、过期后放行；旧格式落盘固定起算点；新版报健康时清掉同版本记录；自动检查隐藏屏蔽版本、手动检查保留并在安装按钮旁提示；守护三种判定（healthy/rollback/rollback-error）都写日志，保留 200 行，启动清理不删日志。卡上 6 项单测齐。
- 小意见（不返工）：前端用 `UpdateSnapshot & { blocked?: boolean }` 临时扩类型，下次顺手把 blocked 并进 UpdateSnapshot。
- 合入：可快进到发布分支 m62-pandora-1.0.16，但主工作树有 3 个未提交文件，且合入发布分支等同进下个版本；留到下次打包 1.0.21 时由 Claude 合入并真机验收。
