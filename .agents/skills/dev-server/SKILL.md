---
name: dev-server
description: 在 Amp orb 里把真面板（pandora serve、worker）连同两个前端 vite 起到「能用」并保持住：一条 ensure-dev-server.sh，健康就复用、卡死就重起、没起就起；端口写进 .amp/dev-ports.json；一键登录 /__dev/login、自检 /__dev/preflight；面板与浏览器控制台日志统一在 .amp/in/dev.log。要起真面板、用种子账号登录看页面、查「为什么连不上 / 登不进去」、看服务端或浏览器日志时使用。只看页面样子、不要真数据时用前端假后端（.amp/services.yaml，见 run-pandora）。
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
- 四个服务都是 orb 受管服务（`amp orb service list`），orb 睡醒后由 Amp 拉起；`.agents/resume` 只负责数据基座。

| 服务 | 是什么 | 健康检查 |
|---|---|---|
| `pandora-serve` | `bin/pandora-dev serve`：用户端 `public`、后台 `admin` 两个 HTTP 端口与节点 gRPC | 两个端口的 `/healthz` |
| `pandora-worker` | `bin/pandora-dev worker`：队列与定时任务 | `worker_metrics` 端口的 `/metrics` |
| `customer-web` | vite 用户端，`PANDORA_API` 指向 `public`：`/v1`、`/__dev` 代理到真面板；有 Amp portal | `/`，加上要 JSON 的 `/__dev`（经代理到真面板） |
| `admin-web` | vite 后台，`PANDORA_API` 指向 `admin`；有 Amp portal | 同上 |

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

## 种子数据

`pandora-dev dev seed`（`panel/internal/app/dev_seed.go`）在一个事务里经各模块 service 灌：管理员、普通用户、分销商（口令都是 `pandora-dev-pass1`）；一个权限组、一台经真 Enroll 的服务器和一个在役节点；开发·标准、开发·进阶、开发·流量包（一次性）与一个草稿套餐；普通用户的生效、已过期、一次性、待付订单，余额 20 元；分销商审核通过、余额 100 元。钱都经开单、线下收款、调账进账本。灌完跑巡检应全为 0：

```bash
(cd panel && set -a && . ./dev/.env && set +a && ./bin/pandora-dev dev integrity)   # 有违例退出码 1
```

要从头来：`bash .agents/skills/dev-server/ensure-dev-server.sh stop`，在 `panel/` 下 `sudo docker compose -f dev/docker-compose.yml -f dev/docker-compose.orb.yml --env-file dev/.env down -v`，再跑 `.agents/setup`（或直接 ensure）。

## 日志

一个文件：`.amp/in/dev.log`（git 忽略）。每行带来源：

- `[pandora-serve]`、`[pandora-worker]`：面板的 zap 日志（去掉了颜色码），含每个请求的 `access` 行与 `req_id`；
- `[customer-web]`、`[admin-web]`：vite 自己的输出；
- `[browser]`：浏览器控制台（`console.*`、未捕获错误、未处理的 Promise 拒绝），格式 `时间 [browser] <入口> <级别> <页面> <内容>`。登录链接与订阅链接里的令牌、令牌 / 口令 / cookie / 恢复码 / 两步验证一类的值打成 `[redacted]`（尽力打码，覆盖的写法见 `.agents/rules/frontend-mock.md`，别往控制台打真凭据）；vite 自己的控制台转发已关（`server.forwardConsole: false`），vite 的输出里不会再有一份没打码的；端点只收本页同源上报，一条只能写一行 `[browser]`，所以 `[pandora-serve]` 等前缀的行只可能来自面板进程本身。由 `panel/frontend/dev/browser-log.ts` 只在 `vite serve` 时注入，生产产物里没有（守卫：`tests/theme-boot.test.ts`、`panel/web/app_test.go`）。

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
- 节点 gRPC 只在配了 `PANDORA_GRPC_NODE_PUBLIC_HOST` 时监听；要走后台加服务器流程时把 `PANDORA_GRPC_NODE_PUBLIC_HOST=127.0.0.1` 加进 `panel/dev/.env` 再跑 ensure（serve 会因构建没变而复用，先 `amp orb service restart pandora-serve` 或 `… stop`）。
- 不要和 `npm ci` 同时跑 ensure（它会 `go build`，见根 `AGENTS.md`「开发环境」）。
- docker 报 permission denied：脚本会自动退到 `sudo docker`；手动敲时同样加 `sudo`。
