---
name: prod-ops
description: pandora 生产巡检、升级与回滚。开发和运维项目都能只读查版本、服务、报错、节点、迁移和备份。只有运维项目 xiaobai/pandora-ops 能按计划升级、续做或回滚；升级时做本地加密备份和两次启动检查，之后由巡检和值班跟进。也用于查节点收敛、停发排查与放行、开关自动升级、单台升级与退回。用户说「看看生产」「线上怎么样」「巡检」「发布到生产」「升级面板」「升级节点」「哪些节点还没升」「这几台先升」「节点停发了」「关掉节点自动升级」「继续上次的升级」「回滚」「线上报错」「节点掉了」「备份成功了吗」时使用。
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
- **升级生产不事先问**：哪些要本人按钮、哪些程序直接拒绝只看 release skill「谁确认」（唯一的一份）。升完、回滚了、交运维与复查有告警时用 `notify_user` 通知用户。
- **面板不分白天夜里**（xiaobai 2026-12-18 定，取代 12-08「夜里只许回滚」与 12-11「夜里只升回滚只换程序的版本」）：通过检查就出包、交升级、升级，走 install、带不在事务里的迁移、回滚要退迁移的夜里也照常走；`deploy.sh` 不再有夜里的退出码 6。节点也没有时间窗口（xiaobai 12-19 定），什么钟点都发。夜里顺利上线不 `notify_user`（`release.sh quiet`），回滚、交运维、复查告警、开了修复照发。
- **三档照根 AGENTS.md「什么时候问用户」**：等本人按钮的只有手动的要退迁移的回滚（或恢复旧备份）、改库里数据（走 data-repair skill）、永久删生产配置、删远端标签或 Release、改凭据与权限边界，运维项目里由 prod-guard 弹框、每条都点，他不在就 notify_user 后留着等，不靠对话里的同意。手改面板机也弹框，但可以整条线程放行一次（上面一条）。绕过健康闸、强升异常机器、跳过备份或迁移对账、不带计划直接 `deploy.sh upgrade` 被 prod-guard 直接拒绝，没有按钮。
  其余直接做、做完报：升级脚本自己的自动回滚（已就绪后不自动退迁移）、下面「什么时候自动回滚」列的情况、按已定流程的升级与只换程序的回滚、在面板机上跑演练（临时库，不碰线上数据）。
- **万一必须手动救火**（脚本救不回来、用户在线并同意）：每条改动命令记进运维记录（Amp artifact「生产运维记录」，在 T-01a22be3-74b7-71e6-9e3e-002f0af62f23 线程里，不进公开仓库；写时间、命令、原因、怎么撤销，不写主机地址与密钥），事后把它补成代码（脚本或修复），走正常发布。
- **仓库公开**：主机地址、域名、后台前缀、密钥、用户数据不进仓库、提交、PR、artifact，也不贴进回复里的长段日志（贴之前删掉 IP、邮箱、令牌）。
- 口令只经 stdin 或环境变量；不 `cat` `/etc/pandora/secrets.env`、`deploy.env`，要看有哪些键用 `grep -o '^[A-Z_]*='`。
- **文档里连生产的命令都是示例**（本 skill、RUNBOOK 等，用户 12-01 定）：代码块第一行是 `exit 1  # 示例，勿执行：…`，整块被当成脚本跑时在第一行就退出。照着用时只把要跑的那一条单独拿出来、替换 `<…>` 占位符；不整块复制，不用 shell 的 heredoc（`cat <<EOF`、`python3 - <<'EOF'`）包着说明文本跑或改（12-01 事故：说明里的 `EOF` 截断了外层 heredoc，后面的命令在 orb 里照跑了，停了线上服务）。改带 heredoc 的说明只用文件编辑工具。RUNBOOK 里给已登录面板机的人看的本机命令，会改状态的块同样带头（SQL 块是 `\quit  -- 示例，勿执行：…`），只读的不带。守卫：`.github/scripts/docs-check.sh` 第 5 项。

## 在哪个项目里做

只读和写分开放（用户 2026-12-10 定，仿 Amp 团队「生产只读给 agent，改东西走代码」）：

- **只读在两个项目都能做。** 巡检账号的连接凭据（`PROD_SSH_HOST`、`PROD_RO_SSH_KEY` 等，见下面「连上」）在开发项目 `xiaobai/pandora` 和运维项目 `xiaobai/pandora-ops` 里都有。`connect.sh ro`、`check.sh`、`journalctl`、读日志、`error-groups.sh`，开发线程自己做：修了东西的线程上线后自己看生产（verify skill「合进 dev 之后」），每小时的报错分组也在开发项目里跑。
- **写只在运维项目。** root 的钥匙、`PROD_ADMIN_*`、`NODE_SSH_PASSWORD`、Komari 只在运维项目（同一个仓库，基准分支 `main`，只有 xiaobai 能看到）。本 skill 的发布、回滚、演练、节点收敛的设置与放行、单台退回、要 root 才读得到的库列，release skill 第 3 节「升级生产并复查」，节点重装，都在运维项目的线程里做：人工升级线程、告警开的一次性值班线程。开发项目里跑不带参数的 `connect.sh` 会报「没有 PROD_ROOT_SSH_KEY」。
- 面板自动交接由面板机按签名认领拉取，不开升级线程。人工发起、关闭自动发版后的升级和 `stuck`、`unclaimed` 异常接手照 release skill 第 3 节做。
- 值班告警独立于发布。探测站经值班 webhook 通知 `prod-oncall`，需要运维处理的每条告警开一个一次性值班线程，处理完停下，不归档（根 AGENTS.md「常驻任务与自动化」第 4 条）。单台节点连不通的 `node` 告警、只有恢复的告警不开线程，只上状态页（节点本身的配置、线路、停机不归这里管）。
- 开发线程要碰生产的写操作（比如看到要回滚）时，不在开发项目里想办法：用 create_thread 在运维项目里开一个一次性线程（`project` 填 `xiaobai/pandora-ops`），写明现象与对应的判据（回滚照本 skill「什么时候自动回滚」）、要做什么、回报到哪个线程，由它决定、执行、回告，做完停下（不归档）；要本人确认的那三类由运维线程里的按钮确认，交代里写清要做什么、为什么。
- 生产后台里管理员点的事（调排序、改价、建券、群发、改设置）照 prod-admin skill 在运维线程里做，不手点、不另写脚本。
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
| `PROD_TEST_ACCOUNT_EMAIL` | 普通环境变量：生产上一个 active 的普通用户（不是管理员）的邮箱，xiaobai 在运维项目设置里配；发布开关上线后加进名单自己先试（prod-admin 配方 9） |
| `NODE_SSH_PASSWORD` | 节点机通用的 root SSH 口令（大部分节点机可用） |
| `KOMARI_URL`、`KOMARI_ADMIN_PASSWORD` | Komari 探针的地址与管理员口令（用户名是普通环境变量 `KOMARI_ADMIN_USER`）；经 `/api/login` 登录后，`/api/admin/task/exec` 能以 root 在节点机上执行命令，用于没有 SSH 口令的机器 |

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
bash .agents/skills/prod-ops/connect.sh ro  # 巡检：只载 pandora-ro 的钥匙，之后 ssh prod-ro '…'
bash .agents/skills/prod-ops/connect.sh     # 升级、回滚、修复：root，之后 ssh prod '…'（可重复跑；私钥只进本机 ssh-agent）
```

新加或改了 secret 后先 `amp orb restart-processes`，环境变量才更新。连不上就照 connect.sh 的报错说给用户，不自己猜地址。

`pandora-ro`（`install.sh` 建，没有 sudo、没有可用口令，家目录与 `authorized_keys` 归 root）能做的：`systemctl show/status/--failed`、`journalctl`（systemd-journal 组）、读 `/var/log/pandora` 下的日志（ACL）、列备份目录（文件本身读不了）、`curl` 本机 readyz、`df`，以及以同名库角色经本机套接字读 `check.sh` 用到的几列（servers、nodes、integrity_checks、goose_db_version 的部分列，只读），下面「看工单」用到的工单、图片与账号、订阅、订单的几列，和 `fleet-jobs.sh` 用到的节点升级几列（每台机器的版本与心跳、升级任务的状态与原因码、收敛的设置；机器地址、主机名、任务详情、暂不升的原因不给）。读不了 `/etc/pandora`、密钥与备份内容，改不了 `/opt/pandora`，起停不了服务，写不了库，`pre-upgrade/` 里的升级前备份数它看不到（`check.sh` 写「?」）。它的公钥由 `deploy.sh ro-key` 从 `PROD_RO_SSH_KEY` 推出来装上（带 `restrict`：不给转发、pty），换钥时改 secret、`amp orb restart-processes` 后重跑。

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

## 升级入口（面板）

面板升级从 `prod-upgrade.sh` 一个入口走（xiaobai 12-12 定）：用户的话照下表换成命令，**先出计划，再 apply**，不等用户同意（12-12 定：日常升级零人工确认）。计划写明目标版本、范围、风险、阻塞原因与之后会怎样，并锁定 Release 包的 SHA256SUMS 摘要与标签提交。apply 前在 orb 里核一次，面板机上的 `upgrade.sh` 持锁后再核生产版本与包内 SHA256SUMS，变了就退出码 8、什么都不动，重新出计划再 apply，不沿用旧计划换版。节点不经这里升，见下面「节点在线升级」。

| 用户说 | 跑 |
|---|---|
| 现在生产是什么版本，哪些节点还没升？ | `prod-upgrade.sh status`（只读，要 root：面板版本、节点收敛的结论与目标、没到目标的逐台原因） |
| 面板升到最新版 | `prod-upgrade.sh plan panel latest` |
| 继续上次没完成的升级 | `prod-upgrade.sh resume`（面板部署还在跑就跟到结束） |
| 节点先别升、这几台先升、某台退回 | 照「节点在线升级」 |

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
bash .agents/skills/prod-ops/prod-upgrade.sh status
bash .agents/skills/prod-ops/prod-upgrade.sh plan panel latest
bash .agents/skills/prod-ops/prod-upgrade.sh apply <计划号>
```

- 计划号两小时内有效、只能 apply 一次；忙（4）什么都没动，同一个计划号可以再 apply。apply 的退出码同 `deploy.sh`（下面「发布」）。
- 退出码：0 正常，1 出错（`status` 读不出节点收敛也是 1，面板那一半照样打出来），2、3、4 照 `deploy.sh`，`status` 的 3 是节点收敛停发了，8 计划锁定的变了，9 计划有阻塞（没出计划号），64 用法。

## 发布

前提：要发的版本已在 `main` 上打了标签、Release 工作流绿、包已传到 GitHub Release（release skill）；不事先问（release skill「谁确认」）。

`deploy.sh` 传到面板机的是本地检出里的 `upgrade.sh` 与 `get.sh`，运维 orb 的检出可能落后，也可能停在刚 `ship`、Release 还没建成的提交。检出按下面切（`git fetch -q origin --tags && git checkout -q --detach <标签>`，`gh release view <标签>` 能看到附件才算建成），不跟 `origin/main`：

- `upgrade`、`install`（只经 `prod-upgrade.sh`，上面「升级入口」）：切到这次要装的版本。出计划和 apply 都要求检出 HEAD 就是这个标签提交，不是就拒绝：计划记下的控制接口版本（`API=`）取自检出，只有停在标签上才和要装的这一版对得上（12-12 定，不放宽成「含标签即可」）。`deploy.sh` 自己另有兜底：每次从 origin 现取这个标签到 `refs/pandora-deploy/<版本>`（本地同名标签指向别处、或取不到就退 1），本检出不含它就在 `/tmp/pandora-deploy-<版本>` 的 worktree 里切到标签、用那里的 `deploy.sh` 重跑，传上去的脚本不会比要装的版本旧。`deploy.sh` 与面板机的 `upgrade.sh` 之间还核控制接口版本（`CONTROL_API`），对不上「结论：计划变了」、退 8、什么都不动，重新出计划（`.agents/rules/deploy-scripts-upgrade.md`「统一入口锁定的计划」）。
- `rollback`：切到生产现在装着的版本（`deploy.sh status` 打出的程序版本）。
- `status`、还不知道生产版本时：切到最新一个已发布的 Release（`gh release view --json tagName -q .tagName`）。

`deploy.sh` 等指定升级单元的最终结果。启动检查通过后立即返回，后续巡检和业务核验不挡下一版。

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
bash .agents/skills/prod-ops/deploy.sh status          # 先看现状：程序、迁移版本、安装记录、快照（能不能 rollback）
bash .agents/skills/prod-ops/deploy.sh wait <单元名>   # 断线后续接原单元
```

**升级期间别的事照常做。** 生产变更锁只挡另一次面板 upgrade、rollback、install。只读巡检、开修复线程、合 `dev`、跑 CI 照常。新版本等在途版本有结果再出包（release skill「一次只有一版在路上」）。

`upgrade` 提示「请走 install」时，按「升级入口」重新出计划，选了 install 才 apply。计划按版本差异判断，机器还会检查安装记录。计划仍选 upgrade 就停下，用 `deploy.sh status` 核对安装记录和版本差异，不绕过计划升级。

`install` 同样经 systemd-run 跑：下载核对 → 迁移线 → 下载核对现在装着的那一版的包（出事回滚用，拿不到就不装）→ 加密备份 → 这一版发布包自己的 `install.sh`（`PANDORA_ASSUME_YES=1`）→ 90 秒内就绪 → 两次启动检查。失败时同下面的回滚规则。细节与为什么见 RUNBOOK 第 21 章。

`deploy.sh` 把本仓库的 `panel/deploy/upgrade.sh` 与 `get.sh` 传到面板机 `/var/lib/pandora-upgrade/tool/`，以 systemd 临时单元跑（SSH 断了照样跑完），跟着日志到结束。往这个目录传脚本只经 `deploy.sh` 用的 `push-tool.sh`，别的线程、别的命令不往这里传（不用 `scp`、不手拼命令，12-12 一个停在 dev 的检出跑只读命令顺手把没发版的脚本推上了生产）：面板机上每个文件旁记着传它的检出的提交（`<名>.src`），本检出 HEAD 比它旧、内容又不同时拒绝、什么都不传，退出码 1，先把检出更新到最新的 `origin/main` 再跑（12-10 一个旧检出传上去的旧脚本不认定时器调的子命令，跑了 19 分钟的旧逻辑）。`upgrade.sh` 的顺序：

1. 预检：root、install.sh 的布局、升级前健康、变更锁。已经不健康就先排查，不强升。
2. `get.sh` 只下载并核对发布包（`PANDORA_GET_DOWNLOAD_ONLY=1`），核 SHA256SUMS。
3. **迁移线**：库里执行过的每个迁移新程序都要认识，新程序的最高号不低于库。对不上就拒绝、什么都不动（多半是生产在跑另一条代码线，交用户定）。
4. 快照（程序、pdnd-dist、deploy 脚本、release.env、迁移版本）→ 本地加密备份（`backup-postgres.sh --local-only`），失败就停、不换程序。异地备份按原定时任务执行。
5. 停服务 → 换程序与 pdnd-dist、更新已有的 deploy 脚本 → `migrate up`（属主角色）→ `bootstrap.sh grants` → 起服务 → 90 秒内两个 readyz 200 → 两次启动检查。
6. 就绪前失败按快照回滚。新版就绪后可能已有写入，只允许无损自动回滚，需要退迁移时交运维。

**迁移对账**：`upgrade`、要退迁移的 `rollback`、`install` 在改任何东西之前用 `pandora migrate verify` 按库里的账表核已执行的迁移（goose 只记号）。拒绝时输出逐行列出 goose 行（版本、id、执行时间），结论是 `verify-result: mismatch` 或 `needs-confirmation <V>`，都指向 RUNBOOK 第 23 章：`mismatch`（同号不同内容、库里有这一版没有的号）交用户与维护者定，不设任何变量；`needs-confirmation`（没有账）的按第 23 章只读核对、把结果报告用户，同样不设变量：带 `PANDORA_MIGRATIONS_VERIFIED` 的命令 prod-guard 直接拒绝（根 AGENTS.md「什么时候问用户」第二档），不向用户要同意。

`upgrade` 只动面板自己的程序与脚本，不碰系统包、PostgreSQL / Redis / nginx 配置、systemd 单元、防火墙；这些变了要走 install。快照留最近 3 个，历史在 `/var/lib/pandora-upgrade/history`。

### 面板机上的拉取脚本与定时器

自动交接靠面板机上的 `pandora-panel-pull.timer`：上一次跑完 15 秒后再跑 `run.sh` 看有没有新的签名认领（空转一次约 1 秒）。`/var/lib/pandora-panel-pull/` 里的 `run.sh`、包装脚本和两个单元是装的时候从仓库拷过去的，**不随发版更新**。改了 `.agents/skills/prod-ops/panel-pull/` 下的 `run.sh`、`local.sh`、`install.sh` 或单元，等改动随 Release 上了 `main`，在运维项目跑一次（root，算手改面板机，弹框照上面「红线」）：

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条
bash .agents/skills/prod-ops/panel-pull/push.sh
```

它只传 `origin/main` 那个提交里的那一份（从 git 对象取，不读工作树；`origin` 不是本仓库、检出和它不一样都拒绝），在面板机上跑 `install.sh update`：等正在跑的拉取或升级结束，逐个文件原子替换，启用着就重启定时器；验签公钥、事件记录、启用状态不动。不用 `scp` 手传。巡检账号能看装上的日期（`ssh prod-ro 'stat -c "%y %n" /var/lib/pandora-panel-pull/run.sh /etc/systemd/system/pandora-panel-pull.timer'`），比仓库里这几份最后一次改动早就是该推了。

### 升级前在临时库里演练

`install` 前（尤其是没有安装记录的旧装法）可以先用 `rehearse.sh` 在面板机上起临时库、恢复最新备份、跑一遍迁移往返。演练用临时库、不碰线上数据，不用问。做法、拒绝条件与中途怎么停在本目录 `rehearse.md`，要演练时再打开。

## 发布后复查

按 `deploy.sh` 返回的单元结果处理。部署结果 `ok` 只表示两次启动检查通过：升级后的程序自动判断（报错、节点在线、业务探测、后台严重故障检测、暂停）与回滚后的冻结 2026-12-19 撤掉（xiaobai 授权的发版流水线合并），之后出的问题由人照下面换回上一版。2026-12-19 之前的单元可能留有 `results/<部署单元>-monitor` 与结局「暂停」（退出码 10）、「冻结中」（退出码 11），照旧读。

- 退出码 0：马上跑一次 `check.sh`，把结论报给用户，这次升级（部署）就算完；业务是否生效由改动的跟进线程照 verify skill「合进 dev 之后」核验（顺利上线不通知它们，它们每 15 分钟自己查 `panel-status`；升级失败或回滚才照 release skill 第 3 节「通知改动的线程」通知），升级线程不代核。`check.sh` 退出码 2（采集失败）照实报「巡检没采到：<哪几项>」，不写成健康（用户 12-11 定：不再设守护期之后 1 小时的复查）。之后新出现的报错、数据对不上、进程崩溃由探测站的新报错推送叫醒报错分组（下面「每小时报错分组」），面板机的问题由 `healthcheck.sh` 经探测站报给值班（每日 AI 巡检 12-12 取消）。
- 退出码 2：已自动回滚。跑 `check.sh` 确认回滚后健康，`notify_user` 报版本、原因（`deploy.sh` 打出的结果），在开发项目开修复；出事那一版有 `prod-failed/`，修好后出的新版照常上。
- 退出码 3：服务在跑新版，但不健康而回滚要退迁移，或自动回滚退迁移被 Down 守卫拦住。`notify_user` 报原因与影响，在开发项目开修复（代码 → 新版本）；退迁移的手动回滚会丢数据，照下面等本人按钮确认（用户 2026-12-08 定：这种情况不自动退迁移）。

**什么时候自动回滚**：只在升级当场。新版起不来，或就绪后 `watch_window`（默认每 15 秒检查一次，共两次）发现服务重启、连续两次不健康，就按能否无损回退处理。公开接口一旦就绪，即使 worker 还没起来也不自动退迁移。之后值班、巡检或改动线程确认新版有严重程序故障（根 AGENTS.md「职责划分」归开发、影响登录、下单、支付、订阅拉取、节点连接这些主路径或在扩大）时，照下面换回上一版；涉及钱的先在后台关掉 `billing.checkout` 再换。归节点端的严重故障同样要止损，但面板换回上一版不退节点：照下面「节点在线升级」的「关掉」与「单台退回」做。

换回上一版绑定故障版本与快照（面板机持锁后再核，生产已换版就退 8、什么都不动）：

```bash
exit 1  # 示例，勿执行：替换 <…> 后再跑
PANDORA_UPGRADE_EXPECT_FROM=<故障版本> bash .agents/skills/prod-ops/deploy.sh rollback <快照名>   # 快照名在 deploy.sh status
```

快照的迁移版本与当前相同、或这一版写明验证过快照那一版（只换程序）时直接回；**其余要退迁移的等本人按钮确认**（退迁移会丢新列、新表里的数据；带 `PANDORA_UPGRADE_CONFIRM_DOWN=1` 时 prod-guard 弹框），说明影响，等同意后加 `PANDORA_UPGRADE_CONFIRM_DOWN=1`。上线前的回滚兼容检查已经要求生产那一版的程序跑得了新库，这种情况极少。

**回滚之后不冻结**（2026-12-19 撤掉）：结果经心跳到探测站告警，值班插件补 `prod-failed/<版本>` 并开值班线程；`release.sh` 不再交接这一版、也不交接含它又在它失败之前出的包，修好之后出的新版照常上。自动部署结果由 `Panel receipt` 验签登记。结果格式与中途断电的续做见 RUNBOOK 第 10 章「自动回滚之后：结果与续做」。

**快照的安装记录与当前不符或当前仍是「安装中」**：`rollback` 拒绝（只换回程序可能和新的单元、nginx 对不上）。确认要回的版本后，按提示用 install 回滚：

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
bash .agents/skills/prod-ops/deploy.sh install <上一版>            # 上一版与当前迁移相同时
PANDORA_UPGRADE_CONFIRM_DOWN=1 bash .agents/skills/prod-ops/deploy.sh install <上一版>   # 要退迁移：prod-guard 弹框，本人确认
```

它先做本地加密备份。要退迁移时先等本人按钮确认，停服后用**当前**程序退到上一版的最高号，再跑上一版的 `install.sh`。装完同样做两次启动检查，失败照上面的无损回退规则处理。不退迁移的 install 回滚和 `rollback` 一样不用问。`deploy.sh status` 每个快照后面写着「能 rollback」还是「回去要走 install」。

只是 warn 增多、某个功能报错但服务健康：不回滚，报告用户，开修复（代码 → CI → 新版本）。

前端报错排行（人要巡检时看；新冒出或变多的由报错分组自己开线程）：某一类条数多、或集中在某个浏览器（360、qq、sogou 等国内壳浏览器常在 engine 里露出老的 Chromium 内核），报给用户并开修复。要看某一类的栈：`grep -h '"msg":"前端报错"' /var/log/pandora/serve.log | grep '<消息里的一段>' | tail -n 3`（日志已在服务端脱敏，只有文件名与行列、路由模板，没有令牌、邮箱、订阅地址）。`Script error.` 是跨域脚本（多半是浏览器或插件注入的）报的，浏览器不给细节。

**`pandora-geoip.service` failed**（DB-IP 库装不上）不回滚、不在面板机上手工下载：`journalctl -u pandora-geoip.service -n 50 --no-pager` 看原因。404 是钉的月份被 DB-IP 下架了（只留两个月），已装的库照用，报告用户、出一个换了钉的版本；网络失败第二天自动重试；摘要不一致会另推告警，报告用户、交开发核实上游文件。见 RUNBOOK 第 20 章。

## 节点在线升级

**平时不用人管**（xiaobai 12-19 定，像 Amp runner 那样自己跟上新版本）：面板发版只把节点包带到面板机上，不碰节点；跟随开着（缺省）时序号更高的包自动成为目标，节点端代码没改的面板版本不产生新目标。面板 serve 每分钟看一遍所有机器，给还没到目标、现在能安全切换的发升级：先发试点一台（优先 `--pilot` 指定的），升上去稳定满 10 分钟才放开，同时在新版上的台数上限是 1 + 4 ×（已稳定的台数）；同时在途至多 8 个，面板内存用到上限 60% 时不发；失败按 15 分钟、1 小时、4 小时、之后每 12 小时退避重试。没有时间窗口，什么钟点都发；能不能切由节点自己看（上一代连接没排空、资源不够就暂缓）。上一代排空有时限（xiaobai 12-20 定）：满 24 小时断开超过 5 分钟没有数据的连接，满 72 小时由新一代让它退出，所以一台机器等排空最多等三天；规则在 `.agents/rules/pdnd-node-panel-upgrade.md`「热升级与上一代」。新目标直接取代旧目标，没升完的直接追最新的。规则的事实来源是 `.agents/rules/module-fleet.md`「收敛」，判定在 `panel/internal/module/fleet/service/rollout_plan.go`。

面板换回上一版不退节点：目标只认面板机上的归档，已定的目标照常收敛；要停就关掉（下面）。

人能做的只有下面这些，都在运维项目里经 root 在面板机本机跑（运维套接字只有 root 与面板账号连得上）。都不是三档里要本人按钮的事：直接做，做完报。

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
bash .agents/skills/prod-ops/prod-upgrade.sh status                    # 面板版本、收敛的结论与目标、没到目标的逐台原因
ssh prod /opt/pandora/bin/pandora fleet rollout                        # 四行摘要，再是不在目标上的每台机器：处置、原因码、到点时刻
ssh prod /opt/pandora/bin/pandora fleet rollout set --mode off         # 关掉（回滚开关）：立刻不再发新的，已发出的照常走完
ssh prod /opt/pandora/bin/pandora fleet rollout set --mode on          # 打开；observe 只判定、记日志，不下发
ssh prod /opt/pandora/bin/pandora fleet rollout set --follow=false     # 不再自动跟新包，之后要人 set --target current 指定
ssh prod /opt/pandora/bin/pandora fleet rollout set --target current   # 只在关了自动跟随时人工指定目标；停发时重新指定同一个包或 --target none 会清掉证据，面板直接拒绝（第二档）
ssh prod /opt/pandora/bin/pandora fleet rollout set --pilot <服务器 id>,<服务器 id>   # 试点优先用这几台，给空串清空
ssh prod "/opt/pandora/bin/pandora fleet rollout exclude <服务器 id> --why '<原因>'"  # 暂不升；停发后查明是那台机器自己的事，用它放行
ssh prod /opt/pandora/bin/pandora fleet rollout include <服务器 id>    # 移出暂不升名单
ssh prod /opt/pandora/bin/pandora fleet upgrade <服务器 id>            # 单台点名升级到面板机上现在的节点包，不等收敛
ssh prod-ro 'bash -s' < .agents/skills/prod-ops/fleet-jobs.sh                        # 只读，开发项目也能跑：收敛的设置、各版本台数、没到目标的每台机器与最近一条任务的原因码
ssh prod-ro 'bash -s -- jobs <服务器 id>' < .agents/skills/prod-ops/fleet-jobs.sh     # 只读：一台服务器最近的升级与退回任务
ssh prod-ro 'bash -s -- failed 24' < .agents/skills/prod-ops/fleet-jobs.sh            # 只读：最近 24 小时没成的任务，按原因码计数
bash .agents/skills/prod-ops/node-upgrade.sh rollback <服务器 id> [--to <摘要>]   # 单台退回，见下面「单台退回」
```

**看进度**：`prod-upgrade.sh status` 或 `pandora fleet rollout`。结论（`state`）是 `idle` 不动（关着或没有目标）、`rolling` 在发、`soaking` 等已升的机器稳定后放开下一批、`halted` 停发、`done` 在线的机器都到目标、`blocked` 整体暂缓（`mem_busy` 是面板内存紧）。每台机器的处置：`send` 这一拍发、`open` 任务在途、`wait` 在等（`backoff` 失败退避、`limit` 放量上限、`deferred` 与 `draining` 是节点自己暂缓）、`skip` 现在不该升（离线、暂不升、已是最新等）、`attention` 要人处理、`faulty` 有故障证据。巡检账号（开发项目也能）读不了运维套接字，看 `check.sh` 的「节点」一节（服务器在线、`agent_version` 分布、节点运行状态）和 serve 日志：`ssh prod-ro "grep -h '\"msg\":\"节点收敛' /var/log/pandora/serve.log | tail -n 5"`。「节点收敛」只在结论变了时记一行（`mode`、`state`、`reason`、`target_version`、各台数）；「节点收敛已下发升级」带这一拍发给的 `server_ids`；「节点收敛停发」是 error；「节点收敛停发，已把节点起不来的机器经通道退回上一版」带退回的 `server_ids`。

**要人处理（`attention`）**：签名不认、清单不对、装回旧版失败、不支持在线升级、架构不支持，重试没用，这台对这个目标不再发。要重跑接入命令（RUNBOOK 17.4、17.5），交 xiaobai；机器重装好、连上之后面板下一拍自己接着判。

**停发了怎么查、怎么放行**：停发只凭硬证据：升完被节点自己装回旧版（`rolled_back`）、经通道退回过（`reverted`）、升完 30 分钟内掉线且到现在没回来（`offline`）、升完 30 分钟内名下节点起不来（`nodes_failed`）。还没有一台稳定时一台有证据就停，否则累计两台。停发时面板把「节点起不来」的那几台经通道退回上一版（每台只自动退一次），记一行 error「节点收敛停发」，由下面「每小时报错分组」开线程来查。掉线的机器自己回来了证据就没了，放量自动继续；别的证据不会自己消失。查的做法：

1. 看哪几台是 `faulty`、原因码是什么：运维项目 `pandora fleet rollout`；开发项目用巡检账号看 serve 日志「节点收敛停发」那一行、`check.sh` 的「节点」一节，再用 `fleet-jobs.sh` 看没到目标的每台机器与它们任务的原因码（命令在上面的代码块里；只有库里记着的版本与任务，任务详情与机器地址巡检账号读不到）。
2. 照根 AGENTS.md「职责划分」分清归谁（放行口只有 `exclude`，以 `.agents/rules/module-fleet.md`「收敛」为准）。那台机器自己断网、停机、线路、后台填错的配置（对照组一起掉、换版本前就不稳）不归开发：在运维项目 `exclude <服务器 id> --why '不归开发：<现象>'`，它不再算证据，下一拍接着发；机器修好后 `include` 放回来。这是停发唯一的人工放行口；`set --target current`（或先 `--target none` 再指定）会把全部机器对这个目标的证据清零，停发时等于绕过健康闸，属根 AGENTS.md 第二档：面板程序自己拒绝（回 409，关了总开关再指定也拒），被拒不换写法绕（xiaobai 12-19 定）。不想再发这个版本用 `set --mode off` 或 `withdraw`。
3. 证据指向新版本（新版让节点起不来、反复崩溃、连接质量下降，对照组没事）：保持停发，不 `exclude`、不绕过健康闸，等新的节点版本。是面板下发的配置或改了的契约弄坏的，在开发项目开修复线程；是节点端自己的缺陷，照根 AGENTS.md「职责划分」通知 xiaobai，不开修复线程。修好的节点包随下一版面板到面板机，序号更高自动成为新目标，没升完的直接追它。已经升上去、出问题的其余机器照下面「单台退回」处理。

**关掉**：`set --mode off` 立刻不再发新的，已发出的照常走完，已经升上去的不退。新版在大面积出事而停发还没触发时先关掉，再逐台退回，之后照上面第 3 条分归属，开修复或通知。只想停止自动跟新包而照常升到现在的目标用 `--follow=false`。

**单台退回**：面板只在停发时自动退「节点起不来」的机器，别的要退的由人用 `node-upgrade.sh rollback`。它经 root 的 SSH 在面板机本机调后台接口（127.0.0.1:9001），用 secret `PROD_ADMIN_EMAIL`、`PROD_ADMIN_PASSWORD` 登录（只走标准输入，用完登出）。一个服务器 id 下可以有几台机器（后台「服务器 → 机器」）。`rollback` 先经通道退回（面板让每台机器自己装回上一次在线升级之前的那一版，限升级后 48 小时，多机服务器一次退全）；脚本逐台核对这次的退回任务（不看服务器上的汇总）。面板一台都没发、或主机器自己被拒（`apply_failed`）或没连着时才登录节点机，那一路只能回退主机器（面板只记了它的地址），多机服务器回退完退出码 3；主机器已经通道退回而别的机器没有（没建上任务或被拒）时直接退出码 3、不再登录（主机器的 `.prev` 这时是刚换下的新版），其余几台照下面「退出码 3」一条交 xiaobai。

**退回一定有目标**（12-12 审查定）：`rollback` 缺省回到主机器最近一次成功的在线升级之前的那一版（`server_instance_upgrades` 的 `from_sha256`，退回任务不算，和面板经通道退回的目标同一个），也可以 `--to <摘要>` 指定（与通道会装的那一版不同时不走通道）；没有目标、或最近一次升级没记升级前的摘要，就退出码 3、什么都不做。只有一台机器的服务器已经是目标并在线就直接算成功（不再发退回），几台机器的照常逐台核对；通道退回后核对主机器摘要等于目标；登录节点机那一路只在节点机上现在的就是目标时什么都不动、`.prev` 的摘要等于目标时才装，否则退出码 3。这样通道退回过一次后（`.prev` 已是换下来的坏版）再退一次，不会把坏版装回去。人工经通道退回同样算故障证据（`reverted`）：面板不再把这台升到同一个目标，还没有一台稳定时退一台就停发、否则累计两台。退回是因为那台机器自己的事、要接着发，就 `exclude` 它；要它单独再升，查明后 `pandora fleet upgrade <服务器 id>` 点名升，不用 `set --target current`（那会清掉全部机器的证据，停发时属第二档）。

`node-upgrade.sh` 的退出码：0 正常；1 出错；3 要处理（回退没成、多机服务器只回退了主机器）；4 登不进后台（登录被限频是 1，过 15 分钟再跑）。输出里的地址已换成 `<地址>`、`<IP>`，最后一行是结论。

- **退出码 4（两步验证、人机验证、账号口令不对、被拦）**：停下，在线程里问 xiaobai 怎么给 AI 一个可用的登录方式（比如单开一个不开两步验证的管理员、换一个口令），不要绕过：不在面板机上改库、不关人机验证、不另造登录口子。口令不对时不连着重试（同一账号第 11 次失败起锁 15 分钟，会把人也锁在外面）。
- **退出码 3**（没有 `NODE_SSH_PASSWORD`、SSH 连不上、没有 `.prev`、多机服务器的其余机器）：交给 xiaobai，经 Komari 或重跑接入命令（RUNBOOK 17.3），不在线程里临时拼命令。
- **在节点机上只读排查时不执行节点程序、不碰它的状态目录**（12-20 事故）：有人经 Komari 以 root 跑 `pandora-native version` 查版本，12-20 之前的节点程序把它当成不带参数的启动，起了第二个完整的节点进程；随后的清理又删掉了主进程的 `reload.sock`，那台机器从此收不了热升级，只能重启主服务。版本读面板（`fleet-jobs.sh`、`pandora fleet rollout`）；确实要问二进制就用 `pandora-native -version`（带横线）。`/var/lib/pandora-native` 下的文件只看不删：`reload.sock` 是主进程的热升级入口，属主是 root 也不代表它是残留。


## 定时巡检

**程序先盯，两条轮询日程兜底**（xiaobai 2026-12-19 定，仿 Amp 的轮询日程，取代 12-12 的「不设每天的 AI 巡检」。起因：12-13 到 12-19 持有 webhook 和日程的宿主线程被归档，告警入口、报错分组和日程一起停了，没有一环报出来）。兜底是下面的「巡检兜底」和「每小时报错分组」两条日程，挂在开发定时任务宿主上（根 AGENTS.md「常驻任务与自动化」第 1 条），每次运行开新线程；日程的提示只写照 `patrol.md` 或 `error-groups.md` 做，日程没了照这里重建。日常监控仍由程序做，各有去处：面板机宕机、服务、readyz、磁盘、Redis、数据库、备份（含上次失败）、证书由 `healthcheck.sh` 每 10 分钟查、经探测站报值班；页面、证书、订阅由探测站从外面查；新报错、程序算错的数据巡检违例、serve 与 worker 非正常退出由下面的报错分组开修复线程；单台节点掉线、线路不通只上探测站状态页；版本、库体积、迁移号这类普通信息按需查。

人要巡检时照「连上」「看」两节以巡检账号跑：`connect.sh ro`，再经别名 prod-ro 跑 `check.sh`，不加载 root 的钥匙。`connect.sh ro` 连不上（钥匙被撤销、secret 配错或没进环境）时报告「巡检没有执行：巡检账号连不上：<connect.sh 的报错>」就停，**不退回 root**：root 只给人在场的升级与修复。报告写哪条告警、关键数字、对应 RUNBOOK 章节，并按根 AGENTS.md「职责划分」标出归谁：程序的问题给建议（修代码），机器、线路、后台配置、外部服务的问题只写一句「不归开发：<现象>」，不当作要开发决定的事。

### 巡检兜底（xiaobai 2026-12-19 定）

开发定时任务宿主上的「巡检兜底」日程每 30 分钟开一个新线程（Sonnet 5.5），做法在同目录 `patrol.md`：一条命令（`patrol.sh`，用例 `patrol_test.sh`）查完生产、常驻线程与探测站并去重，运行只做定归谁与通知。照这一节做的运行改读那一份。

### 每小时报错分组（xiaobai 12-10 定）

新冒出或变多的报错每类开一个修复线程，做法在同目录 `error-groups.md`（含「用户碰壁」）；第 1 步的分组与查线程由 `patrol.sh` 的 `errors` 做。照这一节做的运行改读那一份。

## 报告的格式

先结论（健康 / 有 N 条告警 / 已回滚），再列告警与证据（数字、时间、日志消息计数），最后写需要用户决定的事。不贴主机地址、IP、邮箱、令牌。
