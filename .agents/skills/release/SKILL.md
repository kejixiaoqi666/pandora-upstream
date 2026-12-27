---
name: release
description: Pandora 发版、升级生产、打标签、部署面板与节点、发布后通知与回滚。也用于发布演练、验证发布包与 get.sh 安装。
---

# 发版

面板发版全自动：`dev` 上的 CI 跑完，`auto-release.yml` 跑 `release.sh plan`、`ship`，快进 `main`、打 `v*` 标签；`release.yml` 再核一次绿灯闸、编双架构包、建 Release；Release 出来后 `auto-release.yml` 跑 `handoff` 并签名认领 `prod-claim/<版本>-1`；面板机的拉取定时器验签后自己升级，`Panel receipt` 验签回执写 `prod/` 或 `prod-failed/`。节点不经发版，由面板自己收敛（第 4 节）。从推送 dev 到生产首次就绪中位约 10 分钟；dev CI 全绿之后的分段中位是出包约 2 分钟、Release 到面板机认领 33 秒、认领到升级单元启动 22 秒、启动到就绪 13 秒、就绪到 `prod/` 55 秒，`python3 tools/deploy-timing/timing.py -n 10` 看最近几次。

要不要出包、排不排队、交哪一版、夜里通不通知都由 `release.sh` 的退出码定（`plan`、`ship`、`handoff`、`quiet`），agent 与 workflow 只照退出码办。

## 谁确认

- **出包、升级、回滚都不问人。** 检查绿了就出包、升级，夜里也一样；保护在发布前的检查和升级脚本里，不在确认里。顺利上线不通知任何人；回滚、交运维（`deploy.sh` 退出码 2、3）、复查有告警时 `notify_user`。北京时间 23:00 到 08:00 顺利上线连人工升级也不通知（`release.sh quiet` 打印「通知：夜里」），出事照发。
- **要本人在 prod-guard 弹框里按的**：手动退迁移的回滚（`PANDORA_UPGRADE_CONFIRM_DOWN=1`）、恢复旧备份、删远端标签或 Release。
- **程序直接拒绝的**：带不在事务里、没在 `panel/db/NOTX-VERIFIED` 登记验证的迁移（CI 的 `migrations-notx.sh` 让 dev 变红；漏网的由 `handoff` 记 `prod-failed/`、不交）；回滚兼容检查没过、出错或 `panel/db/ROLLBACK-BREAKING` 命中基准（`release.yml` 不出包，按 new-migration 分版上线）；迁移对账 `mismatch` 或 `needs-confirmation`（`upgrade.sh` 拒绝，照 prod-ops「迁移对账」只读核对）；带 `PANDORA_MIGRATIONS_VERIFIED`、绕过健康闸或不带计划的 `deploy.sh upgrade`（prod-guard 拒绝）。
- **只改不影响发布包的说明、skill、测试、CI** 不出 Release（`plan` 退出码 3，清单是 `release.sh` 的 `NO_RELEASE_PATHS`），下一个真改动一并带上。

## 一次只有一版在路上

比生产新、还在出包或已发布还没有结果的 `v*` 在路上时，`plan`、`ship` 退出码 4，不打新标签。它有结果后 `Panel receipt` 写 `prod/` 时派发 `Auto release`，取那一刻最新的绿提交，期间推进 dev 的提交并进这一版。原因：每个发布包记着出包时生产在跑的程序（礼品卡闸核它），几版同时在途只能逐版出包、逐版升，推得密时队只涨不消（12-24 实测排在后面的版本 24 到 87 分钟才上线）。

版本号是 `v<年>.<月>.<Unix 秒>`，只往前走。回报和通知里的版本号读 origin 上实际的标签（`release.sh version <提交>`，或 `ship` 最后打印的 `version <版本>`），不抄 `plan` 算出的号。

## 自动发版

`auto-release.yml` 在 dev 的 CI 跑完、Release 跑完、每 30 分钟和手动触发（`gh workflow run auto-release.yml -R shiheishan/pandora`）时跑，`concurrency` 组 `auto-release` 保证同时只有一个。开关是 dev 上 `.github/auto-release.env` 的 `AUTO_RELEASE=on`；`release.sh auto` 退出码 0 表示开着。

1. 用 GitHub App 的短期令牌（只有本仓库 contents 与 workflows 写权限）检出 dev，跑 `plan`：0 就 `ship`；3、4 只记摘要；1（CI 红、绿灯闸没过）记一条警告，由推那个提交的改动线程修（verify skill）。
2. 同一次运行接着 `handoff`：最新 Release 还没交、没有别的升级在进行时打印 `handoff <版本> <提交>`，`panel-pull/sign.sh` 核来源证明后签 `prod-claim/<版本>-1`。要仓库变量 `PANEL_PULL=on`。
3. `PANEL_RECEIPT=on` 时首次签发派发目标版本快查：最多等 20 分钟读回执，验签后写结果标签；写了 `prod/` 再派发下一次 `Auto release`。

回滚兼容检查：每次会出 Release 的 dev 推送，`Rollback compat` 都用预测的回滚基准（`release.sh predicted-base --pending`：在路上的那一版，没有就是生产那一版）的程序在新库上实跑，凭据给出包时复用（`release-proof.sh`，基准、架构、摘要都对上才复用，否则在 `release.yml` 里整套重跑，各架构约 4 分钟）。`ship` 打印 `preverify dev` 时 `preverify` job 对刚打标签的这一版补验一次，让下一版出包能复用。标签打在最后一个改了发布输入、编过候选的提交上，`main` 照样快进到最新绿提交。

App 私钥只在 environment `auto-release` 里（部署分支只许 `main`、`dev`）。workflow_run 与定时只跑 `main` 上的 auto-release.yml，所以改了它要等下一个 Release 带上 `main` 才生效。

## 1. plan：挑提交、出摘要（只读）

```bash
bash .agents/skills/release/release.sh plan            # 或 plan <提交>
```

从 dev 最新的推送头往回找第一个过绿灯闸（`.github/scripts/release-gate.sh`，与 `release.yml` 同一个）的提交：上一个 Release 以来 dev 各 workflow 最近一次都绿、有覆盖节点端代码的 ARM64 race。最新的还没跑完就发前一个绿的；都不过时打印原因（红了按 ci-triage skill 修，ARM64 没跑用 `gh workflow run pandora-native.yml --ref dev` 补）。退出码 0 有可发的，4 已排队，3 没有新东西，1 出错或被拦（含这个提交已打过标签、`release.yml` 失败了：不再给它打新号）。摘要里有版本号、提交列表、新迁移、走 upgrade 还是 install、DB-IP 钉过期（直接阻断，换钉见 RUNBOOK 第 20 章）。

改了热路径的，发版说明写改前改后的数字（`perf-compare.yml`）或「没比」。

## 2. ship：推 main 与标签

```bash
bash .agents/skills/release/release.sh ship <提交> <版本>    # plan 最后一行原样照抄
gh run watch <run-id> --exit-status                       # ship 打印的 run，中位约 2 分钟
```

`ship` 再判一次排队，`git push --atomic` 带 `main` 的租约一次推 `main` 快进、`v*` 标签与 `rel-claim/<提交>`（几路同时到只推得上一路，另一路退出码 4），打印 `version <版本>` 与 `release.yml` 的 run。打印了 `preverify dev` 就 `gh workflow run rollback-compat.yml -R shiheishan/pandora --ref dev`。不能快进时拒绝：有人直接往 `main` 提交过，先合回 dev 再从新的绿提交发。run 绿了 `gh release view <版本> --json assets --jq '.assets | length'` 应是 8。

## 3. 升级生产并复查

自动发版下升级不经任何线程：面板机拉取认领、出计划、`upgrade.sh` 升级，结局经回执与心跳回来。只有两种情况在运维项目 `xiaobai/pandora-ops` 开线程（要生产凭据，prod-ops skill「在哪个项目里做」）：值班插件为 `stuck`、`unclaimed` 开的接手线程，和 xiaobai 在运维线程里说「发版」。

升级状态只在 origin 的附注标签里：`prod-claim/<版本>-<n>` 已交给升级（签名拉取是 `-1`，线程用 `release.sh claim` 认领，接手时 n 递增），`prod/` 已上线，`prod-failed/` 失败、回滚、被拒或不上线。标签普通推送，不移动、不删。远端还留着 12-19 之前的 `prod-start/`、`prod-guard/`、`prod-wait/`、`freeze/`，脚本不再读。

### 在运维项目里

1. `bash <(git show origin/dev:.agents/skills/release/release.sh) claim <版本> <本线程链接>`：退出码 4 别人在升、3 已有结果，回一句就停。本线程先前认领过的再跑直接成功。
2. `deploy.sh status`（prod-ops）看生产实际版本，`release.sh diff <生产版本> <版本>` 出摘要。末行「迁移升级」：
   - 「直接升，只换程序回滚」：发布包的 `PANDORA_ROLLBACK_SWAP_FROM` 就是生产那一版，出事换回旧程序、不退迁移。
   - 「按顺序先升 <版本>」：生产跳过了版本，目标验证的不是生产那一版，或目标记的恢复程序不是生产在跑的（礼品卡闸会拒）。升那一版，结果标签与通知都按实际升的那一版，升完再对下一个出摘要。
   - 「直接升，回滚要退迁移」：例如走 install 且迁移有变化。就绪前失败可自动退本次迁移；就绪过就不自动退，退出码 3 交运维。
   - 「不上线」：打 `prod-failed/<版本>`，在开发项目开修复线程补 `NOTX-VERIFIED` 登记与验证用例（不改已发布的迁移），`notify_user`。
3. `prod-upgrade.sh plan panel <版本>` 出计划，接着 `prod-upgrade.sh apply <计划号>`（prod-ops「升级入口」）。按退出码：
   - 0：打 `prod/<实际版本>`，跑 `check.sh` 对照升级前，照夜里规则报版本、用时、迁移与异常，再触发下一次（`gh workflow run auto-release.yml -R shiheishan/pandora`，失败不重试）。
   - 2、3：照 prod-ops「发布后复查」处置，打 `prod-failed/<版本>`（已有的 `prod/` 保留），`notify_user`，再照下面通知改动的线程。
   - 4：变更冲突，一分钟后重试。8：包或生产版本变了，重新出计划。SSH 断线时 `deploy.sh wait <原单元名>` 取最终结果，不重新发起。

**通知改动的线程**：只在打 `prod-failed/` 时。`release.sh threads <旧基准> <那个版本>` 列出这一段提交的跟进线程（`Amp-Thread-ID` 尾注），各发一句「<版本> 升级失败或回滚了：<原因>，请复核当前生效版本」；找不到或已归档就跳过。顺利上线不通知，改动线程照 verify skill「合进 dev 之后」自己查 `panel-status`。自动路径上 `handoff` 记「不上线」、`Panel receipt` 记失败时都不发消息，由改动线程查到 `failed` 后照 verify skill 处理（不上线的就是补登记的修复线程）。

### 兜底：接手

`release-watch.yml`（探测站每 30 分钟派发）只读地算两件事：交给升级 30 分钟还没有结果（`stuck`），最新 Release 出包超过 60 分钟没人接（`unclaimed`）。探测站推值班 webhook，值班插件在运维项目开线程照这里做。

1. 先 `notify_user` 说哪一版交升级断了、在接手（夜里也发）。
2. `unclaimed`：`release.sh handoff`（说明写本线程链接），退出码 0 才照「在运维项目里」做。
3. `stuck`：连上面板机，查最新 `prod-claim/<版本>-<序号>`。认领者是线程时先用 get_thread_status 和 list_schedules 确认它已停且没有恢复日程，再给接手命令单次设 `PANDORA_STOPPED_CLAIM=prod-claim/<版本>-<序号>`，跑 `release.sh claim <版本> <本线程链接> --takeover`。还在跑或查不清就不接手。退出码 3 提示已升级成功就核对后只补结果；4 提示未确认就查原单元，续做优先。
4. 认领成功后用 `deploy.sh status` 与原单元的结论核实生产实际版本：已升上的照实补结果标签，没升的照「在运维项目里」做，不与原操作并行。查 `Auto release`、`Panel receipt` 的运行记录找原因，在开发项目开修复线程，写进收尾的 `notify_user`。

面板机拉取遇到升级「忙」（4）或「计划变了」（8）时会卡到认领过期，靠这里接手（拉取脚本不随发版更新，见 prod-ops「面板机上的拉取脚本与定时器」）。

## 4. 节点版本

面板发版只把节点包带到面板机上，节点端代码改了才有更高的序号；跟随开着时它自动成为目标，面板每分钟收敛：先升一台试点，稳定满 10 分钟后按 1 + 4 ×（已稳定台数）放开，同时在途至多 8 个，失败退避重试，凭硬证据停发。节点自己判断能不能切（上一代没排空、资源不够就暂缓）。发版和升级线程不出节点计划、不等节点。看进度、停发了怎么查和放行、关掉、单台退回在 prod-ops「节点在线升级」，规则在 `.agents/rules/module-fleet.md`「收敛」。改了节点端的线程自己跟到生产（verify skill「合进 dev 之后」）。

## 演练与实装验收（按需）

- 演练：`gh workflow run release.yml --ref <分支> -f version=v0.0.0-dryrun`，只构建、上传 artifact，不建 Release。改过 `release.yml`、`build-release.sh`、`get.sh` 时先演练一次。
- 实装验收要一台全新的 Linux 机器：`curl -fsSL https://github.com/shiheishan/pandora/releases/download/<版本>/get.sh | sudo bash`，看 `systemctl status pandora-serve pandora-worker`、`pandora migrate status`、两个前端、节点接入。没有机器就以 CI 的 `panel-deploy.yml` 与 release workflow 为证据。
- 部署者核来源证明：
  ```bash
  gh attestation verify pandora-panel_<版本>_linux_amd64.tar.gz --repo shiheishan/pandora \
    --signer-workflow shiheishan/pandora/.github/workflows/release.yml --source-ref refs/tags/<版本>
  ```

## 发错了怎么办

- **绿灯闸没过、偶发失败**：等没跑完的 workflow 或补跑 ARM64，在同一个 run 上 Re-run failed jobs，不重打标签。
- **`release.yml` 失败、没出 Release**：在 dev 上往前修，绿了下一次 `plan` 取新号。旧标签留着不碍事；删它要本人按钮。
- **Release 有问题**：不覆盖附件、不重用版本号，发新版本；严重的把坏版本改成 prerelease（能改回，直接做）。已发布的迁移文件不能改（`migrations-frozen.sh`）。
- **部署者要回退**：不用 `get.sh` 装旧版本（旧程序遇到更高号迁移不报错）。用 `deploy.sh install <旧版本>`，它先用当前程序退迁移再装旧包，见 RUNBOOK 第 21 章。

## 仓库设置（在本仓库以外，交给用户）

自动发版要一个 GitHub App 与 environment，用户在 GitHub 网页上建，agent 没有也不该有权限：

1. GitHub App：只给 Repository permissions 的 Contents 与 Workflows 读写，Webhook 不勾 Active，只装到本账号，只选 `shiheishan/pandora`。记下 App ID，生成私钥（`.pem`）。
2. 仓库 Settings → Environments → `auto-release`，部署分支只加 `main` 与 `dev`，不加 Required reviewers。Environment secrets 加 `RELEASE_APP_ID` 与 `RELEASE_APP_PRIVATE_KEY`（`.pem` 全文，存好后删本地文件）。
3. 仓库变量 `PANEL_PULL=on`、`PANEL_RECEIPT=on`，dev 上 `.github/auto-release.env` 写 `AUTO_RELEASE=on`，再 `gh workflow run auto-release.yml -R shiheishan/pandora -f check=true` 核一次 App 令牌能推 `main`。

建议打开 **Immutable releases** 和限制谁能建 `v*` 标签的 **Rulesets**。
