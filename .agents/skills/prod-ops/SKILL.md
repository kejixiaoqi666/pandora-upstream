---
name: prod-ops
description: pandora 生产面板机的观察、发布与回滚：在运维项目 xiaobai/pandora-ops 的 orb 里经 SSH 连上面板机（凭据只在那个项目的 secret 里），用只读巡检脚本看服务与版本、最近报错、readyz、节点在线、数据库体积与迁移版本、本地备份、磁盘；发版用一键升级脚本（发布前加密备份、发布后观察窗口与守护期、不健康自动回滚），出问题一键回滚；面板与节点升级的统一入口（看版本与没升的节点、出计划锁定版本、点名升级与排除、暂停节点、继续上次没完成的）与节点回退、轮次复核；发布后静默复查、定时巡检，异常时报告与回滚的判据。用户说「看看生产」「线上怎么样」「巡检」「发布到生产」「升级面板」「升级节点」「哪些节点还没升」「这几台先升」「继续上次的升级」「回滚」「线上报错」「节点掉了」「备份成功了吗」时使用。生产上只看不改：改动一律走代码与发布脚本。
---

# 生产面板机：观察、发布、回滚

原则（用户 2026-11-30 定，仿 Amp 团队）：**不随便改生产，要改就改代码**。日常巡检用只读账号 `pandora-ro`（主机别名 prod-ro，用户 12-08 定），root（别名 prod）只在升级、回滚、修复与要 root 才看得到的排障时用，而且也只用来看；
生产上的变化只来自「代码进 main → CI 绿 → 发 Release → 本 skill 的发布脚本」。

## 红线

- **只看不改。** 日常只跑本目录的 `check.sh`、`journalctl`、`systemctl status`、`ls`、`df`、只读事务里的 `SELECT`。
  不手改生产上的配置、数据、文件，不重启服务，不 `systemctl start pandora-backup`（备份由升级脚本触发）。
- **机器上还有别的业务**（Xboard、komari、另一个 PostgreSQL 集群 17-sevenboard 等）：一律不碰，不读它们的配置与库。
  查日志用 `journalctl -u pandora-serve -u pandora-worker …` 这样点名单元，不翻整机日志。
- **升级生产不事先问**：谁在什么时候点头只看 release skill「谁来点头」（唯一的一份）。升完、回滚了、交运维与复查有告警时用 `notify_user` 通知用户。
- **夜里只升回滚只换程序的版本**（用户 2026-12-08 定「夜里只许回滚」，2026-12-11 改为夜里照常发版与升级）：北京时间夜里照常出 Release、照常升级生产、照常按分档守护，只有回滚会退迁移或退不干净的（走 install、带不在事务里的迁移、「直接升，回滚要退迁移」）留到 08:00 以后。判定由脚本做，不靠 agent 判断：`deploy.sh upgrade`、`install` 起单元之前问 release skill 的 `release.sh night`，不能升就退出码 6、什么都不动（`install` 到比生产旧的版本是回滚，照做）；`plan`、`ship` 夜里对走 install 与不在事务里的迁移退出码 5。节点在 22:40 到 08:00 不开新的一步（`node-upgrade.sh` 自己拒绝）。夜里顺利上线不 `notify_user`（`release.sh quiet`），回滚、交运维、复查告警、开了修复照发。没有放行开关：`PANDORA_UPGRADE_NIGHT_OK` 由 prod-guard 直接拒绝，用户在对话里叫升的也等到 08:00（12-12 定：绕过安全检查的没有放行入口）。
- **三档照根 AGENTS.md「什么时候问用户」**：等本人按钮的只有手动的要退迁移的回滚（或恢复旧备份）、改库里数据（走 data-repair skill）、永久删生产配置、删远端标签或 Release、改凭据与权限边界，运维项目里由 prod-guard 弹框，他不在就 notify_user 后留着等，不靠对话里的同意。绕过健康闸、强升异常机器、跳过备份或迁移对账、绕过夜间判定、不带计划直接 `deploy.sh upgrade` 被 prod-guard 直接拒绝，没有按钮。
  其余直接做、做完报：升级脚本自己的自动回滚（观察窗口与守护期里，含头 5 分钟里退迁移的）、下面「什么时候自动回滚」列的情况、按已定流程的升级与只换程序的回滚、在面板机上跑演练（临时库，不碰线上数据）。
- **万一必须手动救火**（脚本救不回来、用户在线并同意）：每条改动命令记进运维记录（Amp artifact「生产运维记录」，在 T-01a22be3-74b7-71e6-9e3e-002f0af62f23 线程里，不进公开仓库；写时间、命令、原因、怎么撤销，不写主机地址与密钥），事后把它补成代码（脚本或修复），走正常发布。
- **仓库公开**：主机地址、域名、后台前缀、密钥、用户数据不进仓库、提交、PR、artifact，也不贴进回复里的长段日志（贴之前删掉 IP、邮箱、令牌）。
- 口令只经 stdin 或环境变量；不 `cat` `/etc/pandora/secrets.env`、`deploy.env`，要看有哪些键用 `grep -o '^[A-Z_]*='`。
- **文档里连生产的命令都是示例**（本 skill、RUNBOOK 等，用户 12-01 定）：代码块第一行是 `exit 1  # 示例，勿执行：…`，整块被当成脚本跑时在第一行就退出。照着用时只把要跑的那一条单独拿出来、替换 `<…>` 占位符；不整块复制，不用 shell 的 heredoc（`cat <<EOF`、`python3 - <<'EOF'`）包着说明文本跑或改（12-01 事故：说明里的 `EOF` 截断了外层 heredoc，后面的命令在 orb 里照跑了，停了线上服务）。改带 heredoc 的说明只用文件编辑工具。RUNBOOK 里给已登录面板机的人看的本机命令，会改状态的块同样带头（SQL 块是 `\quit  -- 示例，勿执行：…`），只读的不带。守卫：`.github/scripts/docs-check.sh` 第 5 项。

## 在哪个项目里做

只读和写分开放（用户 2026-12-10 定，仿 Amp 团队「生产只读给 agent，改东西走代码」）：

- **只读在两个项目都能做。** 巡检账号的连接凭据（`PROD_SSH_HOST`、`PROD_RO_SSH_KEY` 等，见下面「连上」）在开发项目 `xiaobai/pandora` 和运维项目 `xiaobai/pandora-ops` 里都有。`connect.sh ro`、`check.sh`、`journalctl`、读日志、`error-groups.sh`，开发线程自己做：修了东西的线程上线后自己看生产（verify skill「合进 dev 之后」），每小时的报错分组也在开发项目里跑。
- **写只在运维项目。** root 的钥匙、`PROD_ADMIN_*`、`NODE_SSH_PASSWORD`、Komari 只在运维项目（同一个仓库，基准分支 `main`，只有 xiaobai 能看到）。本 skill 的发布、回滚、演练、要 root 才读得到的库列，release skill 第 3 节「升级生产并复查」与第 4 节「升级节点」，节点重装，都在运维项目的线程里做：发版流水线开的升级线程、告警开的一次性值班线程、节点轮次线程。开发项目里跑不带参数的 `connect.sh` 会报「没有 PROD_ROOT_SSH_KEY」。
- 值班没有常驻线程（xiaobai 12-11 定）：探测站的告警经值班插件 `prod-oncall` 每条开一个一次性值班线程（运维项目，挂在值班插件 webhook 宿主线程下，处理完停下，不归档，根 AGENTS.md「常驻任务与自动化」第 4 条）。webhook 宿主只挂 webhook，不设日程、不接别的活，不能归档（xiaobai 12-12 定：原宿主节点轮次线程被归档后，告警与交升级的 webhook 都 404 了）；单台节点连不通的 `node` 告警、只有恢复的告警不开线程，只上状态页（节点本身的配置、线路、停机不归这里管）。
- 开发线程要碰生产的写操作（比如看到要回滚）时，不在开发项目里想办法：用 create_thread 在运维项目里开一个一次性线程（`project` 填 `xiaobai/pandora-ops`），写明现象与对应的判据（回滚照本 skill「什么时候自动回滚」）、要做什么、回报到哪个线程，由它决定、执行、回告，做完停下（不归档）；要本人确认的那三类由运维线程里的按钮确认，交代里写清要做什么、为什么。
- 运维线程不写代码：要修的回开发项目改，走 dev → Release。运维项目的 Ship 按钮不用。
- 外部贡献者的 PR 线程开在没有项目 secret 的 `xiaobai/pandora-pr`，那里连只读凭据也没有。

## 连上

运维项目的 secret（值不进仓库）。其中 `PROD_SSH_HOST`、`PROD_RO_SSH_KEY`，以及设了的 `PROD_SSH_PORT`、`PROD_SSH_KNOWN_HOSTS`、`PROD_RO_SSH_PASSPHRASE`，开发项目里也有同名的一份；换钥、换地址时两边一起改：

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

`pandora-ro`（`install.sh` 建，没有 sudo、没有可用口令，家目录与 `authorized_keys` 归 root）能做的：`systemctl show/status/--failed`、`journalctl`（systemd-journal 组）、读 `/var/log/pandora` 下的日志（ACL）、列备份目录（文件本身读不了）、`curl` 本机 readyz、`df`，以及以同名库角色经本机套接字读 `check.sh` 用到的几列（servers、nodes、integrity_checks、goose_db_version 的部分列，只读），和下面「看工单」用到的工单、图片与账号、订阅、订单的几列。读不了 `/etc/pandora`、密钥与备份内容，改不了 `/opt/pandora`，起停不了服务，写不了库，`pre-upgrade/` 里的升级前备份数它看不到（`check.sh` 写「?」）。它的公钥由 `deploy.sh ro-key` 从 `PROD_RO_SSH_KEY` 推出来装上（带 `restrict`：不给转发、pty），换钥时改 secret、`amp orb restart-processes` 后重跑。

撤销 agent 的访问：pandora-ro 的在运维项目里删掉 `PROD_RO_SSH_KEY`，并以 root 清空 `/var/lib/pandora-ro/.ssh/authorized_keys`（走 `deploy.sh ro-key` 换一把即可让旧的失效）；root 的让用户在面板机上从 `/root/.ssh/authorized_keys` 删掉这把公钥那一行，再在运维项目设置里删掉上面几个 secret。只删 secret 不够：已经开着的 orb 的 `~/.env` 里还留着旧值，要真正收回就得换掉凭据本身（换钥、改口令）。

## 看（只读）

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
ssh prod-ro 'bash -s' < .agents/skills/prod-ops/check.sh
ssh prod-ro bash -s -- --since <生效时间> --routes <方法:路由模板,…> --tasks <任务类型,…> < .agents/skills/prod-ops/check.sh
```

依次输出：主机、版本与对照窗口、服务（NRestarts、两个 readyz、healthcheck 最后一轮、journal）、服务端与前端报错（按归类键计数，升级后与对照两列）、带参数时的接口与后台任务、数据库与数据巡检违例、节点（服务器在线、agent 版本、节点运行状态）、备份（只在上次失败或超过 26 小时没有新备份时算异常，不查异地）、磁盘。

- **每项一种状态**（xiaobai 12-12 定）：正常、异常、采集失败（命令出错、读不到、超时，这一项不知道）、无样本（这段时间没人用、任务还没跑）。采集失败不当正常，也不当业务异常：不据它回滚。
- **按版本生效时间切开比**：生效时间取 `/opt/pandora/release.env` 的 ctime（升级、回滚、install 都重写它），`--since` 可以指定；「升级后」是生效到现在（最多 24 小时），「对照」是紧挨着它之前等长的一段，报错、接口、任务都同口径比，不用笼统的最近 24 小时。
- **机器离线不算这一版的异常**：就绪服务器在升级前（对照窗口开始前）就断了心跳的，和数据巡检里升级前就在的 `server_offline_long`，只列出来、记正常（机器的事，不归开发，根 AGENTS.md「职责划分」）；升级后才掉线的照样算异常。别的数据巡检违例不管什么时候开始的都算异常。
- **参数**（上线核验时由 verify skill 的 `verify-release.sh` 按改动给出）：`--routes <方法:路由模板,…>`（如 `POST:/v1/orders,GET:/:prefix/:token`，逐个判，方法不同的同名路由分开算）看这些接口升级后的请求、4xx、5xx、耗时，哪个成功不到 `--min`（缺省 3）次哪个记无样本；参数只许字母、数字与 `_:/.,-`，经 ssh 不用加引号；`--tasks <任务类型,…>` 看这些后台任务升级后成功、失败的次数，没跑过记无样本。带参数的跑法见下面代码块第二条。
- **结论**：最后一节逐项列出非正常的，末行 `结论 正常|异常|采集失败|无样本`，退出码 0、1、2、3（64 参数不对）。上线核验怎么把它换成核验结果见 verify skill「合进 dev 之后」第 4 步。

展开某条时：

- 报错细节用下面第一条；排障按 `panel/deploy/RUNBOOK.md` 的章节。
- 库用下面第二条：只读事务挡住写，超时挡住慢查询；不 `SELECT *` 带密钥、哈希、密文的列（`*_sealed`、`*_hash`、`*_enc`、`phc`、`token_*`、`credentials_*`）。

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
ssh prod-ro "grep -h '<msg 或 req_id>' /var/log/pandora/serve.log | tail -n 5"
ssh prod "PGOPTIONS='-c default_transaction_read_only=on -c statement_timeout=10s' /opt/pandora/deploy/psql.sh -X -c 'SELECT …'"   # 巡检账号读不到的列才用 root
```

### 看工单（只读，xiaobai 12-11 定「运维开放工单读取」）

客户在工单里报 bug 时，开发、运维线程都能自己看：`connect.sh ro` 后经 prod-ro 跑 `ticket.sh`。巡检账号在库里只拿这几样的列：工单与消息（含改过的版本）、图片（元数据与原图字节）、提单账号的邮箱与状态、它的订阅与套餐、订单；用户显示名、后台备注、订阅的连接凭据（`proxy_uuid`、`subscription_credentials`）、账本与余额、支付流水都不给（`configure-app-role.sql` 第 10 节，守卫 `db-roles_pg18_test.sh` 2b 段）。只读：不能回复、关单、改状态，回复客户是人的事。

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
ssh prod-ro 'bash -s -- list 24' < .agents/skills/prod-ops/ticket.sh                     # 最近 24 小时建的工单
ssh prod-ro 'bash -s -- show <工单号或邮箱>' < .agents/skills/prod-ops/ticket.sh          # 一张工单：消息、图片清单、账号、订阅、最近订单
mkdir -p .amp/in/orb-backup/tickets && ssh prod-ro 'bash -s -- image <附件 id>' < .agents/skills/prod-ops/ticket.sh | base64 -d > .amp/in/orb-backup/tickets/<附件 id>.<jpg 或 png，照 show 里的 mime>
```

- 图片只放 `.amp/in/orb-backup/tickets/`，用 view_media 看；不放 `.amp/in/artifacts/`、不贴进 artifact、不发给别的线程。关单时图片随之删掉，看不到就请用户转截图。
- 隐私：输出里邮箱已打掩码；回复、报告、提交、开给别的线程的提示里只写工单号和问题本身（页面、按钮、提示语、订单号与订阅 id），不抄邮箱、不整段转述客户的话，正文里客户自己写的联系方式、账号一概不转。

## 升级入口（面板与节点）

面板和节点的升级都从 `prod-upgrade.sh` 一个入口走（xiaobai 12-12 定）：用户的话照下表换成命令，**先出计划，再 apply**：不等用户同意（12-12 定：日常升级零人工确认）；用户在对话里点名要升的照他说的范围出计划。计划写明目标版本、范围、排除项、风险、阻塞原因与之后会怎样，并锁定版本：面板锁 Release 包的 SHA256SUMS 摘要与标签提交，节点锁面板发布包里节点端的版本、发版序号与清单摘要。apply 前在 orb 里核一次，执行程序在面板机上持锁后再核一次（面板：`upgrade.sh` 核生产版本与包内 SHA256SUMS；节点：`node-round.sh` 开轮时核清单），变了就退出码 8、什么都不动，重新出计划给用户确认（同一份节点端源码重新编的也算变了，输出里写明「源码相同」，方便用户很快重新点头），不擅自换版。

| 用户说 | 跑 |
|---|---|
| 现在生产是什么版本，哪些节点还没升？ | `prod-upgrade.sh status`（只读） |
| 面板升到最新版，节点先不动 | `prod-upgrade.sh plan panel latest --nodes hold` |
| 这三台先升，曼谷跳过 | `prod-upgrade.sh plan nodes 台湾 日本 香港 --except 曼谷`（其余也先别动加 `--hold-rest`） |
| 节点都升了吧 | `prod-upgrade.sh plan nodes all` |
| 继续上次没完成的升级 | `prod-upgrade.sh resume` |
| 曼谷可以升了 | `prod-upgrade.sh unskip 曼谷`，要马上升再 `plan nodes 曼谷` |
| 退不回来的那台处理好了（重装了、不用再退） | `prod-upgrade.sh revert-clear <名字> --why '<原因>'`（退好的不用，面板机核过自己移出） |

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
bash .agents/skills/prod-ops/prod-upgrade.sh status
bash .agents/skills/prod-ops/prod-upgrade.sh plan nodes 台湾 日本 香港 --except 曼谷
bash .agents/skills/prod-ops/prod-upgrade.sh apply <计划号>
```

- **开轮前的就绪条件**（12-12 审查第三批）：节点轮次脚本 `node-round.sh` 随面板发布包走（包里 deploy 目录下的 node-round.sh 与来历 node-round.src，`upgrade.sh` 装进 `/opt/pandora/deploy/`）。面板机上跑的那份比包里的旧就不开轮：没有轮次时 tick 自己换上包里的（同 `push-tool.sh` 的锁与来历，旧检出之后盖不回去），下一分钟照常；`status` 列出「节点轮次脚本比面板发布包里的旧」，节点计划列为阻塞。取样够 30 分钟、自动排除、面板内存余量照旧在每一步下发前判。
- **执行程序只有一套。** 面板 apply 调 `deploy.sh`（下面「发布」）；节点 apply 交给面板机上的 `node-round.sh`：点名升级是只有一步的轮次，与自动放量同一把锁和变更标记、同一个 `pandora fleet` 下发、同一个健康闸判 30 分钟（判坏照样叫值班退回），记录在面板机的轮次目录（`history.tsv`，换 orb 不丢）。点名升级不用后台账号。
- **名字**取后台的服务器名，全等或唯一包含就算；对上几台就拒绝，不猜。
- **持续不可达的由面板机自动排除、恢复后自动补升**（12-12 审查，xiaobai「不用提醒，直接自动做」）：自动的轮次每一步下发前看最近 30 分钟的取样，在线不到一半的写进暂不升名单（记 `auto`），掉过线的这一步先不升（第 3 步以后没有后面的步，同样排除）。一轮里自动排除的累计超过 max(3 台, 全部的一成) 就暂停放量（像是面板、网络或取样的问题），值班复核。自动排除的连续 30 分钟在线、取样不缺、探测站至少 3 次连通且没有不通，自动放开（不通知），这个序号的轮次收过之后面板机开一次补升（`catchup`，一步、绿满 30 分钟收轮，照「节点先不动」）。`prod-upgrade.sh status` 列出自动排除的、等补升的、最近的排除与放开；收轮记录（history.tsv 第 10 列、status 的 `HIST_INSTALLED`）带每台装好的时刻「id:epoch」，核验从这里取观察期起点。人点名排除的（`--except`、`NODE_SKIP_IDS`）不自动放开。
- **持续排除放在运维项目的 `NODE_SKIP_IDS`**（服务器 id，空格或逗号分隔；xiaobai 12-12 定，第一台是曼谷）：出计划时当作已在暂不升名单里，点名它就阻塞；每次 apply 都补进面板机的名单（节点 apply 跟着开轮写，面板 apply 在 `deploy.sh` 之前写）；`unskip` 不动它，要放开先从项目环境变量里删。
- **面板 apply 先推新脚本**：`deploy.sh` 之前先把本检出（目标版本）的 `node-round.sh` 推上面板机、补上持续排除。面板升级与守护期里变更标记挡着开轮，守护期一过开轮的已是新脚本，认得暂不升名单与暂停。
- **出计划只读**：`plan`、`status` 用 `node-round.sh status --ro`，不顺手起健康闸定时器。排除、暂停、解除暂停都跟着开轮在面板机的同一次持锁里做，开不成（版本变了、取样不够、忙）就什么都不改。`plan nodes all` 的 apply 当场开轮并锁定版本，夜里也开，面板机 08:00 以后开第 1 步。
- **排除是持续的**：`--except` 写进面板机的暂不升名单，自动放量也一直跳过它，`unskip` 才放开；点名点到名单里的会被拦下。`--nodes hold`、`--hold-rest` 让面板机暂停自动开轮（点名升级不受挡），`resume` 或 `plan nodes all` 解除。`status` 一直列出这两样。
- 计划号两小时内有效、只能 apply 一次；忙（4）、夜里（6）、取样不够（7）什么都没动，同一个计划号可以再 apply。
- 节点 apply 等到每台都有结局就返回：都升上了是 5（健康闸再判 30 分钟，不用干等），有没升成或健康闸不健康是 3（照下面「节点在线升级」复核）。面板 apply 的退出码同 `deploy.sh`。
- 退出码：0 正常，1 出错，2、3、4、5、6 见上，7 取样不够，8 计划锁定的变了，9 计划有阻塞（没出计划号），64 用法。

## 发布

前提：要发的版本已在 `main` 上打了标签、Release 工作流绿、包已传到 GitHub Release（release skill）；不事先问（release skill「谁来点头」）。

`deploy.sh` 传到面板机的是本地检出里的 `upgrade.sh`、`get.sh` 与 `node-round.sh`，运维 orb 的检出可能落后，也可能停在刚 `ship`、Release 还没建成的提交。检出按下面切（`git fetch -q origin --tags && git checkout -q --detach <标签>`，`gh release view <标签>` 能看到附件才算建成），不跟 `origin/main`：

- `upgrade`、`install`（只经 `prod-upgrade.sh`，上面「升级入口」）：切到这次要装的版本。出计划和 apply 都要求检出 HEAD 就是这个标签提交，不是就拒绝：计划记下的控制接口版本（`API=`）与 apply 前推上去的 `node-round.sh` 都取自检出，只有停在标签上才和要装的这一版对得上（12-12 定，不放宽成「含标签即可」）。`deploy.sh` 自己另有兜底：每次从 origin 现取这个标签到 `refs/pandora-deploy/<版本>`（本地同名标签指向别处、或取不到就退 1），本检出不含它就在 `/tmp/pandora-deploy-<版本>` 的 worktree 里切到标签、用那里的 `deploy.sh` 重跑，传上去的脚本不会比要装的版本旧。`deploy.sh` 与面板机的 `upgrade.sh` 之间还核控制接口版本（`CONTROL_API`），对不上「结论：计划变了」、退 8、什么都不动，重新出计划（`.agents/rules/deploy-scripts-upgrade.md`「统一入口锁定的计划」）。
- `rollback`：切到生产现在装着的版本（`deploy.sh status` 打出的程序版本）。
- `status`、还不知道生产版本时：切到最新一个已发布的 Release（`gh release view --json tagName -q .tagName`）。

`deploy.sh` 跟着脚本跑完就绪与观察窗口（5 分钟）就返回，不干等守护期（用户 2026-12-10 定，仿 Amp「不干等」）：退出码 5 表示观察窗口过了、守护期开始（满守 25 分钟、短守 10 分钟，按 release.sh 摘要的「守护期：」一行带 `PANDORA_UPGRADE_GUARD_SECONDS`，release skill 第 1 节），由面板机上的临时单元自己盯、出事自己回滚（判据与回滚本来就在 `upgrade.sh` 里，线程等着时什么也不判），之后用 `deploy.sh wait <单元名>`（退出码 5 那一行打出的单元）跟到结束、按结论退出；守护期设成 0（只改前端页面的版本）时没有 5，跟到结束。最终退出码 0 成功，2 出事、已自动回滚，3 守护期里不健康而回滚要退迁移、或自动回滚退不动迁移（服务已重新起来），交给下面「发布后复查」处理；4 忙：节点的一波还在观察（变更标记 `/var/lib/pandora-upgrade/change-in-progress` 没到期）或另一个升级在跑，什么都没动，用一次性日程 20 分钟后再跑；6 夜里不升这一版（上面红线「夜里只升回滚只换程序的版本」），什么都没动，用一次性日程北京时间 08:05 再跑。

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
bash .agents/skills/prod-ops/deploy.sh status          # 先看现状：程序、迁移版本、安装记录、快照（能不能 rollback）
bash .agents/skills/prod-ops/deploy.sh upgrade v2026.12.1
bash .agents/skills/prod-ops/deploy.sh wait <单元名>   # 退出码 5 之后（一次性日程在守护期结束时：满守 25 分钟后、短守 10 分钟后）：跟到守护期结束，按结论退出
```

**升级期间别的事照常做。** 生产变更锁（`/run/pandora-upgrade.lock` 与变更标记，见 release skill 第 4 节）只挡另一件生产变更：另一次面板 upgrade、rollback、install，和节点的一波。只读巡检、开修复线程、改代码合 `dev`、跑 CI、`release.sh ship` 出下一版的包，都不受它挡，守护期里照常做。守护期里不叠着升下一版、不开节点的一波（下发）：出了事分不清是哪一件变更的错。节点轮次的健康闸在守护期里照判、绿灯分钟照数，只有面板重启的那两分钟不数（release skill 第 4 节）。

`upgrade` 被拒、提示「请走 install」时（这一版改了单元、nginx、geoip 等只有 `install.sh` 才装的东西，或面板机上没有安装记录、记录是「安装中」；P4 之后现有机器的第一次升级、用 install 回到 P4 之前的版本之后的下一次升级都是这样），改用下面的 install，不用问（用户 2026-12-08 定，带新迁移的也一样）。

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
bash .agents/skills/prod-ops/deploy.sh install v2026.12.1
```

`install` 同样经 systemd-run 跑：下载核对 → 迁移线 → 下载核对现在装着的那一版的包（出事回滚用，拿不到就不装）→ 加密备份 → 这一版发布包自己的 `install.sh`（`PANDORA_ASSUME_YES=1`）→ 90 秒内就绪 → 观察窗口 → 守护期。`install.sh` 失败、装完不健康：自动用现在装着的程序把迁移退到上一版的最高号，再跑上一版自己的 `install.sh`，退出码 2；退迁移被 Down 守卫拦住时不留着停服，把现在装着的程序重新迁满、起服务，退出码 3。守护期里不健康：迁移没变就同样自动装回上一版，要退迁移的不自动退、退出码 3。细节与为什么见 RUNBOOK 第 21 章。

`deploy.sh` 把本仓库的 `panel/deploy/upgrade.sh` 与 `get.sh` 传到面板机 `/var/lib/pandora-upgrade/tool/`，以 systemd 临时单元跑（SSH 断了照样跑完），跟着日志到结束。往这个目录传脚本（这里，与 `prod-upgrade.sh` apply 面板升级时推的 `node-round.sh`）都经 `push-tool.sh`，别的线程、别的命令不往这里传（不用 `scp`、不手拼命令，12-12 一个停在 dev 的检出跑只读的 status 顺手把没发版的 `node-round.sh` 推上了生产）：面板机上每个文件旁记着传它的检出的提交（`<名>.src`），本检出 HEAD 比它旧、内容又不同时拒绝、什么都不传，退出码 1，先把检出更新到最新的 `origin/main` 再跑（12-10 一个旧检出传上去的 `node-round.sh` 不认定时器调的 `tick`，节点取样停了 19 分钟）。`upgrade.sh` 的顺序：

1. 预检：root、install.sh 的布局、升级前就健康（不健康拒绝，`PANDORA_UPGRADE_FORCE=1` 才硬升）、一把锁。
2. `get.sh` 只下载并核对发布包（`PANDORA_GET_DOWNLOAD_ONLY=1`），核 SHA256SUMS。
3. **迁移线**：库里执行过的每个迁移新程序都要认识，新程序的最高号不低于库。对不上就拒绝、什么都不动（多半是生产在跑另一条代码线，交用户定）。
4. 快照（程序、pdnd-dist、deploy 脚本、release.env、迁移版本）→ `pandora-backup.service` 加密备份（含配置了的异地），备份失败就停、不换程序。
5. 停服务 → 换程序与 pdnd-dist、更新已有的 deploy 脚本 → `migrate up`（属主角色）→ `bootstrap.sh grants` → 起服务 → 90 秒内两个 readyz 200 → 观察窗口（缺省 300 秒）→ 守护期（缺省 1500 秒，同样的检查）。观察窗口与守护期里每 10 秒看服务与 readyz，每分钟按下面「什么时候自动回滚」的后两条看报错与节点在线。节点轮次进行中时不换 `pdnd-dist`（新包收进轮次目录，收轮时换上）。
6. 第 5 步任何一步失败、或观察窗口里服务被重启过、readyz 连续两次不是 200：**自动回滚**到快照（这一版写明验证过快照那一版时只换程序，否则新版程序退迁移到快照时的版本；换回文件、收权限、起服务、再观察），退出码 2。退迁移被 Down 守卫拦住（如 00220 已有退款先到的挂账案）时不留着停服：用新版程序重新迁满、起服务，退出码 3。
7. 守护期里同样不健康：回滚不丢数据（迁移没变，或只换程序）就自动回滚，退出码 2；要退迁移的不自动退（会丢守护期里写进新列、新表的数据），退出码 3。

**迁移对账**：`upgrade`、要退迁移的 `rollback`、`install` 在改任何东西之前用 `pandora migrate verify` 按库里的账表核已执行的迁移（goose 只记号）。拒绝时输出逐行列出 goose 行（版本、id、执行时间），结论是 `verify-result: mismatch` 或 `needs-confirmation <V>`，都指向 RUNBOOK 第 23 章：`mismatch`（同号不同内容、库里有这一版没有的号）交用户与维护者定，不设任何变量；`needs-confirmation`（没有账）的按第 23 章只读核对、把结果报告用户，用户同意后才加 `PANDORA_MIGRATIONS_VERIFIED=<V>` 重跑。

`upgrade.sh` 只动面板自己的程序与脚本，不碰系统包、PostgreSQL / Redis / nginx 配置、systemd 单元、防火墙；这些变了走 `deploy.sh install`。快照留最近 3 个，历史在 `/var/lib/pandora-upgrade/history`。

### 升级前在临时库里演练

`install` 前（尤其是没有安装记录的旧装法）可以先用 `rehearse.sh` 在面板机上起临时库、恢复最新备份、跑一遍迁移往返。演练用临时库、不碰线上数据，不用问。做法、拒绝条件与中途怎么停在本目录 `rehearse.md`，要演练时再打开。

## 发布后复查

`upgrade` 与 `install` 自己盯 5 分钟观察窗口加守护期（满守 25 分钟、短守 10 分钟、只改前端页面的不守，release skill 第 1 节），下面「什么时候自动回滚」的三条都由脚本每分钟判。`deploy.sh` 观察窗口过了就以 5 返回（升级线程照 release skill 第 3 节「在运维项目里」打 `prod-guard/`、通知改动的线程、开下一次发版运行，按守护期长短设一次性日程跑 `deploy.sh wait <单元名>`），下面按 `wait`（或不守时 `deploy.sh` 自己）的最终退出码处理：

- 退出码 0：马上跑一次 `check.sh`，把结论报给用户，这次升级（部署）就算完；业务是否生效由改动的跟进线程照 verify skill「合进 dev 之后」核验（通知改动的线程照 release skill 第 3 节，不守的版本同样通知），升级线程不代核。`check.sh` 退出码 2（采集失败）照实报「巡检没采到：<哪几项>」，不写成健康（用户 12-11 定：不再设守护期之后 1 小时的复查）。之后新出现的报错、数据对不上、进程崩溃由探测站的新报错推送叫醒报错分组（下面「每小时报错分组」），面板机的问题由 `healthcheck.sh` 经探测站报给值班（每日 AI 巡检 12-12 取消）。
- 退出码 2：已自动回滚、已冻结。跑 `check.sh` 确认回滚后健康，`notify_user` 报版本、原因（`deploy.sh` 打出的结果），在开发项目开修复（修好后照「冻结与放行」打 `unfreeze/`）。
- 退出码 10：已暂停（疑似外部故障或付款异常），新版留着、已冻结。`deploy.sh judge` 复核；外部的按职责划分记一句、`misjudge` 放行，付款的开修复。
- 退出码 11：冻结中，什么都没动。不打结果标签，等放行证据。
- 退出码 12：停止部署中（dev 上 `.github/auto-release.env` 有 `DEPLOY_PAUSED=1`，release skill「三档暂停」），什么都没动；回滚照做。不打结果标签，删掉那一行后重跑。
- 退出码 3：服务在跑新版，但不健康而回滚要退迁移（守护期里），或自动回滚退迁移被 Down 守卫拦住。`notify_user` 报原因与影响，在开发项目开修复（代码 → 新版本）；退迁移的手动回滚会丢数据，照下面等本人按钮确认（用户 2026-12-08 定：这种情况不自动退迁移）。

**什么时候自动回滚**：判据只有一套程序，在 `panel/deploy/upgrade.sh` 的 `watch_window`、`signals_once`（头注释列全了；用户 2026-12-12 定，这里不再写文字判据）。守护期里升级单元自己判；守护期之后值班或巡检怀疑新版有问题时跑只读的 `deploy.sh judge`（同一套判据，按升级时存的基线隔一分钟看两次，同一类连续两次才下结论）：

- 退出码 1「程序故障」：照下面回滚。
- 10「疑似外部故障」：不回滚（线路、上游、机器的事，按根 AGENTS.md「职责划分」记一句）。
- 11「付款异常」：不回滚，先停发布再查（`deploy.sh fault` 会冻结），在开发项目开修复、`notify_user`。
- 0 健康；12 没有基线（面板机还没跑过带它的升级），照 `check.sh` 人判。

回滚绑定故障版本与快照（面板机持锁后再核，生产已换版就退 8、什么都不动）：

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
PANDORA_UPGRADE_EXPECT_FROM=<故障版本> bash .agents/skills/prod-ops/deploy.sh rollback <快照名>   # 快照名在 deploy.sh status
bash .agents/skills/prod-ops/deploy.sh fault <故障版本> '<一行原因>'   # 业务复查确认了严重程序故障：能无损回滚就回，不能就冻结交运维
```

快照的迁移版本与当前相同、或这一版写明验证过快照那一版（只换程序）时直接回；**其余要退迁移的等本人按钮确认**（退迁移会丢新列、新表里的数据；带 `PANDORA_UPGRADE_CONFIRM_DOWN=1` 时 prod-guard 弹框），说明影响，等同意后加 `PANDORA_UPGRADE_CONFIRM_DOWN=1`。上线前的回滚兼容检查已经要求生产那一版的程序跑得了新库，这种情况极少。

**回滚之后自动冻结**：回滚、回滚失败、暂停都在面板机写冻结记录，之后升级或 install 新版本退出码 11、什么都不动；放行要证据（`deploy.sh freeze-clear <版本> fix|revert <提交> | misjudge <理由>`），结果与冻结经心跳到探测站、交接插件补标签与通知。格式、放行与中途断电的续做见 RUNBOOK 第 10 章「冻结、暂停与放行」。

**这一版是用 `deploy.sh install` 装上来的**：`rollback` 会拒绝（只换回程序会和新的单元、nginx 对不上），提示里给出回到上一版的命令。改跑：

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
bash .agents/skills/prod-ops/deploy.sh install <上一版>            # 上一版与当前迁移相同时
PANDORA_UPGRADE_CONFIRM_DOWN=1 bash .agents/skills/prod-ops/deploy.sh install <上一版>   # 要退迁移：prod-guard 弹框，本人确认
```

它先加密备份，要退迁移时停服、用**当前**程序把迁移退到上一版的最高号（上一版的程序遇到它不认识的更高号迁移不报错、照样起来，跑在新表结构上，所以不能先换程序），再跑上一版的 `install.sh`，之后同样观察、守护，出事自动装回现在这一版。不退迁移的 install 回滚和 `rollback` 一样不用问；要退迁移的照样等本人按钮确认。`deploy.sh status` 每个快照后面写着「能 rollback」还是「回去要走 install」。

只是 warn 增多、某个功能报错但服务健康：不回滚，报告用户，开修复（代码 → CI → 新版本）。

前端报错排行（人要巡检时看；新冒出或变多的由报错分组自己开线程）：某一类条数多、或集中在某个浏览器（360、qq、sogou 等国内壳浏览器常在 engine 里露出老的 Chromium 内核），报给用户并开修复。要看某一类的栈：`grep -h '"msg":"前端报错"' /var/log/pandora/serve.log | grep '<消息里的一段>' | tail -n 3`（日志已在服务端脱敏，只有文件名与行列、路由模板，没有令牌、邮箱、订阅地址）。`Script error.` 是跨域脚本（多半是浏览器或插件注入的）报的，浏览器不给细节。

## 节点在线升级

什么时候升、分几步、出事怎么停，只看 release skill 第 4 节「升级节点」；升节点、看进度走上面「升级入口」，这里是出事时的工具。**轮次由面板机自己推进**（xiaobai 12-11 定）：面板机上的 `node-round.sh`（在 `/var/lib/pandora-upgrade/tool/`，只经发版换新：发布包带它、`tick` 换上包里的，`prod-upgrade.sh` apply 面板升级时从目标标签的检出推一次；`status`、`plan`、节点的 apply 与这里的轮次子命令都调面板机上已有的那份、不推本检出的，检出比它旧也照常能看能停；运维项目设了 `NODE_PILOT_IDS` 时轮次子命令写进轮次目录的 `pilot-ids`）管变更标记、轮次状态（`/var/lib/pandora-node-round/`，巡检账号读得到）、锁定的节点升级包、暂停自动开轮与暂不升名单，以及临时定时器 `pandora-node-gate.timer` 每分钟跑的 `tick`：平时也取样（`samples/h<小时>.tsv`，留 8 天）；发布包里有新的节点端、有服务器可升、没暂停时自己开轮；轮次进行中判健康闸（判据在它的头注释），到点就经本机运维套接字（`pandora fleet`，不用后台账号）开下一步（每分钟至多发 8 台；面板 serve 的内存用到上限的六成以上这一分钟不发，连着 15 分钟都这样就暂停）、等每台的结局、收轮，并经心跳接收端请探测站每 2 分钟真连升过的节点（`tools/watch` README「节点放量真连」）。推进出岔子（没下发、没升成、20 分钟等不到结局、连不上套接字 5 分钟）记成暂停，和健康闸的暂停一样经心跳叫值班。面板机重启后定时器没了，`healthcheck.sh` 报「节点取样 N 分钟没有新样本」，跑一次 `round-status` 就重新起（旧版脚本起的定时器也换掉）。生产面板机上除了这几样只读；改的是节点机上的程序，走在线升级。

`node-upgrade.sh rollback` 经 root 的 SSH 在面板机本机调后台接口（127.0.0.1:9001），用 secret `PROD_ADMIN_EMAIL`、`PROD_ADMIN_PASSWORD` 登录（只走标准输入，用完登出）。一个服务器 id 下可以有几台机器（后台「服务器 → 机器」）：在线升级给每台能升的机器各发一条任务，`prod-upgrade.sh status` 里的「最近一次升级」是几台汇总的；健康闸另判「在线的机器比基线少」。`rollback` 先经通道退回（面板让每台机器自己装回上一次在线升级之前的那一版，限升级后 48 小时，多机服务器一次退全）；脚本逐台核对这次的退回任务（不看服务器上的汇总）。面板一台都没发、或主机器自己被拒（`apply_failed`）或没连着时才登录节点机，那一路只能回退主机器（面板只记了它的地址），多机服务器回退完退出码 3；主机器已经通道退回而别的机器没有（没建上任务或被拒）时直接退出码 3、不再登录（主机器的 `.prev` 这时是刚换下的新版），其余几台照下面「退出码 3」一条交 xiaobai。

**退回一定有目标**（12-12 审查定）：`rollback` 缺省回到主机器最近一次成功的在线升级之前的那一版（`server_instance_upgrades` 的 `from_sha256`，退回任务不算，和面板经通道退回的目标同一个），也可以 `--to <摘要>` 指定（与通道会装的那一版不同时不走通道）；没有目标、或最近一次升级没记升级前的摘要，就退出码 3、什么都不做。只有一台机器的服务器已经是目标并在线就直接算成功（不再发退回），几台机器的照常逐台核对；通道退回后核对主机器摘要等于目标；登录节点机那一路只在节点机上现在的就是目标时什么都不动、`.prev` 的摘要等于目标时才装，否则退出码 3。这样通道退回过一次后（`.prev` 已是换下来的坏版）再退一次，不会把坏版装回去。

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
bash .agents/skills/prod-ops/node-upgrade.sh rollback <服务器 id> [--to <摘要>]  # 回到升级前记下的那一版；先经通道退回（48 小时内、每台机器都行）；退不了再上节点机装回 .prev（RUNBOOK 17.3），口令取 NODE_SSH_PASSWORD
bash .agents/skills/prod-ops/node-upgrade.sh round-start --retry '<为什么>'  # 手动开一轮：失败过一次的版本查明是误判后重试（平时面板机自己开）
bash .agents/skills/prod-ops/node-upgrade.sh round-status                    # 轮次、健康闸与推进；定时器没了或是旧版起的就重新起（顺带把本检出的 node-round.sh 传上去）
bash .agents/skills/prod-ops/node-upgrade.sh round-resume [--note '不归开发：<现象>'] [<服务器 id>…]  # 复核过暂停（hold）不是版本的错：面板机接着推进
bash .agents/skills/prod-ops/node-upgrade.sh round-stop [<服务器 id>…]        # 停下这一轮：退回判坏的与给出的，记这个版本失败与原因
bash .agents/skills/prod-ops/node-gate-replay.sh <候选 node-round.sh> <取样目录> # 改健康闸之前：7 天正常数据重放，有误报不上线
```

退出码：0 正常；1 出错（开轮时这个版本上一轮失败过）；3 要处理（回退没成、多机服务器只回退了主机器、轮次判坏或暂停）；4 登不进后台（登录被限频是 1，过 15 分钟再跑）；7 `round-start` 时取样还不够 30 分钟（按输出说的分钟数再跑）。输出里的地址已换成 `<地址>`、`<IP>`，最后一行是结论。

- **退出码 4（两步验证、人机验证、账号口令不对、被拦）**：停下，在线程里问 xiaobai 怎么给 AI 一个可用的登录方式（比如单开一个不开两步验证的管理员、换一个口令），不要绕过：不在面板机上改库、不关人机验证、不另造登录口子。口令不对时不连着重试（同一账号第 11 次失败起锁 15 分钟，会把人也锁在外面）。
- **点名升级后掉线、在跑的节点少了**：健康闸连续 2 分钟才判（一次抖动不算）。只有一台失联（掉线、没有样本、探测站连不通）而没有程序故障的迹象时只暂停复核（原因多半是线路、机房，12-12 审查）；两台以上一起失联、或人在线而在跑的节点、在线的机器比基线少，才判坏。判坏照下面值班的做法 `round-stop`（它对判坏的那台跑 `rollback`）。`rollback` 退出码 3（没有 `NODE_SSH_PASSWORD`、SSH 连不上、没有 `.prev`）就交给 xiaobai：经 Komari 或重跑接入命令（RUNBOOK 17.3），不在线程里临时拼命令。
- **面板机自动定向退回、待恢复清单**（12-12 审查）：判坏里有程序故障迹象的（人在线而在跑的节点、在线的机器比基线少）面板机当场经通道退回，不等值班；`round-stop` 处理过的也交给面板机复核（round-stop 跳过面板机已在退的）。没回到目标（与 `rollback` 同一个目标）就每 10 分钟再发一次，至多 3 次；回到后核四项：摘要是目标、心跳在线、在跑的节点不少于基线、升前探测站连通过的节点真连都通，都过就移出。退不了（`nothing_to_revert`、`no_revert_support`、读不出目标）、退 3 次不成、回到了 15 分钟还核不过的记「交值班」：心跳带 `gate=bad`，问题以「节点退回没恢复」开头，`prod-upgrade.sh status` 列在「待恢复清单」下并以 3 结束。值班照上一条 `rollback` 那几台（退出码 3 交 xiaobai）；退好后面板机照样核四项，过了自己移出；读不出目标、机器重装等查明不用再退的，`prod-upgrade.sh revert-clear <名字> --why '<原因>'` 移出。清单不空时面板机不开新的一轮，节点计划列为阻塞。
- 健康闸判坏、或 5 分钟没跑（面板机重启后定时器没了）时，`healthcheck.sh` 的心跳带 `gate=bad`（`gate_server` 是判坏的服务器 id，逗号分隔，只带前 5 个，超过 5 台另带 `gate_count=<总台数>`；全部名单 `round-status` 看，`round-stop` 不带参数就退回全部判坏的），探测站告警，值班插件开一次性值班线程：判坏跑 `round-stop`，没跑跑 `round-status`（会重新起定时器）。`round-stop` 里某台退不回去（退出码 3）照上一条交 xiaobai。`round-stop` 之后照 release skill 第 4 节「通知改动的线程」通知这一轮带上的节点端改动的线程（读 origin/dev 上的 skill）。暂停时心跳带 `gate=hold`：值班复核，不是版本的错跑 `round-resume`，是就 `round-stop`。问题以「推进暂停」开头的是面板机推进时出的岔子（没下发、没升成、等不到结局、连不上套接字），`gate_server` 是那几台：没升成的照退出码 2、3 那两条处理那几台，查明与节点新版无关就 `round-resume`（这一步不再等那几台，它们照样由健康闸判硬故障），是版本的错就 `round-stop`。面板机上有冻结（`/var/lib/pandora-upgrade/freeze`，面板自动回滚后写，`prod-upgrade.sh status` 列出「冻结：」）时节点不开轮、不开新的一步，已发出去的照等结局、照判、照退回，解冻后下一分钟接着走。问题里写着「面板的变更还没完，先只暂停、不退回」的是面板升级或守护期里碰上的硬故障：先等面板的变更完（`round-status` 不再打出「变更标记：panel」一行），那时还坏着健康闸自己会判坏、照判坏处理；已经好了、查明与节点新版无关就 `round-resume`。
- 探测站推「节点轮次收轮」（`round` 告警，心跳的 `round=<版本>`，每个版本一次）：面板机自己升完、收了轮，没有线程在等。值班线程照 release skill 第 4 节「通知改动的线程」做（读 origin/dev 上的 skill），先 `notify_user`。
- 判暂停是不是误判：把面板机的取样拉到 orb（`ssh prod-ro 'tar -C /var/lib/pandora-node-round -cf - samples' | tar -C .amp/in/orb-backup/gate-samples -xf -`，含生产的服务器 id 与用户数，只放 orb-backup），看那几台与对照组的数。停下的版本查明是误判或工具问题（退回没做成也算），`round-start --retry '<为什么>'` 重试一次。
- **改健康闸先重放**（xiaobai 12-10 定）：改 `node-round.sh` 的判据、门槛或取样，合进 `dev` 之前照上一条拉 7 天取样，`node-gate-replay.sh <改过的 node-round.sh> <取样目录>`：退出码 1（正常数据上有暂停或判坏）不上线；2 是样本不到 7 天，结论只作参考，攒够后补跑一次。在开发项目也能做（巡检账号读得到）。
- **职责划分**（xiaobai 12-12 定，根 AGENTS.md「常驻任务与自动化 › 职责划分」）：安全的暂停与必要的退回照做；复核查明是机器或线路的问题（对照组一起掉、单台断网或停机、后台填错的配置）的，不交开发、不通知 xiaobai，只 `round-resume --note '不归开发：<现象>'` 记进这一轮（收轮时进面板机的 `history.tsv`，`prod-upgrade.sh status` 看得到）；有证据指向新版本（新版让节点起不来、反复崩溃、连接质量下降，对照组没事）的才 `round-stop` 并在开发项目开修复线程。

**`pandora-geoip.service` failed**（DB-IP 库装不上）不回滚、不在面板机上手工下载：`journalctl -u pandora-geoip.service -n 50 --no-pager` 看原因。404 是钉的月份被 DB-IP 下架了（只留两个月），已装的库照用，报告用户、出一个换了钉的版本；网络失败第二天自动重试；摘要不一致会另推告警，报告用户、交开发核实上游文件。见 RUNBOOK 第 20 章。

## 定时巡检

**不设每天的 AI 巡检**（xiaobai 12-12 定：日常监控由程序做，发现要开发处理的才叫醒 AI）。原来每日巡检查的几样各有去处：面板机宕机、服务、readyz、磁盘、Redis、数据库、备份（含上次失败）、证书由 `healthcheck.sh` 每 10 分钟查、经探测站报值班；页面、证书、订阅由探测站从外面查；新报错、程序算错的数据巡检违例、serve 与 worker 非正常退出由下面的报错分组开修复线程；单台节点掉线、线路不通只上探测站状态页；版本、库体积、迁移号这类普通信息按需查。

人要巡检时照「连上」「看」两节以巡检账号跑：`connect.sh ro`，再经别名 prod-ro 跑 `check.sh`，不加载 root 的钥匙。`connect.sh ro` 连不上（钥匙被撤销、secret 配错或没进环境）时报告「巡检没有执行：巡检账号连不上：<connect.sh 的报错>」就停，**不退回 root**：root 只给人在场的升级与修复。报告写哪条告警、关键数字、对应 RUNBOOK 章节，并按根 AGENTS.md「职责划分」标出归谁：程序的问题给建议（修代码），机器、线路、后台配置、外部服务的问题只写一句「不归开发：<现象>」，不当作要开发决定的事。

### 每小时报错分组（xiaobai 12-10 定，仿 Amp「每小时把新报错分组，每组一个线程，已处理的不再报」）

新冒出或变多的报错不攒清单，每类开一个线程去修。每次运行是开发项目 `xiaobai/pandora` 里开发定时任务宿主（T-01a25e3b，原报错分组宿主，根 AGENTS.md「常驻任务与自动化」第 1 条）下面的一个新线程（全天都跑：开修复线程属于夜里允许的「准备修复」）。只开归开发的线程，判据是根 AGENTS.md「职责划分」。名字沿用，现在不按小时空跑（xiaobai 12-11 同意）：

- **有新报错才叫醒**：面板机的 `healthcheck.sh` 每 10 分钟跑一次装着的 `panel/deploy/error-groups.sh`，把列出的标签（只有 `err-<12 位>`，不带日志内容）放进给探测站的心跳 `errs`；探测站（`tools/watch`）见到 24 小时内没报过的标签，经值班 webhook 推一条 `errors` 告警（两次至少隔 30 分钟，其间的攒到下一次），值班插件 `prod-oncall` 不开值班线程，直接在开发定时任务宿主下开一次运行（Sonnet 5.5），运行按日程号读宿主上「报错分组兜底」那条日程（`adadbb82`）的说明照做。
- **兜底**：宿主上的「报错分组兜底」日程每天北京 09:37、21:37 各跑一次同样的流程，接住心跳、探测站或插件哪一环断了时漏掉的。兜底跑脚本时带 `PANDORA_WINDOW_HOURS=24`（`ssh prod-ro 'PANDORA_WINDOW_HOURS=24 bash -s' < panel/deploy/error-groups.sh`）：「最近」放宽到 24 小时，两次兜底之间漏掉的都看得到，和已报过的重叠照标签去重。
- **新工单也是一个来源**（xiaobai 12-11 定）：`error-groups.sh` 把最近 1 小时新建的工单每张列一行「新 工单 1 0 <标签> [工单] <工单号> 类别=<类别> 图 N 张」（一张一个标签，各叫醒一次；平时一天两三张）。读法同下面「看工单」，读不到库只少这几行。
- **数据巡检与进程崩溃也是来源**（xiaobai 12-12 定，接替每日巡检里归开发的两样）：`error-groups.sh` 把 `integrity_checks` 里程序算错的几项（账本、冻结、收款、订单、佣金、礼品卡、订阅到期与续费窗口、退役节点的运行状态）还有违例的每项列一行「数据巡检」，只要还在就列；服务器离线、节点零流量、订阅没节点、套餐名与额度不符是机器或后台配置的事，不列。serve、worker 最近 1 小时非正常退出（panic、被杀、OOM；升级与重启的正常停不算）每种列一行「进程」。
- **节点端程序也是来源**（同日定，补代码监控）：在线服务器上启用的节点因程序原因没在跑（面板下发的配置装不上、入站起不来；端口被别的程序占、证书、靠缓存服务不算）按原因与节点端版本列「节点配置」；节点端混着几个版本时最新那一版坏得明显比其余版本多（至少 2 台、占一半、比例是其余的两倍以上）列「版本异常」。这几行只要还在就列。serve 每 5 分钟评估系统状态，后台作业、任务队列、业务指标不可用时记一行 warn「业务停转」（code 是组件），照日志归类。
- **加触发来源**：只往 `error-groups.sh` 的输出里加行，同样 7 列、第二列写来源（如「工单」）、标签照 `err-<sha1("来源\t归类键") 前 12 位>` 算，不另开叫醒的路：心跳、探测站 24 小时去重与 30 分钟间隔、插件、本节的去重与开线程都照旧生效。新来源要在面板机上以 root（`healthcheck.sh`）和巡检只读账号（运行时）都读得到，几秒内跑完，不往输出里写个人信息。

1. 分组：`connect.sh ro` 后经 prod-ro 跑仓库里的 `panel/deploy/error-groups.sh`：

   ```bash
   exit 1  # 示例，勿执行：单独复制要用的那一条
   ssh prod-ro 'bash -s' < panel/deploy/error-groups.sh
   ```

   它把最近 1 小时 serve、worker 日志里 warn 及以上的行，按 `check.sh` 两节排行的同一归类键分组，和再往前 24 小时比，只输出新出现或变多的类，每行：新 / 变多、前端 / 服务端、最近 1 小时条数、前 24 小时条数、标签 `err-<12 位>`、归类键、前端的浏览器条数与页面。新出现的 warn 不到 3 条不列（前端启动失败 2 条就列：启动哨兵报的整页没起来，只按报错消息归类，如「[启动失败] SyntaxError: Unexpected token ?」；UA 自报的内核版本不可信，不进归类键，补充列在浏览器之后列出内核、系统与能力探测的分布。探测是 7 位 0/1，依次为 Array#flat、globalThis、Promise.allSettled、String#replaceAll、Array#at、Array#findLast、Array#toSorted 有没有，Chromium 依次从 69、71、76、85、92、97、110 起有；成梯子的附上按 Chromium 估的区间，如「1110000≈chromium 76–84」，`?` 是没带探测的旧上报），「Script error.」不列。第二列是「碰壁」的行见下面「用户碰壁」，它们的两列条数是最近 24 小时、前 6 天。什么都没有就回一句「没有新报错」结束（Amp 让这样的运行保持安静）。
2. 去重：每类先用 find_thread 查 `label:<标签>`（不加 `archived:false`，归没归档都算）；没查到再用归类键里的消息片段搜一次最近 14 天的线程，标签之前开的修复线程（12-10 以前由每日巡检开的）这样也能认出来，认出来就给它补上这个标签（update_thread），当作查到。没有线程的照第 3 步开。有线程时：
   - 「碰壁」类：只有最近 7 天动过的（`label:<标签> after:7d`）才跳过（修复线程干完不归档，`archived:false` 分不出修完没有，看最近动过的时间），更早判过「正常」的提示过了一周又新冒或变多，照样再开（提示页一直有人碰到，判一次「正常」不能管一辈子）。
   - 其余类看是不是**修过又复发**（xiaobai 12-11 定：修复线程干完不归档，有线程不等于还在修，复发不能被静默跳过）。线程的修复还没上生产（还在修、在等发版）就跳过。线程判过「不是代码问题」、没有修复提交的，一般跳过，但有新证据时叫它重判一次（xiaobai 12-12 定：判一次不能管一辈子）：它判定之后生产换过版本（`prod/`、`prod-guard/` 标签比判定时间新），或这一类最近 1 小时条数到了判定时的 3 倍以上，就照下面复发的发法（同一个每天一次的标签）发一句「<归类键> 在你判定不是代码问题之后<换了版本 / 多到 N 条>，按新证据重判一次」。修复已在生产、而这类报错在上线之后仍有新行，就是复发：
     - 判已在生产：`git fetch -q --tags origin dev` 后 `git log origin/dev --format=%H --grep='Amp-Thread-ID: .*<线程 ID>'` 列出它的提交，取最新一条 `F`；`git tag --contains F -l 'v*' --sort=creatordate` 里第一个带 `prod-guard/<版本>` 或 `prod/<版本>` 标签的版本就是含修复的生产版本，上线时间取那个结果标签的时间（`git for-each-ref --format='%(taggerdate:iso8601)' refs/tags/prod-guard/<版本>`，没有就用 `prod/`）。标签判不出来时，线程里收到过升级线程发的「已在生产」消息（read_thread 问它）也算，上线时间取那条消息的时间。之后那一版打了 `prod-failed/`、被回滚的不算已在生产。
     - 判上线后仍有新行：上线超过 1 小时，`error-groups.sh` 列出的这一行本身就是上线后的；不到 1 小时，用只读账号 grep `serve.log`、`worker.log` 里含消息片段、时间晚于上线时间的行，一条都没有就跳过。
     - 复发就用 send_thread_message 给那个线程发一句，不开新线程：「<归类键> 在你的修复上生产（<版本>，<上线时间>）之后又出现了 <条数> 次，接着照仓库规矩修，再跟到生产确认」，附上线后的条数与两三行去敏的原始日志（去敏同第 3 步）。不让它回报本次运行。
     - 同一线程同一类每天（北京时间）最多发一次：发之前 find_thread 查 `label:recur-<12 位>-<北京日期 YYYYMMDD>`，查到就跳过；发完给那个线程加上这个标签（update_thread）。
     - send_thread_message 报线程已归档或找不到时，照第 3 步开新修复线程（`labels` 同样填那个标签），提示里写明是复发，附旧线程链接、含修复的版本与上线后的条数。
3. 开线程：剩下的类按最近 1 小时条数从多到少，每次最多 3 类，各用 create_thread 在开发项目开一个修复线程（不指定模型），`labels` 填那个标签。提示里写：归类键、条数（最近 1 小时、前 24 小时）、前端的浏览器分布与页面，再附两三行这一类的原始日志（只读账号 grep `serve.log`、`worker.log` 里含消息片段的行），去掉主机地址、IP、邮箱、令牌、订阅地址再贴。要它照仓库规矩做：先复现，修好，补一条修前会红的回归测试，按 verify skill 合进 `dev`，再照「合进 dev 之后」跟到生产确认这一类报错没了；查下来不归开发（根 AGENTS.md「职责划分」：浏览器插件、用户网络、上游或支付渠道自己故障、机器与线路、后台填错的配置）就写清证据、不改代码、不改配置、停下（不归档、不收起，根 AGENTS.md「常驻任务与自动化」第 4 条）。「数据巡检」类的提示里另说清：这是库里的钱、订单或订阅对不上，先照 data-repair skill 只读确认真假、找出是哪段代码算错，修代码照上面走；要改生产数据的只给出 data-repair 的修法，等 xiaobai 同意（仓库红线），不自己动。「节点配置」「版本异常」类的提示里另说清：面板校验通过的配置节点端装不上，要么面板该拒绝而没拒、要么节点端处理不了合法配置，都归开发；先用只读账号看后台节点页的原因与那几台的节点端版本，「版本异常」再比升级前后与没升级的服务器，查明是那几台机器自己断网、停机（换版本前就不稳、对照组也掉）就照「职责划分」记一句停下。「业务停转」类的提示里另说清：先看是哪项读数（后台仪表盘系统状态），worker 停了、定时任务没跑、只有程序能解释的成交或拉取骤降归开发，支付渠道或上游自己故障不归。「节点端非正常退出」（服务端报错里 code 是 panic、killed、exit_error 的那一行）的提示里另说清：这是节点端程序崩溃或起不来，detail 里有 panic 行与出事的函数、agent_version 是版本，按栈修 pdnd；killed 而没有栈的先看是不是内存一路涨（程序泄漏归开发，机器被别的进程吃光内存不归）。「进程」类的提示里另说清：用只读账号 `journalctl -u <单元> --since '-2h' --no-pager` 找退出前的 panic 栈或 OOM 记录，按栈修；被杀而没有栈的先查是不是内存一路涨（程序泄漏归开发，机器上别的进程吃光内存不归）。「碰壁」类的提示里另说清：这不是报错，是用户落到了走不下去的提示（或接口拒绝了），要它先判断是前端或服务端判错了（12-10 续费页：能续的订阅被判成不能续，`49fbc72`），还是用户本来就该看到这条提示（链接过期、单子超时）；是判错就照上面修，正常就写清依据、停下。不要它回报定时任务的线程。「工单」行不直接开线程：先照上面「看工单」用 `ticket.sh show <工单号>` 读（看图用 `image`），像系统 bug（页面报错、按钮点了没反应、该能做的被拦、付了钱没到账、扣多了、链接或节点全部不通而不是个别网络）才照上面开修复线程，提示里写工单号、问题现象与相关的订单号、订阅 id，不抄邮箱和整段正文；使用问题、个人网络、要人处理的（退款、换套餐、催单、催回复，是客服的事）不开线程，也不进报告，只在末尾写一句「另有 N 张工单不是系统问题」。不回复、不关工单。
4. 报告：列开了哪几个线程（链接与一句话的类），超过 3 类时其余的写条数与类别，下一次运行还在就会再排；给哪几个线程发了复发消息（链接、类与上线后的条数；复发消息不占 3 类的名额）。开了线程或发了复发消息时用 notify_user 发一句。报告写完就照根 AGENTS.md「常驻任务与自动化」第 4 条收尾：只有什么事都没有（「没有新报错」，或列出的类都已有线程、被去重跳过，没开修复线程、没发复发消息；不是系统问题的工单不算事）时用 `update_thread(archived: true, keep_child_threads: true)` 归档本次运行；开了修复线程、发了复发或重判消息（都开成了、发到了）的，报告与 notify_user 之后最后一步调 `thread_done`（`kind` 填 `error-group`，`reason` 写一句「N 类报错已交给修复线程」这样的话，不写日志与地址；`handoff` 填开出的修复线程与收到消息的线程 ID），由清理器检查后归档本次运行（修复线程不受影响，照常干到上线）；执行失败、有开不成或发不到的、或有要人处理的就停着，不登记、不归档。不 snooze 定时任务宿主。

`error-groups.sh` 只读，日志里的数字归成 N 再归类；修好的类要发版后才从日志里消失，在那之前靠标签不重复开。

#### 用户碰壁（xiaobai 12-10 同意：没崩、没报错、用户却走不下去的 bug 也要自己冒出来）

12-10 的续费页 bug：原价格档下架、或从旧面板迁来的订阅，被前端判成不能续，用户只看到「这一份现在不能这样操作」；服务端全是 200、前端没崩，报错分组看不见，靠用户提工单才发现。所以 `error-groups.sh` 另看两种「碰壁」，与报错一起出行、一起去重开线程：

- **前端提示**：用户端走不下去的提示页（确认页的 `sub_gone` / `plan_gone`、付款页「这单已经不能付了」、完成页「这单没有付成」、「这一份现在不能换套餐」等）显示时报一行 `用户碰壁`（`POST v1/client-errors`，`source=notice`，代号如 `checkout.sub_gone.renew`；同一标签页同一代号只报一次）。放在哪些页面见 `.agents/rules/screens-customer.md`。
- **业务拒绝**：访问日志里 `/v1/` 接口回 400、403、409、422 的，按方法、路由、状态与错误码（访问行的 `code`，4xx 才带）归类。401、404、429 与订阅路径是常态，不看；带运维令牌的请求（访问行 `"ops":true`，如升级脚本每分钟一次的空体登录探测）是我们自己的，也不看，`check.sh` 的接口统计同样不算。

量小（12-03～12-10 的生产日志里业务拒绝一天十条上下），所以按天看：最近 24 小时与再往前 6 天比，最近 1 小时至少要有 1 条。新 = 前 6 天没有，最近 24 小时前端提示至少 2 条、业务拒绝至少 3 条；变多 = 最近 24 小时前端提示至少 5 条、业务拒绝至少 8 条，且不少于前 6 天每天平均的 3 倍（每天平均按基线里实际有记录的天数算；一天记录都没有，比如刚上线头一天，这一种不判）。用 12-04～12-10 的生产访问日志逐小时重放，基线满了以后业务拒绝一次都没列；门槛 5 时列过一次注册页的 422。

误报的代价有上限：每类开一个线程，线程判「正常」后标签挡住 7 天。漏报的情形：只有一个人、一个标签页碰到的新提示（只 1 条）不列，要等第二个人。

## 报告的格式

先结论（健康 / 有 N 条告警 / 已回滚），再列告警与证据（数字、时间、日志消息计数），最后写需要用户决定的事。不贴主机地址、IP、邮箱、令牌。
