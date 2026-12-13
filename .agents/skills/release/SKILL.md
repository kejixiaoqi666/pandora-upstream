---
name: release
description: pandora 发版到生产：dev 绿了由 GitHub Actions 的 auto-release.yml（开关打开后）或发版运行跑 release.sh plan 挑已过绿灯闸的提交、release.sh ship 把 main 快进到它并推 v* 标签，release.yml 出包、来源证明、建 Release，再交给运维项目的升级线程用 prod-ops 的 deploy.sh 升级生产（出事自动回滚，升完通知；夜里只升回滚只换程序的版本；日常发版升级零人工确认，带不在事务里、没登记专项验证的迁移的版本不上线）、静默复查，节点端有新版本时当天分三步在线升级节点（1 台、一成、其余，每步绿 30 分钟，升完再盯 24 小时，健康闸自动盯）；以及发错了怎么办、演练与实装验收。用户说「发版」「发个 Release」「打 tag」「部署到生产」「上线」「v2026.x」，或要演练发布流程、检查发布包、验证 get.sh 一条命令安装时使用。
---

# 发版

链路（仿 Amp 团队：主线绿了流水线就发，人只在后果大的地方点头，agent 自己盯发布）：`dev` 上过了绿灯闸的提交 → `main` 快进到它并推 `v*` 标签（自动发版开着时由 `.github/workflows/auto-release.yml` 做，见「自动发版」）→ `.github/workflows/release.yml` 再核一次绿灯闸、构建 amd64 / arm64、出来源证明、建 Release → 运维项目的升级线程用 prod-ops 的 `deploy.sh` 升级生产（先加密备份，观察 5 分钟，不健康自动回滚）→ 静默复查。部署者看的说明在 README「部署」一节。

夜里、要不要排队、要不要出版本、交不交升级这些判定都在 `release.sh` 里机械地做（`plan`、`ship`、`night`、`handoff`、`quiet` 的退出码），agent 与 workflow 只照退出码办，不临场判断。

## 谁来点头（用户 2026-12-08 定；12-12 定日常零人工确认，三档见根 AGENTS.md「什么时候问用户」）

用户原话：「代码通过了检查，说明没有大问题，小问题可以修复处理，大问题有回滚。升级了以后通知我一下就行，让我知道有这个事情。」

- **出 GitHub Release 不用问，dev 绿了就发**（用户 2026-12-10 定，仿 Amp「main 绿了就部署」；12-11 定改由 GitHub Actions 发）。触发是事件，不是钟点。自动发版开着时（`release.sh auto` 退出码 0，见「自动发版的开关」）由 `auto-release.yml` 在 dev 的 CI 跑完后 `plan`、`ship`，Release 出来后交升级，agent 什么都不用做；关着时照旧：改动线程推进 `dev` 后订阅这次提交的 CI（verify skill「合进 dev 之后」），全绿后照下面「开一次发版运行」开一个 fresh 的 Sonnet 线程跑 `plan`、`ship`。两种都不经过常驻线程（12-11 定：常驻的发版线程每醒一次都要重读很长的上下文，已撤）。改动线程和别的线程自己不 `ship`，除非用户当场在那个线程里说「发版」。
  - **同一时间只有一版在路上**：最新的 Release 还没有 `prod/`、`prod-guard/`、`prod-failed/` 标签，或已推了更新的 `v*` 标签、release.yml 还在出包时，`plan` 退出码 4「已排队」，不发新的；`ship` 推之前再判一次，并且把 `main`、`v*` 标签与认领标签 `rel-claim/<提交>` 一次原子推上去（`main` 带租约），自动发版与运维线程里手动发版同时到也只推得上一路，另一路退出码 4。那一版过了观察窗口（`prod-guard/`）或升级有了结果后，升级线程触发下一次（第 3 节「在运维项目里」），这段时间合进来的提交一起进下一版。所以连着合几次只出一版，守护期里就能把下一版的包出好，守护期一过就交升级。
  - **版本号以 git 为准**：回报、通知、交代里的版本号一律读 origin 上实际指向那个提交的 `v*` 标签（`release.sh version <提交>`；`ship` 最后打印的 `version <版本>` 也是从 origin 读回来的），不抄 `plan` 算出的号（12-11 发版运行报了 plan 的号，实际推上去的是另一个）。
  - **夜里照常发、照常升**（用户 2026-12-11 定，代替原来 21:15 截止与「夜里只许回滚」）：北京时间夜里照常出 Release、照常升级生产、照常按分档守护，前提是回滚只换程序：没有新迁移，或「迁移升级」是「直接升，只换程序回滚」。留到 08:00 以后的只有走 install、带不在事务里的迁移、「直接升，回滚要退迁移」这三种，由脚本判：`plan`、`ship` 从 21:15 起对走 install 与不在事务里的迁移退出码 5（还没有发布包，判不了兼容检查，带普通迁移的照常出包）；`release.sh night <生产版本> <版本>` 从 22:00 起对这三种退出码 5（`handoff` 据它不交，`deploy.sh upgrade`、`install` 起单元之前问它，退出码 6、什么都不动）；`install` 到比生产旧的版本是回滚，夜里照做。没有放行开关（12-12 定：绕过安全检查的没有放行入口，prod-guard 直接拒绝 `PANDORA_UPGRADE_NIGHT_OK`），用户在对话里叫升的也等到 08:00。节点仍只在白天开新的一步（22:40 到 08:00 不开，第 4 节）。
  - **兜底**：查得出来的先不叫 AI（xiaobai 12-11 同意）：`.github/workflows/release-watch.yml` 全天每 30 分钟只读地看一次，探测站读它的结论：自动发版关着时有可发的连续两次没发（`ready`），值班插件开一个独立的一次性发版运行（带 `rel-<提交前 12 位>` 标签）；交给升级 30 分钟还没过观察窗口、过了观察窗口 60 分钟还没结果（`stuck`），或最新 Release 出包超过 60 分钟没人接、夜里按规则也能升（`unclaimed`），探测站推 Telegram，值班插件在运维项目开接手线程，它先 `notify_user` 再照下面「兜底：接手」做（`tools/watch/README.md`「发版兜底」）。所以交升级这一步断了（交接 webhook 没送到、升级线程没开起来、发版运行开不了线程）一定有人知道，不会静默等到第二天。自动发版开着时 `auto-release.yml` 自己每 30 分钟也 `plan`、`handoff` 一次，交出去还没结果的再重交（插件看 origin 的标签去重：已有结果或已有升级线程认领 `prod-claim/<版本>-<n>` 就不再开，开了 15 分钟还没认领的下一次重交再开）。交接入口与告警入口挂在两个宿主线程上，探测站每 30 分钟各发一次签名 ping，收不到 2xx（宿主被归档）就直接推 Telegram，不经 Amp（`tools/watch/README.md`）。08:21 的每日定时已删（用户 2026-12-11 定，自动发版开着时它没有用处）；自动发版关着时，夜里留到早上的版本由探测站的 `ready` 接。
- **只改说明、skill、测试、CI 的不出 Release**（用户 2026-12-10 定）：发布包与线上行为都不变，`plan` 退出码 3，下一个真改动的 Release 一并带上。
- **升级生产不事先问，升完通知**：Release 出来后直接按第 3 节升级生产，升完用 `notify_user` 告诉用户版本、用时、告警；回滚了或交运维（`deploy.sh` 退出码 2、3）、升完的复查有告警也 `notify_user`。夜里（北京时间 23:00 到 08:00，`release.sh quiet` 打印「通知：夜里」）顺利上线不推送，早上看得到就行，出事照推（用户 2026-12-11 定）。兜底在升级脚本里（用户 2026-12-08 定：点头只有知情作用，真正的保护是发布前检查和回滚）：upgrade 与 install 都先加密备份，装完观察 5 分钟、再按改动风险守 25 分钟、10 分钟或不守（分档见第 1 节；重启、readyz、新出现的报错暴增、节点在线少 20%，每分钟判），出事自动回滚；回滚要退迁移的只在头 5 分钟里自动退，之后交运维（prod-ops「什么时候自动回滚」）。
- **带新迁移的版本照样直接升**（用户 2026-12-08 定，含走 install 的、不止一条迁移的、回滚兼容检查没过的）：`diff` 摘要里有新迁移（自生产当前版本以来）时看它最后一行「迁移升级」，通知用户时写明带了哪些迁移、出事怎么回滚：
  - 「直接升，只换程序回滚」：发版时的回滚兼容检查（release.yml 的 rollback-compat，结论写进发布包的 `PANDORA_ROLLBACK_SWAP_FROM`）验证过生产那一版的程序跑得了新表结构，出事不丢数据。
  - 「按顺序先升 <版本>」：生产跳过了版本，先升紧挨着生产的那一个 Release，升完再对下一个出摘要，逐版升（每一步的兼容检查验证的都是它的上一版）。
  - 「直接升，回滚要退迁移」：兼容检查没过、没结论、登记了 `panel/db/ROLLBACK-BREAKING`，或走 install。头 5 分钟出事自动退迁移回去（会丢这几分钟写进新列的数据）；之后出事升级脚本不退，退出码 3 交运维。
- **例外：带不在事务里、没登记专项验证的迁移的版本不上线**（12-12 定，代替原来的「先问用户」：问了也只是知情，保护不了什么；照根 AGENTS.md「什么时候问用户」第二档，程序直接拒绝、没有放行按钮）。`-- +goose NO TRANSACTION` 的迁移（或没有 `-- +goose Up` 的）中途失败会留下一半、自动回滚退不干净，所以**在合入与打标签之前就拦**：每个这种迁移都要在 `panel/db/NOTX-VERIFIED` 登记「文件名 sha256 验证用例」，验证用例证明中断后重跑能完成、可重复执行、上一个 Release 的程序跑得了（new-migration skill）；CI 的 `migrations-notx.sh`（panel-deploy 的迁移冻结 job）没登记、登记对不上就红，dev 红了 `plan` 不发、`pr-merge.sh` 不合。漏网的（登记前已发布的）由 `release.sh diff` 兜底判「迁移升级：不上线」：`prod-upgrade.sh plan` 退出码 9（计划有阻塞），升级线程打 `prod-failed/<版本>`（说明写「带不在事务里的迁移，不上线」），在开发项目开修复线程**补验证用例与登记，不改已发布的迁移**（`migrations-frozen.sh` 也不许改），`notify_user` 告诉用户哪条迁移、谁在修；补上登记的下一版照常升。登记过的白天照常升，夜里仍留到 08:00（`night`、`plan` 退出码 5）。

- **节点跟着发版自动升，升完通知**（用户 2026-12-10 定，原话「ai 做吧，我觉得现在日常运维都交给 ai 了，那就直接让 ai 升级的时候升级会更方便」）：面板升级成功、过了守护期，节点端有新版本时按第 4 节由面板机自己分步升，不事先问；健康闸判坏就停、退回那台，暂停就复核，`notify_user` 告诉用户。

另外要单独问的只有：要退迁移的回滚、迁移对账要人确认（`needs-confirmation`）、在面板机上跑演练（`rehearse.sh`）、删远端标签或 Release。`dev`、`main` 都不强制推送（根 `AGENTS.md`「仓库约定」）。

## 自动发版

`.github/workflows/auto-release.yml`（用户 2026-12-11 定，仿 Amp「CI 绿了流水线就发」）在 dev 上的 CI 跑完、Release 跑完、每 30 分钟和手动触发（`gh workflow run auto-release.yml -R shiheishan/pandora`）时跑一次，`concurrency` 组 `auto-release` 保证同一时间只跑一个：

1. 开关关着（见下一节）就什么都不做。
2. 用 GitHub App 的短期令牌（只有本仓库的 contents 与 workflows 写权限）检出 dev，跑 `release.sh plan`：0 就 `ship`；3 没新东西、4 排队、5 夜里留到早上都只记进 run 的摘要；1（CI 红了、绿灯闸没过）记一条警告，由推那个提交的改动线程修（verify skill），不把每次运行弄红。GITHUB_TOKEN 推不了含 workflow 改动的 `main`，它推的标签也触发不了 release.yml，所以推送用 App 令牌；读 Actions 与 Release 用 GITHUB_TOKEN。
3. 跑 `release.sh handoff`：最新的 Release 还没交给升级、没有别的升级在进行、夜里按规则也能升时，推 `prod-start/<版本>`（说明写「已交给升级：auto-release <run 链接>」），最后一行 `handoff <版本> <提交>`；「按顺序先升」交中间那一版；含上一次失败、没修的版本打 `prod-failed/` 不交（第 3 节同一条规矩）。
4. 交得出去就带上摘要、签名后 POST 到值班插件 `prod-oncall` 的交接 webhook（`pandora-release-handoff`），插件在运维项目开升级线程（同一个版本只开一次），交代与第 3 节「从开发项目发起」相同。之前交出去还没结果的，`handoff` 打印「重交」，workflow 再敲一次。POST 失败这一步红，之后由兜底接住（「谁来点头」的「兜底」）。

App 的私钥与交接 webhook 只在 GitHub environment `auto-release` 里（部署分支只许 `main` 与 `dev`），别的分支上改出来的 workflow 拿不到。workflow_run 与定时只跑默认分支 `main` 上的 auto-release.yml，`release.sh` 与开关读 dev 上的；所以改了 auto-release.yml 要等下一次 Release 把它带上 `main` 才生效。

### 自动发版的开关

开关是 dev 上的 `.github/auto-release.env`：`AUTO_RELEASE=on` 才开，其余都算关。同一个文件里另有 `RELEASE_PAUSED=1` 是**发版暂停**（xiaobai 12-12 定）：`release.sh plan`、`ship` 退出码 3「发版暂停」，自动发版、发版运行、升级线程的「触发下一次」、探测站的 `ready` 都不出新版；已出的 Release 照常交升级、升级。开关仍是 on，所以 auto-release.yml 照常交升级；只写 off 挡不住（off 时由发版运行发）。要先补完再发的改动合进去、CI 绿了删掉这一行。**暂停分三档**（12-12 审查第三批，xiaobai 同意；各管还没执行的那一段，已在做的照常做完）：停止出包是上面的 `RELEASE_PAUSED=1`；停止部署是同一个文件里的 `DEPLOY_PAUSED=1`（prod-ops `deploy.sh` 不 upgrade、不 install 新版本，退出码 12、什么都没动，回滚照做；升级线程遇到 12 不打结果标签、`prod-start/` 留着，删掉那一行后重跑 apply）；停止节点放量是面板机上的暂停自动开轮（`prod-upgrade.sh plan panel … --nodes hold` 或点名升级 `--hold-rest` 设，`prod-upgrade.sh resume`、`plan nodes all` 解除）。三档都由 `prod-upgrade.sh status` 的「暂停：」一行列出。`release.sh auto` 退出码 0 表示开着：要 dev 上写着 on，并且 `main` 上已经有 auto-release.yml。开关关着时 auto-release.yml 什么都不做，照下面「发版运行」由 agent 发；开着时发版运行第 0 步就收尾，release-watch 不报 `ready`。打开前用户要先在 GitHub 上配好（「仓库设置」一节），然后在开发项目的线程里改这个文件为 on、照 verify skill 合进 dev，再手动触发一次只核不发的 `gh workflow run auto-release.yml -R shiheishan/pandora -f check=true`（App 令牌对 main `git push --dry-run`，往交接 webhook 发一个签名的 ping，插件记进值班插件 webhook 宿主那台机器的 `~/.config/prod-oncall/last-ping`），看 run 的摘要通不通；不通就改回 off，旧流程照常接着跑。

**一次例外**：2026-12-11 打开开关时，main 没有等下一次 Release，而是用户同意直接快进到 dev 上已全绿的提交、不打 `v*` 标签，好让 auto-release.yml 当晚上 main 试跑。快进的那一段只改了 `.agents`、`.github` 与说明，不进发布包。之后 main 照旧只由 `release.sh ship` 快进。

## 发版运行

只在自动发版关着时用（`release.sh auto` 退出码 3）。发版运行是一个 fresh 的 Sonnet 线程，只做一次 `plan` 加它引出的 `ship` 或交运维，干完就停下（不归档，根 AGENTS.md「常驻任务与自动化」第 4 条）。开它的有三路：改动线程（dev 绿了）、升级线程（过了观察窗口、升级有结果）、探测站（值班插件）。去重靠线程标签 `rel-<提交前 12 位>`，提交是这次要发或要交升级的那个，几路开的运行都用它，跨线程用 find_thread 看得到。

**开一次发版运行**（改动线程、升级线程照这个开）：

1. 先只读地判一次，没东西就不开：`git fetch -q origin --tags && git show origin/dev:.agents/skills/release/release.sh > /tmp/release.sh && bash /tmp/release.sh plan`。先跑 `bash /tmp/release.sh auto`，退出码 0（自动发版开着）就不开，交给 auto-release.yml。`plan` 退出码 0 时提交取最后一行 `ship <提交> <版本>` 里的；4 时只有升级线程收尾时开（提交取最新 Release 标签指向的那个，交它去升级），改动线程不开（那一版有结果时升级线程会开下一次）；3、5、1 不开（5 留到 08:00 以后、1 都由探测站的 `ready` 接）。
2. find_thread 查 `label:rel-<提交前 12 位>`，结果里有 `created` 在 2 小时内的就不开，它会做这一版（不加 `archived:false`：干完的运行不归档，看的是建线程的时间）。
3. 没有就 create_thread：`project` 填 `xiaobai/pandora`，`model` 填 `anthropic/claude-sonnet-5-5`，`labels` 填 `["rel-<提交前 12 位>"]`，prompt 写「发版运行：照 origin/dev 上 release skill「发版运行」做（git fetch -q origin --tags && git show origin/dev:.agents/skills/release/SKILL.md）。由 <本线程链接> 开：<一句原因>」。不等它，也不要它回消息。

**发版运行怎么跑**（不管谁开的）：状态都在 origin 的标签里（`v*`、`prod/`、`prod-start/`、`prod-guard/`、`prod-claim/`、`prod-failed/`、`freeze/`、`unfreeze/`；旧的 `prod-asked/` 不再打），不靠聊天记录。

0. `git fetch -q origin --tags && git show origin/dev:.agents/skills/release/release.sh > /tmp/release.sh && bash /tmp/release.sh auto`：退出码 0（自动发版开着）就回一行「自动发版开着，交给 auto-release.yml」收尾。
1. `bash /tmp/release.sh plan`，按退出码：
   - **0**：先去重：find_thread 查 `label:rel-<提交前 12 位>`，有比本线程早建、`created` 在 2 小时内的别的线程，就回一行「<那个线程> 在发这一版」收尾；没有就用 update_thread 给本线程加这个标签（`labels.add`，已有就跳过）。再照第 2 节 `ship`、看 release.yml、核附件；`ship` 退出码 4、5 就回一行收尾，之后说到版本号都用 `ship` 打印的 `version <版本>`。出好包后看有没有升级在进行：最新的 `prod-start/` 那一版还没有 `prod/`、`prod-failed/`（守护期里也算）就只出包，那个升级线程收尾时会开下一次运行来交；没有就照第 3 节「从开发项目发起」交运维。
   - **4**：`plan` 说「还在出包」「刚推上去」的是别的运行正在 ship，只回一行。其余是最新 Release 还没有结果标签，看有没有人接：find_thread 查 `label:rel-<那一版提交前 12 位>`（不加 `archived:false`，干完的线程不归档），算「有人在接」的只有三种：比本线程早建、`created` 在 2 小时内的发版运行；`agentState` 正在干活的升级线程（运维项目的）；升级线程挂着还没跑的日程（`list_schedules` 里目标是它、已启用、`nextRunAt` 在将来：等守护期结论、等 08:05、忙了 20 分钟后再试），或这一版已有 `prod-claim/` 而认领它的升级线程还在干活，或记了没到期的 `prod-wait/`（`release.sh wait`）、或被发布冻结挡着（`release.sh frozen <版本>` 退出码 0）。有就只回一行等它。升级线程停着、没日程却没打结果标签，算断了。都没有，就给本线程加这个标签，再分两种：没有 `prod-start/`（手动发的、出包后发起线程断了），`git ls-remote --tags origin 'prod-start/<版本>'` 仍为空就照第 3 节交运维；已有 `prod-start/`（升级线程断了、停下却没打结果标签），同样照第 3 节开升级线程，不再打 `prod-start/`，交代里写明「接手：先用 `deploy.sh status` 与升级单元的结论核实生产实际版本，已升上的照实补结果标签，没升的照常升」。
   - **3**：没有新东西，回一句。
   - **5**：夜里不发这一版（走 install 或带不在事务里的迁移），回一句，08:00 以后探测站会接。
   - **1**：照本 skill 处理（CI 红了按第 3 节「发版时 dev 的 CI 红了」）。
2. 探测站开的另看一眼：有 `prod-start/` 超过 90 分钟没结果、升级线程不在跑，就 `notify_user`。
3. 夜里照常做，留不留到早上由 `plan`、`ship`、`release.sh night` 的退出码定（「谁来点头」）。本线程不连生产、不改代码、不提交。
4. 收尾：回完一行、或出好包（并交了运维、打好 `prod-start/`）就算干完，不等升级。交运维时 create_thread 失败（工具里没有、报错）不算干完：`notify_user` 说清哪一版没交出去（12-11 有发版运行开不了线程，改发消息又被退回，没人知道，这一版晚了一夜）。干完就停下：不归档本线程，也不 snooze 本线程，由用户自己处理（根 AGENTS.md「常驻任务与自动化」第 4 条）。

## 1. plan：挑提交、出摘要（只读）

```bash
bash .agents/skills/release/release.sh plan            # 或 plan <提交>，指定 dev 上某个推送头
```

它从 `dev` 最新的推送头往回找第一个能过绿灯闸（`.github/scripts/release-gate.sh`，与 release.yml 同一个）的提交：上一个 Release 以来 dev 各 workflow 最近一次都绿、有覆盖节点端代码的 ARM64 race。最新的还没跑完 CI 就发前一个绿的，不用等；都不过时它打印原因（红了按 ci-triage skill 修，ARM64 因故没跑用 `gh workflow run pandora-native.yml --ref dev` 补）。退出码 0 是有可发的，4 是已排队（上一个 Release 还在路上：没有 `prod/`、`prod-guard/`、`prod-failed/` 标签），3 是没有新东西（包括上个 Release 以来只改了说明、skill、测试、CI 与探测站，清单是 `release.sh` 的 `NO_RELEASE_PATHS`；发布包里的 `panel/deploy/RUNBOOK.md` 不算说明，出包用的 `release.yml` 与 `rollback-compat.sh` 不算 CI），1 是出错或被拦（包括这个提交已打过标签：release.yml 还在跑或失败了，不再给它打新号）。摘要里有：版本号（`v<年>.<月>.<Unix 秒>`，用户 2026-12-08 定，仿 Amp 的时间戳版本号：机器按出摘要那一刻算，不用人取号；按语义化版本比较只往前走，比以前按当月序号取的 `v2026.12.17` 等都大；节点在线升级比的是节点端的发版序号 serial，不看版本号）、提交列表、新迁移、生产走 upgrade 还是 install、守护期哪一档与命中的路径、DB-IP 钉过期时直接阻断（换钉见 RUNBOOK 第 20 章）。

**守护期分三档**（用户 2026-12-11 定，为缩短两版间隔；判档只由 `release.sh` 按路径清单机械判定，清单与依据在它文件头的 `GUARD_*`，不另凭判断）：碰到迁移（`panel/db/`）、节点端与节点通道（`pdnd/`、`nodeapi/`、`proto/`、模块 node、fleet、usage、security）、认证（模块 auth、identity、idempotency 与 pkg 的 authn、jwtx、crypto、ratelimit）、钱（模块 payment、order、ledger、commission、giftcard、promo、reseller、catalog 与 pkg 的 money、db、tx、redisx）、依赖升级（`panel/go.mod`、`go.sum`）、出包的 `release.yml` 与 `rollback-compat.sh`、走 install 的，**满守 25 分钟**；只改前端页面的**不守**；其余**短守 10 分钟**（观察窗口加守护期共 15 分钟，周期不超过 10 分钟的后台任务都跑过一次）。`panel/internal/module` 下没归进清单的模块按满守算；新增模块时把它归进 `GUARD_FULL_MODULES` 或 `GUARD_SHORT_MODULES`（根 `AGENTS.md`「照样板做」，reviewing-changes skill 审查时查）。

改了热路径的，发版说明里写上改前改后的数字（`perf-compare.yml`，见 `panel/tests/perf/gate/README.md`）或「没比」；认证、钱、迁移、节点通道的改动合 dev 前已走过 reviewing-changes skill 的合入前审查。

## 2. ship：推 main 与标签

```bash
bash .agents/skills/release/release.sh ship <提交> <版本>    # plan 最后一行原样照抄
gh run watch <run-id> --exit-status                       # ship 打印的 run，约 9 分钟
```

`ship` 再过一次绿灯闸、再判一次排队与夜里，本地打附注标签，`git push --atomic` 带 `main` 的租约一次推上 `main` 快进、`v*` 标签与认领标签 `rel-claim/<提交>`（几路同时到只推得上一路，另一路退出码 4），从 origin 读回实际的标签打印 `version <版本>`，然后打印 release.yml 的 run。不能快进时它拒绝：有人直接往 `main` 提交过，先把 `main` 合回 `dev`（工作分支 → `dev`、等绿），再从新的绿提交发。之后不逐步汇报，升级生产后的通知见第 3 节。

推 `main` 与标签：agent 用 orb 里用户自己的 GitHub 身份；auto-release.yml 用 GitHub App 的短期令牌（Actions 自带的令牌推不了含 workflow 改动的 `main`，它推的标签也触发不了 release.yml）。

run 绿了核一眼附件：`gh release view <版本> --json assets --jq '.assets | length'` 是 8（两个架构各一个包、`.sha256`、`.manifest.sha256`，加 `get.sh`、`SHA256SUMS`）。校验和、来源证明、清单签名 release.yml 里都核过了。

## 3. 升级生产并复查

这一节要生产凭据，只在运维项目 `xiaobai/pandora-ops` 的线程里做（prod-ops skill「在哪个项目里做」）。`plan`、`ship` 不要生产凭据，开发项目、运维项目里都能做（用 orb 里用户自己的 GitHub 身份）。自动发版开着时，交给升级由 auto-release.yml 的 `release.sh handoff` 与值班插件做（「自动发版」），下面「从开发项目发起」只在关着时由发版运行做，判据相同。

**从开发项目发起**（发版运行；自动发版开着时是 `handoff`）：拿不到生产当前版本，基准取版本号最大的 `prod/<版本>` 标签，再用 `release.sh diff <基准> <版本>` 出摘要。升级状态都记在只追加的附注标签里，不靠聊天记录：`prod/` 表示已升级，`prod-start/` 表示已交给运维线程（说明里写线程链接），`prod-claim/<版本>-<n>` 表示有升级线程认领、在升（`release.sh claim`，接手的 n 递增），`freeze/<版本>-<冻结号>` 表示面板机报来升级出事、发布冻结（值班插件打，冻结号是面板机冻结记录的 id；`deploy.sh freeze-clear` 写同一冻结号的 `unfreeze/<版本>-<冻结号>` 解冻，同一版再冻要新证据；冻结着 `handoff` 不交含它的版本，判据见 `release.sh frozen`），`prod-guard/` 表示已过观察窗口、守护期中（面板机上自己盯，出事自己回滚），`prod-failed/` 表示失败或回滚。这些标签普通推送，不移动、不删；它们不匹配 `v*`，不触发 workflow。`prod-start/` 由交运维的发版运行打，`prod-claim/`、`prod-guard/`、`prod/`、`prod-failed/` 由升级线程自己打（`prod/`、`prod-failed/` 也可能由值班插件按面板机报来的升级结局先补上，已有的不重复打）（下面「在运维项目里」）。没有新迁移、或「迁移升级」一行说直接升的，直接交给运维项目升级；说「按顺序先升 <版本>」的，交的是那个版本，它升完下一轮再对最新的 Release 出摘要；说「不上线」的照样交，升级线程照上面「例外」处理。交之前 `git fetch --tags` 再看一次：最近一次结果是 `prod-failed/<失败版>`，而要交的那一版标签比它早推（失败那一版守护期里出的包，带着同样的提交），就给它打 `prod-failed/<版本>`（说明写「含 <失败版>，没修，跳过」）、不交；修复的提交绿了会出新的一版。交的做法：用 create_thread 在运维项目里开一个线程（`project` 填 `xiaobai/pandora-ops`，`labels` 填 `["rel-<那一版提交前 12 位>"]`，发版运行凭它看出这一版有人在升），交代版本号（`release.sh version <提交>` 读到的）、摘要（走 upgrade 还是 install、有没有新迁移），以及「照 origin/dev 上 release skill 第 3 节「在运维项目里」做：结果标签自己打、改动的线程自己通知、收尾时自己触发下一次，不给开你的发版运行发消息」。夜里交之前先 `release.sh night <基准> <版本>`，退出码 5 就不交（08:00 以后的运行会交）。同一时间只交一个升级：最新的 `prod-start/` 那一版还没有 `prod/`、`prod-failed/`（守护期也算没完），就不开新的，那个升级线程收尾时开的下一次运行会用最新的 Release 再交。

**线程怎么收尾**（通用规矩在根 AGENTS.md「常驻任务与自动化」第 4 条，这里只写发版这几类什么时候算干完）：
- **发版运行**：见上面「发版运行」的收尾。
- **升级线程**（运维项目）：守护期结论（`deploy.sh wait` 退出 0）处理完后算干完，停下（用户 12-11 定：守护期过了就算完，不再挂 1 小时后的复查；不归档，第 4 条）；退出码 2、3 时照 prod-ops 处理完再停下。它可能从开它的线程继承了 `resident` 标签，但不是常驻线程。

**通知改动的线程**（用户 2026-12-10 定，仿 Amp 团队「改动上线并确认有效，线程才算结束」，verify skill「合进 dev 之后」）：升级线程打好 `prod-guard/<生产版本>` 后（观察窗口过了就通知，不等守护期），`bash .agents/skills/release/release.sh threads <旧基准> <生产版本>` 列出这一段提交现在的跟进线程（下面「核验结果」登记的 `track/`，没登记的看 `Amp-Thread-ID` 尾注；外部 PR 的 squash 合并合的时候就登记了，也在里面），对每个线程用 send_thread_message 发一句「你的提交已在生产 <版本> 上（<时间>，守护期中，出事还会自动回滚），照 verify skill「合进 dev 之后」用只读账号看一下」。守护期过了不再发。升级失败、回滚了（打 `prod-failed/` 时）同样对 `<旧基准>` 到 `<那个版本>` 的线程各发一句「<版本> 升级失败或回滚了：<原因>，没进生产」。发版运行自己、已经归档的线程跳过（send_thread_message 报找不到或已归档就跳过，不重试）。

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

节点这一侧同样要核验结果：改了节点端的提交在收轮或停下时由第 4 节「通知改动的线程」再通知一次，跟进线程看完节点那一侧记 `release.sh verified <提交> pdnd <收轮的版本> <结果> …`，接手条件同上。

**兜底：接手**（值班插件为 `stuck`、`unclaimed` 开的运维项目线程）：先 `notify_user` 说哪一版的自动交升级断了、在接手（夜里也发）。再看标签：动手升之前跑 `release.sh claim <版本> <本线程链接> --takeover` 记下接手（退出码 4 且说「正常等待」的是原升级线程记了 `release.sh wait`、还没到恢复时刻：只回一行，不接手）。之后照「在运维项目里」做时那里的第一步 `claim` 对本线程是幂等的（同一线程再认领直接成功），接着从核对生产实际版本往下走。`unclaimed` 时 `release.sh handoff`（说明写本线程链接）交出这一版，退出码 0 就自己照下面「在运维项目里」升；`stuck` 时不再打 `prod-start/`，用 `deploy.sh status` 与升级单元的结论核实生产实际版本，已升上的照实补结果标签，没升的照常升（找得到还在跑的升级线程就不并行，等它）。查出断在哪（auto-release.yml 最近的 run、交接 webhook、插件日志、发版运行的线程）就在开发项目开修复线程，写进收尾的 `notify_user`。

**发版时 dev 的 CI 红了**：红的是改动线程自己推的提交，由它修（verify skill）。auto-release.yml 只记一条警告，不提醒；下面是自动发版关着时发版运行的做法。发版运行是 fresh 的、每次一个新线程，记不住上一次运行做过什么，所以「同一个提交只提醒一次」靠线程标签 `ci-red-<提交前 7 位>` 记，跨运行可见：先用 find_thread 按 `label:ci-red-<提交前 7 位>` 查，已有线程（不论是被提醒的改动线程还是 ci-triage 线程）就只回一行「仍红，在 <线程> 修」，不再发。没有时，按红的那个提交的 `Amp-Thread-ID` 找到线程，用 get_thread_status 看它：还在、没归档就发一句「<提交> 的 <workflow> 红了，发版被挡住」，再用 update_thread 给它加上这个标签（`labels.add`）；找不到线程或已归档，才用 create_thread 在开发项目开一个线程按 ci-triage skill 修，`labels` 填这个标签。

**用户直接在运维线程里说「发版」**：没有发起线程，这一个线程从头做到尾：第 1、2 节的 `plan`、`ship`，再照下一段升级（夜里 `plan`、`ship`、`deploy.sh` 判出留到早上的就等到 08:00，用户当场叫也一样，没有放行开关）。开始升级前看有没有别的升级在进行（最新的 `prod-start/` 那一版还没有 `prod/`、`prod-failed/`，且它说明里的升级线程还在跑），有就等它，不并行升；没有就自己打 `prod-start/<版本>`，说明写本线程链接，再 `release.sh claim <版本> <本线程链接>`。过了观察窗口打 `prod-guard/<版本>`，结束后按**实际升到的版本**打 `prod/<版本>`（「按顺序先升」时是那个中间版本），失败或回滚了打 `prod-failed/<版本>`，免得发版运行拿错基准。打完标签同样照上面「通知改动的线程」发消息，其余照下一段。

**触发下一次**（升级线程在下面几处收尾时做）：`bash .agents/skills/release/release.sh auto` 退出码 0（自动发版开着）就 `gh workflow run auto-release.yml -R shiheishan/pandora`（失败了不重试，它每 30 分钟自己也跑）；关着就照「发版运行」里的「开一次发版运行」开一次。

**夜里的通知**：要 `notify_user` 报顺利上线之前先跑 `release.sh quiet`，打印「通知：夜里」就不发（早上看得到就行）；回滚、交运维、`deploy.sh` 退出码 2、3、复查有告警、交接断了这些出事的照发。

**在运维项目里**：第一步 `release.sh claim <版本> <本线程链接>` 认领（用 origin/dev 上那一份：`bash <(git show origin/dev:.agents/skills/release/release.sh) claim …`）：退出码 4 是别的线程已认领、3 是已有结果或发布冻结挡着，都只回一句是谁在升或结果是什么就停下，不升级。本线程先前认领过的（含接手时的 `--takeover`）再跑直接成功。**正常等待都记一笔**（下面的夜里退出码 6、守护期退出码 5、忙退出码 4、冻结退出码 11）：设日程之前跑 `release.sh wait <版本> <本线程链接> '<原因>' '<恢复时刻>'`（如 `'夜里留到 08:00' '08:05'`、`'守护期' '+25 minutes'`），release-watch 与接手在恢复时刻加 30 分钟之前不把它当卡住；过了还没动静才算断了。再用 `deploy.sh status`（prod-ops skill）看生产实际版本，`bash .agents/skills/release/release.sh diff <生产当前版本> <版本>` 重出摘要。「迁移升级」说「不上线」的照上面「例外」处理，不升级；说「按顺序先升 <版本>」就升那个版本（不用问），结果标签与通知都按实际升的那一版；其余用统一入口（prod-ops「升级入口」）：`prod-upgrade.sh plan panel <版本>` 出计划（照摘要定走 upgrade 还是 install、带哪一档守护期、生产跳过了版本时先升哪一版，锁定 Release 包的摘要），不等谁同意，接着 `prod-upgrade.sh apply <计划号>`，退出码照 `deploy.sh`（apply 前包或生产版本变了是 8：重新出计划；11 是面板机持锁后发现发布冻结、什么都没动：不是失败，不打结果标签、不 `notify_user`（冻结告警已叫人），`prod-start/` 留着就停下。放行后修复版的交接会把这一版记成被取代）。`deploy.sh` 夜里先问 `release.sh night`，这一版夜里不能升就退出码 6、什么都不动：不打结果标签，`prod-start/` 留着，用 building-schedules 设一次性日程北京时间 08:05 再跑（打出来的那一行写进日程的提示）。`deploy.sh` 跑完就绪与 5 分钟观察窗口（约 7 分钟）就返回，不干等守护期：退出码 5 表示观察窗口过了、守护期由面板机上的单元自己盯，马上打 `prod-guard/<版本>`，照「通知改动的线程」发消息，再照上面「触发下一次」触发一次（有可发的只出包：这一版还在守护期，不交升级），然后用 building-schedules 按这一版的守护期设一次性日程跑 `deploy.sh wait <单元名>`（满守 25 分钟后，短守 10 分钟后；不守没有退出码 5）（单元名照退出码 5 那一行抄，写进日程的提示；不给单元名会取最近一次，可能是之后别的升级、回滚。它跟到守护期结束、按结论退出 0、2、3），之后照下面的退出码处理。退出码 0 就跑一次 `check.sh` 与发布前比，用 `notify_user` 告诉用户版本、用时、告警（带迁移的写明是哪些迁移、出事怎么回滚；夜里照「夜里的通知」，顺利的不发），打 `prod/<版本>`；不守的版本（只改前端页面，没有退出码 5，`deploy.sh` 直接返回 0）这时照「通知改动的线程」发消息，和守的版本走同一个入口，好让跟进线程马上核验（xiaobai 12-12 定；值班插件按面板机报来的 `upgrade` 结局 `ok` 补 `prod/` 后开的通知运行同样这么做）。再触发一次（同上，这时排着的版本会交过来升级），跑一次 `node-upgrade.sh round-status`（这一版的 `node-round.sh` apply 时已推上面板机，这一步把旧版起的定时器换掉；节点端有新版本时面板机自己开轮，不用叫谁），然后停下（不归档；不再设守护期之后 1 小时的复查，用户 12-11 定；之后的报错由探测站的新报错推送与每日巡检接住）；退出码 2（已自动回滚）、3（守护期里不健康而回滚要退迁移，或回滚退不动迁移、服务已重新起来）照 prod-ops「发布后复查」处理，打 `prod-failed/<版本>`，照「通知改动的线程」发消息并 `notify_user`，不触发下一次（等改动线程往前修，修好的提交绿了会发）；4（忙：节点的一波还在观察）用一次性日程 20 分钟后再跑。复查有告警、触发 prod-ops「什么时候自动回滚」的条件就回滚，回滚后同样 `notify_user`。

## 4. 升级节点

面板升级只把新的节点端放进面板机的 `pdnd-dist`，节点要在线升级才换（RUNBOOK 第 17 章）。节点按**轮次**升：一轮只升一个节点端版本，当天分三步升完，再盯 24 小时（用户 2026-12-10 定，代替原来「5 台先过一次晚高峰」；仿 Amp「先放少量、看不准就暂停加人」）。面板机上的定时器每分钟取样（平时也取，留 8 天）、判健康闸、推进。面板机上的是 `node-round.sh`，运维 orb 里看进度、点名升级、暂停自动开轮、排除哪几台用统一入口 `prod-upgrade.sh`（prod-ops「升级入口」），值班复核、停用 prod-ops 的 `node-upgrade.sh round-*`，用法与退出码在 prod-ops「节点在线升级」。

**谁来做：面板机自己推进**（xiaobai 12-11 定，代替「节点轮次」宿主线程与它一次性日程的接力：一步一醒、醒来又可能撞上面板升级，整轮走得断断续续）。面板机上的定时器 `pandora-node-gate.timer` 每分钟跑一次 `node-round.sh tick`：取样、判健康闸，再推进一步，开轮、开下一步、下发、等每台的结局、收轮都在这里做。下发经本机运维套接字（`pandora fleet`，只有 root 与面板账号连得上，审计记成系统），不用后台账号。AI 只在出事（判坏、暂停）和收轮时被叫醒，都走心跳与探测站：判坏、暂停带 `gate=bad|hold`，收轮后 24 小时内带 `round=<版本>`，探测站每个版本推一次，值班插件开一次性值班线程（运维项目）。轮次状态在面板机的 `/var/lib/pandora-node-round/`（`round-status` 看），不打标签、不靠聊天记录。面板机上的 `node-round.sh` 只跟着发版更新：`prod-upgrade.sh apply` 面板升级前从目标标签的检出推一次，发布包也带它、`tick` 换上包里的；`round-status` 等轮次子命令不推检出里的（prod-ops「节点在线升级」）。

**开一轮**（面板机自己开，北京时间 08:00 到 22:40）：没有在进行的轮次、面板的变更（`kind=panel` 的变更标记）没在进行、发布包里的节点端有在线服务器可升时开；取样不够 30 分钟就等攒够。这个发版序号失败过的不自己开（查明是误判的由值班 `round-start --retry`，见下面「重试一次」），已经升过一轮的不再开（之后才上线的服务器等下一个节点端版本）。它锁定这一版的节点升级包：之后的面板升级不换 `pdnd-dist`（新包收着，收轮时换上），所以一轮中途又出了新节点端不重来，收轮后下一分钟就开下一轮、直接升到最新的。**连续发版也盯满**（12-12 审查，xiaobai 同意；取代 12-11 的「第 3 步绿满 30 分钟就解锁新包」）：轮次期间收着更新的节点端时，第 3 步照旧盯满 24 小时、走第 4 步，收轮时才换上新包、下一分钟开下一轮。每一版都过完整的晚高峰，出了毛病分得清是哪一版的，经通道退回也只退一版。

**几步。** 一台服务器下的几台机器总在同一步里一起升（混着新旧版时订阅会去掉要求整台都支持的功能）。

1. **1 台**：固定试点（运维项目的 `NODE_PILOT_IDS`，跑 `round-status` 时写进面板机的 `pilot-ids`）的第一台；没设就挑覆盖协议与架构最多、用户不超过全部 10% 的一台。绿满 30 分钟。
2. **合计到一成**，绿满 30 分钟。
3. **其余全部**（每分钟至多发 8 台，发完再等结局：12-12 一次发 36 台把面板内存撑爆过），但每个权限组留一台在线的旧版（用户 12-11 定）：晚高峰里新版出了毛病，每组的用户还连得上一台旧版。组里已经有不升的在线旧版就不用留，一台能顾几个组就只留它；只有一台服务器的组整组留到第 4 步。升完再盯 24 小时（过一次晚高峰）。
4. **留下的**（与这期间新上线、能升的），绿满 30 分钟收轮；没有就在第 3 步盯完直接收轮。

一步的下发：拿变更标记、记这一步与基线、`pandora fleet upgrade`，之后每分钟看 `pandora fleet servers` 里每台的结局，都成功了才记这一步升完、放掉标记，健康闸从这时开始判它们。面板升级时健康闸照判、绿灯分钟照数（xiaobai 12-11 定，代替「面板的变更标记在就暂停」：12-11 九次面板升级，重启前 3 分钟到后 10 分钟在线服务器、在跑节点、在线用户、连接都没有下跌，而整段暂停让节点每一步白等一版面板）。只有面板真正重启的那一段（`pandora-serve` 停着，或起来不到 2 分钟，健康闸 `paused`）不判、不计数、不清零。夜里（22:40 到 08:00）不开轮、不开新的一步；已经发出去的照等结局，判、退回、收轮照常。离线、不支持在线升级、签名不对等「不能升」的不进；收轮的值班线程用 `prod-upgrade.sh status` 列出来写进通知（处理要重跑接入命令，RUNBOOK 17.4、17.5，问用户）。

**同一时间只做一件变更。** 每一步下发时拿面板机上的变更标记（`kind=node-wave`，25 分钟，等到每台的结局就放）；面板升级拿它（`kind=panel`）。节点碰上面板的标记就下一分钟再试，不用谁记得回来；面板升级碰上节点的标记，在面板机上原地等它放掉，最多 5 分钟（`PANDORA_UPGRADE_NODE_WAIT`），等不到才退出码 4，`deploy.sh` 照旧用一次性日程 20 分钟后再试。面板的变更标记只挡节点开新的一步，不挡绿灯分钟。

**健康闸分轻重**（判据在 `node-round.sh` 头注释）：
- **判坏（bad）只看确定的故障**：升过的服务器掉线、在跑的节点或在线的机器变少连续 2 分钟，或探测站经它的节点真连「升前通、升后连续两次不通」。有程序故障迹象的（人在线而在跑的节点、在线的机器变少）面板机当场经通道退回，核过四项（摘要、在线、在跑的节点、真连）才算恢复，没恢复的进待恢复清单交值班（prod-ops「面板机自动定向退回、待恢复清单」）。心跳带 `gate=bad`，探测站告警，值班插件在运维项目开一次性值班线程跑 `round-stop`：退回判坏的那几台（面板机已在退的跳过、交它复核），记这个版本失败与原因，收轮。待恢复清单不空不开新的一轮。
- **暂停（hold）看数字**：在线用户、连接相对还没升的服务器掉到一半以下连续 10 分钟，或取不到样本。在线用户不到 10 个的服务器不看这两项，发送速率只取样不判（12-11 拿生产取样重放，这两种都是误报的主要来源）。只停下放量，不退回；心跳带 `gate=hold`，同样开一次性值班线程复核（拿样本重放、看那几台的日志与探测站），不是版本的错跑 `round-resume`（这几台这一轮不再判这两项；对照组一起掉、单台断网这类机器或线路的问题带 `--note '不归开发：<现象>'`，不交开发、不通知），有证据指向版本才 `round-stop`。
- **面板的变更还没完时，硬故障先只暂停**（xiaobai 12-11 定）：变更标记 `kind=panel` 没到期（下载、备份、观察窗口、守护期）时碰上「判坏」的那几样，分不清是面板新版还是节点新版的错，记成暂停、不退回（问题里写着「面板的变更还没完，先只暂停、不退回」），面板自己的守护期先处理面板的问题。标记没了以后还坏着，健康闸下一分钟照判坏；已经好了的，值班复核后 `round-resume`（这几台不因此免判影响用户的两项）。
- 某一步没升成（推进暂停里写着没升成、`prod-upgrade.sh apply` 点名升级退出码 3）：复核那几台，**分清归谁**（xiaobai 12-12 定，根 AGENTS.md「常驻任务与自动化 › 职责划分」）：机器停机、断网、线路、后台填错的配置不归开发，`round-resume --note '不归开发：<现象>'` 记进这一轮、不开修复、不通知 xiaobai；新版本让节点起不来、反复崩溃、连接质量下降（对照组没事）才 `round-stop <那几台>`，`notify_user` 报哪台、原因、回退结果，在开发项目开修复。同一步里已经升好、正常的不回退。夜里（22:40 到 08:00）不开新的一步，健康闸与回退照常。

**重试一次**（用户 2026-12-10 定）：停下的版本查明是误判或工具问题（如拿记下的样本重放、健康闸照样误报），AI 直接 `round-start --retry '<为什么>'` 重试这一次，不用问；第二次失败就等更新的节点端。

**通知改动的线程**（xiaobai 12-11 定，与第 3 节同名一段同一个道理；改动线程不再给节点轮次宿主发消息，宿主越用越长）：面板上了生产，节点端的改动还没在节点上生效。所以改了节点端的提交（`git diff --quiet <基准> <版本> -- pdnd nodeapi ':(exclude)pdnd/tests' ':(exclude,glob)**/*_test.go' ':(exclude,glob)**/*.md'` 退出 1 的那段，口径与节点端发版序号相同，见 `.agents/rules/deploy-scripts-release.md`）由值班线程找出来通知，时机有两个：面板机收了轮（心跳带 `round=<版本>`，探测站推一条「节点轮次收轮」告警，值班插件开一次性值班线程；它先 `notify_user`：版本、升了几台、用时、`prod-upgrade.sh status` 里没升的与原因），或这一轮被停下、退回（`round-stop`，值班线程跑）。做的线程照下面四步，不给宿主发消息：

1. **版本与基准**：版本是这一轮的节点端版本（收轮的是告警里的版本，也是 `round-status` 的「上一轮」；停下时是 `round-status` 的 `VERSION`，停下的输出里也有，停完 `round.env` 就删了，先记下）。基准是已推的 `node/*` 标签里最新、且是这个版本祖先的那个（`git tag -l 'node/*' --sort=-creatordate`，逐个 `git merge-base --is-ancestor`）；一个都没有时用 `v2026.12.1796913503`（12-11 以前节点升到的最后一版）。
2. **找线程**：`git show origin/dev:.agents/skills/release/release.sh > /tmp/release.sh && bash /tmp/release.sh threads <基准> <版本> pdnd` 列出这一段改了节点端的提交现在的跟进线程（第 3 节「核验结果」登记的 `track/`，没登记的看 `Amp-Thread-ID` 尾注；外部 PR 的 squash 合并也在里面）。
3. **发**：每个线程 send_thread_message 一句。收轮：「你的节点端改动已随 <版本> 升到 <N> 台节点（<北京时间> 收轮），照 verify skill「合进 dev 之后」看节点那一侧」；停下：「<版本> 在第 <n> 步被停下：<原因>；收轮时还在新版 <A> 台、退回了 <B> 台、没升 <C> 台（`prod-upgrade.sh status` 的「收轮时」一行），照 verify skill 只核还在新版的那几台」（12-12 审查：停下不等于都退回了，不写「节点上没生效」）。报找不到或已归档就跳过，不重试。
4. **记一次**：发之前 `git ls-remote --tags origin '<标签>'`，标签已在就是这一结局通知过，不再发；发完推附注标签，收轮是 `node/<版本>`，停下是 `node-failed/<版本>`（指向这一版的提交，普通推送，不移动、不删；不匹配 `v*`，不触发 workflow），说明写「已通知（节点）<线程>，…」。节点这一侧只看这两种标签；面板一侧的「已通知」记在 `prod*` 标签说明里，面板上线时通知过的线程，节点这一侧照样再发一次。停下后重试成功，收轮时照常发。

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
- **Release 已建出来但包有问题**：不覆盖附件、不重用版本号（部署者可能已经装了，`get.sh` 遇到同版本目录内容不同会停下）。发一个新版本；问题严重时把坏版本改成 prerelease 或删掉（先问用户），新版本说明里写明。已发布的迁移文件不能改（包里的 `deploy/MIGRATE-MANIFEST` 安装时核，RUNBOOK 第 23 章）。
- **部署者要回退**：不能用 `get.sh` 装旧版本（新迁移已经跑过，旧二进制的 goose 遇到更高号迁移不报错，会跑在新 schema 上）。用 `upgrade.sh install <旧版本>`（prod-ops 的 `deploy.sh install`），它先用当前程序退迁移再装旧包，见 `panel/deploy/RUNBOOK.md` 第 21 章。

## 仓库设置（在本仓库以外，交给用户）

**自动发版要的 GitHub App 与 environment**（用户在 GitHub 网页上做，agent 没有权限，也不该有）：

1. 建 App：GitHub 右上角头像 → Settings → Developer settings → GitHub Apps → New GitHub App。名字随意（如 `pandora-release-<你的用户名>`），Homepage URL 填仓库地址，Webhook 一栏取消勾选 Active。Repository permissions 只给两项：Contents 选 Read and write，Workflows 选 Read and write（Metadata 会自动变成 Read-only）；别的都不给。Where can this GitHub App be installed 选 Only on this account。点 Create GitHub App。
2. 在 App 页面记下 App ID；往下 Private keys → Generate a private key，浏览器会下载一个 `.pem` 文件。
3. 同一页左侧 Install App → 你的账号旁 Install → Only select repositories 选 `shiheishan/pandora` → Install。
4. 仓库 Settings → Environments → New environment，名字 `auto-release`。Deployment branches and tags 选 Selected branches and tags，加 `main` 与 `dev` 两条。不要加 Required reviewers（会让每次发版等人点）。
5. 在这个 environment 的 Environment secrets 里加四个：`RELEASE_APP_ID`（第 2 步的 App ID）、`RELEASE_APP_PRIVATE_KEY`（`.pem` 文件的全部内容，含首尾两行；存好后删掉本地文件）、`RELEASE_HANDOFF_URL` 与 `RELEASE_HANDOFF_SECRET`（值班插件生成的交接地址与签名密钥：在运维项目里专用的「值班插件 webhook 宿主」线程里让 Amp 重新加载配置后，在那个 orb 的终端里 `cat ~/.config/prod-oncall/release-webhook-url ~/.config/prod-oncall/release-hmac-secret` 看，两样都当密码对待）。
6. 告诉开发项目里的 agent「App 配好了」：它等 `main` 上有了 auto-release.yml，按「自动发版的开关」打开开关并触发一次核对。

App 令牌一小时就过期、只对本仓库、只有这两项权限；私钥只在需要部署分支是 `main` 或 `dev` 的 environment 里。能往 `dev` 推代码的人本来就能发版，这把钥匙没给他们更多权限。

建议在 GitHub 仓库设置里打开 **Immutable releases**（发布后附件与标签不能再改）和限制谁能创建 `v*` 标签的 **Rulesets**。这些不在代码里，没开之前在给用户的发版说明里提醒一次。
