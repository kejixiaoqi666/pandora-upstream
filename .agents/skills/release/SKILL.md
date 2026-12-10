---
name: release
description: pandora 发版到生产：release.sh plan 挑 dev 上已过绿灯闸的提交并出一页摘要，release.sh ship 把 main 快进到它并推 v* 标签，release.yml 出包、来源证明、建 Release，再在运维项目里用 prod-ops 的 deploy.sh 升级生产（出事自动回滚，升完通知；只有不在事务里的迁移先问用户）、静默复查，节点端有新版本时按轮次分三波在线升级节点（5 台金丝雀过一次晚高峰、再到四分之一、再其余，健康闸自动盯）；以及发错了怎么办、演练与实装验收。用户说「发版」「发个 Release」「打 tag」「部署到生产」「上线」「v2026.x」，或要演练发布流程、检查发布包、验证 get.sh 一条命令安装时使用。
---

# 发版

链路（仿 Amp 团队：主线绿了就发，人只在后果大的地方点头，agent 自己盯发布）：`dev` 上过了绿灯闸的提交 → `main` 快进到它并推 `v*` 标签 → `.github/workflows/release.yml` 再核一次绿灯闸、构建 amd64 / arm64、出来源证明、建 Release → prod-ops 的 `deploy.sh` 升级生产（先加密备份，观察 5 分钟，不健康自动回滚）→ 静默复查。部署者看的说明在 README「部署」一节。

## 谁来点头（用户 2026-12-08 定）

用户原话：「代码通过了检查，说明没有大问题，小问题可以修复处理，大问题有回滚。升级了以后通知我一下就行，让我知道有这个事情。」

- **出 GitHub Release 不用问，dev 绿了就发**（用户 2026-12-10 定，仿 Amp「main 绿了就部署」）。触发是事件，不是钟点：改动线程收到自己推进 `dev` 的那次 CI 全绿后，用 send_thread_message 给发版线程（T-01a25397-4eca-71ed-b0d0-e39dd15e8da9）发一句「dev <提交> 绿了」（verify skill「合进 dev 之后」）；发版线程收到后另开一个 Sonnet 线程跑下面的 `plan`，有可发的就 `ship` 并看 release.yml 跑完。别的线程也可以随时手动 `plan` → `ship`，同样不用问。
  - **同一时间只有一版在路上**：最新的 Release 还没有 `prod/`、`prod-guard/`、`prod-failed/` 标签时，`plan` 退出码 4「已排队」，不发新的；再看那一版有没有人接着：有 `prod-start/` 且说明里的运维线程还在跑（get_thread_status），就只回一行等它；没有 `prod-start/`（手动发的、出包后发起线程断了），或运维线程已结束却没打结果标签，就由本线程照第 3 节把这一版交给运维（打 `prod-start/`），免得它永远挡着后面的版本。「按顺序先升」时中间版升完接着交目标版，不等下一次 `plan`。那一版过了观察窗口（`prod-guard/`）或有了结果后，发版线程收到运维线程的回报，另开一次发版运行再跑 `plan`，这段时间合进来的提交一起进下一版。所以连着合几次只出一版，守护期里就能把下一版的包出好，守护期一过就交升级。
  - **晚上的截止**：北京时间 21:15 以后到 08:00 的触发只跑 `plan`、不 `ship`（21:15 再出包加升级与观察，22:00 前结束），留给次日 08:21 的定时兜底。
  - **兜底**：Amp 定时任务每天 08:21、14:21、20:21 各跑一次同样的流程（定义在发版线程上，每次另开一个 Sonnet 线程），补发夜里攒下的、接住丢了的触发；没有可发的只回一句「没有新东西」，保持安静。兜底时另看一眼：有 `prod-start/` 超过 90 分钟、运维线程还没回报（get_thread_status 看它），卡住了就 `notify_user`。
- **只改说明、skill、测试、CI 的不出 Release**（用户 2026-12-10 定）：发布包与线上行为都不变，`plan` 退出码 3，下一个真改动的 Release 一并带上。
- **升级生产不事先问，升完通知**：Release 出来后直接按第 3 节升级生产，升完用 `notify_user` 告诉用户版本、用时、告警；回滚了或交运维（`deploy.sh` 退出码 2、3）、升完的复查有告警也 `notify_user`，没告警不打扰。兜底在升级脚本里（用户 2026-12-08 定：点头只有知情作用，真正的保护是发布前检查和回滚）：upgrade 与 install 都先加密备份，装完观察 5 分钟、再守 25 分钟（只改前端页面的版本不守，见第 3 节；重启、readyz、新出现的报错暴增、节点在线少 20%，每分钟判），出事自动回滚；回滚要退迁移的只在头 5 分钟里自动退，之后交运维（prod-ops「什么时候自动回滚」）。
- **例外：夜里不发**：北京时间 23:00 到次日 08:00，自动发版的定时任务与没有用户当场叫的线程只跑 `plan`，不 `ship`、不升级生产（做法见 prod-ops 红线「夜里只许回滚，不发新版本」）。用户在对话里当场说「发版」「升级」的，夜里也照做，下面各条照常适用。
- **带新迁移的版本照样直接升**（用户 2026-12-08 定，含走 install 的、不止一条迁移的、回滚兼容检查没过的）：`diff` 摘要里有新迁移（自生产当前版本以来）时看它最后一行「迁移升级」，通知用户时写明带了哪些迁移、出事怎么回滚：
  - 「直接升，只换程序回滚」：发版时的回滚兼容检查（release.yml 的 rollback-compat，结论写进发布包的 `PANDORA_ROLLBACK_SWAP_FROM`）验证过生产那一版的程序跑得了新表结构，出事不丢数据。
  - 「按顺序先升 <版本>」：生产跳过了版本，先升紧挨着生产的那一个 Release，升完再对下一个出摘要，逐版升（每一步的兼容检查验证的都是它的上一版）。
  - 「直接升，回滚要退迁移」：兼容检查没过、没结论、登记了 `panel/db/ROLLBACK-BREAKING`，或走 install。头 5 分钟出事自动退迁移回去（会丢这几分钟写进新列的数据）；之后出事升级脚本不退，退出码 3 交运维。
- **例外：只有不在事务里的迁移先问**：「迁移升级：先问用户」只在有 `-- +goose NO TRANSACTION` 的迁移（或读不到迁移文件）时出现，中途失败会留下一半、自动回滚退不干净。升级前给出摘要问「把 vX 升级到生产？」；用户这一轮已经说了「发版」「部署到生产」「上线」之类（Amp 里存的「发版」快捷 prompt 也是），就是这次同意，不再问，但升级前先把摘要（版本号、是哪条迁移）贴进线程再开始。这一次同意只管这个版本，没得到同意前后面的版本也不升（它们同样带着这条迁移），只出 Release。

- **节点跟着发版自动升，升完通知**（用户 2026-12-10 定，原话「ai 做吧，我觉得现在日常运维都交给 ai 了，那就直接让 ai 升级的时候升级会更方便」）：面板升级成功、过了守护期，节点端有新版本时按第 4 节由节点轮次线程分三波升，不事先问；健康闸判坏就停、退回那台，`notify_user` 告诉用户。

另外要单独问的只有：要退迁移的回滚、迁移对账要人确认（`needs-confirmation`）、在面板机上跑演练（`rehearse.sh`）、删远端标签或 Release。`dev`、`main` 都不强制推送（根 `AGENTS.md`「仓库约定」）。

## 1. plan：挑提交、出摘要（只读）

```bash
bash .agents/skills/release/release.sh plan            # 或 plan <提交>，指定 dev 上某个推送头
```

它从 `dev` 最新的推送头往回找第一个能过绿灯闸（`.github/scripts/release-gate.sh`，与 release.yml 同一个）的提交：上一个 Release 以来 dev 各 workflow 最近一次都绿、有覆盖节点端代码的 ARM64 race。最新的还没跑完 CI 就发前一个绿的，不用等；都不过时它打印原因（红了按 ci-triage skill 修，ARM64 因故没跑用 `gh workflow run pandora-native.yml --ref dev` 补）。退出码 0 是有可发的，4 是已排队（上一个 Release 还在路上：没有 `prod/`、`prod-guard/`、`prod-failed/` 标签），3 是没有新东西（包括上个 Release 以来只改了说明、skill、测试、CI 与探测站，清单是 `release.sh` 的 `NO_RELEASE_PATHS`；发布包里的 `panel/deploy/RUNBOOK.md` 不算说明，出包用的 `release.yml` 与 `rollback-compat.sh` 不算 CI），1 是出错或被拦（包括这个提交已打过标签：release.yml 还在跑或失败了，不再给它打新号）。摘要里有：版本号（`v<年>.<月>.<Unix 秒>`，用户 2026-12-08 定，仿 Amp 的时间戳版本号：机器按出摘要那一刻算，不用人取号；按语义化版本比较只往前走，比以前按当月序号取的 `v2026.12.17` 等都大；节点在线升级比的是节点端的发版序号 serial，不看版本号）、提交列表、新迁移、生产走 upgrade 还是 install、守护期守不守（只改了前端页面的不守）、DB-IP 钉过期时直接阻断（换钉见 RUNBOOK 第 20 章）。

改了热路径的，发版说明里写上改前改后的数字（`perf-compare.yml`，见 `panel/tests/perf/gate/README.md`）或「没比」；认证、钱、迁移、节点通道的改动合 dev 前已走过 reviewing-changes skill 的合入前审查。

## 2. ship：推 main 与标签

```bash
bash .agents/skills/release/release.sh ship <提交> <版本>    # plan 最后一行原样照抄
gh run watch <run-id> --exit-status                       # ship 打印的 run，约 9 分钟
```

`ship` 再过一次绿灯闸，本地打附注标签，`git push --atomic` 一次推上 `main` 快进与标签，然后打印 release.yml 的 run。不能快进时它拒绝：有人直接往 `main` 提交过，先把 `main` 合回 `dev`（工作分支 → `dev`、等绿），再从新的绿提交发。之后不逐步汇报，升级生产后的通知见第 3 节。

推 `main` 与标签用 orb 里用户自己的 GitHub 身份：Actions 自带的令牌推不了含 workflow 改动的 `main`，它推的标签也触发不了 release.yml，所以自动发版放在 Amp 定时任务里，不放进 GitHub Actions。

run 绿了核一眼附件：`gh release view <版本> --json assets --jq '.assets | length'` 是 8（两个架构各一个包、`.sha256`、`.manifest.sha256`，加 `get.sh`、`SHA256SUMS`）。校验和、来源证明、清单签名 release.yml 里都核过了。

## 3. 升级生产并复查

这一节要生产凭据，只在运维项目 `xiaobai/pandora-ops` 的线程里做（prod-ops skill「在哪个项目里做」）。`plan`、`ship` 不要生产凭据，开发项目、运维项目里都能做（用 orb 里用户自己的 GitHub 身份）。

**从开发项目发起**（比如每小时自动发版的线程）：拿不到生产当前版本，基准取版本号最大的 `prod/<版本>` 标签，再用 `release.sh diff <基准> <版本>` 出摘要。升级状态都记在只追加的附注标签里，不靠聊天记录：`prod/` 表示已升级，`prod-start/` 表示已交给运维线程（说明里写线程链接），`prod-asked/` 表示带迁移、已问过用户，`prod-guard/` 表示已过观察窗口、守护期中（面板机上自己盯，出事自己回滚），`prod-failed/` 表示失败或回滚。这些标签普通推送，不移动、不删；它们不匹配 `v*`，不触发 workflow。运维线程回报「观察窗口过了」时，发版线程另开一次发版运行，由它打 `prod-guard/` 标签，先通知做这些改动的线程（见下面「通知改动的线程」），再跑一次 `plan`（有可发的就 `ship`，只出包）；回报最终成功后同样另开一次运行打 `prod/` 标签。没有新迁移、或「迁移升级」一行说直接升的，直接交给运维项目升级；说「按顺序先升 <版本>」的，交的是那个版本，它升完下一轮再对最新的 Release 出摘要；说先问用户的，问了、同意了再交。交的做法：用 create_thread 在运维项目里开一个线程（`project` 填 `xiaobai/pandora-ops`），交代版本号、摘要（走 upgrade 还是 install、有没有新迁移）、带迁移时用户同意的原话，以及回报一律发给发版线程 T-01a25397-4eca-71ed-b0d0-e39dd15e8da9（不发给开它的发版运行：运行开完升级就归档，归档的线程收不到消息）。同一时间只交一个升级：上一个运维线程还没回报最终结论（守护期也算没完），就不开新的，等它回报后用最新的 Release 再交。

**线程怎么收尾**（「常驻线程位置和归档规划」T-01a25f0a-c036-7490-9c09-68f821cdf52a 定）：
- **发版线程**（T-01a25397，常驻，不归档）：每次收到「dev <提交> 绿了」「观察窗口过了」或最终结论，开完发版运行就用 `update_thread` 把自己设成 `snooze: "next_message"`。
- **发版运行**（每次另开的 Sonnet 线程）：`plan` 退出码 3、4 回完一行后，或退出码 0 开完升级线程、打好 `prod-start/` 后，最后两步依次是 `update_thread(thread: T-01a25397, snooze: "next_message")`（fresh 定时每次开跑都会解除宿主的「等我被需要」，要由运行放回去），再 `update_thread(archived: true)` 归档自己。它开的升级线程不用管，会挂到发版线程下面。
- **升级线程**（运维项目）：1 小时复查那次日程跑完、复查做完后归档自己；退出码 2、3 时照 prod-ops 处理完再归档。日程没跑完不能归档（归档会停掉日程）。要人做事时先 `notify_user` 一句话说要人做什么，再 `update_thread(parent_thread: null)` 把自己提到顶层（挂在 snooze 着的宿主下面看不见）。

**通知改动的线程**（用户 2026-12-10 定，仿 Amp 团队「改动上线并确认有效，线程才算结束」，verify skill「合进 dev 之后」）：打好 `prod-guard/<生产版本>` 后（观察窗口过了就通知，不等守护期），`bash .agents/skills/release/release.sh threads <旧基准> <生产版本>` 列出这一段提交的 `Amp-Thread-ID`，对每个线程用 send_thread_message 发一句「你的提交已在生产 <版本> 上（<时间>，守护期中，出事还会自动回滚），照 verify skill「合进 dev 之后」用只读账号看一下」。守护期过了不再发。升级失败、回滚了（打 `prod-failed/` 时）同样对 `<旧基准>` 到 `<那个版本>` 的线程各发一句「<版本> 升级失败或回滚了：<原因>，没进生产」。发版线程与发版运行自己、已经归档的线程跳过（send_thread_message 报找不到或已归档就跳过，不重试）。

**发版时 dev 的 CI 红了**：红的是改动线程自己推的提交，由它修（verify skill）。发版运行是 fresh 的、用完就归档，记不住上一次运行做过什么，所以「同一个提交只提醒一次」靠线程标签 `ci-red-<提交前 7 位>` 记，跨运行可见：先用 find_thread 按 `label:ci-red-<提交前 7 位>` 查，已有线程（不论是被提醒的改动线程还是 ci-triage 线程）就只回一行「仍红，在 <线程> 修」，不再发。没有时，按红的那个提交的 `Amp-Thread-ID` 找到线程，用 get_thread_status 看它：还在、没归档就发一句「<提交> 的 <workflow> 红了，发版被挡住」，再用 update_thread 给它加上这个标签（`labels.add`）；找不到线程或已归档，才用 create_thread 在开发项目开一个线程按 ci-triage skill 修，`labels` 填这个标签。

**用户直接在运维线程里说「发版」**：没有发起线程，这一个线程从头做到尾：第 1、2 节的 `plan`、`ship`，再照下一段升级。开始升级前看有没有别的升级在进行（有比最大的 `prod/` 更新的 `prod-start/` 标签，且它说明里的运维线程还没回报），有就等它，不并行升；没有就自己打 `prod-start/<版本>`，说明写本线程链接。过了观察窗口打 `prod-guard/<版本>`，结束后按**实际升到的版本**打 `prod/<版本>`（「按顺序先升」时是那个中间版本），失败或回滚了打 `prod-failed/<版本>`，免得每小时的自动发版拿错基准。打完标签同样照上面「通知改动的线程」发消息。

**在运维项目里**：先用 `deploy.sh status`（prod-ops skill）看生产实际版本，`bash .agents/skills/release/release.sh diff <生产当前版本> <版本>` 重出摘要。「迁移升级」说先问而交代里没有用户对这个版本的同意原话，就停下，`notify_user` 带上摘要问用户，并回报发版线程，不升级；说「按顺序先升 <版本>」就升那个版本（不用问），回报时写明升的是哪一版；其余按 prod-ops skill「发布」一节跑 `deploy.sh upgrade <版本>`（摘要说走 install 就用 `install`；摘要说「守护期：不守」就带 `PANDORA_UPGRADE_GUARD_SECONDS=0`）。`deploy.sh` 跑完就绪与 5 分钟观察窗口（约 7 分钟）就返回，不干等守护期：退出码 5 表示观察窗口过了、守护期由面板机上的单元自己盯，马上回报发版线程「<版本> 过了观察窗口」，再用 building-schedules 设一次 25 分钟后的一次性日程跑 `deploy.sh wait <单元名>`（单元名照退出码 5 那一行抄，写进日程的提示；不给单元名会取最近一次，可能是之后别的升级、回滚。它跟到守护期结束、按结论退出 0、2、3），之后照下面的退出码处理。退出码 0 就跑一次 `check.sh` 与发布前比，用 `notify_user` 告诉用户版本、用时、告警（带迁移的写明是哪些迁移、出事怎么回滚），回报发版线程，再用 building-schedules 设一次 1 小时后的复查（`check.sh`，看这一小时的服务端报错排行与告警，没告警不打扰用户；用户 2026-12-10 定：守护期 30 分钟，之后再盯一小时日志），节点交给第 4 节的节点轮次线程；退出码 2（已自动回滚）、3（守护期里不健康而回滚要退迁移，或回滚退不动迁移、服务已重新起来）照 prod-ops「发布后复查」处理并 `notify_user`；4（忙：节点的一波还在观察）用一次性日程 20 分钟后再跑。复查有告警、触发 prod-ops「什么时候自动回滚」的条件就回滚，回滚后同样 `notify_user`。

## 4. 升级节点

面板升级只把新的节点端放进面板机的 `pdnd-dist`，节点要在线升级才换（RUNBOOK 第 17 章）。节点按**轮次**升：一轮只升一个节点端版本，分三波，面板机上的健康闸每分钟盯着，出事自动停、退回那一台（用户 2026-12-10 定：先过一次晚高峰再升满）。工具是 prod-ops 的 `node-upgrade.sh round-*`（面板机上的一半是 `node-round.sh`），用法与退出码在 prod-ops「节点在线升级」。

**谁来做。** 运维项目里一个长期的「节点轮次」线程负责每一轮（建它与它的日程归运维的统筹，不在本 skill）。升级了面板的运维线程不升节点，只在通知里写一句「节点端有新版本 <版本>，由节点轮次线程升」。轮次状态在面板机的 `/var/lib/pandora-node-round/`（`round-status` 看），不打标签、不靠聊天记录。

**开一轮**（`round-start`，白天）：没有在进行的轮次、面板发布包里有比节点新的节点端（`list` 里有「可升到」）时开。它锁定这一版的节点升级包：之后的面板升级不换 `pdnd-dist`（新包收着，收轮时换上），所以一轮中途又出了新节点端不重来，下一轮直接升到最新的（节点只认更新的版本，跳过中间版本没关系）。上一轮失败过的同一个版本不再开（等修复出更新的节点端）。

**三波。**

1. **第 1 波：5 台金丝雀。** 两台固定试点（运维项目环境变量 `NODE_PILOT_IDS`，空格分隔：一台只有 IPv6、一台普通；没设时按 prod-ops 挑好设上），再按覆盖补齐：生产在用的每种协议、每种 CPU 架构至少一台，补的这几台合计在线用户不超过全部的 10%。要在健康闸绿着的情况下过一次晚高峰：北京时间 20:00 到 23:00 里绿满 60 分钟。
2. **第 2 波：合计到四分之一**，第 1 波过了晚高峰后的白天（通常次日 08:00 以后）开，绿满 60 分钟。
3. **第 3 波：其余全部**（超过 50 台的分几次发），绿满 60 分钟收轮。

`round-next` 到点就开下一波，没到点只说还差什么，所以节点轮次线程按日程（如每天 08:00 起每小时一次）调它即可。离线、不支持在线升级、签名不对等「不能升」的不进波次，收轮时列出来，在通知里写明（处理要重跑接入命令，RUNBOOK 17.4、17.5，问用户）。全部升完 `notify_user`：版本、升了几台、用时、没升的与原因。

**同一时间只做一件变更。** 每一波开始时拿面板机上的变更标记（`/var/lib/pandora-upgrade/change-in-progress`，`kind=node-wave`，70 分钟）；面板升级同样拿它（`kind=panel`）。后到的一方退出码 4（`deploy.sh`）或 6（`node-upgrade.sh`），什么都没动，用一次性日程 20 分钟后再试。面板升级的那几分钟健康闸暂停（节点都在重连），不清零。

**健康闸判坏就停。** 判据在 `node-round.sh` 头注释：已升完的服务器掉线、在跑的节点变少连续 2 分钟，或在线用户、连接、发送速率相对还没升的服务器（对照组）掉到一半以下连续 10 分钟。判坏时面板机马上跑一轮巡检，心跳带 `gate=bad&gate_server=<id>`，探测站叫醒值班线程；值班线程跑 `node-upgrade.sh round-stop`：退回判坏的那几台，记这个版本失败，收轮。`upgrade` 本身没升成（退出码 2、3）时由发起它的线程照 prod-ops 处理那几台，再 `round-stop <那几台>`。之后 `notify_user` 报哪台、原因、回退结果，在开发项目开修复。同一波里已经升好、正常的不回退。夜里（22:40 到 08:00）不开新的一波，健康闸与回退照常。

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

建议在 GitHub 仓库设置里打开 **Immutable releases**（发布后附件与标签不能再改）和限制谁能创建 `v*` 标签的 **Rulesets**。这些不在代码里，没开之前在给用户的发版说明里提醒一次。
