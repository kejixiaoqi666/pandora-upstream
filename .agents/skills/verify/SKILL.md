---
name: verify
description: pandora 改完代码后本地跑什么、合进 dev 后等哪个 CI 结论才算完成、每个 CI job 管什么。改了面板、迁移、前端、pdnd、proto、部署脚本或 workflow，要验证、推送、等 CI 时使用；CI 红了用 ci-triage。
---

# 验证 pandora 的改动

原则：本地轻、远端重。本地指 Amp 的 orb（Linux，环境由 `.agents/setup` 准备）。

- 本地只跑秒级到几分钟的检查；改了 repo、service、迁移、SQL 的，推送前在开发数据基座上跑改到的包（见下「连库的测试」）。
- 冒烟栈、Playwright、race 全量、要 root 的部署测试交给 GitHub。
- **上了生产、确认生产没事，才算完成**（用户 2026-12-10 定，仿 Amp 团队「改动上线并确认有效，线程才算结束」）。合进 `dev` 且 `dev` 上这次推送的 GitHub Actions 全绿是中途一站；发版与升级生产由 release skill 的流水线自动做，之后照下面「合进 dev 之后」跟到生产。工作分支与 `dev` 上的操作不用问用户。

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
- **要先看 CI 的才开 PR**，三种情况：
  - 改动大（几个模块一起改，或带迁移又改了多处读写它的代码）；
  - 几个线程同时碰同一块代码；
  - 改到的东西只有 CI 能验：要 root 或真机的部署测试（`upgrade-drill.yml`、`panel-deploy.yml` 里要 root 的几项）、真 nginx、全量 race，或者 orb 里复现不了、只在 CI 上红的。

  做法：推工作分支，`gh pr create --base dev --draft --fill`（base 必须写 dev，默认分支是 main），等 PR 头提交的 CI 全绿，再按上面 rebase、推 `dev`。各 workflow（release.yml 除外）的 `push` 只在 `dev` 上触发（推 `main` 只跑 gitleaks.yml：进 `main` 的提交都在 `dev` 上跑过），推工作分支本身不跑；PR 的 run 测的是分支合进目标分支之后的样子。
- 承重改动合之前按 reviewing-changes skill 调一次 oracle 审一轮，交付说明里写一句调了 oracle（或审查线程的链接）、审了哪个头、怎么处理的。普通改动不审。
- 迁移号在合入前最后一次 rebase 时定（new-migration skill「取号」），带迁移的 PR 一次只合一个。
- 推进 `dev` 以后订阅并等 `dev` 上这次推送的 CI，它管几路合到一起才出现的问题。红了按 ci-triage 查，往前加提交修，不回退 `dev` 的历史。
- 往 `dev` 只用普通的 `git push`，被拒就 fetch、rebase 再推；`--force`、`--force-with-lease` 只用在自己的工作分支上。

## 远端层：推送后等什么

CI 只以 GitHub Actions 为准。

- 工作分支先开 PR（见上一节），往 `dev` 推完也一样：用 `amp.create_github_subscription`（`filter_kind: 'ci'`，`commit_sha` 填推上去的那个提交）订阅这次提交的 CI，结果会回到线程里，不轮询。红了按 ci-triage 查。推 `dev` 的订阅参数固定为 `{ filter_kind: 'ci', automatic: true, branch: 'dev', commit_sha: '<推上去的提交>' }`，推完当场就订，再结束这一轮（下面「合进 dev 之后」靠它叫醒）。
- 每个 workflow 与 job 管什么、什么改动之后要特别看它、路径过滤和旧 run 被取消的规矩，在同目录的 `ci-jobs.md`：推送前想知道要等哪几个、或者有 job 红了时打开。

## 合进 dev 之后：跟到生产

`dev` 绿了以后线程不结束，也不轮询：

- 推进 `dev` 后、结束这一轮之前，先用 `amp.create_github_subscription` 订阅这次推送提交的 CI（`filter_kind: 'ci'`，`automatic: true`，`branch: 'dev'`，`commit_sha` 填推上去的提交；用户 12-11 定：推完就结束这一轮的线程常忘了回来开发版运行）。CI 结果回到线程时：全绿就照第 0 步，红了就按 ci-triage 修（往前加提交、再推、再订阅新提交）。release skill「兜底」里的每小时检查与 08:21 定时照旧保留，接住订阅漏掉的。

0. 发版（用户 2026-12-10 定，仿 Amp「main 绿了就部署」；12-11 定改由 GitHub Actions 发）：这次推送的 CI 全绿后先跑 `git fetch -q origin --tags && git show origin/dev:.agents/skills/release/release.sh > /tmp/release.sh && bash /tmp/release.sh auto`。退出码 0（自动发版开着）就什么都不做：`auto-release.yml` 在 CI 跑完时自己 `plan`、`ship`、交升级。退出码 3（关着）就照 release skill「发版运行」里的「开一次发版运行」做：先只读地跑一次 `plan`，有可发的、没有别的运行在发这一版，才开一个 fresh 的 Sonnet 线程，不等它；夜里照常开，留不留到早上由 `plan` 的退出码 5 定。只改说明、skill、测试的 `plan` 判不出 Release，就不开；连着几次合并由 `plan` 合成一版。
1. 停着等：开完（或判出不用开）后结束这一轮，不归档、也不 snooze 本线程（根 AGENTS.md「常驻任务与自动化」第 4 条：归档、收起由用户自己处理；归档的线程收不到消息）。修 CI 的线程、报错修复线程同样。升级线程把含这次提交的版本升上生产后，会按提交登记的跟进线程（release skill「核验结果」的 `track/`，没登记就是提交里的 `Amp-Thread-ID` 尾注）给本线程发消息「已在生产 vX（守护期中）」（release skill 第 3 节：观察窗口过了就发，守护期里出事还会自动回滚，那时会再发一次「回滚了」）。改了节点端（`pdnd/`、`nodeapi/`）的，面板上生产只是节点升级包到了面板机：节点轮次收轮或被停时还会再发一次（release skill 第 4 节「通知改动的线程」），等这一句再看节点那一侧；不给节点轮次线程发消息。
2. 收到消息后用巡检只读账号看自己要看的信号，连法和能跑的命令照 prod-ops skill「连上」「看」两节（只用只读的那一路，不加载 root 的钥匙）。修报错的看那一类报错的条数，改行为的看相关接口、任务、节点的日志。红线照 prod-ops：只读，不把主机地址、IP、邮箱、令牌贴进回复。
3. 承重改动、修报错的，用 building-schedules 设一次 1 小时后的一次性日程，再看一遍；普通改动（文案、样式）看一眼就够。
4. 正常就先记核验结果：`git fetch -q origin --tags && git show origin/dev:.agents/skills/release/release.sh > /tmp/release.sh && bash /tmp/release.sh verified <版本> <本线程> '<一句结论>'`（推 `checked/<版本>/<线程>`；承重改动在 1 小时后那次看完再记）。上线超过 2 小时还没记的，release-watch 会查出来，核验接手运行先追问本线程，不可用就由它接手（release skill「核验结果」）。再在本线程回一句结论（版本、看了什么、数字），不发给升级线程，然后停下，不归档、不 snooze（之后回滚、节点那一侧的通知还要送得到，根 AGENTS.md「常驻任务与自动化」第 4 条）；没好就接着修，回到上面「从工作分支到 dev」。看到符合 prod-ops「什么时候自动回滚」的情况，不自己动生产：用 create_thread 在运维项目 `xiaobai/pandora-ops` 开一个一次性线程（prod-ops「在哪个项目里做」），写明现象和判据。

升级失败、被回滚时流水线同样发消息给本线程，这时照第 4 步「没好」处理。

## 提交说明与 PR 描述

除了改了什么、为什么，适用时写清三样（只改说明的写「不适用」），夜审和以后查原因都看这个：

- **跑了什么**：命令与关键结果（哪些包、几条用例、CI 的哪几个 workflow）。
- **故意改坏的结果**：把修复退回去、或把被保护的代码改坏，新用例是不是红了；绿了就是没测到，补用例再写。
- **没试的**：没跑的检查、没覆盖的场景和原因（如 orb 里跑不了、交给 CI 的哪个 job）。

有意改了界面的，提交说明里另起一行写 `UI-Changed: admin` 或 `UI-Changed: customer`（两端都改了就写两行），见 `ci-jobs.md` 的 ui-guard 一行。

## 坑

- `go build` / `go test` 不要和 `npm ci` 同时跑（见根 AGENTS.md「开发环境」）。
- 同一个包的 PG 用例共用一个库（包与包之间各用各的，CI `-p 4`）：夹具里的唯一值（邮箱、名字、代码）要带随机后缀，否则单个用例能过、一起跑撞。
- 一次推多个提交只有最新那个有 run，等的时候传最新的 sha。
- 推了工作分支却一个 run 都没有：多半是还没开 PR。
- PR 和 `dev` 有冲突时 GitHub 不跑 `pull_request` 的 run（测的是合并结果，合不出来就不跑）：先 rebase 到最新的 `origin/dev` 解掉冲突再推。
