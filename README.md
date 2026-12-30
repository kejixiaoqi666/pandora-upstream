# Pandora Panel（潘多拉面板）

Xboard 类代理订阅面板 + 自研节点端（Pandora NativeCore）。目标是提供 XBoard 级运营能力，并把协议、传输、路由与流量统计逐步收回单一自研内核。别名：AegisPanel / pandora-native。

**第一次搭面板，从 [上手教程](docs/quickstart.md) 开始**：买服务器、域名解析、放行端口、一条命令安装、配支付、加节点、建套餐，到测试用户买到套餐、连上节点，一步一步写好了。

本文件是项目事实的唯一入口：架构、功能、构建、部署、验证状态、进度与路线图都在这里。给 AI 编码代理（Amp）的协作规则不在这里：根目录 [AGENTS.md](AGENTS.md) 是全局约定，仓库公开、不写部署专属值的红线在它的「红线：仓库公开」一节；按目录生效的模块约定在 [.agents/rules/](.agents/rules/)，验证流程与 CI 说明在 [.agents/skills/verify/](.agents/skills/verify/SKILL.md)。

## 架构

面板是一个 Go 二进制 `pandora`，节点端是另一个 Go 二进制 `pandora-native`（pdnd）。设计全文与每条取舍的理由见 [docs/architecture.md](docs/architecture.md)。

| 方面 | 用什么 |
|---|---|
| 语言 | Go 1.26（`go.mod` 的 go 指令），静态编译，无运行时依赖 |
| Web 框架 | gin；public（用户端）与 admin（后台）各一个引擎、各一个监听 |
| 命令行与配置 | cobra 子命令；viper 读 `/etc/pandora/config.yaml`，再用 `PANDORA_` 前缀的环境变量覆盖；秘密只能来自环境变量（`secrets.env`） |
| 数据库 | PostgreSQL 18，经 GORM 访问；迁移是 goose 版本化 SQL（`panel/db/migrations/`，嵌入二进制，每个都有 Down），不用 AutoMigrate |
| 缓存、限流、会话 | Redis（go-redis）：会话、refresh、登录失败计数、限流（GCRA）、实时推送、节点下发纪元 |
| 队列与定时任务 | asynq，队列在 Redis 里；Scheduler 只在 worker 里跑一份 |
| 日志 | zap（生产 JSON）+ lumberjack 滚动；每条带 req_id |
| 鉴权 | 15 分钟 JWT（HS256，用户端与后台各一组密钥）+ Redis 里的可吊销会话；refresh 放 HttpOnly cookie，轮换带重放检测 |
| 节点 ↔ 面板 | gRPC 双向流 + protobuf（`proto/`，生成代码在 `nodeapi/`），面板自带 CA，mTLS 由面板进程自己终结 |
| 钱 | 库里 `NUMERIC(20,2)`（元），Go 里 shopspring/decimal；`/v1` 的 JSON 仍是整数分；账本只追加、提交时库内配平 |

```text
用户浏览器 / 专属客户端                  节点机：pandora-native（pdnd）
          |                                         |
   nginx（80/443，TLS）                    gRPC 双向流 + mTLS（:9443，直连，不经 nginx）
          |                                         |
  +-------+--------+                                |
  |                |                                |
public HTTP     admin HTTP                          |
127.0.0.1:9000  127.0.0.1:9001                      |
  +-------+--------+--------------------------------+
          |
   pandora serve  ——  pandora worker（asynq 任务与定时调度）
          |                 |
   PostgreSQL 18 ——————— Redis（会话、限流、队列、实时推送、下发纪元）
```

### 一个二进制、几个子命令

| 子命令 | 做什么 |
|---|---|
| `pandora serve` | 用户端 HTTP、后台 HTTP、节点 gRPC 三个监听；SSE（`GET /v1/events`）；节点会话与名单下发 |
| `pandora worker` | asynq Server 与 Scheduler：到期、配额滚动、查单、佣金结算、通知派发、保留期清理等 |
| `pandora migrate up / down / status` | goose 迁移，用属主角色的连接串（`database.migration_url`） |
| `pandora migrate manifest` | 打印内嵌迁移的清单（版本 文件名 sha256），不连库 |
| `pandora migrate verify` | 只读对账：库里已执行的迁移是不是本程序的同一批（RUNBOOK 第 23 章） |
| `pandora admin …` | create、reset-password、grant、revoke、list、has-admin；出事时的自救：disable-captcha（关人机验证）、guard-reset（防御回到监控模式）、reset-2fa（关某个账号的两步验证）；一次性的数据修正：gateway-history、correct-recovered-refund（缺省只校验）。口令只从标准输入读 |
| `pandora reseller …` | 分销维护：reset-passwords、sweep-expired |
| `pandora version` | 打印版本号与构建提交 |
| `pandora dev …` | 只在开发构建（`-tags dev`）里有：seed、integrity，给 orb 里的开发环境灌种子数据 |
| `pandora backup …` | 备份脚本用的本地工具：封条、核验、WebDAV 异地上传与签名清单 |
| `pandora fleet …` | servers、upgrade、revert、withdraw、rollout：在面板机本机看服务器、下发节点端在线升级与经通道退回、撤回一个节点版本、看与改节点端收敛（目标版本、是否跟随新包、试点与暂不升的服务器）；经本机运维套接字调正在跑的 `serve`，不用后台账号 |

生产上 `serve` 与 `worker` 是两个 systemd 服务（`pandora-serve`、`pandora-worker`），以专用用户 `pandora` 运行。

### 模块与分层

```text
panel/internal/
  pkg/      与业务无关的基础设施：config、log、db、tx、redisx、errs、httpx、reqid、jwtx、authn、crypto、
            ratelimit、pagination、money、jobs、realtime、route …
  module/   业务模块，每个模块拆成 model / repo / service / handler / task 子包
  app/      子命令与装配（wire.go 构造各模块 service 并注入彼此的接口）
```

- handler 只做参数绑定与校验、调 service、写响应；每个接口有自己的请求与响应 DTO。
- service 放业务规则和事务边界（`pkg/tx`，提交后的动作用 `tx.AfterCommit` 登记）。
- repo 是唯一使用 GORM 的地方。每张表只有一个属主模块，别的模块要数据就调属主模块的 service。
- 这些规则由 golangci-lint 的 depguard 钉住：`panel/.golangci.yml` 由 `go run ./tools/depguardgen` 从模块目录生成，不手改；CI 检查生成结果没有漂移。

模块：identity、auth、settings、audit、idempotency、catalog、order、payment、ledger、promo、commission、giftcard、subscription、node、fleet、usage、notify、support、content、appearance、webhook、report、security、access、reseller、behavior、clientlog、realtime。各模块拥有哪些表见 [docs/architecture.md](docs/architecture.md) 第 4 节。

### 数据约束

约束类的规则放在库里，业务状态机与编排放在 Go service 里：

- NOT NULL、CHECK（状态枚举、金额非负、订单金额恒等式、库存与额度上限等）、UNIQUE、外键能加就加；
- 账本、审计、订阅事件、签发流水等表只追加：触发器拒绝改删，运行角色也收回 UPDATE / DELETE / TRUNCATE；
- 账本每笔交易提交时（DEFERRABLE 约束触发器）检查借贷配平、单一币种；
- 支付回调按 `(provider_id, provider_event_id)` 唯一，重放只记一笔账。

两个数据库角色：`pandora_owner` 是库属主，只用来跑迁移；服务以 `pandora_app` 运行，不是超级用户、不是表属主，权限由 `panel/deploy/configure-app-role.sql` 收窄。

## 仓库结构

| 路径 | 内容 |
|---|---|
| `panel/` | 面板：用户端、管理后台、订阅分发、计费、节点编排、审计 |
| `panel/cmd/pandora/` | 唯一的可执行入口 |
| `panel/internal/pkg/`、`app/`、`module/` | 基础设施、子命令与装配、业务模块（见上文「模块与分层」） |
| `panel/db/migrations/` | goose 迁移：前面是各模块的基线，之后是增量，嵌入 `pandora migrate`；数量与最大号以目录为准 |
| `panel/tools/` | `depguardgen`（生成 depguard 规则）、`refactorcheck`（800 行守卫与纯挪动比对）、`perfseed`（性能测试造数）、`clashrulesgen`（从上游规则仓库生成 Clash Meta 模板的内联规则） |
| `panel/tests/` | 端到端脚本（`*_e2e.sh`，对着新二进制跑）与数据层不变量 `invariants.sql` |
| `panel/frontend/` | 面板前端（React + TypeScript + Vite，管理后台与用户端双入口），构建后经 `make frontend-embed` 嵌入 `panel/web/` |
| `panel/web/` | 前端的 `go:embed` 嵌入点：public 与 admin 在根 `/` 下发各自的入口；仓库只存占位入口，由 `make frontend-embed` 覆盖 |
| `panel/dev/` | 开发数据基座（`docker-compose.yml`：PostgreSQL 18 + Redis 8）与环境变量样例 `.env.example` |
| `panel/deploy/` | 发布包构建、安装与升级、nginx 与 HTTPS 边缘、systemd 单元、备份与恢复、巡检脚本，以及它们的桩测试；运维手册 `RUNBOOK.md` |
| `proto/`、`nodeapi/` | 节点协议的 protobuf 源文件（buf）与生成的 Go 代码（单独的 Go module，panel 与 pdnd 用 replace 引用） |
| `pdnd/` | Pandora node（pdnd / pandora-native）：NativeCore 协议入站、认证、路由、用户与流量 |
| `pdnd/kernel/`、`pdnd/internal/` | NativeCore 自研数据面 |
| `pdnd/core/` | 编排层抽象（转发、计数、限速、证书、设备密钥）与 mieru；没有第三方内核的兼容层 |
| `pdnd/release/` | Linux amd64/arm64 构建、能力矩阵一致性检查、运行时验收、节点模拟器 `nodesim` |
| `docs/` | 设计稿与专题文档（见文末「相关文档」） |
| `.githooks/`、`.gitleaks.toml` | 提交前密钥扫描：clone 后执行 `git config core.hooksPath .githooks` 启用，需先装 gitleaks；未装时拒绝提交 |
| `.github/workflows/` | CI，各管什么见下文「验证状态与门禁」 |
| `AGENTS.md`、`.agents/`、`.amp/services.yaml` | 给 AI 编码代理（Amp）的说明与环境：根 `AGENTS.md` 是全局约定与红线，`panel/`、`panel/frontend/`、`pdnd/` 下各有一份子项目约定；`.agents/rules/` 是按路径加载的模块约定，`.agents/skills/` 是验证与常用流程，`.agents/setup` 准备 orb 的开发环境，`.amp/services.yaml` 声明前端假后端 |
| `tests/subscription-e2e/` | 订阅渲染端到端矩阵：面板渲染的订阅交给真客户端内核，经本地 NativeCore 实连（CI 的 `subscription-e2e.yml`） |
| `tests/node-upgrade/` | 节点在线升级演练：真面板的收敛给三台真节点下发升级（CI 的 `node-upgrade.yml`，见下文「回归测试」） |
| `tools/watch/` | 外部探测站：跑在 Amp Box 上，从生产机外面看面板与节点正不正常，状态翻转时推值班告警（[tools/watch/README.md](tools/watch/README.md)） |
| `tools/deploy-timing/` | 只读统计面板部署耗时（[tools/deploy-timing/README.md](tools/deploy-timing/README.md)） |

本地快照不含 `.env`、密钥、私钥和编译产物（二进制、`node_modules`、`dist`）。

### 源码与运维的边界

这个仓库是产品：任何人下载后，填上自己的域名就能部署。所以仓库里只有三样东西——

- **代码**；
- **模板**：只含占位符，例如 nginx 模板里的域名写成 `__PANDORA_DOMAIN__`、后台路径写成 `__PANDORA_ADMIN_PATH__`，安装时从 `/etc/pandora/` 下的配置填入；
- **自动化测试**：检查代码对不对，和被测代码放在一起，只用虚构数据（测试夹具里的密钥都是新生成的假值），不进入发布物。

每一套部署自己的值都在安装时产生，不进仓库：对外地址由部署者在首装时给出，主密钥、两把 JWT 密钥、数据库与 Redis 口令、后台路径前缀由安装器（`install.sh`）首装生成。

维护者操作自己服务器的东西（一次性运维脚本、安装日志、真实服务器地址）不进仓库。密钥有两道闸门，规则都是 `.gitleaks.toml`：提交前的 gitleaks 钩子（见上表 `.githooks/`）扫暂存区，CI 的 `gitleaks.yml` 扫全部历史。

## panel：面板

### 已实现功能

用户端（Customer）：

- 注册、登录、找回密码、密码策略；登录和改密页有密码显示按钮。
- 15 分钟访问令牌 + refresh cookie，用户端会话 30 天；改密时保留当前会话、吊销其余会话。
- 套餐浏览、订阅购买、续费、换套餐（看报价）、流量包、余额抵扣；订单与支付结果；订阅链接、线路预览与换新链接。
- 工单创建、查看、回复与撤回。
- 邀请返利；佣金转余额、提现申请。
- 站内信、通知偏好；事务类通知锁定。
- 实时推送：`GET /v1/events`（SSE），数据变了页面自己刷新。

管理后台（Admin）：

- 仪表盘：收入、用户、订单、订阅、节点、流量、工单统计；收入调整；趋势；节点 / 用户流量排行。
- 用户（含批量建用户、风控与 IP 归属地）、套餐、订单、优惠券、礼品卡、支付渠道、待复核佣金与提现。
- 服务器与节点（gRPC 接入、一键安装命令、会话状态）、权限组、路由、在线设备与设备数限制。节点入站证书缺省由节点端自动向 Let's Encrypt 申请并续期（要节点机的 80 端口），也可以手填节点机上已有证书的路径（见 docs/node-certificates.md）。
- 公告、知识库、主题、Webhook、工单、审计日志、降级开关。
- 后台权限只分有和没有：是管理员就能做全部后台操作；会话绝对寿命 7 天、空闲 2 小时退出；管理后台路径是安装时生成的高熵串。

前端在 `panel/frontend`，2026-09-23 起按设计稿从零重写、2026-09-26 完成；换栈时不换前端，接口的 JSON 形状保持不变。发布包构建时把前端嵌入二进制，public 与 admin 的 `/` 分别下发用户端与管理后台；仓库里 `panel/web/` 只存占位入口。

运维：加密备份（age）、本地封条与 WebDAV 异地签名清单、保留策略、恢复脚本、巡检告警，都在 `panel/deploy/`（`backup-postgres.sh`、`verify-backup.sh`、`restore-postgres.sh`、`healthcheck.sh`），排障见 [panel/deploy/RUNBOOK.md](panel/deploy/RUNBOOK.md)。

### 本地开发

开发只需要 Go（`go.mod` 的版本）、Node 22.18+ 与 Docker（数据基座用）。命令都在 `panel/` 下执行，`make help` 列出全部目标。Amp 的 orb 里这些由 `.agents/setup` 装好，`dev/.env` 也已生成，「第一次用」的 `cp` 一步可以跳过。

第一次用：

```bash
cd panel
cp dev/.env.example dev/.env   # 把各处 CHANGE_ME 换成随机串（URL-safe；连接串里的口令要与对应口令项一致）
make up                        # 起开发数据基座：PostgreSQL 18 + Redis 8（只绑 127.0.0.1:5433 / 6380）
make migrate                   # pandora migrate up
```

`dev/.env` 被 git 忽略；`make migrate / serve / worker` 先把它导进环境再 `go run ./cmd/pandora`，`deploy/psql.sh` 也读它。开发模式（`PANDORA_ENV=development`）直接以库属主 `pandora_owner` 跑，不建 `pandora_app`。

日常：

```bash
make serve             # 用户端 :9000、后台 :9001、节点 gRPC :9443
make worker            # 队列与定时任务
make migrate-status    # 迁移状态
make down              # 停数据基座（保留数据卷）；make logs 看日志
make test              # Go 单测（-race）；要数据库的 *_pg_test.go 读 PANDORA_TEST_DATABASE_URL，没设就跳过
make test-pg PKG=./internal/module/order/...   # 在数据基座上真跑连库的测试（先 make up；不给 PKG 就是全部）
make vet
make invariants        # 数据层不变量 tests/invariants.sql（要先 make up、make migrate）
make frontend-check    # 前端：npm ci + lint + typecheck + vitest + 双入口构建
make frontend-embed    # 构建前端并同步进 web/{admin,customer}
```

建管理员（口令从标准输入读）：

```bash
read -rsp '密码：' p && echo && printf '%s\n' "$p" | (set -a && . ./dev/.env && set +a && go run ./cmd/pandora admin create --email admin@example.test --password-stdin); unset p
```

分层规则改了模块目录（加模块、加子包）后，重新生成 depguard 配置并跑 lint：

```bash
go run ./tools/depguardgen
go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0 run ./...
```

没有 Docker 时，`make up` 与要数据库的测试都跑不了；跳过不等于通过，以 CI 为准。前端只看页面时可以不起后端：`cd frontend && npm run dev:admin`（或 `dev:customer`）用内置的假后端。前端依赖里的图标库 `@hugeicons-pro` 走私有源，`npm ci` 要令牌 `HUGEICONS_NPM_TOKEN`（见 `panel/frontend/AGENTS.md`）。

### 端口

| 端口 | 用途 |
|---|---|
| 127.0.0.1:9000 | 用户端 HTTP（`http.public.addr`）；生产必须绑回环，前面是 nginx |
| 127.0.0.1:9001 | 后台 HTTP（`http.admin.addr`）；同上 |
| `/run/pandora/ops.sock` | 本机运维套接字（`http.ops.socket`，不是端口）：只有 root 与面板账号连得上，`pandora fleet` 用；缺省不开，生产由 `pandora-serve` 的服务单元打开 |
| :9443 | 节点 gRPC（`grpc.node.addr`），对公网开放，面板自己终结 mTLS，不经 nginx |
| 80 / 443 | nginx：80 跳 443（ACME 验证除外），443 反代用户端与后台 |
| 127.0.0.1:9080 | nginx 的本机回环运维入口（安装与巡检的收尾验证走它） |
| 5433 / 6380 | 开发数据基座的 PostgreSQL / Redis（`panel/dev/docker-compose.yml`）；生产机上它们是系统服务 |

## pdnd：NativeCore 节点端

一个二进制承载全部协议。协议名单只有一份 `nodeapi/protocols/protocols.json`，节点端的能力矩阵与面板的协议 schema 都读它，现在 16 个：

`anytls, http, hysteria2, juicity, mieru, naive, shadowsocks, shadowtls, socks, trojan, tuic, vless, vmess`，以及自研的实验协议 `hy3, fless, fraw`（后台新建时缺省不列，已有节点的校验、下发、订阅照常）。

两端对得上由测试保证：面板 `node/protocol` 的 `schema_test.go` 核对 schema 与名单逐项对应；pdnd 的 `--self-check` 核对注册表与名单，CI 还钉着能力个数。

### 分层

pdnd 缺省的数据面内核是 NativeCore（`pdnd/kernel`、`pdnd/internal`），另有可选的 V6 外部内核（细节见 `pdnd/AGENTS.md`）；NativeCore 承载上述 16 个协议，含 mieru(TCP/UDP)、juicity(TCP/UDP)。没有兼容层：xray-core / sing-box 的兼容内核与 `-tags compat` 构建已于 2026-10-14 删除（产品定：不支持第三方节点端），`pdnd/core` 只剩内核抽象与 NativeCore 复用的 mieru 适配。xray-core 等第三方实现只出现在互操作测试里；sing-box 不进 pdnd 的任何二进制（含测试），CI 与 `release/build.sh` 都会检查。

内核实现统一的用户热更新契约 `UpsertUsers`。

### fail closed

NativeCore 不支持的组合直接失败，没有回落。本地配置文件按严格解码读，写了已删除的 `native_only` 等未知字段会拒绝启动；面板下发的节点配置也不再带 `kernel`。

### 能力矩阵

能力矩阵可在不读取面板配置、也不启动监听器的情况下查询：

```bash
./pandora-native --capabilities
```

面板应把这份 JSON 作为节点编排前的能力协商结果；未在矩阵中验证的组合必须提示管理员。矩阵会发布 `socks4`、`socks4a` 与 `http-forward`。

### 已覆盖的协议与传输

- VLESS `command=UDP` 覆盖 TCP、WebSocket、HTTP Upgrade、gRPC 以及 XHTTP stream/packet 传输；数据报通过统一 DataPlane 路由并计入用户流量，不回落到第三方内核。
- Trojan UDP ASSOCIATE 使用原生地址 / 长度 / CRLF 帧转发并计量。
- VMess 覆盖原生 gRPC（h2c、TLS+h2）与 XHTTP 流、packet-up/reconnect 模式（HTTP/2、HTTP/3）。
- Juicity 已接入 NativeCore 的原生 QUIC / 认证 / TCP / UDP 数据面。
- `socks` 入站原生支持 SOCKS4、SOCKS4a、SOCKS5 CONNECT 和 SOCKS5 UDP ASSOCIATE；`http` 入站支持 HTTP CONNECT 与正向 GET。代理认证绑定面板下发的用户 UUID，未授权请求失败关闭。
- REALITY + XHTTP（TCP/H1/H2/H3）具备 NativeCore 端到端回环；外部客户端互操作状态见“验证状态与门禁”。


## 构建

```bash
cd panel && go build ./...          # 或 make build，产物在 panel/bin/pandora
cd pdnd  && go build -o pdnd .
```

Go 版本按各自 `go.mod` 的 go 指令，CI 与发布构建都装这个精确版本；手头的 Go 更新时加 `GOTOOLCHAIN=go<go.mod 版本>`，结论才与 CI 一致。

pdnd 的 Linux x64/ARM64 发布包用 `pdnd/release/build.sh`，生成带 SHA-256 的 `manifest.json`。Ubuntu runner 的 race/vet 与双架构构建门禁见 `.github/workflows/pandora-native.yml`。Windows / macOS 交叉构建不能替代真实 Linux race。

## 部署

第一次装、想照着一步一步做的，看 [上手教程](docs/quickstart.md)；本节是参考说明。

一条命令装完。只有一种装法：裸机部署，`install.sh` 把面板装成 systemd 服务，PostgreSQL、Redis、nginx 用系统包。面板要独占一台机器：系统 nginx 的 80、443 归它（80 端口的默认站点也是它的），节点 gRPC 另占 9443。不提供 Docker / Compose / 1Panel 装法；已装了 1Panel、宝塔或别的站点的机器没有合适的装法，另开一台。

目标机器：Debian 12–14 / Ubuntu 22.04–26.04（x86_64 或 aarch64）、systemd、root，外加 `curl` 与 `openssl`；安装器用 apt 装好 PostgreSQL 18（PGDG 源）、发行版的 `redis-server`（要求 6.0 以上）、nginx 与 age。

### 1. 一条命令装（GitHub Release）

```bash
curl -fsSL https://github.com/shiheishan/pandora/releases/latest/download/get.sh | sudo bash
```

`get.sh` 依次：

1. 检查平台（Linux x86_64 / aarch64）、root 权限与依赖（`curl`、`tar`、`gzip`、`sha256sum`）；
2. 解析版本（`PANDORA_VERSION` 或 GitHub `releases/latest` 跳转，不调 API）；
3. 下载对应架构的 `.tar.gz` 与 `.sha256` 并核对；
4. 解到 `/opt/pandora-release/<版本>/`（先临时目录再改名；同版本已存在时用发布的 `.manifest.sha256` 与目录内 `SHA256SUMS` 核对，一致则复用，不一致则停下、不覆盖）；
5. 运行包内 `deploy/install.sh`，环境变量原样传入（安装器八步见第 3 节）。

首装会问：面板对外地址（`https://域名` 或 `https://公网IPv4`，不带端口与路径；直接回车用本机公网 IPv4；不合规在动手前停下；节点连面板的 gRPC 主机缺省取该地址的主机部分）；第一个管理员的邮箱与口令（口令不回显，直接回车跳过，之后用收尾提示里的命令手工建）。`curl … | sudo bash` 时脚本是从管道读进来的，`get.sh` 会把终端接给 `install.sh` 提问；没有终端（ssh 未带 `-t`、cloud-init、CI）且未设 `PANDORA_ASSUME_YES=1` 或 `PANDORA_PUBLIC_BASE_URL` 时会停下并给出两种写法；设了 `PANDORA_ADMIN_EMAIL` 却用 `curl … | bash` 时也会停下，提示先下载 `get.sh` 再运行（`install.sh` 要从标准输入读口令，管道模式下标准输入是脚本本身）。

无人值守时变量要写在 `sudo` 后面（`sudo` 默认不把调用者的环境变量带过去）：

```bash
curl -fsSL https://github.com/shiheishan/pandora/releases/latest/download/get.sh \
  | sudo PANDORA_ASSUME_YES=1 PANDORA_PUBLIC_BASE_URL=https://panel.example.test bash
```

无人值守同时建第一个管理员：`install.sh` 从标准输入读一行口令，而 `curl … | bash` 时标准输入就是脚本本身，所以先下载 `get.sh` 再运行：

```bash
curl -fsSLo get.sh https://github.com/shiheishan/pandora/releases/latest/download/get.sh
read -rsp '管理员口令：' pw && echo
printf '%s\n' "$pw" | sudo PANDORA_ADMIN_EMAIL=admin@example.test PANDORA_ASSUME_YES=1 \
  PANDORA_PUBLIC_BASE_URL=https://panel.example.test bash get.sh
unset pw
```

其余开关（`PANDORA_GRPC_PUBLIC_HOST`、`PANDORA_SKIP_NGINX`、`PANDORA_ACME*`、`PANDORA_SYSTEMD_HARDENING`）见 `install.sh` 头注释。

升级：再跑同一条 `curl … | sudo bash`；取到新版本按升级走（停服 → 升级前全量备份 → 换程序 → 迁移 → 起服务）；同一版本再跑也会走一遍幂等的升级流程。

指定版本、fork：`curl … | sudo PANDORA_VERSION=v1.2.3 bash`（用来装预发布或某个新版本；**不能用来回退**：装旧版本会走升级流程把旧程序换上去，而迁移不会自动降级，旧程序会跑在新库结构上。回退按 `panel/deploy/RUNBOOK.md` 先恢复升级前备份或回退迁移，再装旧包）；带连字符的预发布标签（如 `v1.3.0-rc.1`）不会出现在 `latest`，只能这样装；`PANDORA_REPO=<owner>/<repo>` 从 fork 装（缺省 `shiheishan/pandora`）。

`get.sh` 不自动删旧版本目录；`/opt/pandora-release` 下 `v*` 目录超过 3 个时会打印删除命令。

核对来源：`.sha256` 与包同源，只防下载损坏；防篡改用 `gh attestation verify` 核对 GitHub Actions 出的来源证明（两个架构包、`get.sh`、`SHA256SUMS` 均有）；`install.sh` 运行时再按包内 `SHA256SUMS` 逐文件核对，并拒绝不归 root 或别人可写的目录。

```bash
curl -fsSLO https://github.com/shiheishan/pandora/releases/download/v1.2.3/pandora-panel_v1.2.3_linux_amd64.tar.gz
gh attestation verify pandora-panel_v1.2.3_linux_amd64.tar.gz --repo shiheishan/pandora \
  --signer-workflow shiheishan/pandora/.github/workflows/release.yml --source-ref refs/tags/v1.2.3
sudo mkdir -p /opt/pandora-release/v1.2.3
sudo tar -xzf pandora-panel_v1.2.3_linux_amd64.tar.gz -C /opt/pandora-release/v1.2.3
sudo bash /opt/pandora-release/v1.2.3/pandora-panel_v1.2.3_linux_amd64/deploy/install.sh
```

须先安装 `gh` 并 `gh auth login`。`--signer-workflow` 与 `--source-ref` 限定证明必须由这个仓库的 `release.yml` 在该版本标签上签出，别的分支、别的 workflow 签的不算。核过后直接用这份已核对的包装（上面最后三行，解到 root 独占的目录，安装器才肯装），不要再经 `get.sh` 重新下载：发布后附件仍可能被替换，重新下载的就不是核过的那份。`get.sh`、`SHA256SUMS` 也可同样核对。

发版是自动的：`dev` 上的 CI 跑完后，`.github/workflows/auto-release.yml` 用 `.agents/skills/release/release.sh` 挑出过了发版绿灯闸的最新提交，把 `main` 快进到它并打 `v<年>.<月>.<Unix 秒>` 标签（开关是 `dev` 上 `.github/auto-release.env` 的 `AUTO_RELEASE`）。推标签触发 `.github/workflows/release.yml`：构建 amd64 / arm64 包、出来源证明、建 Release；标签提交必须已在 `main` 上，否则 workflow 拒绝；带连字符的标签发成预发布。之后由面板机拉取签名的升级认领、自动升级生产，结果经回执写回标签，`release-watch.yml` 兜底查卡住和没人接的版本；细节见 release skill。`release.yml` 的手动触发（`workflow_dispatch`，输入版本号，缺省 `v0.0.0-dryrun`）只演练构建，产物在该次 run 的 artifact 里，不建 Release；手动触发要等 `release.yml` 进了 `main`（GitHub 的限制），之后可用 `gh workflow run release.yml --ref <分支>` 演练任一分支。

### 2. 从源码打包

在有 Go、Node 22.18+/npm、GNU tar、curl 的机器上（不需要是目标机器）：

```bash
cd panel && ./deploy/build-release.sh /path/to/dist
```

`build-release.sh` 先跑 `make frontend-embed` 把前端嵌进二进制（没有 npm 即失败），再按 `go.mod` 固定的 Go 版本交叉编译。默认同时出 amd64 与 arm64 两份；`PANDORA_VERSION=v1.0.0` 指定版本号，不给就取 `v*` 标签或提交号。每个架构产出一个目录和同名 `.tar.gz`（附 `.sha256` 与 `.manifest.sha256`）：

| 内容 | 说明 |
|---|---|
| `bin/pandora` | 面板单二进制 |
| `pdnd-dist/` | 两个架构的节点端，节点一键安装时由面板下发 |
| `geoip/ip2region_v4.xdb` | IP 归属地离线库（构建时按固定提交下载并核对 SHA-256） |
| `deploy/` | 安装与运维脚本、`config.example.yaml`、`secrets.env.example`、nginx 与 PostgreSQL 配置、`configure-app-role.sql`、`RUNBOOK.md`、systemd 单元 |
| `SHA256SUMS` | 全量校验和；安装器先核对它 |

丢到目标机，解到与 `get.sh` 相同的布局（`/opt/pandora-release/<版本>/`）再运行安装器：

```bash
scp pandora-panel_<版本>_linux_amd64.tar.gz root@目标机:/root/
ssh -t root@目标机 'mkdir -p /opt/pandora-release/<版本> \
  && tar -xzf /root/pandora-panel_<版本>_linux_amd64.tar.gz -C /opt/pandora-release/<版本> \
  && bash /opt/pandora-release/<版本>/pandora-panel_<版本>_linux_amd64/deploy/install.sh'
```

安装器拒绝从不归 root 或别人可写的目录安装（防止有人塞一份假的进来），所以包要放在 root 独占的目录下；归档里的属主与权限已经按这个要求打好。

无人值守：`sudo PANDORA_ASSUME_YES=1 PANDORA_PUBLIC_BASE_URL=https://panel.example.test bash <发布目录>/deploy/install.sh`。

### 3. 安装器做什么

脚本分八步，任一步失败即停，并说清停在哪、怎么恢复：

1. 装系统依赖，核对 Redis 版本；
2. 建用户 `pandora` 与目录；
3. 准备 PostgreSQL 18 集群；
4. 升级时停服并做升级前全量备份（`/var/backups/pandora/`）；
5. 首装生成 `/etc/pandora/{config.yaml,secrets.env,deploy.env}` 与备份加密密钥，调 PostgreSQL 参数，给 Redis 写口令与 pandora 配置块（`noeviction`、AOF 每秒刷盘、不做 RDB、禁 FLUSHALL / FLUSHDB）；
6. 建库角色（`pandora_owner`、`pandora_app`）→ 换程序到 `/opt/pandora`（上一版留作 `bin/pandora.prev`）→ 以属主角色 `pandora migrate up` → 用 `configure-app-role.sql` 收窄 `pandora_app`；迁移失败不起服务；
7. 装 systemd 单元并启动 `pandora-serve`、`pandora-worker`、`pandora-health.timer`，查两个 `/readyz` 与 worker 心跳，在 ufw / firewalld 上放行 80、443、9443；
8. 建第一个管理员（终端里现场问邮箱与口令，不回显；无人值守只打印该跑的命令），配 HTTPS 边缘（证书 → 渲染 nginx → 续期 timer，`deploy/edge-tls.sh`）。

三条硬约束：

1. **幂等**。三个配置文件首装生成、升级不改：里面是随机生成的密钥，重写一次就再也解不开封存的字段了。
2. **升级前自动全量备份**；迁移失败时上一版程序与备份路径都会打印出来。
3. **不替你造管理员**。

### 4. 装完

装完会打印后台地址（路径是安装时生成的高熵串，泄露等同暴露入口），之后用 `sudo /opt/pandora/deploy/admin-url.sh` 重看。

| 是什么 | 在哪 |
|---|---|
| 程序与脚本 | `/opt/pandora/bin/pandora`、`/opt/pandora/deploy/` |
| 配置 | `/etc/pandora/config.yaml`（非秘密，`root:pandora` 0640）；`secrets.env`（服务的连接串、主密钥、JWT 密钥）；`deploy.env`（部署脚本用的超级用户口令、迁移连接串、后台路径前缀，root 0600） |
| 日志 | `/var/log/pandora/serve.log`、`worker.log`（进程自己滚动）；巡检 `/var/log/pandora/health.log` |
| 备份 | `/var/backups/pandora/`；备份解密私钥 `/etc/pandora/backup-age.key`，要另存到别处 |
| systemd | `pandora-serve`、`pandora-worker`；timer：`pandora-backup`、`pandora-health`、`pandora-tls-renew` |

```bash
systemctl status pandora-serve pandora-worker           # 状态
journalctl -u pandora-serve -n 100                      # 启动与崩溃
tail -f /var/log/pandora/serve.log                      # 运行日志
sudo /opt/pandora/deploy/psql.sh                        # 进库（超级用户）
sudo /opt/pandora/deploy/backup-postgres.sh             # 立刻做一份加密备份；每日：systemctl enable --now pandora-backup.timer
sudo /opt/pandora/deploy/edge-tls.sh status             # 面板 HTTPS 证书
```

`pandora admin …` 要用服务的身份和秘密跑：

```bash
sudo systemd-run --pipe --quiet --uid=pandora -p EnvironmentFile=/etc/pandora/secrets.env /opt/pandora/bin/pandora admin list
```

管理员账号：

- 第一个管理员在首装时建（见上文「首装会问」）；网页上没有建管理员的入口。之后再加：上面的写法把子命令换成 `admin create --email <邮箱> --password-stdin`（口令经管道给，写法同 RUNBOOK 第 2 章「管理员进不来」的重置口令）；已有账号设为管理员用 `admin grant --email <邮箱>`，撤销用 `admin revoke --email <邮箱>`。
- 改口令：后台左下账号菜单「修改密码」，成功后这个账号的全部后台会话（含当前）退出，用新口令重新登录。管理员口令至少 12 位，同时含字母和数字。
- 忘了口令：管理员不能走用户端的找回密码，在服务器上 `admin reset-password`（见 RUNBOOK 第 2 章），会吊销全部会话并清掉登录失败暂停。
- 换邮箱：后台不能改自己的邮箱。用新邮箱 `admin create` 一个管理员，登录确认后再 `admin revoke` 旧账号。

nginx 只反代用户端与后台的 HTTP；节点 gRPC（9443）由面板直接对外。模板 include 的真实来源 IP 信任表 `/etc/pandora/cloudflare-realip.conf` 不存在时，渲染器写一份**不信任任何代理**的默认文件：nginx 只认 TCP 对端，客户端自己填的 `CF-Connecting-IP` / `X-Real-IP` 一律不采信。站点在 Cloudflare 后面（橙色云）时，渲染后再写入 Cloudflare 的官方网段并重载；升级重新渲染不会覆盖这个文件，Cloudflare 调整网段时重跑同一条命令即可：

```bash
/opt/pandora/deploy/update-cloudflare-realip.sh && nginx -t && systemctl reload nginx
```

节点接入：后台建服务器后生成一次性安装命令（`curl -fsSL '<面板地址>/pdnd/install.sh' | sudo bash -s -- --panel '<gRPC 主机>:9443' --ca-sha256 'sha256:<指纹>' --token '<令牌>'`），节点按 CA 指纹钉住面板、用令牌经 gRPC 换来客户端证书。没划进权限组的节点不服务任何人。

排障按症状查 [panel/deploy/RUNBOOK.md](panel/deploy/RUNBOOK.md)。

### 回归测试

安装链的回归测试是 `panel/deploy/` 下的 `*_mock_test.sh`、`*_static_test.sh` 等：把 systemctl、apt、psql 等换成桩，不需要目标机器（个别项要 root 或 PostgreSQL，只在 CI 里跑），随 CI 的 `panel-deploy.yml` 跑。真机上的首装与原地升级要一台全新的 Linux 机器，发版时按需验证（release skill）。

在 Linux 开发环境的仓库根目录运行 `bash tests/node-upgrade/run.sh`，可[演练节点在线升级](tests/node-upgrade/README.md)：真实面板的收敛给三台真实节点下发升级，检查升级前的连接能否持续传输、新连接是否失败、流量与计费是否对得上。

### 上线前检查

隐藏的后台路径挡不住公网扫描；来源、速率和端口最终要在云防火墙、安全组和反向代理层收住。

1. 只开放 80、443 与节点 gRPC 端口（9443）；
2. PostgreSQL、Redis 与面板的 HTTP 端口只绑回环，不对外；
3. 管理路径再加一层 IP 白名单、二次验证或 VPN 入口；
4. 注册、登录、订阅、工单接口配置限速与挑战策略；
5. 把备份解密私钥另存到机器之外；
6. 不把密钥、`/etc/pandora/` 下的文件、私钥和真实备份地址写进仓库。

## 验证状态与门禁

状态标记沿用项目约定：FACT 有命令或源码直接证明；INFERENCE 是基于证据的判断；UNKNOWN 尚缺验收证据。静态对齐、进程存在或 HTTP 200 不等于功能验收。

### 已有证据（FACT）

**CI 门禁**：各 workflow 管什么、改了什么要等哪个结论、PG 用例不许跳过，一律以 `.agents/skills/verify/SKILL.md` 为准，这里只列名字（数字和 job 清单一改就过时）：

- `panel-newstack.yml`：golangci-lint 与 depguard 漂移检查；PostgreSQL 18 + Redis 上的 `go test ./...`（含迁移往返）；新二进制上的 e2e（`panel/tests/*.sh`）与节点通道 e2e（gRPC 节点模拟器冒烟、到期、真 pdnd 删人断线）。
- `panel-frontend.yml`：前端的 lint（eslint + knip）、类型检查与单测，只跟 `panel/frontend` 走。
- `panel-smoke.yml`：真前端构建嵌入后的契约、前端 schema 对新二进制真实响应的冒烟，加 Playwright 浏览器购买路径。
- `panel-deploy.yml`：部署脚本的桩测试、Redis 加固块的多版本检查、PG18 上的角色与授权。
- `pandora-native.yml`：pdnd 门禁、NativeCore 与面板协议对齐、双架构发布构建（ARM64 race 跟着 dev 的推送跑，发版时由 release.yml 的绿灯闸核对）。
- `nodeapi.yml`：buf lint、格式、生成无差异、`buf breaking`。
- `go-vulncheck.yml`：Go 依赖漏洞扫描（只报告）。
- `subscription-e2e.yml`：订阅渲染端到端矩阵（`tests/subscription-e2e/`）。
- `gitleaks.yml`：用 `.gitleaks.toml` 扫全部历史里的密钥与部署专属值，另跑旧名守卫和说明体检。每个 PR 和每次推送到 `dev`、`main` 都跑。
- `panel-candidate.yml`：`dev` 上会出 Release 的推送先编好候选发布包，出包时直接用。
- `rollback-compat.yml`：回滚目标版本的程序能不能接手这一版迁移后的库；不兼容就发不出去。
- `upgrade-drill.yml`：改到安装、升级脚本时，在一次性机器上真装真升，核起不来的新版会自动回滚。
- `node-upgrade.yml`：节点在线升级演练（`tests/node-upgrade/`）。
- `tools-watch.yml`：外部探测站 `tools/watch` 的单测与构建。
- `perf-compare.yml`：手动触发的性能改前改后对比。
- `cache-gc.yml`：每天清一次 Actions 缓存。
- 发版流水线：`auto-release.yml`（挑提交、推 `main` 与标签、交给升级）、`release.yml`（推 `v*` 标签时构建、出来源证明、建 Release）、`panel-receipt.yml`（读升级回执、写结果标签）、`release-watch.yml`（查卡住和没人接的版本）。

CI 结果以 GitHub Actions 为准。单独推送工作分支不触发 CI；要在合入前跑检查，开一个指向 `dev` 的 PR（草稿也行）。新建或更新 PR、推送到 `dev` 时按改动路径跑检查；推送到 `main` 只跑 `gitleaks.yml`。

- **仓库守卫**（随 `go test ./...`）：panel 与 pdnd 两道 800 行守卫（`panel/tools/refactorcheck/linelimit_test.go`、`pdnd/linelimit_test.go`）；panel 已没有行数豁免，pdnd 只豁免 fork 来的 reality 代码。
- 2026-09-23 起 workflow 默认 `shell: bash`（`-eo pipefail`）。在此之前 `go test … | tee` 的失败会被 `tee` 吞掉，**那之前的 race 绿灯不能当证据**。

**历史证据**（早期快照，不等于当前代码）：

- 2026-09-26：旧栈 `main` 上三组 workflow 全绿（run `36230330995` / `36230331009` / `36230331011`）。
- 2026-08-11：pdnd 在 Linux amd64 隔离目录通过外部 Xray 的 REALITY+XHTTP+H3 互操作测试（`TestExternalXrayVLESSXHTTPH3Interop`），Xray 客户端互操作覆盖 REALITY+XHTTP/H1、H2 与普通 TLS+XHTTP/H3。
- 2026-08-11：在远端旧快照上完成隔离 WebDAV + PostgreSQL 18 备份恢复演练（HTTPS 上传、签名 manifest、SHA-256、Age 加解密、全新实例恢复），RTO 约 2 秒。
- 更早：Debian x86_64 完整 race 与 13 协议逐项测试曾通过。

### 未关闭的门禁（UNKNOWN）

- **新安装脚本的真机端到端**：`install.sh` 首装与原地升级、nginx、LE IP 证书、systemd、加密备份、节点一键安装与 gRPC 接入已在全新测试机上跑通（P8，10-14），`build-release.sh` 含打包归档的整条构建也已在 Linux 上跑过。没覆盖到的：没有用真客户端连节点测数据面。
- 用户端各视口没有浏览器矩阵；后台只支持 ≥960 宽度。
- REALITY+XHTTP/H3 的独立公网第三方客户端端点验证；amd64 外部 Xray 测试不能替代。
- 16 个协议的全部传输组合与独立客户端协议矩阵。
- ARM64：CI 原生门已通过，安装式 ARM64 运行仍 UNKNOWN；交叉编译或静态 ELF 检查不能替代。
- 实时推送：Redis 断线重连、慢消费者不阻塞，在真实负载下的表现。
- 真实支付、通知外发的独立验收。
- WebDAV 在新栈上的真实远端恢复演练。

## 当前进度

| 项 | 状态 |
|---|---|
| 方向 | 后端已换成主流技术栈（见「架构」与 [docs/architecture.md](docs/architecture.md)）；新栈直接替换旧栈，没做数据迁移与兼容期 |
| 换栈 | P0–P7 完成（2026-10-13）：全部模块在单二进制 `pandora` 上；旧栈代码、旧迁移、旧部署脚本与旧 CI 已删；安装脚本改为单二进制直装；e2e、前端冒烟与 Playwright 购买路径都对新二进制跑。真机安装验证 10-14 完成 |
| 生产 | 已在运行。生产只读，改动一律走代码 → `dev` → `main` → Release；面板机自动拉取新版本升级，启动检查没过就自动回滚（见上文「部署」的发版一段） |
| 发版 | 自动发版：`dev` 上过了绿灯闸的提交就发，一次只有一版在路上；版本号 `v<年>.<月>.<Unix 秒>`，只往前走；全部版本见 GitHub Releases |
| 分支 | 工作分支合入开发主线 `dev`，CI 触发条件见上文「CI 门禁」；`main` 只由发版流程快进，并打 `v*` 标签 |
| 前端 | `panel/frontend` 不换，接口 JSON 形状保持不变；鉴权改为短期 access 令牌 + refresh cookie |
| 客户端登录（CLIENT-AUTH） | 2026-10-05 移出主线，专心做面板：设备码登录与设备签名的实现代码、发布门禁脚本和 8 个 `pandora-*` 命令在 tag `archive/client-auth`；三份冻结设计稿和两个从未应用的迁移也一并存档在该 tag，以后做客户端时从那里取 |

## 路线图

换栈分步走，每步的内容与完成标准见 [docs/architecture.md](docs/architecture.md) 第 17 节：

| 步 | 内容 | 状态 |
|---|---|---|
| P0 | 设计定稿 | 完成 |
| P1 | 骨架：`pandora` 单二进制、基础设施包、asynq、goose、lint 与 CI | 完成 |
| P2 | 鉴权与用户：identity、auth、settings、audit、idempotency；refresh；前端令牌改造 | 完成 |
| P3 | 交易：目录、订单、支付、账本、优惠、佣金、礼品卡（decimal） | 完成 |
| P4 | 订阅：订阅模块、订阅链接渲染、到期与配额任务 | 完成 |
| P5 | 节点：gRPC 双向流 + mTLS，pdnd 客户端改造 | 完成：CI 上 gRPC 节点模拟器冒烟（200 用户 5 节点零 5xx）、到期 e2e、真 pdnd + sing-box 删人断线全绿 |
| P6 | 其余模块：证书、通知、工单、内容、外观、插件、报表；实时推送 | 完成 |
| P7 | 切换与删旧：安装脚本改单二进制与 Redis，删除旧代码与旧迁移，重写文档 | 完成（10-13）；真机安装验证 10-14 随 P8 完成 |
| P8 | 换栈后的性能与占用优化 | 第一轮测试完成（10-14，5000 用户、200 台）：空载固定约单核 4.6%、每台服务器约单核 0.05%；到期突发、真节点名单应用正常；面板重启重连 200 台约 30 秒、订阅拉取 2 核约 50 次/秒饱和。测出的四个瓶颈已优化合入（10-14）；之后的性能改动过同机性能闸门（`panel/tests/perf/gate/`、`pdnd/tests/perf/gate/`） |

## 许可证

整个仓库（panel 与 pdnd）按 GNU General Public License v3.0 发布，全文见根目录 [LICENSE](LICENSE)。

pdnd 本来就必须如此：发布物链接 GPL-3.0 的 mieru 与 sagernet/sing。

fork 进来的第三方代码保留各自的许可证：`pdnd/internal/reality/`（MPL-2.0）与 `pdnd/internal/realityquic/`（MIT），见各目录的 LICENSE，两者都与 GPL-3.0 兼容。

图标：前端用的 Hugeicons Pro（`@hugeicons-pro/*`）是付费图标，按 [Hugeicons Pro 授权协议](https://hugeicons.com/license-agreement) 使用，不在 GPL-3.0 范围内。仓库里只按名字引用图标，不含图标源文件；发布包里图标只以编译后的形式嵌在面板程序中。自己构建前端需要有自己的 Hugeicons Pro 授权（装依赖要令牌），否则请换成 MIT 协议的免费包 `@hugeicons/core-free-icons`；不得把 Pro 图标的 SVG 或包内容另行分发。

IP 归属地数据：[IP Geolocation by DB-IP](https://db-ip.com)（DB-IP Lite 城市库与 ASN 库，[CC BY 4.0](https://creativecommons.org/licenses/by/4.0/)，面板机上由 `deploy/update-geoip.sh` 下载发布包钉住的那一版，不随仓库分发）；ip2region 离线库（Apache-2.0，随发布包）。


## 相关文档

- [docs/quickstart.md](docs/quickstart.md)：上手教程，从买服务器到测试用户买到套餐、连上节点。
- [docs/architecture.md](docs/architecture.md)：换栈的设计全文（技术选型、模块与表属主、鉴权与会话、钱、节点通道、任务、配置、分步计划与产品结论）。
- [docs/node-certificates.md](docs/node-certificates.md)：节点入站证书（缺省自动申请，也可以手填节点机上的证书路径）。
- [docs/node-ddns-relay.md](docs/node-ddns-relay.md)：节点的可信前置（PROXY protocol）写主机名，给 IP 会变的 DDNS 中转机用。
- [panel/tests/perf/README.md](panel/tests/perf/README.md)：多机的容量测试（要自备机器）；改前改后的对比用 `.github/scripts/bench-compare.sh` 与两套闸门的本机方式（[面板](panel/tests/perf/gate/README.md)、[节点端](pdnd/tests/perf/gate/README.md)），在 orb 里或经手动触发的 `perf-compare.yml` 在 GitHub runner 上跑。
- 不留待办清单（仿 Amp 团队）：有想法、有问题就开一个线程去做，要等日子的给线程设一次性日程。前后端接口以代码为准：后端看各模块 `panel/internal/module/*/handler`，前端看 `panel/frontend/src/core/api.ts` 与各页面的 `api.ts`。
- [pdnd/release/README.md](pdnd/release/README.md)：NativeCore Linux 发布与运行时验收。
- [panel/deploy/RUNBOOK.md](panel/deploy/RUNBOOK.md)：已装面板的排障手册（按症状分章，巡检告警逐条有对应章节）。
