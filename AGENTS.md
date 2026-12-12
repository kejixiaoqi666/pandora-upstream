# Pandora Panel

Xboard 类代理订阅面板（`panel/`）加自研 NativeCore 节点端（`pdnd/`）。项目全貌与部署看 `README.md`，设计依据看 `docs/architecture.md`。

- 面板前端在 `panel/frontend`（React + TypeScript + Vite），构建产物嵌入 `panel/web`，由面板在根 `/` 下发。
- 说明和代码对不上时以代码为准。说明里写到的路径、`make` 目标、`npm run` 脚本、skill 名与规则的 globs 由 CI 的说明体检（`.github/scripts/docs-check.sh`）守着。

## 技术栈

- Web 框架 gin；数据库访问 GORM + PostgreSQL 18；缓存、限流、会话用 Redis（go-redis）；队列与定时任务 asynq；配置 viper；日志 zap + lumberjack。
- 鉴权：JWT（短期访问令牌）+ Redis 里的会话（可吊销）。
- 节点端 ↔ 面板：gRPC 双向流 + protobuf，mTLS 做加密与认证。
- 钱：decimal（Go 用 shopspring/decimal，库里 NUMERIC），不用浮点。
- 迁移：goose 版本化 SQL，每个都有 Down。
- 每个请求带 req_id（`X-Request-ID`，没有就生成），写进日志、错误响应、gRPC 元数据和队列任务。
- 每个接口单独定义请求与响应 DTO，不把数据库模型直接序列化出去。

## 取舍原则

- 成熟的第三方库或标准做法能解决的，不自己写；不为理论上的性能优势引入自研协议、自研格式。
- 可维护性和安全不为性能让步；认证、权限、钱、密钥相关的做法不能比现在弱。改动量大小不是取舍理由。
- 性能优化要有测出来的瓶颈，带同机改前改后的数字，有退化不合。Go 基准用 `.github/scripts/bench-compare.sh`；端到端用两套闸门（`panel/tests/perf/gate/`、`pdnd/tests/perf/gate/`），在 orb 里跑或手动触发 `perf-compare.yml`；共享虚拟机噪声大，先用同一提交跑两遍量噪声，只比相对变化。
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
### 什么时候问用户（xiaobai 12-12 定：能证明安全的程序自己做，不能证明安全的程序自己挡住，只有要接受不可逆损失的才找他）

每件事先归进下面三档之一，skill 里的「先问」「点头」都按这三档读，对不上时以这里为准：

- **直接做，做完报结果**：合进 `dev`、改仓库里的代码、脚本、文档与规则；推个人插件和 skill 并重新加载；重新部署探测站这类工具（改它们的 Box secret 与 webhook 地址也算）；开、换 webhook 宿主线程；只读看生产；加、改定时复查；按已定流程走的发版、升级、回滚（含升级脚本自己的自动回滚、可验证的迁移、节点的自动排除与恢复）。动钱任务的规则卡也不停下等确认。
- **程序直接拒绝，没有放行按钮**：绕过健康闸、强升异常机器、关安全检查（如绕过夜间判定）、跳过备份或迁移对账、不带计划直接 `deploy.sh upgrade`；带不在事务里的迁移（`NO TRANSACTION`）的版本没有专项验证就不上线（`release.sh` 判「迁移升级：不上线」，在开发项目改成能上的）。被拒了就改代码或走正规入口，不换写法绕。
- **等本人按钮确认**（运维项目里的 prod-guard 插件弹框，只认 xiaobai 本人点，绑定那一条命令与它带的版本、参数；他不在就先 notify_user，再把确认框留着等他，不超时、不自动放行）：手改生产数据（余额、订单等，走 data-repair skill）；确定会丢数据的回滚或恢复旧备份（要退迁移的回滚）；永久删生产配置、删远端标签或 Release，或改凭据与权限边界（运维项目的密钥、环境变量、项目设置）。

另外两种在对话里问，不走按钮：产品规则没定、猜错就白做的（已定的直接做；工程取舍按上面的原则自己定并说明理由）；外部贡献者的 PR 合不合（pr-intake skill）。

## 规则文件

- 模块、页面、迁移、部署脚本、测试的约定在 `.agents/rules/`，文件头的 `globs:` 写着管哪些路径；读、改或用 `cat`、`head` 打开匹配的文件时自动加载：@.agents/rules/*.md
  - 一份规则整份加载，所以按子领域拆小、globs 落到用得上它的那几个文件：一个模块的规则分成总则（globs 是整个模块，只放锁序、状态口径这类全模块共用的，带一张「哪一节在哪份」的索引）和若干 `<模块>-<子领域>.md`（globs 写到 service、repo 里的具体文件）。单份超过 10 KB、或 globs 宽到改无关代码也加载时就该拆；拆的时候正文原样搬，引用它的规则、skill、文档同步改。
- 写法与叫法：Go 看 `docs/style/go.md`，前端看 `docs/style/frontend.md` 与 `docs/style/display.md`，界面词与代码名对照看 `docs/glossary.md`。


## 照样板做

重复的改动照一个已经做好的样板来，先读样板和它的规则文件，再动手。

| 要做什么 | 照什么做 |
|---|---|
| 新模块的 handler / service / repo | `panel/internal/module/reseller/model/model.go`、`panel/internal/module/reseller/repo/repo.go`（唯一用 GORM）、`panel/internal/module/reseller/service/service.go`（`New` 与 `Deps` 端口）、`panel/internal/module/reseller/handler/handler.go`（DTO 与路由）；装配在 `panel/internal/app/wire.go`；加完跑 `go run ./tools/depguardgen`，并把模块名归进 `.agents/skills/release/release.sh` 守护期清单的 `GUARD_FULL_MODULES`（碰认证、钱、节点）或 `GUARD_SHORT_MODULES`（其余），没归档的按满守算 |
| PG 用例 | `panel/internal/module/reseller/service/service_pg_test.go`，规矩见 `.agents/rules/panel-pg-tests.md` |
| 给已有表加一列 | `panel/db/migrations/00216_reseller_telegram_url.sql`；取号 `bash .agents/skills/new-migration/scripts/next-number.sh`，做法见 new-migration skill |
| 后台页面 | `panel/frontend/src/admin/screens/marketing/`：`Coupons.tsx` 加同目录的 `queries.ts`、`schemas.ts`、`logic.ts` 与 `*.test.ts`；假后端 `panel/frontend/dev/mock/admin/marketing.ts` |
| 用户端页面 | `panel/frontend/src/customer/screens/referral/`：`index.tsx` 加 `queries.ts`、`schemas.ts`、`logic.ts`、`referral.test.ts` |

## 生产环境

- 生产只读、改东西走代码（用户 2026-12-10 定，仿 Amp 团队）：巡检只读账号 `pandora-ro` 的连接凭据在开发项目 `xiaobai/pandora` 和运维项目 `xiaobai/pandora-ops` 里都有，所以开发线程能自己用 `connect.sh ro` 看生产，把改动一路跟到确认生产没事（verify skill「合进 dev 之后」）。root 的钥匙、生产后台管理员、节点机与 Komari 的凭据只在运维项目（同一个仓库，基准分支 `main`）：升级、回滚、节点升级与重装只由发版流水线、告警开的一次性值班线程、节点轮次线程在运维项目里做，开发线程要回滚就用 create_thread 在运维项目开一次性线程（prod-ops「在哪个项目里做」）。外部贡献者的 PR 在没有项目 secret 的 `xiaobai/pandora-pr` 里审（pr-intake skill）。
- 生产上只看不改（用户 2026-11-30 定）：改动一律走代码 → `main` → Release → 发布脚本，机器上别的业务一律不碰。连生产、巡检、升级、回滚与手动救火的做法和红线都在 prod-ops skill。

## 协作

- 改代码前先读根目录的 `LESSONS.md`（错题本），记法写在它开头。
- 修缺陷先复现再改（用户 2026-12-12 定）：动代码之前，先用一个测试或命令在出问题的入口上跑出错误结果，并看到它失败；改完再跑同一个，看到它通过。复现不了就说明原因和改用的检查。做法细则见 engineering-rigorously skill 的 bug-fix playbook。
- 拆给子代理或别的线程之前，先定好接口、数据结构、迁移（开发时用占位号，合入前由写迁移的一方定号，见 new-migration skill）和要改的文件。并行时同一个文件只归一路；共享文件（公共类型、路由表、proto、迁移）先单独做完再分。
- 写代码的模型不审自己的改动（用户 2026-12-08 定）：承重改动（认证、权限、钱、迁移、节点通道、安装发版与生产脚本、密钥与安全防护）合进 `dev` 前调一次 oracle 工具（GPT-6.3 Astra）审一轮；普通改动不审，跑本地检查和测试就合。怎么判断承重、oracle 用不了怎么办见 reviewing-changes skill。
- Ship 按钮跑的交付步骤在 `.agents/ship.md`（只有这一份：项目设置里的 Ship 提示只写「读这个文件照做」，改流程只改文件）。PR 描述末尾单独一行 `Amp-Thread-ID: <本线程链接>`；提交里的同名尾注由 `.githooks/prepare-commit-msg` 补，不用手写。

## 常驻任务与自动化

设定时任务、webhook、插件，或改常驻线程的流程时照这四条（xiaobai 2026-12-11 定，依据 Amp 文档的线程、定时任务、自动化与插件 API）：

1. 重复跑的定时任务默认 `run_mode: fresh`，每次开新线程，不叫醒同一个旧线程。跨次要记的状态放仓库或面板机（标签、文件、库），不靠聊天记录；提示写全，新线程只读提示就能做。一件活给自己设的一次性等待（如升级线程守护期结束时的 `deploy.sh wait`）不算。
2. 只是知会的消息（「没事」「看着正常」、什么都不改变的复查结果）不发给常驻线程，只发要它决定或动手的。
3. 告警与通知先在插件代码里过滤：自测、自己恢复的不叫醒 AI；真要干活就用 `createThread` 开新线程做，不在常驻线程里做。
4. 线程收尾（用户 2026-12-11 定；skill 里说「照根 AGENTS.md 线程收尾」的都指这一条）：线程干完就停在那里，归档、收起由用户自己处理。干完的线程不留着接无关的活，常驻线程同样，无关的活交给新线程。
   - 只有定时任务的运行（fresh 日程开的子线程，如报错分组、每日巡检、节点轮次的运行）这一次什么事都没有（没开线程、没告警、没改动、没要人处理）时，写完报告用 `update_thread` 的 `archived: true, keep_child_threads: true` 归档自己。为续下一次而改宿主日程不算改动。
   - 其余线程一律不自动归档，也不用 `snooze` 收起自己或别的线程：改代码的线程（含修 CI、修报错、外部 PR 的跟进线程）、发版运行、升级线程、值班线程、审查子线程、pr-intake 的线程、有发现的定时运行都一样。改代码的线程合进 `dev` 后停着等升级线程发来「已在生产」的通知，收到并照 verify skill「合进 dev 之后」核完再停下。
   - 挂着 CI 订阅、日程，或在等人回答的线程本来就不动；执行失败的同样留着让人看见。
   - 去重和「有没有人在做」不靠「线程没归档」判断（干完的线程现在多半没归档）：按建线程的时间、线程的 `agentState`、还没跑的日程，或标签（git 标签、线程标签）判断，各 skill 写明了具体判据。

### 职责划分（xiaobai 12-12 定，所有自动入口共用）

xiaobai 管的是面板与节点端（pdnd）的代码：机器坏了归机器负责人，程序坏了归开发。告警、报错分组、工单、值班、节点轮次这些自动入口都先按下表分类，只把归开发的交给开发（开修复线程、notify_user）；不归开发的只记一句「不归开发：<现象>」（状态页、报告里），不开修复线程、不改配置、不通知、不当作要 xiaobai 决定的事。

| 现象 | 归开发吗 |
|---|---|
| 节点服务器关机、断网、线路故障、欠费停机 | 否 |
| 管理员在后台把节点参数、套餐填错 | 否 |
| 面板把正确的参数生成了错误的配置 | 是 |
| 错误配置让程序直接崩溃（该拒绝并报清错误） | 是 |
| 新版本让节点起不来、反复崩溃、连接质量下降 | 是 |
| 面板机磁盘被无关文件占满、机器内存被别的进程吃光 | 否 |
| 面板程序的日志、备份、内存无限增长 | 是 |
| 支付渠道、邮件、上游服务自己故障 | 否 |
| 外部故障恢复后程序没有正确补偿（到账、续费、重发） | 是 |
| 余额、账本、订单、订阅对不上 | 是 |
| 退款、催单、个人网络、使用咨询的工单 | 否（客服） |

判不出来时允许一次只读归因调查：确认不归开发就照上面记一句停下；确认是代码就走完复现、修复、测试、发版、生产验证。发布期间的安全暂停与必要的自动回滚照旧，不因为原因可能在机器上就不停。

## 仓库约定

- 分支分三级（用户 2026-11-30 定），日常怎么走、什么时候先开 PR 见 verify skill「从工作分支到 dev」：
  - **工作分支** `<类型>/<短名>`（feat、fix、docs、ci、chore；一个任务一条，从最新的 `origin/dev` 切）：自己的随便提交、推送、改写历史、强推、删，不用问；别的线程的和 `dependabot/**` 不动。
  - **`dev`**（开发主线）：本地检查过了，rebase 后普通推送合进去，不用问；合完等 `dev` 上这次推送的 CI 绿才算完成，红了往前加提交修。推完就用 `create_github_subscription` 订阅这次推送提交的 CI（`filter_kind` ci、`automatic` true、`branch` dev、`commit_sha` 填推的提交），结果回来绿了照 verify skill「合进 dev 之后」第 0 步（自动发版开着由 GitHub Actions 发，关着开发版运行）、红了修。
  - **`main`**（只在这里打发版标签）：只由 release skill 的 `release.sh ship` 快进并打标签，别的推法一律不用。
  - `dev`、`main` 禁止强制推送、改写历史、删除，没有例外，问了也不行：几个线程同时推，强推会冲掉别人的提交。GitHub 规则集 `protect-main-dev` 兜底；推送被拒就 fetch、rebase 再普通推送，不想办法绕。
- panel 与 pdnd 是两个独立的 Go module：面板是 `github.com/aegispanel/aegis`，pdnd 沿用旧名 `github.com/aegispanel/nodeagent`。
- 全仓库用 LF，只有 `*.ps1` 用 CRLF（`.gitattributes`）。
- 只删注释或只改名、不改行为的全仓批量提交，登记在 `.git-blame-ignore-revs`。
- 单个 .go 文件不超过 800 行（含测试）。豁免只有 fork 来的 `pdnd/internal/reality/**`、`pdnd/internal/realityquic/**`（保持上游的文件划分以便合上游）。守卫是 panel 的 `tools/refactorcheck/linelimit_test.go` 与 pdnd 的 `linelimit_test.go`；超限按主题拆分，不加豁免，改豁免表要用户授权。

## 红线：仓库公开

- 仓库只放产品，不写入任何具体部署的值：服务器 IP、域名、后台路径前缀、密钥、从生产导出的数据。提交说明、PR、issue 同样不写。
- 测试夹具只用虚构数据，模板只含占位符。
- 闸门有两道，规则都是 `.gitleaks.toml`：提交前 `.githooks/pre-commit` 用 gitleaks 扫暂存区（没装 gitleaks 也拒绝提交）；CI 的 `gitleaks.yml` 扫全部历史。
- gitleaks 命中必须停下处理，不绕过钩子。扫描不与提交、推送串在同一条命令里。
- 口令只经 stdin 或 0600 文件传，不出现在命令行参数、输出和记录里。

## 开发环境（Amp orb）

- 环境由 `.agents/setup` 准备（可重复执行）：与 CI 同版本的 Go 与 Node、gitleaks、`core.hooksPath=.githooks`、`panel/dev/.env`、依赖缓存，起数据基座、迁移开发库、灌种子数据，并在 `~/.config/amp/AGENTS.md` 写一段 orb 内的用法（真面板、假后端、端口、种子账号）。缺工具时先重跑它；要加工具就改它并提交。orb 睡醒时 `.agents/resume` 把数据基座拉起来。
- 数据基座是 `panel/dev/docker-compose.yml`（PostgreSQL 18 与 Redis 8，只绑 `127.0.0.1:5433` / `6380`）；orb 里另叠 `panel/dev/docker-compose.orb.yml`（fsync=off，只求快）。本机用时在 `panel/` 下 `make up`，用完 `make down`。
- 前端依赖里的 `@hugeicons-pro` 走私有源，令牌是 Amp 项目 secret `HUGEICONS_NPM_TOKEN`。没有它 `npm ci` 会失败，前端的 lint、typecheck、vitest、构建只能以 CI 为准。
- `git worktree` 和别的整份仓库副本建在仓库目录外（`/tmp/<名字>`），不建在 `.amp/in/orb-backup/` 或仓库里别处：在仓库里的副本中读文件，Amp 会把副本的 AGENTS.md 和规则再加载一遍。
- `go build` / `go test` / `go vet` 不与 `npm ci` 并发：`node_modules` 里的 flatted 带 Go 包，并发时 go 假失败。
- CI 只以 GitHub Actions 为准。orb 里跑不了的（要 root 的真 nginx 部署测试、全量 `-race`、真机客户端互通）交给 CI，在结论里写明哪些是 CI 验的。
