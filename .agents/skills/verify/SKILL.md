---
name: verify
description: pandora 改完代码后本地跑什么、合进 dev 后等哪个 CI 结论才算完成、每个 CI job 管什么。改了面板、迁移、前端、pdnd、proto、部署脚本或 workflow，要验证、推送、等 CI 时使用；CI 红了用 ci-triage。
---

# 验证 pandora 的改动

原则：本地轻、远端重。本地指 Amp 的 orb（Linux，环境由 `.agents/setup` 准备）。

- 本地只跑秒级到几分钟的检查；改了 repo、service、迁移、SQL 的，推送前在开发数据基座上跑改到的包（见下「连库的测试」）。
- 冒烟栈、Playwright、race 全量、要 root 的部署测试交给 GitHub。
- **合进 `dev` 且 `dev` 上这次推送的 GitHub Actions 全绿，才算完成。** 工作分支与 `dev` 上的操作不用问用户；`dev` 全绿后由 release skill 的定时任务自动快进 `main`、出 Release，升级生产才问用户（根 `AGENTS.md`「仓库约定」）。

## 本地层：改了什么 → 本地跑什么

orb 里的 Go 就是 `go.mod` 的版本，与 CI 同口径。下表的 panel 命令都在 `panel/` 下跑。

| 改了什么 | 本地跑 |
|---|---|
| panel 的 Go 代码 | 改到的文件 `gofmt -l`；改到的包 `go vet` 与 `go test`，如 `go test ./internal/module/order/...`；再跑 lint：`go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0 run ./...`（含 depguard 分层）；删了调用方或新加导出函数，在仓库根跑 `bash .github/scripts/deadcode.sh panel ./cmd/pandora ./tools/...` |
| 带 `//go:build dev` 的开发工具（`internal/app/dev_*.go`、`auth/*/dev_login.go`） | 再按标签跑一遍：`go vet -tags dev ./internal/app/ ./internal/module/auth/...`、`go test -tags dev -run TestDev ./internal/app/ ./internal/module/auth/...`、golangci 加 `--build-tags=dev`；正式构建不含它们由 `go test -run TestRelease ./internal/app/` 守（按发布参数真编两次：缓存热时 5–10 秒，缓存全冷时 orb 里实测 455 秒，orb 不预热这份缓存；`go test -short` 跳过它） |
| 加、删、改名了 `internal/module/<模块>` 或 `internal/pkg/<包>` | `go run ./tools/depguardgen` 重新生成 `.golangci.yml`（不手改），`go run ./tools/depguardgen -check` 确认不漂移，再跑 lint |
| 新文件或大改的 .go 文件 | `go test ./tools/refactorcheck/`（单文件 ≤800 行） |
| 迁移 `panel/db/migrations/` | 见 new-migration skill「自证」；外加读写这些表的模块包 |
| `nodeapi/` 的 proto | buf 检查交给 CI 的 `nodeapi.yml`（orb 里没装 buf），再 build 依赖它的 panel 与 pdnd |
| pdnd 的 Go 代码 | 在 `pdnd/` 对改到的文件 `gofmt -l`，对改到的包 `go vet` 和 `go test`；lint：`go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0 run ./...`（配置 `pdnd/.golangci.yml`，改了 linux 专属文件再加 `GOOS=linux` 跑一遍，改了带 build tag 的测试加 `--build-tags=<tag>`）；死代码：仓库根 `bash .github/scripts/deadcode.sh pdnd . ./cmd/... ./release/...` |
| 协议名单 `nodeapi/protocols/protocols.json`、pdnd 的能力矩阵，或面板的协议 schema（`internal/module/node/protocol`） | 面板 `go test ./internal/module/node/protocol/`（`schema_test.go` 核对 schema 与名单逐项对应）；pdnd `go test ./kernel/ -run 'Capabilit'`；改了订阅渲染或字段翻译再跑 subscription-e2e |
| 面板前端 | 改的过程中跑下面「前端快循环」；交付前在 `panel/frontend/` 跑全量：`npm run lint`（eslint 加 knip：没人用的文件、导出、依赖，配置 `knip.jsonc`）、`npm run typecheck`、`npm run test`（依赖变了先 `npm ci`）；`npm run check` 会再构建一遍，按需；改了 `src/ui/` 或 `src/styles/` 再跑 `npm run test-storybook`（故事与无障碍检查，先停掉开着的 dev 服务，2 核 orb 上负载高会超时）。`npm ci` 要项目 secret `HUGEICONS_NPM_TOKEN`，环境里没有它时这一行交给 CI，并在结论里写明。knip 报 `Array buffer allocation failed` 是 orb 内存小、没放开 overcommit：`sudo sysctl -w vm.overcommit_memory=1`（`.agents/setup` 已做，orb 重启后可能要再做一次） |
| 部署脚本 `panel/deploy/` | 跑对应的 `*_mock_test.sh` / `*_static_test.sh` / `*_test.sh` |

### 快循环：改一处就跑

上表是推送前的全量。改代码的过程中每改一处先跑快循环，只查改到的包：

```bash
bash .agents/skills/verify/be-check.sh                    # gofmt → go build ./... → 改到的包 vet、lint、连库测试
bash .agents/skills/verify/be-check.sh -run TestPlanChange  # 只跑相关的用例
bash .agents/skills/verify/be-check.sh --rdeps            # 连直接 import 改动包的包一起 lint 和测
```

- 改到的包 = 相对 `origin/dev` 合并基点的改动加没提交的改动；数据基座要在跑（同 `make test-pg` 的库与口径）。脚本不建维护库 `pandora_test`：新 orb 或删卷后第一次报 `database "pandora_test" does not exist`，先在 `panel/` 下跑一次 `make test-pg PKG=./internal/pkg/tx/` 建出来。
- 不做的：下游包的 lint（要的加 `--rdeps`）、`-race`、`-tags dev` 那一遍、全量 lint 与全量连库测试。这些推送前照上表跑一次，CI 兜底。
- orb 2 核实测（改 order/service 一个文件）：照上表的包级写法（gofmt + vet + `make test-pg` 改到的模块 + 全量 lint）113–120 秒；`be-check.sh` 52–63 秒（大头是 order 的连库用例本身）；加 `-run` 12–46 秒，中位 22 秒。
- 新 orb 的构建与 lint 缓存（开发构建、测试包与 vet、golangci-lint、前端 tsc 与 eslint）由 `.agents/resume` 在后台预热（`.agents/lib/prewarm.sh`，nice 19，每个 HEAD 一次，2 核实测约 7 分钟），不挡开工；进度看 `~/.cache/amp/logs/prewarm.log`。预热期间直接跑本地检查即可：预热看到有人在跑 go、golangci-lint、tsc、eslint、vitest 就停掉自己的任务让路，等跑完再补一轮（已编的 Go 包不重编）；手动的 golangci-lint 按 `.golangci.yml` 的 `allow-serial-runners` 排队等预热那一遍 lint 跑完，再用热缓存几秒出结果（2 核实测：预热跑到第 120 秒时手动 lint 167 秒，没有预热时冷跑 253–259 秒）。

### 前端快循环

改一个页面或组件以后，在 `panel/frontend/` 只查受影响的部分（2 核 orb 实测：全量约 120 秒，下面三条合计约 15 秒）：

```bash
npx vitest related <改了的文件…> --run                        # 只跑 import 了它们的用例，2–5 秒
npx tsc -p tsconfig.json --noEmit --incremental --tsBuildInfoFile node_modules/.cache/tsc/app.tsbuildinfo   # 改页面文件约 7 秒，第一次 26 秒
npx eslint --cache --cache-location node_modules/.cache/eslint/ <改了的目录>   # 约 6 秒
```

- `npm run test` 分两段（`vite.config.ts` 的测试段）：`unit`（`src/`，不隔离）与 `mock`（`tests/`，假后端用例在文件之间共享内存状态，保持隔离）；只跑一段用 `--project unit` / `--project mock`。测试里 Hugeicons Pro 走单文件包，全量约 44 秒（原来 105–119 秒）。
- `src/` 下新写的用例不能依赖模块级状态在文件之间复原（`unit` 不隔离）；要模块级状态的放进 `tests/`。
- 快循环只是提速，交付前照上表跑全量，CI 照旧全量。

### 连库的测试

`*_pg_test.go` 与迁移往返要 PostgreSQL，没有库时全部跳过，跳过不等于通过。在 `panel/` 下：

```bash
make up                                                        # 起数据基座（docker compose：PG18 + Redis，约 15 秒）
make test-pg PKG="./internal/module/order/... ./db/migrations/"   # 不给 PKG 就是 ./...
make down                                                      # 用完就停，数据卷保留
```

- `make test-pg` 在数据基座里建维护库 `pandora_test`（没有才建），以超级用户连、带 `TZ=UTC`、`CGO_ENABLED=1` 跑 `go test -p 4 -count=1`，与 CI 的 test job 同口径，只差 `-race`。CGO 与裸 `go test`、`go vet`、golangci-lint 的缺省一致，几样共用一套构建缓存。
- 改到哪些包跑哪些；迁移改了带上 `./db/migrations/`（含 `TestRoundTrip` 往返）。testkit 给每个测试进程从模板库复制一个自己的库，包之间可以并行。
- `docker` 报 permission denied（当前会话还没拿到 docker 组）时，命令包一层：`sg docker -c 'make test-pg …'`。
- orb 里数据基座由 `.agents/setup` 起好（叠了 `docker-compose.orb.yml`），跳过 `make up` 与 `make down`：`make down` 会停掉真面板正在用的库。
- 起真面板：orb 里 `bash .agents/skills/dev-server/ensure-dev-server.sh`（dev-server skill）；本机 `make up` 后 `make migrate`、`make serve`，见 run-pandora。

orb 里不跑的：

- `panel/tests/*.sh` 与 `invariants.sql`：要先起真面板，按需；冒烟栈、Playwright 购买路径以 GitHub 为准。
- 部署脚本里 `db-roles_pg18_test.sh`、`redis-hardening_versions_docker_test.sh`、`backup-provenance_mock_test.sh`（要 root）、`nginx-error-pages_real_test.sh`（要 root 与系统 nginx）在 GitHub 的 `panel-deploy.yml` 跑。
- `-race` 全量、ARM64、真机客户端互通。

## 从工作分支到 dev

```bash
git fetch origin && git checkout -b <类型>/<短名> origin/dev   # 开工：从最新的 dev 切
# …改、跑本地层的检查（上一节）…
git fetch origin && git rebase origin/dev                     # 垫到最新的 dev 上（自己的分支，可以改写历史）
git push origin HEAD:dev                                      # 快进进 dev；被拒说明 dev 又往前走了，回到上一行
```

- **日常单线程改动不开 PR**：本地层的检查过了就 rebase、推 `dev`，不必让 CI 在分支上再跑一遍，`dev` 上这次推送的 CI 就是结论。
- **要先看 CI 的才开 PR**：改动大、几个线程同时碰同一块代码、或本地跑不了关键检查（要 root、真 nginx、全量 race）时，推工作分支、`gh pr create --base dev --draft --fill`（base 必须写 dev，默认分支是 main），等 PR 头提交的 CI 全绿再按上面 rebase、推 `dev`。各 workflow（release.yml 除外）的 `push` 只在 `dev` 上触发（推 `main` 只跑 gitleaks.yml：进 `main` 的提交都在 `dev` 上跑过），推工作分支本身不跑；PR 的 run 测的是分支合进目标分支之后的样子。
- 承重墙改动（reviewing-changes 管的那些）合之前审一轮，致命问题修完就合；修完或 rebase 后不用再审。交付说明里写一句审了哪个头、怎么处理的。
- 迁移号在合入前最后一次 rebase 时定（new-migration skill「取号」），带迁移的 PR 一次只合一个。
- 推进 `dev` 以后订阅并等 `dev` 上这次推送的 CI，它管几路合到一起才出现的问题。红了按 ci-triage 查，往前加提交修，不回退 `dev` 的历史。
- 往 `dev` 只用普通的 `git push`，被拒就 fetch、rebase 再推；`--force`、`--force-with-lease` 只用在自己的工作分支上。

## 远端层：推送后等什么

CI 只以 GitHub Actions 为准。

- 工作分支先开 PR（见上一节），往 `dev` 推完也一样：用 `amp.create_github_subscription`（`filter_kind: 'ci'`，`commit_sha` 填推上去的那个提交）订阅这次提交的 CI，结果会回到线程里，不轮询。红了按 ci-triage 查。
- job 清单以 `.github/workflows/` 为准，下表只写看 yaml 看不出的：每个 job 管什么、什么改动之后要特别看它。

| workflow / job | 管什么 | 什么时候要特别看它 |
|---|---|---|
| panel-newstack.yml / lint | golangci-lint（含 depguard 分层），带 `dev` 构建标签再跑一遍；`depguardgen -check` 防 `.golangci.yml` 漂移；deadcode（`.github/scripts/deadcode.sh`，从 `cmd/pandora` 与 `tools/` 出发，只剩测试在调的也算死代码，误报在 `panel/.deadcode-ignore`） | 改了 panel Go 代码、加删模块 |
| panel-newstack.yml / test | PG18 + Redis 上的 `go test -race -p 4 ./...`（PG 用例真跑，每个测试进程一个库；含正式构建不带 `/__dev` 的真编检查），再按 `dev` 标签跑 `TestDev*`；二进制 `migrate up → status → down → up`；`serve` 的 healthz / readyz | 改了 repo、service、迁移 |
| panel-newstack.yml / e2e | 新二进制上 `panel/tests` 的 e2e 脚本（清单是该步骤里的 `for s in …`）与 `invariants.sql` | 改了接口、钱、订单、订阅、风控，或 `panel/tests` |
| panel-newstack.yml / node-e2e | nodesim 冒烟、到期、真 pdnd 的删人断线 | 改了 node 模块、节点通道、`nodeapi`、pdnd 的 node / panel / kernel |
| rollback-compat.yml | 上一个已发布 Release 的程序跑在这一版迁移后的库上（`.github/scripts/rollback-compat.sh`：新程序迁移造数 → 旧程序与旧收权脚本跑旧版自己的 e2e → 换回新程序再跑），过了这一版回滚只换程序、不退迁移（RUNBOOK 第 10 章） | 改了迁移、`configure-app-role.sql`、repo 的 SQL 或模型字段；红了按 new-migration 检查表拆两步，拆不了问用户后登记 `panel/db/ROLLBACK-BREAKING` |
| panel-frontend.yml | 前端的 lint（eslint + knip）/ typecheck / vitest | 改了 `panel/frontend` |
| panel-smoke.yml / smoke | 构建真前端并嵌入 `web/`，跑真产物的内嵌契约（`./web/`、`./internal/pkg/webapp/`）；`run-smoke-stack.sh` 起 pandora，页面 schema 解析真响应，Playwright 购买路径（`panel/frontend/tests/browser/`） | 改了前端、接口形状、购买与支付流程 |
| pandora-native.yml | pdnd 的 lint（pdnd-lint：golangci-lint 与 deadcode，误报在 `pdnd/.deadcode-ignore`）、vet / race / 双架构构建、interop、`--self-check` 的能力个数。只跟 `pdnd/`、`nodeapi/`、`proto/` 走；ARM64 race 与 ARM64 vet、真机构建跟着 dev 的推送跑，另有指向 main 的 PR 与手动触发；指向 dev 的 PR 只跑 x64。发版不在 main 上重跑，release.yml 的绿灯闸（`.github/scripts/release-gate.sh`）核 dev 上的结果 | 改了 pdnd 内核或协议 |
| panel-deploy.yml | 部署脚本桩测试；Redis 加固块在各支持版本上起得来；PG18 上属主迁移、收权限、以 pandora_app 跑 serve；备份链（root）；真 nginx 上面板不可用时 API 路径回 502 JSON 信封（root） | 改了 `panel/deploy`（尤其 `nginx-pandora.conf`、`render-nginx.sh`）、`configure-app-role.sql`、迁移里的授权或 SECURITY DEFINER 函数 |
| nodeapi.yml | buf lint、格式、生成代码一致、对上一提交不破坏兼容 | 改了 `nodeapi/` |
| go-vulncheck.yml | govulncheck 扫 panel、pdnd、`tests/subscription-e2e/tools`。**只报告、不挡合并**：结论在 job summary 与 warning 注解里 | 改了 go.mod / go.sum 后看 summary；怎么读见 deps-upgrade |
| subscription-e2e.yml | 订阅渲染端到端矩阵（`tests/subscription-e2e/scripts/run.sh`）：面板渲染的订阅交给 sing-box 与官方 mihomo，经本地 NativeCore 实连；矩阵有 FAIL 就红 | 改了订阅渲染、协议 schema、节点配置文档、pdnd 的 kernel / internal / go.mod；怎么读矩阵见 subscription-e2e |
| gitleaks.yml | 三个 job：用 `.gitleaks.toml` 扫全部历史；旧名守卫 `.github/scripts/legacy-names.sh`（用户端的旧名只许出现在脚本的例外清单里）；说明体检 `.github/scripts/docs-check.sh`（AGENTS.md、`.agents/rules`、`.agents/skills` 里写到的路径、`make` 目标、`npm run` 脚本、skill 名要还在，规则文件头的 globs 要匹配到文件；先跑契约用例 `docs-check_test.sh`）。两个守卫本地都是同一条命令；每个 PR 与 `dev`、`main` 的每次推送都跑，没有路径过滤 | 每次都看：gitleaks 红了就是有密钥或部署专属值进了历史，停下处理，不重跑碰运气；旧名守卫红了按输出改成 `customer` /「用户端」；说明体检红了按「文件:行」改说明（挪了、删了、改名了的东西），确实要写仓库里没有的路径（讲已删的东西、上游文件）才加进脚本的 `ALLOW` 并写原因。删、挪、改名文件和 Makefile 目标、npm 脚本后本地先跑一遍 |
| cache-gc.yml | 每天清一次 Actions 缓存：写缓存的分支上同一前缀只留最新创建的一份，其余 ref（`main`、PR、别的分支、标签）下与不归该分支写的种类全删；用量写进 job summary，超过 8 GB 发 warning。规则与前缀的约定在文件头。只有 `.github/actions/branch-cache/writers` 里的分支写缓存（`dev` 写全套，`main` 不写），PR 与工作分支只读 | 新加缓存要走 branch-cache，键照文件头的格式起名；定时与手动触发只认 `main` 上的文件，进 `main` 之前正式清理在本地跑 `bash .github/scripts/cache-gc.sh run` |
| release.yml | 推 `v*` 标签时先过绿灯闸（上一个已发布 Release 到标签提交之间 dev 的 CI 全绿、有覆盖它节点端代码的 ARM64 race），拿真正的上一个 Release 跑回滚兼容检查（结论写进包里，不拦发版），再构建两个架构的包、出来源证明、建 Release；手动触发是演练，只出 artifact | 发版与演练，见 release |

新加不需要数据库和 root 的部署桩测试，补进 panel-deploy.yml 里两处 `tests=(...)` 清单；新加 e2e 脚本，补进 panel-newstack.yml 对应步骤的 `for s in …`。

路径过滤：只改文档（仓库根的文档与任意目录下的 `*.md`，`panel/deploy/RUNBOOK.md` 除外）只触发 gitleaks.yml；改了哪个目录触发哪些 workflow，看各 yaml 的 `paths`。分支规则集 `protect-main-dev` 只管 `dev`、`main` 禁止强制推送和删除，不设必需检查：只有 gitleaks.yml 每次都跑，其余都按路径过滤，被跳过的必需检查会一直挂着，既卡 PR，也卡往 `main` 的快进推送（现在不走 PR）。以后要设，得先加一个总是运行的汇总 job 当必需检查。

取消旧 run：各 workflow 的 `concurrency` 让同一 PR 的新推送取消还在跑的旧 run（旧 sha 的 run 显示 cancelled）；`main`、`dev` 按提交分组，每次推送的 run 都跑完、不被下一次推送取消，所以「等 `dev` 上这次推送的结论」总等得到。被取消的 run 不算通过。

## 提交说明与 PR 描述

除了改了什么、为什么，适用时写清三样（只改说明的写「不适用」），夜审和以后查原因都看这个：

- **跑了什么**：命令与关键结果（哪些包、几条用例、CI 的哪几个 workflow）。
- **故意改坏的结果**：把修复退回去、或把被保护的代码改坏，新用例是不是红了；绿了就是没测到，补用例再写。
- **没试的**：没跑的检查、没覆盖的场景和原因（如 orb 里跑不了、交给 CI 的哪个 job）。

## 坑

- `go build` / `go test` 不要和 `npm ci` 同时跑（见根 AGENTS.md「开发环境」）。
- 同一个包的 PG 用例共用一个库（包与包之间各用各的，CI `-p 4`）：夹具里的唯一值（邮箱、名字、代码）要带随机后缀，否则单个用例能过、一起跑撞。
- 一次推多个提交只有最新那个有 run，等的时候传最新的 sha。
- 推了工作分支却一个 run 都没有：多半是还没开 PR。
- PR 和 `dev` 有冲突时 GitHub 不跑 `pull_request` 的 run（测的是合并结果，合不出来就不跑）：先 rebase 到最新的 `origin/dev` 解掉冲突再推。
