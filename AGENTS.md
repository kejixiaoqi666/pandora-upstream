# Pandora Panel

Xboard 类代理订阅面板（`panel/`）加自研 NativeCore 节点端（`pdnd/`）。全貌与部署看 `README.md`，设计依据看 `docs/architecture.md`。说明和代码对不上时以代码为准；说明里写到的路径、`make` 目标、`npm run` 脚本、skill 名由 CI 的说明体检（`.github/scripts/docs-check.sh`）守着。

## 技术栈

gin、GORM + PostgreSQL 18、Redis（go-redis）、asynq、viper、zap + lumberjack；前端 React + TypeScript + Vite（`panel/frontend`，产物嵌入 `panel/web`）。鉴权是短期 JWT 加 Redis 会话；节点端与面板走 gRPC 双向流 + mTLS。钱用 decimal（库里 NUMERIC），不用浮点。每个请求带 req_id（`X-Request-ID`），写进日志、错误响应、gRPC 元数据和队列任务。每个接口有自己的请求、响应 DTO，不直接序列化数据库模型。

## 取舍原则

- 成熟库或标准做法能解决的不自己写，不为理论性能自研协议或格式。
- 可维护性和安全不为性能让步；认证、权限、钱、密钥的做法不能比现在弱。改动量大小不是取舍理由。
- 性能优化要有测出来的瓶颈和同机改前改后的数字（Go 基准用 `.github/scripts/bench-compare.sh`，端到端闸门在 `panel/tests/perf/gate/`、`pdnd/tests/perf/gate/`），先跑两遍同一提交量噪声，有退化不合。
- 换掉一种做法就删掉旧的，不留双轨。

## 架构规矩

1. **分层**：handler 只绑定校验参数、调 service、写响应；service 放业务规则和事务边界；只有 repository 用 GORM。
2. **模块边界**：每张表一个属主模块，别的模块调它的 service；模块间不循环依赖。面板是一个进程（serve / worker / migrate 等子命令），不为了看起来模块化拆进程、拆包。
3. **迁移**：goose 版本化 SQL，每个都有 Down（确实不可逆的写明原因），不用 AutoMigrate；CI 跑 up → down → up。锁大表、失败代价高的 DDL 写清预检、超时和回滚。
4. **约束进库**：NOT NULL、CHECK、UNIQUE、外键能加就加；钱和余额走只追加的账本。
5. **一套做法**：错误、响应、日志、配置、鉴权各只有一套，用社区常见写法。
6. **不留死代码**：没有调用方的、只剩测试在用的、被替换的，当场删。守卫是 golangci 的 unused、`.github/scripts/deadcode.sh`（忽略表 `<module>/.deadcode-ignore`）、前端 knip。

分层和边界用 golangci-lint（depguard 等）钉住，不写扫源码的测试。

## 什么时候问用户

用中文交流，代码注释也用中文。xiaobai 12-12 定：能证明安全的程序自己做，不能证明安全的程序挡住，只有要接受不可逆损失的才找他。skill 里的「先问」「点头」都按这三档读，对不上以这里为准：

- **直接做，做完报结果**：改仓库里的代码、脚本、文档与规则并合进 `dev`；推个人插件和 skill；重新部署探测站这类工具（含它们的 Box secret 与 webhook 地址）；开、换 webhook 宿主线程；只读看生产；加、改定时复查；按已定流程走的发版、升级、回滚（含自动回滚、可验证的迁移、节点自动排除与恢复）。动钱任务的规则卡也不停下等确认。
- **程序直接拒绝，没有放行按钮**：绕过健康闸、强升异常机器、关安全检查、跳过备份或迁移对账、不带计划直接 `deploy.sh upgrade`；带 `NO TRANSACTION` 迁移且没做专项验证的版本不上线。被拒就改代码或走正规入口，不换写法绕。
- **等本人按钮确认**（运维项目 prod-guard 插件弹框，只认 xiaobai 本人，绑定那一条命令和参数；他不在就 notify_user 后留着框等，不超时放行）：手改生产数据（走 data-repair skill）；确定丢数据的回滚或恢复旧备份；永久删生产配置、远端标签或 Release；改凭据与权限边界（运维项目的密钥、环境变量、项目设置）。

只在对话里问的两种：产品规则没定、猜错就白做的（工程取舍自己定并说明理由）；外部贡献者的 PR 合不合（pr-intake skill）。

## 照样板做

重复的改动先读样板和它的规则文件再动手。

| 要做什么 | 照什么做 |
|---|---|
| 新模块的 handler / service / repo | `panel/internal/module/reseller/` 的 `model/model.go`、`repo/repo.go`、`service/service.go`（`New` 与 `Deps` 端口）、`handler/handler.go`；装配在 `panel/internal/app/wire.go`；加完跑 `go run ./tools/depguardgen`，并把模块名归进 `.agents/skills/release/release.sh` 的 `GUARD_FULL_MODULES`（碰认证、钱、节点）或 `GUARD_SHORT_MODULES` |
| PG 用例 | `panel/internal/module/reseller/service/service_pg_test.go` |
| 给已有表加一列 | `panel/db/migrations/00216_reseller_telegram_url.sql`，做法见 new-migration skill |
| 后台页面 | `panel/frontend/src/admin/screens/marketing/`（`Coupons.tsx` 与同目录 `queries.ts`、`schemas.ts`、`logic.ts`、`*.test.ts`），假后端 `panel/frontend/dev/mock/admin/marketing.ts` |
| 用户端页面 | `panel/frontend/src/customer/screens/referral/` |

## 协作

- 改代码前先读 `LESSONS.md`（错题本）。
- 修缺陷先复现再改（用户 12-12 定）：动代码前先在出问题的入口上用测试或命令跑出错误结果；改完跑同一个看到通过。复现不了就说明原因和改用的检查。细则见 engineering-rigorously skill。
- 写代码的模型不审自己的改动（用户 12-08 定）：承重改动（认证、权限、钱、迁移、节点通道、安装发版与生产脚本、密钥与安全防护）合进 `dev` 前调一次 oracle 工具（GPT-6.3 Astra）审一轮；普通改动跑完本地检查就合。细则见 reviewing-changes skill。
- 拆给子代理或别的线程前，先定好接口、数据结构、迁移和各自改哪些文件；并行时一个文件只归一路，共享文件（公共类型、路由表、proto、迁移）先单独做完。
- Ship 按钮的交付步骤只在 `.agents/ship.md`。PR 描述末尾单独一行 `Amp-Thread-ID: <本线程链接>`；提交的同名尾注由 `.githooks/prepare-commit-msg` 补。

## 生产环境

生产只读，改东西一律走代码 → `main` → Release → 发布脚本（用户 11-30、12-10 定）。开发线程可以用只读账号（`connect.sh ro`）看生产，把改动跟到确认生产没事；root 钥匙、生产后台管理员、节点机凭据只在运维项目 `xiaobai/pandora-ops`，升级、回滚、节点操作只在那里做（开发线程要回滚就在运维项目开一次性线程）。外部 PR 在没有 secret 的 `xiaobai/pandora-pr` 里审。做法与红线见 prod-ops skill。

## 常驻任务与自动化

xiaobai 12-11 定：

1. 重复的定时任务用 `run_mode: fresh`，每次开新线程；跨次要记的状态放仓库或面板机，提示写全。一件活给自己设的一次性等待不算。
   定时任务挂在固定宿主上，按开发和运维分开（xiaobai 12-12 定）：开发项目的「开发定时任务宿主」`T-01a25e3b-9b29-77dd-b240-bdb68339c75e`（报错分组也在这里），运维项目的「运维定时任务宿主」`T-01a26922-243b-76cb-b4c8-70bde28938ae`。用 `set_schedule(thread: <宿主>)` 加，一个宿主挂多条，每次运行都是宿主的子线程；要等到某天才开始的新活，也在宿主上设一次性 fresh 日程。只有依赖本线程记录的一次性等待（守护期、等 CI、核验自己的改动）留在本线程。宿主只挂日程，不接活、不归档、不 snooze。
2. 只是知会、什么都不改变的消息不发给常驻线程。
3. 告警和通知先在插件代码里过滤掉自测和自己恢复的；真要干活用 `createThread` 开新线程，不在常驻线程里做。
4. **线程收尾**：线程干完就停着，不接无关的活，不 snooze。归档只有下面两条路（12-12 起一次性线程自动归档），其余线程（发版、升级、值班、接手、核验、修复、普通开发、PR 跟进）不自动归档，由用户处理；改代码的线程合进 `dev` 后停着等「已在生产」通知，照 verify skill「合进 dev 之后」核完再停。宿主线程永不归档。
   - 定时任务的某次运行什么事都没有（没开线程、没告警、没改动、没要人处理）时，用 `update_thread` 的 `archived: true, keep_child_threads: true` 归档自己。
   - 一次性线程登记完工，由清理器归档：oracle、finder、librarian 的子线程由插件在交回结果后登记；GPT 审查线程把报告发回发起方后、实验线程把结果交回后、报错分组运行派完单后，最后一步调 `thread_done` 登记（类型、一句原因、接手线程、待回信、待复查），之后再收到消息就要重新登记。个人插件 `thread-ledger` 的清理器每小时按固定规则检查后归档（不连带子线程）；受保护的宿主、有日程或订阅、没停下、在等人、有待回信或待复查、有没推送的改动、查不清的一律留下。判定规则与宿主保护名单只写在这个插件里（个人插件仓库，`rules` 文件），新宿主加进那里。
   去重和「有没有人在做」看建线程时间、`agentState`、日程或标签，不看线程有没有归档。

### 职责划分

xiaobai 管面板与节点端（pdnd）的代码，以及代码导致的生产问题；机器坏了归机器负责人。告警、报错分组、工单、值班、节点轮次都先按下表分；不归开发的只记一句「不归开发：<现象>」，不开修复线程、不改配置、不通知。

| 现象 | 归开发吗 |
|---|---|
| 节点服务器关机、断网、线路故障、欠费停机、被入侵 | 否 |
| 管理员在后台把节点参数、套餐填错 | 否 |
| 面板把正确的参数生成了错误的配置 | 是 |
| 错误配置让程序直接崩溃（该拒绝并报清错误） | 是 |
| 新版本让节点起不来、反复崩溃、连接质量下降 | 是 |
| 面板机磁盘被无关文件占满、内存被别的进程吃光 | 否 |
| 面板程序的日志、备份、内存无限增长 | 是 |
| 支付渠道、邮件、上游服务自己故障 | 否 |
| 外部故障恢复后程序没有正确补偿（到账、续费、重发） | 是 |
| 余额、账本、订单、订阅对不上 | 是 |
| 退款、催单、个人网络、使用咨询的工单 | 否（客服） |

判不出来时做一次只读归因：不归开发就记一句停下；是代码就走完复现、修复、测试、发版、生产验证。发布期间的安全暂停和自动回滚照旧。

## 仓库约定

- 三级分支（用户 11-30 定，日常走法见 verify skill）：
  - **工作分支** `<类型>/<短名>`（feat、fix、docs、ci、chore），从最新 `origin/dev` 切；自己的随便推、改写、删，别的线程的和 `dependabot/**` 不动。
  - **`dev`**：本地检查过、rebase 后普通推送合入，不用问。推完用 `create_github_subscription` 订阅这次提交的 CI（`filter_kind` ci、`automatic` true、`branch` dev、`commit_sha`），绿了照 verify skill「合进 dev 之后」，红了往前加提交修。
  - **`main`**：只由 release skill 的 `release.sh ship` 快进并打标签。
  - `dev`、`main` 禁止强推、改写历史、删除，没有例外；推送被拒就 fetch、rebase 再普通推送。
- panel 与 pdnd 是两个 Go module：`github.com/aegispanel/aegis` 与 `github.com/aegispanel/nodeagent`。
- 全仓库 LF，只有 `*.ps1` 用 CRLF。只删注释或只改名的全仓批量提交登记在 `.git-blame-ignore-revs`。
- 单文件 ≤800 行：单个 .go 文件（含测试）不超过 800 行，只豁免 fork 来的 `pdnd/internal/reality/**`、`pdnd/internal/realityquic/**`；超了按主题拆，不加豁免。守卫是 `panel/tools/refactorcheck/linelimit_test.go` 与 `pdnd/linelimit_test.go`。

## 红线：仓库公开

- 仓库、提交说明、PR、issue 都不写具体部署的值：服务器 IP、域名、后台路径前缀、密钥、生产导出的数据。夹具只用虚构数据，模板只含占位符。
- gitleaks 两道闸（规则 `.gitleaks.toml`）：`.githooks/pre-commit` 扫暂存区，CI 扫全部历史。命中就停下处理，不绕过钩子；扫描不和提交、推送串在一条命令里。
- 口令只经 stdin 或 0600 文件传，不进命令行参数、输出和记录。

## 开发环境（Amp orb）

- `.agents/setup`（可重复跑）准备工具、依赖缓存、数据基座和种子数据，并把 orb 内的用法写进 `~/.config/amp/AGENTS.md`；缺工具就重跑它，要加工具就改它。
- 前端私有依赖 `@hugeicons-pro` 要项目 secret `HUGEICONS_NPM_TOKEN`，没有它前端检查只能以 CI 为准。
- `go build` / `go test` / `go vet` 不和 `npm ci` 并发（`node_modules` 里有 Go 包，会假失败）。
- `git worktree` 和别的仓库副本建在 `/tmp/<名字>`，不建在仓库里（否则 AGENTS.md 和规则会再加载一遍）。
- CI 只以 GitHub Actions 为准；orb 里跑不了的（root 的 nginx 部署测试、全量 `-race`、真机客户端互通）在结论里写明交给 CI。

## 规则文件

模块、页面、迁移、部署脚本、测试的约定在 `.agents/rules/`，文件头 `globs:` 管哪些路径，读、改或用 `cat` 打开匹配的文件时自动加载：@.agents/rules/*.md

写法与叫法：Go 看 `docs/style/go.md`，前端看 `docs/style/frontend.md` 与 `docs/style/display.md`，界面词与代码名看 `docs/glossary.md`。
