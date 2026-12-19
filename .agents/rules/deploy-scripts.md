---
globs:
  - "panel/deploy/**"
---

# 部署脚本与模板

这份只放所有部署脚本共用的约定：不写死部署参数、唯一装法、失败码、破坏性脚本、读配置、对外基准地址、真实 IP 信任表、日志、CI 门禁。其余按子领域拆在下面几份，改到对应脚本时自动加载；要用到某一条而它没加载时，直接打开那份。

| 文件 | 管什么（原来这份里的哪几条） |
| --- | --- |
| `deploy-scripts-release.md` | 发布包：归档一致性、不带构建标签、工具链锁死、节点发布清单与签名、IP 归属地库、节点升级包目录 |
| `deploy-scripts-host.md` | 主机上的服务：巡检只读账号、健康巡检、证书续期、管理员初始化、数据库角色分权、PostgreSQL 与 Redis 加固 |
| `deploy-scripts-backup.md` | 加密备份与防篡改验证（三种备份、估空间、守卫、`pandora_pg`） |
| `deploy-scripts-nginx.md` | 边缘 nginx 规约（限速区、JSON 错误页、订阅域名） |
| `deploy-scripts-upgrade.md` | 迁移对账、生产升级与回滚（`upgrade.sh`、自动回滚、改走 `install.sh`） |

- 部署参数不硬编码：脚本与模板不出现真实部署的域名、前缀与密钥。安装时生成并写入 `/etc/pandora/config.yaml`（公共配置）、`/etc/pandora/secrets.env`（服务机密，`root:pandora` 0640）与 `/etc/pandora/deploy.env`（部署变量，`root:root` 0600）。
  - nginx 模板 `nginx-pandora.conf` 只含占位符 `__PANDORA_DOMAIN__`、`__PANDORA_ADMIN_PATH__`；`config.example.yaml` 与 `secrets.env.example` 只放示例值。守卫：`render-nginx_test.sh`。
  - 某台服务器专用的一次性脚本不进仓库。
- 生产只有一种装法：裸机 `install.sh`（系统包 PostgreSQL 18 + Redis + nginx，安装至 `/opt/pandora`，备份在 `/var/backups/pandora`）。单二进制 `/opt/pandora/bin/pandora`，两个常驻服务 `pandora-serve`（Web :9000/:9001、节点 gRPC :9443 与 WebSocket / HTTPS 备用通道 :9444（`grpc.node.channel_addr`），后两个对外，安装器的防火墙一起放行）与 `pandora-worker`。守卫：`install_mock_test.sh`。
  - `PANDORA_SKIP_NGINX`（`install.sh` 早就有，只认 `1`、`0`）：`1` 表示 80/443 交给外部反向代理。`install.sh` 不装 nginx 系统包（`pandora_install_packages` 里算要不要跑 apt、真装两处都判：别的包缺了照样跑 apt，不能顺带装上 nginx）、不渲染 nginx、不跑 `edge-tls.sh`，防火墙只放行 9443/9444（`pandora_open_firewall`，不动 80/443 的规则），照写安装记录，收尾提示改说反向代理转到 `127.0.0.1:9000` / `127.0.0.1:9001`；店铺证书定时器 `pandora-shop-tls.timer` 只在 `deploy.env` 配了 `PANDORA_SHOP_EDGE_NGINX`（调用那台反向代理 nginx 的命令，`shop-tls.sh` 按空格拆成参数、不经 shell）时启用，并建 `/etc/pandora/tls`（单元里 `/etc` 只读），否则停用（RUNBOOK「店铺自定义兑换域名」；守卫：`install_mock_test.sh` 用例 9b、`shop-tls_test.sh`）；`deploy-scripts-nginx.md` 的「边缘 nginx 规约」里的边缘职责由外部反向代理接过（清单在 RUNBOOK 第 21 章，改了模板要同步那份清单：订阅域名那条（第 10 条，逐条列 location、方法、正文上限、burst）由 `render-nginx_test.sh` 与渲染结果双向比对，主域名那几条只靠评审）。值同 `PANDORA_SYSTEMD_HARDENING`：环境变量优先并记进 `deploy.env`，不带就读 `deploy.env`（`pandora_env_value` 逐键读）；`[1/8]` 之前读与校验（`pandora_load_skip_nginx_switch`），`[5/8]` 记（`pandora_record_skip_nginx_switch`）。`upgrade.sh install` 在下载、备份、停服之前同口径定值（`resolve_skip_nginx`）：主机上没有 `nginx` 命令、两处都没定就拒绝，定了的值作为环境变量交给目标版本的 `install.sh`；定了 `1` 而目标版本的 `install-lib.sh` 里没有 `pandora_load_skip_nginx_switch`（v2026.10.21～10.23 等不认这个开关的旧版：照样 apt 装 nginx、开 80/443）时，核完发布包、备份之前拒绝；直接跑 `install.sh` 不拦（首装装上 nginx 是正常路径）。`deploy.sh install` 照 `PANDORA_MIGRATIONS_VERIFIED` 的方式透传。守卫：`install_mock_test.sh` 用例 9b–9d、`upgrade_mock_test.sh` 用例 26、26c。
  - 用户 10-21 定：不做 Docker / Compose / 1Panel 装法（10-21 已删 `panel/deploy/docker/`、`panel-docker.yml` 与 release 的镜像 job）。独占机器的是 PostgreSQL 18、Redis 与面板的服务（`install.sh` 按自己的口径装、调参、加固它们）；80/443 可以交给外部反向代理（上一条），此外与 1Panel、宝塔、别的站点共机没有装法。不要再加容器版的分支、镜像或 compose 文件；部署脚本里也不写只为容器存在的开关。
- 失败码在命令那一行取：`cmd || rc=$?`（或 `out=$(cmd) || rc=$?`）。写成 `if cmd; then …; fi; rc=$?` 时 `$?` 是 if 语句自己的退出码 0，会把失败当成功（10-13 安装器真 bug：`pandora_migrate`、`pandora_bootstrap_db`，见 `panel/deploy/install-lib.sh`）。
- 破坏性脚本必须先验证全部前置输入，再做首次破坏动作（先例 `restore-postgres.sh`：三道确认环境变量 `PANDORA_RESTORE_CONFIRM`、`PANDORA_RESTORE_PRODUCTION_CONFIRM`、`PANDORA_RESTORE_EXISTING_CONFIRM`；校验归档来路与角色，在删除正式库前中止）。
- 读配置文件绝不 source / eval（机密与防代码注入）：`render-nginx.sh`、`public-base-url.sh`、`bootstrap.sh`、`restore-postgres.sh` 均使用 awk 逐键解析 KEY=VALUE。
- 对外基准地址 `public_base_url` 规范必须三处同步：`public-base-url.sh` 的 `pandora_valid_public_base_url`、`render-nginx.sh` 的 `public_ipv4` / 域名校验、Go 侧 `panel/internal/pkg/config/validate.go`（production 要求 `https://`）。脚本侧要求 `https://<DNS 域名或公网 IPv4>`。守卫：`public-base-url_mock_test.sh`。 后台「主域名」（settings `site.url`）只改面板拼的链接，不进任何脚本：nginx 的 server_name、面板证书、节点接入地址仍只看 `public_base_url`；换域名的手工步骤（另建 `pandora.site-domain.conf`、certbot webroot）在 RUNBOOK 第 15 章。
- Cloudflare 真实 IP 信任表路径 `/etc/pandora/cloudflare-realip.conf` 在 `nginx-pandora.conf`、`render-nginx.sh`、`update-cloudflare-realip.sh` 保持一致；渲染器仅在文件缺失时创建默认不信任配置，绝不覆盖已有文件。守卫：`cloudflare-realip_mock_test.sh`。
- 日志：`/var/log/pandora/{serve,worker}.log` 由进程内 lumberjack 按 config 的 `log.*` 滚动；`logrotate-pandora` 只轮转 `health.log`，绝不能再匹配服务日志（两套轮转动同一个文件会丢日志）。守卫：`logrotate-pandora_static_test.sh`。

- CI 门禁约定：`.github/workflows/panel-deploy.yml` 逐一显式列出所有部署脚本测试。新增桩测试（`*_mock_test.sh`）或静态检查（`*_static_test.sh`）必须补充到 CI 清单中：`deploy-mock-tests` 会把目录里没进清单的判红（在别的 job 跑的写进同一步的 `elsewhere`：要 root、要 Docker 或真 PG18 的，以及单独一台并行跑的 `upgrade_mock_test.sh`、`upgrade_rollback_mock_test.sh`，各要几分钟）。systemd 单元或运维直接执行的脚本在仓库里就是 0755（`git update-index --chmod=+x`），被 source 的库保持 0644。
