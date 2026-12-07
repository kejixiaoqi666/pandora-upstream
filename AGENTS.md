# Pandora Panel

Xboard 类代理订阅面板（`panel/`）加自研 NativeCore 节点端（`pdnd/`）。项目全貌与部署看 `README.md`，设计依据看 `docs/architecture.md`。

- 面板前端在 `panel/frontend`（React + TypeScript + Vite），构建产物嵌入 `panel/web`，由面板在根 `/` 下发。
- 项目代码是根本，这份说明、`.agents/rules/` 与 skill 都为做成项目服务：说明和代码对不上时以代码为准；说明顺手能改就改，不强制（几个线程并行时说明文件最容易冲突）。说明里写到的路径、`make` 目标、`npm run` 脚本、skill 名与规则的 globs 由 CI 的说明体检（`.github/scripts/docs-check.sh`）守着。

## 技术栈

- Web 框架 gin；数据库访问 GORM + PostgreSQL 18；缓存、限流、会话用 Redis（go-redis）；队列与定时任务 asynq；配置 viper；日志 zap + lumberjack。
- 鉴权：JWT（短期访问令牌）+ Redis 里的会话（可吊销）。
- 节点端 ↔ 面板：gRPC 双向流 + protobuf，mTLS 做加密与认证。
- 钱：decimal（Go 用 shopspring/decimal，库里 NUMERIC），不用浮点。
- 迁移：goose 版本化 SQL，每个都有 Down。
- 每个请求带 req_id（`X-Request-ID`，没有就生成），写进日志、错误响应、gRPC 元数据和队列任务。
- 每个接口单独定义请求与响应 DTO，不把数据库模型直接序列化出去。

## 取舍原则

- 先看需求，再找现成方案：成熟的第三方库或标准做法能解决的，不自己写。不为理论上的性能优势引入自研协议、自研格式或额外的复杂度。
- 方案看四件事：可维护性、安全、用户体验、性能。可维护性和安全不为性能让步。新代码照样防明显退化（N+1、全表扫描、无界并发、每请求多余的往返）；性能优化要有测出来的瓶颈，带同机改前改后的数字，有退化不合。三层手段都不需要测试机：Go 基准用 `.github/scripts/bench-compare.sh`；端到端用两套闸门（`panel/tests/perf/gate/`、`pdnd/tests/perf/gate/`）的本机方式，在 orb 里跑或在 GitHub 上手动触发 `perf-compare.yml`；共享虚拟机噪声大，先用同一提交跑两遍量噪声，只比相对变化。多机的绝对容量与真网络下的表现要自备机器，用法与限制见各自的 README。
- 安全不让步：认证、权限、钱、密钥相关的做法不能比现在弱。
- 改动量不是取舍理由；也不为「以后可能用到」提前做抽象或通用化。
- 换掉一种做法就删掉旧的，不留长期双轨。

## 架构规矩（新代码必须满足）

1. **分层**：handler 只做参数绑定与校验、调 service、写响应；service 放业务规则和事务边界；repository 是唯一使用 GORM 的地方。handler、中间件不碰数据库。
2. **模块边界**：每张表只有一个属主模块；别的模块要数据，调属主模块的 service，不直接读写别人的表；模块之间不循环依赖。面板是一个进程（serve / worker / migrate 等子命令），不为了「看起来模块化」拆进程、拆包。
3. **迁移与 DDL**：迁移是 goose 版本化 SQL，每个都有 Down，确实不可逆的写明原因；不用 GORM AutoMigrate。CI 跑 up → down → up。会锁大表、失败代价高的 DDL 写清预检、超时和失败后怎么回滚。
4. **数据约束进数据库**：NOT NULL、CHECK、UNIQUE、外键能加就加；钱和余额的变动走只追加的账本。
5. **回归普通**：错误、响应、日志、配置、鉴权各只有一套统一做法；用社区里最常见的写法，不发明新机制。
6. **不留死代码**：没有调用方的代码、只剩测试在用的函数、被替换的旧做法，当场删掉，不注释掉、不留着备用。守卫：golangci 的 unused、`.github/scripts/deadcode.sh`（panel、pdnd，忽略表 `<module>/.deadcode-ignore`）、前端 knip（`npm run lint`）。

分层和模块边界用 golangci-lint 的规则（如 depguard）钉住，不写自研的源码扫描测试。

## 交互

- 交互用中文，代码注释用中文。
- 某一步不需要用户参与时，就继续往下做，把进度说明和下一步操作放在同一条消息里。只有三种情况停下来问：没有用户就无法继续时；要做破坏性操作之前，包括删除数据，以及修改本仓库以外的任何东西；要动 `main` 之前。分支上哪些不用问、哪些禁止，见「仓库约定」。
- 工程取舍按上面的原则自己定并说明理由；产品规则交用户定。

## 在哪里找约定

- 子项目的通用约定在子目录的 `AGENTS.md`：`panel/AGENTS.md`（分层、事务、错误、日志、钱）、`panel/frontend/AGENTS.md`（CSP、相对路径、依赖）、`pdnd/AGENTS.md`（构建边界、能力矩阵）。
- 各模块、页面、迁移、部署脚本的约定在 `.agents/rules/`，文件头的 `globs:` 写着管哪些路径，读到匹配的文件时自动加载：@.agents/rules/*.md
- 用 shell（`cat`、`rg`、`git diff`）读代码不一定触发加载。要改或审某个目录前，按下面的对照先读对应的规则文件；给子代理或别的线程写任务说明时，把规则文件的路径写进去。改了代码不强制同步改规则文件：说法过时了以代码为准，要改就单独提交，免得和并行的线程冲突。
  - `panel/internal/module/<名>/` → `module-<名>.md`（security、access、reseller、fleet、usage、webhook 也各有一份）。合在一份里的：order、ledger、commission、promo 在 `module-order.md`；identity、auth 在 `module-identity.md`；content 在 `module-content.md`；report、audit 在 `module-report-audit.md`。另有 `module-node-protocol.md`（`node/protocol/`）、`subscription-render.md`（`subscription/render/` 与 pdnd 的 gRPC 帧、Host 比较）。
  - 面板其余：handler、`httpx`、`ratelimit`、`route` → `panel-http.md`；repo → `sql-performance.md`；`db/migrations/` → `panel-migrations.md` 与 `sql-performance.md`；`*_pg_test.go`、`testkit` → `panel-pg-tests.md`；`cmd/`、`internal/app/`、`config`、`jobs` → `panel-app.md`；`dbbackup` → `pkg-dbbackup.md`；`tests/` → `panel-e2e.md`；`deploy/` → `deploy-scripts.md`；`web/` → `panel-web.md`；`tools/refactorcheck/` → `tools-refactorcheck.md`。
  - 前端 `panel/frontend/`：`src/core`、`src/shell` → `frontend-core.md`；`src/admin`、`src/customer` 的顶层文件 → `frontend-shells.md`；`src/ui`、`src/styles`、`src/showcase` → `frontend-ui-styles.md`；`src/customer/` → `customer-kit.md`；后台页面 `src/admin/screens/<区>/` → `screens-admin.md` 加 `screens-admin-<区>.md`（nodes 还有 `screens-admin-nodes-routing.md`）；用户端页面 `src/customer/screens/` → `screens-customer.md` 加 `screens-customer-{subs,payment,account,support}.md`；`dev/` 与假后端测试 → `frontend-mock.md`；`tests/smoke/` → `frontend-smoke.md`；`tests/browser/` → `frontend-browser-e2e.md`。
  - pdnd：`kernel/`、`core/mieru/`、`route/` → `pdnd-kernel.md`；`node/`、`panel/`、`main.go` → `pdnd-node-panel.md`；fork 来的 `internal/reality`、`internal/realityquic`、`internal/nativewire/*` → `pdnd-forks.md`。
  - `proto/`、`nodeapi/` → `cross-module-contracts.md`。
  - `panel/**` 与 `pdnd/**` 都带上 `redesign-2026-10-16.md`（后台设计稿还原与套餐改造的跨模块口径）。
  - 动钱的代码另加 `money-checklist.md`（动钱代码自查清单，动手前逐条对照）：order、ledger、commission、promo、giftcard、payment、usage，subscription 的计费部分（续费、叠加、换套餐、配额、送流量、重置、节点授权），node 的授权、删除退款预检、流量入账与链式倍率，`dbbackup`，pdnd 的流量上报（`node/report*.go`）。
- 写法与叫法：Go 写法见 `docs/style/go.md`，前端写法与显示规范见 `docs/style/frontend.md`、`docs/style/display.md`，界面词与代码名对照见 `docs/glossary.md`。
- 做法类的说明是 skill（`.agents/skills/`）：验证与等 CI 用 verify，CI 红了用 ci-triage，写迁移用 new-migration，后台加设置项用 add-setting，依赖与工具链用 deps-upgrade，改订阅渲染用 subscription-e2e，页面验证用 flow-walk 与 ux-review，orb 里起真面板用 dev-server，看生产、发布到生产与回滚用 prod-ops，承重墙改动合入前审查用 pre-merge-review，发版用 release，修脏数据用 data-repair。

## 照样板做

重复的改动照一个已经做好的样板来，先读样板和它的规则文件，再动手；有 skill 的按 skill 走。

| 要做什么 | 照什么做 |
|---|---|
| 新迁移 | new-migration skill（取号、样板、往返自证） |
| 后台设置项 | add-setting skill |
| 新模块的 handler / service / repo | `panel/internal/module/reseller/model/model.go`、`panel/internal/module/reseller/repo/repo.go`（唯一用 GORM）、`panel/internal/module/reseller/service/service.go`（`New` 与 `Deps` 端口）、`panel/internal/module/reseller/handler/handler.go`（DTO 与路由）；装配在 `panel/internal/app/wire.go`；加完跑 `go run ./tools/depguardgen` |
| PG 用例 | `panel/internal/module/reseller/service/service_pg_test.go`，规矩见 `.agents/rules/panel-pg-tests.md` |
| 后台页面 | `panel/frontend/src/admin/screens/marketing/`：`Coupons.tsx` 加同目录的 `queries.ts`、`schemas.ts`、`logic.ts` 与 `*.test.ts`；假后端 `panel/frontend/dev/mock/admin/marketing.ts` |
| 用户端页面 | `panel/frontend/src/customer/screens/referral/`：`index.tsx` 加 `queries.ts`、`schemas.ts`、`logic.ts`、`referral.test.ts` |
| 改订阅渲染 | subscription-e2e skill |
| 在 orb 里起真面板、一键登录、看日志 | dev-server skill |

## 生产环境

- agent 经 SSH 连生产面板机（凭据是 Amp 项目 secret `PROD_SSH_HOST`、`PROD_ROOT_SSH_KEY`、`PROD_ROOT_SSH_PASSPHRASE`），做法在 prod-ops skill：`connect.sh` 连上，`check.sh` 只读巡检，`deploy.sh` 跑 `panel/deploy/upgrade.sh` 升级与回滚。
- 生产上只看不改（用户 2026-11-30 定）：改动一律走代码 → `main` → Release → 发布脚本，发布后盯着、不健康就回滚。对生产发版、要退迁移的回滚、改数据、删东西先问用户；机器上别的业务一律不碰。手动救火要记运维记录并事后补成代码。

## 协作

- 改代码前先读根目录的 `LESSONS.md`（错题本），记法和升进规则文件的条件写在它开头。
- 先调查再拆：先读代码，定好接口、数据结构、迁移（开发时用占位号，合入前最后一次 rebase 时由写迁移的一方定号，见 new-migration skill）、要改的文件，再动手或分给子代理、别的线程；这些不留给接手的一方定。
- 并行时同一个文件只归一路。共享文件（公共类型、路由表、proto、迁移）先单独做完再分。
- 收回别人的改动后自己读 diff、跑 build 与测试，不只信转述。
- 普通改动免独立审查，自己读 diff、跑本地检查就合。承重墙改动（认证、权限、钱、迁移、节点通道、安装与发版脚本、密钥处理）合入前走 pre-merge-review skill：派一个 GPT 审查，只审一轮、只找致命问题；致命问题修完就合，小建议记进 `docs/backlog.md`，不返工、不再审。
- 动手前不停下等确认（包括动钱任务的规则卡）：产品规则已定的直接做；真没定的，按「交互」那几种情况问。

## 仓库约定

- 分支分三级（用户 2026-11-30 定），做法见 verify skill「从工作分支到 dev」：
  - **工作分支**（`<类型>/<短名>`，类型用 feat、fix、docs、ci、chore；一个任务一条，从最新的 `origin/dev` 切）：开发都在这里做。自己的工作分支完全放开，提交、推送、改写历史、强制推送、删分支都不用问用户。别的线程的工作分支和 `dependabot/**` 不动。
  - **`dev`**（开发主线）：日常单线程改动通过本地检查后，rebase 到最新的 `origin/dev` 直接合进 `dev`，不必先开 PR 让 CI 在分支上跑一遍；改动大、几个线程碰同一块代码、或本地跑不了要先看 CI 的，才开 PR（指向 `dev`，可以是 draft）等 PR 上的 CI 全绿再合（推工作分支本身不跑 CI，只有 PR 与 `dev`、`main` 的推送跑）。合 `dev` 不用问，做完在回复里说明；合进去以后等到 `dev` 上这次推送的 CI 结论才算完成，红了往前加提交修。`dev` 只往前加：禁止强制推送、改写历史、删除，没有例外，也不是问了就能做（几个线程同时往 `dev` 推，强推会冲掉别人的提交）。
  - **`main`**（最终版本，发版只在 `main` 上打标签）：把 `dev` 合进或推到 `main`、打标签、发 Release 都先问用户（release skill）。`dev` 上 CI 全绿也不自动合进 `main`；一次同意只管说到的那些提交，不延伸到之后的。`main` 同样禁止强制推送和删除。
  - `dev`、`main` 的禁止强制推送和删除由 GitHub 规则兜底：规则集 `protect-main-dev`，没有例外名单，对管理员和 Amp 同样生效，工作分支不在规则里。往这两个分支的推送被远端拒绝时不想办法绕，fetch、rebase 后再用普通推送。
- panel 与 pdnd 是两个独立的 Go module：面板是 `github.com/aegispanel/aegis`，pdnd 沿用旧名 `github.com/aegispanel/nodeagent`。
- 全仓库用 LF，只有 `*.ps1` 用 CRLF（`.gitattributes`）。
- 只删注释或只改名、不改行为的全仓批量提交，登记在 `.git-blame-ignore-revs`。
- 单个 .go 文件不超过 800 行（含测试）。豁免只有 fork 来的 `pdnd/internal/reality/**`、`pdnd/internal/realityquic/**`（保持上游的文件划分以便合上游）。守卫是 panel 的 `tools/refactorcheck/linelimit_test.go` 与 pdnd 的 `linelimit_test.go`；超限按主题拆分，不加豁免，改豁免表要用户授权。
- 前端（`panel/frontend`）`src/` 下单个 ts、tsx、css 不超过 500 行，测试、story 与 `dev/` 不超过 800 行（生成的 `dev/mock/admin/node-schemas.ts` 除外）；文件名组件大驼峰、hook `useX`、其余小写短横线。守卫是 `panel/frontend/tests/layout.test.ts`，已经超的登记在 `panel/frontend/tests/layout-pending.json`，只许变少；超限按主题拆分。

## 红线：仓库公开

- 仓库只放产品，不写入任何具体部署的值：服务器 IP、域名、后台路径前缀、密钥、从生产导出的数据。提交说明、PR、issue 同样不写。
- 测试夹具只用虚构数据，模板只含占位符。
- 闸门有两道，规则都是 `.gitleaks.toml`：提交前 `.githooks/pre-commit` 用 gitleaks 扫暂存区（没装 gitleaks 也拒绝提交）；CI 的 `gitleaks.yml` 扫全部历史。
- gitleaks 命中必须停下处理，不绕过钩子。扫描不与提交、推送串在同一条命令里。
- 口令只经 stdin 或 0600 文件传，不出现在命令行参数、输出和记录里。

## 开发环境（Amp orb）

- 环境由 `.agents/setup` 准备（可重复执行）：按 `panel/go.mod` 的 go 指令装同版本的 Go（与 CI 同口径，不用加 `GOTOOLCHAIN`）、与 CI 同一大版本的 Node、gitleaks、`core.hooksPath=.githooks`、docker compose 插件、`panel/dev/.env`、Go 模块缓存、前端依赖；再起数据基座、迁移开发库、灌种子数据，并在 `~/.config/amp/AGENTS.md` 写一段 orb 内的用法。缺工具时先重跑它；要加工具就改它并提交。orb 睡醒时 `.agents/resume` 把数据基座拉起来。
- 数据基座是 `panel/dev/docker-compose.yml`（PostgreSQL 18 与 Redis 8，只绑 `127.0.0.1:5433` / `6380`），变量在 `panel/dev/.env`（被 git 忽略）；orb 里另叠 `panel/dev/docker-compose.orb.yml`（fsync=off 等，只求快）。本机用时在 `panel/` 下 `make up`，用完 `make down`；怎么跑 PG 用例与迁移往返见 verify skill。
- 真面板（serve、worker 加两个前端 vite）、一键登录 `/__dev/login`、自检 `/__dev/preflight`、端口文件 `.amp/dev-ports.json`、统一日志 `.amp/in/dev.log`：见 dev-server skill。`/__dev` 只编进 `-tags dev` 的开发构建，正式构建里没有。
- 前端依赖里的 `@hugeicons-pro` 走私有源，令牌是 Amp 项目 secret `HUGEICONS_NPM_TOKEN`。没有它 `npm ci` 会失败，前端的 lint、typecheck、vitest、构建只能以 CI 为准。
- 前端假后端（不要数据库）由 `.amp/services.yaml` 声明：`amp orb services ensure` 起用户端与后台两个，给出可分享的地址。页面验证用 orb 自带的 `agent-browser`。
- `go build` / `go test` / `go vet` 不与 `npm ci` 并发：`node_modules` 里的 flatted 带 Go 包，并发时 go 假失败。
- CI 只以 GitHub Actions 为准。orb 里跑不了的（要 root 的真 nginx 部署测试、全量 `-race`、真机客户端互通）交给 CI，在结论里写明哪些是 CI 验的。
