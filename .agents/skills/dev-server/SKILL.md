---
name: dev-server
description: 在 Amp orb 里把真面板（serve、worker、两个前端 vite，加接在面板上的本机真节点端 pdnd）起到能用并保持住，带一键登录、自检、调接口与进库的入口、统一日志，和一个真客户端经节点上网的探针。要起真面板、像用户一样端到端验证改动、用种子账号登录看页面、查连不上或登不进去、看服务端或浏览器日志、查开发库时使用；只看页面样子用 run-pandora 的假后端。
---

# 真面板开发服务

路径相对仓库根。环境由 `.agents/setup` 准备好：数据基座（PG 18 + Redis，`panel/dev/docker-compose.orb.yml` 求快）、开发库已迁移并灌好种子。

```bash
bash .agents/skills/dev-server/ensure-dev-server.sh          # 起或修好全部，可随时重跑
bash .agents/skills/dev-server/ensure-dev-server.sh status   # 每个服务 healthy / stuck / down
bash .agents/skills/dev-server/ensure-dev-server.sh stop     # 全停（数据基座不动）
```

- 必须在仓库根跑，在别的目录跑会直接报错并给出该 cd 到哪。只在 Amp orb 里跑（`.agents/lib/orb.sh` 的 `is_orb`：`AMP_ORB=1` 或有 orb 的工作负载启动器 `/usr/local/bin/amp-run-workload`；光有 `amp` 命令不算），本机开发用 `make up`、`make serve`；`.agents/setup`、`.agents/resume` 同样只在 orb 里叠 `docker-compose.orb.yml`。
- 每次 ensure 都做：拉起数据基座 → `go build -tags dev -o panel/bin/pandora-dev` → `migrate up` → `dev seed`（种子已在就跳过）→ 逐个服务判断：
  - 健康（健康检查地址 2xx）→ 复用；
  - 端口在监听但健康检查不过（3 秒超时或非 2xx），隔 2 秒再试仍不行 → 卡死，杀掉重起（前端在跑但 `/__dev` 没代理到真面板也算：rebase、切分支时 vite 会按半途的配置自行重启）（含被 SIGSTOP 冻住的进程）。只杀这个受管服务自己的进程（cgroup 是 `amp-svc-<名>.service`）；端口被别的进程占着就报冲突退出、不动它，停掉那个进程或换端口再跑；
  - 没在监听 → 起；
  - serve、worker 健康但开发构建的二进制变了 → 重起（改了 Go 代码重跑 ensure 就生效）。
- 最后跑 `dev-node.sh start`（见「本机节点端」）。
- 五个服务都是 orb 受管服务（`amp orb service list`），orb 睡醒后由 Amp 拉起；`.agents/resume` 只负责数据基座。

| 服务 | 是什么 | 健康检查 |
|---|---|---|
| `pandora-serve` | `bin/pandora-dev serve`：用户端 `public`、后台 `admin` 两个 HTTP 端口与节点 gRPC | 两个端口的 `/healthz` |
| `pandora-worker` | `bin/pandora-dev worker`：队列与定时任务 | `worker_metrics` 端口的 `/metrics` |
| `customer-web` | vite 用户端，`PANDORA_API` 指向 `public`：`/v1`、`/__dev` 代理到真面板；有 Amp portal | `/`，加上要 JSON 的 `/__dev`（经代理到真面板） |
| `admin-web` | vite 后台，`PANDORA_API` 指向 `admin`；有 Amp portal | 同上 |
| `pandora-node` | 本机真节点端 `pdnd/bin/pdnd-dev`，接在 `grpc` 端口上，顶替种子的「开发服务器 1」 | 节点端口 22101 在监听、面板上心跳在线 |

## 端口

全部在 `.amp/dev-ports.json`（ensure 每次重写；git 忽略）。脚本与说明一律读它，不写死：

```bash
jq . .amp/dev-ports.json      # public admin grpc grpc_channel worker_metrics customer_web admin_web postgres redis log
P=$(jq -r .customer_web .amp/dev-ports.json)
```

要换端口：设 `PANDORA_DEV_PUBLIC_PORT`、`PANDORA_DEV_ADMIN_PORT`、`PANDORA_DEV_GRPC_PORT`、`PANDORA_DEV_CHANNEL_PORT`、`PANDORA_DEV_WORKER_METRICS_PORT`、`PANDORA_DEV_CUSTOMER_WEB_PORT`、`PANDORA_DEV_ADMIN_WEB_PORT` 后重跑 ensure。PG、Redis 端口来自 `panel/dev/.env`。

## 一键登录与自检（/__dev）

只在开发构建（`-tags dev`）且 `PANDORA_ENV=development` 时存在；正式构建（`build-release.sh`、`release.yml`）里连代码都没有，守卫是 `panel/internal/app/dev_build_test.go`。

| 接口（两端都有） | 用途 |
|---|---|
| `GET /__dev` | 接口清单与种子账号 |
| `GET /__dev/login` | 以缺省种子账号登录这一端（用户端 `user@example.test`，后台 `admin@example.test`），跳到 `/` |
| `GET /__dev/login/<邮箱>` | 以已有账号登录（后台只收管理员，用户端不收管理员，不符回 409） |
| `?to=/#/subs` | 登录后去哪（只收站内路径） |
| `GET /__dev/preflight` | JSON 自检：库、迁移、Redis、种子账号、前端产物、必需密钥（只报名字）；`ok=false` 时看 `status=missing` 的 `fix` |

一键登录走真实会话（auth 的 `DevLogin`：凭据纪元、Redis 会话、refresh cookie、审计 `auth.dev_login`），所以要从前端的端口（`customer_web` / `admin_web`）打开，cookie 才落在页面同源上：

```bash
agent-browser --session cust open "http://127.0.0.1:$(jq -r .customer_web .amp/dev-ports.json)/__dev/login?to=/"
agent-browser --session adm  open "http://127.0.0.1:$(jq -r .admin_web .amp/dev-ports.json)/__dev/login/admin@example.test"
curl -s "http://127.0.0.1:$(jq -r .public .amp/dev-ports.json)/__dev/preflight" | jq '{ok, bad: [.checks[] | select(.status != "ok")]}'
```

面板自己的端口（`public` / `admin`）上 `/` 只有占位页（开发构建不嵌前端产物，preflight 会报 warn），看页面用两个 vite 端口。给用户看页面发 ensure 打印的 Amp portal 地址，不发 127.0.0.1。

### 调接口：devapi.sh

用种子账号调真面板的 `/v1`，一条命令（读 `.amp/dev-ports.json`、登录、缓存令牌，401 自动重登；写请求自动带 `Idempotency-Key`）：

```bash
bash .agents/skills/dev-server/devapi.sh customer GET /v1/me
bash .agents/skills/dev-server/devapi.sh admin GET '/v1/orders?limit=5'
DEVAPI_EMAIL=reseller@example.test bash .agents/skills/dev-server/devapi.sh customer GET /v1/me
```

第一行是状态码与 `req_id`，拿去 `grep <req_id> .amp/in/dev.log` 看这次请求的服务端日志；后面是 JSON 正文。令牌缓存在 `.amp/in/devapi-<端>.token`（被 git 忽略，10 分钟内复用）。只连开发库，不要拿它碰别的环境。

## 本机节点端：dev-node.sh

种子只替「开发服务器 1」做了一次接入、写了一拍心跳，背后没有节点端。`dev-node.sh start`（ensure 每次都调）构建本仓库的 pdnd，第一次签安装令牌、`enroll` 重新接入这台服务器（身份、配置、缓存在 `.amp/in/dev-node/`，开发库重建过就自动重接），起受管服务 `pandora-node`。之后节点「开发 · 东京 01」（shadowsocks，端口 22101）真的在本机监听、心跳、上报流量，日志带 `[pandora-node]` 进统一日志。

```bash
bash .agents/skills/dev-server/dev-node.sh status   # 服务、端口、面板上看到的心跳
bash .agents/skills/dev-server/dev-node.sh probe    # 像用户一样用一次
```

`probe` 取种子用户「开发 · 标准」的订阅（sing-box 格式），用钉住版本、核过 SHA-256 的官方 sing-box（版本只钉在 `panel/tests/node_kick_e2e.sh`）经本机节点下载 2 MiB、核对内容，再等面板上这一份的已用流量涨上去（约 40 秒）。全过退出 0，节点停着、订阅里没有节点、流量没入账都退出 1。改了订阅渲染、节点下发、流量入账、到期与停用（停了的那份应当连不上）时跑它。

- 面板的节点通道对外地址缺省是 127.0.0.1（ensure 给 serve 设 `PANDORA_GRPC_NODE_PUBLIC_HOST`，`dev/.env` 写了就用它的），所以后台签安装令牌也能用。
- 节点放开了私网目标（`allow_private_destinations`），probe 的下载源在 127.0.0.1；这只是开发配置。
- 自己在后台新加的服务器没有节点端；要测别的协议或多节点用 subscription-e2e skill 或 `panel/tests/node_*_e2e.sh`。

## 进库：devsql.sh

orb 里没有 `psql`，用数据基座容器里的，一条命令（口令不上命令行；输出 `-At`，出错即停）：

```bash
bash .agents/skills/dev-server/devsql.sh "SELECT status, last_heartbeat_at FROM servers"
bash .agents/skills/dev-server/devsql.sh < 查询.sql
```

## 像生产的数据：dev-scenario.sh

种子只有一个节点，很多页面的问题（排行、分页、几百条的列表）在种子上看不出来。`dev-scenario.sh <场景>` 在开发库上造出那种数据：对象经后台真接口建、改、删，只有经接口造不出来的历史读数直接写库；可重跑；最后打印**库里直接算出的期望值**（不经面板代码），拿去和页面上的数字对。

```bash
bash .agents/skills/dev-server/dev-scenario.sh traffic-nodes        # 145 个节点（112 个已删除）的流量排行
bash .agents/skills/dev-server/dev-scenario.sh traffic-nodes 120 20 # 在役、已删除的个数可改
```

- `traffic-nodes`：复制种子节点成「场景流量 NNN」（显示名「场景 NNN」），删掉序号最大的一批；每个写本小时、昨天、上月同期三小时的流量（上月是一半，「较上月同期」应是 +100%）。每月 1 日跑时「昨天」落在上月，这两项不成立。
- 看板接口缓存 30 秒（report 的 `reportCacheTTL`）：造完 30 秒后刷新页面才是新数据，access 日志里 `sql_n: 0` 就是缓存。
- 加场景：在脚本里加一个函数和 `case` 分支，照同样的三条（接口造、能重跑、打印手算的期望值）。

## 改前对照：dev-before.sh

同一个真面板、同一份数据，把旧提交的前端起成第二套 vite，改前改后并排看：

```bash
bash .agents/skills/dev-server/dev-before.sh start <改动前的提交> admin   # 受管服务 admin-web-before，端口 5292
bash .agents/skills/dev-server/dev-before.sh stop
```

- 旧代码在 `/tmp/pandora-before`（git worktree），`node_modules` 链到本仓库的，所以依赖变了的提交用不了。
- 只换前端。改的是 Go 代码时，改前对照用 `git stash` 后重跑 ensure（ensure 发现二进制变了会重起 serve、worker）。

## 一次端到端验收怎么走

1. `ensure-dev-server.sh`；需要真流量、真订阅的跑 `dev-node.sh probe`。
2. `dev-scenario.sh` 造出能让问题露出来的数据，记下打印的期望值。
3. 无头浏览器经 `/__dev/login` 以种子账号打开受影响的页，照用户的操作点（flow-walk skill），读页面文字核对期望值，截图看过。
4. `dev-before.sh` 起改前那套，同样的操作再走一遍：改前要能看到问题，改后看不到。
5. `grep -F '[browser]' .amp/in/dev.log` 与 serve 的 5xx 都没有新增。

## 种子数据

`pandora-dev dev seed`（`panel/internal/app/dev_seed.go`）在一个事务里经各模块 service 灌：管理员、普通用户、分销商（口令都是 `pandora-dev-pass1`）；一个权限组、一台经真 Enroll 的服务器和一个在役节点；开发·标准、开发·进阶、开发·流量包（一次性）与一个草稿套餐；普通用户的生效、已过期、一次性、待付订单，余额 20 元；分销商审核通过、余额 100 元。钱都经开单、线下收款、调账进账本。灌完、节点端接上之后跑巡检应全为 0（没有节点端时，过一天种子服务器会记成 `server_offline_long`）：

```bash
(cd panel && set -a && . ./dev/.env && set +a && ./bin/pandora-dev dev integrity)   # 有违例退出码 1
```

要从头来：`bash .agents/skills/dev-server/ensure-dev-server.sh stop`，在 `panel/` 下 `sudo docker compose -f dev/docker-compose.yml -f dev/docker-compose.orb.yml --env-file dev/.env down -v`，再跑 `.agents/setup`（或直接 ensure）。

## 日志

一个文件：`.amp/in/dev.log`（git 忽略）。每行带来源：

- `[pandora-serve]`、`[pandora-worker]`：面板的 zap 日志（去掉了颜色码），含每个请求的 `access` 行与 `req_id`；
- `[customer-web]`、`[admin-web]`：vite 自己的输出；
- `[browser]`：浏览器控制台（`console.*`、未捕获错误、未处理的 Promise 拒绝），格式 `时间 [browser] <入口> <级别> <页面> <内容>`。登录链接与订阅链接里的令牌、令牌 / 口令 / cookie / 恢复码 / 两步验证一类的值打成 `[redacted]`（尽力打码，覆盖的写法见 `.agents/rules/frontend-mock-browser-log.md`，别往控制台打真凭据）；vite 自己的控制台转发已关（`server.forwardConsole: false`），vite 的输出里不会再有一份没打码的；端点只收本页同源上报，一条只能写一行 `[browser]`，所以 `[pandora-serve]` 等前缀的行只可能来自面板进程本身。由 `panel/frontend/dev/browser-log.ts` 只在 `vite serve` 时注入，生产产物里没有（守卫：`tests/theme-boot.test.ts`、`panel/web/app_test.go`）。

```bash
grep -F '[browser]' .amp/in/dev.log | tail
grep -F '[pandora-serve]' .amp/in/dev.log | grep -E '"status": 5|error' | tail
```

## 和假后端的分工

| | 前端假后端 | 真面板（本 skill） |
|---|---|---|
| 谁管 | `.amp/services.yaml`，`amp orb services ensure` | `ensure-dev-server.sh` |
| 服务 | `customer-mock`、`admin-mock`、`storybook` | `pandora-serve`、`pandora-worker`、`customer-web`、`admin-web` |
| 数据 | 内存里的假数据（`panel/frontend/dev/mock-api.ts`），重启即复原 | 开发库里的种子数据，经真 service |
| 适合 | 看样子、文案、交互，几秒起来 | 接口与页面一起、真数据流、会话、日志 |

两套端口不同，可以同时开。

## 坑

- ensure 报「60 秒内没变健康」：它会贴出那个服务最后 20 行日志。serve 起来就退多半是连不上库或 Redis（先看 preflight 或 `… status`），vite 起不来多半是 `node_modules` 缺（没有项目 secret `HUGEICONS_NPM_TOKEN`）。
- serve、worker 的二进制或启动环境（端口、`PANDORA_GRPC_NODE_PUBLIC_HOST`）变了，ensure 都会重起它们；改了 `dev/.env` 要先 `… stop` 再 ensure（ensure 看不出文件内容变了）。
- 不要和 `npm ci` 同时跑 ensure（它会 `go build`，见根 `AGENTS.md`「开发环境」）。
- docker 报 permission denied：脚本会自动退到 `sudo docker`；手动敲时同样加 `sudo`。
