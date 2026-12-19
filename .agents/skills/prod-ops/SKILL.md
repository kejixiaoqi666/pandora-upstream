---
name: prod-ops
description: pandora 生产面板机的观察、发布与回滚：在运维项目 xiaobai/pandora-ops 的 orb 里经 SSH 连上面板机（凭据只在那个项目的 secret 里），用只读巡检脚本看服务与版本、最近报错、readyz、节点在线、数据库体积与迁移版本、本地备份、磁盘；发版用一键升级脚本（发布前加密备份、发布后两次启动检查与独立后台监控、不健康自动回滚），出问题一键回滚；面板与节点升级的统一入口（看版本与没升的节点、出计划锁定版本、点名升级与排除、暂停节点、继续上次没完成的）与节点回退、轮次复核；发布后静默复查、定时巡检，异常时报告与回滚的判据。用户说「看看生产」「线上怎么样」「巡检」「发布到生产」「升级面板」「升级节点」「哪些节点还没升」「这几台先升」「继续上次的升级」「回滚」「线上报错」「节点掉了」「备份成功了吗」时使用。生产上只看不改：改动一律走代码与发布脚本。
---

# 生产面板机：观察、发布、回滚

原则（用户 2026-11-30 定，仿 Amp 团队）：**不随便改生产，要改就改代码**。日常巡检用只读账号 `pandora-ro`（主机别名 prod-ro，用户 12-08 定），root（别名 prod）只在升级、回滚、修复与要 root 才看得到的排障时用，而且也只用来看；
生产上的变化只来自「代码进 main → CI 绿 → 发 Release → 本 skill 的发布脚本」。

## 红线

- **只看不改。** 日常只跑本目录的 `check.sh`、`journalctl`、`systemctl status`、`ls`、`df`、只读事务里的 `SELECT`。
  不手改生产上的配置、数据、文件，不重启服务，不 `systemctl start pandora-backup`（备份由升级脚本触发）。
- **派下来要手改面板机的活，整条线程放行一次**（xiaobai 12-19 定：派了活就把做这件事的工具给线程，不一条条点）。第一条手改面板机的命令弹框时，他选「本线程之后的手改面板机都放行」，之后这个线程在面板机上改文件、配置与服务，往面板机传文件，执行看不到内容的脚本都不再问；放行只记在 prod-guard 插件内存里，2 小时或插件重新加载后失效，再弹就再选一次。放行不覆盖改库、退迁移、删面板机上非临时目录的文件、在面板机上直接跑发布回滚脚本，这些照样每条点：清理只删临时目录里自己建的东西，要删别处的单独一条命令、写清删什么。弹框只有他看得到，线程看到的只是命令多等了一会，回报里不写「没有弹框」。同一种手工活出现第二次，就回开发项目把它做成随升级包自动装或仓库里的脚本入口。
- **机器上还有别的业务**（Xboard、komari、另一个 PostgreSQL 集群 17-sevenboard 等）：一律不碰，不读它们的配置与库。
  查日志用 `journalctl -u pandora-serve -u pandora-worker …` 这样点名单元，不翻整机日志。
- **升级生产不事先问**：谁在什么时候点头只看 release skill「谁来点头」（唯一的一份）。升完、回滚了、交运维与复查有告警时用 `notify_user` 通知用户。
- **面板不分白天夜里**（xiaobai 2026-12-18 定，取代 12-08「夜里只许回滚」与 12-11「夜里只升回滚只换程序的版本」）：通过检查就出包、交升级、升级，走 install、带不在事务里的迁移、回滚要退迁移的夜里也照常走；`deploy.sh` 不再有夜里的退出码 6。节点在 22:40 到 08:00 不开新的一步（`node-upgrade.sh` 自己拒绝）。夜里顺利上线不 `notify_user`（`release.sh quiet`），回滚、交运维、复查告警、开了修复照发。
- **三档照根 AGENTS.md「什么时候问用户」**：等本人按钮的只有手动的要退迁移的回滚（或恢复旧备份）、改库里数据（走 data-repair skill）、永久删生产配置、删远端标签或 Release、改凭据与权限边界，运维项目里由 prod-guard 弹框、每条都点，他不在就 notify_user 后留着等，不靠对话里的同意。手改面板机也弹框，但可以整条线程放行一次（上面一条）。绕过健康闸、强升异常机器、跳过备份或迁移对账、不带计划直接 `deploy.sh upgrade` 被 prod-guard 直接拒绝，没有按钮。
  其余直接做、做完报：升级脚本自己的自动回滚（已就绪后不自动退迁移）、下面「什么时候自动回滚」列的情况、按已定流程的升级与只换程序的回滚、在面板机上跑演练（临时库，不碰线上数据）。
- **万一必须手动救火**（脚本救不回来、用户在线并同意）：每条改动命令记进运维记录（Amp artifact「生产运维记录」，在 T-01a22be3-74b7-71e6-9e3e-002f0af62f23 线程里，不进公开仓库；写时间、命令、原因、怎么撤销，不写主机地址与密钥），事后把它补成代码（脚本或修复），走正常发布。
- **仓库公开**：主机地址、域名、后台前缀、密钥、用户数据不进仓库、提交、PR、artifact，也不贴进回复里的长段日志（贴之前删掉 IP、邮箱、令牌）。
- 口令只经 stdin 或环境变量；不 `cat` `/etc/pandora/secrets.env`、`deploy.env`，要看有哪些键用 `grep -o '^[A-Z_]*='`。
- **文档里连生产的命令都是示例**（本 skill、RUNBOOK 等，用户 12-01 定）：代码块第一行是 `exit 1  # 示例，勿执行：…`，整块被当成脚本跑时在第一行就退出。照着用时只把要跑的那一条单独拿出来、替换 `<…>` 占位符；不整块复制，不用 shell 的 heredoc（`cat <<EOF`、`python3 - <<'EOF'`）包着说明文本跑或改（12-01 事故：说明里的 `EOF` 截断了外层 heredoc，后面的命令在 orb 里照跑了，停了线上服务）。改带 heredoc 的说明只用文件编辑工具。RUNBOOK 里给已登录面板机的人看的本机命令，会改状态的块同样带头（SQL 块是 `\quit  -- 示例，勿执行：…`），只读的不带。守卫：`.github/scripts/docs-check.sh` 第 5 项。

## 在哪个项目里做

只读和写分开放（用户 2026-12-10 定，仿 Amp 团队「生产只读给 agent，改东西走代码」）：

- **只读在两个项目都能做。** 巡检账号的连接凭据（`PROD_SSH_HOST`、`PROD_RO_SSH_KEY` 等，见下面「连上」）在开发项目 `xiaobai/pandora` 和运维项目 `xiaobai/pandora-ops` 里都有。`connect.sh ro`、`check.sh`、`journalctl`、读日志、`error-groups.sh`，开发线程自己做：修了东西的线程上线后自己看生产（verify skill「合进 dev 之后」），每小时的报错分组也在开发项目里跑。
- **写只在运维项目。** root 的钥匙、`PROD_ADMIN_*`、`NODE_SSH_PASSWORD`、Komari 只在运维项目（同一个仓库，基准分支 `main`，只有 xiaobai 能看到）。本 skill 的发布、回滚、演练、要 root 才读得到的库列，release skill 第 3 节「升级生产并复查」与第 4 节「升级节点」，节点重装，都在运维项目的线程里做：人工升级线程、告警开的一次性值班线程、节点轮次线程。开发项目里跑不带参数的 `connect.sh` 会报「没有 PROD_ROOT_SSH_KEY」。
- 面板自动交接由面板机按签名认领拉取，不开升级线程。人工发起、关闭自动发版后的升级和 `stuck`、`unclaimed` 异常接手照 release skill 第 3 节做。
- 值班告警独立于发布。探测站经值班 webhook 通知 `prod-oncall`，需要运维处理的每条告警开一个一次性值班线程，处理完停下，不归档（根 AGENTS.md「常驻任务与自动化」第 4 条）。单台节点连不通的 `node` 告警、只有恢复的告警不开线程，只上状态页（节点本身的配置、线路、停机不归这里管）。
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

面板和节点的升级都从 `prod-upgrade.sh` 一个入口走（xiaobai 12-12 定）：用户的话照下表换成命令，**先出计划，再 apply**：不等用户同意（12-12 定：日常升级零人工确认）；用户在对话里点名要升的照他说的范围出计划。计划写明目标版本、范围、排除项、风险、阻塞原因与之后会怎样，并锁定版本：面板锁 Release 包的 SHA256SUMS 摘要与标签提交，节点锁面板发布包里节点端的版本、发版序号与清单摘要。apply 前在 orb 里核一次，执行程序在面板机上持锁后再核一次（面板：`upgrade.sh` 核生产版本与包内 SHA256SUMS；节点：`node-round.sh` 开轮时核清单），变了就退出码 8、什么都不动，重新出计划再 apply（同一份节点端源码重新编的也算变了，输出里写明「源码相同」），不沿用旧计划换版。

| 用户说 | 跑 |
|---|---|
| 现在生产是什么版本，哪些节点还没升？ | `prod-upgrade.sh status`（只读） |
| 面板升到最新版，节点先不动 | `prod-upgrade.sh plan panel latest --nodes hold` |
| 这三台先升，曼谷跳过 | `prod-upgrade.sh plan nodes 台湾 日本 香港 --except 曼谷`（其余也先别动加 `--hold-rest`） |
| 节点都升了吧（普通发布） | `prod-upgrade.sh plan nodes all --paced` |
| 紧急修复，节点不等错峰时段 | `prod-upgrade.sh plan nodes all` |
| 继续上次没完成的升级 | `prod-upgrade.sh resume` |
| 曼谷可以升了 | `prod-upgrade.sh unskip 曼谷`，要马上升再 `plan nodes 曼谷` |
| 退不回来的那台处理好了（重装了、不用再退） | `prod-upgrade.sh revert-clear <名字> --why '<原因>'`（退好的不用，面板机核过自己移出） |

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
bash .agents/skills/prod-ops/prod-upgrade.sh status
bash .agents/skills/prod-ops/prod-upgrade.sh plan nodes 台湾 日本 香港 --except 曼谷
bash .agents/skills/prod-ops/prod-upgrade.sh apply <计划号>
```

- **开轮前的就绪条件**（12-12 审查第三批）：节点轮次脚本 `node-round.sh` 随面板发布包走（包里 deploy 目录下的 node-round.sh 与来历 node-round.src，`upgrade.sh` 装进 `/opt/pandora/deploy/`）。面板机上跑的那份比包里的旧就不开轮：没有轮次时 tick 自己换上包里的（同 `push-tool.sh` 的锁与来历，旧检出之后盖不回去），下一分钟照常；`status` 列出「节点轮次脚本比面板发布包里的旧」，节点计划列为阻塞。自动排除、面板内存余量照旧在每一步下发前判。
- **执行程序只有一套。** 面板 apply 调 `deploy.sh`（下面「发布」）；节点 apply 交给面板机上的 `node-round.sh`：点名升级是只有一步的轮次，与自动放量同一把锁和变更标记、同一个 `pandora fleet` 下发、同一个健康闸检查两次（判坏照样叫值班退回），记录在面板机的轮次目录（`history.tsv`，换 orb 不丢）。点名升级不用后台账号。
- **名字**取后台的服务器名，全等或唯一包含就算；对上几台就拒绝，不猜。
- **普通发布用 `--paced`**。试点照常，其他机器按北京时间每天两个错开的更新时段升级。`status` 分别标明本轮和上次全量是否用了错峰，有等待时列出每台最早更新时间。到时仍要通过安全检查，待补机器仍须符合下面的清单授权。点名不加 `--paced`。
- **持续更新**：需要此后自动试点新版本时用 `plan nodes all --paced --follow`。成功开轮后，每个更高序号的候选包单独试点，连续十次有效检查才放行。暂停优先，点名不改跟随授权。普通全量计划成功开轮后取消跟随。查 `status` 分清是否已登记、是否暂停和本轮进度。
- **恢复后补升**：面板机按在线状态和探测结果暂缓异常机器。`status` 列出探测范围、真连失败、缺样和补升资格。只补升已明确全量成功、版本、序号和清单摘要都相同的包。人点名排除的（`skip`、`--except`）不自动放开。
- **持续排除只有面板机上的暂不升名单一处**（12-12 审查，运维项目的 `NODE_SKIP_IDS` 已删）：`skip <名字> --why`、计划的 `--except` 写进去，自动的轮次、补升都不挑，`unskip` 才放开。
- **面板 apply 先推新脚本**：`deploy.sh` 之前先把本检出（目标版本）的 `node-round.sh` 推上面板机、补上持续排除。面板部署时变更标记挡着开轮，部署完成后开轮的已是新脚本，认得暂不升名单与暂停。
- **出计划只读**：`plan`、`status` 用 `node-round.sh status --ro`，不顺手起健康闸定时器。排除、暂停、解除暂停都跟着开轮在面板机的同一次持锁里做，开不成（版本变了、取样不够、忙）就什么都不改。`plan nodes all` 的 apply 当场开轮并锁定版本，夜里也开，面板机 08:00 以后开第 1 步。
- **暂停和发布分开**（xiaobai 2026-12-14 定）：`--nodes hold`、`--hold-rest` 暂停放量和补升，不挡点名。`resume` 只跟进当前部署、报告进度，不解除暂停、不出节点计划。`plan nodes all` 成功执行 `apply` 开轮才解除暂停。旧脚本或旧计划拒绝发布，先按面板发版流程更新脚本，再重新出计划。
- 计划号两小时内有效、只能 apply 一次；忙（4）、取样不够（7）什么都没动，同一个计划号可以再 apply。
- 全量 `apply` 返回 0 只代表开轮成功，用 `status` 看进度。点名 `apply` 等到每台都有结局就返回，安装成功返回 0，后续健康检查由面板机执行，有没升成或健康闸不健康是 3（照下面「节点在线升级」复核）。面板 apply 的退出码同 `deploy.sh`。
- 退出码：0 正常，1 出错，2、3、4、6 见上，7 取样不够，8 计划锁定的变了，9 计划有阻塞（没出计划号），64 用法。

## 发布

前提：要发的版本已在 `main` 上打了标签、Release 工作流绿、包已传到 GitHub Release（release skill）；不事先问（release skill「谁来点头」）。

`deploy.sh` 传到面板机的是本地检出里的 `upgrade.sh`、`get.sh` 与 `node-round.sh`，运维 orb 的检出可能落后，也可能停在刚 `ship`、Release 还没建成的提交。检出按下面切（`git fetch -q origin --tags && git checkout -q --detach <标签>`，`gh release view <标签>` 能看到附件才算建成），不跟 `origin/main`：

- `upgrade`、`install`（只经 `prod-upgrade.sh`，上面「升级入口」）：切到这次要装的版本。出计划和 apply 都要求检出 HEAD 就是这个标签提交，不是就拒绝：计划记下的控制接口版本（`API=`）与 apply 前推上去的 `node-round.sh` 都取自检出，只有停在标签上才和要装的这一版对得上（12-12 定，不放宽成「含标签即可」）。`deploy.sh` 自己另有兜底：每次从 origin 现取这个标签到 `refs/pandora-deploy/<版本>`（本地同名标签指向别处、或取不到就退 1），本检出不含它就在 `/tmp/pandora-deploy-<版本>` 的 worktree 里切到标签、用那里的 `deploy.sh` 重跑，传上去的脚本不会比要装的版本旧。`deploy.sh` 与面板机的 `upgrade.sh` 之间还核控制接口版本（`CONTROL_API`），对不上「结论：计划变了」、退 8、什么都不动，重新出计划（`.agents/rules/deploy-scripts-upgrade.md`「统一入口锁定的计划」）。
- `rollback`：切到生产现在装着的版本（`deploy.sh status` 打出的程序版本）。
- `status`、还不知道生产版本时：切到最新一个已发布的 Release（`gh release view --json tagName -q .tagName`）。

`deploy.sh` 等指定升级单元的最终结果。面板启动检查通过后立即返回，后台监控不挡下一版（xiaobai 2026-12-13 定）。

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
bash .agents/skills/prod-ops/deploy.sh status          # 先看现状：程序、迁移版本、安装记录、快照（能不能 rollback）
bash .agents/skills/prod-ops/deploy.sh upgrade v2026.12.1
bash .agents/skills/prod-ops/deploy.sh wait <单元名>   # 断线后续接原单元
```

**升级期间别的事照常做。** 生产变更锁（`/run/pandora-upgrade.lock` 与变更标记，见 release skill 第 4 节）只挡另一件生产变更：另一次面板 upgrade、rollback、install，和节点的一波。只读巡检、开修复线程、改代码合 `dev`、跑 CI、`release.sh ship` 出下一版的包，都不受它挡。

`upgrade` 被拒、提示「请走 install」时（这一版改了单元、nginx、geoip 等只有 `install.sh` 才装的东西，或面板机上没有安装记录、记录是「安装中」；P4 之后现有机器的第一次升级、用 install 回到 P4 之前的版本之后的下一次升级都是这样），改用下面的 install，不用问（用户 2026-12-08 定，带新迁移的也一样）。

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
bash .agents/skills/prod-ops/deploy.sh install v2026.12.1
```

`install` 同样经 systemd-run 跑：下载核对 → 迁移线 → 下载核对现在装着的那一版的包（出事回滚用，拿不到就不装）→ 加密备份 → 这一版发布包自己的 `install.sh`（`PANDORA_ASSUME_YES=1`）→ 90 秒内就绪 → 两次启动检查。失败时同下面的回滚规则。细节与为什么见 RUNBOOK 第 21 章。

`deploy.sh` 把本仓库的 `panel/deploy/upgrade.sh` 与 `get.sh` 传到面板机 `/var/lib/pandora-upgrade/tool/`，以 systemd 临时单元跑（SSH 断了照样跑完），跟着日志到结束。往这个目录传脚本（这里，与 `prod-upgrade.sh` apply 面板升级时推的 `node-round.sh`）都经 `push-tool.sh`，别的线程、别的命令不往这里传（不用 `scp`、不手拼命令，12-12 一个停在 dev 的检出跑只读的 status 顺手把没发版的 `node-round.sh` 推上了生产）：面板机上每个文件旁记着传它的检出的提交（`<名>.src`），本检出 HEAD 比它旧、内容又不同时拒绝、什么都不传，退出码 1，先把检出更新到最新的 `origin/main` 再跑（12-10 一个旧检出传上去的 `node-round.sh` 不认定时器调的 `tick`，节点取样停了 19 分钟）。`upgrade.sh` 的顺序：

1. 预检：root、install.sh 的布局、升级前就健康（不健康拒绝，`PANDORA_UPGRADE_FORCE=1` 才硬升）、一把锁。
2. `get.sh` 只下载并核对发布包（`PANDORA_GET_DOWNLOAD_ONLY=1`），核 SHA256SUMS。
3. **迁移线**：库里执行过的每个迁移新程序都要认识，新程序的最高号不低于库。对不上就拒绝、什么都不动（多半是生产在跑另一条代码线，交用户定）。
4. 快照（程序、pdnd-dist、deploy 脚本、release.env、迁移版本）→ `pandora-backup.service` 加密备份（含配置了的异地），备份失败就停、不换程序。
5. 停服务 → 换程序与 pdnd-dist、更新已有的 deploy 脚本 → `migrate up`（属主角色）→ `bootstrap.sh grants` → 起服务 → 90 秒内两个 readyz 200 → 两次启动检查。
6. 就绪前失败按快照回滚。新版就绪后可能已有写入，只允许无损自动回滚，需要退迁移时交运维。

**迁移对账**：`upgrade`、要退迁移的 `rollback`、`install` 在改任何东西之前用 `pandora migrate verify` 按库里的账表核已执行的迁移（goose 只记号）。拒绝时输出逐行列出 goose 行（版本、id、执行时间），结论是 `verify-result: mismatch` 或 `needs-confirmation <V>`，都指向 RUNBOOK 第 23 章：`mismatch`（同号不同内容、库里有这一版没有的号）交用户与维护者定，不设任何变量；`needs-confirmation`（没有账）的按第 23 章只读核对、把结果报告用户，同样不设变量：带 `PANDORA_MIGRATIONS_VERIFIED` 的命令 prod-guard 直接拒绝（根 AGENTS.md「什么时候问用户」第二档），不向用户要同意。

`upgrade.sh` 只动面板自己的程序与脚本，不碰系统包、PostgreSQL / Redis / nginx 配置、systemd 单元、防火墙；这些变了走 `deploy.sh install`。快照留最近 3 个，历史在 `/var/lib/pandora-upgrade/history`。

### 升级前在临时库里演练

`install` 前（尤其是没有安装记录的旧装法）可以先用 `rehearse.sh` 在面板机上起临时库、恢复最新备份、跑一遍迁移往返。演练用临时库、不碰线上数据，不用问。做法、拒绝条件与中途怎么停在本目录 `rehearse.md`，要演练时再打开。

## 发布后复查

按 `deploy.sh` 返回的单元结果处理。部署后若后台监控触发回滚，先核对生产当前版本与对应的升级记录，再追加失败标签并通知跟进线程，不能按旧告警回退新的版本。

值班用 `upgrade.sh status` 看当前监控的版本。查某次部署的后台处理结果，读面板机 `/var/lib/pandora-upgrade/results/<部署单元>-monitor`，核对单元、版本和时间。原部署的 `ok` 只表示当时启动通过。监控还在跑或被下一版接替时可能没有单独结果，不能据此报健康。部署结果提示「后台检测没起来」时立即核对定时器和当前版本，交值班处理。

- 退出码 0：马上跑一次 `check.sh`，把结论报给用户，这次升级（部署）就算完；业务是否生效由改动的跟进线程照 verify skill「合进 dev 之后」核验（顺利上线不通知它们，它们每 15 分钟自己查 `panel-status`；升级失败或回滚才照 release skill 第 3 节「通知改动的线程」通知），升级线程不代核。`check.sh` 退出码 2（采集失败）照实报「巡检没采到：<哪几项>」，不写成健康（用户 12-11 定：不再设守护期之后 1 小时的复查）。之后新出现的报错、数据对不上、进程崩溃由探测站的新报错推送叫醒报错分组（下面「每小时报错分组」），面板机的问题由 `healthcheck.sh` 经探测站报给值班（每日 AI 巡检 12-12 取消）。
- 退出码 2：已自动回滚、已冻结。跑 `check.sh` 确认回滚后健康，`notify_user` 报版本、原因（`deploy.sh` 打出的结果），在开发项目开修复（修好后照「冻结与放行」打 `unfreeze/`）。
- 退出码 10：已暂停（疑似外部故障或付款异常），新版留着、已冻结。`deploy.sh judge` 复核；外部的按职责划分记一句、`misjudge` 放行，付款的开修复。
- 退出码 11：冻结中，什么都没动。不打结果标签，等放行证据。
- 退出码 12：停止部署中（dev 上 `.github/auto-release.env` 有 `DEPLOY_PAUSED=1`，release skill「三档暂停」），什么都没动；回滚照做。不打结果标签，删掉那一行后重跑。
- 退出码 3：服务在跑新版，但不健康而回滚要退迁移，或自动回滚退迁移被 Down 守卫拦住。`notify_user` 报原因与影响，在开发项目开修复（代码 → 新版本）；退迁移的手动回滚会丢数据，照下面等本人按钮确认（用户 2026-12-08 定：这种情况不自动退迁移）。

**什么时候自动回滚**：判据只有一套程序，在 `panel/deploy/upgrade.sh` 的 `watch_window`、`signals_once`（头注释列全了；用户 2026-12-12 定，这里不再写文字判据）。部署后由后台独立监测。值班或巡检怀疑新版有问题时跑只读的 `deploy.sh judge`（同一套判据，按升级时存的基线隔一分钟看两次，同一类连续两次才下结论）：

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

**回滚之后自动冻结**：回滚、回滚失败、暂停都在面板机写冻结记录，之后升级或 install 新版本退出码 11、什么都不动；放行要证据（`deploy.sh freeze-clear <版本> fix|revert <提交> | misjudge <理由>`）。结果与冻结经心跳到探测站告警，自动部署结果由 `Panel receipt` 验签登记。格式、放行与中途断电的续做见 RUNBOOK 第 10 章「冻结、暂停与放行」。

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

什么时候升、分几步、出事怎么停，看 release skill 第 4 节「升级节点」。面板机只自动推进已开的轮次和获准的补升。`node-round.sh` 在 `/var/lib/pandora-upgrade/tool/`，只经发版换新。轮次命令用已部署的脚本；运维项目设了 `NODE_PILOT_IDS` 时写进轮次目录的 `pilot-ids`。巡检账号可读 `/var/lib/pandora-node-round/`。`pandora-node-gate.timer` 每分钟取样（`samples/h<小时>.tsv`，留 8 天），按脚本头注释的健康闸判据推进、核对安装结果，异常经心跳叫值班。`healthcheck.sh` 报取样中断时跑 `round-status`，仅明确支持独立发布的脚本可恢复定时器。生产面板机其余操作只读。

`node-upgrade.sh rollback` 经 root 的 SSH 在面板机本机调后台接口（127.0.0.1:9001），用 secret `PROD_ADMIN_EMAIL`、`PROD_ADMIN_PASSWORD` 登录（只走标准输入，用完登出）。一个服务器 id 下可以有几台机器（后台「服务器 → 机器」）：在线升级给每台能升的机器各发一条任务，`prod-upgrade.sh status` 里的「最近一次升级」是几台汇总的；健康闸另判「在线的机器比基线少」。`rollback` 先经通道退回（面板让每台机器自己装回上一次在线升级之前的那一版，限升级后 48 小时，多机服务器一次退全）；脚本逐台核对这次的退回任务（不看服务器上的汇总）。面板一台都没发、或主机器自己被拒（`apply_failed`）或没连着时才登录节点机，那一路只能回退主机器（面板只记了它的地址），多机服务器回退完退出码 3；主机器已经通道退回而别的机器没有（没建上任务或被拒）时直接退出码 3、不再登录（主机器的 `.prev` 这时是刚换下的新版），其余几台照下面「退出码 3」一条交 xiaobai。

**退回一定有目标**（12-12 审查定）：`rollback` 缺省回到主机器最近一次成功的在线升级之前的那一版（`server_instance_upgrades` 的 `from_sha256`，退回任务不算，和面板经通道退回的目标同一个），也可以 `--to <摘要>` 指定（与通道会装的那一版不同时不走通道）；没有目标、或最近一次升级没记升级前的摘要，就退出码 3、什么都不做。只有一台机器的服务器已经是目标并在线就直接算成功（不再发退回），几台机器的照常逐台核对；通道退回后核对主机器摘要等于目标；登录节点机那一路只在节点机上现在的就是目标时什么都不动、`.prev` 的摘要等于目标时才装，否则退出码 3。这样通道退回过一次后（`.prev` 已是换下来的坏版）再退一次，不会把坏版装回去。

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
bash .agents/skills/prod-ops/node-upgrade.sh rollback <服务器 id> [--to <摘要>]  # 回到升级前记下的那一版；先经通道退回（48 小时内、每台机器都行）；退不了再上节点机装回 .prev（RUNBOOK 17.3），口令取 NODE_SSH_PASSWORD
bash .agents/skills/prod-ops/prod-upgrade.sh plan nodes all --paced --retry '<为什么>'  # 只出计划，查明误判且仍是原目标才 apply
bash .agents/skills/prod-ops/node-upgrade.sh round-status                    # 轮次标识、健康闸与推进；只用面板机已部署的脚本
bash .agents/skills/prod-ops/node-upgrade.sh round-resume [--note '不归开发：<现象>'] [<服务器 id>…]  # 复核过暂停（hold）不是版本的错：面板机接着推进
bash .agents/skills/prod-ops/node-upgrade.sh round-stop                      # 只确认面板机已经判坏、记失败的轮次，不接收服务器名单
bash .agents/skills/prod-ops/node-upgrade.sh round-end --expect <版本> <序号> <开轮秒> --why '<原因>'  # 主动结束健康自动轮，保留暂停
bash .agents/skills/prod-ops/node-gate-replay.sh <候选 node-round.sh> <取样目录> # 改健康闸之前：7 天正常数据重放，有误报不上线
```

用户决定不再继续这个版本，且节点放量已暂停时，先用 `round-status` 核实目标，照抄本轮标识给 `round-end`。只收已完成当前步且连续健康的自动轮。退出 8 是目标变化，6 是锁冲突、面板变更或换包异常，3 是安全条件不满足；先查状态，不换命令绕过。显示「主动收轮未完成」时，定时器只取样。核对标识后用原 `round-end` 续做，沿用第一次的原因与实装快照。成功后用 `prod-upgrade.sh status` 核对收轮原因、实装与退回名单、暂停和排除，按 release 第 4 节通知。

`round-status` 显示「自动复查」时不用 `round-resume`，单台真连恢复后面板机自己继续。收到持续异常告警就查原因，同一故障只跟进一次；新增受影响服务器或判坏要重新核对。「收轮等待面板释放升级锁」时不动节点，等面板机下次重查。

退出码：0 正常；1 出错（开轮时这个版本上一轮失败过）；3 要处理（回退没成、多机服务器只回退了主机器、轮次判坏或暂停）；4 登不进后台（登录被限频是 1，过 15 分钟再跑）；7 旧脚本提示取样不足。输出里的地址已换成 `<地址>`、`<IP>`，最后一行是结论。

- **退出码 4（两步验证、人机验证、账号口令不对、被拦）**：停下，在线程里问 xiaobai 怎么给 AI 一个可用的登录方式（比如单开一个不开两步验证的管理员、换一个口令），不要绕过：不在面板机上改库、不关人机验证、不另造登录口子。口令不对时不连着重试（同一账号第 11 次失败起锁 15 分钟，会把人也锁在外面）。
- **点名升级后掉线、在跑的节点少了**：健康闸连续 2 分钟才判（一次抖动不算）。只有一台失联（掉线、没有样本、探测站连不通）而没有程序故障的迹象时只暂停复核（原因多半是线路、机房，12-12 审查）；两台以上一起失联、或人在线而在跑的节点、在线的机器比基线少，才判坏。判坏照下面值班的做法 `round-stop`（它对判坏的那台跑 `rollback`）。`rollback` 退出码 3（没有 `NODE_SSH_PASSWORD`、SSH 连不上、没有 `.prev`）就交给 xiaobai：经 Komari 或重跑接入命令（RUNBOOK 17.3），不在线程里临时拼命令。
- **面板机自动定向退回、待恢复清单**（12-12 审查）：判坏里有程序故障迹象的（人在线而在跑的节点、在线的机器比基线少）面板机当场经通道退回，不等值班；`round-stop` 处理过的也交给面板机复核（round-stop 跳过面板机已在退的）。没回到目标（与 `rollback` 同一个目标）就每 10 分钟再发一次，至多 3 次；回到后核四项：摘要是目标、心跳在线、在跑的节点不少于基线、升前探测站连通过的节点真连都通，都过就移出。退不了（`nothing_to_revert`、`no_revert_support`、读不出目标）、退 3 次不成、回到了 15 分钟还核不过的记「交值班」：心跳带 `gate=bad`，问题以「节点退回没恢复」开头，`prod-upgrade.sh status` 列在「待恢复清单」下并以 3 结束。值班照上一条 `rollback` 那几台（退出码 3 交 xiaobai）；退好后面板机照样核四项，过了自己移出；读不出目标、机器重装等查明不用再退的，`prod-upgrade.sh revert-clear <名字> --why '<原因>'` 移出。清单不空时面板机不开新的一轮，节点计划列为阻塞。
- 健康闸判坏、或 5 分钟没跑时，`healthcheck.sh` 的心跳带 `gate=bad`（`gate_server` 只带前 5 个服务器 id，全部名单看 `round-status`）。值班线程判坏跑 `round-stop`，没跑就查 `round-status`。退不回去（退出码 3）照上一条交 xiaobai。停轮后照最新 origin/dev 的 release 第 4 节接手节点验收。
- 暂停时心跳带 `gate=hold`：值班复核，不是版本的错跑 `round-resume`，是就 `round-stop`。问题以「推进暂停」开头的是面板机推进时出的岔子（没下发、没升成、等不到结局、连不上套接字），`gate_server` 是那几台：没升成的照退出码 2、3 那两条处理那几台，查明与节点新版无关就 `round-resume`（这一步不再等那几台，它们照样由健康闸判硬故障），是版本的错就 `round-stop`。推进暂停在「没升成」上、没有一台跑着这一版，又有序号更新的节点端在 pending-dist 等着时，面板机自己判「被取代」：记这个序号失败、收轮、换上新候选包，等单独的节点发布计划。健康闸自己暂停或判坏的不走这一条。
- 面板机上有冻结（`/var/lib/pandora-upgrade/freeze`，面板自动回滚后写，`prod-upgrade.sh status` 列出「冻结：」）时节点不开轮、不开新的一步，已发出去的照等结局、照判、照退回，解冻后下一分钟接着走。问题里写着「面板的变更还没完，先只暂停、不退回」的是面板部署时碰上的硬故障：先等面板的变更完（`round-status` 不再打出「变更标记：panel」一行），那时还坏着健康闸自己会判坏、照判坏处理；已经好了、查明与节点新版无关就 `round-resume`。
- 探测站推「节点轮次收轮」（`round` 告警，心跳的 `round=<版本>`，每个版本一次）：面板机自己升完、收了轮，没有线程在等。值班线程照 release skill 第 4 节「通知改动的线程」做（读 origin/dev 上的 skill），先 `notify_user`。
- 判暂停是不是误判：把面板机的取样拉到 orb（`ssh prod-ro 'tar -C /var/lib/pandora-node-round -cf - samples' | tar -C .amp/in/orb-backup/gate-samples -xf -`，含生产的服务器 id 与用户数，只放 orb-backup），看那几台与对照组的数。重试照 release 第 4 节。
- **改健康闸先重放**（xiaobai 12-10 定）：改 `node-round.sh` 的判据、门槛或取样，合进 `dev` 之前照上一条拉 7 天取样，`node-gate-replay.sh <改过的 node-round.sh> <取样目录>`：退出码 1（正常数据上有暂停或判坏）不上线；2 是样本不到 7 天，结论只作参考，攒够后补跑一次。在开发项目也能做（巡检账号读得到）。
- **职责划分**（xiaobai 12-12 定，根 AGENTS.md「常驻任务与自动化 › 职责划分」）：安全的暂停与必要的退回照做；复核查明是机器或线路的问题（对照组一起掉、单台断网或停机、后台填错的配置）的，不交开发、不通知 xiaobai，只 `round-resume --note '不归开发：<现象>'` 记进这一轮（收轮时进面板机的 `history.tsv`，`prod-upgrade.sh status` 看得到）；有证据指向新版本（新版让节点起不来、反复崩溃、连接质量下降，对照组没事）的才 `round-stop` 并在开发项目开修复线程。

**`pandora-geoip.service` failed**（DB-IP 库装不上）不回滚、不在面板机上手工下载：`journalctl -u pandora-geoip.service -n 50 --no-pager` 看原因。404 是钉的月份被 DB-IP 下架了（只留两个月），已装的库照用，报告用户、出一个换了钉的版本；网络失败第二天自动重试；摘要不一致会另推告警，报告用户、交开发核实上游文件。见 RUNBOOK 第 20 章。

## 定时巡检

**程序先盯，两条轮询日程兜底**（xiaobai 2026-12-19 定，仿 Amp 的轮询日程，取代 12-12 的「不设每天的 AI 巡检」。起因：12-13 到 12-19 持有 webhook 和日程的宿主线程被归档，告警入口、报错分组和日程一起停了，没有一环报出来）。兜底是下面的「巡检兜底」和「每小时报错分组」两条日程，挂在开发定时任务宿主上（根 AGENTS.md「常驻任务与自动化」第 1 条），每次运行开新线程；日程的提示只写「照这一节做」，日程没了照这里重建。日常监控仍由程序做，各有去处：面板机宕机、服务、readyz、磁盘、Redis、数据库、备份（含上次失败）、证书由 `healthcheck.sh` 每 10 分钟查、经探测站报值班；页面、证书、订阅由探测站从外面查；新报错、程序算错的数据巡检违例、serve 与 worker 非正常退出由下面的报错分组开修复线程；单台节点掉线、线路不通只上探测站状态页；版本、库体积、迁移号这类普通信息按需查。

人要巡检时照「连上」「看」两节以巡检账号跑：`connect.sh ro`，再经别名 prod-ro 跑 `check.sh`，不加载 root 的钥匙。`connect.sh ro` 连不上（钥匙被撤销、secret 配错或没进环境）时报告「巡检没有执行：巡检账号连不上：<connect.sh 的报错>」就停，**不退回 root**：root 只给人在场的升级与修复。报告写哪条告警、关键数字、对应 RUNBOOK 章节，并按根 AGENTS.md「职责划分」标出归谁：程序的问题给建议（修代码），机器、线路、后台配置、外部服务的问题只写一句「不归开发：<现象>」，不当作要开发决定的事。

### 巡检兜底（xiaobai 2026-12-19 定）

开发定时任务宿主上的「巡检兜底」日程每 30 分钟开一个新线程（Sonnet 5.5）照这一节做。它只接告警链漏掉的：只读、只通知，不开修复线程、不改配置、不动生产。新报错归下面的报错分组，这里不管。

1. 查生产：照上面「连上」「看」两节，`connect.sh ro` 后经 prod-ro 跑 `check.sh`（不带参数）。退出码 0 或 3（只差样本）是正常。退出码 1 时「结论」一节列出的每条异常各算一个问题，退出码 2 时每条采集失败各算一个问题。`connect.sh ro` 连不上算一个问题（文案「巡检账号连不上」），**不退回 root**。
2. 查常驻线程：对根 AGENTS.md「常驻任务与自动化」第 1 条列的三个常驻线程各调一次 get_thread_status，`archived` 是 true 的算一个问题（文案「常驻线程被归档：<线程标题>」），`pinned` 是 false 的也算一个（文案「常驻线程没钉住：<线程标题>」）。
3. 没有问题：回一句「生产正常」，照「常驻任务与自动化」第 4 条归档本次运行。归档会结束这次运行，之后写的文字留不下来（12-19 头两次归档的运行都没留下结论）：先把这一句写出来，再调 update_thread 归档。北京时间用 `TZ=Asia/Shanghai date '+%m-%d %H:%M'` 取，不心算。
4. 去重：每个问题算一个标签 `patrol-<12 位>`，12 位是文案去掉括号里的内容和数字后的 sha1 开头：`printf '%s' '<文案>' | sed -E 's/（[^）]*）|\([^)]*\)|[0-9]+//g' | sha1sum | cut -c1-12`。用 find_thread 查 `label:<标签> after:1d`，查到就是 24 小时内报过，跳过。
5. 通知：先打开根 AGENTS.md「职责划分」那张表和 `panel/deploy/RUNBOOK.md`「巡检告警索引」，给每个没报过的问题定下归谁、对应哪一章。本次运行的回复里每个问题写告警原文、关键数字、RUNBOOK 章节和归谁。再把它们合成一条 notify_user（参数是 `title`、`body`，`body` 最多 300 字）：每个问题一句现象加归谁，细节不进通知；常驻线程被归档或没钉住的附线程链接，请 xiaobai 恢复或钉住。然后用 update_thread 给本次运行加上这些标签（`labels: {add: ['patrol-…']}`），停着不归档。问题全部被去重跳过时回一句「问题都已报过」，再归档本次运行（先写这一句再归档，同第 3 步）。

### 每小时报错分组（xiaobai 12-10 定，仿 Amp「每小时把新报错分组，每组一个线程，已处理的不再报」）

新冒出或变多的报错不攒清单，每类开一个线程去修。每次运行是开发项目 `xiaobai/pandora` 里开发定时任务宿主（T-01a25e3b，原报错分组宿主，根 AGENTS.md「常驻任务与自动化」第 1 条）下面的一个新线程（全天都跑：开修复线程属于夜里允许的「准备修复」）。只开归开发的线程，判据是根 AGENTS.md「职责划分」。有两条路叫起一次运行，做法都是本节第 1 到 4 步，说明只写在这里一份：

- **有新报错才叫醒**：面板机的 `healthcheck.sh` 每 10 分钟跑一次装着的 `panel/deploy/error-groups.sh`，把列出的标签（只有 `err-<12 位>`，不带日志内容）放进给探测站的心跳 `errs`；探测站（`tools/watch`）见到 24 小时内没报过的标签，经值班 webhook 推一条 `errors` 告警（两次至少隔 30 分钟，其间的攒到下一次），值班插件 `prod-oncall` 不开值班线程，直接在开发定时任务宿主下开一次运行（Sonnet 5.5），运行照本节做。
- **每小时轮询**（xiaobai 2026-12-19 定，取代每天北京 09:37、21:37 两次的兜底）：宿主上的「每小时报错分组」日程每小时跑一次同样的流程，接住心跳、探测站或插件哪一环断了时漏掉的。日程的运行跑脚本时带 `PANDORA_WINDOW_HOURS=2`（`ssh prod-ro 'PANDORA_WINDOW_HOURS=2 bash -s' < panel/deploy/error-groups.sh`）：「最近」放宽到 2 小时，漏跑一次也看得到，和已报过的重叠照标签去重。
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
   - 其余类看是不是**修过又复发**（xiaobai 12-11 定：修复线程干完不归档，有线程不等于还在修，复发不能被静默跳过）。线程的修复还没上生产（还在修、在等发版）就跳过。线程判过「不是代码问题」、没有修复提交的，一般跳过，但有新证据时叫它重判一次（xiaobai 12-12 定：判一次不能管一辈子）：它判定已满 7 天、其间生产换过版本（`prod/`、`prod-guard/` 标签比判定时间新；12-19 改：一天上线好几版以后，只凭换了版本就重判，会让同一类每天重判一次），或这一类最近 1 小时条数到了判定时的 3 倍以上，就照下面复发的发法（同一个每天一次的标签）发一句「<归类键> 在你判定不是代码问题之后<换了版本 / 多到 N 条>，按新证据重判一次」。修复已在生产、而这类报错在上线之后仍有新行，就是复发：
     - 判已在生产：`git fetch -q --tags origin dev` 后 `git log origin/dev --format=%H --grep='Amp-Thread-ID: .*<线程 ID>'` 列出它的提交，取最新一条 `F`；`git tag --contains F -l 'v*' --sort=creatordate` 里第一个带 `prod-guard/<版本>` 或 `prod/<版本>` 标签的版本就是含修复的生产版本，上线时间取那个结果标签的时间（`git for-each-ref --format='%(taggerdate:iso8601)' refs/tags/prod-guard/<版本>`，没有就用 `prod/`）。标签判不出来时，线程里收到过升级线程发的「已在生产」消息（read_thread 问它）也算，上线时间取那条消息的时间。之后那一版打了 `prod-failed/`、被回滚的不算已在生产。
     - 判上线后仍有新行：上线超过 1 小时，`error-groups.sh` 列出的这一行本身就是上线后的；不到 1 小时，用只读账号 grep `serve.log`、`worker.log` 里含消息片段、时间晚于上线时间的行，一条都没有就跳过。
     - 复发就用 send_thread_message 给那个线程发一句，不开新线程：「<归类键> 在你的修复上生产（<版本>，<上线时间>）之后又出现了 <条数> 次，接着照仓库规矩修，再跟到生产确认」，附上线后的条数与两三行去敏的原始日志（去敏同第 3 步）。不让它回报本次运行。
     - 同一线程同一类每天（北京时间）最多发一次：发之前 find_thread 查 `label:recur-<12 位>-<北京日期 YYYYMMDD>`，查到就跳过；发完给那个线程加上这个标签（update_thread）。
     - send_thread_message 报线程已归档或找不到时，照第 3 步开新修复线程（`labels` 填这一类的 `err-` 标签和当天的 `recur-` 标签两个，当天不再发第二次），提示里写明是复发或重判，附旧线程链接、含修复的版本与上线后的条数。
3. 开线程：剩下的类按最近 1 小时条数从多到少，每次最多 3 类，各用 create_thread 在开发项目开一个修复线程（不指定模型），`labels` 填那个标签。提示里写：归类键、条数（最近 1 小时、前 24 小时）、前端的浏览器分布与页面，再附两三行这一类的原始日志（只读账号 grep `serve.log`、`worker.log` 里含消息片段的行），去掉主机地址、IP、邮箱、令牌、订阅地址再贴。要它照仓库规矩做：先复现，修好，补一条修前会红的回归测试，按 verify skill 合进 `dev`，再照「合进 dev 之后」跟到生产确认这一类报错没了；查下来不归开发（根 AGENTS.md「职责划分」：浏览器插件、用户网络、上游或支付渠道自己故障、机器与线路、后台填错的配置）就写清证据、不改代码、不改配置、停下（不归档、不收起，根 AGENTS.md「常驻任务与自动化」第 4 条）。「数据巡检」类的提示里另说清：这是库里的钱、订单或订阅对不上，先照 data-repair skill 只读确认真假、找出是哪段代码算错，修代码照上面走；要改生产数据的只给出 data-repair 的修法，等 xiaobai 同意（仓库红线），不自己动。「节点配置」「版本异常」类的提示里另说清：面板校验通过的配置节点端装不上，要么面板该拒绝而没拒、要么节点端处理不了合法配置，都归开发；先用只读账号看后台节点页的原因与那几台的节点端版本，「版本异常」再比升级前后与没升级的服务器，查明是那几台机器自己断网、停机（换版本前就不稳、对照组也掉）就照「职责划分」记一句停下。「业务停转」类的提示里另说清：先看是哪项读数（后台仪表盘系统状态），worker 停了、定时任务没跑、只有程序能解释的成交或拉取骤降归开发，支付渠道或上游自己故障不归。「节点端非正常退出」（服务端报错里 code 是 panic、killed、exit_error 的那一行）的提示里另说清：这是节点端程序崩溃或起不来，detail 里有 panic 行与出事的函数、agent_version 是版本，按栈修 pdnd；killed 而没有栈的先看是不是内存一路涨（程序泄漏归开发，机器被别的进程吃光内存不归）。「进程」类的提示里另说清：用只读账号 `journalctl -u <单元> --since '-2h' --no-pager` 找退出前的 panic 栈或 OOM 记录，按栈修；被杀而没有栈的先查是不是内存一路涨（程序泄漏归开发，机器上别的进程吃光内存不归）。「碰壁」类的提示里另说清：这不是报错，是用户落到了走不下去的提示（或接口拒绝了），要它先判断是前端或服务端判错了（12-10 续费页：能续的订阅被判成不能续，`49fbc72`），还是用户本来就该看到这条提示（链接过期、单子超时）；是判错就照上面修，正常就写清依据、停下。不要它回报定时任务的线程。「工单」行不直接开线程：先照上面「看工单」用 `ticket.sh show <工单号>` 读（看图用 `image`），像系统 bug（页面报错、按钮点了没反应、该能做的被拦、付了钱没到账、扣多了、链接或节点全部不通而不是个别网络）才照上面开修复线程，提示里写工单号、问题现象与相关的订单号、订阅 id，不抄邮箱和整段正文；使用问题、个人网络、要人处理的（退款、换套餐、催单、催回复，是客服的事）不开线程，也不进报告，只在末尾写一句「另有 N 张工单不是系统问题」。不回复、不关工单。
4. 报告：列开了哪几个线程（链接与一句话的类），超过 3 类时其余的写条数与类别，下一次运行还在就会再排；给哪几个线程发了复发消息（链接、类与上线后的条数；复发消息不占 3 类的名额）。开了线程或发了复发消息时用 notify_user 发一句。报告写完就照根 AGENTS.md「常驻任务与自动化」第 4 条收尾：只有什么事都没有（「没有新报错」，或列出的类都已有线程、被去重跳过，没开修复线程、没发复发消息；不是系统问题的工单不算事）时用 `update_thread(archived: true, keep_child_threads: true)` 归档本次运行（归档会结束这次运行，那一行结论要在调归档之前写出来）；开了修复线程、发了复发消息、执行失败或有要人处理的就停着，不归档。不 snooze 定时任务宿主。

`error-groups.sh` 只读，日志里的数字归成 N 再归类；修好的类要发版后才从日志里消失，在那之前靠标签不重复开。

#### 用户碰壁（xiaobai 12-10 同意：没崩、没报错、用户却走不下去的 bug 也要自己冒出来）

12-10 的续费页 bug：原价格档下架、或从旧面板迁来的订阅，被前端判成不能续，用户只看到「这一份现在不能这样操作」；服务端全是 200、前端没崩，报错分组看不见，靠用户提工单才发现。所以 `error-groups.sh` 另看两种「碰壁」，与报错一起出行、一起去重开线程：

- **前端提示**：用户端走不下去的提示页（确认页的 `sub_gone` / `plan_gone`、付款页「这单已经不能付了」、完成页「这单没有付成」、「这一份现在不能换套餐」等）显示时报一行 `用户碰壁`（`POST v1/client-errors`，`source=notice`，代号如 `checkout.sub_gone.renew`；同一标签页同一代号只报一次）。放在哪些页面见 `.agents/rules/screens-customer.md`。
- **业务拒绝**：访问日志里 `/v1/` 接口回 400、403、409、422 的，按方法、路由、状态与错误码（访问行的 `code`，4xx 才带）归类。401、404、429 与订阅路径是常态，不看；带运维令牌的请求（访问行 `"ops":true`，如升级脚本每分钟一次的空体登录探测）是我们自己的，也不看，`check.sh` 的接口统计同样不算。

量小（12-03～12-10 的生产日志里业务拒绝一天十条上下），所以按天看：最近 24 小时与再往前 6 天比，最近 1 小时至少要有 1 条。新 = 前 6 天没有，最近 24 小时前端提示至少 2 条、业务拒绝至少 3 条；变多 = 最近 24 小时前端提示至少 5 条、业务拒绝至少 8 条，且不少于前 6 天每天平均的 3 倍（每天平均按基线里实际有记录的天数算；一天记录都没有，比如刚上线头一天，这一种不判）。用 12-04～12-10 的生产访问日志逐小时重放，基线满了以后业务拒绝一次都没列；门槛 5 时列过一次注册页的 422。

误报的代价有上限：每类开一个线程，线程判「正常」后标签挡住 7 天。漏报的情形：只有一个人、一个标签页碰到的新提示（只 1 条）不列，要等第二个人。

## 报告的格式

先结论（健康 / 有 N 条告警 / 已回滚），再列告警与证据（数字、时间、日志消息计数），最后写需要用户决定的事。不贴主机地址、IP、邮箱、令牌。
