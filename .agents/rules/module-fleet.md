---
globs:
  - "panel/internal/module/fleet/**"
---

# 机群模块（fleet）：节点 CA、一键安装分发、在线升级、收敛

服务器、机器（实例）、接入身份、会话、心跳与在线升级的会话收发仍在 node；fleet 只管下面四件事。

## 属主与端口
- 表：`node_ca`（单行，id 恒为 1）与 `server_instance_upgrades`（迁移 00226：一行是一台机器的一次在线升级任务，`instance_id` 外键到 node 的 `server_instances`；`repo/repo.go`）。旧表 `server_upgrades`（00060，一台服务器一条）原样留给上一个 Release 的程序（只换程序的回滚后它照常能发起升级），这一版不读写它；下一个 Release 发出去之后写迁移删掉。收敛的设置在 `fleet_rollout`（单行，id 恒为 1）与 `fleet_rollout_excluded`（迁移 00242；`repo/rollout.go`）。别的模块不读写这几张表。
- fleet 不 import node。要的服务器事实、会话收发、实时推送与下载地址只经 `Servers` 端口（`service/ports.go`），由 node 的 `service/fleet_port.go` 实现；node 反过来经同文件的 `Fleet` 接口调 fleet。升级与 CA 的类型都定义在 fleet。端口加方法时两边接口与 `fleet_port.go` 里的编译期断言一起改。装配在 `app/wire.go`（`UseServers` / `UseFleet` / `UsePdndDist`）；`MissingPorts` 只要求 `Servers`（`UsePdndDist` 是配置值）。

## 节点 CA（`service/ca.go`、`service/ca_store.go`）
- `LoadOrCreateCA` 只在 serve 启动时由 `app/node_channel.go` 调：没有就生成并 `InsertCAIfAbsent`（ON CONFLICT DO NOTHING）后重读，再核对库里的 `spki_sha256`。私钥经 Sealer 封存，AAD 是 `caKeyAAD`：改了这个串，库里的私钥就打不开。
- CA 指纹 = `"sha256:" + hex(SHA-256(SPKI DER))`（`SPKIFingerprint`），即节点安装命令 `--ca-sha256` 钉的值，口径不能改。
- `ServerIDFromCert` 只认恰好一个 URI SAN，且与 `ServerSPIFFEID` 的规范形式（`spiffe://pandora/server/<小写 uuid>`）逐字相同；node 的 `wire/tls.go` 靠它从客户端证书取服务器 id，不要放宽。

## 一键安装分发（`service/pdnd_dist.go`、`handler/pdnd_dist.go`）
- 公开、不登录的根路径：`GET /pdnd/install.sh`、`/pdnd/bin/:name`、`/pdnd/sha256/:name`（`RegisterRoot`）。产物名只认 `PdndArtifactAllowed` 的两个，文件经 `os.OpenInRoot` 打开，对外错误不带目录路径；摘要按（大小、修改时间）缓存。
- 二进制的强 ETag 是内容摘要，gzip 版另用 `"<sha>-gzip"`，`Cache-Control: no-cache`；脚本与校验和 `no-store`。非 JSON 的写响应只在 `handler/pdnd_dist.go`（depguardgen 模板的 forbidigo 白名单按这个路径放行）。
- 面板地址：`pdndOrigin` 把 `public_base_url` 规范成能原样替换进 bash 双引号的串（`@@PANEL_ORIGIN@@`，只收 https、回环才收 http、字符限 `pdndOriginSafe`）。安装脚本（`PdndInstallScript`）与升级下载前缀（`pdndDownloadBase`）都优先用 node 给的 `InstallBaseURL`（设了通信域名就是它），两处同一口径，改一处要改另一处。
- 安装模板 `service/pdnd_install.sh.tmpl`（embed）里内联的 systemd 单元与 `pdnd/release/` 下的同名文件逐行比对，改了一起改：主单元对 `pandora-native.service`（`TestInstallScriptUnitMatchesPackaged`），升级 path / 助手对 `pandora-native-upgrade.{path,service}`（`TestInstallScriptUpgradeUnitsMatchPackaged`、`TestPackagedUpgradeUnitsContract`），内核层防御对 `pandora-native-defense.{path,timer,service}`（`TestInstallScriptDefenseUnitsMatchPackaged`）。pdnd 侧的缺省路径由 `pdnd/main_test.go` 对同一份 unit 钉住。
- 脚本契约见 `TestInstallScriptContract`：令牌只经 `--token-stdin` 传、用完 `unset TOKEN`；整段包在函数里，最后一行才调 `main`（`curl | bash` 时不会读到半截脚本）。网络参数交给节点端的 `net-tune` 子命令，脚本只调它，失败只告警。
- 重装时配置在接入之前校验（`pandora_precheck_config`，`TestInstallScriptPrechecksConfigBeforeEnroll`）：接入会用掉令牌、作废原来的身份，所以先用新程序 `validate-install --config-only` 查改写后的 `config.json`（连同 `panels.d/`），这一版不认得的键在这一步停下、原有安装与令牌都不动。`config.json` 与 `panels.d/` 有一个在就查，两个都没有才算首装跳过。节点端的严格解析（`DisallowUnknownFields`）不放宽。
- 配置只渲染一次：`pandora_stage_config` 在接入之前写出 `config.json.new`，预检、`pandora_validate` 与 `pandora_commit_files` 都用这一份，`pandora_prepare_files` 只写 unit，不再渲染（同一测试数着 `pandora_render_config` 只有一处调用）。`pandora_stage_config` 只给首装建配置目录，已有目录的属主与权限在接入之后才由 `pandora_prepare_files` 收齐（`install -d` 会改已有目录，预检失败时原有安装要原样不动；同一测试守着）。

## 在线升级（`service/upgrades.go`、`service/pdnd_manifest.go`、`repo/upgrades.go`；设计见 `docs/architecture.md` 11.6）
- 信任根在节点，面板不验签。`PdndTarget` 只查：清单与 `.sig` 都在（签名只看结构：key_id 是 16 位小写 hex，sig 解码后 64 字节）、schema 1、version 合法、serial 在 1..MaxInt64（库里是 bigint）、只认 linux-amd64 / arm64 和白名单文件名、托管二进制的摘要与清单一致。原因依次是 `manifest_missing` → `signature_missing` → `manifest_invalid` → `binary_mismatch`。清单与签名的原字节按（大小、修改时间）缓存，所有调用方共享，只读不改。
- 按机器（用户 12-10 定：多机服务器的每台机器都要在线升级）：一个服务器 id 下可以有几台机器（node 的 `server_instances`），会话事实经 `Servers.UpgradeSessions` 逐台给（主实例在前），`upgradeBlock` 逐台判，`serverUpgradePlan` 收齐能升的机器；有一台能升，服务器就「可升到」，都不能时服务器的原因取 `blockRank` 最前的那台（正在升级 → 要人处理的 → 已是最新），一台旧节点藏在最新的主机器后面也看得见。没连着的机器不在计划里，重新连上后服务器又显示「可升到」，下一次发起补上。
- `upgradeBlock` 的判定顺序：未结束任务 → 发布包原因 → 非 ready → 没在线会话 → 没协商 `upgrade_v1` → 清单里没有这台的架构 → 摘要已是目标 → `build_serial` 不比目标新（目标的 serial 只在节点端代码改了时才变，见 `deploy-scripts-release.md`；二进制里写了版本号、摘要每版都不同，所以节点端没变时最新的服务器落在 `serial_not_newer`，前端按「已是最新」处理）。架构、`build_serial` 与「已是目标」用的二进制摘要都取这台机器的 Hello 自报（`SessionUpgradeInfo`，只在会话里，不落库），不用后台可改的 `servers.architecture`，也不用只记主实例的 `servers.binary_sha256`。原因码（`upgrade_types.go` 的 `UpgradeBlock*`）与前端 `admin/screens/servers/upgrade.ts` 的 `UPGRADE_REASON_TEXT` 是同一张表（`servers/upgrade.test.ts` 钉着码表）；`UpgradeBatchMax`（50）= 前端 `UPGRADE_BATCH_MAX`。加码或改上限两边一起改。
- `RequestUpgrades`（`POST /v1/servers/upgrade`，RequireAuth + 幂等作用域 `server_upgrade`）：可选 `instance_ids`（≤50 台机器，12-11 按机器升级）：给了就只看所列服务器下被选中的机器（`serverUpgradePlan` 的 `only`），没选中的不建任务、它们的未结束任务也不挡；选中的机器不在某台所列服务器下或没连着，那台按 `not_connected`（有未结束任务时 `in_progress`），审计带 `machine_filter`。去重后 1..50 台；没装配分发回 503，发布包不可用整单 409。一个事务里逐台服务器判，给每台能升的机器各插一条 sent（同一次发起的几条 `created_at` 相同；部分唯一索引 `server_instance_upgrades_open_key` 按 `instance_id` 挡下同一台机器的第二条未结束任务；一台机器也没建上的服务器回 `in_progress`），审计 `server.upgrade_requested`（带 `instance_ids`）。提交后（`tx.AfterCommit` 键 `node:upgrade_dispatch`）经 `Servers.SendUpgrade(服务器, 机器)` 排 `Command.upgrade` 到那台机器的会话：排上了才写 `sent_at`，排不上当场记 failed + `not_connected`；一台服务器有一台排上了结果就是 OK，一台都没排上才回 `not_connected`。
- 后台显示：服务器的「最近一次升级」是 `rollupJobs` 把各台机器最近一次任务汇总的：只看目标版本与最晚那次发起相同的各台（重叠发起时较早那次的失败不会被后来补发另一台的成功盖掉）与仍没结束的，有没结束的就是升级中，其次装回旧版失败、超时、失败、已装回旧版，全部成功才是成功；目标版本取最晚那次发起的。机器列表（node 的 `ServerInstances` 经 `InstanceUpgradeViews`）每台显示自己最近一次任务，并逐台给出能不能升（`upgradeBlock` 同一口径：没连着是 `not_connected`），后台据此给单台「升级」按钮。
- 状态只在 `repo/upgrades.go` 带旧状态条件的 UPDATE 里改，影响 0 行就当别处已处理。staged 只能从 sent 来；failed / rolled_back 可以从 sent、staged、succeeded、timed_out 来（以节点回报为准）；回报与 Hello 对账都只动发出它的那台机器的任务（UPDATE 带 `instance_id`；实例 id 由 node 从会话的 ctx 取，没有时按主实例）。Hello 自报摘要等于目标 → succeeded，只翻这台机器未结束的任务或它最近一次已超时的任务。一台机器的「最近一次任务」（显示、汇总、退回判定与这里的对账同一口径，`repo/upgrades.go` 的 `latestUpgradeOrder`）跳过被节点以 `busy` 拒掉的任务，只有它们时才取它们：旧任务超时后重发、节点还在跑旧任务时会对新任务回 busy，新任务没执行，机器的结局（成功、随后装回旧版）都回报在旧任务上。节点以 `draining` 推迟的任务（上一代还在排空，整次没执行、没有在跑的旧任务）不跳过，显示与汇总要看得见；退回资格（`LatestExecutedUpgrades`）与 Hello 对账超时任务按「最近一次真正执行的」（`executedUpgradeOrder`，busy 与 draining 都跳过），推迟过一次不遮掉可退回的成功升级（守卫 `TestUpgradeDrainingVisibleAndKeepsRevert`）。每次状态变化调 `Servers.ServerChanged`。原因码与详情由 node 先规整（`fleet_port.go`：≤64 字、详情截到 1024 字节，与库里 CHECK 一致），fleet 原样落库，空原因记 `unknown`。Hello 里的 `last_upgrade` 记不上时，node 让建流失败（`ErrUpgradeOutcomeUnrecorded`，`session_store.go`）；每台机器都这样对账自己的结局。`servers.agent_version` / `binary_sha256` 仍只记主实例，各台的版本看 `server_instances`。
- 经通道退回（`service/reverts.go`，`POST /v1/servers/revert`，幂等作用域 `server_revert`，请求与响应同升级）：退回任务与升级任务同表（`kind = revert`，迁移 00229；上一版程序插的行取缺省 `upgrade`），同一套状态、对账、超时。`revertBlock` 逐台判：有未结束任务 `in_progress` → 没协商 `revert_v1`（`SessionUpgradeInfo.RevertV1`）`no_revert_support` → 最近一次任务不是 48 小时（`RevertWindow`，与 pdnd 同值）内成功的升级、没记 `from_*`、现在跑的不是那次的目标 `nothing_to_revert`；目标是那次任务的 `from_version` / `from_sha256`，`target_serial` 照抄只供显示。每次（建没建上任务）写审计 `server.revert_requested`。下发同样经 `Servers.SendUpgrade`（`UpgradeCommand.Revert`），node 侧另核会话协商了 `revert_v1`。这几个原因码只给运维脚本（prod-ops `node-upgrade.sh rollback` 先走它、退不了再登录节点机），后台页面不调。
- 本机运维套接字（`handler.RegisterOps`，`panel-app.md`「本机运维套接字」）：升级与退回同样的 handler 再挂一份，不登录、不挂幂等，给面板机上的 `pandora fleet upgrade / revert` 用。没有主体，任务的 `created_by` 为空、审计记成系统；重复发起靠 `server_instance_upgrades_open_key` 挡成 `in_progress`，调用方照原因码处理，不靠幂等键重放。
- 期限 `UpgradeDeadline` = 建任务时刻 + 180 秒确认窗 + 10 分钟。超时巡检的任务仍挂在 node：`node:upgrade_watch`（每分钟，node `task/task.go`）→ node `WatchUpgrades` → fleet `WatchUpgrades`，每轮最多 500 条，`SKIP LOCKED`。任务下发后、送达前流断了，会一直停在 sent，等超时后才能重发。`server_instance_upgrades` 暂无保留期清理。

## 收敛（`service/rollout_plan.go`、`service/rollout.go`、`service/rollout_dispatch.go`、`handler/servers_rollout.go`）
面板记一个目标版本，serve 每分钟看一遍所有机器，判定给谁发升级，开着下发时照判定发（2026-12-19 重构节点升级，替换面板机上的轮次脚本）。
- **总开关 `mode`**：`off` 不动；`observe` 只判定，一拍里不建任务、不调 `Servers.SendUpgrade`（守卫 `TestRolloutTickObserveCreatesNoJobs`）；`on` 按判定下发。回滚开关是 `set --mode off`：不再发新的，已发出的任务照常走完。
- 判定是纯函数 `planRollout`，不读库、不发任务；`rollout.go` 只收集事实（`rolloutFacts`）、落设置、记日志。改规则改 `rollout_plan.go` 并补 `rollout_plan_test.go`，不把判断写进收集或下发那一层。
- 每台机器的进度不另存：重试、退避、是否稳定、有没有退回过都从它对当前目标的任务算（`target_serial` = 目标序号、`created_at >= target_since`；`kind = upgrade` 是升到这个目标，`kind = revert` 是从这个目标退回，只有它是这台最新的一条时才算数）。所以重新指定同一个包（`--target current`）会刷新 `target_since`，等于把失败、退避与证据清零；自动跟随只在序号更高时换目标，不刷新。停发时人工重新指定同一个包或清空目标（`--target none`，之后再指定或被自动跟随重新定上同样清零）回 409（`refuseRetargetWhenHalted`，在锁住设置行之后判；按证据够不够停发判（`rolloutHaltEvidence`，与 `planRollout` 同一个门槛），不看结论：归档一时读不出、结论是 blocked 时照样拦；总开关关着时按开着判，关了再指定也拦），换成另一个包不拦。守卫 `TestRolloutHaltedRefusesRetarget`。
- **故障证据与停发**（xiaobai 12-19：试点、放量上限、停发暂时留着）：升完被助手装回旧版（`rolled_back`）、经通道退回过（`reverted`，在途的也算）、升完 30 分钟内掉线且到现在没回来（`offline`，不随时间作废：作废的话试点升完就失联时每过一个观察期会再送一台）、升完 30 分钟内节点起不来（`nodes_failed`）。还没有一台稳定时一台有证据就停，否则累计两台。暂不升的服务器不算证据：人查明是那台机器自己的事，`exclude` 它就接着发，这是停发唯一的人工放行口。开着下发时停发记一行 error「节点收敛停发」，由报错分组开线程。
- **执行结论**（`applyRollout`，mode = on 且这一拍有要发或要退的才进）：持的锁同 `RequestUpgrades`（`publication` 读锁），在事务里锁住设置行、重读事实重算一遍，再建升级任务和退回任务，所以关总开关、换目标与建任务互斥，别的入口刚建的任务也算进去。升级和退回都只认锁里重算的结论，不用锁外那份的名单（12-19 审查：退回原来用锁外的结论，关了开关的瞬间仍会退）。守卫 `TestRolloutActRechecksBeforeRevert`。
- **下发**：发的是归档里的目标包（`createUpgrades` 收目标与清单摘要），不是安装目录里现在那份；审计 `server.upgrade_requested` 带 `source = rollout`。守卫 `TestRolloutTickSendsWhenOn`。
- **停发时的退回**：只退节点起不来、在目标上、对这个目标最新的一条任务不是退回的机器，所以一台只自动退一次；退回之后又被人升上来的，以后来那次升级为准。走 `createReverts`（不限台数，12-19 审查：原来超过 50 台会被截掉；`source = rollout` 时一条都没建上就不留审计，退不了的不每拍记一条），它逐台按 `revertBlock` 再核。守卫 `TestRolloutTickRevertsBrokenPilotWhenHalted`、`TestRolloutRevertsMoreThanOneBatch`。
- **回退副本无效只拦退回、不拦升级**（`preflight.go` 的 `backupBad`）：助手换装时总是用现装覆盖 `.prev`，旧副本好坏不影响这次升级；拦升级会让升级失败过一次的旧版机器再也升不上去（12-16 生产卡住的那台）。守卫 node 的 `TestBackupInvalidBlocksRevertNotUpgrade`。
- `follow` 缺省开（xiaobai 12-19：节点像 Amp runner 那样自己跟上新版本）：一拍开头看面板托管的包，可用且序号比当前目标高（或还没有目标）就定为目标；锁住设置行后再核一遍（`changeRollout` 的 `follow`），期间有人关了跟随或另定了目标就不改。`mode = off` 时不跟。
- 目标定下后只认归档目录 `store/<清单摘要>`（`archivedTarget`），安装目录换版不影响它，撤回照样生效。定目标要先 `pin` 归档，持的锁同 `RequestUpgrades`。
- 事实来路：在役机器 `Servers.RolloutInstances`（node 一条 SQL，下线口径同 `RetiredInstances`；`FailedNodes` 按服务器数，多机服务器每台同值），会话 `checkedSessions`，任务 `repo.RolloutJobs`。读一遍共 6 条 SQL、与机器数无关（守卫 node 的 `TestRolloutStatusStatementCountPG`），加事实时不逐台查。
- 整体暂缓只有一样，可注入（`rolloutRuntime`）：本进程 cgroup 内存用到上限 60% 时 `mem_busy`，读不出当不忙。用量是 `memory.current` 减去 `memory.stat` 的 `inactive_file` 与 `active_file`：能回收的文件缓存不算，否则面板读升级包留下的页缓存会把放量挡到下次重启（12-20 生产停了一个多小时；守卫 `TestReadCgroupMemory`）。结论 blocked 只来自目标包不可用（撤回、清单或签名读不出）。
- 循环 `RunRollout` 只在装了节点通道的 serve 里跑（`app/node_channel.go` 的 `run`；会话事实只在那个进程），启动后先等 2 分钟让节点重连。日志「节点收敛」只在结论摘要变了时记一行，改摘要的组成会改变日志量；真发了记「节点收敛已下发升级」。
- 入口只挂本机运维套接字（`pandora fleet rollout`），后台没有。设置、跟随、暂不升名单的修改都记审计 `server.rollout_changed`（自动跟随带 `source = follow`）。`--porcelain` 的键与顺序是面板机上脚本的契约（守卫 `app/fleet_rollout_cmd_test.go`）。
