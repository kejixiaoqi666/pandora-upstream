---
name: prod-ops
description: pandora 生产面板机的观察、发布与回滚：在运维项目 xiaobai/pandora-ops 的 orb 里经 SSH 连上面板机（凭据只在那个项目的 secret 里），用只读巡检脚本看服务与版本、最近报错、readyz、节点在线、数据库体积与迁移版本、本地备份、磁盘；发版用一键升级脚本（发布前加密备份、发布后观察窗口与守护期、不健康自动回滚），出问题一键回滚；发布后静默复查、定时巡检，异常时报告与回滚的判据。用户说「看看生产」「线上怎么样」「巡检」「发布到生产」「升级面板」「回滚」「线上报错」「节点掉了」「备份成功了吗」时使用。生产上只看不改：改动一律走代码与发布脚本。
---

# 生产面板机：观察、发布、回滚

原则（用户 2026-11-30 定，仿 Amp 团队）：**不随便改生产，要改就改代码**。日常巡检用只读账号 `pandora-ro`（主机别名 prod-ro，用户 12-08 定），root（别名 prod）只在升级、回滚、修复与要 root 才看得到的排障时用，而且也只用来看；
生产上的变化只来自「代码进 main → CI 绿 → 发 Release → 本 skill 的发布脚本」。

## 红线

- **只看不改。** 日常只跑本目录的 `check.sh`、`journalctl`、`systemctl status`、`ls`、`df`、只读事务里的 `SELECT`。
  不手改生产上的配置、数据、文件，不重启服务，不 `systemctl start pandora-backup`（备份由升级脚本触发）。
- **机器上还有别的业务**（Xboard、komari、另一个 PostgreSQL 集群 17-sevenboard 等）：一律不碰，不读它们的配置与库。
  查日志用 `journalctl -u pandora-serve -u pandora-worker …` 这样点名单元，不翻整机日志。
- **升级生产不事先问**（用户 2026-12-08 定）：按 release skill「谁来点头」，带不带新迁移、走 upgrade 还是 install，都直接 `deploy.sh upgrade` 或 `install`（`release.sh diff` 最后一行说「按顺序先升 <版本>」就先升那一版），升完、回滚了、交运维与复查有告警时用 `notify_user` 通知用户。只有那一行说「迁移升级：先问用户」（不在事务里的迁移）的先问。
- **夜里只许回滚，不发新版本**（用户 2026-12-08 定，原话「夜里 AI 只许回滚，不发新版本」）：北京时间 23:00 到次日 08:00，没有用户在对话里当场叫做的事（定时任务、告警叫醒的值班线程、自动发版）只做三样：只读巡检，按下面「什么时候自动回滚」的判据回滚（`deploy.sh rollback`，或迁移相同时 `install <上一版>`），准备修复（在开发项目开线程改代码、合进 `dev`）。不 `deploy.sh upgrade`、不 `install` 新版本、不 `release.sh ship`；夜里绿了的提交留到 08:00 以后的第一次自动发版再发。回滚和开了修复都用 `notify_user` 通知用户。用户当时在对话里明确叫升级或发版的，照用户说的做。
- **先问用户**：「迁移升级：先问用户」的版本发到生产、手动的要退迁移的回滚、改库里数据（走 data-repair skill）、删任何东西。
  升级脚本自己的自动回滚（观察窗口与守护期里，含头 3 分钟里退迁移的）、以及下面「什么时候自动回滚」列的情况不用问，做完再报。
- **万一必须手动救火**（脚本救不回来、用户在线并同意）：每条改动命令记进运维记录（Amp artifact「生产运维记录」，在 T-01a22be3-74b7-71e6-9e3e-002f0af62f23 线程里，不进公开仓库；写时间、命令、原因、怎么撤销，不写主机地址与密钥），事后把它补成代码（脚本或修复），走正常发布。
- **仓库公开**：主机地址、域名、后台前缀、密钥、用户数据不进仓库、提交、PR、artifact，也不贴进回复里的长段日志（贴之前删掉 IP、邮箱、令牌）。
- 口令只经 stdin 或环境变量；不 `cat` `/etc/pandora/secrets.env`、`deploy.env`，要看有哪些键用 `grep -o '^[A-Z_]*='`。
- **文档里连生产的命令都是示例**（本 skill、RUNBOOK 等，用户 12-01 定）：代码块第一行是 `exit 1  # 示例，勿执行：…`，整块被当成脚本跑时在第一行就退出。照着用时只把要跑的那一条单独拿出来、替换 `<…>` 占位符；不整块复制，不用 shell 的 heredoc（`cat <<EOF`、`python3 - <<'EOF'`）包着说明文本跑或改（12-01 事故：说明里的 `EOF` 截断了外层 heredoc，后面的命令在 orb 里照跑了，停了线上服务）。改带 heredoc 的说明只用文件编辑工具。RUNBOOK 里给已登录面板机的人看的本机命令，会改状态的块同样带头（SQL 块是 `\quit  -- 示例，勿执行：…`），只读的不带。守卫：`.github/scripts/docs-check.sh` 第 5 项。

## 在哪个项目里做

生产与节点的凭据只放在运维项目 `xiaobai/pandora-ops`（同一个仓库，基准分支 `main`，只有 xiaobai 能看到）。开发项目 `xiaobai/pandora` 的线程、Space 派出的线程拿不到，`connect.sh` 在那里会报「没有 PROD_SSH_HOST」。

- 本 skill 的所有事（巡检、发布、回滚、演练、读生产库）、release skill 第 3 节「升级生产并复查」、节点重装，都在运维项目的线程里做。
- 别的项目的线程需要碰生产时，用 create_thread 在运维项目里开一个线程（`project` 填 `xiaobai/pandora-ops`），交代要做什么、要回报到哪个线程；要用户点头的事（如「迁移升级：先问用户」的版本）在交代里原样引用用户同意的那句话和版本号。
- 运维线程不写代码：要修的回开发项目改，走 dev → Release。运维项目的 Ship 按钮不用。

## 连上

运维项目的 secret（值不进仓库）：

| 名字 | 是什么 |
|---|---|
| `PROD_SSH_HOST` | 面板机地址 |
| `PROD_ROOT_SSH_KEY` | root 的 SSH 私钥全文（OpenSSH 格式） |
| `PROD_ROOT_SSH_PASSPHRASE` | 私钥密语（没有就不设） |
| `PROD_RO_SSH_KEY` | 巡检只读账号 `pandora-ro` 的 SSH 私钥（ed25519，整段 base64；只给它用，与 root 的分开） |
| `PROD_SSH_PORT`、`PROD_SSH_KNOWN_HOSTS` | 可选：端口（缺省 22）、主机公钥行（设了就严格核对） |
| `PROD_ADMIN_EMAIL`、`PROD_ADMIN_PASSWORD` | 生产后台管理员账号（在线升级节点、签节点接入令牌时用） |
| `NODE_SSH_PASSWORD` | 节点机通用的 root SSH 口令（大部分节点机可用） |
| `KOMARI_URL`、`KOMARI_ADMIN_PASSWORD` | Komari 探针的地址与管理员口令（用户名是普通环境变量 `KOMARI_ADMIN_USER`）；经 `/api/login` 登录后，`/api/admin/task/exec` 能以 root 在节点机上执行命令，用于没有 SSH 口令的机器 |

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
bash .agents/skills/prod-ops/connect.sh ro  # 巡检：只载 pandora-ro 的钥匙，之后 ssh prod-ro '…'
bash .agents/skills/prod-ops/connect.sh     # 升级、回滚、修复：root，之后 ssh prod '…'（可重复跑；私钥只进本机 ssh-agent）
```

新加或改了 secret 后先 `amp orb restart-processes`，环境变量才更新。连不上就照 connect.sh 的报错说给用户，不自己猜地址。

`pandora-ro`（`install.sh` 建，没有 sudo、没有可用口令，家目录与 `authorized_keys` 归 root）能做的：`systemctl show/status/--failed`、`journalctl`（systemd-journal 组）、读 `/var/log/pandora` 下的日志（ACL）、列备份目录（文件本身读不了）、`curl` 本机 readyz、`df`，以及以同名库角色经本机套接字读 `check.sh` 用到的几列（servers、nodes、integrity_checks、goose_db_version 的部分列，只读）。读不了 `/etc/pandora`、密钥与备份内容，改不了 `/opt/pandora`，起停不了服务，写不了库，`pre-upgrade/` 里的升级前备份数它看不到（`check.sh` 写「?」）。它的公钥由 `deploy.sh ro-key` 从 `PROD_RO_SSH_KEY` 推出来装上（带 `restrict`：不给转发、pty），换钥时改 secret、`amp orb restart-processes` 后重跑。

撤销 agent 的访问：pandora-ro 的在运维项目里删掉 `PROD_RO_SSH_KEY`，并以 root 清空 `/var/lib/pandora-ro/.ssh/authorized_keys`（走 `deploy.sh ro-key` 换一把即可让旧的失效）；root 的让用户在面板机上从 `/root/.ssh/authorized_keys` 删掉这把公钥那一行，再在运维项目设置里删掉上面几个 secret。只删 secret 不够：已经开着的 orb 的 `~/.env` 里还留着旧值，要真正收回就得换掉凭据本身（换钥、改口令）。

## 看（只读）

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
ssh prod-ro 'bash -s' < .agents/skills/prod-ops/check.sh
```

依次输出：主机、服务与版本（含 NRestarts、两个 readyz、healthcheck 最后一轮、最近一次升级）、最近 1 小时 warn 以上日志按消息计数、
前端报错排行（最近 24 小时浏览器报上来的崩溃，按报错消息归类，附各浏览器条数与页面；只看不告警）、服务端报错排行（最近 24 小时 serve、worker 的 warn 及以上，按消息、路由、错误码归类；只看不告警，每日体验日报拿它比前一天）、数据库体积与迁移版本、数据巡检违例、节点（服务器在线数、agent 版本、节点运行状态）、备份（上次结果、最新一份的时间与封条；只在上次失败或超过 26 小时没有新备份时告警，不查异地）、磁盘，
最后「告警」一节逐条列出要处理的事。展开某条时：

- 报错细节用下面第一条；排障按 `panel/deploy/RUNBOOK.md` 的章节。
- 库用下面第二条：只读事务挡住写，超时挡住慢查询；不 `SELECT *` 带密钥、哈希、密文的列（`*_sealed`、`*_hash`、`*_enc`、`phc`、`token_*`、`credentials_*`）。

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
ssh prod-ro "grep -h '<msg 或 req_id>' /var/log/pandora/serve.log | tail -n 5"
ssh prod "PGOPTIONS='-c default_transaction_read_only=on -c statement_timeout=10s' /opt/pandora/deploy/psql.sh -X -c 'SELECT …'"   # 巡检账号读不到的列才用 root
```

## 发布

前提：要发的版本已在 `main` 上打了标签、Release 工作流绿、包已传到 GitHub Release（release skill）；`diff` 说「迁移升级：先问用户」的版本要有用户对这个版本的同意，其余不用问（release skill「谁来点头」）。`deploy.sh` 跟着脚本跑完观察窗口（3 分钟）与守护期（27 分钟）才返回：退出码 0 成功，2 出事、已自动回滚，3 守护期里不健康而回滚要退迁移、或自动回滚退不动迁移（服务已重新起来），交给下面「发布后复查」处理。

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
bash .agents/skills/prod-ops/deploy.sh status          # 先看现状：程序、迁移版本、安装记录、快照（能不能 rollback）
bash .agents/skills/prod-ops/deploy.sh upgrade v2026.12.1
```

`upgrade` 被拒、提示「请走 install」时（这一版改了单元、nginx、geoip 等只有 `install.sh` 才装的东西，或面板机上没有安装记录、记录是「安装中」；P4 之后现有机器的第一次升级、用 install 回到 P4 之前的版本之后的下一次升级都是这样），改用下面的 install，不用问（用户 2026-12-08 定，带新迁移的也一样）。

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
bash .agents/skills/prod-ops/deploy.sh install v2026.12.1
```

`install` 同样经 systemd-run 跑：下载核对 → 迁移线 → 下载核对现在装着的那一版的包（出事回滚用，拿不到就不装）→ 加密备份 → 这一版发布包自己的 `install.sh`（`PANDORA_ASSUME_YES=1`）→ 90 秒内就绪 → 观察窗口 → 守护期。`install.sh` 失败、装完不健康：自动用现在装着的程序把迁移退到上一版的最高号，再跑上一版自己的 `install.sh`，退出码 2；退迁移被 Down 守卫拦住时不留着停服，把现在装着的程序重新迁满、起服务，退出码 3。守护期里不健康：迁移没变就同样自动装回上一版，要退迁移的不自动退、退出码 3。细节与为什么见 RUNBOOK 第 21 章。

`deploy.sh` 把本仓库的 `panel/deploy/upgrade.sh` 与 `get.sh` 传到面板机 `/var/lib/pandora-upgrade/tool/`，以 systemd 临时单元跑（SSH 断了照样跑完），跟着日志到结束。`upgrade.sh` 的顺序：

1. 预检：root、install.sh 的布局、升级前就健康（不健康拒绝，`PANDORA_UPGRADE_FORCE=1` 才硬升）、一把锁。
2. `get.sh` 只下载并核对发布包（`PANDORA_GET_DOWNLOAD_ONLY=1`），核 SHA256SUMS。
3. **迁移线**：库里执行过的每个迁移新程序都要认识，新程序的最高号不低于库。对不上就拒绝、什么都不动（多半是生产在跑另一条代码线，交用户定）。
4. 快照（程序、pdnd-dist、deploy 脚本、release.env、迁移版本）→ `pandora-backup.service` 加密备份（含配置了的异地），备份失败就停、不换程序。
5. 停服务 → 换程序与 pdnd-dist、更新已有的 deploy 脚本 → `migrate up`（属主角色）→ `bootstrap.sh grants` → 起服务 → 90 秒内两个 readyz 200 → 观察窗口（缺省 180 秒）→ 守护期（缺省 1620 秒，同样的检查）。
6. 第 5 步任何一步失败、或观察窗口里服务被重启过、readyz 连续两次不是 200：**自动回滚**到快照（这一版写明验证过快照那一版时只换程序，否则新版程序退迁移到快照时的版本；换回文件、收权限、起服务、再观察），退出码 2。退迁移被 Down 守卫拦住（如 00220 已有退款先到的挂账案）时不留着停服：用新版程序重新迁满、起服务，退出码 3。
7. 守护期里同样不健康：回滚不丢数据（迁移没变，或只换程序）就自动回滚，退出码 2；要退迁移的不自动退（会丢守护期里写进新列、新表的数据），退出码 3。

**迁移对账**：`upgrade`、要退迁移的 `rollback`、`install` 在改任何东西之前用 `pandora migrate verify` 按库里的账表核已执行的迁移（goose 只记号）。拒绝时输出逐行列出 goose 行（版本、id、执行时间），结论是 `verify-result: mismatch` 或 `needs-confirmation <V>`，都指向 RUNBOOK 第 23 章：`mismatch`（同号不同内容、库里有这一版没有的号）交用户与维护者定，不设任何变量；`needs-confirmation`（没有账）的按第 23 章只读核对、把结果报告用户，用户同意后才加 `PANDORA_MIGRATIONS_VERIFIED=<V>` 重跑。

`upgrade.sh` 只动面板自己的程序与脚本，不碰系统包、PostgreSQL / Redis / nginx 配置、systemd 单元、防火墙；这些变了走 `deploy.sh install`。快照留最近 3 个，历史在 `/var/lib/pandora-upgrade/history`。

### 升级前在临时库里演练（install 前，尤其是没有安装记录的旧装法）

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
REHEARSE_MIGRATIONS_VERIFIED=<V> bash .agents/skills/prod-ops/rehearse.sh run <发布包.tar.gz>   # 同目录要有 <包>.sha256
```

`rehearse.sh` 在面板机上起一个只有 unix 套接字的临时 PostgreSQL 18（`/var/lib/pandora-rehearse`，发布包里的调参），把最新一份加密备份核封条、解密、恢复进去，给遥测表造与线上同量级的数据，再用发布包里的程序 `migrate verify` → `migrate up`（逐个迁移耗时）→ 账本巡检、关键表行数与余额合计、表结构与新建库对照 → `migrate down --to` 升级前的号 → 再 up。经 systemd-run 跑（SSH 断了照样跑完，CPU、IO 权重压低），成功、失败、被停都清掉临时库和解密出来的备份；`rehearse.sh cleanup` 可重复跑。不连线上库（只读查一次遥测行数与迁移最高号）、不停服务、不改配置。备份里的迁移最高号与线上不同（备份之后又跑过迁移）时拒绝，要先做一份新备份（【写】先问用户）。`REHEARSE_MIGRATIONS_VERIFIED` 只给临时库用，含义同 RUNBOOK 第 23 章。开始前要求分区空闲不少于线上库体积的 3 倍，解密、恢复、新建对照库、每次 `migrate up` 之后再核一次绝对剩余，低于「线上库体积 + 1 GiB」（够线上库在演练期间涨一倍再加日志）就停下清理。升级后（与再次升级后）「流量上报留档」生效的天数（有行取行，没有取缺省 7）装不下库里所有干净的上报（invalid_count、unlisted_count 都是 0，与迁移 00211 同一口径）就判失败，并报出会被删掉的行数，不管发布包带不带那个迁移：那样上线后 worker 第一次清理（03:44 UTC）会删掉它们。退回后与升级前严格比较，所以种设置的迁移的 Down 必须删掉自己种的那一行（00211 就是这样）。往面板机写任何文件之前先 `prepare`（脚本经 `bash -s` 从 stdin 传过去）：占锁，核演练目录（规范路径、没有软链接、上级属 root、与线上目录不重叠、已有的必须带标记，不给陌生目录补标记）与工具目录，都过了才建目录、删旧的 `in/`。手工 `cleanup` 碰到还没有 host pid、不到 20 分钟的锁就拒绝（可能正在上传）。中途要停：`systemctl stop <单元>`（信号发给整个 cgroup，`pg_restore`、临时库一起停，再跑 ExecStopPost 清理）；只给 bash 发 TERM 时它要等手上的 `pg_restore` 或 `migrate` 跑完才处理信号、进清理。**在面板机上跑演练先问用户**（它占 CPU、磁盘与一份解密的备份）。这一次 install 回不到旧版时的手动回滚见 RUNBOOK 第 21 章「旧装法的面板机第一次 install：手动回滚」。

## 发布后复查

`upgrade` 与 `install` 自己盯头 30 分钟（3 分钟观察窗口加 27 分钟守护期：服务重启、readyz），`deploy.sh` 跑完才返回：

- 退出码 0：马上跑一次 `check.sh`（与发布前那一次比，看下面后两条判据），把结论报给用户；再用 building-schedules 设一次 30 分钟后的一次性复查。复查没告警只在线程里记一行、不打扰用户。
- 退出码 2：已自动回滚。跑 `check.sh` 确认回滚后健康，`notify_user` 报版本、原因（`deploy.sh` 打出的日志），在开发项目开修复。
- 退出码 3：服务在跑新版，但不健康而回滚要退迁移（守护期里），或自动回滚退迁移被 Down 守卫拦住。`notify_user` 报原因与影响，在开发项目开修复（代码 → 新版本）；退迁移的手动回滚照下面先问用户（用户 2026-12-08 定：这种情况不自动退迁移，交 AI 处理）。

**什么时候自动回滚**（不用问，回滚后立刻报）：

- 服务被 systemd 重启过（NRestarts 比发布后那一刻增加）或 readyz 不是 200，连续两次检查；
- 最近 5 分钟 error 级日志比发布前同口径多出 10 倍且超过 50 条，同一条 msg 是新版才出现的；
- 就绪服务器在线数比发布前少了 20% 以上（节点集体掉线）。

这时跑 `deploy.sh rollback`。快照的迁移版本与当前相同（这个版本没加迁移）时直接回；这一版发版时验证过上一版的程序跑得了新表结构（`deploy.sh status` 的程序那一版 `release.env` 里 `PANDORA_ROLLBACK_SWAP_FROM` 等于快照那一版）时，也直接回，只换程序、迁移留着（RUNBOOK 第 10 章「只换程序的回滚」）；**其余要退迁移的停下问用户**（退迁移会丢新列、新表里的数据），
说明影响，等同意后加 `PANDORA_UPGRADE_CONFIRM_DOWN=1`。

**这一版是用 `deploy.sh install` 装上来的**：`rollback` 会拒绝（只换回程序会和新的单元、nginx 对不上），提示里给出回到上一版的命令。改跑：

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
bash .agents/skills/prod-ops/deploy.sh install <上一版>            # 上一版与当前迁移相同时
PANDORA_UPGRADE_CONFIRM_DOWN=1 bash .agents/skills/prod-ops/deploy.sh install <上一版>   # 要退迁移：先问用户
```

它先加密备份，要退迁移时停服、用**当前**程序把迁移退到上一版的最高号（上一版的程序遇到它不认识的更高号迁移不报错、照样起来，跑在新表结构上，所以不能先换程序），再跑上一版的 `install.sh`，之后同样观察、守护，出事自动装回现在这一版。不退迁移的 install 回滚和 `rollback` 一样不用问；要退迁移的照样先问。`deploy.sh status` 每个快照后面写着「能 rollback」还是「回去要走 install」。

只是 warn 增多、某个功能报错但服务健康：不回滚，报告用户，开修复（代码 → CI → 新版本）。

前端报错排行（每天巡检时看）：某一类条数多、或集中在某个浏览器（360、qq、sogou 等国内壳浏览器常在 engine 里露出老的 Chromium 内核），报给用户并开修复。要看某一类的栈：`grep -h '"msg":"前端报错"' /var/log/pandora/serve.log | grep '<消息里的一段>' | tail -n 3`（日志已在服务端脱敏，只有文件名与行列、路由模板，没有令牌、邮箱、订阅地址）。`Script error.` 是跨域脚本（多半是浏览器或插件注入的）报的，浏览器不给细节。

**`pandora-geoip.service` failed**（DB-IP 库装不上）不回滚、不在面板机上手工下载：`journalctl -u pandora-geoip.service -n 50 --no-pager` 看原因。404 是钉的月份被 DB-IP 下架了（只留两个月），已装的库照用，报告用户、出一个换了钉的版本；网络失败第二天自动重试；摘要不一致会另推告警，报告用户、交开发核实上游文件。见 RUNBOOK 第 20 章。

## 定时巡检

用户要求定时巡检时，用 building-schedules 设一个日程，每次照「连上」「看」两节以巡检账号跑：`connect.sh ro`，再经别名 prod-ro 跑 `check.sh`，不加载 root 的钥匙。`connect.sh ro` 连不上（钥匙被撤销、secret 配错或没进环境）时，这一次巡检不做，报告「巡检没有执行：巡检账号连不上：<connect.sh 的报错>」就停，**不退回 root**：root 只给人在场的升级与修复。「告警」为「无」时只记一行；有告警时报告：
哪条告警、关键数字、对应 RUNBOOK 章节、建议（修代码 / 要用户决定 / 观察）。同一条告警连续出现不重复长篇报告，只说「仍在」。

### 每日体验日报（xiaobai 12-08 定，并在每日巡检里做）

新冒出或变多的报错不攒清单，每类开一个线程去修，每天最多 3 个，其余列给 xiaobai 挑。

1. 存档：把这次 `check.sh` 的完整输出存成 `.amp/in/orb-backup/daily-errors/<北京日期>.txt`（巡检线程 orb 的备份目录，orb 换了也留着；输出不含秘密）。
2. 对比：取这个目录里比今天早的最新一份，在 orb 里跑 `bash error-diff.sh <那一份> <今天这份>`（脚本在本 skill 目录）。它只比「前端报错排行」「服务端报错排行」两节，每行一类：新 / 变多、今天条数、昨天条数、前端 / 服务端、归类键；「Script error.」不列。没有更早的一份时这天只存档，不开线程。
3. 去重：已开过修复线程的类记在同目录的 `fixes.tsv`（日期、前端 / 服务端、归类键、线程链接）。这一类已有线程时不再开，用 get_thread_status 看它的进度，报告里写一句；那个线程说「不是代码问题、不修」的，以后这一类也不再开。
4. 开线程：剩下的类按今天条数从多到少，前 3 类各用 create_thread 在开发项目 `xiaobai/pandora` 开一个修复线程（不指定模型），记进 `fixes.tsv`。提示里写：归类键与条数（今天、昨天）、前端的浏览器分布与页面；再附两三行这一类的原始日志（只读账号用 grep 取 `serve.log`、`worker.log` 里含消息片段的行，见上面「前端报错排行」一段的命令），去掉主机地址、IP、邮箱、令牌、订阅地址再贴。要它照仓库规矩做：先复现，修好，补一条修前会红的回归测试，按 verify skill 合进 `dev` 并等 CI；查下来不是代码问题（浏览器插件、用户网络、上游故障）就写清证据、不改代码。不要它回报本线程，第二天由第 3 步看进度。
5. 报告：没有新问题时只在巡检那一行后面加「，没有新报错」。有的话列开了哪几个线程（链接与一句话的类）和其余没开的类（今天条数、类别），请 xiaobai 挑；开了线程时用 notify_user 发一句。

`check.sh` 只读；日报在生产上只多跑第 4 步取日志的只读 grep，其余都在 orb 里。修复要发版后才到生产，所以修好的类第二天多半还在，靠 `fixes.tsv` 不重复开。

## 报告的格式

先结论（健康 / 有 N 条告警 / 已回滚），再列告警与证据（数字、时间、日志消息计数），最后写需要用户决定的事。不贴主机地址、IP、邮箱、令牌。
