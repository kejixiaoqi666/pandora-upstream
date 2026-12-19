---
globs:
  - "panel/deploy/install.sh"
  - "panel/deploy/install-lib.sh"
  - "panel/deploy/install_mock_test.sh"
  - "panel/deploy/bootstrap.sh"
  - "panel/deploy/healthcheck*.sh"
  - "panel/deploy/edge-tls*.sh"
  - "panel/deploy/tls-renew_static_test.sh"
  - "panel/deploy/systemd/**"
  - "panel/deploy/configure-app-role.sql"
  - "panel/deploy/db-roles_pg18_test.sh"
  - "panel/deploy/postgresql-pandora.conf"
  - "panel/deploy/redis-hardening*.sh"
  - "panel/deploy/psql.sh"
  - "panel/deploy/pg-revive*.sh"
---

# 部署脚本与模板：主机上的服务

`deploy-scripts.md` 的子领域（所有部署脚本共用的约定与索引在那份）。

- serve 单元的运行目录（`pandora-serve.service` 的 `RuntimeDirectory=pandora`、`RuntimeDirectoryMode=0750`）只放本机运维套接字，路径由同一个单元的 `PANDORA_HTTP_OPS_SOCKET` 给（`panel-app.md`「本机运维套接字」）。目录权限是那个入口鉴权的一半，不放宽；服务停下时 systemd 删掉目录，所以别的要跨重启留着的东西不放这里（备份的锁在 `pandora-maintenance`），worker 单元也不用同名目录。守卫：`panel/internal/pkg/config/ops_socket_test.go`。

- 巡检只读账号 `pandora-ro`（用户 12-08 定，prod-ops 每天的巡检用它，root 只留给升级与修复）：`install.sh` 的 `pandora_ensure_readonly_user`（`install-lib.sh`）建系统账号（家目录 `/var/lib/pandora-ro` 与 `authorized_keys` 归 root，口令字段 `*`，没有 sudo），加进 systemd-journal 组，用 ACL 给 `/var/log/pandora` 读（含默认 ACL；两个服务日志不存在时先建成 0640，因为 lumberjack 首次新建是 0600、轮转沿用旧文件的权限位）、给备份目录列目录。库里同名登录角色（本机 peer 认证，没有口令）继承不登录的 `pandora_readonly`，只拿 prod-ops `check.sh` 用到的列，以及工单只读（xiaobai 12-11 定：prod-ops `ticket.sh` 读工单、消息、图片与提单账号的邮箱状态、订阅、套餐、订单的那几列，`error-groups.sh` 列新工单，以及它的数据巡检、节点配置与版本（`servers.id`、`nodes.server_id`、`nodes.runtime_reason`、`runtime_state_at`）几行（告警中心 `admin_alerts` 不给：别的告警带来源 IP 与打码邮箱）；用户显示名、后台备注、订阅连接凭据、账本、支付流水不给）的列的 SELECT，在 `configure-app-role.sql` 第 10 节每次收回再授予；同一节收回 PUBLIC 对管理库 `postgres` 与 `template1` 的 CONNECT（用户 12-08 定：巡检账号连上去能建临时表与大对象；连它们的只有超级用户）；`check.sh`、`ticket.sh`、`error-groups.sh` 加了新的库查询要同步那张列表。备份里的被授权者因此多一个 `pandora_readonly`，`restore-postgres.sh` 的角色白名单认它。钥匙不随发布包：prod-ops `deploy.sh ro-key` 装。守卫：`install_mock_test.sh` 用例 1、`db-roles_pg18_test.sh` 2b 段、`backup-scripts_mock_test.sh`。
- 健康巡检：`healthcheck.sh` 配合 systemd 单元 `pandora-health.service` 和 `pandora-health.timer`（使用 `OnActiveSec` 避免开机即触发），安装器自动启用。巡检查两个服务、用户端与后台的 `/readyz`（serve 自己再 ping PG 与 Redis），以及 worker 与调度器在 Redis 里的 asynq 心跳。`deploy.env` 的可选键 `PANDORA_HEARTBEAT_URL` 设了时每轮（OK 与告警都发）给外部探测站（`tools/watch`）POST `status=ok|alert&problems=<条数>`，告警时另带问题集合的摘要 `digest=<12 位十六进制>`（`problems_digest`：去掉括号里的提示、长串十六进制 id 与数字后排序去重取 sha256，不含原文；探测站在心跳已异常时见到摘要变了再推一次；xiaobai 2026-12-19 定），地址含令牌、只经 curl 的 `-K -` 传；发送失败只进 stderr（journal），不写 health.log、不改结论与退出码（`check.sh` 看 health.log 末行是不是 OK）。变更标记没到期时另带 `maint=<kind>`；节点轮次进行中时带 `gate=ok|hold|bad`，判坏或暂停带 `gate_server=<逗号分隔的服务器 id>`（只带前 5 个，本版之前的探测站至多收 200 字符；超过 5 台另带 `gate_count=<总台数>`）并记一条告警，健康闸 5 分钟没跑也算 `bad`；轮次进行中另带 `progress=<版本>,<第几步>,<绿灯分钟>,<下一步 epoch 秒>`（探测站状态页上健康闸那一行的进度，形状不对不带）；`node-round.sh` 收轮（升完）后 24 小时内带 `round=<节点端版本>`（读轮次目录的 `last.env`，探测站每个版本推一次，叫值班通知改动的线程）；`node-round.sh` 平时也取样，取过样、10 分钟没有新样本时记一条告警（不进 `gate`）（探测站在 `maint` 期间不推页面与心跳翻转，`gate=bad` 照推）。守卫：`healthcheck-install_static_test.sh`、`healthcheck_mock_test.sh`。

- 证书续期服务：`edge-tls.sh` 管理 HTTPS 证书软链接至 `/etc/pandora/tls/live/`，续期由 `pandora-tls-renew.timer` 触发，结果记录于 `/var/lib/pandora/tls/status`。守卫：`edge-tls_mock_test.sh`、`tls-renew_static_test.sh`。
- 管理员初始化：`pandora_admin_bootstrap`（`install-lib.sh`）在 `pandora admin has-admin` 退出码为 3 时创建首个管理员；交互模式通过无回显现场提示，无人值守使用环境变量，密码只经 `--password-stdin` 管道传入，绝不进命令行参数或日志。
- 数据库角色分权与迁移：
  - 角色划分：`pandora_owner`（建库与迁移属主）、`pandora_app`（业务运行时角色）。
  - 执行顺序：`bootstrap.sh roles` → `pandora migrate up`（通过 `pandora_cli` 注入 `PANDORA_DATABASE_MIGRATION_URL`，仅运行在清理环境变量后的子 shell 中）→ `bootstrap.sh grants`（运行 `configure-app-role.sql` 收敛权限）。升级前必须先全量转储（`pandora_pre_upgrade_dump`）。守卫：`db-roles_pg18_test.sh`。

- PostgreSQL 与 Redis 服务加固与调参：
  - PostgreSQL 配置：`postgresql-pandora.conf` 安装至 `/etc/postgresql/18/main/conf.d/pandora.conf`，检查 `include_dir = 'conf.d'` 生效后再应用。
  - systemd Drop-in 配置：写入 `pandora.conf` 限制内存与禁止换出（`MemorySwapMax=0`）；PostgreSQL 的 `MemoryMax` 由 `pandora_pg_memory_max_mb` 按本机内存算（四分之一、按 256 MiB 向下取整、最少 1024 MiB），因为 cgroup 上限把 shared_buffers 的 shmem、后端私有内存与页缓存算在一起，定死 512M 时缓存被挤光、读盘打满，后端私有内存一涨就 OOM（12-10 生产）；守卫：`install_mock_test.sh` 用例 1；PostgreSQL 设置 `OOMPolicy=continue` 与崩溃拉起脚本 `ExecStopPost=+/opt/pandora/deploy/pg-revive.sh %i`（仅在被杀且无停止任务时拉起）。守卫：`pg-revive_mock_test.sh`。加固支持通过 `deploy.env` 中的 `PANDORA_SYSTEMD_HARDENING=0` 关闭。
  - Redis 依赖与配置：必须使用 Redis 6.0 及以上版本（`redis-server`），配置文件追加 `# >>> pandora` 块（`appendonly yes`、`maxmemory-policy noeviction`、`save ""` 等），并依据内核 IPv6 支持与 Redis 版本适配 `bind` 语法。守卫：`redis-hardening_versions_docker_test.sh`。
