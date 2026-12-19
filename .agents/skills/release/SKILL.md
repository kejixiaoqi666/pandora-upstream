---
name: release
description: Pandora 发版、升级生产、打标签、部署面板与节点、发布后通知与回滚。也用于发布演练、验证发布包与 get.sh 安装。
---

# 发版

面板自动发布：`dev` 绿灯闸通过后快进 `main`、打 `v*` 标签，`release.yml` 复核并构建双架构 Release。面板机按签名认领拉取部署，`Panel receipt` 验签登记结果。面板升级结果由面板机心跳的 `upgrade=` 交给值班插件（补结果标签、`notify_user`），原开发线程按 verify「合进 dev 之后」主动核验，不等升级线程消息。第 3 节的升级线程只用于人工发起、关闭自动发版后的发版运行或异常接手。

要不要排队、要不要出版本、交不交升级、夜里推不推通知这些判定都在 `release.sh` 里机械地做（`plan`、`ship`、`handoff`、`quiet` 的退出码），agent 与 workflow 只照退出码办，不临场判断。

## 谁来点头（用户 2026-12-08 定；12-12 定日常零人工确认，三档见根 AGENTS.md「什么时候问用户」）

用户原话：「代码通过了检查，说明没有大问题，小问题可以修复处理，大问题有回滚。升级了以后通知我一下就行，让我知道有这个事情。」

- **出 GitHub Release 不用问，dev 绿了就发**（用户 2026-12-10 定，仿 Amp「main 绿了就部署」；12-11 定改由 GitHub Actions 发）。触发是事件，不是钟点。自动发版开着时（`release.sh auto` 退出码 0，见「自动发版的开关」）由 `auto-release.yml` 在 dev 的 CI 跑完后 `plan`、`ship`，Release 出来后交升级，agent 什么都不用做；关着时照旧：改动线程推进 `dev` 后订阅这次提交的 CI（verify skill「合进 dev 之后」），全绿后照下面「开一次发版运行」开一个 fresh 的 Sonnet 线程跑 `plan`、`ship`。两种都不经过常驻线程（12-11 定：常驻的发版线程每醒一次都要重读很长的上下文，已撤）。改动线程和别的线程自己不 `ship`，除非用户当场在那个线程里说「发版」。
  - **出包一次一个，最新通过检查的版本直接上**（xiaobai 2026-12-19 定，代替 12-10「同一时间只有一版在路上」）：不等上一版上线，只在两种情况 `plan` 退出码 4「已排队」：已推的新标签 `release.yml` 还在出包（出完包重新 plan）；这一版带新迁移，而生产之后最新的 Release 只改前端、还没有结果（它热切前端还是整包升级决定回滚基准，有结果后重新 plan）。面板机一次只升一版，空下来时 `handoff` 交最新可上的那一版（「迁移升级」一行定先升哪一版），中间的 Release 照样公开发布、跳过不上生产，它们的提交随包含它们的那一版上线。`ship` 复查并原子推送 `main`（带租约）、`v*` 和 `rel-claim/<提交>`，并发只能推上一路。
  - **版本号以 git 为准**：回报、通知、交代里的版本号一律读 origin 上实际指向那个提交的 `v*` 标签（`release.sh version <提交>`；`ship` 最后打印的 `version <版本>` 也是从 origin 读回来的），不抄 `plan` 算出的号（12-11 发版运行报了 plan 的号，实际推上去的是另一个）。
  - **不分白天夜里**（xiaobai 2026-12-18 定，取代 12-11 的「夜里照常发，走 install、带不在事务里的迁移、回滚要退迁移的留到 08:00」与 21:15、22:00 两个时间点）：通过检查就出包、交升级、升级，这三种夜里也照常走。夜里只剩一条：北京时间 23:00 到 08:00 顺利上线不 `notify_user`（`release.sh quiet`）。节点仍只在白天开新的一步（22:40 到 08:00 不开，第 4 节）。
  - **兜底**：`.github/workflows/release-watch.yml` 每 30 分钟只读巡检。自动发版关着时连续两次有可发的没发（`ready`），值班插件开一次性发版运行（带 `rel-<提交前 12 位>` 标签）。交给升级 30 分钟还没过观察窗口、过了观察窗口 60 分钟还没结果（`stuck`），或最新 Release 出包超过 60 分钟没人接（`unclaimed`），探测站推值班 webhook，值班插件在运维项目开线程照第 3 节「兜底：接手」做。探测站每 30 分钟 ping 值班告警入口与备用入口，一个不通就经另一个 `notify_user`（`tools/watch/README.md`）。
- **只改说明、skill、测试、CI 的不出 Release**（用户 2026-12-10 定）：发布包与线上行为都不变，`plan` 退出码 3，下一个真改动的 Release 一并带上。
- **升级生产不事先问，出事才推送**：Release 出来后直接按第 3 节升级生产。自动发版顺利上线不推送、不通知改动线程（xiaobai 2026-12-19 定，改动线程照 verify skill 每 15 分钟自己查 `panel-status`）；回滚了或交运维（`deploy.sh` 退出码 2、3）、升完的复查有告警才 `notify_user`。人在运维线程里手动升的，升完在那个线程里报版本、用时、告警，要 `notify_user` 时照下面的夜里规则。夜里（北京时间 23:00 到 08:00，`release.sh quiet` 打印「通知：夜里」）顺利上线不推送，早上看得到就行，出事照推（用户 2026-12-11 定）。兜底在升级脚本里（用户 2026-12-08 定：点头只有知情作用，真正的保护是发布前检查和回滚）：upgrade 与 install 都先加密备份，装完观察 5 分钟、再按改动风险守 25 分钟、10 分钟或不守（分档见第 1 节；重启、readyz、新出现的报错暴增、节点在线少 20%，每分钟判），出事自动回滚；回滚要退迁移的只在头 5 分钟里自动退，之后交运维（prod-ops「什么时候自动回滚」）。
- **带新迁移的版本照样直接升**（用户 2026-12-08 定，含走 install 的、不止一条迁移的、回滚兼容检查没过的）：`diff` 摘要里有新迁移（自生产当前版本以来）时看它最后一行「迁移升级」，通知用户时写明带了哪些迁移、出事怎么回滚：
  - 「直接升，只换程序回滚」：发版时的回滚兼容检查（release.yml 的 rollback-compat，结论写进发布包的 `PANDORA_ROLLBACK_SWAP_FROM`）验证过生产那一版的程序跑得了新表结构，出事不丢数据。
  - 「按顺序先升 <版本>」：生产跳过了版本，目标的回滚兼容检查验证的又不是生产那一版。先升中间最新的、从生产升过去回滚只换程序的那个 Release（两者之间没有新迁移，或它验证的正是生产那一版；一个都没有就升紧挨着生产的那一个），升完再对下一个出摘要（发版流水线合并第 2 步，2026-12-19）。
  - 「直接升，回滚要退迁移」：兼容检查没过、没结论、登记了 `panel/db/ROLLBACK-BREAKING`，或走 install。头 5 分钟出事自动退迁移回去（会丢这几分钟写进新列的数据）；之后出事升级脚本不退，退出码 3 交运维。
- **例外：带不在事务里、没登记专项验证的迁移的版本不上线**（12-12 定，代替原来的「先问用户」：问了也只是知情，保护不了什么；照根 AGENTS.md「什么时候问用户」第二档，程序直接拒绝、没有放行按钮）。`-- +goose NO TRANSACTION` 的迁移（或没有 `-- +goose Up` 的）中途失败会留下一半、自动回滚退不干净，所以**在合入与打标签之前就拦**：每个这种迁移都要在 `panel/db/NOTX-VERIFIED` 登记「文件名 sha256 验证用例」，验证用例证明中断后重跑能完成、可重复执行、上一个 Release 的程序跑得了（new-migration skill）；CI 的 `migrations-notx.sh`（panel-deploy 的迁移冻结 job）没登记、登记对不上就红，dev 红了 `plan` 不发、`pr-merge.sh` 不合。漏网的（登记前已发布的）由 `release.sh diff` 兜底判「迁移升级：不上线」：`prod-upgrade.sh plan` 退出码 9（计划有阻塞），升级线程打 `prod-failed/<版本>`（说明写「带不在事务里的迁移，不上线」），在开发项目开修复线程**补验证用例与登记，不改已发布的迁移**（`migrations-frozen.sh` 也不许改），`notify_user` 告诉用户哪条迁移、谁在修；补上登记的下一版照常升。

- **面板升级只提供节点候选包**（xiaobai 2026-12-14 定）：有新版不代表要升级节点。只有单独的节点发布任务才按第 4 节开轮；签名、试点、健康闸、暂停复核和退回照旧。

另外要单独问的只有：要退迁移的回滚、迁移对账要人确认（`needs-confirmation`）、在面板机上跑演练（`rehearse.sh`）、删远端标签或 Release。`dev`、`main` 都不强制推送（根 `AGENTS.md`「仓库约定」）。

## 自动发版

凡是会出 Release 的 `dev` 推送，`Rollback compat` 都在其他 CI 期间对预测基准（`release.sh predicted-base`：这个提交之前最新一个已发布、不含没修的失败版的 Release 将来跑的程序；不等上线后它不一定是生产在跑的那一版，`handoff` 只在回滚到生产版只换程序或回滚兼容正是对着生产版验的时候跳版，否则按顺序升）验证双架构发布包。正式发版用同一个函数重算基准，只复用同仓、同架构、同基准版本与标签提交的成功推送验证，且出包时从发布包里取出的程序摘要必须等于凭据记的摘要；凭据缺失、基准改变或摘要对不上就完整重跑。dev 预验证时上一版还在出包（连续发版的基准漂移）就以它为基准、用它的 dev 候选程序验证（`predicted-base --pending`），它出包复用的正是这个程序（2026-12-19）。`release.yml` 的绿灯闸单独一个 job，与编译、回滚兼容并行，签名与组包等它过（发版流水线合并第 1 步，2026-12-19）。出包一次一个、面板机一次只升一版，中间版本可以跳过（第 3 步撤掉排队，2026-12-19）。用 `python3 tools/deploy-timing/timing.py -n 10` 看分段耗时，回执时间不能代替首次就绪时间。

`.github/workflows/auto-release.yml`（用户 2026-12-11 定，仿 Amp「CI 绿了流水线就发」）在 dev 上的 CI 跑完、Release 跑完、每 30 分钟和手动触发（`gh workflow run auto-release.yml -R shiheishan/pandora`）时跑一次，`concurrency` 组 `auto-release` 保证同一时间只跑一个：

1. 开关关着（见下一节）就什么都不做。
2. 用 GitHub App 的短期令牌（只有本仓库的 contents 与 workflows 写权限）检出 dev，跑 `release.sh plan`：0 就 `ship`；3 没新东西、4 别的标签还在出包都只记进 run 的摘要；同一次运行接着 `handoff`，Release 出完包时也是先 plan、ship 再交接；1（CI 红了、绿灯闸没过）记一条警告，由推那个提交的改动线程修（verify skill），不把每次运行弄红。GITHUB_TOKEN 推不了含 workflow 改动的 `main`，它推的标签也触发不了 release.yml，所以推送用 App 令牌；读 Actions 与 Release 用 GITHUB_TOKEN。
3. 自动交接必须设置仓库变量 `PANEL_PULL=on`，否则报错，不转交升级线程。`release.sh handoff` 在最新 Release 还没交给升级、没有别的升级在进行时打印最后一行 `handoff <版本> <提交>`，由 `panel-pull/sign.sh` 签 `prod-claim/<版本>-1`，这个认领就是交接记录（2026-12-19 起不再推 `prod-start/`，没签上的下一次再交）；「按顺序先升」交中间那一版；含上一次失败、没修的版本打 `prod-failed/` 不交。
4. 签发 `prod-claim/<版本>-1` 供面板机拉取。仓库变量 `PANEL_RECEIPT=on` 时，只有首次签发才派发目标版本快查。最多等 20 分钟，目标未就绪隔 15 秒再读，连接失败退避 40 秒，单次 SSH 超时 15 秒。超时或验签失败保留队列，查 `Panel receipt` 和生产原单元，不手补成功。每 30 分钟的巡检仍会收件，处理迟到和后台回滚。快查或巡检首次写入 `prod/` 后由独立 job 显式派发 `Auto release` 重算；重复、失败和回滚不派发。派发失败重跑失败的 job 或等巡检。核对远端结果标签，通知和业务核验不阻塞发版。

App 的私钥只在 GitHub environment `auto-release` 里（部署分支只许 `main` 与 `dev`），别的分支上改出来的 workflow 拿不到。workflow_run 与定时只跑默认分支 `main` 上的 auto-release.yml，`release.sh` 与开关读 dev 上的；所以改了 auto-release.yml 要等下一次 Release 把它带上 `main` 才生效。

### 自动发版的开关

开关是 dev 上的 `.github/auto-release.env`：`AUTO_RELEASE=on` 才开，其余都算关。同一个文件里另有 `RELEASE_PAUSED=1` 是**发版暂停**（xiaobai 12-12 定）：`release.sh plan`、`ship` 退出码 3「发版暂停」，自动发版、发版运行、升级线程的「触发下一次」、探测站的 `ready` 都不出新版；已出的 Release 照常交升级、升级。开关仍是 on，所以 auto-release.yml 照常交升级；只写 off 挡不住（off 时由发版运行发）。要先补完再发的改动合进去、CI 绿了删掉这一行。

**暂停分三档**（12-12 审查第三批，xiaobai 同意；各管还没执行的那一段，已在做的照常做完）：停止出包是上面的 `RELEASE_PAUSED=1`；停止部署是同一个文件里的 `DEPLOY_PAUSED=1`（prod-ops `deploy.sh` 不 upgrade、不 install 新版本，退出码 12、什么都没动，回滚照做；升级线程遇到 12 不打结果标签、`prod-start/` 留着，删掉那一行后重跑 apply）；停止节点放量和补升见 prod-ops「暂停和发布分开」。三档都由 `prod-upgrade.sh status` 的「暂停：」一行列出。

`release.sh auto` 退出码 0 表示开着：要 dev 上写着 on，并且 `main` 上已经有 auto-release.yml。开关关着时 auto-release.yml 什么都不做，照下面「发版运行」由 agent 发；开着时发版运行第 0 步就收尾，release-watch 不报 `ready`。打开前用户要先在 GitHub 上配好（「仓库设置」一节），然后在开发项目的线程里改这个文件为 on、照 verify skill 合进 dev，再手动触发 `gh workflow run auto-release.yml -R shiheishan/pandora -f check=true`。`check` 只用 App 令牌对 `main` 做 `git push --dry-run`，不验证交接或收件。看 run 摘要，失败就改回 off，照「发版运行」做。

**一次例外**：2026-12-11 打开开关时，main 没有等下一次 Release，而是用户同意直接快进到 dev 上已全绿的提交、不打 `v*` 标签，好让 auto-release.yml 当晚上 main 试跑。快进的那一段只改了 `.agents`、`.github` 与说明，不进发布包。之后 main 照旧只由 `release.sh ship` 快进。

## 发版运行

只在自动发版关着时用（`release.sh auto` 退出码 3）。发版运行是一个 fresh 的 Sonnet 线程，只做一次 `plan` 加它引出的 `ship` 或交运维，干完就停下（不归档，根 AGENTS.md「常驻任务与自动化」第 4 条）。开它的有三路：改动线程（dev 绿了）、升级线程（过了观察窗口、升级有结果）、探测站（值班插件）。去重靠线程标签 `rel-<提交前 12 位>`，提交是这次要发或要交升级的那个，几路开的运行都用它，跨线程用 find_thread 看得到。

**开一次发版运行**（改动线程、升级线程照这个开）：

1. 先只读地判一次，没东西就不开：`git fetch -q origin --tags && git show origin/dev:.agents/skills/release/release.sh > /tmp/release.sh && bash /tmp/release.sh plan`。先跑 `bash /tmp/release.sh auto`，退出码 0（自动发版开着）就不开，交给 auto-release.yml。`plan` 退出码 0 时提交取最后一行 `ship <提交> <版本>` 里的；4（已排队）不开，排队的原因了结后 auto-release 或下一次运行会接；改动线程 3、1 不开，升级线程收尾时 3 也开（交下一版）（1 由探测站的 `ready` 接）。
2. find_thread 查 `label:rel-<提交前 12 位>`，结果里有 `created` 在 2 小时内的就不开，它会做这一版（不加 `archived:false`：干完的运行不归档，看的是建线程的时间）。
3. 没有就 create_thread：`project` 填 `xiaobai/pandora`，`model` 填 `anthropic/claude-sonnet-5-5`，`labels` 填 `["rel-<提交前 12 位>"]`，prompt 写「发版运行：照 origin/dev 上 release skill「发版运行」做（git fetch -q origin --tags && git show origin/dev:.agents/skills/release/SKILL.md）。由 <本线程链接> 开：<一句原因>」。不等它，也不要它回消息。

**发版运行怎么跑**（不管谁开的）：状态都在 origin 的标签里（`v*`、`prod/`、`prod-start/`、`prod-guard/`、`prod-claim/`、`prod-failed/`、`freeze/`、`unfreeze/`；旧的 `prod-asked/` 不再打），不靠聊天记录。

0. `git fetch -q origin --tags && git show origin/dev:.agents/skills/release/release.sh > /tmp/release.sh && bash /tmp/release.sh auto`：退出码 0（自动发版开着）就回一行「自动发版开着，交给 auto-release.yml」收尾。
1. `bash /tmp/release.sh plan`，按退出码：
   - **0**：先去重：find_thread 查 `label:rel-<提交前 12 位>`，有比本线程早建、`created` 在 2 小时内的别的线程，就回一行「<那个线程> 在发这一版」收尾；没有就用 update_thread 给本线程加这个标签（`labels.add`，已有就跳过）。再照第 2 节 `ship`、看 release.yml、核附件；`ship` 退出码 4 就回一行收尾，之后说到版本号都用 `ship` 打印的 `version <版本>`。出好包后看有没有升级在进行：最新的 `prod-start/` 那一版还没有 `prod/`、`prod-failed/` 就只出包，那个升级线程收尾时会开下一次运行，由 `handoff` 交最新可上的那一版；没有就照第 3 节「从开发项目发起」交运维。
   - **4**：已排队（别的运行刚推了标签、`release.yml` 还在出包，或带新迁移而只改前端的上一版还没结果），只回一行。
   - **3**：没有新东西。再看最新 Release 有没有结果标签（`prod/`、`prod-guard/`、`prod-failed/`），有就回一句收尾；没有就看有没有人接：find_thread 查 `label:rel-<那一版提交前 12 位>`（不加 `archived:false`，干完的线程不归档），算「有人在接」的只有三种：比本线程早建、`created` 在 2 小时内的发版运行；`agentState` 正在干活的升级线程（运维项目的）；升级线程挂着还没跑的日程（`list_schedules` 里目标是它、已启用、`nextRunAt` 在将来：等变更锁释放），或这一版已有 `prod-claim/` 而认领它的升级线程还在干活，或记了没到期的 `prod-wait/`（`release.sh wait`）、或被发布冻结挡着（`release.sh frozen <版本>` 退出码 0）。有就只回一行等它。升级线程停着、没日程却没打结果标签，算断了。都没有，就给本线程加这个标签，再分两种：没有 `prod-start/`（手动发的、出包后发起线程断了），`git ls-remote --tags origin 'prod-start/<版本>'` 仍为空就照第 3 节交运维；已有 `prod-start/`（升级线程断了、停下却没打结果标签），同样照第 3 节开升级线程，不再打 `prod-start/`，交代里写明「接手：先用 `deploy.sh status` 与升级单元的结论核实生产实际版本，已升上的照实补结果标签，没升的照常升」。
   - **1**：照本 skill 处理（CI 红了按第 3 节「发版时 dev 的 CI 红了」）。
2. 探测站开的另看一眼：有 `prod-claim/` 超过 90 分钟没结果、升级线程不在跑，就 `notify_user`。
3. 不分白天夜里（xiaobai 2026-12-18 定）。本线程不连生产、不改代码、不提交。
4. 收尾：回完一行、或出好包（并交了运维、认领好）就算干完，不等升级。交运维时 create_thread 失败（工具里没有、报错）不算干完：`notify_user` 说清哪一版没交出去（12-11 有发版运行开不了线程，改发消息又被退回，没人知道，这一版晚了一夜）。干完就停下：不归档本线程，也不 snooze 本线程，由用户自己处理（根 AGENTS.md「常驻任务与自动化」第 4 条）。

## 1. plan：挑提交、出摘要（只读）

```bash
bash .agents/skills/release/release.sh plan            # 或 plan <提交>，指定 dev 上某个推送头
```

它从 `dev` 最新的推送头往回找第一个能过绿灯闸（`.github/scripts/release-gate.sh`，与 release.yml 同一个）的提交：上一个 Release 以来 dev 各 workflow 最近一次都绿、有覆盖节点端代码的 ARM64 race。最新的还没跑完 CI 就发前一个绿的，不用等；都不过时它打印原因（红了按 ci-triage skill 修，ARM64 因故没跑用 `gh workflow run pandora-native.yml --ref dev` 补）。退出码 0 是有可发的，4 是已排队（已推的新标签 `release.yml` 还在出包，或带新迁移而只改前端的上一版还没结果），3 是没有新东西（包括上个 Release 以来只改了说明、skill、测试、CI 与探测站，清单是 `release.sh` 的 `NO_RELEASE_PATHS`；发布包里的 `panel/deploy/RUNBOOK.md` 不算说明，出包用的 `release.yml` 与 `rollback-compat.sh` 不算 CI），1 是出错或被拦（包括这个提交已打过标签：release.yml 还在跑或失败了，不再给它打新号）。摘要里有：版本号（`v<年>.<月>.<Unix 秒>`，用户 2026-12-08 定，仿 Amp 的时间戳版本号：机器按出摘要那一刻算，不用人取号；按语义化版本比较只往前走，比以前按当月序号取的 `v2026.12.17` 等都大；节点在线升级比的是节点端的发版序号 serial，不看版本号）、提交列表、新迁移、生产走 upgrade 还是 install、DB-IP 钉过期时直接阻断（换钉见 RUNBOOK 第 20 章）。

**部署与核验分开**（xiaobai 2026-12-13 定）：面板启动检查通过即完成，后台独立监控。后续版本不等节点收轮或业务核验。

改了热路径的，发版说明里写上改前改后的数字（`perf-compare.yml`，见 `panel/tests/perf/gate/README.md`）或「没比」；认证、钱、迁移、节点通道的改动合 dev 前已走过 reviewing-changes skill 的合入前审查。

## 2. ship：推 main 与标签

```bash
bash .agents/skills/release/release.sh ship <提交> <版本>    # plan 最后一行原样照抄
gh run watch <run-id> --exit-status                       # ship 打印的 run，约 9 分钟
```

`ship` 不再重跑绿灯闸（`plan` 刚跑过，签名之前 `release.yml` 还有一道），再判一次排队，本地打附注标签，`git push --atomic` 带 `main` 的租约一次推上 `main` 快进、`v*` 标签与认领标签 `rel-claim/<提交>`（几路同时到只推得上一路，另一路退出码 4），从 origin 读回实际的标签打印 `version <版本>`，然后打印 release.yml 的 run。不能快进时它拒绝：有人直接往 `main` 提交过，先把 `main` 合回 `dev`（工作分支 → `dev`、等绿），再从新的绿提交发。之后不逐步汇报，升级生产后的通知见第 3 节。

推 `main` 与标签：agent 用 orb 里用户自己的 GitHub 身份；auto-release.yml 用 GitHub App 的短期令牌（Actions 自带的令牌推不了含 workflow 改动的 `main`，它推的标签也触发不了 release.yml）。

run 绿了核一眼附件：`gh release view <版本> --json assets --jq '.assets | length'` 是 8（两个架构各一个包、`.sha256`、`.manifest.sha256`，加 `get.sh`、`SHA256SUMS`）。校验和、来源证明、清单签名 release.yml 里都核过了。

## 3. 升级生产并复查

人工升级与异常接手要生产凭据，只在运维项目 `xiaobai/pandora-ops` 的线程里做（prod-ops skill「在哪个项目里做」）。`plan`、`ship` 不要生产凭据，开发项目、运维项目里都能做（用 orb 里用户自己的 GitHub 身份）。自动发版开着时由 `auto-release.yml` 签发机器拉取认领，下面「从开发项目发起」只在自动发版关着时由发版运行做。

**从开发项目发起**（发版运行；自动发版开着时是 `handoff`）：拿不到生产当前版本，基准取排除已有同版 `prod-failed/` 后版本号最大的 `prod/<版本>` 标签，再用 `release.sh diff <基准> <版本>` 出摘要。升级状态都记在只追加的附注标签里，不靠聊天记录：`prod/` 表示已升级，`prod-claim/<版本>-<n>` 表示已交给升级、在升（自动交接是 `sign.sh` 签的 `-1`，线程是 `release.sh claim`，接手的 n 递增；旧的 `prod-start/` 2026-12-19 起不再打，只兼容读），`freeze/<版本>-<冻结号>` 表示面板机报来升级出事、发布冻结（值班插件打，冻结号是面板机冻结记录的 id；`deploy.sh freeze-clear` 写同一冻结号的 `unfreeze/<版本>-<冻结号>` 解冻，同一版再冻要新证据；冻结着 `handoff` 不交含它的版本，判据见 `release.sh frozen`），`prod-guard/` 仅兼容旧版的观察记录，`prod-failed/` 表示失败或回滚。这些标签普通推送，不移动、不删；它们不匹配 `v*`，不触发 workflow。`prod-claim/`、`prod/`、`prod-failed/` 由签名任务或升级线程打（`prod/`、`prod-failed/` 也可能由值班插件按面板机报来的升级结局先补上，已有的不重复打）（下面「在运维项目里」）。没有新迁移、或「迁移升级」一行说直接升的，直接交给运维项目升级；说「按顺序先升 <版本>」的，交的是那个版本，它升完下一轮再对最新的 Release 出摘要；说「不上线」的照样交，升级线程照上面「例外」处理。交之前 `git fetch --tags` 再看一次：最近一次结果是 `prod-failed/<失败版>`，而要交的那一版标签比它早推（回滚前出的包，带着同样的提交），就给它打 `prod-failed/<版本>`（说明写「含 <失败版>，没修，跳过」）、不交；修复的提交绿了会出新的一版。交的做法：用 create_thread 在运维项目里开一个线程（`project` 填 `xiaobai/pandora-ops`，`labels` 填 `["rel-<那一版提交前 12 位>"]`，发版运行凭它看出这一版有人在升），交代版本号（`release.sh version <提交>` 读到的）、摘要（走 upgrade 还是 install、有没有新迁移），以及「照 origin/dev 上 release skill 第 3 节「在运维项目里」做：结果标签自己打、改动的线程自己通知、收尾时自己触发下一次，不给开你的发版运行发消息」。同一时间只交一个升级：最新的 `prod-start/` 那一版还没有 `prod/`、`prod-failed/`，就不开新的，那个升级线程收尾时开的下一次运行会用最新的 Release 再交。

**线程怎么收尾**（通用规矩在根 AGENTS.md「常驻任务与自动化」第 4 条，这里只写发版这几类什么时候算干完）：
- **发版运行**：见上面「发版运行」的收尾。
- **升级线程**在部署返回后处理结果，通知跟进线程并触发下一次发布。断线后按原单元名续接。不要等待节点收轮或业务核验。

**通知改动的线程**（用户 2026-12-10 定；xiaobai 2026-12-19 精简为只在出事时通知）：顺利上线不通知，改动线程照 verify skill「合进 dev 之后」每 15 分钟自己跑 `panel-status`。升级失败、回滚了（打 `prod-failed/` 时），`bash .agents/skills/release/release.sh threads <旧基准> <那个版本>` 列出这一段提交现在的跟进线程（下面「核验结果」登记的 `track/`，没登记的看 `Amp-Thread-ID` 尾注；外部 PR 的 squash 合并合的时候就登记了，也在里面），对每个线程用 send_thread_message 发一句「<版本> 升级失败或回滚了：<原因>，请复核当前生效版本」。发版运行自己、已经归档的线程跳过（send_thread_message 报找不到或已归档就跳过，不重试）。

**核验结果**（xiaobai 12-12 定）：外部 PR 与自己开发共用 origin 的只追加附注标签，普通推送，不移动、不删。`release.sh track <提交> <线程> <原因>` 登记 `track/<提交前 12 位>/<线程>`，外部 PR 由 pr-intake 的 `pr-merge.sh` 登记，接手时再登记，最后登记的算数。`release.sh owners <旧> <新>` 逐个提交列跟进线程，没人跟的写 `-`。

按 verify skill「合进 dev 之后」第 4 步用 `release.sh verified` 记 `checked/<提交前 12 位>/<panel|pdnd>/<生效版本>/<序号>-<结果>`。面板包改动看 `prod/` 或 `prod-guard/`，节点端改动看收轮的 `node/`，两边各记，按提交和对象取最新结果。已确认的故障只能由更晚的有效 `ok` 解除。回滚版本的记录不能抵掉重上线核验。`CHECK_V2_SINCE` 之前的提交只查面板，也认旧记录 `checked/<版本>/<线程>`。

**样本接手**：收到 `unverified:sample.<编号>` 时只处理这个编号，跳过下面的 `pending` 和 `unverified`。用最新 `origin/dev` 的 `release.sh samples <编号>` 查五列，退出 3 表示已失效，直接停，其他查询错误按核验程序出错处理。按「核验接手」第 2–4 步通知当前跟进线程或接手，带完整五列，请接收方动手前重查编号和负责人。只读核验实际生效版本，不能凭这条通知记 `ok`。探测站看到同一等待项且仍有样本时，至少隔两小时再通知。

**异步接手（xiaobai 12-13 定）**：收到其他 `verify` 先用最新 `origin/dev` 的 `release.sh pending` 查显式 `follow` 的新任务（无项退出 3，查询失败按核验程序出错处理）。`unverified:zasync.…` 是每两小时换一次的重试标识，不能当作版本。按下面「核验接手」的负责人规则分组通知或接手，带完整五列。与普通 `unverified` 相同提交和对象只处理一次，重试时不重复叫醒无关的旧线程。发送消息不算回执。接收方动手前重查 `pending`，该项已消失或换人就不再做。

- `missing` 按普通漏检核验。`resume-…` 表示依赖已通过，按 verify 重新核原任务，在 `release.sh verified` 的一句说明后追加完整恢复编号作为最后一个参数。回执和新核验一起登记，没收到回执且原任务未通过，下次巡检仍能找回。
- `partial` 或新任务收到停轮通知时，按 verify「核验方法」读这一轮的 history.tsv，核对仍在新版的机器。已有 `node-failed/` 且没有同版 `node/` 时用 `release.sh partial <提交> <版本> <本轮总数> <仍新版数> <退回数> <未升数>` 核对总数，只登记已核对标记，数量和逐台证据留在生产。未知不能填零，异常照 verify 的故障流程处理。停轮标记不能登记整体通过，等正式收轮另核。

**核验接手**（xiaobai 12-13 定）：`release-watch.yml` 每 30 分钟跑 `release.sh unverified`，查生效超过 2 小时的漏检、采集失败、缺陷和待重核项。`ok` 才算通过，`no-traffic` 待自然验证，二者都不接手。`none` 表示无须接手。`error`（重试 3 次仍错）或超过 2 小时没有成功运行，探测站推 `verify-error`，值班插件在开发项目开修复线程修脚本或工作流。只有 `unverified:<版本>` 推 `verify` 告警，由值班插件在开发项目开一次核验接手运行，用生产只读凭据处理：

1. `git fetch -q origin --tags && git show origin/dev:.agents/skills/release/release.sh > /tmp/release.sh && bash /tmp/release.sh unverified`。退出码 3 就停下，1 照 ci-triage 查核验程序，在开发项目修。
2. 每行「<生效版本> <提交> <对象> <状态> <线程>」。线程是 `-`、get_thread_status 查不到、已归档或出错停着，直接接手。其余按线程合并发一次 send_thread_message，带上版本、提交、对象和实际状态，请它按 verify 处理。仅对 `missing` 用 building-schedules 设一次 2 小时后的检查，重跑 `unverified`，只接手原来仍漏检的项。
3. 接手用 `bash /tmp/release.sh track <提交> <本线程> '接手：<原因>'`，再照 verify skill「合进 dev 之后」第 2–5 步核验和登记。复查只按那里规定的条件安排，不额外设日程。
4. 核出没好的照 verify skill 第 4 步「没好」：接着修，或在运维项目开一次性线程回滚；`notify_user` 说哪个提交、什么现象。干完停下，不归档、不 snooze（根 AGENTS.md「常驻任务与自动化」第 4 条）。

节点验收按第 4 节交给当次发布线程。`pending`、`unverified` 和 `samples` 读轮次标签上的负责人，旧标签没有才找原线程。接手节点验收直接按该轮核验，不写会改掉面板负责人的 `track/`。

**接手前核实**（xiaobai 12-14 定）：收到 `stuck` 后按 prod-ops 连上面板机。查最新 `prod-claim/<版本>-<序号>`，签名拉取由脚本核实；认领者是线程时，先用 get_thread_status 和 list_schedules 确认它已停且没有恢复日程，才给下面的接手命令单次设置 `PANDORA_STOPPED_CLAIM=prod-claim/<版本>-<序号>`。运行中或查不清不接手。退出码 3 提示已升级成功就核对后只补结果；4 提示未确认就查原单元，续做优先，等原操作结束后重新核实。不要按认领时间强接。

**兜底：接手**（值班插件为 `stuck`、`unclaimed` 开的运维项目线程）：先 `notify_user` 说哪一版交升级断了、在接手（夜里也发）。`unclaimed` 时用 `release.sh handoff`（说明写本线程链接）交出这一版，退出码 0 才照「在运维项目里」做。`stuck` 时不再打 `prod-start/`，按「接手前核实」确认后跑 `release.sh claim <版本> <本线程链接> --takeover`，退出码 4 且提示「正常等待」就不接手。认领成功后用 `deploy.sh status` 与原升级单元的结论核实生产实际版本，已升上的照实补结果标签，没升的照「在运维项目里」做，不与原操作并行。查 `Auto release`、`Panel receipt` 的运行记录、签名认领和原单元，人工发版时查发版运行线程。查明原因后在开发项目开修复线程，写进收尾的 `notify_user`。

**发版时 dev 的 CI 红了**：红的是改动线程自己推的提交，由它修（verify skill）。auto-release.yml 只记一条警告，不提醒；下面是自动发版关着时发版运行的做法。发版运行是 fresh 的、每次一个新线程，记不住上一次运行做过什么，所以「同一个提交只提醒一次」靠线程标签 `ci-red-<提交前 7 位>` 记，跨运行可见：先用 find_thread 按 `label:ci-red-<提交前 7 位>` 查，已有线程（不论是被提醒的改动线程还是 ci-triage 线程）就只回一行「仍红，在 <线程> 修」，不再发。没有时，按红的那个提交的 `Amp-Thread-ID` 找到线程，用 get_thread_status 看它：还在、没归档就发一句「<提交> 的 <workflow> 红了，发版被挡住」，再用 update_thread 给它加上这个标签（`labels.add`）；找不到线程或已归档，才用 create_thread 在开发项目开一个线程按 ci-triage skill 修，`labels` 填这个标签。

**用户直接在运维线程里说「发版」**：没有发起线程，这一个线程从头做到尾：第 1、2 节的 `plan`、`ship`，再照下一段升级。开始升级前看有没有别的升级在进行（最新的 `prod-claim/` 那一版还没有 `prod/`、`prod-failed/`，且认领它的面板机拉取或升级线程还在跑），有就等它，不并行升；没有就 `release.sh claim <版本> <本线程链接>`（认领就是交接记录，不再打 `prod-start/`）。按**实际升到的版本**打 `prod/<版本>`（「按顺序先升」时是那个中间版本），失败或回滚了打 `prod-failed/<版本>`，免得发版运行拿错基准。打完标签同样照上面「通知改动的线程」发消息，其余照下一段。

**触发下一次**（升级线程在下面几处收尾时做）：`bash .agents/skills/release/release.sh auto` 退出码 0（自动发版开着）就 `gh workflow run auto-release.yml -R shiheishan/pandora`（失败了不重试，它每 30 分钟自己也跑）；关着就照「发版运行」里的「开一次发版运行」开一次。

**夜里的通知**：要 `notify_user` 报顺利上线之前先跑 `release.sh quiet`，打印「通知：夜里」就不发（早上看得到就行）；回滚、交运维、`deploy.sh` 退出码 2、3、复查有告警、交接断了这些出事的照发。

**在运维项目里**：第一步 `release.sh claim <版本> <本线程链接>` 认领（用 origin/dev 上那一份：`bash <(git show origin/dev:.agents/skills/release/release.sh) claim …`）：退出码 4 是别的线程已认领、3 是已有结果或发布冻结挡着，都只回一句是谁在升或结果是什么就停下，不升级。本线程先前认领过的（含接手时的 `--takeover`）再跑直接成功。**正常等待都记一笔**（下面的忙退出码 4、冻结退出码 11）：设日程之前跑 `release.sh wait <版本> <本线程链接> '<原因>' '<恢复时刻>'`（如 `'等变更锁释放' '+5 minutes'`），release-watch 与接手在恢复时刻加 30 分钟之前不把它当卡住；过了还没动静才算断了。再用 `deploy.sh status`（prod-ops skill）看生产实际版本，`bash .agents/skills/release/release.sh diff <生产当前版本> <版本>` 重出摘要。「迁移升级」说「不上线」的照上面「例外」处理，不升级；说「按顺序先升 <版本>」就升那个版本（不用问），结果标签与通知都按实际升的那一版；其余用统一入口（prod-ops「升级入口」）：`prod-upgrade.sh plan panel <版本>` 出计划（照摘要定走 upgrade 还是 install、生产跳过了版本时先升哪一版，锁定 Release 包的摘要），不等谁同意，接着 `prod-upgrade.sh apply <计划号>`，退出码照 `deploy.sh`（apply 前包或生产版本变了是 8：重新出计划；11 是面板机持锁后发现发布冻结、什么都没动：不是失败，不打结果标签、不 `notify_user`（冻结告警已叫人），`prod-start/` 留着就停下。放行后修复版的交接会把这一版记成被取代）。部署按以下结果处理。

- 0：立即打实际生效版本的 `prod/` 附注标签并触发下一次发布（顺利上线不通知改动线程）。再跑 `check.sh` 对照升级前、`node-upgrade.sh round-status` 确认定时器。按夜间通知规则报版本、用时、迁移与异常。
- 2、3、10：按 prod-ops「发布后复查」处置。确认失败或回滚时追加 `prod-failed/`，保留已有 `prod/`，通知用户和跟进线程。暂停且版本仍在线时不记成回滚。后台告警同样按实际版本处理。
- 4：变更冲突，按上面的正常等待登记，一分钟后重试。12：停止部署，按暂停策略处理。SSH 断线或旧单元返回 5 时，用 `deploy.sh wait <原单元名>` 取最终结果，不重新发起升级。

## 4. 升级节点

节点发布任务先说明升级理由（如修复已确认的故障、安全更新或启用需要新节点的功能），按 prod-ops「升级入口」用 `prod-upgrade.sh plan nodes` 锁定目标和范围，再 `apply`。节点版本沿用最早包含这份节点代码的正式标签。没有独立发布任务就保留现状，不把面板上线、解除暂停或发现可升级机器当成发布指令。

开轮后面板机按 `node-round.sh` 自动推进。试点一台，每分钟检查一次，连续两次正常再下发其余在线可升级机器，连续两次正常收轮。点名和补升只发名单。暂停、排除和待恢复的记录继续生效，缺样不当作成功。轮次锁定节点包，面板带来的新包收轮时再切换为候选。只有全量成功的原清单允许自动补升。

一步的下发：拿变更标记、记这一步与基线、`pandora fleet upgrade`，之后每分钟看 `pandora fleet servers` 里每台的结局，都成功了才记这一步升完，健康闸从这时开始判它们。面板升级时健康闸照判、绿灯分钟照数（xiaobai 12-11 定，代替「面板的变更标记在就暂停」：12-11 九次面板升级，重启前 3 分钟到后 10 分钟在线服务器、在跑节点、在线用户、连接都没有下跌，而整段暂停让节点每一步白等一版面板）。只有面板真正重启的那一段（`pandora-serve` 停着，或起来不到 2 分钟，健康闸 `paused`）不判、不计数、不清零。夜里（22:40 到 08:00）不开轮、不开新的一步；已经发出去的照等结局，判、退回、收轮照常。离线、不支持在线升级、签名不对等「不能升」的不进；收轮的值班线程用 `prod-upgrade.sh status` 列出来写进通知（处理要重跑接入命令，RUNBOOK 17.4、17.5，问用户）。

**同一时间只做一件变更。** 每一步下发时拿面板机上的变更标记（`kind=node-wave`，下发后释放，不等安装回执）；面板升级拿它（`kind=panel`）。节点碰上面板的标记就下一分钟再试，不用谁记得回来；面板升级碰上节点的标记，在面板机上原地等它放掉，最多 5 分钟（`PANDORA_UPGRADE_NODE_WAIT`），等不到才退出码 4，`deploy.sh` 照旧用一次性日程 一分钟后再试。面板的变更标记只挡节点开新的一步，不挡绿灯分钟。

**健康闸分轻重**（判据在 `node-round.sh` 头注释）：
- **判坏（bad）只看确定的故障**：升过的服务器掉线、在跑的节点或在线的机器变少连续 2 分钟，或探测站经它的节点真连「升前通、升后连续两次不通」。有程序故障迹象的（人在线而在跑的节点、在线的机器变少）面板机当场经通道退回，核过四项（摘要、在线、在跑的节点、真连）才算恢复，没恢复的进待恢复清单交值班（prod-ops「面板机自动定向退回、待恢复清单」）。心跳带 `gate=bad`，探测站告警，值班插件在运维项目开一次性值班线程跑 `round-stop`：退回判坏的那几台（面板机已在退的跳过、交它复核），记这个版本失败与原因，收轮。待恢复清单不空不开新的一轮。
- **暂停（hold）看数字**：在线用户、连接相对还没升的服务器掉到一半以下连续 10 分钟，或取不到样本。在线用户不到 10 个的服务器不看这两项，发送速率只取样不判（12-11 拿生产取样重放，这两种都是误报的主要来源）。只停下放量，不退回；心跳带 `gate=hold`，同样开一次性值班线程复核（拿样本重放、看那几台的日志与探测站），不是版本的错跑 `round-resume`（这几台这一轮不再判这两项；对照组一起掉、单台断网这类机器或线路的问题带 `--note '不归开发：<现象>'`，不交开发、不通知），有证据指向版本才 `round-stop`。
- **面板的变更还没完时，硬故障先只暂停**（xiaobai 12-11 定）：变更标记 `kind=panel` 没到期（下载、备份、启动检查）时碰上「判坏」的那几样，分不清是面板新版还是节点新版的错，记成暂停、不退回（问题里写着「面板的变更还没完，先只暂停、不退回」），面板升级单元先处理面板的问题。标记没了以后还坏着，健康闸下一分钟照判坏；已经好了的，值班复核后 `round-resume`（这几台不因此免判影响用户的两项）。
- 某一步没升成（推进暂停里写着没升成、`prod-upgrade.sh apply` 点名升级退出码 3）：复核那几台，**分清归谁**（xiaobai 12-12 定，根 AGENTS.md「常驻任务与自动化 › 职责划分」）：机器停机、断网、线路、后台填错的配置不归开发，`round-resume --note '不归开发：<现象>'` 记进这一轮、不开修复、不通知 xiaobai；新版本让节点起不来、反复崩溃、连接质量下降（对照组没事）才 `round-stop <那几台>`，`notify_user` 报哪台、原因、回退结果，在开发项目开修复。同一步里已经升好、正常的不回退。夜里（22:40 到 08:00）不开新的一步，健康闸与回退照常。

**主动结束**：用户明确放弃已暂停放量的健康自动轮，按 prod-ops「节点在线升级」用 `round-end`，不用 `round-stop`。沿用 `failed` 阻止这个序号自动重开，原因以「主动结束」开头，不代表健康闸判坏。保留暂停和排除，不退回、不重试、不另开轮。执行线程按下方「停下」口径通知，只核仍在新版的机器。

**重试一次**（用户 2026-12-10 定）：非主动结束的版本查明是误判或工具问题，用 `prod-upgrade.sh plan nodes all --retry '<为什么>'`，核对仍是原目标后再 `apply`；第二次失败就等更新的节点端。

**通知改动的线程**：节点统一交接，不逐个叫醒开发线程。收到全量收轮告警的值班线程、执行停轮的线程负责当次节点验收。先 `notify_user` 报版本、用时、升了几台、未升原因及退回结果。点名和补升只核名单，不记全量成功。

1. **版本与基准**：版本是这一轮的节点端版本（收轮的是告警里的版本，也是 `round-status` 的「上一轮」；停下时是 `round-status` 的 `VERSION`，停下的输出里也有，停完 `round.env` 就删了，先记下）。基准是已推的 `node/*` 标签里最新、且是这个版本祖先的那个（`git tag -l 'node/*' --sort=-creatordate`，逐个 `git merge-base --is-ancestor`）；一个都没有时用 `v2026.12.1796913503`（12-11 以前节点升到的最后一版）。
2. **列提交**：用最新 `origin/dev` 的 `release.sh owners <基准> <版本> pdnd`，逐条读提交和验收条件，包括没有开发线程的提交。
3. **登记交接**：查 `git ls-remote --tags origin 'refs/tags/<标签>'`，已有该结局不重复认领。核实真实结局后推附注标签，全量收轮用 `node/<版本>`，停轮用 `node-failed/<版本>`，指向这一版的提交，说明只写 `节点验收：<本线程 ID>`（T-…，不带链接），普通推送，不移动、不删。重试成功另记收轮。标签只记部署结局，不能代替业务核验。
4. **逐提交核验**：照 verify「合进 dev 之后」只核仍在新版的机器，收轮逐条记 `release.sh verified <提交> pdnd <版本> <结果> …`，停轮照第 3 节 `partial`。核验中断由第 3 节的漏检流程接手。

**改健康闸先重放**（用户 2026-12-10 定）：改 `node-round.sh` 的判据、门槛或取样之前，把面板机的 `samples/` 拉到 orb 里用 `node-gate-replay.sh` 重放 7 天正常数据，有误报的不上线（prod-ops「节点在线升级」）。

## 演练与实装验收（按需）

- 演练：`gh workflow run release.yml --ref <分支> -f version=v0.0.0-dryrun`，只构建、上传 artifact，不建 Release。改过 `release.yml`、`build-release.sh`、`get.sh` 时先演练一次。
- 实装验收要用户给一台全新的 Linux 机器（orb 连不到服务器）：`curl -fsSL https://github.com/shiheishan/pandora/releases/download/<版本>/get.sh | sudo bash` 首装，看 `systemctl status pandora-serve pandora-worker`、`pandora migrate status`、两个前端能打开、节点能接入；有上一版时先装旧版再验升级。只用虚构数据，IP、后台前缀、口令不进仓库。没有机器就不做，安装链路的证据是 CI 的 `panel-deploy.yml` 与 release workflow。
- 部署者核来源证明：
  ```bash
  gh attestation verify pandora-panel_<版本>_linux_amd64.tar.gz --repo shiheishan/pandora \
    --signer-workflow shiheishan/pandora/.github/workflows/release.yml --source-ref refs/tags/<版本>
  ```

## 发错了怎么办

- **绿灯闸没过、偶发失败**（runner、网络、GitHub 502）：等没跑完的 workflow 跑完或补跑 ARM64，在同一个 run 上 Re-run failed jobs，不用重打标签。
- **workflow 失败、Release 没建出来，要改代码**：在 `dev` 上往前修，等绿，重新 `plan`。它会给一个新的时间戳版本号，旧标签留着不碍事（绿灯闸只认已发布的 Release）；要删旧标签单独问用户（`git push origin :refs/tags/<版本>`）。
- **Release 已建出来但包有问题**：不覆盖附件、不重用版本号（部署者可能已经装了，`get.sh` 遇到同版本目录内容不同会停下）。发一个新版本；问题严重时把坏版本改成 prerelease（能改回，直接做，做完告诉用户），新版本说明里写明；删 Release 在根 AGENTS.md「什么时候问用户」的本人按钮那一档。已发布的迁移文件不能改（包里的 `deploy/MIGRATE-MANIFEST` 安装时核，RUNBOOK 第 23 章）。
- **部署者要回退**：不能用 `get.sh` 装旧版本（新迁移已经跑过，旧二进制的 goose 遇到更高号迁移不报错，会跑在新 schema 上）。用 `upgrade.sh install <旧版本>`（prod-ops 的 `deploy.sh install`），它先用当前程序退迁移再装旧包，见 `panel/deploy/RUNBOOK.md` 第 21 章。

## 仓库设置（在本仓库以外，交给用户）

**自动发版要的 GitHub App 与 environment**（用户在 GitHub 网页上做，agent 没有权限，也不该有）：

1. 建 App：GitHub 右上角头像 → Settings → Developer settings → GitHub Apps → New GitHub App。名字随意（如 `pandora-release-<你的用户名>`），Homepage URL 填仓库地址，Webhook 一栏取消勾选 Active。Repository permissions 只给两项：Contents 选 Read and write，Workflows 选 Read and write（Metadata 会自动变成 Read-only）；别的都不给。Where can this GitHub App be installed 选 Only on this account。点 Create GitHub App。
2. 在 App 页面记下 App ID；往下 Private keys → Generate a private key，浏览器会下载一个 `.pem` 文件。
3. 同一页左侧 Install App → 你的账号旁 Install → Only select repositories 选 `shiheishan/pandora` → Install。
4. 仓库 Settings → Environments → New environment，名字 `auto-release`。Deployment branches and tags 选 Selected branches and tags，加 `main` 与 `dev` 两条。不要加 Required reviewers（会让每次发版等人点）。
5. 在这个 environment 的 Environment secrets 里加 `RELEASE_APP_ID`（第 2 步的 App ID）和 `RELEASE_APP_PRIVATE_KEY`（`.pem` 文件的全部内容，含首尾两行；存好后删掉本地文件）。按「自动发版」核对机器拉取与签名收件的仓库变量。
6. 告诉开发项目里的 agent「App 配好了」：它等 `main` 上有了 auto-release.yml，按「自动发版的开关」打开开关并触发一次核对。

App 令牌一小时就过期、只对本仓库、只有这两项权限；私钥只在需要部署分支是 `main` 或 `dev` 的 environment 里。能往 `dev` 推代码的人本来就能发版，这把钥匙没给他们更多权限。

建议在 GitHub 仓库设置里打开 **Immutable releases**（发布后附件与标签不能再改）和限制谁能创建 `v*` 标签的 **Rulesets**。这些不在代码里，没开之前在给用户的发版说明里提醒一次。
