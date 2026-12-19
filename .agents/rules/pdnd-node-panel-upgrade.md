---
globs:
  - "pdnd/upgrade/**"
  - "pdnd/upgrade_cmd.go"
  - "pdnd/node/upgrade*.go"
  - "pdnd/release/signmanifest/**"
  - "pdnd/release/pandora-native*.service"
  - "pdnd/release/pandora-native-upgrade.path"
  - "pdnd/main.go"
  - "panel/internal/module/fleet/service/pdnd_install.sh.tmpl"
---

# 节点端与面板 · 在线升级

通道总述与分层在 `pdnd-node-panel.md`。

## 在线升级（pdnd/upgrade、upgrade_cmd.go、node/upgrade.go）

两块共用的规格（文件格式、原因码、路径、能力名）以 `docs/architecture.md` 11.6 为准；面板侧在 `panel/internal/module/node/`。

- 信任根是二进制里 `go:embed` 的 `upgrade/keys/*.pub`：面板给的清单、签名、地址都只当搬运工。节点进程与 root 助手各验一遍（`upgrade.Check`：验签 → 解析 → 本机架构 → serial），
  助手用的是**已安装的 root 属主二进制自己的**公钥与 buildSerial。`keys/` 里没有 `.pub` = 一切升级 `signature_invalid`。
- `main.buildSerial` 由 `panel/deploy/build-release.sh` 以 `-X` 注入（提交时间）；缺省 `"0"` 是 dev 构建，不声明能力、助手也拒绝。
  `upgrade_v1` 只在四项都满足时声明（`upgradeEnv.upgradeUnsupported`）：serial > 0、内置公钥非空、二进制就是 `/usr/local/bin/pandora-native`、装了 `/etc/systemd/system/pandora-native-upgrade.path`。
- 节点进程（`upgrade.Agent`）只写 `/var/lib/pandora-native/upgrade/`：下载只走 https（`upgrade.allow_http` 只给验收），不跟随降到 http 的跳转，5 分钟、128 MiB；
  日志与回报里的地址去掉查询串。`next.tmp` 核过摘要才 rename，`request` 最后写；任一步失败不留半截。`request` 或 `applying` 已在 = `busy`。
- root 助手（`upgrade-apply`，`upgrade.Helper`）：单元平时跑装着的二进制，工作区有 `applying`（被打断要续做）且 `.prev` 可执行时改跑 `.prev`——续做时装着的是还没确认的新版，它一启动就崩的话回退跑不起来（10-21 真机测出）。所以续做与回退的逻辑以旧版为准：新版里对续做、回退的修复要到再下一次升级才生效。不收参数，路径全用固定值，不信 request 里的任何路径。暂存目录一律经 `os.Root`；每个文件 Lstat 只认普通文件、大小上限、
  `O_NOFOLLOW|O_NONBLOCK` 打开后 `SameFile` 核对、链接数必须为 1（防硬链接），先拷进 root 0700 工作区 `/var/lib/pandora-native-upgrade/` 再验，验过的那份才装。
  工作区 `applying` 记 installing / installed / rolling_back，被打断后按当前二进制摘要续做；只补一次确认窗口（`Resumed`），回退不来回循环；记录最后删。
  换装前给更早的 `.prev` 留硬链接 `.prev.keep`；普通升级没装成、二进制已是换装前那一版时 `finish` 放回它（摘要、修改时间不变），原来没有的删掉换装时拷的那份；先删工作区记录再放回（记录还在时 path 单元改跑 `.prev` 续做），两步之间被打断由下次助手启动的 `settleKeep` 收拾。否则 `.prev` 与现装相同，自检报 `invalid`，面板判 `backup_invalid`：12-19 之前的面板连下一次升级也挡，之后只拦退回（module-fleet.md「收敛」），这台仍然退不回去（守卫 `TestHelper_RollbackKeepsMachineUpgradeable`）。这是助手的逻辑，从装着这版的机器再升级时才生效。
  重启前必须写成暂存 `applying` 并删掉旧 `healthy`（`prepareMarker`）：写不了就不重启、直接装回 `.prev`，结局 `apply_failed`（否则新进程写不出 healthy、面板却在新 Hello 上记成功、随后必然回退）。删不掉暂存 `request` 时报错退出，免得 path 单元空转。
  节点安装器重跑时先停助手、清掉工作区与暂存件（`pandora_reset_upgrade`，`result` 留着），免得续做把 `.prev` 装回来盖掉新装的版本。
- 编排（`node/upgrade.go`）：只有本条流 Welcome 协商到 `upgrade_v1` 才接指令；暂存在 goroutine 里跑，结局经 `upgradeDone` 回主循环，主循环仍单 goroutine 无锁。
  同时只许一次。Welcome 时写 `healthy`（`applying` 的目标摘要等于自己的 binary_sha256 才写）；Hello 带上的 `last_upgrade` 内容一致才删结果文件；内务节拍把结果报出去后删。
  成功不写结果文件：面板看新 Hello 的 binary_sha256。`LastUpgrade()` 在会话 goroutine 里调，只读文件。
- 经通道退回（`revert_v1`，计划「节点升级重新设计」第 3 步，xiaobai 12-10 批准：只回上一次在线升级之前的那一版、限 48 小时）：`Agent.Revert` 预检后写带 `revert` 的 `request`，复用 path 单元，不加单元；助手 `helper_revert.go` 的检查是权威：`.prev` 是普通文件、与现在不同、修改时间在 `RevertWindow`（48 小时）内、不等于工作区 `reverted` 记的摘要（刚退回时换下来的那一版，防两版来回翻）。检查过了先写 `reverted`（写不上就拒绝：没有它，退回成功后再写一条 revert 请求就能把新版翻回来），再把现在的二进制拷成 `.prev`、`.new` 换成二进制（`swapReverted`），于是确认超时的 rollback 照旧可用；换装失败或在换装前被打断时，`.new` 是旧版唯一的一份，失败路径把它放回 `.prev`、续做把换装做完，不交给 `finish` 删掉。确认超时装回新版后 `.prev` 与现在相同，不能再经通道退，只能重跑接入命令。正常升级成功删掉 `reverted`，`finish` 与 `removeWorkArtifacts` 都不删（坏 request 不能借清空工作区绕过）。拒绝一律 FAILED + `apply_failed`。
- 热升级与上一代（`reload.go`、`upgrade.Agent.Draining`）：交接后上一代留着排空，排空没有时限（客户端长连接一直保活就一直不退），这期间运行中的进程以「上一代仍有连接」拒绝再交接。12-14 曾在 `pandora-native reload` 里给上一代发 SIGTERM 硬推（da36cba18），隔离实测上一代手里的连接（含空闲的）约 5.4 秒后被断，已撤掉：**不许结束上一代，也不许用 restart、回退间接断流**。现在节点进程收到升级（或退回）指令时，上一代还在排空就在暂存之前以 `draining`（不是 `busy`：面板把 busy 当「旧任务还在跑」排到后面，会遮掉这次结局，见 module-fleet.md）拒绝，不下载、不写 request、不动二进制；排空后再发照常升。已发布、没有这个检查的旧版仍会走到交接被拒，助手装回 `.prev`、不重启，结局 `apply_failed`：不断流，但助手换装前已把 `.prev` 覆盖成当前版，丢了更早的退回副本，所以旧版的 apply_failed **不算安全推迟**。守卫 `TestAgentStageBusy/draining`。
- 交接期限一层套一层（`main.go` 的 `handoverWithin` 注释，守卫 `TestHandoverTimeoutsNest`）：新进程从启动起 25 秒内要连上面板，启动后剩下的时间里会话按交接方式建流（`panel/session_handover.go`：单次建流是剩余的 1/4、失败一次就换通道，守卫 `TestHandoverRetriesStuckFirstAttempt`；帧通道取消时直接关底层连接，`TestWebSocketSendUnblocksOnCancel`）；两边控制通道 30 秒（交接时旧进程是已发布的旧版、拉起新进程前就开始计时，改它要按旧版的值算），留 5 秒给拉起与提交；`pandora-native reload` 等 40 秒；systemd 缺省 90 秒。改其中一层先核对整条链，不单改一个数。
  交接没成时新进程把每次建流走到哪一步、各用多久写进暂存目录的 `handover-error`（旧进程只在没人写过时补上自己的原因），助手 reload 失败时读进回报的 `detail`，不加原因码。
- systemd：`pandora-native-upgrade.path` 监视 `request` 与工作区 `applying`（后者让助手被打断后开机续做）；助手单元 oneshot、`TimeoutStartSec=600`，加固后只能写 `/usr/local/bin`、暂存目录与自己的工作区，只有 AF_UNIX、能力只剩 CAP_DAC_OVERRIDE、PrivateNetwork：助手要读写新路径、联网、chown 或用别的能力时，同时改发布包单元与安装器 HELPERUNIT，并上真机验证（单元测试不跑 systemd，挡不住 EPERM / EROFS）。助手单元写死 `/usr/local/bin/pandora-native`，不跟 `PANDORA_INSTALL_DIR`。
  主单元 `StartLimitIntervalSec=300` / `StartLimitBurst=10`，助手重启前先 `reset-failed`。三个单元由安装器内联生成，`TestInstallScriptUpgradeUnitsMatchPackaged` 逐行对照 `pdnd/release/`。
- 测试不需要 root 与 systemd：Agent / Helper 的根目录、二进制路径、`ServiceManager`、时钟、睡眠都可注入。
