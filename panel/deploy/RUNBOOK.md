# 排障手册

面向自己部署 Pandora Panel 的运维。按症状分章，每章四段：怎么确认 → 常见原因 → 处理 → 什么时候升级处理。

- 面板是一个二进制 `/opt/pandora/bin/pandora`，跑成两个服务：`pandora-serve`（用户端 127.0.0.1:9000、后台 127.0.0.1:9001、节点 gRPC :9443 与备用通道 :9444，后两个对外）与 `pandora-worker`（后台任务与定时任务，asynq 队列在 Redis 里）。
- 节点入站证书怎么放、怎么续期，见 [docs/node-certificates.md](../../docs/node-certificates.md)；节点端的部署，见 [pdnd/release/README.md](../../pdnd/release/README.md)；节点机自身的症状（端口被占、入站起不来、UDP 缓冲告警、接入装到一半）见第 11 章。
- 文中的 `<面板地址>`、`<后台前缀>`、`<订单号>`、`example.test` 都是占位符，换成你自己的。
- 章号固定，删章不顺延（脚本提示、开发规则与别的文档按章号引用），所以没有第 13 章。

## 约定

**先只读，后动手。** 每章的「怎么确认」只看状态、日志和库，不改任何东西。「处理」里会改状态的步骤标了 **【写】**：

- 改库之前先备份：`sudo /opt/pandora/deploy/backup-postgres.sh --local-only`（只存本地、不传异地，几十秒；输出里有 `backup complete: <路径>`）。它是核心备份：遥测明细（流量曲线、访问留证、拉取日志、风控与防御统计）只带表结构。要整库回退点（例如整理大表、动遥测表之前）用 `--full`，放在备份目录的 `full/` 里。异地备份由每小时一次的 `pandora-backup.timer` 负责，不要为了改库去手动起 `pandora-backup.service`（它会连异地一起传，慢得多）。
- 先想清楚影响面：重启 `pandora-serve` 会断开正在进行的请求、实时推送和全部节点的 gRPC 会话（节点几秒内自己重连）；重启 PostgreSQL 或 Redis 期间整个面板不可用。
- 不手改订单、支付、账本、审计这几类表。它们有守卫触发器和只追加约束，绕过去会让账对不上。
- 会改状态的命令块第一行是防误执行头：shell 块是 `exit 1  # 示例，勿执行：…`，SQL 块是 `\quit  -- 示例，勿执行：…`（psql 读到 `\quit` 就退出；`exit 1` 在 psql 里只是一句语法错，后面照跑）。整块被误当成脚本跑时在第一行就停下。照着做时把要跑的那一条单独拿出来、换掉 `<…>`；只读的块不带头。从 orb 经 ssh 连面板机（主机别名 prod）的块不论读写都带头（prod-ops skill）。守卫：`.github/scripts/docs-check.sh` 第 5 项，按写法认（停起服务、恢复备份、迁移、写库、删、挪、换文件、改配置等），认不出的新写法靠评审，并补进它的 `HOST_WRITE`。

**口令不进命令行。** `/etc/pandora/secrets.env`（服务的连接串、主密钥、JWT 密钥）与 `/etc/pandora/deploy.env`（部署脚本用的超级用户口令、迁移连接串、告警与备份设置）都只给 root 读，不要 `cat` 它们；口令只经标准输入或 0600 文件传，不要写成命令参数（会进 `ps` 和 shell 历史）。

**路径。**

| 是什么 | 在哪 |
|---|---|
| 二进制与脚本 | `/opt/pandora/bin/pandora`；备份、校验、恢复、巡检、证书脚本在 `/opt/pandora/deploy/` |
| 配置 | 非秘密 `/etc/pandora/config.yaml`（`root:pandora` 0640）；服务的秘密 `/etc/pandora/secrets.env`；部署脚本的变量 `/etc/pandora/deploy.env`（root 0600） |
| 日志 | `/var/log/pandora/serve.log`、`worker.log`（JSON，进程自己按 config 的 `log.*` 滚动）；巡检 `/var/log/pandora/health.log` |
| 备份 | `/var/backups/pandora/`（config 的 `backup.dir`，`pandora backup dir` 打印它）；异地 WebDAV 的配置 `/etc/pandora/backup-webdav.json` |
| 面板 HTTPS | 证书 `/etc/pandora/tls/live/`，续期结论 `/var/lib/pandora/tls/status` |

进库（超级用户）：`sudo /opt/pandora/deploy/psql.sh`。它从 `/etc/pandora/deploy.env` 逐键读端口、库名与口令，口令只经环境变量交给 psql。为了少打字，先在 root shell 里定义：

```bash
pg() { /opt/pandora/deploy/psql.sh -X "$@"; }
```

下文的 `pg -c "…"` 都指它。

管理员命令（`pandora admin …`）要用服务的身份和秘密跑，统一这样包一层（下文写作 `pandora-as-service admin …`）：

```bash
sudo systemd-run --pipe --quiet --uid=pandora -p EnvironmentFile=/etc/pandora/secrets.env /opt/pandora/bin/pandora admin list
```

PostgreSQL 与 Redis 是发行版的系统服务：`postgresql@18-main` 和 `redis-server`。

## 0. 先看全貌（只读）

```bash
systemctl --failed
systemctl status pandora-serve pandora-worker nginx --no-pager
# 就绪探针：用户端与后台都会再 ping 一次 PostgreSQL 与 Redis；200 是 ok，503 是依赖不通
curl -s -m 5 http://127.0.0.1:9000/readyz; echo; curl -s -m 5 http://127.0.0.1:9001/readyz; echo
# 数据库与缓存：都应是 active (running)
systemctl status postgresql@18-main redis-server --no-pager
systemctl list-timers 'pandora-*'
sudo /opt/pandora/deploy/edge-tls.sh status
```

日志在哪：

| 来源 | 位置 |
|---|---|
| serve、worker | `/var/log/pandora/serve.log`、`worker.log`；启停与崩溃看 `journalctl -u pandora-serve`、`journalctl -u pandora-worker` |
| nginx | `/var/log/nginx/` 下面板站点的 access 与 error 日志 |
| PostgreSQL | `/var/log/postgresql/postgresql-18-main.log`：慢语句、锁等待、检查点；启停看 `journalctl -u postgresql@18-main` |
| Redis | `journalctl -u redis-server` 与 `/var/log/redis/redis-server.log` |
| 证书续期 | `journalctl -u pandora-tls-renew`、结论文件 `/var/lib/pandora/tls/status` |
| 备份 | `journalctl -u pandora-backup` |
| 巡检 | `/var/log/pandora/health.log`、`journalctl -u pandora-health` |
| 节点端（节点机上） | `journalctl -u pandora-native` |

每个请求都带 `req_id`（响应头 `X-Request-ID`，错误响应体里也有）。用户截图里的编号直接拿来查：

```bash
sudo grep -h '<req_id>' /var/log/pandora/serve.log /var/log/pandora/worker.log
```

后台「工作台 › 仪表盘」的系统状态卡片能看到：备份新鲜度与异地备份有没有配、库体积与连接数、节点在线数、卡住的支付回调数、通知的排队与失败数。

## 巡检告警索引

`deploy/healthcheck.sh`（`pandora-health.timer` 每 10 分钟一次）每类告警对应一章：

| 告警文案 | 去哪一章 |
|---|---|
| `服务 pandora-serve 状态为 …`、`服务 pandora-worker 状态为 …`、`服务 … 最近自动重启` | [1. 面板 5xx / 服务起不来](#1-面板-5xx--服务起不来) |
| `public 端口 9000 探活返回 …`、`admin 端口 9001 探活返回 …`（/readyz） | [1](#1-面板-5xx--服务起不来) |
| `读不出 Redis 连接串`、`Redis 连不上` | [7. 数据库或 Redis 连不上、连接满、慢](#7-数据库或-redis-连不上连接满慢) |
| `读不出 worker 心跳`、`worker 没有心跳`、`读不出定时任务调度器心跳`、`定时任务调度器没有心跳` | [1](#1-面板-5xx--服务起不来)（worker 一节） |
| `数据库连不上` | [7](#7-数据库或-redis-连不上连接满慢)（库进程本身挂了也在这章） |
| `/ 已用 N%`、`/tmp 已用 N%` | [8. 磁盘满](#8-磁盘满) |
| `读不出备份目录`、`上次备份失败`、`备份目录 … 里没有任何备份`、`最新备份已经是 N 小时前的`、`最新备份只有 N 字节，疑似空文件` | [9. 备份、校验与恢复](#9-备份校验与恢复) |
| `备份目录所在的 … 已用 N%` | [8. 磁盘满](#8-磁盘满)（备份前空闲不到预估的 1.5 倍就不备份） |
| `取不到 https://… 在用的证书`、`读不出 https://… 证书的有效期`、`https://… 的证书已过期`、`https://… 的证书还剩 N 小时到期`、`HTTPS 证书续期出错：…`、`证书续期 timer 超过 36 小时没跑` | [4. 面板 HTTPS 证书续期失败](#4-面板-https-证书续期失败) |
| `有 N 条通知排队超过 30 分钟没发出去`、`最近六小时有 N 条通知发送失败` | [6. 通知积压](#6-通知积压) |
| `过去 30 分钟没有任何节点上报心跳（7 天内曾有 N 个在报）` | [3. 节点离线或不上报心跳](#3-节点离线或不上报心跳) |
| `节点健康闸判坏：…`、`节点放量暂停：…`、`节点健康闸超过 5 分钟没跑`、`节点取样 N 分钟没有新样本`、`节点退回没恢复：…` | [17. 节点在线升级与签名密钥](#17-节点在线升级与签名密钥)（节点放量与健康闸；值班在运维 orb 里跑 `node-upgrade.sh round-stop`、复核后 `round-resume`，或 `round-status` 重新起定时器，见 release skill 第 4 节）；`节点退回没恢复：…` 是面板机定向退回后经通道退不回去、或回到旧版后核不过，照 prod-ops「节点在线升级」处理） |
| `面板发布冻结中（…）：…`、`面板上一次变更没做完` | [10. 迁移失败](#10-迁移失败)「冻结、暂停与放行」（升级或回滚出了事、冻结了之后的发布；值班在运维 orb 里 `deploy.sh status` 看，放行要证据） |
| `通知积压查询失败或超时（每条查询限 10 秒）`、`通知发送失败查询失败或超时（每条查询限 10 秒）`、`节点心跳（最近 30 分钟）查询失败或超时（每条查询限 10 秒）`、`节点心跳（7 天内）查询失败或超时（每条查询限 10 秒）` | [7](#7-数据库或-redis-连不上连接满慢)（锁等待、DDL 或 VACUUM FULL 卡住某张表时会出现） |
| `IP 库：DB-IP … 下载到的文件与钉住的 SHA-256 不一致` | [20. IP 归属地库](#20-ip-归属地库钉住的版本回滚日期)（摘要不符不装、旧库保留；换钉照本章） |

续期单元 `pandora-tls-renew.service` 记为 failed 也指到第 4 章。续期自己不往外推告警：结论由巡检读，随心跳交给值班（xiaobai 2026-12-19 定，去掉 Telegram）。

面板自己的数据巡检（worker 的 `report:integrity`，每 30 分钟）不走 `healthcheck.sh`：告警发到后台配置的 Telegram 管理员群组，文案以 `数据巡检发现异常` 开头，后台仪表盘「要处理」出红色的「数据巡检」格，见 [16. 数据巡检告警](#16-数据巡检告警)。

后台系统状态里「支付渠道连通」「业务指标」两行不可用时进告警中心（标题「系统组件不可用：…」），同样不走 `healthcheck.sh`，见 [5.1 支付渠道连不通、很久没有成交](#51-支付渠道连不通很久没有成交)。

后台仪表盘「要处理」出「证书异常」格（节点证书申请失败或快到期）同样不走 `healthcheck.sh`，见 [11.5 节点证书申请失败](#115-节点证书申请失败cert_pending-久不消失cert_expired仪表盘证书异常)。

**巡检怎么跑。**

- `healthcheck.sh` 与 `pandora-health.service` / `pandora-health.timer` 随安装器装好，首装与升级都 `enable --now`。看它在不在跑：`systemctl list-timers pandora-health.timer`。
- 以 root 跑、只读；唯一写的是 `/var/log/pandora/health.log`。没问题只追一行 `OK`；有问题单元记为 failed（`systemctl --failed` 看得见）。告警只随心跳交给外部探测站（下一条），值班线程跑 prod-ops 的 `check.sh` 读 `health.log` 里的原文；生产 `deploy.env` 里留着的 `PANDORA_ALERT_TG_*` 不再读（xiaobai 2026-12-19 定，去掉 Telegram）。
- `deploy.env` 设了 `PANDORA_HEARTBEAT_URL`（外部探测站的心跳地址，形如 `https://<探测站心跳应用>/hb/<令牌>`，见 `tools/watch/README.md`）时，每一轮不论结论都 POST 一次 `status=ok|alert&problems=<条数>`，不带告警文案；地址同样只经标准输入。探测站约 25 分钟收不到就报「生产机失联」：整机宕机、断网、巡检 timer 停了，本巡检自己发不出告警的情况由它报。发送失败只往 journal 写「心跳发送失败」（`journalctl -u pandora-health -n 20`），不改本轮结论。
- 查库直接以 `postgres` 经 `127.0.0.1:POSTGRES_PORT` 连（口令取 `deploy.env`），连库 5 秒放弃、每条查询限 10 秒；第一条 `SELECT 1` 失败后其余查库项跳过，只记一条「数据库连不上」。
- Redis 连接串取 `secrets.env` 的 `PANDORA_REDIS_URL`；worker 心跳看 asynq 写在 Redis 里的服务器与调度器心跳（每 5 秒一次，10 秒过期）。
- 首装后到配好备份之前，会有一条「备份目录里没有任何备份」的告警，这是真告警：去第 9 章把备份配好。

---

## 1. 面板 5xx / 服务起不来

### 怎么确认

- 先看状态码是谁回的：
  - **502**：nginx 连不上 `pandora-serve`，进程没起来或卡死了。API 路径（`/v1/…`、后台前缀下的 `/v1/…`）回的是 JSON 信封 `service_unavailable`，`request_id` 是 nginx 的（在 `/var/log/nginx/pandora-access.log` 里按 `request_id=` 查），面板日志里没有这条。
  - **503**：面板自己说依赖不可用（就绪检查失败、并发名额满），信封 `service_unavailable`，`request_id` 在面板日志里查得到。nginx 的限速与连接数超限回 **429**（主域名 API 路径是 `rate_limited` 信封，订阅域名只回状态码），不再是 503。
  - **504**：两种来源。信封里的 `request_id` 在面板日志里查得到，是面板自己的请求超时（`timeout`，`http.public.request_timeout` / `http.admin.request_timeout`，缺省 25 秒）；查不到、只在 nginx 访问日志里，是 nginx 等上游超时（`proxy_read_timeout`）。多半是库慢，转第 7 章。
  - **500**：面板内部错误，响应体里有 `req_id`。
- 看进程和日志：

  ```bash
  systemctl status pandora-serve --no-pager          # Active、最近一次退出码、有没有 oom-kill
  journalctl -u pandora-serve -n 50 --no-pager      # 启动失败的原因（配置校验、连库、连 Redis）
  sudo tail -n 200 /var/log/pandora/serve.log | grep -E '"level":"(error|warn)"'
  ```

### 常见原因

| 现象 | 原因 |
|---|---|
| `journalctl -u pandora-serve` 里是配置错误 | `config.yaml` 或 `secrets.env` 不合法，原因写在报错里。生产（`env: production`）要求 `public_base_url` 是 `https://域名` 或 `https://公网IPv4`、不带端口和路径，HTTP 只绑回环，节点 gRPC 配了 `grpc.node.public_host`；秘密写进 `config.yaml` 也会拒绝启动 |
| 报错是连库或连 Redis | 依赖没起来或连接串不对，转第 7 章 |
| `systemctl status` 里有 `oom-kill` | 撞了单元的内存上限（`MemoryMax`），systemd 隔 5 秒重启 |
| 进程 active，`/readyz` 却超时 | 卡死。先看 `serve.log` 最后的错误，再重启 |
| nginx 本身不在跑 | `nginx -t` 看配置；证书文件缺失见第 4 章 |

**worker 一节。** 后台任务（通知派发、支付查单、到期、续费、证书签发、保留期清理……）都在 `pandora-worker` 里跑。它停了，网页照常能打开，但这些事都不再发生。巡检看的是 asynq 在 Redis 里的心跳：

- `worker 没有心跳`：worker 进程不在、卡住，或连不上 Redis。先 `systemctl status pandora-worker`，再看 `journalctl -u pandora-worker -n 50` 与 `worker.log`。
- `定时任务调度器没有心跳`：worker 在处理队列，但定时任务的调度器没起来，到期、续费、清理都不会排进队列。看 `worker.log` 里调度器的报错。
- `读不出 worker 心跳` / `读不出定时任务调度器心跳`：Redis 能 PING 通，但读那两个键报错（多半是有人手工改过同名键），转第 7 章的 Redis 一节。

### 处理

1. 依赖先行：`systemctl status postgresql@18-main redis-server --no-pager`，两个单元应为 `active (running)`。
   - **【写】** 没起来：`systemctl start postgresql@18-main redis-server`，起不来看第 7 章。
2. 按报错改 `config.yaml` 或 `secrets.env`。改之前先复制一份：`cp -p /etc/pandora/config.yaml /etc/pandora/config.yaml.bak.$(date +%s)`。
3. **【写】** `systemctl restart pandora-serve`（或 `pandora-worker`），再用第 0 节的探针确认。重启 serve 会断开全部节点的 gRPC 会话，节点几秒内自己重连并重新对齐配置与名单。
4. 卡死的进程，重启前先抓现场：config 里配了只绑回环的 pprof 地址时，从那个端口取 goroutine 转储。

### 什么时候升级处理

依赖都正常、配置也没报错，500 仍然持续出现，或者进程反复 OOM：带上 `req_id`、对应的日志行（先去掉邮箱、IP 等个人信息）和所装发布包的版本，提给开发。

---

## 2. 管理员进不来

### 怎么确认

按用户看到的现象对号：

| 现象 | 去看 |
|---|---|
| 后台地址打不开、404，或者落到了用户端首页 | 前缀不对。`sudo /opt/pandora/deploy/admin-url.sh` 重新打印完整地址；地址要以 `/` 结尾 |
| 浏览器提示证书不安全 | 面板在用自签证书，转第 4 章 |
| 提示「邮箱或密码不正确」 | 下面的审计查询 |
| 429，或「请求太频繁」 | 登录限速：面板按 IP 每分钟 `ratelimit.auth_per_min` 次（缺省 10），nginx 另有边缘限速 |
| 口令对了也进不去，提示稍后再试 | 同一账号 15 分钟内失败 10 次，暂停 15 分钟（期间口令正确也拒） |
| 能登录，保存时全部失败、提示只读 | 降级开关 `admin.writes` 被关了，到「安全 › 防御 › 设置」里的降级开关打开 |
| 在用户端用管理员账号登录被拒 | 设计如此：管理员账号不能登录用户端，请走后台地址 |
| 登录后隔一阵被踢回登录页 | 后台会话 7 天、空闲 2 小时过期 |
| 用着用着突然掉线，审计里有 `session.refresh_reuse` | 下面「refresh 重放」 |

「邮箱或密码不正确」对外是同一句话，背后有几种情况。审计里记了真实原因（同一来源 10 分钟内只记一条）：

```bash
pg -c "SELECT occurred_at, data->>'reason' AS reason FROM audit_events WHERE action = 'user.login_failed' AND data->>'audience' = 'admin' ORDER BY occurred_at DESC LIMIT 20;"
```

`reason` 的取值：`invalid_credentials`（不存在或口令错）、`account_inactive`（停用）、`not_admin`（不是管理员）。

列出全部管理员及其状态（只读）：`pandora-as-service admin list`。

### 常见原因

- 前缀记错或被改过（`deploy.env` 的 `PANDORA_ADMIN_PATH`，nginx 按它渲染）。
- 站点在 Cloudflare 后面，但没配真实 IP 信任表：所有人共用 Cloudflare 的几个出口 IP，限速很快就满。启用方法见 `deploy/update-cloudflare-realip.sh` 的说明。
- 唯一的管理员忘了口令，或者被取消了管理员。

### 处理

- 限速与失败暂停：等它过期，不要手工删 Redis 里的键。
- **【写】** 重置口令。会吊销这个账号的全部会话，并清掉登录失败暂停。口令只经标准输入：

  ```bash
  exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
  read -rsp '新密码：' p && echo && printf '%s\n' "$p" | sudo systemd-run --pipe --quiet --uid=pandora \
    -p EnvironmentFile=/etc/pandora/secrets.env /opt/pandora/bin/pandora admin reset-password --email <管理员邮箱> --password-stdin; unset p
  ```

- **【写】** 一个管理员都没有了（`pandora admin has-admin` 退出 3；退出 1 是连不上库或配置错，不等于没有）：同样的写法，子命令换成 `create --email <邮箱> --password-stdin`。
- **【写】** 账号在、只是不是管理员了：`pandora-as-service admin grant --email <邮箱>`（会吊销它的用户端会话）。

### refresh 重放（session.refresh_reuse）

面板见到一枚已经被换下的 refresh cookie 再出现（超过 30 秒宽限的上一代，或更早的任一代），就认为 cookie 落在了两个人手里，吊销整条会话并写这条审计（用户端、后台同一套）。只读查最近的记录：

```bash
pg -c "SELECT occurred_at, resource_id AS user_id, data->>'audience' AS audience, data->>'session_id' AS session_id FROM audit_events WHERE action = 'session.refresh_reuse' ORDER BY occurred_at DESC LIMIT 20;"
```

- 偶尔一条、用户重新登录后不再出现：多半是误报。已知三种：轮换的响应丢了（关页、断网）而浏览器过了 30 秒才重试；服务端卡顿超过 30 秒，排队的旧请求晚到；浏览器还原了旧的 cookie（还原配置文件、同步或备份）。看同一时间前后 `serve.log` 里这个用户的 refresh 是否有 5xx 或慢请求。
- 同一用户反复出现、或伴随陌生 IP 的登录：按 cookie 被盗处理。**【写】** 重置这个账号的口令（会吊销全部会话，命令见上），并提醒用户检查设备与浏览器扩展。
- refresh 的各代由主密钥加每条会话在 Redis 里的随机种子算出：只泄漏主密钥或只泄漏 Redis 都伪造不了。两者同时疑似泄漏时按升级处理：要让全部会话失效。主密钥目前不能轮换（封存与多处 HMAC 都依赖它），不要自行替换，否则数据会读不出来。

### 什么时候升级处理

审计里查不到对应的失败记录，而 `admin list` 显示账号正常：带上登录请求的 `req_id` 和 `serve.log` 里的对应行，提给开发。

---

## 3. 节点离线或不上报心跳

节点端 `pandora-native` 用一次性令牌接入后，拿面板 CA 签的客户端证书，经 gRPC（`:9443`，面板直接终结 mTLS，不经 nginx）和面板保持一条长连接的会话：建流先发 Hello，面板对齐后回 Welcome 并下发配置与用户名单，之后节点按 Welcome 给的间隔报心跳、流量与机器指标。面板把心跳写进服务器的 `last_heartbeat_at`；超过 90 秒没有心跳的服务器算离线。

**三条通道互备**（`grpc.node.channel_addr`，缺省 `:9444`，与 9443 同一张面板 CA 证书）：gRPC（9443）、WebSocket（9444，帧内再跑一层 TLS + 客户端证书，所以外层可以经 Cloudflare 等 CDN 终结）、HTTPS 长轮询（9444，直连 mTLS）。节点按后台「系统设置 › 站点设置 › 域名分工」里的「节点主用通道」排序（缺省 gRPC 在前），一条通道连续失败两次就换下一条，连上后每 10 分钟探一次主用通道、通了就切回。后台服务器列表的副行与详情「机器」段写着每台机器现在走的通道（「经 gRPC / WebSocket / HTTPS 轮询」）。改主用通道只对下一次建流生效，在途连接不断。

### 怎么确认

- 后台「网络 › 节点与服务器」：服务器页看在线、最近心跳、节点端版本；节点页看每个节点的运行状态（运行中 / 降级 / 生效失败）与原因。服务器详情里能看到接入身份（证书序号、到期时间、是否吊销）。
- 库里看心跳（只看就绪与排空中的服务器）：

  ```bash
  pg -c "SELECT name, status, agent_version, last_heartbeat_at, now() - last_heartbeat_at AS ago FROM servers WHERE deleted_at IS NULL AND status IN ('ready','draining') ORDER BY last_heartbeat_at NULLS FIRST LIMIT 50;"
  ```

- 面板这一侧的会话日志（`serve.log`，JSON，按 `node_id` 或服务器 id 过滤）：

  ```bash
  sudo grep -E '节点会话已建立|被同一服务器的新流取代|建流复核发现身份已失效|建流对齐超时|未认证的节点|校验节点身份失败|节点接入被拒|节点接入失败|记录心跳失败' /var/log/pandora/serve.log | tail -n 30
  ```

- 节点机上：

  ```bash
  systemctl status pandora-native --no-pager
  journalctl -u pandora-native -n 100 --no-pager
  pandora-native --version
  # 从节点机测到面板 gRPC 端口的 TCP 连通（证书是面板自己的 CA 签的，不要用浏览器式的校验去测）
  timeout 5 bash -c '</dev/tcp/<面板 gRPC 主机>/9443' && echo reachable
  timeout 5 bash -c '</dev/tcp/<面板 gRPC 主机>/9444' && echo channel-reachable
  ```

对用户的影响：

- 从没上报过心跳的节点不进订阅；心跳过期的节点在订阅里降级（同一份订阅里还有新鲜节点时不下发它）。
- 心跳只说明「节点和面板之间的会话」。节点内核可能照常在转发，所以离线不一定等于用户连不上；节点有落盘缓存，面板暂时不可达时照常用上一份配置和名单服务。

### 常见原因

**全部节点同时掉线**（巡检告警就是这一种），先查面板：

| 原因 | 怎么认 |
|---|---|
| `pandora-serve` 没在跑或刚重启 | 第 0 节；重启后节点几秒内应自己重连 |
| 9443 被防火墙或安全组挡了，或 `grpc.node.public_host` 改过、与节点配置里的面板地址对不上 | 节点机上连 9443 超时；节点日志里连接失败。只挡了 9443 时节点会自己换到 9444 的 WebSocket / HTTPS，后台服务器副行会显示「经 WebSocket」；两个端口都不通才整体离线 |
| 9444 没放行（旧机器升级上来的防火墙没加这条）| 节点只剩 gRPC 一条路，没有备用；`ufw allow 9444/tcp` 或安全组放行 |
| 库不可用 | 会话建不起来（建流对齐要读库），转第 7 章 |
| 面板 CA 或服务端证书出问题 | `serve.log` 里有 `续签节点 gRPC 服务端证书失败` |

**个别节点掉线**，查节点：

| 原因 | 怎么认 |
|---|---|
| `pandora-native` 停了或反复崩溃 | `systemctl status` 与 `journalctl` |
| 节点在报心跳，只是入站有问题（后台显示「生效失败」「降级」） | 见第 11 章 |
| 接入身份被吊销、过期，或服务器被删、退役 | 面板日志 `建流复核发现身份已失效` / `未认证的节点`；节点收到 Tombstone 后停止重连，日志说面板明确拒绝了这个节点 |
| 同一台服务器又接入了一次（重装） | 面板日志 `被同一服务器的新流取代`：旧身份被新身份取代，旧进程该停 |
| 节点机时钟偏差太大 | TLS 握手失败（证书「尚未生效」或「已过期」）；节点机上 `timedatectl` 看 `System clock synchronized` |

### 处理

1. 面板侧原因按对应章节修。
2. **【写】** 节点进程：`systemctl restart pandora-native`。会断开这个节点上的用户连接。
3. **【写】** 时钟：启用时间同步，例如 `timedatectl set-ntp true`，或者装 chrony。
4. **【写】** 身份失效：在后台这台服务器的详情里签发一键安装令牌，在节点机上执行生成的安装命令，重新接入（见第 11.4 节）。
5. 手工改库（不经后台）改了名单或配置相关的表（订阅、配额、用户状态、套餐线路、节点池、用户组、节点配置、服务器）：面板不会马上下发。会话管理器靠「纪元」发现变化，手工 SQL 不动纪元，要等下一次纪元变化（后台任何一次相关的改动都会触发），Redis 读不到纪元时每 15 秒全量比对一次。急的话 **【写】** `systemctl restart pandora-serve`，节点重连时全量重新对齐。能在后台改的，一律在后台改。
6. 面板刚升级、`serve.log` 里出现 ERROR「同一上报编号内容不同，不入账」：带入口链式成员的上报（C3 #79 之后的节点端）在升级前的面板上已经入账、回执丢了，升级后节点原样重发，新面板换了摘要算法就认不出是同一份。照样回执、不重复扣，账是对的；升级那一阵每台服务器至多一次，属正常，不用处理。升级之后过了一个上报周期还在反复出现，才按「什么时候升级处理」提给开发。

### 什么时候升级处理

面板侧探针正常、9443 通、节点进程在跑、时钟也对，会话仍然建不起来：带上服务器 id、`serve.log` 里含这个 id 的行，以及节点上最近 100 行 `journalctl -u pandora-native`（里面没有私钥），提给开发。

---

## 4. 面板 HTTPS 证书续期失败

证书由 `deploy/edge-tls.sh` 管理，nginx 只读 `/etc/pandora/tls/live/`。`pandora-tls-renew.timer` 每天 03 点和 15 点各跑一次 `edge-tls.sh renew`（随机延后最多 1 小时），结论写进 `/var/lib/pandora/tls/status`。这里只管面板自己的 HTTPS；节点入站证书放在节点机上（见 `docs/node-certificates.md`），节点与面板之间的 gRPC 证书由面板自己的 CA 签，不归这里。

### 怎么确认

```bash
sudo /opt/pandora/deploy/edge-tls.sh status     # 证书来源、到期时间、签发者、上次检查的结论
cat /var/lib/pandora/tls/status                  # RESULT=ok|warn|error，MESSAGE 是原因
systemctl status pandora-tls-renew.service --no-pager
systemctl list-timers pandora-tls-renew.timer
journalctl -u pandora-tls-renew -n 100 --no-pager
# 从外面看 nginx 实际下发的证书
echo | openssl s_client -connect <面板地址>:443 -servername <面板域名> 2>/dev/null | openssl x509 -noout -issuer -enddate
```

`status` 的「证书来源」决定往哪查：

| 来源 | 是什么 | 谁续期 |
|---|---|---|
| `lego` | 公网 IP 的 Let's Encrypt 证书，约 6 天 | 本 timer，过半就续（约剩 3 天） |
| `certbot` | 域名的 Let's Encrypt 证书，90 天 | Debian 自带的 `certbot.timer`；本 timer 只负责证书换了就 reload，快到期时补续一次。`status` 多一行「续期校验」 |
| `selfsigned` | 申请失败时的自签兜底 | 本 timer 每次都重试申请正规证书，成功就无缝换上 |
| `custom` | 运维自己放的证书 | 不替换、不续期，自己管 |

### 常见原因（按 MESSAGE 或告警文案）

| 文案 | 原因 |
|---|---|
| `lego 续期失败（输出见上）：确认 80 端口从公网可达` | 80 被安全组或防火墙挡了，或者这个 IP 已经不是本机的公网地址 |
| `仍在用自签证书：…` | 申请正规证书失败，冒号后面是原因。最常见的还是 80 不通；域名证书还要求域名解析到本机 |
| `certbot 续期失败（报错见 journalctl -u pandora-tls-renew 与 /var/log/letsencrypt/letsencrypt.log）` | 看那两处日志 |
| 「续期校验」显示 `webroot 还指着别处` 或 `找不到续期配置` | certbot 的续期配置没走面板的校验目录 `/var/www/pandora-acme`，续期会 404。`renew` 每次会自动改正（改前备份到 `/var/backups/pandora-edge/letsencrypt-renewal-*`），修不好的原因记进 status |
| `证书已更新但 nginx -t 不通过，没有 reload` | nginx 配置坏了，`nginx -t` 看哪一行 |
| `在用的证书不覆盖面板地址 …（对外地址改过？）` | `config.yaml` 的 `public_base_url` 换了主机 |
| `证书还剩 N 小时到期，续期没成功`、`证书已过期` | 上面几种原因拖到了临界点 |
| 巡检：`取不到 https://… 在用的证书` | nginx 没在 443 上提供 HTTPS |
| 巡检：`证书续期 timer 超过 36 小时没跑` | timer 没启用，或者机器关过机 |

### 影响

证书过期或退回自签时：浏览器提示不安全；校验证书的支付渠道可能推不进回调（第 5 章）。节点的 gRPC 会话不受影响（它用面板自己的 CA）。

### 处理

1. 先确认 80 端口从公网可达。在另一台机器上执行 `curl -sI http://<面板地址>/.well-known/acme-challenge/x`：应回 404。超时说明被挡了；308 说明 nginx 配置不是本面板的模板。
2. **【写】** 修好之后立即续一次。证书没换就不 reload：

   ```bash
   exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
   sudo systemctl start pandora-tls-renew.service      # 等价于 edge-tls.sh renew
   sudo /opt/pandora/deploy/edge-tls.sh status
   ```

3. **【写】** 来源是 `selfsigned`：`sudo /opt/pandora/deploy/edge-tls.sh issue`。
4. **【写】** timer 没启用：`systemctl enable --now pandora-tls-renew.timer`。
5. **【写】** 对外地址改过：`sudo /opt/pandora/deploy/edge-tls.sh setup`。它会重新渲染 nginx，`nginx -t` 不过就换回原配置（原配置备份在 `/var/backups/pandora-edge/`）。
6. 域名证书想先验证续期能不能成：`sudo certbot renew --dry-run --cert-name <域名>`。它走 Let's Encrypt 测试环境，不换证书。
7. 不要反复手动 `issue`。Let's Encrypt 有频率限制，撞上了只能等。

### 什么时候升级处理

80 从公网可达、域名解析也对，`lego` 或 `certbot` 仍然失败：带上 `journalctl -u pandora-tls-renew` 的输出（里面没有私钥）和 `edge-tls.sh status`，提给开发。

---

## 5. 支付回调没到账 / 订单卡住

支付渠道把回调推到 `https://<面板地址>/v1/webhooks/payments/<渠道编码>`（serve 收）。回调丢了也有兜底：worker 每分钟跑一轮主动查单，向渠道查未付的单，查到已付就和回调走同一条路入账。

回调地址的前缀可以单独设：后台「支付 › 支付渠道」的「回调地址」卡片（`payment.notify_base_url`，只收 https）。留空 = 用面板地址（后台改过主域名就是主域名，见第 15 章）。单独设的域名要自己解析到面板、并由前面的反向代理或 CDN 终止 TLS 后转给面板（`render-nginx.sh` 只生成面板地址这一个 server，不会替你加这个域名）。从面板地址改成单独前缀（或改回面板地址）时，之前建的 CoinPayments 发票仍能按原地址验签入账；在两个单独前缀之间直接切换时，用旧前缀建、还没回调的 CoinPayments 发票会验签失败，靠 worker 的主动查单补记；渠道卡片上显示的回调地址就是现在生效的那个。

加密货币渠道（BTCPay Server、CoinPayments）：
- BTCPay 的回调不随发票下发，要在 BTCPay 商店「Settings › Webhooks」里新建一个 Webhook：地址填渠道卡片上的回调地址，事件至少勾选 Invoice settled / expired / invalid，密钥与后台渠道里填的 Webhook 密钥一致。只有「已结算」且不是在 BTCPay 里手动标记的发票才自动入账；手动标记、部分付款都不自动入账，按下面「处理」里的线下办法核对。
- BTCPay 商店「Settings › Checkout」里的付款容差（Payment tolerance）必须保持 0：大于 0 时少付但在容差内的发票也会直接变成「已结算」，回查到的发票金额仍是全额，面板没法从金额上看出少付。面板对「已结算」但附加状态是部分付款（PaidPartial）的发票按待定处理、不入账，这只是兜底，容差仍要设 0。
- 给面板单独建一个 BTCPay 商店，不要在同一个商店里再接 POS、Pay Button 或别的系统：那些发票的回调也会发到面板，面板找不到对应的支付会回 4xx / 5xx，BTCPay 会一直重投并把 Webhook 标成失败。面板入账时还会核对发票号必须是这张支付建单时存下的那张，别的发票即使金额和单号对得上也不会入账。
- CoinPayments 的回调地址随每张发票下发，不用在商户后台配。商户后台「接受部分付款」与「少付容差」请保持关闭（0）：开了以后少付的发票也会变成 completed，面板发现实收低于应收会按待定处理、不入账。

### 怎么确认

- 后台「订单 › 订单」，找到这张单，看状态和支付尝试。
- 日志里找回调与查单：

  ```bash
  sudo grep -E '支付回调已处理|支付回调入账失败' /var/log/pandora/serve.log | grep '<订单号>' | tail
  sudo grep -E 'payment query patrol done|巡检查单未成|查单结果与支付意图金额不符' /var/log/pandora/worker.log | tail -n 5
  ```

- 库里看这张单和收到的回调：

  ```bash
  pg -v no='<订单号>' <<'SQL'
  SELECT order_no, status, total_amount, expires_at, paid_at FROM orders WHERE order_no = :'no';
  SELECT received_at, processing_status, left(processing_error, 160) AS error
    FROM payment_events WHERE raw_payload::text LIKE '%' || :'no' || '%' ORDER BY received_at;
  SQL
  ```

- 全局看有没有卡住的回调（收到超过 1 分钟还没处理）：

  ```bash
  pg -c "SELECT processing_status, count(*), min(received_at) FROM payment_events WHERE processing_status = 'pending' AND received_at < now() - interval '1 minute' GROUP BY 1;"
  ```

### 常见原因

| 原因 | 怎么认 |
|---|---|
| 渠道连不上回调地址：证书自签或过期、防火墙或 WAF 拦截、对外地址改过 | 一条回调都没有。从外网 `curl -sS -o /dev/null -w '%{http_code}\n' https://<面板地址>/v1/webhooks/payments/<渠道编码>` 应回 4xx（报文不全），超时或 TLS 报错就是这一类 |
| 商户密钥不对 | 回调验签失败，不入账 |
| BTCPay Webhook 密钥不一致、Webhook 没建或没勾事件 | BTCPay 商店的 Webhook 投递记录里是 401，或者根本没有投递；面板这边验签失败不入账 |
| CoinPayments 回调时间戳偏差超过 5 分钟、回调地址被代理改写 | 回调验签失败；面板机器的时间要用 NTP 校准，回调前缀改过的话核对发票建出时的地址 |
| 付款时订单已经取消或过期；一张单付了两笔 | 订单状态是 cancelled / expired，这笔钱进了「挂账」 |
| 金额或币种对不上 | `查单结果与支付意图金额不符，未入账`，或回调的 `processing_error` 写明 |
| worker 没在跑 | 主动查单不跑，转第 1 章 worker 一节 |

### 处理

1. 回调进不来的原因按上表修（证书见第 4 章）。修好之前，主动查单会继续补记。
2. **【写】** 订单详情里点「向渠道查单」。它只把渠道用商户密钥确认过的那笔记上，金额币种不符照样拒绝，可以重复点。
3. **【写】** 商户密钥：在「支付 › 支付渠道」里改，留空表示不改。
4. **【写】** 钱进了挂账：到「订单 › 待处理到账」核对后「转入余额」（这是写操作，先核对清楚；后台没有再输一次口令的步骤）。
5. 不要用 SQL 改订单、支付、账本表。

### 什么时候升级处理

同一个入账错误反复出现；「向渠道查单」报金额不符，而渠道后台显示金额是对的；账本对不上。带上订单号、`req_id` 和对应的日志行，提给开发。订单号和用户信息不要贴到公开的地方。

---


### 5.1 支付渠道连不通、很久没有成交

渠道挂了、回调根本没来时不报错，只表现为没有成交。系统状态里两行专门抓这种情况，都由 serve 每 5 分钟评估一次，不可用时进告警中心：

- **支付渠道连通**：每小时用已保存的配置给每个启用且收新单的在线渠道发一次只读请求（和后台「测试连通」同一个请求，不建单、不记审计）；没连通的 5 分钟后复测，连续两次没连通才判不可用、告警。说明里写着渠道名和原因（超时、HTTP 401、凭据不全）。处理：去后台「支付 › 支付渠道」点那个渠道的「测试连通」看渠道原话；401、403 多半是密钥在渠道那边被改了或吊销了，超时多半是渠道站点挂了或被墙。连不上又一时修不好时，把它停收新单，用户就只看到能用的渠道。
- **业务指标**：三样各比各的，都按这个站自己的节奏，不写死小时数。
  - 成交：近 14 天在线收款（不含线下收款）里相邻两笔最长隔了多久，就是这个站最安静时的样子（夜里、周末都在里面）。现在距上一笔超过它告警（只在系统状态页显示，至少 6 小时），超过它的 1.5 倍、且至少 12 小时才判不可用、进告警中心，最多等 48 小时。14 天不到 14 笔不判。
  - 注册、订阅拉取：最近 6 小时和前 6 天同一个 6 小时的中位数比，不到一半告警、不到五分之一不可用。中位数太小不判：注册不到 10、拉取不到 100。
  - 处理：先看「支付渠道连通」那一行；渠道连得通却没有成交，自己下一单走到付款页、付一笔小额，看卡在哪一步（建单失败用页面上的请求号去 serve.log 里找，付了没到账按上面第 5 章查回调）。拉取骤降先看订阅域名能不能打开（第 14 章），注册骤降看人机验证与发信（第 19 章、第 6 章）。真的是生意淡（放假、停了推广）就不用管，回到平常的量后自动收口。

## 6. 通知积压

业务里「决定要通知」只是往投递表里插一行，worker 每 30 秒派发一轮。每条投递最多试 5 次，用完转成 `failed`，之后不再自动重发。

### 怎么确认

- 后台仪表盘的系统状态卡片：排队、重试中、累计失败。
- 库里按状态和错误汇总：

  ```bash
  pg -c "SELECT channel, status, count(*), min(created_at) AS oldest FROM notification_deliveries WHERE status IN ('queued','failed') GROUP BY 1, 2 ORDER BY 1, 2;"
  pg -c "SELECT left(error_message, 120) AS error, count(*) FROM notification_deliveries WHERE status IN ('queued','failed') AND error_message IS NOT NULL AND created_at > now() - interval '6 hours' GROUP BY 1 ORDER BY 2 DESC LIMIT 10;"
  ```

- 日志：`sudo grep -E 'notify: (发送失败|尝试用尽|模板缺失|收件地址格式不正确)' /var/log/pandora/worker.log | tail`。

### 常见原因

| 原因 | 怎么认 |
|---|---|
| SMTP 不通、口令改了、发信被服务商限流 | `error_message` |
| 降级开关 `notify.email` 关着 | 邮件只排队不发，这是开关的设计。打开后按原顺序继续发 |
| worker 没在跑 | 转第 1 章 worker 一节 |
| 库慢 | 转第 7 章 |

收件人不能发、渠道没配置的会记成 `suppressed`，不是失败，也不算积压。

### 处理

1. 到后台通知渠道的设置里修好配置，用「测试发送」确认能发出去。
2. **【写】** 检查「安全 › 防御 › 设置」里降级开关中的 `notify.email`。
3. 修好之后，排队中的会自动发完。已经 `failed` 的不会重发，不要直接改库。

### 什么时候升级处理

渠道测试发送成功，队列仍然不动：带上 `worker.log` 里那几行，提给开发。

---

## 7. 数据库或 Redis 连不上、连接满、慢

### 怎么确认

- 现象：第 0 节的就绪探针回 503；日志里有 `too many clients`（SQLSTATE 53300）、`canceling statement due to statement timeout`（57014）或 `context deadline exceeded`；nginx 有 504。
- 库进程本身：

  ```bash
  systemctl status postgresql@18-main --no-pager
  tail -n 50 /var/log/postgresql/postgresql-18-main.log       # 慢语句、锁等待、OOM、磁盘满
  journalctl -u postgresql@18-main --since '30 min ago' --no-pager
  ```

- 连接与长事务：

  ```bash
  pg -c "SELECT usename, state, count(*) FROM pg_stat_activity WHERE backend_type = 'client backend' GROUP BY 1, 2 ORDER BY 3 DESC;"
  pg -c "SHOW max_connections;"
  pg -c "SELECT pid, usename, state, now() - xact_start AS xact_age, wait_event_type, left(query, 80) AS query FROM pg_stat_activity WHERE xact_start < now() - interval '1 minute' ORDER BY xact_start;"
  pg -c "SELECT pid, pg_blocking_pids(pid) AS blocked_by, left(query, 80) AS query FROM pg_stat_activity WHERE cardinality(pg_blocking_pids(pid)) > 0;"
  ```

  serve 与 worker 以 `pandora_app` 连，迁移以 `pandora_owner` 连。连接预算：`max_connections`（`/etc/postgresql/18/main/conf.d/pandora.conf`）要放得下 serve 的池（config `database.max_conns`，缺省 30）、worker 的池、超级用户保留与维护余量。三者之和由 `panel/internal/pkg/config/db_budget_test.go` 对着发布包里的 `postgresql-pandora.conf` 与 worker 单元核（余量 10 条，为什么是 10 写在那里）；改其中一处时它会提醒另外两处。它只核发布包里带的缺省：机器上 `/etc/pandora/config.yaml` 的 `database.max_conns`、单元引用的 EnvironmentFile 里的覆盖都不在它眼里，演练前要在那台机器上另外核一遍。

- Redis：

  ```bash
  systemctl status redis-server --no-pager
  journalctl -u redis-server -n 50 --no-pager
  ```

  Redis 只绑回环、有口令；连接串在 `secrets.env` 的 `PANDORA_REDIS_URL`。会话、限流计数、asynq 队列与实时推送都在 Redis 里，它配了 `noeviction` 与 AOF：内存满时写入报错而不是丢键。

### 常见原因

| 原因 | 怎么认 |
|---|---|
| PostgreSQL 单元挂了或反复重启 | `systemctl status postgresql@18-main`；日志里有 OOM 或磁盘满（转第 8 章） |
| 某个会话 `idle in transaction`，或者手工跑的语句占着锁 | 第三、四条查询 |
| 改大了连接池，或多开了实例，总数超出 `max_connections` | 第一条查询各用户的连接数 |
| 保留期清理积压，表越来越大、查询越来越慢 | `worker.log` 里有清理失败 |
| Redis 没起来、口令改了 | `Redis 连不上`；serve 与 worker 都会报连 Redis 失败 |
| Redis 内存满 | 日志 `OOM command not allowed when used memory > 'maxmemory'`：会话写不进、任务排不进队。先查是什么占的（`MEMORY STATS`），再评估调高 `maxmemory` |

**自动拉起被杀掉的 PostgreSQL。** PostgreSQL 的 drop-in 写了 `OOMPolicy=continue`：被 OOM 杀掉的多半是某个后端连接，单元不停，postmaster 自己做崩溃恢复。postmaster 本身真被杀了（`kill -9`、OOM 杀到它本身），drop-in 的 `ExecStopPost` 跑 `deploy/pg-revive.sh`：systemd 说 postmaster 是被信号杀掉的、且这个单元没有 `systemctl stop`/`restart` 在处理，就排一个 5 秒后的 `systemctl start`（`journalctl -t pandora-pg-revive` 有记录）；60 秒内再死一次就不再拉。**要让一个被杀掉的库保持停着**，先 `systemctl stop pandora-pg-revive-18-main.timer` 取消排好的拉起（5 秒窗口内），之后再 `systemctl stop postgresql@18-main`。有意停库（`systemctl stop`、`pg_ctlcluster 18 main stop`）不会被拉回来。

### 处理

1. **【写】** 先取消、再终止。取消只停当前语句，终止会断开连接、回滚它的事务：

   ```bash
   exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
   pg -c "SELECT pg_cancel_backend(<pid>);"
   pg -c "SELECT pg_terminate_backend(<pid>);"   # 取消不管用时
   ```

   只动确认过的那个 pid。不要终止迁移会话，处理迁移见第 10 章。
2. **【写】** 重启库：`systemctl restart postgresql@18-main`；重启 Redis：`systemctl restart redis-server`（AOF 落盘，会话与队列不丢）。期间整个面板不可用，serve 与 worker 会自动重连。
3. **【写】** 调连接预算：数据库参数改发布包里的 `deploy/postgresql-pandora.conf` 再重跑安装器（它整份覆盖机器上那份）；只改机器上那份，下次安装会被覆盖。

### 什么时候升级处理

同一条业务语句反复慢，或者保留期清理一直失败：带上 PostgreSQL 日志里那条语句（先去掉其中的个人信息）和库体积，提给开发。

---

## 8. 磁盘满

### 怎么确认

```bash
df -h / /tmp
du -xsh /var/log/pandora /var/log/nginx /var/log/postgresql /var/lib/redis /var/backups/pandora /var/backups/pandora-edge /var/lib/postgresql 2>/dev/null
journalctl --disk-usage
pg -c "SELECT pg_size_pretty(pg_database_size(current_database()));"
pg -c "SELECT relname, pg_size_pretty(pg_total_relation_size(relid)) AS size FROM pg_catalog.pg_statio_user_tables ORDER BY pg_total_relation_size(relid) DESC LIMIT 15;"
```

后果：库写不进去，所有写操作失败，PostgreSQL 可能直接停掉；Redis 的 AOF 写不进去后拒绝写入；备份、证书续期也会失败。

### 常见原因

- **备份堆积。** 备份都会自己清：核心备份 2 天内的每份都留，再往前每天留最新一份，留 `deploy.env` 的 `PANDORA_BACKUP_RETENTION_DAYS` 天（缺省 14），`full/` 里的全量留最新 2 份，`pre-upgrade/` 里的升级前备份留最新 2 份、超过 7 天的也删（安装器在新的一份核过之后删）。以前的版本留下的明文 `pre-upgrade-*.dump` 在下一次升级时删掉。还占得多就看是不是有人手工往备份目录里放了别的文件。
- **库变大导致备份变大。** 后台系统状态页的「数据库备份」列着最近 14 份的大小；最新一份比上一份大三成以上会进告警中心（「备份大小」）。各类数据占多少在后台「设置 › 数据保留」。
- **`/tmp` 满。** 它常是一块小的 tmpfs；根分区却还有空间。
- **日志。** serve 与 worker 的日志由进程按 config 的 `log.*` 滚动；`health.log` 由 logrotate（`/etc/logrotate.d/pandora`）每周轮转；nginx、journal、PostgreSQL 与 Redis 的日志按发行版设置。
- **库变大。** 节点上报的流量、指标、在线记录靠 worker 的保留期清理（每天凌晨）。worker 停了很久，这些表会一直涨。

### 处理

1. **【写】** 备份目录不够：先调短 `PANDORA_BACKUP_RETENTION_DAYS`，或删 `full/` 里不要的全量（连同 `.sha256`、`.seal`）。不要删最新一份核心备份，也不要在没有更新的备份核过之前删 `pre-upgrade/`。备份前空闲不到预估的 1.5 倍时脚本不开始，后台告警中心报「备份空间」；腾出空间后手动跑一次 `backup-postgres.sh` 就收口。只是每周全量（`full/`）没空间时告警写的是「每周全量备份没有做」，每小时的核心备份照常；腾出空间后跑 `backup-postgres.sh --full`，或在「设置 › 数据保留」关掉每周全量，都会收口。
2. **【写】** `journalctl --vacuum-size=200M`。
3. 不要手动删 PostgreSQL 数据目录里的任何文件，包括 `pg_wal`；也不要删 Redis 的 AOF 文件。
4. 库本身太大：确认 worker 在跑、`worker.log` 里没有清理失败；积压会在之后几轮里分批清掉（连续 3 天删到批数上限，告警中心报「保留期清理跟不上：<任务>」）。保留期在后台「设置 › 数据保留」调。删掉的行不会把磁盘还给系统，要还就按第 22 章整理一次。

### 什么时候升级处理

清理之后某张表仍然持续猛涨：带上上面的表大小列表，提给开发。

---

## 9. 备份、校验与恢复

`pandora-backup.timer` 每小时 17 分附近（随机延后最多 5 分钟）以 root 跑 `deploy/backup-postgres.sh`（xiaobai 2026-12-19 定：每小时自动异地备份不占用发版时间，每次更新前进行本地备份；原来每天一次）：

0. 按备份目录里上一份的大小估这一次（没有上一份按库大小的五分之一估），空闲不到估值的 1.5 倍就不开始：留 `.space-short`（全量留 `.full-space-short`，告警说的是全量没做）、记为失败，后台告警中心报「备份空间」；
1. `pg_dump`（custom 格式，带属主与权限，zstd 压缩），边导出边让 `pg_restore --list` 核一遍目录。这是**核心备份**：账号、订阅、订单、账本、支付、套餐、节点与服务器配置、设置、审计、工单、流量余额、每订阅每天用量都带数据；遥测明细（清单是 `pandora backup telemetry-tables`：流量上报与小时汇总、机器指标、在线来源、访问留证、拉取日志、风控与防御统计、投递记录、IP 情报数据包）只带表结构；
2. 用 `age` 加密成 `pandora-postgres-<时间>.dump.age`，先发布校验文件 `.sha256` 再发布归档（都不覆盖已有文件）；
3. `pandora backup seal-local` 写本地封条 `.seal`（用这台安装的 age 私钥派生的签名），封不上就撤掉这一份、记为失败；
4. 本地核心备份：2 天内的每份都留，再往前每天（UTC 日）留最新一份，留 `PANDORA_BACKUP_RETENTION_DAYS` 天（缺省 14），最新一份不删；缺校验文件或封条的（断电留下的）不算那天的一份，只按天数留。到这里为止拿着备份与恢复共用的维护锁（几秒），做完就放；
5. `/etc/pandora/backup-webdav.json` 在时，`pandora backup webdav-upload` 把归档、校验文件和签名清单传到 WebDAV，再写可信检查点；传完按「2 天内的每份都留、14 天内每天留最新一份、每周的留 8 周、每月的留 12 个月，最新一份不删」清理远端（三种文件齐全的才算一份，上传中途失败的残件留 14 天；只删本工具上传的三种文件，一次最多删 200 份；清理失败不算上传失败，结果行写 `prune=failed`）。传失败时本地这一份留着（已封条、可恢复），但这次备份记为失败；
6. 可选的 `PANDORA_BACKUP_REMOTE_HOOK`。异地（5 或 6）传成就 touch 备份目录里的 `.offsite-ok`，没传成 touch `.offsite-failed`；
7. 后台「设置 › 数据保留」开了「每周一份全量备份」（缺省关）时，最新一份全量满 7 天（差半小时以内也算）就重新拿维护锁再做一份全量，放 `full/`，只在本地，留最新 2 份。

带 `--local-only` 跑（升级换程序前、改库前用）只做 0–4：不传异地、不跑异地 hook、不做每周全量。带 `--full` 只做一份全量（0–3，放 `full/`）。维护锁被占着（另一次备份正在导出，或在恢复）时等它放，最多 30 分钟。

升级不再等 `pandora-backup.service`：`upgrade.sh` 的 upgrade 与 install 换程序前直接跑装着的 `backup-postgres.sh --local-only`，只写一份本地核心备份（几秒），失败就拒绝升级；这时每小时那次正在传异地也不用等（它传之前已放锁）。备份慢时看 `journalctl -u pandora-backup --utc`：从单元启动到 `backup size` 是本地归档与封条；`backup timing` 分别记 `webdav` 和 `remote-hook` 返回时的耗时（整秒）与退出码。耗时包含远端等待，不能当作纯传输时间。两项都配置时须依次成功，任一失败这次备份就记为失败；最后看 `backup complete` 和单元结果。

**替换只上传归档和校验文件的外部 hook**：新版不会自动切换。`managed-pair` 只适合原来就按两个文件恢复的公网 HTTPS WebDAV，不能替换带签名清单和检查点的 `webdav-upload`，不能与其配置共存。它不删除远端文件，也不提供异地来源证明；仍须另存可信摘要并验证恢复。先确认原目标目录、保留策略、基本认证和 HEAD 返回的长度符合要求。

1. 由受控运维流程准备 `/etc/pandora/backup-pair.json`（root 独占、0600、单链接），只含四个字符串：`endpoint`（HTTPS 站点，不带目录）、`base_path`（完整目标目录，未编码绝对路径）、`username`、`password`。凭据不得经过命令行或日志。仅准备文件不会启用上传。
2. 先用隔离目标验收，再经已审批的配置变更把 `deploy.env` 原来的 `PANDORA_BACKUP_REMOTE_HOOK` 路径替换为 `managed-pair`，保留旧配置用于回退。由备份脚本在本地封条成功后调用 `pandora backup upload-pair`。失败时阻断升级，不再调用旧脚本重传。退回不认识该值的版本前先恢复旧路径。
3. 看 `backup pair:` 的 `mkdir`、`archive`、`checksum`、`verify`。`send_ms` 包含建连和发送，`wait_ms` 从写完请求到读完响应，`-1` 表示未采到发送完成。`reused=true` 表示复用了连接。每个 PUT 最多三次，间隔 15 秒；总时限 45 分钟。只有最终长度一致且 `backup timing: stage=managed-pair` 返回 0 才算成功。

**只用核心备份恢复的后果**：计费、余额、订阅、订单都完整；流量曲线、访问留证、拉取日志、风控评分、防御统计从空开始，在线设备数要重新攒。要整库回到某个时刻就用 `full/` 或 `pre-upgrade/` 里的全量。流量上报的去重键 `node_traffic_report_keys` 在核心备份里，恢复后节点重发确认丢失的那一份不会再扣。两个限制：
- 带去重键的版本（迁移 00204）之前做的核心备份里没有去重键。升级后拿这样的旧备份恢复，节点 48 小时内的重发认不出来，每台服务器会多扣最后一份没确认的上报。
- 只用核心备份恢复后 3 天内，`pandora migrate down` 退不过 00204：留档表是空的、去重键还在，退回旧版就只剩空的留档表去重，节点重发会再扣一次，迁移会拒绝（报「拒绝回退 00204」，报错正文里写着最早什么时候能退）。脚本回退时这一步被拒，服务是停着的：**不要恢复升级前的备份**，按第 22 章「迁移 00204 退不回去」先把服务起回来，再等到时间或补空留档后重退。

**升级前备份。** `upgrade.sh` 换程序前写的那份本地核心备份在顶层，和定时的一样。安装器（`install.sh` 升级时的 [4/8]）另在停服后写一份整库备份到 `pre-upgrade/`，走同一套 zstd、age 加密、解开核目录、校验文件、封条，不传异地，没有明文落盘；新的一份核过之后才清旧的（留最新 2 份、超过 7 天的删），以前的明文 `pre-upgrade-*.dump` 一并删掉。恢复与校验同下面，`--archive` 指向 `pre-upgrade/` 里那份。

**异地是可选的。** 没配异地（`/etc/pandora/backup-webdav.json` 不在、也没有远端 hook）是正常状态：系统状态页显示「未启用」，不告警。配了之后，从配上的时刻或最近一次传成起超过 3 天没有新的一次传成，告警中心报「异地备份」（停了，或连续几天没传成）。

**往机器外面拿数据只拿加密的归档**（`.dump.age` 连同 `.sha256`），不要手工导出明文。

只备份 PostgreSQL。Redis 不备份：会话丢了只需重新登录，任务丢了靠对账与定时任务补。

### 怎么确认

```bash
systemctl status pandora-backup.service --no-pager
systemctl list-timers pandora-backup.timer
journalctl -u pandora-backup -n 100 --no-pager
ls -lt "$(sudo /opt/pandora/bin/pandora backup dir)" | head
```

后台仪表盘的系统状态卡片也会显示：最新一份的时间、最近 14 份的大小、缺校验文件的份数、异地备份（未启用 / 最近一次传成的时间）。只列备份目录顶层的核心备份；`full/`、`pre-upgrade/` 是 root 独占的，面板看不到，用 `sudo ls -l` 看。

### 常见原因

- **timer 没启用。** 安装器装了 `pandora-backup.service/.timer`，但要你确认私钥另存之后再启用；新装的机器上「一份备份都没有」多半是这个。
- `deploy.env` 的 `PANDORA_BACKUP_AGE_RECIPIENT` 还是占位符，或 `PANDORA_BACKUP_AGE_IDENTITY` 指的私钥不在、权限不是 root 0600、与收件人对不上：脚本拒绝生成明文备份或写不出封条，直接失败。
- `postgresql@18-main` 没在跑，或 `deploy.env` 的 `POSTGRES_SUPER_PASSWORD` 与库里 `postgres` 的口令对不上（报 `password authentication failed`）。
- 巡检报 `读不出备份目录`：`pandora backup dir` 失败，多半是 `config.yaml` 的 `backup.dir` 不是规范的绝对路径。改了 `backup.dir` 还要同步改 `pandora-backup.service` 的 `ReadWritePaths`。
- 磁盘满（第 8 章）；`not enough free space in …`：空闲不到预估的 1.5 倍，这次没开始，什么都没写。
- `offsite WebDAV upload failed; the sealed local backup … is kept`：异地上传失败，原因只报阶段名（`probe_failed`、`archive_failed`、`manifest_failed`、`checkpoint_replication_failed` 等），看 `journalctl -u pandora-backup`。

### 处理

1. 按日志里的原因修 `deploy.env` 或环境。
2. **【写】** 启用每小时备份：`systemctl enable --now pandora-backup.timer`。
3. **【写】** 立即补一份（要连异地一起传）：`systemctl start pandora-backup.service`，再看 `journalctl -u pandora-backup`；只要本地的用 `deploy/backup-postgres.sh --local-only`。
4. 校验最新一份（以 root 跑，读 `/etc/pandora/deploy.env`）：

   ```bash
   exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
   sudo /opt/pandora/deploy/verify-backup.sh /var/backups/pandora/pandora-postgres-<时间>.dump.age
   ```

   - 它先核这份备份的来路，再核 sha256、解密和归档目录，通过时输出 `backup verified:`。来路两种：
     - 本机写的备份：封条 `.seal`，留存期内哪一份都能核、能恢复；
     - 从 WebDAV 取回的备份：签名清单 `pandora-postgres-<时间>.manifest.json` 加 WebDAV 之外的可信检查点（`deploy.env` 的 `PANDORA_BACKUP_MANIFEST_PUBLIC_KEY`、`PANDORA_BACKUP_TRUSTED_CHECKPOINT`），只认最新一份（防替换、防回滚）。
   - 两样都没有报 `refusing an archive of unknown origin`；封条对不上报 `local backup seal verification failed`：这份不是本安装写出的，或者归档、校验文件被改过，不要用脚本恢复它（见下面「恢复来路不明的备份」）。
   - 封条用的就是解密私钥：换过私钥的备份核不过。私钥要另外保存一份（离开这台机器），重装后放回原处。
   - 本次调用设 `PANDORA_BACKUP_VERIFY_RESTORE=1` 会在临时库里完整恢复一遍，需要和库差不多大的空闲磁盘。
5. 异地备份：照 `deploy/backup-webdav.example.json` 写 `/etc/pandora/backup-webdav.json`（root 0600），口令放它指的 0600 文件里；签名密钥用 `sudo /opt/pandora/bin/pandora backup init-signing-key <种子文件>` 生成，打印出的公钥另存到面板机之外。

### 从备份恢复

`restore-postgres.sh` 只恢复本安装写出的备份（封条或签名清单核得过），保留属主与权限。顺序是：核来路与完整性 → 读归档要的角色（只认 `pandora_owner`、`pandora_app`、`postgres`，缺的建成 NOLOGIN）→ 在临时库里用同样的参数完整演练一遍 → 才动目标库。

先恢复到一个新库核对（不碰线上）：

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
sudo env PANDORA_RESTORE_CONFIRM=RESTORE:pandora_recovery /opt/pandora/deploy/restore-postgres.sh \
  --archive /var/backups/pandora/pandora-postgres-<时间>.dump.age --target-db pandora_recovery
```

**【写】** 覆盖线上库（`config.yaml` 指向的那个库）要多两道确认，脚本会先停住并屏蔽 `pandora-serve`、`pandora-worker`、`pandora-backup`、`pandora-health`，关上库的连接闸门，恢复成功才放开；中途失败保持停服与闸门关闭，提示照实说（旧库已删时会说它没了）：

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
sudo env PANDORA_RESTORE_CONFIRM=RESTORE:pandora \
  PANDORA_RESTORE_EXISTING_CONFIRM=OVERWRITE_EXISTING:pandora \
  PANDORA_RESTORE_PRODUCTION_CONFIRM=OVERWRITE_CONFIGURED_DATABASE:pandora \
  /opt/pandora/deploy/restore-postgres.sh --archive /var/backups/pandora/pandora-postgres-<时间>.dump.age --target-db pandora
```

恢复完、起服务之前：库级的设置不在归档里，按脚本最后的 NOTE 重新配置数据库角色（安装器的角色步骤），备份比当前二进制旧时再跑 `/opt/pandora/bin/pandora migrate up`，然后 `systemctl start pandora-serve pandora-worker`。Redis 里的会话还指着旧数据，用户需要重新登录。

### 恢复来路不明的备份

封条与签名清单都核不过（别的机器写的、私钥换过、文件被改过）的归档，脚本一律拒绝，提示里写着本节。只在你确认它的来历时手工做，而且只恢复到一个新库里查看或取数据，不要直接顶替线上库：

1. 准备一个 root 0700 的工作目录，用写这份备份时的 age 私钥解密：`age --decrypt --identity <私钥> <归档> > <工作目录>/plain.dump`（明文落盘，用完立即删掉）。
2. 先只看目录：`pg_restore --list <工作目录>/plain.dump | head`，确认是 PostgreSQL 的 custom 格式、对象是你预期的。
3. 建一个新库，不带属主与权限地恢复进去：`createdb --template=template0 --encoding=UTF8 --owner=pandora_owner pandora_unknown`，再 `pg_restore -d pandora_unknown --no-owner --no-privileges --exit-on-error <工作目录>/plain.dump`（以超级用户连，口令只经 `PGPASSWORD`）。
4. 在这个库里核对数据、取出需要的部分；要让面板改用它，先找开发评估（角色、权限、迁移版本都要重配）。
5. 删掉明文：`shred -u <工作目录>/plain.dump`。

### 什么时候升级处理

备份能生成，但 `verify-backup.sh` 校验不过；或者恢复演练失败。

---

## 10. 迁移失败

安装器首装与升级都跑 `pandora migrate up`（goose 版本化迁移，以 `deploy.env` 的 `PANDORA_DATABASE_MIGRATION_URL`，即属主角色 `pandora_owner` 连），失败即停，不起服务。

### 怎么确认

```bash
sudo systemd-run --pipe --quiet --uid=pandora -p EnvironmentFile=/etc/pandora/secrets.env \
  -p EnvironmentFile=/etc/pandora/deploy.env /opt/pandora/bin/pandora migrate status
```

`status` 列出每个迁移版本与是否已执行。安装器的输出里有失败的那个版本与 PostgreSQL 的报错。

### 处理

- 先按报错修好原因（约束不满足、锁等待超时、磁盘满），再重跑安装器。
- 每个迁移都有 Down：**【写】** 确需回退一步时用 `pandora migrate down`（同上的包法），一次只退一个版本；回退之前先备份，回退之后用旧版本的发布包。
- 迁移半途失败、库的状态说不清时，从升级前的备份恢复（第 9 章），不要手工改 goose 的版本表。
- 往回退过 00179（`00179_plan_max_conns`）时：这个迁移是原样收编的、文件冻结，它的 Down 没有设锁超时，`DROP COLUMN` 会排在长事务（包括正在跑的 `pg_dump`）后面、等的时候堵住所有读写 `plan_versions` 的请求。退这一步时用环境变量 `PGOPTIONS` 给迁移连接设锁超时（口令照旧只在 EnvironmentFile 里），不要手工执行 Down、改 `goose_db_version`（迁移账表按 goose 的行对账，第 23 章）：

  ```bash
  exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
  sudo systemd-run --pipe --quiet --uid=pandora -E PGOPTIONS='-c lock_timeout=5s' \
    -p EnvironmentFile=/etc/pandora/secrets.env -p EnvironmentFile=/etc/pandora/deploy.env \
    /opt/pandora/bin/pandora migrate down
  ```

  拿不到锁时 5 秒后报 `canceling statement due to lock timeout (SQLSTATE 55P03)`，什么都没改（库停在 179、`migrate verify` 仍是 `ok`），查 `pg_stat_activity` 里 `xact_start` 很早的会话，等它结束或换个时间再来。不设的话 `migrate down` 会一直等到对方事务结束（12-01 在 orb 里两种都实测）。`upgrade.sh rollback` 退迁移时不设锁超时，退过 00179 的回滚先停服务、确认没有备份在跑。

### 什么时候升级处理

迁移本身报错（约束不满足、守卫拒绝），或 Down 被拒：带上完整输出和 `migrate status`，提给开发。

### 收编过朋友迁移的库（00178–00183）升级之前

库里已执行过朋友那边的 00178（分流规则审计）、00179（套餐版本连接数上限）、00180–00182（链式组的路由组）时，升级到收编了它们的版本之前先做三条预检（只读）。审计那条不为 0 也不停，只记下行数供升级后对账，原因：00208 起面板接手这三张表（登记审计名、命中入账、保留期清理），表结构与朋友那边相同，已有的审计名、编号与命中照常沿用，不会被丢弃或重新编号，留在库里也不再是没人管的数据。链式组路由组那条也不停（Y1 起面板读写并下发，与朋友那边同一口径），记下行数，升级后到后台链式组页逐个看开着路由的组：没有「路由组没有生效」的原因、各解锁出口不是故障。连接数上限那条只用于提示，不为 0 也照常升级（见 SQL 后面的说明）。从预检到升级期间停写：

```sql
-- 分流规则审计（00178）：00208 起面板读写（审计名、命中入账、保留期清理）；彻底删除用户由 00203 清 audit_daily
SELECT (SELECT count(*) FROM audit_names), (SELECT count(*) FROM audit_reports), (SELECT count(*) FROM audit_daily),
       (SELECT count(*) FROM node_routes WHERE audit_id IS NOT NULL);
-- 链式组的路由组（00180–00182）：面板照常读写并注入入口配置；记下数，升级后在后台核对各组路由生效
SELECT (SELECT count(*) FROM chain_groups WHERE route_enabled), (SELECT count(*) FROM chain_members WHERE route_group_id IS NOT NULL);
```

连接数上限（00179）只用于提示，不为 0 也照常升级，不用停下：

```sql
-- 连接数上限（00179）：哪些套餐版本设了上限
SELECT p.name, v.version, v.status, v.max_conns
  FROM plan_versions v JOIN plans p ON p.id = v.plan_id
 WHERE v.max_conns IS NOT NULL ORDER BY p.name, v.version;
```

- 收编之后（X3-7 起）这个值照朋友的口径生效：面板按订阅当前所在的套餐版本把它随名单下发（`User.conn_limit`），节点按用户限制同一台机器上同时打开的上游连接，超了拒新连接、已开的不踢；管理员订阅不限。后台套餐的用量里显示为「同时连接数上限」，发新版本时带出原值，不会变空。
- 节点端版本不支持的机器上不生效、照旧不限：后台服务器的实例页「连接数上限」一项显示不支持。这只对我们自己的旧版 pdnd 成立：朋友那边已部署的 pdnd 要是本来就读这个字段（`User.conn_limit`，编号 5），会按它自己的口径限制，而实例页照样显示「不支持」（它不声明 `conn_limit_v1`）。不设能力门，旧节点忽略这个字段、照常服务。要在所有机器上生效，把节点端也升到带 `conn_limit_v1` 的版本。
- 升级后告诉运营：查出来的这几个套餐，用户同时开的连接数会受限（新节点上）；要放开就在后台把这个套餐的上限清空并发布新版本（订阅老用户下个周期切换，勾「同时更新老用户」当场切）。
- 只有要升到的版本还没收编这个功能（没有「同时连接数上限」字段）时，这个值才不下发、下次发布新版本会变空；那种情况先问用户。

升级后对账：`node_routes` 里带 `audit_id` 的规则在后台路由页的「审计名」列显示原名字，安全「日志 › 高级 › 规则审计」能看到升级前的命中（保留 90 天）。00208 之后 `audit_reports` 只能插入、`audit_daily` 不能删，过期行由每天的保留期清理经 `purge_audit_reports`（35 天）、`purge_audit_daily`（90 天）删；00208 在挂守卫之前自动删掉已彻底删除用户（`purged_identities` 有记录）名下保留订阅的 `audit_daily` 行：朋友那边 00203 之前彻底删过的人，订阅因订单或礼品卡引用还留着时，这些行能经 `node_uid` → 订阅 → 账号对回他，不能等 90 天过期；没删过人的库什么也不删，不用人工清。找不到订阅的孤儿行（`node_uid` 在 `subscriptions` 里查不到的）对不回人，不影响读，等它过期。

朋友那边的程序没有迁移账表，`migrate verify` 报 `needs-confirmation <库里最高号>`（库到 00183 时是 183）：按第 23 章只读核对后设 `PANDORA_MIGRATIONS_VERIFIED=<那个数>`，`up` 接着执行 00184 起的迁移，包括顺延到 00209、00210 的两个按在用种开关的迁移（判定的是升级这一刻的数据）。

### 升级到带套餐软删（迁移 00194）的版本之前

00194 把「带当前版本的草稿套餐」（00113 把原来的归档套餐改成了这种草稿）一律转成已删除：从后台默认列表消失、不能再编辑，老用户用到到期、不能续费。升级前先只读看一眼会转哪些，有拿不准的（比如 00113 之后有人把某个套餐手动改回草稿准备再卖）先问开发，不要等迁移跑完再补救。都是只读查询，用 `pandora_owner` 或 postgres 在面板库里跑：

```sql
-- 会被转成已删除的套餐，以及每个还有多少生效订阅（这些用户到期后不能续费）
SELECT p.id, p.name, p.updated_at,
       (SELECT count(*) FROM subscriptions s WHERE s.plan_id = p.id AND s.status = 'active') AS live_subs
  FROM plans p
 WHERE p.status = 'draft' AND p.current_version_id IS NOT NULL;

-- 其中 00113 之后才改动过的（不是 00113 转出来的、可能是有人后来手动改的），重点核对
SELECT p.id, p.name, p.updated_at
  FROM plans p, goose_db_version g
 WHERE g.version_id = 113 AND g.is_applied
   AND p.status = 'draft' AND p.current_version_id IS NOT NULL AND p.updated_at > g.tstamp;

-- 注册试用套餐：如果它在上面的名单里，转成已删除后注册试用会跳过开通（日志有 Warn），升级后到注册设置换一个
SELECT value FROM settings WHERE key = 'signup.trial_plan_id';

-- 这些套餐绑着的权限组：转成已删除后绑定不再挡删组，删组时一起放掉
SELECT pnp.pool_id, p.name
  FROM plan_node_pools pnp JOIN plans p ON p.id = pnp.plan_id
 WHERE p.status = 'draft' AND p.current_version_id IS NOT NULL;
```

### 只换程序的回滚

发版时 `release.yml` 拿**生产实际在跑的版本**（版本号最大的 `prod/*` 标签）的程序在这一版迁移后的库上跑一遍（`.github/scripts/rollback-compat.sh`：新程序迁移、造数，换旧程序与旧版的 `configure-app-role.sql`，跑旧版自己的 e2e）。过了，发布包的 `release-artifact.env`（装成 `/opt/pandora/release.env`）写 `PANDORA_ROLLBACK_SWAP_FROM=<那一版>`。没过、出错、超时（重试一次仍不过）或登记了要退库（`panel/db/ROLLBACK-BREAKING`），**这一版不出包**（用户 2026-12-12 定：证明不了能无损回滚的不上线，退回开发拆成扩展再收缩，见 `.agents/rules/panel-migrations.md`）。

`upgrade.sh rollback` 与升级失败的自动回滚据此决定：当前这一版写的版本等于快照那一版、库停在这一版的最高号（迁移跑完了），就不跑 `migrate down`，只换回程序与部署脚本、收权限、起服务，不要 `PANDORA_UPGRADE_CONFIRM_DOWN=1`。输出里写「只换程序，迁移留在 N」。其余情况照旧退迁移。手动回滚带了 `PANDORA_UPGRADE_CONFIRM_DOWN=1` 时也照旧退：运维选了连迁移一起退（如下一节 00205 那类回滚期间不记、回来不补的记录）。只换程序回滚过之后（旧程序跑在更新的库上），下一次 install 出事自动回滚时不退到这次 install 之前的库版本以下（那些迁移早就接收过写入），回不去就把这一版重新装上、冻结交运维。

之后的事：

- 库停在新版的最高号，旧程序不认识那几个迁移。`deploy.sh status` 的「迁移」比快照记的高，是正常的。
- 修好再升：`deploy.sh upgrade <修好的版本>` 照常，迁移已经在了，只跑更新的。
- 还要再往更早回：旧程序退不了它不认识的迁移，`rollback` 与 `install` 在停服之前拒绝。先 `install` 回认识这些迁移的那一版（刚才回滚掉的版本），再从那里退。
- 钱的六条路径另有跨版本专项（`TestRollbackMoneyPaths`，同在这个检查里，两个架构各用正式旧包程序跑）：新版造数，旧程序接手同一笔业务，再换回新版办完或重试，核对支付回调与履约只一次、余额支付的扣款与分录、取消后的迟到款转入余额、多收款挂账标记已退款与重试、普通订阅只认主人且换链后旧链失效、删节点按记下的付费段准确退款（送的天数不退）。没过同样不出包。
- 检查只证明旧程序跑得通、表结构对得上，不证明回滚期间写的数据回到新版后口径一致（上一条的六条路径除外）：新版靠新表、新列记下的东西，旧程序不写，回到新版也不会补。碰钱、碰订阅的新功能都放在种成关的发布开关后面（add-setting skill），关着时新版也不写这些，回滚不留缺口；开着时回滚，先看这一版的说明有没有这类记录。
  - 分销礼品卡（00231）：发版时两个架构各用正式旧包程序接手新版开卡、兑换后的库，验证卖家不能看链接、换链或销毁，客户能查和换链，普通分销与账务正常，再换回新版核对。通过才把候选程序的 `PANDORA_RECOVERY_SHA256` 写进对应架构的发布包。开放前核对实际恢复快照或 install 回滚包与该摘要一致，不能只数发过几版。
  - 有卡记录或礼品卡订阅后，`upgrade.sh` 回退只接受验证过的程序，版本号、迁移号相同或带退库确认都不能代替摘要。手动回滚停服前查，停服后再查；后台故障、断电续做也检查。换版前把这一对核过的恢复摘要与两份包的摘要写进续做记录（install 另写进后台检测记录），续做与后台检测只按它回滚，不读换到一半的 `release.env`；续做时包与记下的不一致就拒绝、冻结，不装。旧发布包缺证明时禁止回退。自动回退受阻时尝试保留当前服务并冻结，核实两个 readyz；仍不可用按故障处理。不要恢复旧备份或直接运行历史安装包。
  - 新开的分销卡统一由店铺管理，历史密码卡仍由持有人管理。新版不再读取或修改 `release.reseller.shop_managed`。退回仍使用该开关的程序时，先暂停分销开卡，确认店铺管理已开启后再恢复开卡。回滚兼容测试同时核对旧密码卡和新店铺卡的首兑与扣款。
  - 回滚前查 `SELECT count(*) FROM reseller_gift_cards WHERE shop_managed AND voided_at IS NULL;`（00234 起）。只要有此类卡，不要退到不支持店铺管理的程序。旧版兑换未兑卡会写持有人凭证，违反 `reseller_gift_cards_shape`，返回 500。关开关不能恢复这些卡的兼容性。
  - 向前修复：开卡异常时在后台打开「暂停分销礼品卡开卡」（`release.reseller.gift_cards=false`），不影响已发卡；部署脚本不会代改业务开关。核查客户查询和换链、普通分销及账本。保留隔离规则，在当前版本上修复，经兼容检查、冻结放行后再升级，确认正常再恢复开卡。

### 冻结、暂停与放行（自动回滚之后）

用户 2026-12-12 定（独立审查）。判据只有一套，在 `upgrade.sh` 的 `watch_window` / `signals_once`，值班用 `deploy.sh judge` 调同一套（prod-ops「什么时候自动回滚」）：每类信号各自计数，同一类连续两次才下结论。

| 结论 | 怎么做 | 退出码 | 冻结 |
|---|---|---|---|
| 程序故障（重启、readyz、新的程序报错、登录或订阅探测 5xx、节点掉线且本机节点端口不通） | 自动回滚 | 2 | `rolled-back` |
| 疑似外部故障（新报错全是超时、连接被拒、解析失败；节点掉线但本机端口通、没有程序报错） | 不回滚，新版留着 | 10 | `paused` |
| 付款回调探测 5xx | 不回滚，先停发布再查 | 10 | `paused` |
| 新版就绪过、回到上一版要退迁移 | 不退迁移（会丢写入），新版留着；上线前的回滚兼容检查让这条极少出现 | 3 | `rollback-failed` |
| 回滚了旧版也起不来、回不去 | 尽量起着服务，等 readyz 判有没有恢复 | 1 或 3 | `rollback-failed` |

**新版就绪过之后，自动回滚绝不退迁移**：起服务之前（停服、换文件、迁移、收权限）失败可以退，那时没有业务写入。

**冻结**写在面板机 `/var/lib/pandora-upgrade/freeze`（KEY=VALUE：`kind`、`version`、`reason`、`at`、`unit`、`id`；状态目录 0711、这几个文件 0644，巡检账号按名字读得到、列不出目录，快照与脚本目录只给 root）。冻结中 `upgrade`、`install` 比现在新的版本都拒绝（退出码 11，什么都不动）；回滚、重装现在这一版照做。节点轮次冻结中不开新轮、不开新的一步。健康巡检每轮告警、心跳带 `freeze=<种类>,<版本>,<冻结号>`，交接插件打 `freeze/<版本>-<冻结号>` 标签、不交冻结挡着的版本。

**放行要证据**，在运维 orb 里打附注标签 `unfreeze/<被冻结的版本>-<冻结号>`（冻结号是冻结记录的 `id`），说明第一行严格是下面三种之一、第二行是 `freeze-id=<冻结号>`（`deploy.sh freeze-clear` 只读面板机取冻结号，照这个格式打）。证据绑定这一次冻结：同一版解冻后再冻，冻结号变了，旧的 `unfreeze/` 放行不了，要重新给证据：

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
bash .agents/skills/prod-ops/deploy.sh freeze-clear <版本> fix <修复提交>      # 含这个提交的版本才放行
bash .agents/skills/prod-ops/deploy.sh freeze-clear <版本> revert <撤销提交>   # 同上
bash .agents/skills/prod-ops/deploy.sh freeze-clear <版本> misjudge '<为什么是误判>'  # 任何版本都放行
```

之后 `deploy.sh upgrade|install <新版本>` 核对标签与新版本，核过才把冻结号交给面板机；修复版也含故障提交，照样放行。新版过了就绪后的两次稳定检查，面板机就把冻结记录挪进 `freeze-history/`；新版之后再出事由后台检测另行冻结。

**结果**：每次结束写 `/var/lib/pandora-upgrade/result`（`unit`、`action`、`from`、`to`、`result`、`reason`、`at`；`result` 是 `ok|rolled-back|paused|operator|failed|refused|busy|plan-changed|frozen`），同样内容按单元名原子地再写一份 `/var/lib/pandora-upgrade/results/<单元>`（单元名只认字母、数字与 `_.@:-`、不以点开头，不合法就只写 `result`；留 30 天），同一行进 `results.log`，并马上起一次巡检，心跳带 `upgrade=<单元>,<版本>,<结局>`，交接插件据此补 `prod/`、`prod-failed/` 标签（`refused`、`busy`、`plan-changed`、`frozen` 不补）。`deploy.sh wait` 先读 `results/<单元>`（部署交错时 `result` 可能已被下一次运行覆盖），没有再读 `result`，都要单元对得上。

**中途断电、单元被杀**：停服之前写续做记录 `/var/lib/pandora-upgrade/journal`，换版期间两个服务不开机自启。`pandora-upgrade-resume.service`（开机时、升级单元失败时）跑 `upgrade.sh resume`：新版还没起过就回到快照（可以退迁移）；起服务的命令发出去之后，或新版 serve 的 readyz 回过 200（worker 好没好都算，公开接口可能已接收写入），就绪过就不退迁移、把新版起着并冻结 `paused` 等值班 `deploy.sh judge`，起不来时只在回去不丢数据时才回；只换程序的回滚中途断电，照中断前定的「只换程序」做完；快照不在时用装着的程序迁满、起回来、冻结交运维。续做记录在时别的升级、回滚、install 一律「忙」（退出码 4）并拉起续做单元，不在半截状态上叠变更；续做记录在而没有变更在跑时巡检告警。

**部署完成与持续监控**：`upgrade`、`install` 就绪后每 15 秒查一次服务、两个 readyz 与重启次数，两次都好（约 30 秒）就写结果 `ok`、退出。业务核验和下一版都不用等后台保护结束。常驻巡检每 10 分钟查服务和就绪状态，服务已自行恢复也会报最近 15 分钟内的自动重启。值班查对应服务的 journal，确认版本责任后再处理，不按陈旧基线自动退版。

**自动回滚保护**：成功时面板机记下 `/var/lib/pandora-upgrade/monitor.env`（这次部署的单元、版本、程序摘要、怎么回去），起临时定时器 `pandora-upgrade-monitor-<id>.timer`，每分钟跑一次 `upgrade.sh monitor <id>`，盯 `PANDORA_UPGRADE_MONITOR_SECONDS`（缺省 1800）秒：

- 判据与上表同一套，每分钟取样一次，同一类连续两次才确认；取样不拿升级锁，节点轮次与别的变更照常。
- 确认之后才 `flock -n` 拿锁，拿不到（别的变更在跑）就退出码 4、计数留着，下一分钟再判；不排队等锁。
- 持锁后再核：`monitor.env` 的 id 还是自己、装着的版本与程序摘要没变、盯上之后没有别的冻结。对不上就只作废自己（只删 id 还是自己的那份记录、只停自己的定时器）、别的什么都不动：旧检测不会回滚后来的版本，也不会删掉后来的部署记下的检测。之后任何要动程序或库的变更（写续做记录时）、`fault` 都先作废它。
- 收尾同 `fault`：冻结，`upgrade` 有快照且回去不丢数据（迁移没变或只换程序）就回到快照（2）；`install` 回滚包还在、没被改过、库还在上一版最高号就跑上一版的 `install.sh`（2）；要退迁移的一律不退、新版留着、冻结 `rollback-failed`（3）；外部与付款只暂停（10）。
- 结果写进 `results/<部署单元>-monitor`（`result` 照写，单元名带 `-monitor`），部署自己那一份 `ok` 不被覆盖。`upgrade.sh status` 打出正在盯哪一版。

**值班回滚**要给快照名与故障版本：`PANDORA_UPGRADE_EXPECT_FROM=<故障版本> deploy.sh rollback <快照名>`，面板机持锁后再核，生产已换版、快照不是升到它时拍的就退出码 8。业务复查确认严重程序故障时用 `deploy.sh fault <版本> '<原因>'`：持锁核对、冻结，能无损回滚就回（2），不能就新版留着交运维（3）。

### 带节点付费段记录（迁移 00205）的版本，只回滚程序、不退迁移时

00205 建 `order_node_periods`：新版程序在节点单履约时记下这单实际加上的那一段，删节点退款按它算；升级时从订单与授权变更审计回填存量。旧版程序不认识这张表，回滚期间履约的节点单**不会记段**，回到新版后也不会自动补上：这些单只能按兼容口径估（只会多退、不会少退——唯一的例外是按分截断，一串 k 张没记段的单最多比真实少 k − 1 分；逐单不超过它自己的实付；授权还有效时多半会挡删服务器，要到节点页逐个删，见 `.agents/rules/module-order-node-refund.md`「删节点时的节点授权退款」）。二选一：

- 回滚时连迁移一起退（手动 `rollback` 带 `PANDORA_UPGRADE_CONFIRM_DOWN=1`；`upgrade.sh` 自动回滚只在这一版没验证过只换程序时退，见上一节）。之后再升级时 00205 重新跑一遍回填，回滚期间的单只要审计对得上就能恢复。
- 只回滚程序、迁移留着：接受回滚期间的节点单按兼容口径退。回到新版后要补，可以（00205 还是最高号时）先 `pandora migrate down` 退掉它、再 `migrate up` 重新回填（同样先备份；Down 会删掉表里已记的段，Up 从审计重算，审计对不上的那几单同样走兼容口径）。

---

## 11. 节点机侧（pdnd）

面板这头看到的症状是「节点显示 降级 / 生效失败 / 等待证书」，原因在节点机上：端口被占、入站起不来、证书申请失败、UDP 缓冲偏小、接入装到一半。节点失联、心跳进不来看第 3 章。本章命令在节点机上以 root 跑，日志用 `journalctl -u pandora-native` 看。

### 怎么确认

节点自己会把运行状态随 gRPC 会话报给面板，状态有 `running`、`degraded` 和 `down`，原因是一个机器可读串：

| 原因（`runtime_reason`） | 后台节点列表显示 | 意思 |
|---|---|---|
| `port_in_use:<端口>/<tcp\|udp>:<节点 id>` | 生效失败：端口 … 被节点「…」占用 | 同一面板的另一个节点占着这个端口 |
| `port_in_use:<端口>/<tcp\|udp>:other` | 生效失败：端口 … 被本机其他服务占用 | 别的面板的节点，或本机其他进程 |
| `not_started` | 生效失败：入站没有起来 | 入站没起来（首个配置就没装上、回滚也失败，或刚重启） |
| `config_apply_failed` | 生效失败：新配置装不上，仍在用旧配置服务 | 新配置装不上，上一版仍在服务 |
| `serving_cached_config` | 降级：用缓存服务 | 面板还没确认，节点正用落盘缓存的配置服务（面板不可达时的正常降级，先看第 3 章） |
| `cert_pending` | 等待证书 | 自动申请的证书还没到：新节点不起入站，原来在服务的继续用旧配置（看 11.5） |
| `cert_expired` | 证书已过期 | 在服务的证书过期了（续期一直失败），入站照常开着但客户端校验会失败（看 11.5） |

库里看（只读）：

```bash
pg -c "SELECT name, runtime_status, runtime_reason, runtime_state_at FROM nodes WHERE runtime_status = 'degraded' ORDER BY runtime_state_at DESC LIMIT 50;"
```

节点机上：

```bash
journalctl -u pandora-native -n 200 --no-pager | grep -E '节点降级运行|新配置应用失败|入站已就绪|重试之前装不上的配置|UDP 缓冲偏小|证书'
ss -lntup | grep -E ':<端口>\b'     # 谁占着这个端口
```

### 11.1 端口被占

- **原因**：同一台机器上另一个入站、别的服务（nginx、旧的代理进程）已经 bind 了这个端口和协议（TCP 和 UDP 分开算）。后台有同机端口门禁：同一台服务器上两个节点配同一端口，保存时就会被拒；这条故障多半是机器上有后台管不到的进程。
- **处理**：
  1. `ss -lntup` 找出占用者。
  2. **【写】** 停掉那个进程，或在后台把这个节点的端口改到空闲的端口。
  3. 不用重启 pdnd：配置装不上时节点会自己按退避重试，端口释放后下一轮就会装上，原因随之清空。
  4. 想马上生效：**【写】** `systemctl restart pandora-native`，会断开这台节点上的用户连接。

### 11.2 入站起不来（`not_started` 或 `config_apply_failed`）

- **看日志里的 `err`**：`address already in use` 转 11.1；手填的证书读不进来，核对节点配置的 `cert_path` / `key_path` 与文件权限（`docs/node-certificates.md` 第 2 节）；自动申请的证书看 11.5；其它报错带着整段日志提给开发。
- **`新配置应用失败，已恢复上一版本`**：新版装不上，上一版在服务，用户不受影响。原因修好后自动重试，不用手动回滚。
- **面板明确拒绝这个节点（身份吊销、服务器被删）时**，节点不会用落盘缓存起服务：转第 3 章「身份失效」。

### 11.3 UDP 缓冲告警

日志里每个 hy2 / TUIC 入站启动时出一条「QUIC 入站的 UDP 缓冲偏小 …」。

- **原因**：Linux 缺省 `rmem_max` / `wmem_max` 约 208KB，quic-go 要 8MB 拿不到，单连接大流量时整批丢包。pdnd 以无特权用户运行，不能也不该给 unit 加 `CAP_NET_ADMIN` 去强制放大。
- 面板的节点安装脚本已经写了 `/etc/sysctl.d/90-pandora-native.conf`（只调大不调小）。看到告警说明这台是手工安装、装在容器里（`/proc/sys` 只读），或者 sysctl 在 pdnd 启动之后才生效。
- **处理**：`sysctl net.core.rmem_max net.core.wmem_max` 看当前值；**【写】** 照 `pdnd/release/README.md` 写 sysctl 并 `sysctl -p`，再 `systemctl restart pandora-native`；容器里在宿主机改。

### 11.4 接入装到一半卡住

后台服务器详情签发的一键安装令牌给出的命令是 `curl -fsSL '<面板地址>/pdnd/install.sh' | sudo bash -s -- --panel '<gRPC 主机>:9443' --ca-sha256 'sha256:<指纹>' --token '<令牌>'`。脚本的顺序是：校验参数 → 下载二进制并核对校验和 → 用新二进制 `pandora-native enroll`（按 CA 指纹钉住面板，令牌经 stdin 交给它，经 gRPC 换来客户端证书）→ 写配置与 unit → 校验 → 换上并重启服务。

- **接入之前失败**（参数、下载、校验和、`enroll` 被拒）：机器上原有的安装没动。网络中断造成的 `enroll` 失败，用同一条命令重跑即可（同一令牌原样重发，面板幂等地返回同一张证书）。令牌过期或已用过（面板日志 `接入被拒绝：令牌无效、已用或已过期`）就在后台重新签发。
- **接入之后失败**（校验不过、服务起不来）：新身份已经取代了旧身份。处理掉报错后，重新签发令牌重跑安装命令。
- **重装、升级**：直接用新令牌重跑安装命令，新身份取代旧身份。
- 指纹不符：命令里的 `--ca-sha256` 与面板 CA 不一致，或者 `--panel` 指到了别的服务，按后台给的命令原样复制。连不上 9443：防火墙放行，或 `config.yaml` 的 `grpc.node.public_host` 不是节点能连到的地址。
- 身份目录 `/var/lib/pandora-native/identity/` 属 `pandora` 用户、0700，里面的 `key.pem` 是私钥，不要贴出来。

### 11.5 节点证书申请失败（`cert_pending` 久不消失、`cert_expired`、仪表盘「证书异常」）

自动申请的证书由节点端自己向 Let's Encrypt 申请（`docs/node-certificates.md` 第 1 节）。缺省验证走 HTTP-01：Let's Encrypt 从公网连节点机的 80/TCP；节点参数里「验证方式」选了 DNS-01 的，改由节点端经 DNS 托管商 API 写 TXT 记录（不占 80 端口，只能给域名申请，见该文档 1.9），下表里 `dns_config_invalid`、`dns_provider_failed` 只会出现在这种节点上。

**怎么确认**

- 后台节点详情右侧「证书」一行：中文原因、Let's Encrypt 的原话、下次重试时间。原因码与下表对应。
- 库里看（只读）：

  ```bash
  pg -c "SELECT name, cert_identifier, cert_not_after, cert_error_code, cert_next_attempt_at, cert_state_at FROM nodes WHERE deleted_at IS NULL AND (cert_error_code IS NOT NULL OR cert_not_after < now() + interval '14 days') ORDER BY cert_not_after NULLS FIRST LIMIT 50;"
  ```

- 节点机上：`journalctl -u pandora-native -n 500 --no-pager | grep -E '证书申请或续期失败|证书已更新'`。失败的那行带原因码与原话。

| 原因码（`cert_error_code`） | 意思 | 处理 |
|---|---|---|
| `challenge_port_busy` | 节点机上别的程序占着 80 | `ss -lntp \| grep -E ':80\b'` 找出来停掉（nginx、caddy、面板等）。每 5 分钟自动重试一次，不消耗 Let's Encrypt 额度 |
| `validation_failed` | Let's Encrypt 连不上节点机的 80，或连到了别的机器 | 防火墙、云安全组放行入站 80/TCP；域名的 A / AAAA 记录要指向这台节点机（有 AAAA 时 IPv6 也要通）；前面有 CDN（如开了代理的 Cloudflare）的关掉代理 |
| `dns_failed` | 域名解析不到 | 补 A / AAAA 记录，等生效 |
| `dns_config_invalid` | DNS-01 的托管商或凭据变量名不合规（节点端拒收） | 后台节点参数里检查「DNS 托管商」与「托管商凭据」：变量名只能是大写字母、数字、下划线，且要齐备该托管商的必填变量（见 `docs/node-certificates.md` 1.9 的表） |
| `dns_provider_failed` | DNS-01：托管商 API 拒绝了请求，或 TXT 记录写了却在时限内没在 DNS 上可见 | 核对凭据权限（要能改这个域名的解析记录）、域名确实托管在所选的商；节点机能出站访问托管商 API、能解析 DNS；`cert_error_detail` 里有托管商的原话（凭据值已抹成 `***`）。换了凭据后保存节点，节点端会立刻重试，不等退避 |
| `caa_forbidden` | 域名的 CAA 记录不允许 Let's Encrypt | CAA 里加 `0 issue "letsencrypt.org"` |
| `rejected_identifier` | Let's Encrypt 拒签这个名字 | 名字是内网地址、保留域名或被封禁：换成公网域名或公网 IP（后台改 SNI 或节点地址） |
| `rate_limited` | 触发了 Let's Encrypt 的频率限制 | 节点端按 Let's Encrypt 给的时间自动重试（「下次重试」一栏）。常见原因是同一个名字一小时内验证失败太多次：先把上面的验证问题修好，别反复重启 |
| `paused` | 同一个名字连续失败太久，被 Let's Encrypt 暂停申请 | 先把验证问题修好，再打开原话（`cert_error_detail`）里 Let's Encrypt 给的解除暂停链接，按页面操作；解除后等下一次重试或重启 pdnd |
| `acme_unreachable` | 节点机连不上 Let's Encrypt | 节点机出站 443 被拦、DNS 坏了：`curl -sI https://acme-v02.api.letsencrypt.org/directory` |
| `account_failed` | 注册 ACME 账户失败 | 多半也是出站网络问题；持续出现就升级处理 |
| `store_failed` | 证书写盘失败 | `/var/lib/pandora-native/acme/` 的属主应为 `pandora`、0700；`df -h /var/lib` 看磁盘（第 8 章） |
| `profile_unsupported` / `unknown` | 其他 | 带上原话升级处理 |

**处理**

1. 按上表修好原因。
2. 不用手动重试：节点端按「下次重试」的时间自动再申请（15 分钟起、翻倍、最长 4 小时；频率限制按 Let's Encrypt 给的时间）。证书一到立刻装上入站，后台徽标随下一拍心跳消失。
3. 想马上重试：**【写】** `systemctl restart pandora-native`。重启会清掉退避计时、立即重新申请，也会断开这台节点上的用户连接。在频率限制或暂停期间重启没用，反而会多耗一次失败额度。
4. `cert_expired`：入站还开着，但客户端校验会失败，订阅里它已经排到后面、有别的节点时被摘掉。修好续期后自动恢复。急的话先在后台把节点改成手填证书（`docs/node-certificates.md` 第 2 节），或者先停用。
5. **不要**手动删 `/var/lib/pandora-native/acme/`：账户和证书会一起丢，重新申请会多耗额度。

### 什么时候升级处理

- 端口确实空闲，节点仍长时间报 `port_in_use` 或 `not_started`：带上节点 id、`ss -lntup` 输出和最近 200 行 `journalctl -u pandora-native`。
- 证书：80 已放行（DNS-01 节点则凭据确认无误）、解析正确，仍连续 24 小时报 `validation_failed`，或出现 `account_failed`、`profile_unsupported`、`unknown`：带上节点 id、证书名字、`cert_error_detail` 原话和含「证书」的日志行。
- 同一令牌重跑 `enroll` 仍然失败、或新令牌也被拒：带上安装脚本的完整输出（里面不含令牌）和面板 `serve.log` 里含这台服务器 id 的行。

---

## 12. 系统服务的约束

- `pandora-serve`、`pandora-worker` 以专用用户 `pandora` 跑，单元带 `MemoryMax` 与相应的 `GOMEMLIMIT`、常规沙箱加固；被 OOM 杀掉后 systemd 自己拉起。
- `pandora-backup`、`pandora-health`、`pandora-tls-renew` 以 root 跑，但都在沙箱里：备份只写备份目录与 WebDAV 检查点目录，巡检只写 `/var/log/pandora`，续期只写证书相关的目录。升级换程序前那份本地备份由 `upgrade.sh` 在它自己的单元里直接跑 `backup-postgres.sh --local-only`，不在备份单元的沙箱里（和安装器的升级前转储一样）。备份单元的系统调用过滤不许改文件属主，备份目录由安装器建成 `root:pandora` 0750（面板的系统状态页要列目录），文件本身都是 0600。
- PostgreSQL 与 Redis 的加固（systemd drop-in、Redis 配置块）由安装器写，开关是 `deploy.env` 的 `PANDORA_SYSTEMD_HARDENING`；被挡的系统调用一律返回 EPERM。想临时去掉某项排查：删掉对应的 drop-in，再 `systemctl daemon-reload && systemctl restart <单元>`，下次安装会再加回来；真有功能被挡住，带着 `journalctl -u <单元> -n 50` 报上来。

---

## 14. 订阅域名打不开

后台「节点与服务器 › 订阅下发」页的「订阅域名」管哪些用户拿到哪个域名的链接；nginx 只认 `/etc/pandora/deploy.env` 里 `PANDORA_SUB_DOMAINS` 登记过的订阅域名。两边要一致：后台填了、部署没登记 → 链接打不开。分销专用组的域名也是订阅域名，同样要登记。

订阅域名上只放行这几类路径，其余一律 404（完整清单、方法与正文上限见第 21 章「外部反向代理要做的事」第 10 条，与 `render-nginx.sh` 的订阅域名块一一对应）：

- 订阅拉取 `GET /<12 位前缀>/<令牌>`（可带 `.yaml` 之类的后缀），以及挂在同一条链接后面的私有 DoH `<订阅链接>/dns-query`（GET、POST）与导入页点击上报 `<订阅链接>/e`（POST）；
- 用户端探测接口 `/v1/sub-probe`（GET、HEAD，回 204）；
- 分销礼品卡的公共兑换：兑换页 `GET /redeem`，接口 `POST /v1/redeem`、`/v1/redeem/preview`、`/v1/redeem/holder`、`/v1/redeem/holder/rotate`（正文上限 4k）。

80/443 交给外部反向代理的面板机（`PANDORA_SKIP_NGINX=1`）上，这份清单要在反向代理里手工配；漏一类，那类功能在订阅域名上就是 404，面板日志里也看不到请求。

### 怎么确认

下面每条都从外面打订阅域名，每类路径一条。`<订阅链接>` 用自己的一条订阅链接（换成这个订阅域名）。

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
# 根路径应回 404（说明 443 已生效、证书可用；回连接错误或证书报错先看下面「常见原因」）
curl -s -o /dev/null -w '%{http_code}\n' https://<订阅域名>/
# 订阅拉取应回 200
curl -s -o /dev/null -w '%{http_code}\n' '<订阅链接>'
# 私有 DoH 不带 dns 参数应回 400（令牌认过了、报文为空；回 404 是代理没放行或链接不对）
curl -s -o /dev/null -w '%{http_code}\n' '<订阅链接>/dns-query'
# 导入页点击上报应回 204（正文不是认得的事件，不记统计）
curl -s -o /dev/null -w '%{http_code}\n' -X POST --data x '<订阅链接>/e'
# 用户端探测接口应回 204（用户端「我的套餐」页靠它判断这个域名连不连得上）
curl -s -o /dev/null -w '%{http_code}\n' https://<订阅域名>/v1/sub-probe
# 兑换页应回 200（只有分销专用组的域名会发给客户，但每个订阅域名都放行）
curl -s -o /dev/null -w '%{http_code}\n' https://<订阅域名>/redeem
# 兑换的四个接口发空 JSON：preview 与 redeem 应回 409（卡密用不了），holder 与 holder/rotate 应回 401（管理编号不对）
for p in /v1/redeem/preview /v1/redeem /v1/redeem/holder /v1/redeem/holder/rotate; do
  printf '%s ' "$p"; curl -s -o /dev/null -w '%{http_code}\n' -X POST -H 'Content-Type: application/json' --data '{}' "https://<订阅域名>$p"
done
# 面板自己的 nginx：检查该域名的 server 块个数，2 = 80 与 443 都有（证书已就绪），1 = 只有 80（缺证书）
grep -c 'server_name <订阅域名>;' /etc/nginx/conf.d/pandora.conf
# 面板自己的 nginx：重新应用查看是否有缺证书的告警
sudo /opt/pandora/deploy/edge-tls.sh apply
```

判读：上面哪一条回 404（兑换接口回 403 或 405 也算），就是那一类没放行；兑换接口每个来源 IP 每分钟合计 20 次，连着重跑回 429 是正常的。拉取链接与兑换页都不要用 `curl -I` 判断：它发 HEAD，拉取接口不处理 HEAD（会回 404），兑换页回 405；只有 `/v1/sub-probe` 的 HEAD 回 204。

### 常见原因

- **外部反向代理漏了路径**（`PANDORA_SKIP_NGINX=1` 的面板机）：反向代理的订阅域名配置是照着清单手写的，模板后来加了路径（例如兑换页）没跟上，或新加的分销域名是从旧配置抄的。按第 21 章第 10 条补齐，再跑上面每一条。
- **`deploy.env` 没登记或拼错**：未在 `PANDORA_SUB_DOMAINS` 中登记的域名，80 端口回 444（默认阻断未知 Host），443 落到面板主站的 server 块上、客户端报证书与域名不匹配。
- **证书没放或文件名不对**：证书目录必须在 `/etc/pandora/tls/sub/<订阅域名>/`，文件必须叫 `fullchain.pem` 与 `privkey.pem`（缺证书时脚本只渲染 80，443 连不上）。
- **证书续期后没 reload**：certbot 或其它工具续期后未重载 nginx（certbot 申请时须带 `--deploy-hook 'systemctl reload nginx'`）。
- **DNS 没解析过来**：订阅域名的 A / AAAA 记录未解析到面板所在服务器的公网 IP。
- **注意**：订阅域名的证书目前不自动申请与续期（`edge-tls.sh` 只管面板主域名），需要运维自己管理。
- **后台显示的「有效权重」= 基础权重 × 分数**：分数在 0.1–3 之间，随时间（6 小时半衰期）回落到 1。经该域名的成功拉取和用户端探测成功会升高它；用户端探测失败会降低它；探测的成功和失败都要同一小时里至少 3 个不同账号报同一域名才算，且每个域名每小时探测带来的升降各不超过 0.5。某个域名分数明显低于 1，说明有不少用户的浏览器连不上它：多半是 DNS、证书或被墙；一直是 1 说明最近没人经它拉取，也没人探测（用户端用户只探测自己所在组的域名，要有生效中的订阅）。

### 处理

新加一个订阅域名（以 `sub-a.example.com` 为例）：

1. **DNS 解析**：将 `sub-a.example.com` 解析到面板服务器公网 IP。
2. **【写】登记域名**：编辑 `/etc/pandora/deploy.env`，追加或修改 `PANDORA_SUB_DOMAINS`（多个以逗号分隔）：
   ```bash
   PANDORA_SUB_DOMAINS=sub-a.example.com,sub-b.example.com
   ```
3. **【写】先渲染出 80**（供 ACME HTTP-01 校验）：
   ```bash
   exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
   sudo /opt/pandora/deploy/edge-tls.sh apply
   ```
   此时该域名仅有 80 端口，且已配置 `/.well-known/acme-challenge/` 目录指向 `/var/www/pandora-acme`。
4. **【写】申请并放置证书**：
   - 方式一（使用 certbot webroot 申请并软链接）：
     ```bash
     exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
     sudo certbot certonly --webroot -w /var/www/pandora-acme -d sub-a.example.com --deploy-hook 'systemctl reload nginx'
     sudo install -d -m 0755 /etc/pandora/tls/sub
     sudo ln -sfn /etc/letsencrypt/live/sub-a.example.com /etc/pandora/tls/sub/sub-a.example.com
     ```
   - 方式二（自备证书）：
     ```bash
     exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
     sudo install -d -m 0755 /etc/pandora/tls/sub/sub-a.example.com
     # 将 fullchain.pem 与 privkey.pem 放入该目录，私钥权限收紧
     sudo chmod 0600 /etc/pandora/tls/sub/sub-a.example.com/privkey.pem
     ```
5. **【写】重新渲染生效**：
   ```bash
   exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
   sudo /opt/pandora/deploy/edge-tls.sh apply
   ```
   此时检测到证书存在，将同时渲染 443 块并重载 nginx。
6. **后台分配**：在面板后台「节点与服务器 › 订阅下发」中将域名加进对应的订阅域名组。

### 什么时候升级处理

- `deploy.env` 已正确配置、证书文件存在且 `nginx -t` 报错无法定位。
- 订阅链接持续返回 502（连不上 `pandora-serve`）或 503（面板依赖不可用）。带上 `pandora.conf`、`journalctl -u pandora-serve -n 50` 和 `curl -v` 输出提给开发。

---

## 15. 换主域名

后台「设置 › 站点」域名卡里的「官网域名」（`site.url`）只管面板拼出去的链接：邮件里的链接、支付回调与付完回跳、订阅链接（用户没分到订阅域名组时）、用户端首页的 canonical、Telegram webhook、内容页里的 `{{siteUrl}}`。留空就用安装时的地址（`config.yaml` 的 `public_base_url`）。

它**不改** nginx、面板证书，也**不改**节点连面板的地址：这三样只看 `public_base_url`，`edge-tls.sh` 与 `render-nginx.sh` 也只给它生成 server 块。所以换域名的顺序是先让新域名能打开面板，再在后台改；不要为了换域名去改 `config.yaml` 的 `public_base_url`（已装的节点、节点接入命令和面板证书都跟着它）。

保存时面板会从本机请求一次 `https://<新域名>/v1/site-config`（5 秒、不跟随跳转），打不开本面板就拒绝保存（「这个地址打不开本面板」），什么都不改；改动记审计 `site.url_changed`（带新旧值）。

### 顺序

1. **DNS**：新域名的 A / AAAA 解析到面板服务器的公网 IP。确认：`dig +short <新域名>`。
2. **【写】nginx 先放出 80**（给 Let's Encrypt 的 HTTP-01 校验用；没有这一步，新域名的 80 会落到默认 server 回 444）。新建一个 `render-nginx.sh` 不管的文件 `pandora.site-domain.conf`（文件名必须排在 `pandora.conf` 之后：`conf.d/*.conf` 按文件名顺序加载，复制过去的 443 块引用 `pandora.conf` 顶部定义的 `log_format pandora_safe`，排在前面 `nginx -t` 会报 unknown log format，而且新域名会顶替成 443 的缺省 server），内容照 `/etc/nginx/conf.d/pandora.conf` 里面板地址那个 80 的 server 块原样复制，只把 `server_name` 换成新域名：

   ```bash
   exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
   sudo grep -n 'server_name' /etc/nginx/conf.d/pandora.conf     # 找到面板地址的 80 与 443 两个块
   sudoedit /etc/nginx/conf.d/pandora.site-domain.conf             # 粘进 80 块，server_name 改成新域名
   sudo nginx -t && sudo systemctl reload nginx
   curl -sI http://<新域名>/.well-known/acme-challenge/x           # 应回 404（不是超时，也不是 444 断开）
   ```

3. **【写】证书**：

   ```bash
   exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
   sudo certbot certonly --webroot -w /var/www/pandora-acme -d <新域名> --deploy-hook 'systemctl reload nginx'
   ```

   certbot 自带的 `certbot.timer` 会续期它；`edge-tls.sh` 只管面板地址的证书，不管这一张。
4. **【写】nginx 再放出 443**：把 `pandora.conf` 里面板地址那个 443 的 server 块也复制进 `pandora.site-domain.conf`，改三处：`server_name` 换成新域名；删掉 `listen 127.0.0.1:9080;` 那一行（本机运维入口只留一个）；`ssl_certificate` / `ssl_certificate_key` 换成 `/etc/letsencrypt/live/<新域名>/fullchain.pem` 与 `privkey.pem`。后台前缀等其余内容不动。

   ```bash
   exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
   sudo nginx -t && sudo systemctl reload nginx
   curl -s https://<新域名>/v1/site-config                          # 应回 {"registration_mode":…} 这样的 JSON
   ```

   这个文件是手工维护的：升级后 `pandora.conf` 由脚本重新渲染，这一份不会跟着变。升级后对照新的 `pandora.conf` 把两个块再复制一遍。
5. **【写】人机验证的域名**（后台开了 Turnstile 或 reCAPTCHA 才做）：先到 Cloudflare Turnstile 或 Google reCAPTCHA 的控制台，把新域名加进当前 site key 的域名列表，旧域名先不删。没加的话新域名上的用户端拿不到验证令牌，注册、找回密码、邮件链接登录都过不去。
6. **【写】在后台改主域名**：填 `https://<新域名>`，保存时要重新输入密码。保存成功后新发的邮件、新建的支付单、用户端里复制的链接都用新域名，立即生效（worker 里最多晚 30 秒）。
7. **旧域名至少再留 7 天**，DNS、nginx 与证书都不要动：
   - 改之前建的支付单，渠道仍按建单时的回调地址推回调（易支付、CoinPayments 的回调地址随单下发）。CoinPayments 的验签、付完回跳、人机验证的来源核对在改后 30 天内同时认新旧两个域名（只认上一个，30 天后旧的也不再认）。支付单 30 分钟就过期，连着换两次最多让 CoinPayments 的单晚一点入账（回调验签不过，由 worker 主动查单补记），两次隔开 1 小时以上就不受影响。
   - 旧域名下线以后，记得到人机验证控制台把它从 site key 的域名列表里删掉。
   - 已经发出的邮件里的链接（登录链接 15 分钟内有效）、用户收藏的旧地址、客户端里的旧订阅链接，都还指向旧域名。
   - BTCPay 的回调地址是在 BTCPay 商店里手工填的（第 5 章），不会自己变：要么在 BTCPay 商店「Settings › Webhooks」里改成新域名，要么旧域名一直留着。单独设了「回调地址」前缀的，回调不受主域名影响。
8. **Telegram**：保存主域名后，面板会用现有的 webhook 密钥把 Telegram webhook 自动重新注册到 `https://<新域名>/v1/webhooks/telegram`（只在 Telegram 已启用、注册过 webhook 时做；新域名不是 https 时不注册）。失败不影响主域名的保存。确认：

   ```bash
   sudo grep 'Telegram webhook' /var/log/pandora/serve.log | tail -n 3
   # 「已重新注册到新地址」= 成功；「重新注册失败」「没有重新注册」= 没成，后面带原因
   ```

   再用自己的 Telegram 私聊 bot 发 `/start`，有回复就通了。没成功时到后台「设置 › 通知渠道」的 Telegram 卡片点一次保存，会按当前主域名重新注册（这次会换一个新的 webhook 密钥）。不要用 `curl` 带 Bot Token 去查 `getWebhookInfo`：Token 会进 shell 历史和 `ps`。重新注册在保存主域名的请求里同步做（最多等 15 秒）；正好同时有人保存了 Telegram 设置（会换 webhook 密钥）时，bot 可能收不到消息，再到 Telegram 卡片点一次保存即可。

### 改回去

后台把主域名清空保存，就恢复用 `public_base_url`（不做连通核对）。改回去之后同样把刚才那个域名留 7 天。

### 什么时候升级处理

- 新域名上 `curl -s https://<新域名>/v1/site-config` 回的是本面板的 JSON，后台保存仍然报「这个地址打不开本面板」：先看 `sudo grep '主域名连通核对' /var/log/pandora/serve.log | tail -n 5` 里的原因。面板是从本机去请求新域名的：本机的 DNS 要解析到公网地址（解析成内网或回环地址会被当成不安全的出站请求拦下）、出站防火墙要放行 443。仍查不出原因，带上这几行日志提给开发。

## 16. 数据巡检告警

`pandora-worker` 每 30 分钟（每小时第 19、49 分）跑一轮定时任务 `report:integrity`，逐项检查库里约束拦不住的跨表一致性。每项检查的最新结果写进表 `integrity_checks`，后台「仪表盘 › 要处理」读这张表：有违例时出第四格「数据巡检」，标红。告警发到 Telegram 管理员群组，文案是「数据巡检发现异常 / 检查：<中文名>（<代号>）/ 违例：N 条」，规则如下：

- 某项从 0 变成非 0 时发一条；违例数比这一段上次告警时多了，再发一条；数不变或变少不发。
- 回到 0 不发。之后再出现算新的一段，从头算起。
- 没开 Telegram 或没配管理员群组时不发。巡检结果照写，配好后下一轮照发。
- 告警只带检查名和违例数，样例 id 在 `integrity_checks.sample` 里，最多 5 个，新的在前。
- 已知不用处理的项可以「确认」：后台「要处理」分节右上角「巡检明细」里逐项点「确认」（审计 `integrity.acked`），记下此刻的违例数与样例。之后每轮结果没超出这个范围（违例数不变多、样例都在确认时的样例里），这一项就不进「要处理」、不发告警；违例变多、出现确认时没有的样例或回到 0，巡检自动清掉确认，照上面的规则报。「取消确认」（审计 `integrity.unacked`）让它马上回到「要处理」。确认只压提醒，不改数据，表里 `acked_count`、`acked_sample`、`acked_at` 三列记着确认时的样子。

这些检查出现违例，都说明有 bug，或有人绕过面板手改过库，而不是用户操作造成的。处理的先后：

1. 先用下文的只读 SQL 确认，并记下样例。
2. 用户受影响的（付了钱没拿到东西、钱被冻着），先用后台的现成操作把用户补上。
3. 要改库的，只照本章给的 SQL 做：整段放进一个事务，先查后改，每条 `UPDATE` 都带上刚查到的旧值当条件，回的行数不对就 `ROLLBACK`。改之前照「约定」先备份。改库的 SQL 块（以 `BEGIN;` 开头的）不要整段灌给 psql：先用不带参数的 `pg` 进交互会话，再逐条粘贴，看清每条的输出再往下。
4. 账本交易、分录、兑换流水、预留流水这类只追加的表，不删、不改。本章给不出 SQL 的，带上确认结果升级处理。

### 怎么确认

```bash
# 每项最近一次的结果：count 违例数、sample 样例 id、failing_since 这一段从什么时候开始
pg -c "SELECT code, count, sample, checked_at, failing_since, alerted_count, acked_count, acked_at FROM integrity_checks ORDER BY code;"
# 巡检本身有没有在跑、哪项失败（失败的那项保留上一次的结果，其余照跑）
sudo grep -h '数据巡检' /var/log/pandora/worker.log | tail -n 20
```

- `checked_at` 停在一小时以前，说明巡检没在跑，或这一项每轮都失败：先按第 1 章查 worker 与定时任务调度器。后台「要处理」的「数据巡检」格子在某项超过 2 小时没更新时也会标红、写「巡检没在跑」。
- 日志里有「数据巡检：检查失败」，多半是查询超时（应用账号每条语句限 15 秒）：按第 7 章查锁等待与慢语句。

下面每节的 `<…>` 换成 `sample` 里的 id。

### ledger_drift 账本漂移

**是什么。** 科目的余额缓存 `ledger_accounts.balance` 和这个科目全部分录的合计对不上。借方为正的科目是 `channel_cash`、`platform_fee_expense`、`platform_promo_expense`、`suspense`，余额 = 借 − 贷；其余科目余额 = 贷 − 借。样例是科目 id。后台概览接口（`GET v1/overview`）的 `ledger_drift_accounts` 是同一口径，但是现算的。

**确认。**

```bash
pg <<'SQL'
SELECT a.id, a.account_type, a.owner_user_id, a.owner_ref, a.balance AS cached,
       CASE WHEN a.account_type IN ('channel_cash', 'platform_fee_expense', 'platform_promo_expense', 'suspense')
            THEN coalesce(sum(e.amount) FILTER (WHERE e.direction = 'debit'), 0) - coalesce(sum(e.amount) FILTER (WHERE e.direction = 'credit'), 0)
            ELSE coalesce(sum(e.amount) FILTER (WHERE e.direction = 'credit'), 0) - coalesce(sum(e.amount) FILTER (WHERE e.direction = 'debit'), 0)
       END AS from_entries
  FROM ledger_accounts a LEFT JOIN ledger_entries e ON e.account_id = a.id
 WHERE a.id = '<科目 id>'
 GROUP BY a.id;
-- 这个科目最近的交易，找是哪一笔之后对不上的
SELECT t.occurred_at, t.kind, t.source_type, t.source_id, t.actor_kind, e.direction, e.amount
  FROM ledger_entries e JOIN ledger_transactions t ON t.id = e.transaction_id
 WHERE e.account_id = '<科目 id>'
 ORDER BY t.occurred_at DESC LIMIT 20;
SQL
```

**处理。** 分录才是账，余额缓存只是它的副本。没有后台操作能改缓存。

- 先弄清是谁把缓存改坏了：看审计日志，问有没有人手跑过 SQL。
- 确认分录是对的、只是缓存坏了，就**【写】**按分录校准缓存。校准不留审计，先把科目 id、`cached`、`from_entries` 和原因记进运维记录。用户类科目（`user_balance`、`user_commission_available` 等）`from_entries` 比 `cached` 小时，往下校准等于扣用户能用的钱，万一是分录缺了就扣错了：这种情况不自己校准，升级处理。行锁挡住同时记账。用户类科目算出来是负数时，`ledger_accounts_user_nonnegative` 会拒绝，说明分录本身有问题，这时升级处理。

```sql
\quit  -- 示例，勿执行：替换 <…> 后进 pg 交互会话逐条粘贴，看清每条的输出再往下
BEGIN;
SET LOCAL lock_timeout = '5s';
SELECT id, account_type, balance FROM ledger_accounts WHERE id = '<科目 id>' FOR UPDATE;
-- 再跑一遍上面「确认」的第一条，核对 cached 与 from_entries；下面的 <cached> 填刚看到的 cached
UPDATE ledger_accounts a
   SET balance = CASE WHEN a.account_type IN ('channel_cash', 'platform_fee_expense', 'platform_promo_expense', 'suspense')
                      THEN s.d - s.c ELSE s.c - s.d END,
       updated_at = now()
  FROM (SELECT coalesce(sum(amount) FILTER (WHERE direction = 'debit'), 0) AS d,
               coalesce(sum(amount) FILTER (WHERE direction = 'credit'), 0) AS c
          FROM ledger_entries WHERE account_id = '<科目 id>') s
 WHERE a.id = '<科目 id>' AND a.balance = <cached>;
-- 应回 UPDATE 1；不是 1 就 ROLLBACK
COMMIT;
```

- 反过来，缓存是对的、分录缺了或多了：分录只追加，不能改也不能删。升级处理，带上面两条查询的结果。

**修好之后。** 再跑「确认」的第一条，`cached = from_entries`。下一轮巡检（30 分钟内）`ledger_drift` 回到 0。

### ledger_hold_mismatch 余额冻结对不上

**是什么。** 用户的冻结科目（`user_balance_hold`）余额，不等于他名下状态为 `held` 的冻结行（`balance_holds`）的金额合计。下单用余额抵扣时冻结，付款时扣款，取消或超时时释放，每一步都在同一笔交易里同时改冻结行和冻结科目。样例是用户 id。

**确认。**

```bash
pg <<'SQL'
SELECT a.balance AS hold_account,
       (SELECT coalesce(sum(amount), 0) FROM balance_holds WHERE user_id = a.owner_user_id AND status = 'held') AS held_rows
  FROM ledger_accounts a
 WHERE a.account_type = 'user_balance_hold' AND a.owner_user_id = '<用户 id>';
SELECT o.order_no, o.status AS order_status, h.amount, h.status AS hold_status, h.held_at, h.captured_at, h.released_at
  FROM balance_holds h JOIN orders o ON o.id = h.order_id
 WHERE h.user_id = '<用户 id>'
 ORDER BY h.held_at DESC LIMIT 20;
SQL
```

如果同一个科目也在 `ledger_drift` 的样例里，先按上一节处理漂移。冻结行是 `held`、订单却已经不是待支付的，和 `order_reservation_mismatch` 是同一个根因。

**处理。** 冻结行的扣款和释放交易号有外键，指向只追加的账本交易，手补就等于手记账，所以本节不给改库 SQL，也没有后台操作能单独改冻结。带上两条查询的结果和订单号升级处理。用户因此有钱用不了的，可以先在后台用户详情里「调整余额」临时补上，原因写明「数据巡检 ledger_hold_mismatch」。升级时写明补了多少，修复时要把这笔一起算进去（先冲回，或修复时不再退还），否则用户会拿到两份。

**修好之后。** `hold_account = held_rows`，下一轮巡检回到 0。

### payment_unsettled 收款了订单却没付

**是什么。** 近 7 天入账的收款（`payments`）既没进挂账（`late_payment_cases`），订单也不是 `paid` / `fulfilled`。正常情况下，收款入账和结算订单在同一个事务里：订单不能收时，会在同一事务里开挂账案，去「订单 › 待处理到账」处理。样例是收款 id。

**确认。**

```bash
pg <<'SQL'
SELECT p.id, p.paid_at, p.amount, p.provider_payment_id, o.order_no, o.kind, o.status, o.user_id
  FROM payments p JOIN orders o ON o.id = p.order_id
 WHERE p.id = '<收款 id>';
SELECT count(*) AS late_cases FROM late_payment_cases WHERE payment_id = '<收款 id>';
SELECT t.kind, t.occurred_at FROM ledger_transactions t
 WHERE t.source_type = 'order' AND t.source_id = (SELECT order_id FROM payments WHERE id = '<收款 id>')
 ORDER BY t.occurred_at;
SQL
```

**处理。** 用户付了钱，没拿到东西。订单和收款表有守卫，不手改，先用后台把用户补上：

- 充值单：在用户详情里「调整余额」，补上 `amount`。
- 新购、续费、换套餐：订阅已经存在的，在用户详情里「加时长」；没有订阅的，用「订单 › 订单」的「人工开单」开给他。

原因都写明「数据巡检 payment_unsettled 收款 <收款 id>」。不要对这张订单「标记已支付」：那会再记一笔收款，钱就重复了。补完之后，带上三条查询的结果升级处理，查结算为什么没落下来。升级时写明补了什么（余额金额、天数或开的单）和审计原因：开发修复时不再给用户发放，或先冲回这笔补偿，否则用户会拿到两份。

**修好之后。** 这一项只回看收款时间在 7 天以内的，补偿不会让计数回落，要等这笔收款满 7 天滑出窗口才回到 0。数不变不会重复告警，只有新增的才会再告警。红着的这段时间里，一条滑出窗口、同时新增一条，计数不变，也不会告警：每次看 `sample` 里有没有新的 id。

### order_paid_unfulfilled 已付订单没落地

**是什么。** 订单停在 `paid`。结算时先标 `paid`，在同一事务里接着履约（开通、续期、叠加、换套餐、重置流量、充值入余额），然后转成 `fulfilled`。提交以后还停在 `paid`，说明履约那一步被绕过了，或者只写了一半。样例是订单 id。

**确认。**

```bash
pg <<'SQL'
SELECT o.order_no, o.kind, o.status, o.user_id, o.subscription_id, o.total_amount, o.paid_at, o.fulfilled_at
  FROM orders o WHERE o.id = '<订单 id>';
SELECT kind, occurred_at FROM ledger_transactions
 WHERE source_type = 'order' AND source_id = '<订单 id>' ORDER BY occurred_at;
SQL
```

**处理。** 订单状态不手改，没有「重新履约」的操作。先按订单种类用后台补上用户：充值「调整余额」；有订阅的「加时长」；新购没开出订阅的「人工开单」。原因写明「数据巡检 order_paid_unfulfilled <订单号>」。然后带上两条查询的结果升级处理。升级时写明补了什么（余额金额、天数或开的单）和审计原因：开发修复时不再给用户发放，或先冲回这笔补偿，否则用户会拿到两份。

**修好之后。** 订单由开发修到 `fulfilled` 后，下一轮巡检回到 0。修之前一直显示同一个数，不会重复告警。

### order_reservation_mismatch 订单预留没释放

**是什么。** 订单预留（`order_reservations`，管券的占用与余额冻结）和订单状态脱节了，有两种情况：

- 预留还是 `held`，订单已经不是待支付：券一直占着，冻结的余额一直冻着。
- 待支付订单的预留不是 `held`。

建单、结算、取消、超时都在同一事务里同时改订单和预留。样例是订单 id。

**确认。**

```bash
pg <<'SQL'
SELECT o.order_no, o.status AS order_status, o.user_id, r.state AS reservation_state, r.expires_at, r.captured_at, r.released_at
  FROM orders o LEFT JOIN order_reservations r ON r.order_id = o.id
 WHERE o.id = '<订单 id>';
SELECT status, amount FROM balance_holds WHERE order_id = '<订单 id>';
SELECT status FROM coupon_redemptions WHERE order_id = '<订单 id>';
SQL
```

**处理。**

- 订单是待支付、预留不是 `held`：在「订单 › 订单」里「取消订单」，原因写明「数据巡检 order_reservation_mismatch」。取消报错的，升级处理。
- 预留还是 `held`、订单已关闭：释放预留要同时记余额释放的账本交易，不手改。用户急着用钱的，先在用户详情里「调整余额」临时补上冻结的那部分，原因写明「数据巡检 order_reservation_mismatch <订单号>」，然后带上三条查询的结果升级处理。开发修复时释放冻结会把这笔钱退回余额：升级时写明补了多少，修复时先冲回这笔调整，否则用户会拿到两份。

**修好之后。** 订单与预留状态一致后，下一轮巡检回到 0。

### commission_unpaid_order 佣金挂在没付的订单上

**是什么。** 近 7 天产生、没作废的佣金条目，订单却不是 `paid` / `fulfilled`。佣金只在订单结算事务里计提，订单付了就不会再变回没付，所以这笔佣金不该存在。样例是佣金条目 id。

**确认。**

```bash
pg <<'SQL'
SELECT c.id, c.status, c.review_required, c.commission_amount, c.created_at, c.order_no, o.status AS order_status
  FROM commission_entries c JOIN orders o ON o.id = c.order_id
 WHERE c.id = '<条目 id>';
SQL
```

**处理。** 先作废这笔佣金，把它从推荐人的待结佣金冲回去：

- 条目是 `pending` 且已经待复核（`review_required = t`）：直接到「支付 › 佣金与提现」的待复核佣金里点「作废」，原因写明「数据巡检：订单没付」。
- 条目是 `pending` 但还没待复核：先**【写】**把它转成待复核，再到同一页去作废。

```sql
\quit  -- 示例，勿执行：替换 <…> 后进 pg 交互会话逐条粘贴，看清每条的输出再往下
BEGIN;
SET LOCAL lock_timeout = '5s';
SELECT id, status, review_required FROM commission_entries WHERE id = '<条目 id>' FOR UPDATE;
UPDATE commission_entries
   SET review_required = true, review_reason = '数据巡检：订单没付', updated_at = now()
 WHERE id = '<条目 id>' AND status = 'pending' AND NOT review_required;
-- 应回 UPDATE 1；不是 1 就 ROLLBACK
COMMIT;
```

- 条目已经是 `available`（解冻进了可提现）：作废不了，升级处理。

无论哪种，都带上确认结果升级处理，查订单为什么没付却计了佣金。

**修好之后。** 作废后这条不再算违例，下一轮巡检回落。

### giftcard_redemption_mismatch 礼品卡兑换对不上

**是什么。** 码和兑换流水对不上，有两种情况：

- 码标了 `used`，却没有兑换流水（`gift_card_redemptions`）。
- 有兑换流水，码却不是 `used`，或者码上的 `used_by` 不是兑换人。

兑换时，改码、发放、写流水在同一事务里。兑换流水只追加，以它为准。样例是码 id。

**确认。**

```bash
pg <<'SQL'
SELECT c.id, c.code_mask, c.status, c.used_by, c.used_at, r.user_id AS redeemed_by, r.redeemed_at,
       r.balance_amount, r.traffic_bytes, r.expire_days, r.plan_id, r.subscription_id
  FROM gift_card_codes c LEFT JOIN gift_card_redemptions r ON r.code_id = c.id
 WHERE c.id = '<码 id>';
-- 余额卡有没有真的入账
SELECT kind, occurred_at FROM ledger_transactions WHERE source_type = 'gift_card_code' AND source_id = '<码 id>';
-- 有没有走过兑换（审计与兑换同事务写；加时长、加流量、重置流量、套餐卡都不记账本，只能看这条和下一条）
SELECT occurred_at, actor_id FROM audit_events
 WHERE action = 'gift_card.redeemed' AND resource_type = 'gift_card_code' AND resource_id = '<码 id>';
-- 有没有落到订阅上（开通、续期、换套餐会带上码 id）
SELECT subscription_id, event_type, occurred_at FROM subscription_events WHERE payload->>'gift_card_code_id' = '<码 id>';
SQL
```

**处理。**

- 有兑换流水，码上的状态或兑换人不对：**【写】**按流水把码改回来。

```sql
\quit  -- 示例，勿执行：替换 <…> 后进 pg 交互会话逐条粘贴，看清每条的输出再往下
BEGIN;
SET LOCAL lock_timeout = '5s';
SELECT c.id, c.status, c.used_by, r.user_id, r.redeemed_at
  FROM gift_card_codes c JOIN gift_card_redemptions r ON r.code_id = c.id
 WHERE c.id = '<码 id>' FOR UPDATE OF c;
UPDATE gift_card_codes c
   SET status = 'used', used_by = r.user_id, used_at = r.redeemed_at, updated_at = now()
  FROM gift_card_redemptions r
 WHERE c.id = '<码 id>' AND r.code_id = c.id
   AND (c.status <> 'used' OR c.used_by IS DISTINCT FROM r.user_id);
-- 应回 UPDATE 1；不是 1 就 ROLLBACK
COMMIT;
```

- 码标了 `used`、没有兑换流水，而且上面第二、三、四条**都**查不到：用户没拿到东西，**【写】**把码放回未使用，让用户重新兑换。只要有一条查得到，奖励可能已经发了（加时长、加流量、重置流量和套餐卡不记账本），放回去会让用户再拿一份：码保持 `used`，升级处理。

```sql
\quit  -- 示例，勿执行：替换 <…> 后进 pg 交互会话逐条粘贴，看清每条的输出再往下
BEGIN;
SET LOCAL lock_timeout = '5s';
SELECT id, status, used_by, used_at FROM gift_card_codes WHERE id = '<码 id>' FOR UPDATE;
UPDATE gift_card_codes
   SET status = 'unused', used_by = NULL, used_at = NULL, updated_at = now()
 WHERE id = '<码 id>' AND status = 'used'
   AND NOT EXISTS (SELECT 1 FROM gift_card_redemptions WHERE code_id = '<码 id>')
   AND NOT EXISTS (SELECT 1 FROM ledger_transactions WHERE source_type = 'gift_card_code' AND source_id = '<码 id>')
   AND NOT EXISTS (SELECT 1 FROM audit_events
                    WHERE action = 'gift_card.redeemed' AND resource_type = 'gift_card_code' AND resource_id = '<码 id>')
   AND NOT EXISTS (SELECT 1 FROM subscription_events WHERE payload->>'gift_card_code_id' = '<码 id>');
-- 应回 UPDATE 1；不是 1 就 ROLLBACK
COMMIT;
```


**修好之后。** 下一轮巡检回到 0。

### subscription_expire_overdue 订阅到期没停

**是什么。** 订阅的到期时间已经过去 10 分钟以上，状态还是 `active`。到期扫描 `subscription:expire` 每分钟跑一轮，落后这么多，说明任务卡了：worker 没在跑、批次一直失败，或者有行被长期锁着。停发不靠它，节点名单和订阅拉取都按到期时间现算，但订阅状态、到期事件和到期通知都停在半截。样例是订阅 id。

**确认。**

```bash
pg -c "SELECT id, user_id, status, current_period_end, now() - current_period_end AS overdue FROM subscriptions WHERE id = '<订阅 id>';"
sudo grep -h 'subscription:expire' /var/log/pandora/worker.log | tail -n 20
# 有没有长时间持锁的会话
pg -c "SELECT pid, state, now() - xact_start AS xact_age, left(query, 80) FROM pg_stat_activity WHERE xact_start < now() - interval '5 minutes' ORDER BY xact_start;"
```

**处理。** 不改库。按第 1 章让 worker 和定时任务调度器恢复。日志里扫描一直报错的，按报错查；有长事务挡着的，按第 7 章处理。扫描恢复后，积压会自己追上。

**修好之后。** 订阅转为 `expired`，下一轮巡检回到 0。

### subscription_close_overdue 过期订阅没关续费窗口

**是什么。** 订阅已经过期，并且过了 30 天续费窗口再加 10 分钟，`renewal_closed_at` 还是空的。这一步也由到期扫描做：关续费窗口、吊销旧的订阅链接。样例是订阅 id。

**确认。**

```bash
pg -c "SELECT id, user_id, status, current_period_end, renewal_closed_at FROM subscriptions WHERE id = '<订阅 id>';"
sudo grep -h 'subscription:expire' /var/log/pandora/worker.log | tail -n 20
```

**处理。** 同上一节，不改库，让到期扫描恢复。

**修好之后。** `renewal_closed_at` 有值，下一轮巡检回到 0。

### server_offline_long 服务器长时间离线

**是什么。** 服务器状态是「就绪」（ready）、名下有在役节点，但超过 30 分钟（`ServerOfflineAlertAfter`）没有心跳，或从没心跳过。有新鲜节点时下发会先摘掉它的节点（`preferFresh`），用户多半拿不到这些线路，后台不看就没人知道。维护中、排空中的服务器和只有草稿节点的服务器不算。样例是服务器 id（离线最久的在前）。只报警，不改状态。告警只在台数变多时发：一台恢复、另一台同时掉线，台数不变就不会再发一次，以后台「要处理」里的数为准。

**确认。**

```bash
pg -c "SELECT id, name, status, last_heartbeat_at FROM servers WHERE id = '<服务器 id>';"
```

后台「服务器」里打开这台，看最后心跳与每台机器的状态；再用探针（Komari）或 SSH 看机器本身是否还活着、`pandora-native` 是否在跑。

**处理。** 不改库。机器还在就让节点程序恢复（重启、查网络）；机器不要了就在后台把它的节点停用，或把服务器转「维护」，这一项就不再算它。

**修好之后。** 心跳恢复，或节点停用、服务器转维护后，下一轮巡检回到 0。

### node_zero_traffic 在役节点长时间零流量

**是什么。** 节点能下发（在役、没超流量、服务器就绪）、在启用的权限组里、服务器 30 分钟内有心跳（`ServerOfflineAlertAfter`；更久没心跳的归上一节）、建满 48 小时（`ZeroTrafficAlertAfter`），但最近 48 小时上下行合计为 0。心跳只说明机器连得出来，不说明用户连得进去：入站端口被封、证书或 SNI 坏了、端口被别的程序占了，后台都还显示「运行中」。没人用的冷门线路两天没流量也会算进来，以确认后的结论为准。草稿、已停用的节点不算。只在停用的权限组里的节点也不查：停用的权限组照样给已有的套餐绑定下发，但这一项只看启用的权限组，是已知的范围。样例是节点 id（新的在前）。只报警，不改状态。告警只在个数变多时发。

**确认。**

```bash
pg -c "SELECT n.name, n.serving_status, s.name AS server, s.last_heartbeat_at, n.created_at,
  (SELECT max(h.hour_start) FROM node_traffic_hourly h WHERE h.node_id = n.id AND h.upload_bytes + h.download_bytes > 0) AS last_traffic_hour
  FROM nodes n JOIN servers s ON s.id = n.server_id WHERE n.id = '<节点 id>';"
```

`last_traffic_hour` 为空或早于 48 小时前，就是这一项说的情况。再用真实客户端按订阅里的这条线路连一次，并从面板机以外的网络测一下节点的入站端口通不通。

**处理。** 不改库。连不上就修节点（入站、证书、端口占用、机器的防火墙或云厂商的安全组）；机器不要了或暂时不用，就在后台把节点停用。确实是没人用的冷门线路，在「巡检明细」里点「确认」，个数不涨就不再提醒。

**修好之后。** 节点有了流量，或节点停用后，下一轮巡检回到 0。

### subscription_no_serving_node 有效订阅的线路里没有可服务节点

**是什么。** 订阅是 active 且没到期，但它的套餐绑的权限组里没有一个可服务节点（在役、没超流量、服务器就绪且见过心跳，与套餐列表的「可服务节点」同口径）。用户拉到的订阅里没有线路。管理员的订阅不算（管理员拿全部节点）；只按套餐绑的池算，不看池的用户组限定和单独授权的节点。样例是订阅 id。只报警，不改数据。

**确认。**

```bash
pg -c "SELECT s.id, s.user_id, s.plan_id, p.name, s.current_period_end FROM subscriptions s JOIN plans p ON p.id = s.plan_id WHERE s.id = '<订阅 id>';"
pg -c "SELECT pool_id FROM plan_node_pools WHERE plan_id = '<套餐 id>';"
```

后台「套餐」里打开这个套餐，看「线路」与可服务节点数；再到「节点」里看这些权限组的节点是不是都停用、退役、超流量，或服务器离线。

**处理。** 不改库。节点问题按节点处理（上线、换绑权限组、恢复服务器）；套餐不该再有人用的，按运营决定给这些用户换套餐或补偿。已知的历史订阅如果确认不用管，记下来，数会一直挂着，但不会重复告警（只在变多时再发）。

**修好之后。** 套餐线路里有可服务节点，下一轮巡检回到 0。

### plan_name_traffic_mismatch 套餐名里的流量与额度不符

**是什么。** 发布过的套餐，名字里写了流量（如「200G 月付」「1T」，不分大小写，G/GB/GiB/T/TB/TiB），但当前版本的流量上限对不上（按 1024³ 或 10⁹ 换算都不等），或者套餐不限流量。名字里没写、或写了两个不同的数的不判；「5Gbps」这类后面紧跟字母的不算。「4G」这类不是流量的写法会误报，看一眼即可。样例是套餐 id。只报警，不改数据。

**确认。**

```bash
pg -c "SELECT p.id, p.name, q.limit_value, q.period FROM plans p LEFT JOIN quota_definitions q ON q.plan_version_id = p.current_version_id AND q.metric = 'traffic.bytes' WHERE p.id = '<套餐 id>';"
```

**处理。** 不改库。在后台改套餐名或改用量（改用量走草稿 → 发布，老用户下个周期切换）；改哪一边按运营决定。

**修好之后。** 名字与额度一致，下一轮巡检回到 0。

### 什么时候升级处理

- 本章写了「升级处理」的情况。
- 同一项刚修好，过几轮又出现。
- 某项检查连续报「检查失败」，第 7 章也查不出锁或慢语句。

升级时带上：

- `integrity_checks` 的那一行；
- 各节「确认」SQL 的输出；
- `worker.log` 里这段时间的「数据巡检」日志；
- 出现前后有没有人手改过库；
- 已经做的临时补偿：调了多少余额、加了几天、开了哪张单，各自的审计原因。

## 17. 节点在线升级与签名密钥

**停止分发**：在面板机用 `/opt/pandora/bin/pandora fleet withdraw <节点版本号>`，填清单里的完整 version。只接受当前或已归档版本，可重复执行。命令走本机运维套接字，记录 `server.version_withdrawn`。无需先发布修复版。该版本的新升级、新下载和安装校验和都会被拒绝，换包、重启后仍有效。已开始下载或安装的机器仍可能成功，用 `pandora fleet servers` 与后台机器列表核对结局。不会自动退回，已运行的问题版本按 17.3 单独评估。

发起升级时，面板把清单、签名和可用架构的程序保存在 `/var/lib/pandora-node-packages/<清单 SHA-256>/`。反向代理须原样转发 `?manifest=…`，不得跳过源站验证。归档按摘要复用，留意磁盘用量。迁机一起保留该目录和其中的 `withdrawn/` 撤回记录。不要回滚到不识别撤回记录的面板程序后继续分发。

后台勾选服务器点「升级到 vX」后，面板把签过名的发布清单 `pdnd-manifest.json`、签名 `pdnd-manifest.json.sig` 和本机架构的下载地址发给节点。节点进程验签、下载、核摘要后放进暂存区，root 侧助手（`pandora-native-upgrade.path` 触发的 `pandora-native upgrade-apply`）用**已安装二进制自己内置的公钥**再验一遍，留 `.prev`、换上新版、重启 `pandora-native`，180 秒内新进程连不上面板就自动装回旧版。设计见 `docs/architecture.md` 11.6。

信任根是编进 pdnd 的公钥（`pdnd/upgrade/keys/*.pub`），不是面板：面板被攻破也签不出节点肯装的包。所以**签名私钥只放两处**：维护者的密码管理器，与 GitHub 仓库 environment `release-signing` 的 secret `PDND_SIGNING_KEY`。不放面板机、节点机、仓库、CI 日志，也不长期留在维护者的电脑上。

不进后台也能做：面板机上 `pandora fleet`（root 跑）经本机运维套接字 `/run/pandora/ops.sock` 调正在跑的 `pandora-serve`，不用后台账号；连得上这个套接字的只有 root 与面板账号，发起的升级与退回在审计里记成系统。

```bash
sudo /opt/pandora/bin/pandora fleet servers                 # 只读：每台服务器能不能升、最近一次升级的结局（各列见 --help，--json 出全量）
sudo /opt/pandora/bin/pandora fleet upgrade <服务器 id>...   # 【写】下发在线升级；--instance <机器 id> 只升其中几台
sudo /opt/pandora/bin/pandora fleet revert <服务器 id>...    # 【写】经通道装回上一次在线升级之前的那一版（48 小时内）
```

退出码 4 是连不上套接字：`pandora-serve` 没在跑或正在重启，或者这台机器的服务单元还是没有这个入口的旧版（`systemctl cat pandora-serve | grep RuntimeDirectory` 为空，走一次 `install.sh` 升级就有）。后台进了只读模式时它的写同样被拒。

### 怎么确认

面板机上（只读）：

```bash
# 最近的升级任务，一台机器一行（一个服务器下有几台机器时各一条）：status 是 sent / staged / succeeded / failed / rolled_back / timed_out
pg -c "SELECT s.name, si.hostname, si.id = s.id AS main, u.status, u.reason_code, u.detail, u.from_version, u.target_version, u.created_at, u.finished_at FROM server_instance_upgrades u JOIN servers s ON s.id = u.server_id JOIN server_instances si ON si.id = u.instance_id ORDER BY u.created_at DESC LIMIT 20;"
# 发布包里有没有清单与签名（缺任何一个，后台就不给在线升级）
ls -l /opt/pandora/pdnd-dist/pdnd-manifest.json /opt/pandora/pdnd-dist/pdnd-manifest.json.sig
```

节点机上（只读）：

```bash
systemctl status pandora-native-upgrade.path --no-pager      # 应是 active (waiting)
journalctl -u pandora-native-upgrade -n 100 --no-pager        # 助手每一步的日志
journalctl -u pandora-native -n 200 --no-pager | grep -E '升级|暂存'
ls -l /var/lib/pandora-native/upgrade/ /var/lib/pandora-native-upgrade/ /usr/local/bin/pandora-native*
sudo cat /var/lib/pandora-native/upgrade/result 2>/dev/null   # 失败或回退的结局，报给面板后会删掉
```

原因码（`reason_code`）：

| 码 | 意思 | 先查什么 |
|---|---|---|
| `download_failed` | 下载失败：非 200、超时、超过 128 MiB、地址不是 https | 节点机能不能访问面板的 `/pdnd/` 下载地址；面板的 nginx 日志 |
| `sha256_mismatch` | 下载到的二进制和清单里的摘要不符 | 面板机上 `pdnd-dist` 里的二进制是不是被换过，`sha256sum` 对照清单 |
| `signature_invalid` | 签名验不过，或 key_id 不在节点内置的公钥里 | 下文「轮换」有没有做反；这一批节点的二进制是不是还不认新公钥 |
| `manifest_invalid` | 清单坏了或没有这台机器的架构 | 发布包是不是完整 |
| `serial_not_newer` | 目标版本不比节点上的新（含 dev 构建，build_serial 为 0） | 只升不降，属正常拒绝 |
| `busy` | 上一次升级还没走完 | 等它结束，或看助手日志 |
| `apply_failed` | 替换二进制、写确认标记或重启失败，已保持或装回旧版 | 助手日志里的具体原因（磁盘满、权限） |
| `confirm_timeout` | 新版 180 秒内没连上面板，已装回旧版 | 新版起来后的 `journalctl -u pandora-native`：配置读不了、证书、网络 |
| `rollback_failed` | 要装回旧版但 `.prev` 不可用或恢复失败 | **要人工处理**，见下文「手动回退」 |

后台的 `timed_out`（面板 13 分钟内没等到结局）多半是节点在升级途中失联：上节点机看助手日志（`journalctl -u pandora-native-upgrade`）与 `result`。另有两种情况结局也到不了面板，以节点上的助手日志为准：会话中途报出的结局在断线时丢了（结局文件报出就删）；助手刚把暂存件拷走、还没记下这次升级时机器重启（现有安装没动）。下发后节点马上掉线的，任务一直显示「升级中」，要等它超时（约 13 分钟）才能再点升级。

### 17.1 生成签名密钥（首次）

在维护者自己的电脑上、pdnd 目录里：

```bash
cd pdnd
go run ./release/signmanifest -gen /tmp/pdnd-signing   # 写出 /tmp/pdnd-signing.key（0600）与 .pub，打印 key_id
```

1. **【写】** 把 `.key` 的内容存进密码管理器（注明 key_id 与生成日期）。
2. **【写】** GitHub 仓库 › Settings › Environments 新建 `release-signing`：Deployment branches and tags 限定只允许 `v*` 标签；Required reviewers 勾上维护者本人（否则任何能推 `v*` 标签的人都能拿私钥签名）；加 secret `PDND_SIGNING_KEY`，值是 `.key` 文件的那一行。
3. **【写】** 把 `.pub` 放进 `pdnd/upgrade/keys/`（文件名如 `release-<key_id>.pub`），提交合入：从这一版起编出的 pdnd 才认这把钥。
4. 删掉本机的 `.key`：`rm -P /tmp/pdnd-signing.key`（Linux 用 `shred -u`）。

`release.yml` 推标签发版时，只有 `pdnd` 这个 job 进 `release-signing`：它只装 Go、不装 npm 依赖，只构建节点端与清单，把 secret 写进 0600 临时文件签名、用完即删，再用仓库里的公钥核一遍（私钥与 `pdnd/upgrade/keys` 对不上就在这里失败）；没有这个 secret 发版直接失败。构建全量包的 job 拿不到私钥：它重新构建节点端，清单必须与签过名的那份逐字节相同才把 `.sig` 放进包里。本地跑 `build-release.sh` 只出清单、不出签名，这样的包不能用于在线升级。

### 17.2 轮换签名密钥

节点只认自己二进制里编进去的公钥，所以必须**先让节点认新钥，再换私钥**，顺序反了，所有节点都会回 `signature_invalid`：

1. 按 17.1 生成新的一对，新 `.key` 存进密码管理器（先不动 GitHub 的 secret）。
2. **【写】** 新 `.pub` 与旧 `.pub` 一起放在 `pdnd/upgrade/keys/`，用**旧私钥**签一次发版，把全部节点升到这一版。
3. 确认全部节点都在这一版上（后台服务器卡片的版本；没升上的节点不认新钥）。
4. **【写】** 把 GitHub secret `PDND_SIGNING_KEY` 换成新私钥。下一次发版就用新钥签。
5. **【写】** 再下一次发版时把旧 `.pub` 从 `keys/` 删掉；旧私钥在密码管理器里标作废。

私钥疑似泄露时一样按这个顺序，只是第 2 步发的那一版之后立刻做 4、5，并在这期间不在后台发起在线升级。

### 17.3 手动回退

升级成功后 48 小时内发现新版有问题，先经通道退回：后台接口 `POST /v1/servers/revert`（请求同 `/v1/servers/upgrade`），节点自己把上一次在线升级之前的那一版装回去，一台服务器下的每台机器都退得了（运维用 prod-ops 的 `node-upgrade.sh rollback <服务器 id>`，它先走这条路，并且只回到升级前记下的那一版：`.prev` 的摘要不是那一版就不装）。节点端不支持（`no_revert_support`）、超过 48 小时或没有可退的（`nothing_to_revert`）、节点拒绝（`apply_failed`），或助手报 `rollback_failed` 时，在节点机上以 root：

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
systemctl stop pandora-native-upgrade.path pandora-native-upgrade.service   # 先停助手，免得它同时在动
sha256sum /usr/local/bin/pandora-native /usr/local/bin/pandora-native.prev  # 记下两者，确认 .prev 是想要的旧版
```

1. **【写】** 装回 `.prev`（会断开这台节点上的用户连接）：

   ```bash
   exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
   install -m 0755 -o root -g root /usr/local/bin/pandora-native.prev /usr/local/bin/pandora-native.new
   mv -f /usr/local/bin/pandora-native.new /usr/local/bin/pandora-native
   systemctl reset-failed pandora-native; systemctl restart pandora-native
   ```

   没有 `.prev`（或它也坏了）：在后台给这台服务器重新签发令牌，在节点机上重跑接入命令，装的是面板当前发布包里的版本。接入命令会先停助手、清掉进行中的升级状态（`result` 留着），助手不会再把 `.prev` 装回来盖掉它。
2. **【写】** 清掉半截的升级状态，再把助手打开：

   ```bash
   exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
   rm -f /var/lib/pandora-native-upgrade/*
   rm -f /var/lib/pandora-native/upgrade/{request,next,next.tmp,manifest.json,manifest.json.sig,applying,healthy}
   systemctl reset-failed pandora-native-upgrade.path pandora-native-upgrade.service   # 撞过触发上限的 path 单元不清掉就起不来
   systemctl start pandora-native-upgrade.path
   ```

   `result` 留着：节点连上面板后会把结局报上去再删。
3. 看 `journalctl -u pandora-native -n 50` 连上了面板，后台这台服务器的版本回到旧版。

`journalctl -u pandora-native-upgrade` 里看到 `pandora-native.prev` 执行失败、单元反复失败（被打断后续做交给 `.prev`，它坏了就续不下去），同样按上面的步骤手动回退，或重跑接入命令。

手动回退之后，同一个版本面板仍会认为「可升级」：先修好问题、出新版本再升，不要对同一版本反复点升级。

### 17.4 节点不支持在线升级

后台显示「不支持在线升级」，是节点没在 Hello 里声明 `upgrade_v1`。它要四项都满足：发布构建（不是本地编的 dev 版）、二进制里有公钥、装在 `/usr/local/bin/pandora-native`、装了 `/etc/systemd/system/pandora-native-upgrade.path`。`journalctl -u pandora-native | grep 不支持在线升级` 会打出缺的是哪一项。早于在线升级的安装少了助手单元：在后台给这台服务器重新签发令牌、在节点机上重跑接入命令，助手单元随之装上。

助手单元只由接入命令写，在线升级只换二进制：v2026.10.17 及更早装的节点，助手单元没有加固、被打断后续做也不交给 `.prev`。要换上新单元同样重跑接入命令，核对：`systemctl cat pandora-native-upgrade.service | grep pandora-native.prev` 有输出。

### 17.5 节点认的是另一把钥时怎么迁过来

适用：节点二进制里内置的公钥不是这个面板的发布包签名用的那把，而那把钥的私钥已经不在（没法按 17.2 先用旧钥签一次过渡版本）。常见于节点是从别的分支、别人的构建装的，或者轮换时没等节点升上来就换了私钥。现象：后台对这些服务器点「升级到 vX」，结局都是 `signature_invalid`，详情是 `未知的签名 key_id: <16 位十六进制>`。

办法是**在这些节点机上重跑一次接入命令**：接入命令装的是面板发布包里的节点端，里面内置的就是这个面板认的公钥，之后照常在线升级。不要为了迁就旧节点把旧公钥加进 `pdnd/upgrade/keys/`：那样持有旧私钥的人也能给这个面板的全部节点推升级包。

**怎么确认**（只读，面板机上）：

```bash
# 签名验不过的服务器：detail 里的 key_id 是发布包签名用的那把，节点不认它
pg -c "SELECT s.name, u.detail, u.from_version, u.target_version, u.created_at FROM server_instance_upgrades u JOIN servers s ON s.id = u.server_id WHERE u.reason_code = 'signature_invalid' ORDER BY u.created_at DESC LIMIT 50;"
# 发布包签名用的 key_id（应与上面 detail 里的相同；也是仓库 pdnd/upgrade/keys/release-<key_id>.pub 的文件名）
grep -o '"key_id": *"[0-9a-f]*"' /opt/pandora/pdnd-dist/pdnd-manifest.json.sig
```

节点机上没有打印内置公钥的命令：detail 里的 key_id 与发布包的相同、节点仍报「未知」，就是节点不认这把钥。

**处理**（逐台，每台的令牌不同，命令其余部分一样，机器多时可以并行）：

1. 先把面板升到想让节点装的那一版：接入命令装的是面板发布包里的节点端，不看版本新旧（只升不降只管在线升级），面板包里的比节点上的旧，重跑就会装回旧的。
2. **【写】** 后台这台服务器的详情里重新签发安装令牌（一次性、有有效期，过期了再签）。
3. **【写】** 在节点机上以 root 原样执行后台给出的接入命令。它先停升级助手、清掉进行中的升级状态，下载面板发布包里的节点端并核对摘要，用新令牌重新接入，重写单元，换上新二进制并重启 `pandora-native`（这台机器上的用户连接会断开几秒）。重新接入沿用后台原来那条服务器记录：新身份取代旧身份，名下节点、配置与流量记录都不动，节点地址与端口不变。
4. 确认：节点机上 `journalctl -u pandora-native -n 50 --no-pager` 看到连上了面板；后台这台服务器重新在线，版本与面板发布包相同；之后再点「升级」不再报 `signature_invalid`。

重跑失败按 11.4（接入装到一半）处理；令牌过期或已用过，重新签发再跑。

## 18. 节点防御告警

`pandora-worker` 每分钟跑一轮定时任务 `node:defense_alerts`，读各节点最近一次上报的防御状态与每小时的事件汇总，把需要人看的情况发到 Telegram 管理员群组（模板 `admin.defense_alert`）。没开 Telegram、没配管理员群组、或后台「安全 → 开关」里的「防御告警发 Telegram」（`notify.defense_telegram`）关着时不发，只进后台告警中心；条件仍在的话恢复后下一轮照发。

四类告警：

| 类别 | 什么时候发 | 去重键 |
| --- | --- | --- |
| 断路器触发 | 节点累计拦下了规则包（规则会命中太多近 7 天认证成功的来源，整包拒收） | `breaker:<UTC 日>`（多台节点合并成一条） |
| 节点拒收了规则包 | 验签、格式或条数不对（断路器拦下的不在内） | `rejected:<UTC 日>`（合并） |
| 防御层已熄火 | 节点防御层累计 panic 过多后整层熄火，停止一切防御动作 | `tripped:<UTC 日>`（合并） |
| 来源事件激增 | 上一整点小时的事件数 ≥ 1000 且 ≥ 前 24 小时每小时平均的 10 倍（平均至少按 20 算，前面至少 6 个有数据的小时） | `surge:<小时>` |

前三类按 UTC 日合并：一天里不论多少台节点命中，只有一条告警（正文列名字与次数、持续刷新），Telegram 只发第一次；已确认的当天不会重开，次日重新计。上报超过 15 分钟没更新的节点视为失联，它最后一次的状态不再触发前三条（失联看第 3 章）。

### 怎么确认

```bash
# 最近排出去的防御告警（queued / sent / failed）；正文在加密的 payload 里，这里只看时间与状态
pg -c "SELECT id, status, created_at FROM notification_deliveries WHERE template_code = 'admin.defense_alert' ORDER BY id DESC LIMIT 20;"
# 评估任务有没有在跑、发了多少条
sudo grep -h 'defense alerts' /var/log/pandora/worker.log | tail -n 20
# 各节点最近一次上报的规则状态：拒收 / 断路器 / 熄火 / 规则包版本
pg -c "SELECT s.name, d.reported_at, d.mode, d.tripped, d.panics, d.rules_seq, d.rules_rejected, d.breaker_trips FROM node_defense_status d JOIN servers s ON s.id = d.server_id ORDER BY s.name;"
```

### 18.1 断路器触发

**是什么。** 面板编译出的规则包会命中超过阈值（缺省 0.5%）的近 7 天认证成功来源时，节点整包拒收并继续用上一份规则。这是为了防止面板被攻破后一键封光全部用户（DESIGN I4）。

**处理。** 后台「节点防御 › 拦截规则」先把刚改过的策略切回「仅观察」，或撤销新加的规则；再查是哪一条范围过宽（总览里「本会丢」的来源排行最能说明问题）。策略切回后等一分钟（`node:defense_publish` 每分钟跑），节点收到新包后断路器计数不再增长。不要靠关节点上的开关绕过。

### 18.2 节点拒收了规则包

**是什么。** 节点解不开或验不过规则包：验签失败（签名密钥换过、节点钉住的公钥不是这一把）、格式不认识（节点版本太旧，例如旧节点不认识灰名单的 `Grey` 操作）、条数超限。

**处理。**

```bash
# 节点侧的原因
sudo journalctl -u pandora-native | grep -i '规则包\|rules' | tail -n 30
```

- 版本太旧：后台给这台服务器签发令牌，在节点机上重跑接入命令升级节点（顺序见第 11 章），再按需要打开灰名单策略。
- 签名密钥换过：节点在第一次收到规则时会钉住公钥，换了要重新接入。

### 18.3 防御层已熄火

**是什么。** 节点防御层累计 panic 超过阈值后整层熄火：连接照常放行（不影响用户），但这台机器等于没有防御。

**处理。** 到节点日志里找 panic 的堆栈（`journalctl -u pandora-native | grep -A20 panic`），升级到修复版本后重启节点（`systemctl restart pandora-native`）。重启后熄灭状态清零。

### 18.4 来源事件激增

**是什么。** 上一小时收到的防御事件远高于平时（见上表阈值），通常是大范围扫描或攻击。

**处理。** 到「节点防御 › 总览」看场景与来源分布：集中在少数来源的会被画像与规则自动处置；大范围扫描把对应级别（L2 / L3）的开关调到「强制执行」。确认真实用户没被影响（看「认证成功的来源」与误判回放页），必要时把级别切回「仅观察」。

### 18.5 回滚到仅观察或关闭

出问题时的顺序，每一步只做一步、观察一轮再做下一步：

1. 「节点防御 › 开关设置」把各级处置调到「仅观察」（面板侧与节点侧取较小者，节点本地设了关闭时面板调不上来）。
2. 还不行：「拦截规则」把国内机房策略与外部情报灰名单都切到「关闭」，等一分钟让新规则包下发（日志里 `defense rules published` 的 seq 会加一）。
3. 还要更彻底：在节点机上把 `/etc/pandora-native/defense.json`（与节点配置文件同目录；文件不存在时就是缺省，要新建）的总开关改成 `off` 后重启节点；这只影响这一台。
4. 内核层防御（装了的话）出问题：在节点机上执行安装脚本的 `--uninstall-kernel-defense`（见第 11 章），拆掉 nft 表与助手单元。

## 19. 登录被人机验证挡住 / 在 Cloudflare 上开托管质询

两层互相独立的人机验证，别混：

- **面板自带的人机验证**（后台「用户 › 注册与邀请」的注册防护里选服务商：reCAPTCHA v2 / v3 或 Cloudflare Turnstile）：注册、找回密码、邮件链接登录、**口令登录（用户端与后台）** 在提交时校验令牌。没开（服务商留空）时全部直接通过。
- **Cloudflare 边缘的托管质询**（Managed Challenge，浏览器先看到一张「安全验证」页）：在请求到达面板之前拦自动化流量，面板里没有对应配置，只能在 Cloudflare 上开。

### 19.1 管理员被自带的人机验证挡在后台登录页外

**怎么确认。** 后台登录页报「人机验证未通过」「人机验证服务暂时连不上」或「人机验证加载失败」，而口令确定是对的。口令错是另一句话（「邮箱或密码不正确」），出现在密码框下面；人机验证的提示出现在验证部件下面。

```bash
# 服务端校验失败的原因（只记服务商与主机名，不记令牌和密钥）
sudo grep '人机验证' /var/log/pandora/serve.log | tail -n 20
```

**常见原因。**

- 站点主域名与服务商后台登记的域名不一致：日志里「人机验证令牌来源不符」带着服务商回的主机名，对照「系统设置」里的主域名（改过主域名后旧域名在宽限期内也认）。
- site key / secret 填错，或 secret 被清掉：日志「人机验证密钥不可用」。
- 服务器连不上服务商（`www.google.com`、`challenges.cloudflare.com`）：日志「人机验证请求失败」。
- 浏览器访问不了服务商的脚本（国内网络常见的是 Google）：登录页部件加载失败，换 Turnstile 或让用户走能访问的网络。

**处理。** **【写】** 管理员进不去后台时，在面板机上关掉人机验证（注册、找回、登录一起关；站点密钥和 secret 保留）：

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
pandora-as-service admin disable-captcha   # 包装写法见「约定」
```

命令写一条设置审计，立即对新开的页面生效（本进程 CSP 缓存在保存后立刻失效；若命令是从别的进程跑的，最多 30 秒）。登录后到「用户 › 注册与邀请」的注册防护修好站点密钥或域名，再把服务商选回去。**不要**为此去改库里的设置表。

**什么时候升级处理。** 关掉之后后台仍登不上：这不是人机验证的问题，回到第 2 章（管理员进不来）。

### 19.2 在 Cloudflare 上开托管质询

**前提。** 域名走 Cloudflare 代理（橙云）。不走 Cloudflare 的站点不要做这一章：第 2 步会让面板信任 `CF-Connecting-IP`，不在 CF 后面时任何客户端都能自己挑来源地址。

**1. 先让面板看到真实来源地址。** 在面板机上：

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
sudo /opt/pandora/deploy/update-cloudflare-realip.sh
sudo nginx -t && sudo systemctl reload nginx
```

脚本把 Cloudflare 的回源网段写进 `/etc/pandora/cloudflare-realip.conf`（`set_real_ip_from` + `real_ip_header CF-Connecting-IP`），`nginx-pandora.conf` 用 `include` 引它。没跑过这一步时该文件不含任何指令，按 IP 的限速、登录失败暂停和节点防御都会把所有人算成 Cloudflare 的回源地址。Cloudflare 的网段偶尔变，隔几个月重跑一次（同样要 `nginx -t` 再 reload）。验证：从外网登录一次，在 `serve.log` 里看登录请求的来源地址是你自己的公网地址、不是 Cloudflare 网段。

**2. 建规则（Cloudflare 控制台 › Security › WAF › Custom rules）。** 动作选 Managed Challenge，只对**交互路径**开：

| 路径 | 动作 | 原因 |
|---|---|---|
| 后台前缀下的页面（`/<后台前缀>/`，不含它下面的 `/v1/…` 接口） | Managed Challenge | 只有人在浏览器里打开登录页，质询通过后接口请求带着 `cf_clearance` 继续 |
| 用户端登录与注册页（`/`） | Managed Challenge 或不开 | 页面本身是静态入口；开了会多一次质询，和自带的人机验证叠加时体验较重，二选一即可 |
| **订阅拉取路径** `/<前缀>/<令牌>` | **不质询**（Skip 或不匹配） | 见下面的注意 |
| 节点接入 gRPC 端口 | 不经 Cloudflare | 节点直连面板，不受影响，别把它放到橙云后面 |

**注意（订阅路径）。** 订阅链接是给 Clash、sing-box、Surge 等客户端程序拉的，程序解不了质询页，被质询就等于所有用户更新订阅失败。订阅链接形如 `https://<域名>/<前缀>/<令牌>`，前缀写在每条链接里（从「订阅域名」页或任意一条真实链接里取）；规则里用「路径以 `/<前缀>/` 开头 → Skip」放行，并把它排在质询规则**之前**。同理，`/v1/sub-probe` 探测接口也要放行。

**3. 验证（上线前必须做）。**

1. 用浏览器无痕窗口打开登录页：先出现 Cloudflare 的「安全验证」，通过后正常进登录页。
2. 用命令行请求一条真实订阅链接，必须直接拿到订阅内容（不是 HTML 质询页）：`curl -sS -o /dev/null -w '%{http_code} %{content_type}\n' '<订阅链接>'`。
3. 面板和用户端收到「无错误信封的 403 / 429」（Cloudflare 或 nginx 的 HTML 页）会弹「请求被安全验证拦截」，给出刷新页面、退出登录、稍后再说三条路；演练时能看到这个弹窗，说明拦截被正确识别。

**回滚。** 在 Cloudflare 上停用或删除那条自定义规则即可，面板无需改动；第 1 步的真实来源地址配置留着没有副作用（仍在 Cloudflare 后面时）。若域名从此不再走 Cloudflare，把 `/etc/pandora/cloudflare-realip.conf` 清成只含注释再 reload nginx，否则会信任客户端自带的 `CF-Connecting-IP`。

**已知限制。** 质询通过后，被拦下的那次操作不会自动重放，用户要刷新页面后自己再点一次。

## 20. IP 归属地库（钉住的版本、回滚、日期）

后台画像和访问明细里的归属地来自四份离线库，路径在 `config.yaml` 的 `geoip.*`（缺省都在 `/opt/pandora/geoip/`）：ip2region 的 IPv4 与 IPv6 xdb、DB-IP Lite 的城市库与 ASN 库（`dbip-city-lite.mmdb`、`dbip-asn-lite.mmdb`，外部兜底：IPv6、海外 IPv4 的国家、省、城市、运营商）、纯真 `qqwry.dat`（归属单位，手工放）。只用于展示，**不参与任何封禁判定**。库文件缺哪份，哪份对应的字段就留空，面板照常启动。

**都是钉住的版本，不追上游的最新**：

- ip2region 两份随发布包走：`build-release.sh` 按钉住的提交下载、核 SHA-256，与程序里的 ip2region 读取库是同一个提交；`install.sh` 装上包里的这两份（装着的哪怕更新，也换回包里的）。`upgrade.sh` 不碰 geoip，包里的 xdb 变了它会拒绝、提示走 install（第 21 章）。
- DB-IP 两份由 `pandora-geoip.timer`（每天 04:20 起、随机延迟最多 1 小时；首装或开机启用后 10–70 分钟内先跑一次）跑 `deploy/update-geoip.sh` 装：脚本里钉着月份和两个 `.mmdb.gz` 的 SHA-256。已是钉住的版本（库目录里 `.dbip-city.sha256`、`.dbip-asn.sha256` 记的摘要相同）就跳过、不联网；否则下到临时目录，摘要相同才原子替换（旧文件留作 `*.prev`）。发布包换了钉住的版本，`install.sh` 或 `upgrade.sh` 换上新脚本后一天内装上。
- 下载到的文件摘要与钉的不一致：不装、保留旧库、本单元记为 failed、原因写进库目录的 `.dbip-mismatch`，巡检读它报「IP 库：…」（上面「巡检告警索引」），两份都装成钉的版本后删掉。这说明下载源给的不是钉住的那份文件，要人看。
- 下载失败（网络，或 DB-IP 已经下架了这个月份）：保留旧库、本单元记为 failed、不告警，第二天再试。**DB-IP 的下载站只留最近两个月**，钉住的月份过了两个月就下不到：已经装上的机器照常用旧库，新装的机器没有 DB-IP 两份库（相应字段留空），要等升级到钉了新月份的版本。

面板进程每 5 分钟看一次这些库文件（大小或修改时间变了就换新并清缓存），**不用重启服务**。新文件打不开会保留旧库并记 Warn。

**手工跑 / 查看**

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
sudo /opt/pandora/deploy/update-geoip.sh          # 立刻装一次钉住的 DB-IP（多跑无害，已是钉住的版本会跳过）
systemctl list-timers pandora-geoip.timer         # 下次什么时候跑
journalctl -u pandora-geoip.service -n 50 --no-pager
grep -E '^DBIP_(MONTH|CITY_SHA256|ASN_SHA256)=' /opt/pandora/deploy/update-geoip.sh   # 这一版钉的是什么
```

**库日期**：后台「仪表盘 › 系统状态 › IP 归属地库」一行列出每份库的库日期，任一份（纯真除外）超过 90 天就告警。库只随发版更新，所以这条告警的意思是「这一版钉的库旧了」：处理是出新版本时换钉（见下），不是在面板机上手工下载。

**换钉（开发侧，出新版本前做）**：

- DB-IP：到 `https://download.db-ip.com/free/` 取当月的 `dbip-city-lite-<年-月>.mmdb.gz` 与 `dbip-asn-lite-<年-月>.mmdb.gz`，`sha256sum` 两个文件，把月份与两个摘要一起改进 `panel/deploy/update-geoip.sh` 的 `DBIP_MONTH`、`DBIP_CITY_SHA256`、`DBIP_ASN_SHA256`。至少每两个月换一次，否则新装的机器下不到。
- ip2region：提交号与摘要在 `panel/deploy/build-release.sh` 的 `GEOIP_V4_*`、`GEOIP_V6_*`，与 `panel/go.mod` 里 ip2region 读取库的伪版本同一个提交，三处一起改（deps-upgrade skill）。

**回滚**：把 `*.prev` 改回去，面板 5 分钟内自动换回，例如 `mv /opt/pandora/geoip/dbip-city-lite.mmdb.prev /opt/pandora/geoip/dbip-city-lite.mmdb`。DB-IP 回滚后脚本仍按记号认为装的是钉住的版本、不会再换回去，直到发布包换了钉；要重新装钉住的版本，删掉对应的 `.dbip-city.sha256` 或 `.dbip-asn.sha256` 再跑一次脚本。ip2region 回滚到上一版要走 install 回到上一版（第 21 章）。

**`pandora-geoip.service` 记为 failed**（`systemctl list-units --failed` 或巡检里看到）：先 `journalctl -u pandora-geoip.service -n 50 --no-pager` 看是哪一种。

- 「下载失败」且 `curl` 报 404：钉的月份已被 DB-IP 下架（只留最近两个月）。已装着的库照常用，不影响面板；**不要在面板机上手工下载别的月份**（摘要对不上，脚本也不会装）。处理是出一个换了钉的新版本，升级后一天内自动装上。新装的机器在这之前没有 DB-IP 两份库，相应字段留空。
- 「下载失败」是网络原因：第二天自动重试；连续几天都失败再查出网。
- 「SHA-256 与钉的不一致」：下载源给的不是钉住的那份文件（被替换或被劫持），会同时推告警。不装、旧库照用；开发侧核实上游文件后再决定换不换钉。

**署名与授权**：DB-IP Lite 是 CC BY 4.0，要求署名：「IP Geolocation by DB-IP」，链到 `https://db-ip.com`。署名放在管理后台用到 IP 归属的地方（后台界面批次做）、本文档与仓库 README；用户端不放（用户 11-30 定）。ip2region 是 Apache-2.0；纯真库按它自己的条款手工放。

**分流条件用到的两份数据**（路由规则的「国家/地区」「域名分类」，由面板展开成规则集下发给节点，节点不带库）：

- 国家/地区（geoip）：用上面那份 DB-IP 城市库按国家导出网段（`panel/internal/pkg/geoip/countries.go`，serve 进程在后台算，整库遍历约十秒，只算规则里用到的国家；库换了自动重算）。没有城市库时用了这个条件的节点不下发并在后台写原因，库放上后几分钟内（serve 每 5 分钟看一次库文件）自动接上、重算下发，不用重启；还在算时用了这个条件的节点暂缓下发新配置（照旧跑现有配置，同一台服务器上别的节点照常下发；后台节点列表显示「暂缓下发」）。`private` 是固定的内网与保留网段，不读库。授权同上（CC BY 4.0）。
- 域名分类（geosite）：v2fly 社区域名表 `dlc.dat`（`https://github.com/v2fly/domain-list-community`，MIT 许可），worker 只在有启用的路由规则用到域名分类时才从 GitHub Releases 下载（每 10 分钟看一次，有数据后每 6 小时比一次发布处的 `.sha256sum`，没变不下载），核校验和、完整解析、分类数不少于 500、条目缩水不超过三成才替换；存在库里 `ip_intel_datasets`（source = `geosite`，gzip 原文，留生效版与上一版），状态在 `ip_intel_status`。后台开关「暂停下载域名分类数据」（`node.geosite_fetch`，迁移 00206 种为开启）关掉后不出网，已下载的照用。发布处的校验和只证明下载完整，不证明来源可信：信任边界是 GitHub 上的 v2fly 仓库。还没下载到时，用了域名分类的节点暂缓下发新配置（照旧跑现有配置，同一台服务器上别的节点照常下发）；后台节点列表把它显示成「暂缓下发」，并带上次下载失败的原因（`ip_intel_status.last_error`，跳转地址的查询串已去掉）。拼错的分类名在有数据后保存规则时回 422。
- 单个规则集展开后上限 3 MiB（节点端同值，一条消息一份，通道单帧 4 MiB），超了的条件让节点跳过并写原因，换更窄的分类或国家。

### 批 3：node_retired_runtime 与诊断摘要

`node_retired_runtime` 是退役节点残留运行状态/原因/时间的只读报警。确认：`SELECT id, serving_status, runtime_status, runtime_reason, runtime_state_at FROM nodes WHERE id = '<节点 id>';`。不要手改业务数据，先核对最近退役及心跳路径、已部署版本和 00144；按正式修复流程处理，下一轮巡检为 0 才恢复。

系统状态卡的「诊断摘要」只供管理员，支持重新采样及复制聚合值。HTTP 分位是进程累计桶估计，不是某个用户请求耗时；数据库连接是 serve 连接池，不是全机连接。未知/未采集不等于正常。复制内容不含地址、密钥、用户和任务正文。worker 耗时/调度延迟、节点同步/上报延迟等未有准确来源的项会明确显示未采集。

批 3 worker 深度诊断以在线进程为界：任务耗时自本次启动累计，10 秒刷 Redis、45 秒过期，覆盖不足标未知，不可当全为 0。调度器的「最久逾期」来自心跳里下一次计划时间，不是任务排队等待。节点名单延迟从面板出队到当前版本成功回执，配置/名单计算代次不等于已应用；流量最后接收时间不是端到端上报延迟。旧 worker 没有快照时显示未覆盖，升级前不能据此判它没有执行任务。

## 21. 用 install.sh 升级与回到上一版

平时升级、回滚用 prod-ops 的 `deploy.sh upgrade` / `rollback`（`upgrade.sh`：快照、观察窗口、不健康自动回滚）。下面两种情况 `upgrade.sh` 会拒绝、什么都不改，要走 install：

- **新版改了只有 `install.sh` 才装的东西**（systemd 单元、nginx 模板与渲染器、PostgreSQL 调参、logrotate、geoip、安装器本身），或者面板机上的安装记录 `/opt/pandora/install.sha256` 不能用：没有（P4 之前的安装），或者是一行 `incomplete`，即「安装中」（上一次 `install.sh` 中途失败、HTTPS 边缘没配好、用 install 回到了 P4 之前的版本）。现有的面板机下一次升级都属于这种。
- **安装记录是「安装中」时，`upgrade.sh rollback` 对所有快照都拒绝**：单元、nginx、geoip 是哪一版说不准，只换回程序可能对不上。要回到哪一版就 install 哪一版。
- **用 `install.sh` 升上来之后要回到上一版**：`upgrade.sh rollback` 对这次 `install.sh` 之前留的快照一律拒绝（只换回程序会和新的单元、nginx 对不上）。

### 为什么要先退迁移

上一版程序遇到库里有它不认识的更高号迁移时，goose **不报错**：`migrate up` 什么都不做（它只核对低于库里最高号却没执行的迁移），旧程序就会跑在新表结构上；旧程序的 `migrate down` 又找不到库里最高的那个迁移，报 `version not found`。所以要回到上一版，必须**在换程序之前，用现在装着的程序**把迁移退到上一版的最高号。`upgrade.sh install` 按这个顺序做。

### 怎么做

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
bash .agents/skills/prod-ops/deploy.sh status                     # 有没有安装记录、每个快照能不能 rollback
bash .agents/skills/prod-ops/deploy.sh install v2026.12.1          # 装改了单元的新版（只往上迁移）
PANDORA_UPGRADE_CONFIRM_DOWN=1 bash .agents/skills/prod-ops/deploy.sh install v2026.11.30   # 回到上一版，要退迁移
```

80/443 归别的反向代理的面板机：第一次 install 带上 `PANDORA_SKIP_NGINX=1`（下面这条），之后记在 `deploy.env` 里，不用再带；见下面「80/443 交给外部反向代理」。

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
PANDORA_SKIP_NGINX=1 bash .agents/skills/prod-ops/deploy.sh install <版本>   # 【写】第一次定 80/443 归谁，先问用户
```

面板机上直接跑是 `bash /var/lib/pandora-upgrade/tool/upgrade.sh install <版本>`（`deploy.sh` 传上去的那份）。顺序：

1. 下载这一版发布包（`get.sh` 只下载）并按 SHA256SUMS 核对。
2. 迁移线：库里号不大于这一版最高号的已执行迁移，这一版程序都要认识，否则拒绝（不是同一条代码线，交用户定）。
2a. 回滚包：下载并核对现在装着的那一版的发布包，程序要与装着的逐字节相同；拿不到或对不上就拒绝，什么都不改（装上了出事回不去）。
3. 库比这一版新：没有 `PANDORA_UPGRADE_CONFIRM_DOWN=1` 就拒绝，什么都不改。**【写】要退迁移先问用户**：退迁移会丢掉这些迁移加的列和表里的数据。
4. 本地加密备份（装着的 `backup-postgres.sh --local-only`，不传异地），失败就停。
5. 要退迁移时：停服务，用现在装着的程序逐个 `migrate down` 到这一版的最高号。中途失败服务停着、程序没换，修好后重跑 install，或从刚做的备份恢复（第 9 章）；想回到原来的版本，就 install 原来的版本（迁移只会往上走，不用确认）。
6. 先把安装记录换成「安装中」，再用 `PANDORA_ASSUME_YES=1` 跑这一版发布包里的 `install.sh`（按升级处理：停服、它自己的升级前转储、换程序与单元、`migrate up`、收权限、起服务、健康检查、HTTPS 边缘、写安装记录）。

7. 90 秒内两个 readyz 200 → 两次稳定检查（约 30 秒）→ 交给后台严重故障检测（第 10 章），口径与 `upgrade` 相同。

**出事自动装回上一版**（2026-12-08 起）：`install.sh` 失败、装完 90 秒内不健康或稳定检查里不健康，`upgrade.sh` 停服，库比上一版新就用现在装着的程序 `migrate down --to <上一版最高号>`（不要确认：新版刚上线几分钟，刚做过备份），再跑上一版自己的 `install.sh`、等就绪、观察，退出码 2。退迁移被 Down 守卫拦住（第 22 章）时不留着停服：用现在装着的程序重新 `migrate up`、收权限、起服务，退出码 3，交运维按第 22 章处理。守护期里不健康：迁移没变就同样自动装回上一版；要退迁移的不自动退（会丢守护期里写进新列、新表的数据），退出码 3。上一版的 `install.sh` 也失败时停下（退出码 1），按它的提示处理（第 10 章迁移失败、第 1 章服务起不来）。

**回到旧版只用 `upgrade.sh install`**（agent 用 `deploy.sh install`），不要直接跑旧发布包的 `install.sh` 或 `get.sh`：它们不会先用现在的程序退迁移（旧程序跑在新表结构上，见上），P4 之前的版本也不碰安装记录，记录会停在新版，下一次 `upgrade.sh` 就会漏掉单元、nginx、geoip 的变化。

装完 `deploy.sh status` 显示什么：

- **装的是 P4 及以后的版本**：应显示「安装记录：有」。显示「安装中」多半是 HTTPS 边缘没配好（`install.sh` 输出里有「没写安装记录」），按第 4 章修好后再跑一次 install，之后才能用 `deploy.sh upgrade`。
- **回到了 P4 之前的版本**：那一版的 `install.sh` 不写安装记录，显示「安装中（上一次 install 没完成，或回到了没有安装记录的旧版）」是正常的。下一次升级仍要走 install，`deploy.sh upgrade` 和 `rollback` 都会拒绝。

### 80/443 交给外部反向代理（`PANDORA_SKIP_NGINX`）

面板机的 80/443 归别的反向代理（不是 `install.sh` 装的那套 nginx）时设 `PANDORA_SKIP_NGINX=1`：`install.sh` 不装 nginx 系统包、不渲染 nginx 配置、不跑 `edge-tls.sh`（不签证书），防火墙（ufw / firewalld）只放行 9443、9444，不动 80/443 的规则，照写安装记录。要 `install.sh` 装上并配置 nginx 就设 `PANDORA_SKIP_NGINX=0`。PostgreSQL 18、Redis 与面板的服务照旧独占这台机器。

- **记在 `deploy.env`**：带过一次（直接跑 `install.sh`、`upgrade.sh install` 或 `deploy.sh install` 都行），`install.sh` 就把它写进 `/etc/pandora/deploy.env`（同 `PANDORA_SYSTEMD_HARDENING`），以后不带也照办；带了就以带的为准并改记。只认 `1`、`0`，别的值在动手之前拒绝。
- **忘了也不会装上 nginx**：主机上没有 `nginx` 命令、环境变量与 `deploy.env` 都没定时，`upgrade.sh install`（`deploy.sh install`）在下载、备份、停服之前拒绝，提示设 1 或 0。不拦的话 `install.sh` 会 `apt-get install nginx`：80/443 被占，postinst 起不来，留下半配好的包和失败的 `nginx.service`，缺省站点还可能占上 `[::]:80`。直接跑 `install.sh` 不拦：新机器首装时装上 nginx 是正常路径。
- **不会 install 回不认这个开关的版本**：`upgrade.sh install` 把定了的值作为环境变量交给目标版本的 `install.sh`，但 `pandora_install_packages` 还不看 `PANDORA_SKIP_NGINX` 的版本（v2026.10.21～10.23 等，那时它只管证书）照样 `apt-get install nginx`、防火墙开 80/443。所以定了 1 时，目标版本的 `install-lib.sh` 里没有 `pandora_load_skip_nginx_switch`，`upgrade.sh install` 在下载核对之后、备份之前拒绝，什么都不改；要回到那样的版本，先交用户定 80/443 怎么办。
- **原来由面板的 nginx 接 80/443、改设 1 的机器**：`install.sh` 不再碰 nginx，旧的东西留在原处——`/etc/nginx` 里的 pandora 站点照旧占着 80/443，`pandora-tls-renew.timer` 照旧续那张证书、续完重载 nginx。外部反向代理接手之前要手工下线它们：禁用 pandora 站点并重载 nginx、`systemctl disable --now pandora-tls-renew.timer`（不再用面板的 nginx 就停掉 nginx 本身）。都是 **【写】先问用户**，并且先确认外部反向代理已经能接住流量，不然面板会在中间断开。

外部反向代理要做的事（`install.sh` 装的那套由 `nginx-pandora.conf` 与 `render-nginx.sh` 做，换成别的反向代理就要它来做，缺一样就少一道防线）：

1. **转发与后台前缀隔离**：用户端（`/` 下全部）转到 `127.0.0.1:9000`；后台只在 `/<后台前缀>/` 下（`deploy.env` 的 `PANDORA_ADMIN_PATH`，`admin-url.sh` 打出完整地址）转到 `127.0.0.1:9001`，转发前去掉前缀（`/<前缀>/v1/…` 到面板是 `/v1/…`），响应 `Set-Cookie` 的 `Path=/v1/auth` 改回 `/<前缀>/v1/auth`（nginx 的 `proxy_cookie_path`），不带斜杠的 `/<前缀>` 301 到 `/<前缀>/`，后台响应加 `X-Frame-Options: DENY`、`Referrer-Policy: no-referrer`。前缀以外的路径一律不进 9001。
2. **来源地址**：面板只信 `X-Real-IP`（`panel/internal/app/serve.go`），反向代理必须用它看到的客户端地址覆写这个头，不能透传客户端自填的，否则按 IP 的限流与审计都会错、还能被伪造。前面还有 Cloudflare 时，只对 Cloudflare 的网段采信 `CF-Connecting-IP`：模板 include 的 `/etc/pandora/cloudflare-realip.conf` 由 `update-cloudflare-realip.sh` 按官方网段生成，写的是 nginx 语法，别的反向代理要自己维护同一份信任表；不在 Cloudflare 后面就一个都不信。
3. **限速**（都按客户端地址，超限回 429，与面板的 `rate_limited` 同码）：`limit_req_zone` 五个——`pandora_auth` 12r/m（用户端 `/v1/auth/`，burst 8）、`pandora_api` 240r/m（用户端其余路径，`/v1/events`、`/` burst 60，`/v1/webhooks/` burst 120，工单图片上传 burst 20）、`pandora_adm_auth` 12r/m（`/<前缀>/v1/auth/login`，burst 5）、`pandora_adm` 300r/m（后台其余，burst 60，后台工单图片上传 burst 20）、`pandora_refresh` 60r/m（两边的 `/v1/auth/refresh`，burst 20）；`limit_conn_zone` 一个——`pandora_conn`，每地址 64 条。后台构建产物 `/<前缀>/assets/` 不限速（冷启动约 90 个请求），只放 GET / HEAD。
4. **80 端口**：Host 不是面板域名的请求直接断开（nginx 的 `return 444`）；面板域名除 `/.well-known/acme-challenge/` 外 308 跳到 https（308 保留方法与请求体）。
5. **边缘挡住 `/readyz`、`/healthz`**（回 403）：它们只给本机巡检用，从 `127.0.0.1:9000` / `9001` 直接查。
6. **JSON 错误页**：反向代理自己产生的 413、429、502、504，在 API 路径（`/v1/…`、`/<前缀>/v1/…`）上回与面板同形的信封 `{"error":{"code":…,"message":…,"request_id":…}}`（`payload_too_large`、`rate_limited`、`service_unavailable`、`timeout`；`Content-Type: application/json`、`Cache-Control: no-store`、`X-Content-Type-Options: nosniff`），前端按 `error.code` 处理；面板自己回的错误原样透传，不拦截。
7. **请求体与长连接**：请求体缺省上限 2m，两边的工单图片上传路径 12m（只放 POST）；SSE（`/v1/events`、`/<前缀>/v1/events`）关缓冲、读写超时 1 小时。
8. **访问日志不记请求路径**：订阅地址与支付回调的参数带凭据或签名，后台前缀也不能落进日志（模板的 `log_format pandora_safe` 只记方法、状态码、Host、耗时等）。
9. **证书自己管**：`edge-tls.sh` 与 `pandora-tls-renew.timer` 不签、不续这台的证书，续期和续期失败的提醒要反向代理那边自己做。面板这边：`healthcheck.sh` 只查 `install.sh` 装的那套 nginx 的证书与续期结论（没有 `/etc/nginx/conf.d/pandora.conf` 就不查），不会报外部反向代理续期失败；后台系统状态的「域名与证书」仍从外面连各面板域名的 443，看剩余天数（不到 14 天或握手失败进告警中心），这是唯一一道兜底，提醒来时离到期已不到两周，不能代替反向代理自己的续期监控。节点不经反向代理：9443、9444 由 `pandora-serve` 直接对外。
10. **订阅域名**（`deploy.env` 的 `PANDORA_SUB_DOMAINS` 里的每一个，分销专用组的域名也在内）：80 只给 `/.well-known/acme-challenge/`，其余 308 到 https；443 只放行下面几条，其余一律 404。不带后台前缀、不进 9001，用户端页面、登录与别的 `/v1` 都不放（探测页、票据只走面板主域名）。放行的都转到 `127.0.0.1:9000`，照第 2 条覆写 `X-Real-IP`，按地址限速 `pandora_api`（240r/m，超限回 429）、每地址 64 条连接，不带 JSON 错误页。下面每行是 nginx 的 location 写法（`=` 精确匹配，`~` 正则），只放 GET 的同时放 HEAD；与 `render-nginx.sh` 的订阅域名块逐条对应，改了模板不改这里 `render-nginx_test.sh` 判红。新加订阅域名或换反向代理后，照第 14 章「怎么确认」每条打一遍。
    - `= /v1/sub-probe`：只放 GET、HEAD，正文上限 16k，burst 60；用户端探测，回 204。
    - `~ ^/[0-9a-f]{12}/[A-Za-z0-9_-]{16,}(\.[a-z]{2,4})?$`：只放 GET、HEAD，正文上限 16k，burst 60；订阅拉取（浏览器打开是导入页），读超时 30 秒。
    - `~ ^/[0-9a-f]{12}/[A-Za-z0-9_-]{16,}(\.[a-z]{2,4})?/dns-query$`：只放 GET、HEAD、POST，正文上限 16k，burst 60；私有 DoH，订阅里的伪装域名靠它解析。
    - `~ ^/[0-9a-f]{12}/[A-Za-z0-9_-]{16,}(\.[a-z]{2,4})?/e$`：只放 POST，正文上限 128，burst 20；导入页点击上报（正文 128 字节以内）。
    - `= /redeem`：只放 GET、HEAD，正文上限 16k，burst 20；分销礼品卡兑换页。
    - `~ ^/v1/redeem(/preview|/holder|/holder/rotate)?$`：只放 POST，正文上限 4k，burst 20；兑换页的四个接口 `/v1/redeem`、`/preview`、`/holder`、`/holder/rotate`（更严的按 IP 与网段限频在面板里）。

**网络**：`pandora-serve` 缺省只绑 `127.0.0.1:9000` / `127.0.0.1:9001`（production 下配置校验也要求绑回环，`panel/internal/pkg/config/validate.go`：面板只信 `X-Real-IP`，绑到别的地址谁都能伪造来源）。跑在容器里、接在 bridge 网络上的反向代理连不到主机的回环，要用 host 网络或同等办法，让它从本机回环连到面板；不要为此把面板改绑到非回环地址。

### 旧装法的面板机第一次 install：手动回滚

适用于没有安装记录、装的是别的构建线（不是我们发过的 Release，`upgrade.sh install <旧版本>` 下载不到）的面板机第一次用 `deploy.sh install` 升上来。回不到旧版时 `upgrade.sh` 帮不上忙（下载不到回滚包，要带 `PANDORA_UPGRADE_NO_ROLLBACK=1` 才肯装），只能照下面手动回；这次照样观察、守护，但出事不自动回滚。命令都在运维项目的 orb 里跑（先 `connect.sh`，见 prod-ops skill），ssh 到主机别名 prod 之后的是面板机上的 root 操作。每个代码块第一行是防误执行头：只把要跑的那一条（或那一整段远端脚本）单独拿出来、换掉 `<…>` 再跑；凡是改东西的都是 **【写】先问用户**。

**升级前（同一次维护窗口里）**

先在临时库里用同一份发布包演练一遍（`rehearse.sh`，见 prod-ops skill）：`migrate down --to` 升级前的号走得通、各迁移多久、升级后「流量上报留档」生效的天数装得下库里所有干净的上报（没有会被第一次清理删掉的）。演练要求退回后的关键表与 settings 与升级前完全相同，所以种设置的迁移（如 00211 种留档 31）的 Down 必须删掉自己种的那一行（00211 按 value = 31、updated_by 为空删），否则演练判红。然后只读记下回滚要用的东西：

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
# 库里迁移最高号，记作 OLD_TOP：install 之后回滚要退到它
ssh prod "PGOPTIONS='-c default_transaction_read_only=on -c statement_timeout=10s' /opt/pandora/deploy/psql.sh -X -qtA \
  -c 'SELECT max(version_id) FROM goose_db_version WHERE is_applied'"
# 旧部署脚本里有没有回滚收权限要用的两样（下面 (d) 用快照里的这两份）
ssh prod 'ls -l /opt/pandora/deploy/bootstrap.sh /opt/pandora/deploy/configure-app-role.sql && grep -c grants /opt/pandora/deploy/bootstrap.sh'
```

**【写】挪走旧的明文整库备份（先问用户）**：旧装法在备份目录顶层留下的明文转储 `pre-upgrade-*.dump`（`check.sh` 报「旧版留下的明文升级前转储 N 份」），`install.sh` 写完新的加密升级前备份后会把它们删掉。要留着就在升级前挪到旁边单独的目录 `/var/backups/pandora-legacy-plain/`（root 0700；不在备份目录里，`install.sh` 与定时备份的留存都不碰它）。只挪不删，加密备份的代码与目录不动。先只读列一遍，记下份数 N（应与 `check.sh` 报的一致），并核两个目录在同一个文件系统（同一个文件系统上 `mv` 只是改名，不复制、不占空间）：

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
ssh prod 'find /var/backups/pandora -maxdepth 1 -type f -name "pre-upgrade-*.dump" -printf "%i %s %TY-%Tm-%Td %f\n" | sort -k4; find /var/backups/pandora -maxdepth 1 -type f -name "pre-upgrade-*.dump" | wc -l; stat -c "%d %n" /var/backups /var/backups/pandora'
```

再挪（份数不是 N、不在同一个文件系统、目标里已有同名文件都在动手之前停下），挪完逐个核 inode、大小、修改时间没变，原处剩 0 份；之后 `check.sh` 不再报那一行。这些是含用户数据的明文，不往机器外面拿；什么时候删交用户定（**【写】先问用户**）。

```bash
exit 1  # 示例，勿执行：单独复制要用的那一整段远端脚本，替换 <N> 后再跑
ssh prod 'N=<N> bash -s' <<'REMOTE'
set -euo pipefail
src=/var/backups/pandora dst=/var/backups/pandora-legacy-plain
[ "$(stat -c %d "$src")" = "$(stat -c %d /var/backups)" ] || { echo "备份目录与 /var/backups 不在同一个文件系统，mv 会复制：停下" >&2; exit 1; }
mapfile -t files < <(find "$src" -maxdepth 1 -type f -name 'pre-upgrade-*.dump' | sort)
[ "${#files[@]}" = "$N" ] || { echo "现在是 ${#files[@]} 份，不是 $N 份：停下核对" >&2; exit 1; }
for f in "${files[@]}"; do [ ! -e "$dst/${f##*/}" ] || { echo "$dst 里已有 ${f##*/}：停下" >&2; exit 1; }; done
install -d -m 0700 -o root -g root "$dst"
before="$(for f in "${files[@]}"; do echo "$(stat -c '%i %s %Y' "$f") ${f##*/}"; done)"
for f in "${files[@]}"; do mv -n -- "$f" "$dst/"; done
after="$(for f in "${files[@]}"; do echo "$(stat -c '%i %s %Y' "$dst/${f##*/}") ${f##*/}"; done)"
left="$(find "$src" -maxdepth 1 -type f -name 'pre-upgrade-*.dump' | wc -l)"
[ "$before" = "$after" ] && [ "$left" = 0 ] || { echo "核对不上：原处还剩 $left 份，或 inode、大小、修改时间变了" >&2; exit 1; }
echo "已挪 $N 份到 $dst，inode、大小、修改时间都没变，原处剩 0 份"; ls -l "$dst"
REMOTE
```

**【写】快照**：只在备份目录里新建一个 root 0700 目录，拷进程序、部署脚本、节点包、geoip、单元、配置、PG 与 Redis 的调参。旧装法不一定样样都有：没有的记进 `MISSING`、跳过（回滚时把这次 install 新装的同名东西挪开）；快照里缺程序或角色脚本就停，不能用它回滚。每个文件的摘要记进 `SNAPSHOT.sha256`，最后才写 `COMPLETE`，回滚前凭这两样核快照完整。记下打印出的目录 SNAP 和程序摘要。

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
ssh prod 'bash -s' <<'REMOTE'
set -euo pipefail
d=/var/backups/pandora/pre-install-$(date -u +%Y%m%dT%H%M%SZ)
install -d -m 0700 "$d" "$d/units" "$d/etc"
: >"$d/MISSING"
for p in /opt/pandora/bin /opt/pandora/deploy /opt/pandora/pdnd-dist /opt/pandora/geoip /opt/pandora/release.env \
  /etc/pandora/config.yaml /etc/pandora/deploy.env /etc/pandora/secrets.env /etc/redis/redis.conf; do
  if [ ! -e "$p" ]; then echo "$p" >>"$d/MISSING"; elif [[ "$p" == /etc/* ]]; then cp -a "$p" "$d/etc/"; else cp -a "$p" "$d/"; fi
done
for f in /etc/systemd/system/pandora-*.service /etc/systemd/system/pandora-*.timer; do [ ! -e "$f" ] || cp -a "$f" "$d/units/"; done
[ ! -d /etc/postgresql/18/main/conf.d ] || cp -a /etc/postgresql/18/main/conf.d "$d/etc/pg-conf.d"
for u in postgresql@18-main redis-server; do [ ! -d "/etc/systemd/system/$u.service.d" ] || cp -a "/etc/systemd/system/$u.service.d" "$d/etc/$u.service.d"; done
[ -x "$d/bin/pandora" ] && [ -f "$d/deploy/bootstrap.sh" ] && [ -f "$d/deploy/configure-app-role.sql" ] \
  || { echo "快照里缺程序或角色脚本：不能用它回滚，停下" >&2; exit 1; }
(cd "$d" && find . -type f ! -name SNAPSHOT.sha256 ! -name COMPLETE -print0 | sort -z | xargs -0 -r sha256sum >SNAPSHOT.sha256)
touch "$d/COMPLETE"
echo "没有、已跳过：$(tr '\n' ' ' <"$d/MISSING")"; sha256sum /opt/pandora/bin/pandora; echo "SNAP=$d"
REMOTE
```

**【写】升级**：`deploy.sh install` 先写一份本地核心备份（`backup-postgres.sh --local-only`），`install.sh` 停服后再写一份整库的到备份目录的 `pre-upgrade/`。80/443 归别的反向代理的机器带 `PANDORA_SKIP_NGINX=1`。

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
PANDORA_SKIP_NGINX=1 bash .agents/skills/prod-ops/deploy.sh install <新版本>
```

**装完马上（只读）**：巡检，并核「流量上报留档」。升级前这张表留 31 天的库，升级后应是 31（第 22 章「数据保留」）；不是 31 的话，worker 第一次清理（每天 03:44 UTC）就会删掉 7～31 天前的上报。不是 31 **立即报告用户**；改回的办法是在后台「设置 › 数据保留」把「流量上报留档」设成 31（**【写】先问用户**）。到 03:40 UTC 还没解决，停掉 `pandora-worker`（下一块；这一步在升级前的同意里一并问好）再报告：worker 停着时后台的定时与队列任务都不跑，`pandora-serve` 照常，改好设置后再起 worker。

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
ssh prod 'bash -s' < .agents/skills/prod-ops/check.sh
ssh prod "PGOPTIONS='-c default_transaction_read_only=on -c statement_timeout=10s' /opt/pandora/deploy/psql.sh -X -qtA \
  -c \"SELECT value FROM settings WHERE key = 'retention.traffic_reports_days'\""   # 应为 31
```

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
ssh prod 'systemctl stop pandora-worker'   # 【写】只在 03:40 UTC 还不是 31 时
```

**要回滚：先判断走哪种**。【写】停服务，再只读看库里迁移最高号：

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
ssh prod 'systemctl stop pandora-serve pandora-worker'
ssh prod "PGOPTIONS='-c default_transaction_read_only=on -c statement_timeout=10s' /opt/pandora/deploy/psql.sh -X -qtA \
  -c 'SELECT max(version_id) FROM goose_db_version WHERE is_applied'"
```

- 等于 OLD_TOP（`install.sh` 在迁移前就停了，或迁移一个都没成）：**只换程序**，(a) → (d)。
- 大于 OLD_TOP：**先退迁移**，(b) → (a) → (d)。不能直接换回旧程序：旧程序遇到不认识的更高号不报错，会跑在新表结构上（上面「为什么要先退迁移」）。
- 数据本身坏了（迁移把数据改错、退迁移也救不回）：**整库恢复**，(c) → (a) → (d)。

顺序不能换：(b)、(c) 要用还装着的新程序与新部署脚本；(a) 换回快照里的旧文件；(d) 用换回来的旧 `bootstrap.sh` 收权限、起服务。全程**不跑** `restore-postgres.sh` 收尾 NOTE 里的 `migrate up`：库已经是 OLD_TOP，那时装着新程序的话它会把库又升上去。

**(b) 【写】退迁移**（用现在装着的新程序；退掉的迁移加的列和表里的数据会丢）：

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
ssh prod 'bash -s' <<'REMOTE'
set -euo pipefail
OLD_TOP=<升级前记下的号>
mig() (
  while IFS= read -r l || [ -n "$l" ]; do if [[ "$l" =~ ^[A-Z][A-Z0-9_]*= ]]; then export "${l%%=*}=${l#*=}"; fi; done </etc/pandora/secrets.env
  PANDORA_DATABASE_MIGRATION_URL="$(awk -F= '$1 == "PANDORA_DATABASE_MIGRATION_URL" { sub(/^[^=]*=/, ""); print }' /etc/pandora/deploy.env)"
  export PANDORA_DATABASE_MIGRATION_URL PGOPTIONS='-c lock_timeout=10s'
  cd / && runuser -u pandora -- /opt/pandora/bin/pandora --config /etc/pandora/config.yaml "$@"
)
systemctl stop pandora-serve pandora-worker
mig migrate verify
mig migrate down --to "$OLD_TOP"
/opt/pandora/deploy/psql.sh -X -qtA -c 'SELECT max(version_id) FROM goose_db_version WHERE is_applied'   # 应等于 OLD_TOP
REMOTE
```

**退不下去时**（上面中途报错）：服务保持停着，**不要直接起服务**，库可能停在新旧之间，新旧程序都不对。先只读看库里实际停在哪个号，再用还装着的新程序把迁移升回新版的最高号、收权限、起服务，回到「升级完成」的状态再查原因：

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
ssh prod 'bash -s' <<'REMOTE'
set -euo pipefail
mig() (
  while IFS= read -r l || [ -n "$l" ]; do if [[ "$l" =~ ^[A-Z][A-Z0-9_]*= ]]; then export "${l%%=*}=${l#*=}"; fi; done </etc/pandora/secrets.env
  PANDORA_DATABASE_MIGRATION_URL="$(awk -F= '$1 == "PANDORA_DATABASE_MIGRATION_URL" { sub(/^[^=]*=/, ""); print }' /etc/pandora/deploy.env)"
  export PANDORA_DATABASE_MIGRATION_URL PGOPTIONS='-c lock_timeout=10s'
  cd / && runuser -u pandora -- /opt/pandora/bin/pandora --config /etc/pandora/config.yaml "$@"
)
echo "库里迁移停在 $(/opt/pandora/deploy/psql.sh -X -qtA -c 'SELECT max(version_id) FROM goose_db_version WHERE is_applied')"
mig migrate verify
mig migrate up
PANDORA_ETC_DIR=/etc/pandora bash /opt/pandora/deploy/bootstrap.sh grants
systemctl start pandora-serve pandora-worker
sleep 5; systemctl is-active pandora-serve pandora-worker
REMOTE
```

被迁移 00204 拒绝的按第 22 章「迁移 00204 退不回去」处理（「还没停服」那一种，等到报错里的时间或补空留档后重退）。**不要为这个恢复升级前的备份**：会丢掉升级之后的订单与扣量。

**(a) 【写】换回快照里的旧文件**（库里最高号已是 OLD_TOP）。先核快照完整（`COMPLETE` 在、每个文件与 `SNAPSHOT.sha256` 对得上）和库的版本，不对什么都不动；再把要换上的东西全部先拷到目标旁边；第一处改动之前把安装记录作废成「安装中」（中途停在哪，下一次 `deploy.sh upgrade` / `rollback` 都会拒绝、要走 install）；最后逐样换。换下来的新文件与这次 install 新装、快照里没有（`MISSING`）的东西挪进快照的 `after-install/<UTC 时间>/`，不删，这一步出错还能换回来；每跑一次另开一个带时间的子目录，跑第二次也不会把目录套进上一次的同名目录、不会盖掉上一次换下来的 `release.env`。服务在 (d) 才起。

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
ssh prod 'bash -s' <<'REMOTE'
set -euo pipefail
d=<快照目录 SNAP>
OLD_TOP=<升级前记下的号>
[ -f "$d/COMPLETE" ] && (cd "$d" && sha256sum --quiet --strict -c SNAPSHOT.sha256) || { echo "快照不完整或被改过：什么都没动" >&2; exit 1; }
top="$(PGOPTIONS='-c default_transaction_read_only=on -c statement_timeout=10s' /opt/pandora/deploy/psql.sh -X -qtA \
  -c 'SELECT max(version_id) FROM goose_db_version WHERE is_applied')"
[ "$top" = "$OLD_TOP" ] || { echo "库里迁移是 $top，不是 $OLD_TOP：先 (b) 或 (c)，什么都没动" >&2; exit 1; }
a="$d/after-install/$(date -u +%Y%m%dT%H%M%SZ)"
[ ! -e "$a" ] || { echo "$a 已存在：隔一秒再跑，什么都没动" >&2; exit 1; }
systemctl stop pandora-serve pandora-worker
for x in bin deploy pdnd-dist geoip release.env; do
  rm -rf "/opt/pandora/$x.rollback-new"
  [ ! -e "$d/$x" ] || cp -a "$d/$x" "/opt/pandora/$x.rollback-new"
done
printf 'incomplete\n' >/opt/pandora/install.sha256.tmp && chmod 0644 /opt/pandora/install.sha256.tmp && mv -f /opt/pandora/install.sha256.tmp /opt/pandora/install.sha256
install -d -m 0700 "$d/after-install" "$a"
for x in bin deploy pdnd-dist geoip release.env; do
  if [ -e "/opt/pandora/$x.rollback-new" ]; then
    [ ! -e "/opt/pandora/$x" ] || mv "/opt/pandora/$x" "$a/$x"
    mv "/opt/pandora/$x.rollback-new" "/opt/pandora/$x"
  elif grep -qx "/opt/pandora/$x" "$d/MISSING" && [ -e "/opt/pandora/$x" ]; then
    mv "/opt/pandora/$x" "$a/$x"
  fi
done
for f in "$d"/units/*; do [ ! -e "$f" ] || cp -a "$f" /etc/systemd/system/; done
for f in /etc/systemd/system/pandora-*.service /etc/systemd/system/pandora-*.timer; do
  [ -e "$f" ] && [ ! -e "$d/units/${f##*/}" ] || continue
  systemctl disable --now "${f##*/}" || true
  mv "$f" "$a/"
done
systemctl daemon-reload
sha256sum /opt/pandora/bin/pandora   # 应与升级前记下的一致
REMOTE
```

`install.sh` 改过的 PostgreSQL 调参（`conf.d/pandora.conf` 与 `postgresql@18-main` 的 drop-in）、Redis 配置块、`/etc/pandora` 里的配置、logrotate 一般不用退，旧程序照样能用；确认是它们出的问题（比如连接数不够、Redis 认证对不上）才从快照的 `etc/` 拷回，`systemctl daemon-reload` 后重启 `postgresql@18-main` 或 `redis-server`（PG 重启会断开面板所有连接，先停面板两个服务）。

**(c) 【写】最坏情况：整库恢复升级前的加密备份**（会丢掉备份之后的全部订单、支付、扣量与节点重新接入；**先问用户**）。在 (a) **之前**跑，新程序与新部署脚本还在（封条由新程序写，要新的 `restore-postgres.sh` 认）。用 `install.sh` 写在 `/var/backups/pandora/pre-upgrade/` 的那份：整库，最贴近升级的时刻。没有它才退而用 `deploy.sh install` 先写的那份本地备份，那是**核心备份**：节点与客户端上报的遥测明细（访问留证、流量上报留档等，`dbbackup` 的 `TelemetryTables`）只有表结构，恢复后从空开始，升级前留着的 7～31 天上报一并没了；计费、余额、订阅与每订阅每天用量在核心里，不受影响。用它之前把这个后果告诉用户，等同意。

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
ssh prod 'ls -t /var/backups/pandora/pre-upgrade/*.dump.age | head -n 1'   # 记作 ARCHIVE
ssh prod 'systemctl stop pandora-serve pandora-worker; env PANDORA_RESTORE_CONFIRM=RESTORE:pandora \
  PANDORA_RESTORE_EXISTING_CONFIRM=OVERWRITE_EXISTING:pandora \
  PANDORA_RESTORE_PRODUCTION_CONFIRM=OVERWRITE_CONFIGURED_DATABASE:pandora \
  /opt/pandora/deploy/restore-postgres.sh --archive <ARCHIVE> --target-db pandora'
```

恢复完照「先判断走哪种」那一块的只读查询确认库里最高号是 OLD_TOP，**不跑** NOTE 里的 `migrate up`，接着 (a)、(d)（(d) 里 `roles` 那一行要跑）。Redis 里的会话指着新数据，用户要重新登录；升级后重新接入过的节点身份随恢复退回去了，连不上的照「安装令牌」重新接入。恢复要多久看演练报告里「恢复」那一行。

**(d) 【写】用换回来的旧部署脚本收权限、起服务**。走过 (c) 的先跑 `roles`（库级设置与运行角色的口令不在归档里），只走 (b) 或只换程序的删掉那一行：

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
ssh prod 'bash -s' <<'REMOTE'
set -euo pipefail
PANDORA_ETC_DIR=/etc/pandora bash /opt/pandora/deploy/bootstrap.sh roles
PANDORA_ETC_DIR=/etc/pandora bash /opt/pandora/deploy/bootstrap.sh grants
systemctl start pandora-serve pandora-worker
sleep 5; systemctl is-active pandora-serve pandora-worker
REMOTE
```

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
ssh prod 'bash -s' < .agents/skills/prod-ops/check.sh
```

**回滚之后**：照 prod-ops「发布后复查」复查；记运维记录；快照目录（连同 `after-install/`）和 `pre-upgrade/` 里的备份留到下一次升级成功之后再删。


### 版本相关：升级后关窗时链接已被吊销、还在用独立节点的订阅（C3，PR #87）

从这一版起，订阅续费窗口关上（过期满 30 天）时，绑着有效独立节点授权的那份不再吊销链接，节点照常用到授权到期或冻住的流量用完。升级前已经关窗的这类订阅，链接当时已被吊销：节点名单照常下发，但订阅链接拉不到，用户端也看不到链接。升级后用只读查询列出**候选清单**（不改库），再按下面跳过两类：

```sql
-- 只读：续费窗口已关、不是分销订阅、绑着有效独立节点授权、没有有效链接凭据的订阅
SELECT s.id AS subscription_id, s.user_id, s.renewal_closed_at
  FROM subscriptions s
 WHERE s.renewal_closed_at IS NOT NULL
   AND NOT s.reseller
   AND EXISTS (SELECT 1 FROM node_grants g
                WHERE g.subscription_id = s.id AND g.status = 'active'
                  AND (g.expires_at IS NULL OR g.expires_at > now()))
   AND NOT EXISTS (SELECT 1 FROM subscription_credentials c
                    WHERE c.subscription_id = s.id AND c.status = 'active')
 ORDER BY s.renewal_closed_at;
```

查询只看了窗口、分销、授权与凭据四个条件，结果是候选，下面两类跳过、不用处理：

- **主人是普通用户、冻住的流量已经用完的**：不在名单里，后台换链接会被拒（「这一份已停用，不能换新链接」）。主人是管理员的不看流量（配额豁免），照常在名单里，不跳过，按下面处理。
- **主人账号已注销的**：后台改订阅一律先拒已注销账号（`lockForAdmin`），换链接回 409。

其余的每一份，要一条新链接才能继续用：后台用户详情里对这一份点「换链接」（会给用户发通知），或者由用户自己换。后端已允许用户自己给这类订阅换链接，但用户端界面目前对过期、关窗的那份不显示换链接按钮，界面补上之前先由后台换。

---

### 店铺自定义兑换域名

默认不绑定。`target` 是分销专用组的稳定入口主机。店主把域名 CNAME 到它（或 A/AAAA 全部指到它的公网地址），按接口给出的名称和值添加 TXT，绑定期间一直保留。仅指向、没有 TXT 不能认领。更换域名或解绑立即停用原入口，重新绑定会生成新 TXT。平台域名及其父子域不能用。

内置 nginx 用 `install.sh` 安装。`pandora-shop-tls.timer` 每分钟根据最近通过验证的域名生成 `/etc/pandora/tls/shops/edge.conf`，80 仅提供 ACME HTTP-01 文件。`shop-tls.sh` 继承面板 ACME 开关、邮箱和服务器，使用独立的 certbot 目录，剩 30 天内尝试续期，签发失败一小时后再试。用 `journalctl -u pandora-shop-tls.service` 查看原因。worker 每两分钟检查 TXT、指向和所有地址的 HTTPS；DNS 失效需重新验证，证书未就绪时继续等签发，检查中断最多 10 分钟后回退。重启或回滚到不支持店铺的版本前，先解绑并确认边缘已撤下对应站点。

分销专用组的域名必须直接解析到面板机（Cloudflare 等 CDN 不开代理）：店主的域名指向它，开了代理的话请求落在 CDN 上，证书签不下来，店铺一直停在「证书签发中」。后台「订阅域名」选到分销专用组时有同样的提示。

**外部反代（`PANDORA_SKIP_NGINX=1`）可以交给 `shop-tls.sh` 接管**，条件是那台 nginx 和面板在同一台机器上。一次性做四件事：

1. 在 `deploy.env` 里加 `PANDORA_SHOP_EDGE_NGINX=<调用那台 nginx 的命令>`，由脚本在后面加 `-t` 检查、`-s reload` 重载。命令只能是空格分隔的命令与参数，不经 shell 解释（例如那台 nginx 跑在容器里，就写进容器执行 nginx 的那条命令）。它只听某个地址时，加 `PANDORA_SHOP_EDGE_LISTEN=<IPv4 或 [IPv6]，逗号分隔>`，与它现有的 `listen` 写成一样的地址。不写就是 `0.0.0.0,[::]`：只听某个地址的 nginx 会因此改成监听全部地址。
2. 让那台 nginx 在同一路径下读到 `/etc/pandora/tls/shops`（容器就按原路径只读挂进去），并在 http 级 `include /etc/pandora/tls/shops/edge.conf;`。站点配置自带上游 `pandora_shop_public`（`127.0.0.1:9000`）和限流区 `pandora_shop_api`、`pandora_shop_conn`，不依赖面板模板；ACME 文件放在 `/etc/pandora/tls/shops/acme`（目录 0711，ACME 子目录 0755，证书目录由 certbot 设 0700）。主机名较长时那台 nginx 要有 `server_names_hash_bucket_size 256;`，不然 `-t` 失败、整份店铺配置不生效。
3. 照下一段最后几句，确认它的其他入口都清掉了 `X-Pandora-Shop`。
4. 跑一次 `install.sh`（升级也行）：配了 `PANDORA_SHOP_EDGE_NGINX` 时安装器建 `/etc/pandora/tls`、启用 `pandora-shop-tls.timer`，没配就停用。没有 `acme.env` 时按开启、不带邮箱申请。`-t` 不过时脚本换回上一份配置并失败退出，原因看 `journalctl -u pandora-shop-tls.service`。

不接管的外部反代必须自行签发、续期并同步站点。按 `shop-tls.sh` 的 `render` 配置逐域名精确匹配，拒绝 SNI 与 Host 不同的请求。仅向用户端转发 GET `/redeem`、GET `/import`、POST `/v1/redeem` 和 POST `/v1/redeem/preview`，上限 4k，保留查询串、Cookie 和 Set-Cookie；HEAD `/redeem` 由边缘直接回 405 和响应头 `X-Pandora-Shop: $host`，供 worker 确认站点就绪。店铺请求必须用 `$host` 覆盖 Host 和 X-Pandora-Shop，**所有其他入口**（含后台、官网、通信和普通订阅）逐个代理位置清空 `X-Pandora-Shop`，禁止透传。普通订阅域名不放行 `/import`。

## 22. 数据保留与整理大表

各类数据留多久在后台「设置 › 数据保留」：流量明细与汇总、机器指标、在线来源、设备与来源画像、拉取日志、访问留证、风控与防御统计、通知与投递、审计（登录登出另算）。每项有下限和上限，缺省值就是定下的保留期；页面上列着每类现在占多少。账本、订单、支付不在这里，不提供删除。清理由 worker 每天凌晨分批跑，连续 3 天删到批数上限时告警中心报「保留期清理跟不上：<任务>」：多半是刚把保留期调短、积压一次删不完，几天后自己收口；一直不收口带上表大小提给开发。

**升级上来的库，「流量上报留档」是 31 天**（迁移 00211）：升级前这张表固定留 31 天，升级时库里有 7 天前没有问题的上报（有问题的上报不管设置都留 31 天，不算）、后台又没把这一项存成别的值，就种成 31，保持升级前的样子（站长按 31 天做的删前归档、对账照常）；新装和没有旧数据的库取缺省 7 天。以后可以在后台自己调低（下限 3 天）。迁移在升级的停服窗口里跑完，赶在 worker 第一次清理（03:44 UTC）之前。升级后核一下（只读）：`SELECT value FROM settings WHERE key = 'retention.traffic_reports_days'` 应为 `31`。

防重复扣量以去重键 `node_traffic_report_keys` 为准，固定留 3 天，不跟「数据保留」的设置走（「流量上报留档」只是留档，按设置清）：节点按上报编号重发没收到回执的那一份，面板认出编号就不再扣。去重键留 3 天，所以节点端（这一版起）只重发 48 小时：节点与面板断开超过 48 小时，断开前最后一份没确认的上报就丢掉不再重发，节点日志记 Error「流量报告封好超过时限仍未确认，已丢弃不再重发」。面板要是没收到那一份，那段流量不计（宁少扣不多扣）；断开期间的新流量照常攒着、连上后上报。老版本节点没有这个时限，断开超过保留期再连回可能重复扣量，节点要升到这一版。

### 迁移 00204 退不回去

报错正文是「拒绝回退 00204：node_traffic_report_keys 有 N 条 3 天内的去重键没有对应留档……；最早 <时间> UTC 之后能退」。原因：这台库只用核心备份恢复过，留档表是空的、去重键还在；退回旧版后去重只剩留档表，节点重发会重复扣量，所以迁移拒绝。**不要绕过守卫手工删去重键表**（删了再退，节点重发就会再扣一次）。

也可能是误拦：节点超过 3 天才重发同一份（不按约定，老版本节点或节点时钟错乱）时会写入一条新去重键，留档还是那条旧行；要是后台把「流量上报留档」的保留期设成最小的 3 天，旧留档先被清掉，这条键就成了「没有留档」，没恢复过备份的库也会被拦最多 3 天。处理同下。

先看服务停没停：`systemctl is-active pandora-serve pandora-worker`。

- **还没停服**（手工跑 `pandora migrate down` 被拒）：什么都没变，服务照常。等到报错里的时间之后再退；马上要退就先「补空留档」（下面）。
- **已被脚本停服**（`upgrade.sh rollback`、`upgrade.sh install <旧版本>` 都是先停服务、再退迁移，被拒后以「服务已停」退出，程序还没换）：
  - 当前版本（停服前跑着的那一版）能用：按第 21 章 install 当前版本把服务起回来，**【写】先问用户**：`upgrade.sh install <当前版本>`（agent 用 `deploy.sh install <当前版本>`）。迁移只往上走、不用确认，之前已经退掉的更高号迁移会重新执行。健康检查通过后，再等到报错里的时间，或补空留档，然后用 install 回到旧版本：`PANDORA_UPGRADE_CONFIRM_DOWN=1 upgrade.sh install <旧版本>`（agent 用 `deploy.sh install`）。不要再跑 `upgrade.sh rollback`：install 当前版本之后它会以「快照之后用 install.sh 升过」拒绝。**不要为这个恢复升级前的备份**：那份比这次恢复和之后的数据都早，恢复会丢掉这段时间的订单与扣量。
  - 当前版本本身不能用（升级失败后的自动回滚被拒，当前装着的就是不健康的那一版）：保持停服，带上完整输出和 `migrate status` 交开发做兼容修复；或者经用户授权，从备份恢复（第 9 章）。

**补空留档**（马上要退时用；**【写】先问用户、先备份**）：给每条 3 天内没有留档的去重键补一条空留档（条目为空、计数为 0、摘要照抄去重键）。退回旧版后，旧版本按留档认出这些编号，重发判重放、不再扣；以后再升回来，去重键从留档回填。代价只是这几份上报在留档里没有明细（只用核心备份恢复后，流量明细本来就是空的）。

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
pg <<'SQL'
INSERT INTO node_traffic_reports (server_id, report_id, received_at, entries, content_sha256,
       entry_count, upload_bytes, download_bytes, invalid_count, unlisted_count)
SELECT k.server_id, k.report_id, k.received_at, '[]', k.content_sha256, 0, 0, 0, 0, 0
  FROM node_traffic_report_keys k
 WHERE k.received_at >= now() - interval '3 days'
   AND NOT EXISTS (SELECT 1 FROM node_traffic_reports a
                    WHERE a.server_id = k.server_id AND a.report_id = k.report_id);
SQL
```

输出 `INSERT 0 N`（N 与报错里的条数相同）之后再回退：手工被拒的重跑 `pandora migrate down`；脚本被拒、已按上面 install 当前版本起回服务的，用 `PANDORA_UPGRADE_CONFIRM_DOWN=1 upgrade.sh install <旧版本>`。

### 删了行，磁盘不会变小

`DELETE` 和清空原文都只让表里的空位能重用，表文件不缩。第一次大清理（升级到带「数据保留」的版本、或把保留期调短）之后，对最大的几张表整理一次，才能把空间还给系统。之后靠自动回收：高频更新的小表已经单独调了填充余量和回收阈值。

### 怎么确认

```bash
pg -c "SELECT relname, pg_size_pretty(pg_total_relation_size(relid)) AS total, n_live_tup AS live, n_dead_tup AS dead,
  GREATEST(last_vacuum, last_autovacuum)::timestamptz(0) AS last_vacuum
  FROM pg_stat_user_tables ORDER BY pg_total_relation_size(relid) DESC LIMIT 15;"
# 估算一张表整理后能腾出多少：总占用减去活行大致占的
pg -c "SELECT pg_size_pretty(pg_total_relation_size('node_traffic_reports')) AS now,
  pg_size_pretty((SELECT sum(pg_column_size(t.*)) FROM node_traffic_reports t)) AS live_rows;"
```

整理前后的数字记进运维记录。

### 处理：VACUUM FULL（锁表，选低峰）

`VACUUM FULL` 把表重写一遍，期间**整张表加排它锁**：对流量上报、访问留证这类表，节点上报会排队直到整理完（节点会重试，不丢数据，但实时曲线会停一会儿）；后台读这些表的页面会转圈。几十 MB 的表几秒，几百 MB 的表几十秒到几分钟。

预检，三条都满足才做：

1. 空闲磁盘够放下要整理的那张表（重写时新旧两份同时在）再加余量：`df -h /var/lib/postgresql`，与上面的 `total` 比。
2. 有一份新的全量备份：`sudo /opt/pandora/deploy/backup-postgres.sh --full`，并用 `verify-backup.sh` 核过。
3. 没有长事务卡着：`pg -c "SELECT pid, now() - xact_start AS age, state, left(query, 60) FROM pg_stat_activity WHERE xact_start < now() - interval '5 minutes';"` 为空。

**【写】** 一次一张，从小到大，每张设锁等待上限，拿不到锁就放弃、不排在别人后面：

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
pg -c "SET lock_timeout = '5s'; SET statement_timeout = '30min'; VACUUM (FULL, ANALYZE, VERBOSE) subscription_usage_daily;"
```

先做更新膨胀的小表（`subscription_usage_daily`、`guard_rule_hits`、`server_instances`、`admin_alerts`、`node_defense_status`、`access_status`，每张锁几秒），再在低峰做大表（`node_traffic_reports`、`node_user_traffic_hourly`、`node_metrics`、`access_daily`、`access_windows`）。失败（`lock_timeout`、磁盘不够）时表保持原样，换个时间再来；`statement_timeout` 打断的同样回滚，不会留下半张表。

索引比表还大（例如 `access_windows`）时只重建索引，不锁写：

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
pg -c "REINDEX TABLE CONCURRENTLY access_windows;"
```

`REINDEX CONCURRENTLY` 中途失败会留下名字带 `_ccnew` 的无效索引：`pg -c "SELECT indexrelid::regclass FROM pg_index WHERE NOT indisvalid;"` 查出来，`DROP INDEX CONCURRENTLY <名>;` 删掉再重来。

### 不能停的机器：pg_repack

要整理大表又不能锁几分钟时，用 pg_repack（只在重建结束时短暂加锁）。它是扩展，要装系统包 `postgresql-18-repack` 并 `CREATE EXTENSION pg_repack;`，需要的空闲磁盘与 VACUUM FULL 相同，被整理的表必须有主键。面板不自带它，装不装由你定；装了以后照它的文档逐表跑，预检同上。

### 什么时候升级处理

整理之后几天内表又涨回原来的大小：带上整理前后的表大小和 `n_dead_tup` 提给开发，多半是某张表的写法或回收阈值要改。

---

## 23. 迁移对账没过（同号不同内容、没有账）

goose 在库里（`goose_db_version`）只记执行过哪些**版本号**，不记内容。别人自己构建的程序在这个库上跑过同号、内容不同的迁移后，号对得上，表结构却不是本项目的：goose 会把那个号当成本项目的迁移「已执行」跳过，之后的迁移跑在错的表结构上；退迁移时又会用本项目的 Down 去退别人的迁移。所以 `pandora migrate` 每次执行前都按内容对一次账，对不上什么都不执行。

### 账表与什么时候对账

- **账表** `pandora_migrations.ledger`：`pandora migrate up / down` 每次执行完，把 goose 这次真正执行的行（`goose_db_version` 的 `id`、`version_id`、`tstamp` 三样当键）连同这一版迁移的文件名与 sha256 记进去（`how = applied`）。它和 `goose_db_version` 一样由迁移程序自己维护，schema 与表的属主都是迁移角色（不是的话 `verify` 与 `up` / `down` 直接报错）。放在专用 schema 里，运行角色没有这个 schema 的权限，回滚时换回的旧版 `configure-app-role.sql` 只给 `public` 下的表授权，碰不到它。它随核心备份走（整库导出），恢复后照样对得上。别的程序（P4b 之前的版本、别人构建的）执行或退迁移不记账，它们新加的 goose 行就没有账；一个号被退掉再重跑，`id` 和 `tstamp` 都变了，旧账不再作证。
- **对账**：库里每一条已执行的 goose 行都要有账，且账上的文件名、sha256 与要跑迁移的这一版相同。三种结果：
  - `ok`；
  - `mismatch`：库里有这一版没有的号，或账上记的是另一份迁移。确认变量放不过（见「拒绝一」）；
  - `needs-confirmation <V>`：有的行没有账（V 是库里已执行的最高版本）。运维按下面「拒绝二」核对后设 `PANDORA_MIGRATIONS_VERIFIED=<V>` 才放行，放行的行补记为 `how = confirmed`，日志（stderr，经脚本进 journal）记下是哪几行、谁连的库。
- **谁对账**：程序本身——`pandora migrate up`、`pandora migrate down [--to N]` 持 goose 的会话锁先对账再执行，对不上退出码 3（要确认）或 4（对不上），什么都不执行。等锁有上限（up / down 5 分钟，verify 30 秒），等不到报错，不算通过。部署脚本在停服之前先用只读的 `pandora migrate verify` 问一次：`install.sh` 升级时问这一版；`upgrade.sh upgrade` 问新版；要退迁移的 `upgrade.sh rollback` 与 `upgrade.sh install <旧版本>` 先问当前程序（Down 是它的，给不出结论或对不上都拒绝），再问要换上的程序（只看号不大于它最高号的，`--upto`）。手动 `rollback` 不退迁移也问快照里的程序。
- **唯一的豁免**：同一次 `upgrade.sh upgrade` 运行里失败后的**自动回滚**不问快照里的程序。快照就是这次运行开始时拍的，换回的是几分钟前正在跑的那个程序。库比快照新、要退迁移时，由当前程序的 `down` 来退，它持锁先对过全部 goose 行，对不上就拒绝；库已经在快照的版本时（迁移之前就失败了，或新版没有新迁移）不跑 `down`，**也就不做任何对账**，只是换回那个程序。手动 `rollback`、`install` 回旧版都照样问。

拒绝时输出逐行列出对不上的 goose 行（版本、goose 行 id、执行时间、这一版的文件名），`verify` 的 stdout 最后一行是 `verify-result: …`（程序非零退出后还会往 stderr 打一行错误，脚本只认 stdout），并写「RUNBOOK 第 23 章」。服务没停，程序、库都没动。脚本见到退出码 3、4 一律拒绝；别的非零退出码（连不上库、等锁超时、账表属主不对）或没有结论，算出错拒绝，确认变量放不过，先查清原因。P4b 之前的程序要先认出来（`pandora migrate --help` 正常执行、列出 `up` 与 `status` 而没有 `verify`）才算「给不出结论」，见拒绝二；帮助执行出错（比如退出码 126）或认不出来，同样算出错拒绝。发布包带 `deploy/MIGRATE-MANIFEST` 的，包里的程序必须认识 `verify`，清单与程序给出的逐字节相同（末尾多一个空行也不行），否则发布包不对、直接拒绝。

### 拒绝一：`mismatch`（同号不同内容，或库里有这一版没有的号）

确认变量放不过这种情况，也不要设。先只读查清楚，再交维护者：

1. 库里这些号是什么时候、按什么顺序执行的，账上记的是什么（`id` 大的是后来跑的）：

   ```bash
   pg -c "SELECT g.id, g.version_id, g.tstamp, l.file, l.sha256, l.how FROM goose_db_version g
          LEFT JOIN pandora_migrations.ledger l ON l.goose_id = g.id AND l.version_id = g.version_id AND l.tstamp = g.tstamp
          WHERE g.is_applied ORDER BY g.id"
   ```

2. 拿到对方那一份迁移的原文：对方的源码仓库或他构建程序用的提交。只有程序时不要拿它的 `migrate status` 当证据（只有名字，名字相同不说明内容相同）。
3. 对照库里的实际表结构：对方迁移与本项目同号迁移（`panel/db/migrations/<文件名>`）各自加减了哪些表、列、约束、索引，用 `\d <表名>` 看库里现在是哪一种，按 `tstamp` 对照是哪次升级留下的。
4. 账上的**文件名相同、只有 sha256 不同**时，多半不是别人的迁移，而是本项目后来改了已经发布、已经执行过的迁移文件：交维护者撤回那次改动、出新版本（执行过的迁移不能改，要改行为另写新迁移）。
5. 交维护者决定：**顺延**（本项目的迁移改号排到对方之后，对方那份照留或另写迁移收尾）还是**收编**（把对方的迁移按原号原文纳进本仓库的迁移线，本项目的同号迁移改号）。两种都是代码改动、出新版本，再按新版本升级。

库里的号比这一版还高（输出写「库里的迁移已到 X，这一版只到 Y」）时不是内容问题：回到旧版走 `upgrade.sh install <旧版本>`（第 21 章），它先用认识这些迁移的当前程序退。

不要做的：手工 `UPDATE` / `DELETE` / `INSERT` `goose_db_version` 或 `pandora_migrations.ledger`；手工补表结构「凑成」本项目的样子；删账表（删了只是丢掉账，掉进拒绝二，再设确认变量就等于把对不上的迁移放过去了）。

### 拒绝二：`needs-confirmation <V>`（没有账，要设确认变量）

常见于：从 P4b 之前的版本第一次升级（那时还没有账表）；面板机上的程序被人换过、在库上执行过迁移；某个号被别的程序退掉又重跑过；回到 P4b 之前的发布包（它给不出对账结论）。

还有一种：上一次 `pandora migrate up / down` 在 goose 执行完、记账之前被杀掉（断电、OOM、`kill -9`）。goose 每个迁移自己一个事务，记账在它之后，中间被杀的那几行有 goose 行、没有账。这时下一次 `verify`、`up`、`down` 都判没有账；升级失败后的自动回滚，它的 `down` 同样拒绝，停在服务已停（输出写 `needs-confirmation`）。处理：没有账的只会是被杀的那一次运行执行的号，按下面第 1 步看它们的 `tstamp` 落在那次升级的时间里（`/var/lib/pandora-upgrade/history`、journal），按第 2 步核表结构，对上就设确认变量重跑：要回滚就 `PANDORA_UPGRADE_CONFIRM_DOWN=1 PANDORA_MIGRATIONS_VERIFIED=<V> … rollback`，要继续就重跑升级。

设之前对输出列出的每一行逐项只读核对，**每一项都对上**才设；有一项说不清就当成拒绝一处理：

1. 用上面拒绝一第 1 步的查询，看没有账的那几行的 `tstamp`：与升级历史（`/var/lib/pandora-upgrade/history`、`deploy.sh status`）、安装记录对得上——那个时间这台机器确实在用本项目的某一版迁移，而不是有人另外换过程序。对不上的（历史里没有那次升级、或那段时间装的不是本项目的发布包）当成拒绝一。
2. 那几个迁移在库里的效果都在：按本仓库 `panel/db/migrations/` 里同号文件的 Up，用 `\d <表名>` 看它加的表、列、约束、索引都在、类型相同，删掉的确实没了；有数据回填的，抽查几行。对的是**表结构**，不是名字。
3. 正在跑的程序是不是本项目发布的那一份：`sha256sum /opt/pandora/bin/pandora`，与 `/opt/pandora/release.env` 写的那一版官方 Release 包里 `SHA256SUMS` 的 `bin/pandora` 一行比（从 GitHub Release 下载到临时目录再看）。不同说明有人绕开安装脚本换过程序：这时第 1、2 步要逐行做完，不能只看结论。

确认后加变量重跑，值必须等于输出里的 V（库里已执行的最高版本；不等于照样拒绝）：

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
# 面板机上直接装
sudo PANDORA_MIGRATIONS_VERIFIED=<V> bash <发布目录>/deploy/install.sh
# agent 经 prod-ops（deploy.sh 把它原样交给 upgrade.sh，upgrade.sh 交给 pandora migrate 与 install.sh）
PANDORA_MIGRATIONS_VERIFIED=<V> bash .agents/skills/prod-ops/deploy.sh install <版本>
```

放行时这些行补记进账表（`how = confirmed`），下一次就有账了，不用再设。

开发库另有一种（不是生产的做法）：`.agents/rules/panel-migrations.md` 里旧 dev 00178 开发库的修法，第 ② 步手工往 `goose_db_version` 插了 199 那一行，它在账表里没有记录。那条修法第 ① 步设 `PANDORA_MIGRATIONS_VERIFIED=<当时库里已执行的最高号>`，第 ③ 步设 `PANDORA_MIGRATIONS_VERIFIED=199`，每一步都取 `migrate verify` 最后一行 `needs-confirmation` 后面的数；细节见那里。生产库照上面「不要做的」，不手工改 `goose_db_version`。

### 已知限制

- 快照里的程序以 root 跑 `verify`，也没核它是不是本项目构建的：快照目录只有 root 能写，能篡改它的人已经有 root。
- 确认变量只绑库里的最高版本 V，不绑具体哪几行：停服前核对之后、`up` 之前又有人往库里加了没有账的行，也会一起补记成 confirmed。这要有人在同一时间拿着属主权限动库；设变量之前、之后都不要让别人动库。
- 记账在 goose 跑完以后，按版本号取 `goose_db_version` 里这个号最新的那一行记。要是同时有一个不持迁移锁的程序（P4b 之前的版本、别人构建的）对同一个库跑迁移、换掉了同号的行，记下的文件名与 sha256 可能是这一版的、那一行却是对方执行的（读代码推出来的，没有实跑复现）。升级时服务已停、脚本只跑一个程序；单纯被杀（见拒绝二）不会记错。**升级、回滚期间不要同时用别的程序对这个库跑迁移。**

### 什么时候升级处理

拒绝一一律交维护者，带上上面第 1–3 步的输出；拒绝二核对中有任何一项对不上，同样交维护者，不设变量。
