---
name: verify
description: pandora 本地检查、合入前真环境验收、CI 订阅与原线程跟踪面板上线。验证或推送面板、迁移、前端、pdnd、proto、部署脚本或 workflow，收到 CI 结果、面板跟踪日程或生产核验任务时使用；CI 红了用 ci-triage。
---

# 验证 pandora 的改动

原则：本地轻、远端重。本地指 Amp 的 orb（Linux，环境由 `.agents/setup` 准备）。

- 本地只跑秒级到几分钟的检查；改了 repo、service、迁移、SQL 的，推送前在开发数据基座上跑改到的包（见下「连库的测试」）。
- 冒烟栈、Playwright、race 全量、要 root 的部署测试交给 GitHub。
- **上了生产、确认生产没事，才算完成**（仿 Amp 团队「改动上线并确认有效，线程才算结束」）。合进 `dev` 且 `dev` 上这次推送的 GitHub Actions 全绿是中途一站；发版与升级生产由 release skill 的流水线自动做，之后照下面「合进 dev 之后」跟到生产。工作分支与 `dev` 上的操作不用问用户。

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

## 大功能拆步

一次合不完、或用户看得见的新功能，拆成几步，每步单独合进 dev、单独上线，没做完之前藏在发布开关后面（照 `c4b278420` 到 `48b5758c6` 的节点端收敛）：

1. 动手前在原线程列出步骤，每步写清合进去后上线了什么、开关关着时用户看到什么，以及测试账号要走这一步需要什么前提（要有哪种订阅、套餐要配什么、要不要真付钱）。每一步上线后，开关关着时行为与上一版相同，且不写新表、新列（add-setting skill「发布开关」一行）。
2. 第一步建发布开关，迁移种成关；判断时有登录用户的加进账号名单表（settings `switch_accounts.go` 的 `accountScopedSwitches`）。同时在 `.agents/skills/verify/release-switches.json` 登记代码、类别和用途（`TestReleaseSwitchLifetimes` 对照 `SeedSwitches`）。只有试用结束就能永久走新分支的才标「临时」，用途写清删哪条旧分支。还要能停售、停用渠道、控制权限或防护、兼容旧客户端、支持回滚的都标「长期」。收不收名单与类别无关。
3. 名单实测：用户能看到的那一步，在「上线后只读验收」第 4 步记了「已部署、未开放」之后，收名单的开关接着做这一项（不收名单的跳过）。它是同一个 SHA 在「面板跟踪」日程里的下一个阶段，记了 `ok` 才算验证了用户效果。
   - 原线程照 prod-ops「在哪个项目里做」开一个运维一次性线程，照 prod-admin 配方 9 把测试账号加进名单。prompt 里抄上第 1 条写的前提，让它只读核对；写明回报名单加上的时间（UTC）、测试账号的 user_id 和前提核对结果，不写邮箱；配方 9 判出没配变量或别的情况时，照配方回报后停下；它自己不 notify_user。
   - 原线程收到回报后 notify_user 一次，请 xiaobai 用测试账号把新功能走一遍（写清前提、要不要花钱），走完回本线程一句。回报的是「未配置」时，改成请他在运维项目配好、回本线程说一声；这期间日程里这一项不设下次时间，他回了再开运维线程。
   - 把日程里这个 SHA 的阶段改成「名单实测」，截止时间是名单加上后 3 天。名单加上后 24 小时查一次，截止时再查一次；xiaobai 回复也会唤醒本线程。
   - 证据只用巡检账号读得到的：`orders` 里这个 user_id 在名单加上之后有这个功能的单（如加油包 `kind = 'boost'`），且 `fulfilled_at` 非空；`check.sh --since <这张单的 fulfilled_at> --tasks report:integrity` 的「后台任务」里数据巡检至少成功一次，「数据巡检」没有违例（含 `ledger_drift`）。有违例、但 `failing_since` 早于这张单的，按根 AGENTS.md「职责划分」另记，不算这一项失败。到账等页面上的效果以 xiaobai 的回复为准：巡检账号读不到名单、账本与配额，不为这一项加权限。
   - 都齐了就记 `ok`，notify_user 一句「可以全站打开了，要开就回『开』」。他回了，原线程开运维一次性线程拨 `POST /switches/<开关代码>` 打开（`release.*` 要本人按钮确认），回报打开时间（UTC），按第 5 条判断是否要复查。他没回就不设日程。到截止还没有样本：notify_user 一次，记 `no-traffic`，这一项到此结束，不走「无样本复查」，也不由线程自己全站打开。
4. 提交标题写「<功能>第 N 步」，正文写明挂在哪个开关后面。验收时全站还关着的，照「上线后只读验收」记「已部署、未开放」。
5. **只有临时开关才安排清理**。全站打开后和复查到期时都从最新 `origin/dev` 核对登记和实际调用方。把开关代码赋给 `code`，下面命令成功且仍只用于试用才继续。长期、用途改变、缺登记或查不清都保留，不设清理日程。

   ```bash
   list=.agents/skills/verify/release-switches.json
   git fetch -q origin dev && git show "origin/dev:$list" | jq -e --arg code "$code" '[.[] | select(.code == $code) | .kind] == ["临时"]'
   ```

   - 在开发定时任务宿主设「全站打开时间 + 14 天」的一次性 fresh 日程，写明代码、打开时间（UTC）和到期后重读本条。
   - 到期再核用途，开运维一次性线程只读查 `GET /switches` 和 `feature_switch.toggle` 审计。确认连续全站打开满 14 天、有实际使用且稳定，才按迁移的先扩展再收缩规则移除旧分支和开关。回滚版本不再依赖后才删种子行（新迁移，Down 种回），同步删登记。中途关过从最后一次全站打开重算，证据不足不删。

## 难复现的故障

多个原因都能解释现象时，先在原线程写出各自会出现什么不同的结果。用现有只读证据或本地复现能分清的，直接按原流程修。仍分不清且只能在线上观察的，先单独交付诊断，不改业务行为，也不在生产制造故障。应急止损照旧。

诊断只补区分原因所缺的脱敏汇总：同一时间窗按运行版本和候选路径统计总请求数与各原因失败数；按批上报的分子、分母都数同一种记录。限制维度和输出频率，不记请求内容、地址或用户标识。提交的 `Accept:` 写清怎么看出走了哪条路径，约定复查时间和撤掉临时诊断的条件。

上线后原线程按实际生效版本核对样本。没触发或采集失败都不能排除假设；诊断生效不等于故障修好。证据定位后再复现、修复，按同一口径复查原错误和正常路径，删掉不再需要的临时诊断。

## 合入前的真环境验收

先为每个预期结果找一条生产上能只读核对的证据，连同反例一起记在原线程。例如修误报，既要能数出符合条件而跳过的请求，也要能确认其他来源仍正常告警。任务跑过、没报错都不能代替这两项。缺证据时优先用现有脱敏汇总，不扩大权限，不记录用户明细。

面板行为变更在合进 dev 前，用 dev-server 起本次代码的真面板、worker、PG 和 Redis。页面按 flow-walk 从真实入口操作，接口或任务从请求或入队跑到最终可见结果。用种子数据跑成功路径和一条应拒绝或失败的路径，核对响应、落库和副作用（例如支付后订阅到账，重复回调不多记账）。修缺陷用同一触发条件对比修前修后。用户报的界面现象（跳动、点不准、卡顿）照他的操作自己重放、量出数字并录屏（flow-walk skill「操作后挪没挪」），不把「现在还…吗」问回给用户。迁移另按 new-migration 往返，订阅按 subscription-e2e 真连。

在原线程留提交、场景、预期、实测数字和脱敏证据（截图、请求与日志、只读查库结果或 CI run），写明生产能只读观察的成功条件。假后端、单测或服务启动不能代替业务验收。本地跑不了就先开草稿 PR，核对覆盖这个场景的真实 CI 结果；仍缺证据就报阻塞，不合入。`lane.sh` 判为「轻」的（说明、`.css`、只改测试）和纯工具改动跑对应检查，不造业务场景；只改前端的样式、文案与布局用假后端截图对比改前改后（run-pandora skill），不起真面板。

## 从工作分支到 dev

```bash
git fetch origin && git checkout -b <类型>/<短名> origin/dev   # 开工：从最新的 dev 切
# …改、跑本地层的检查（上一节）…
git fetch origin && git rebase origin/dev                     # 垫到最新的 dev 上（自己的分支，可以改写历史）
git push origin HEAD:dev                                      # 满足下面的合入条件后快进进 dev
```

- **先跑 `bash .agents/skills/verify/lane.sh`**：按改到的路径判「轻、普通、承重」，列出这次要过的关（草稿 PR、真环境验收、oracle 审查、上线跟踪）。轻的只跑本地检查和 CI；只改前端的用假后端截图代替真环境验收；承重的另加一轮审查；路径判不出的承重语义（日志或错误响应带出令牌、对外请求、上传与路径拼接）照 reviewing-changes「承重怎么判断」补判。用例 `lane_test.sh`。
- **`dev` 一红，之后所有线程的改动都出不了包**（发版绿灯闸要每个 workflow 最近一次都绿），PR 上红只挡自己。所以本地验不了的改动先在 PR 上过 CI，再推 `dev`。
- **不碰 `panel/frontend/` 的日常改动不开 PR**：本地层的检查过了就 rebase、推 `dev`，`dev` 上这次推送的 CI 就是结论。
- **先在草稿 PR 上过 CI、再推 `dev`** 的四种情况：
  - 改到了 `panel/frontend/` 下 `*.md` 以外的文件（`lane.sh` 会列出）。截图对比、首屏体积、浏览器购买路径只有 CI 能判，一行文案也算；
  - 改动大（几个模块一起改，或带迁移又改了多处读写它的代码）；
  - 几个线程同时碰同一块代码；
  - 改到的东西只有 CI 能验：要 root 或真机的部署测试（`upgrade-drill.yml`、`panel-deploy.yml` 里要 root 的几项）、真 nginx、全量 race，或者 orb 里复现不了、只在 CI 上红的。

  ```bash
  git push -u origin HEAD                    # 推工作分支
  gh pr create --base dev --draft --fill --body "<照下面「提交说明与 PR 描述」写>

  Amp-Thread-ID: <本线程链接>"               # base 必须写 dev（默认分支是 main）；--body 盖掉 --fill 的正文，标题仍取提交
  # 当场订阅 CI 和 PR 评论，趁 CI 跑着做真环境验收。全部通过、审查要求满足后再合入：
  git fetch origin && git rebase origin/dev
  git push origin HEAD:dev
  gh pr close <PR 号> --comment "rebase 后已推进 dev：$(git rev-parse --short HEAD)"   # 提交号变了，PR 不会自己显示 Merged；已经显示 Merged 的不用关
  git push origin --delete <工作分支>          # 不用 gh pr close --delete-branch：它会把本地切到 main
  ```

  - PR 上红了：按 ci-triage 查。是这条分支自己的红就在工作分支上改，`git push --force-with-lease` 推回去，等新的头提交全绿。界面守卫报「和 base 截图不同」而改动是有意的，用 `git commit --amend` 给提交说明补 `UI-Changed: <端>`；进了 `dev` 才发现漏了就补不了，只能再推一个碰到前端的提交。
  - CI 绿了以后只是 rebase 到新的 `dev`、没有冲突：直接推 `dev`，不等 PR 再跑一遍（`dev` 一直在动，等不到头）。rebase 时解了冲突、又补了提交或改了代码：推回工作分支，等这一轮全绿再推 `dev`。
  - 各 workflow（release.yml 除外）的 `push` 只在 `dev` 上触发（推 `main` 只跑 gitleaks.yml：进 `main` 的提交都在 `dev` 上跑过），推工作分支本身不跑；PR 的 run 测的是分支合进目标分支之后的样子。
- 普通改动不审。承重任务按 reviewing-changes skill「选哪种」去重，交付说明写明审过的头、结论和处理结果，复用报告时注明来源。
- 迁移号在合入前最后一次 rebase 时定（new-migration skill「取号」），带迁移的 PR 一次只合一个。
- 推进 `dev` 以后订阅并等 `dev` 上这次推送的 CI，它管几路合到一起才出现的问题。红了按 ci-triage 查，往前加提交修，不回退 `dev` 的历史。
- 需要草稿 PR 时，本地检查过了就开，不等真环境验收。验收发现问题改了代码，重验受影响的场景，等新提交的 CI 通过。CI 绿不能代替验收。
- 往 `dev` 只用普通的 `git push`。`.githooks/pre-push` 在干净的推送头上查旧名、说明引用和改到的 Go 模块行数。检查失败先修，只有远端前进才 fetch、rebase 再推；`--force`、`--force-with-lease` 只用在自己的工作分支上。

## 远端层：推送后等什么

CI 只以 GitHub Actions 为准。

- 开 PR 或推 `dev` 后立即用 `amp.create_github_subscription` 订阅 CI，红了按 ci-triage 查。参数为 `{ filter_kind: 'ci', automatic: true, branch: '<推送分支>', commit_sha: '<推送头提交>' }`。推 `dev` 后同一轮照下面「合进 dev 之后」设跟踪。
- 每个 workflow 与 job 管什么、什么改动之后要特别看它、路径过滤和旧 run 被取消的规矩，在同目录的 `ci-jobs.md`：推送前想知道要等哪几个、或者有 job 红了时打开。

## 合进 dev 之后：跟到生产

**只靠提交尾注和本线程定时回看**（xiaobai 2026-12-19 同意的核验登记精简，仿 Amp「线程自己设定时器回看」）：跟进线程就是提交 `Amp-Thread-ID` 尾注里的线程，不再 `follow`、`track`、`verified` 登记，没有漏验接手运行与样本唤醒；核验结论写在本线程里。订阅 CI 后说清哪部分已完成、在等什么、是否要用户处理，停下这一轮；只暂停真正依赖上线结果的部分，独立任务继续，上线和验收要求不变。

后续修复合进 dev 后，修复线程用 send_thread_message 把修复提交发给原线程；原线程等修复也上线后重核原任务，修复通过本身不能证明原任务通过。

### 原线程主动跟面板

把本线程负责的面板提交并入下方「面板跟踪」，记下本批推送头 SHA，首次复查定在推送后 15 分钟。CI 提前返回就立即处理并更新同一项，不等到点，也不为纯节点或无需发布的提交定时。

到点仍没收到 CI 汇总，先按第 1 步查生产，已上线就验收。另用 `gh run list --branch dev --event push --commit <推送头 SHA> --limit 100` 查本批工作流，分别报告上线、验收和 CI 结果。红了按 ci-triage 查；只在确认应跑的工作流全绿且仍未上线时进入第 0 步。缺结果或状态冲突不触发发版；仍在等待时按第 1 步复查，首次绿灯时间未知就从推送时算上限。

0. `dev` CI 绿后从最新 `origin/dev` 取 `release.sh`，跑 `auto`。退出码 0 由 GitHub Actions 发，3 按 release skill「开一次发版运行」判断是否另开发版运行。两种都立即执行第 1 步。业务验收不挡下一版。
1. 每次醒来刷新脚本，对本线程每个到期提交跑 `bash .agents/skills/release/release.sh panel-status <SHA>`（用最新 `origin/dev` 的脚本，传合入后的 SHA）。顺利上线不再有通知，失败或回滚的通知只触发提前查，不能代替查询。退出 0 输出「状态 版本」，缺项 `-`，非零是查询失败：

   - `no-release` 无需上线；`node-only` 只改节点端：面板一侧不用等，同样由本线程跟，每次醒来跑 verify-release.sh 看「对象 pdnd」，还没上就 15 分钟后再查（等待上限同 `waiting`），上了照「核验方法」节点程序一行核。混合提交两边都核：面板照下面，节点包到面板机不算节点生效，节点照节点程序一行。
   - `waiting` 还没上线（出包、交接、认领均不算），15 分钟后查。查询失败也重查。自 CI 绿起最多 2 小时，重复事件不重置；到限或日程创建失败时，看 release-watch 最近一次 run 的结论，在本线程报明卡点和恢复条件，`notify_user` 一句，停止续约。
   - `failed` 看 `prod-failed/<版本>` 原因，区分跳过、升级失败和回滚。停掉该版核验，不给失败版写通过。按职责归因，面板的代码问题由本线程修，重上后重新查验，归节点端的照根 AGENTS.md「职责划分」记一句、不修；跳过或被替代的跟实际接替版，沿用原等待上限。
   - `online` 给出含提交且未回滚的最新版本，立即做第 2 步。

本节所有定时复查先加载 building-schedules。同线程只保留一条「面板跟踪」一次性日程（`run_mode: existing`）。先查已有日程，按 SHA 合并未完项，保留各自阶段、首次绿灯时间、截止时间、复查次数、验收条件和下次时间，按最早到期项设或更新。醒来只处理到期项，再为余项设下一次；空了取消本日程，不碰其他日程。每轮报未完项和下次时间，不在 shell 等，不另开跟踪线程。

### 上线后只读验收

2. 用 prod-ops 的 `connect.sh ro` 和下方 `check.sh`（先不带参数）读实际运行版本、生效时间和数据库迁移号。确认运行版与查询一致，`git merge-base --is-ancestor <提交> refs/tags/<运行版>` 成功，改动未被撤销；把数据库迁移号与该标签 `panel/db/migrations/` 的最大 SQL 版本号核对，涉及迁移还要核对目标迁移和业务数据效果。换版就刷新重查，不拿旧窗口作证。读不到按采集失败处理，确有不符先查异常，不记通过。

   用 `git show origin/dev:.agents/skills/verify/verify-release.sh > .amp/in/orb-backup/verify-release.sh`（先建目录），跑 `bash .amp/in/orb-backup/verify-release.sh <提交> --since <实际生效时间>`。对照「核验方法」、`验收` 和合入前场景，逐类取证。`not-before` 是最慢任务预计跑完的时间。
3. 用巡检只读账号跑 check.sh，带上 `args` 那一行（下面代码块第一条；连法照 prod-ops skill「连上」「看」两节，只用只读的那一路，不加载 root 的钥匙）。它每项给出正常、异常、采集失败、无样本，统计按版本生效时间切开、和紧挨着的等长一段比（不用笼统的最近 24 小时），最后一行 `结论 …`，退出码 0 正常、1 异常、2 采集失败、3 只差样本。check.sh 之外的证据（证据行里写的：探测站真连、只读查订单与账本、agent-browser 点页面、节点收敛的日志与版本）自己补齐。红线照 prod-ops：只读，不把主机地址、IP、邮箱、令牌贴进回复。
4. 按下表定一个结果，只有 `ok` 算核验通过：

   先查异常，再核对每条业务证据。即使 check.sh 正常，若无法判断触发条件有没有出现、结果看不到，也走 `collect-failed`，写清缺哪一项；只有能观测且确定没有样本才走 `no-traffic`。功能按计划未开放时，check.sh 正常就单列「已部署、未开放」：关着时行为与上一版相同，部署核验到此算完成，但不宣称已验证用户效果，也不擅自全站打开；收名单的开关接着做「大功能拆步」第 3 条的名单实测。

   | 结果 | 什么时候 | 接着做 |
   |---|---|---|
   | `ok` 已验证正常 | check.sh 结论正常（不归开发的异常按根 AGENTS.md「职责划分」写明后不算），证据行要的都拿到了：接口有成功样本、任务在新版上真跑成功过、缺陷修复的触发条件出现过且原错误没再出 | 完成 |
   | `no-traffic` 已上线，待自然验证 | 生产健康、采集成功，先做了能安全做的只读探测，仍只缺业务样本或还没到 `not-before`。任务到期未执行、已有异常或缺采集权限不能记这一项 | 见下方「无样本复查」，不制造生产故障 |
   | `collect-failed` 采集失败 | 结论「采集失败」（库连不上、日志读不到、超时），没有异常项 | 20 分钟后重跑一次；连续 3 次失败就 `notify_user`、在开发项目开一个修 check.sh 或巡检账号权限的线程。不当通过，也不回滚 |
   | `minor-bug` 确认轻微缺陷 | 异常只碍个别功能、有绕法，服务健康 | 回到上面「从工作分支到 dev」修（本线程就是修复线程）；归节点端的不修，照根 AGENTS.md「职责划分」记一句 |
   | `severe-bug` 确认严重程序故障 | 异常是程序的错（不是机器、线路、外部服务，根 AGENTS.md「职责划分」）且影响登录、下单、支付、订阅拉取、节点连接这些主路径，或在扩大 | 换回上一版：用 create_thread 在运维项目 `xiaobai/pandora-ops` 开一个一次性线程（prod-ops「在哪个项目里做」），交代它照 prod-ops「什么时候自动回滚」下面的命令换回上一版（绑定故障版本），把退出码回给本线程；钱相关的写明，让它先在后台关 `billing.checkout` 再换。归节点端的故障换面板不管用，交代它照 prod-ops「节点在线升级」的「关掉」与「单台退回」止损。之后照 `minor-bug` 修 |
   | `superseded` 已被后续版本替代 | verify-release.sh 打印了「替代」行：最早含它的版本没核就被换掉了 | 先看改动在现在的版本里还在不在（`git diff <提交>^ <提交>` 的改动没被后来的提交退掉）；还在就照上面对实际生效的版本（「对象」行里的版本）重核 |

   ```bash
   exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑
   ssh prod-ro bash -s -- <args 那一行> < .agents/skills/prod-ops/check.sh       # 开发项目，巡检只读账号
   ```

   下结论前重查 `panel-status` 和实际版本，换版或回滚回第 1 步。开发线程只读生产，不下单、支付、发起写请求或造样本。承重改动和报错修复首次正常后，生效满一小时再查一次才算 `ok`。

   **无样本复查**：写清健康证据和缺的触发条件。低概率故障有覆盖原故障的回归测试通过、生产正常且只差故障触发时，附上测试证据，直接停。其余用 building-schedules 设一次最后的复查（有待执行任务选 `not-before`，否则 6 小时后），日程写明这是最后一次；那时仍没样本就停，结论保留「已上线，待自然验证」，不补 `ok`。
5. 在本线程回一句结论（结果、版本、看了什么、数字），不发给升级线程。`ok` 就停下；其余照上表接着做。停下时不归档、不 snooze（根 AGENTS.md「常驻任务与自动化」第 4 条）。节点还没有服务器升到版本线就写「节点包已到面板机，待收敛」，不写 pdnd 通过。

### 核验方法

verify-release.sh 按改到的路径判类型（一个提交可以有几类，每类的证据都要），判不出的按「一般」：check.sh 结论正常、改到的接口有成功样本即可。

| 改动类型 | 判据 | 足以证明正常的证据 |
|---|---|---|
| 登录、认证 | 模块 auth、identity、access，pkg 的 authn、jwtx | 登录与 refresh（会话恢复）升级后有成功请求，4xx、5xx 比例不比对照高 |
| 订单、支付 | 模块 order、payment、ledger、giftcard、promo、commission、catalog，pkg 的 money | 成功下单与支付回调；只读查最近的已付订单都有订阅发放与账本分录，数据巡检没有违例 |
| 订阅 | 模块 subscription、node 的 protocol | 订阅拉取有成功请求、5xx 不变多；探测站的订阅探测能解析、相关协议真连通 |
| 前端 | `panel/frontend` | 正式域名上页面起得来（site-config 有请求），没有新的「启动失败」；改了的页面用 agent-browser 点一遍关键交互 |
| 后台定时任务 | 改到的模块里有 `Periodic` | 新版第一次真实执行成功（`task done`），结果符合预期，失败与积压不比对照多；没到点按无样本复查上限处理（每天跑的如分销到期清理在 UTC 04:17） |
| 节点程序 | `pdnd/`、`nodeapi/` | 节点包随含它的面板版本到面板机，之后面板自己收敛（prod-ops「节点在线升级」），不等人升。版本线是 verify-release.sh「对象 pdnd」那一版（最早含这个提交的 v 标签；节点端版本号沿用最早含这份节点代码的正式标签），`agent_version` 按版本号（`sort -V`）不低于它的服务器才含这次改动。全用巡检账号只读：下面代码块的查询列出就绪服务器的名字、`agent_version`、心跳在不在、名下启用却没在 running 的节点数，过了版本线的服务器要在线、这一列是 0，一台过线的都没有就是无样本（看 serve 日志最近一行「节点收敛」的 `target_version` 与 `state`，目标还不是它、`halted`、`blocked` 照实写进结论）；serve 日志里 `target_version` 是这一版的「节点收敛停发」一行都没有（有就是 `severe-bug` 的线索，照 prod-ops「停发了怎么查」）；探测站真连通；验收条件。观察期：面板判故障证据的窗口是升完 30 分钟，从这台第一次出现在「节点收敛已下发升级」的 `server_ids` 里算起，满 45 分钟（13 分钟任务期限加 30 分钟）再下结论。只看得到主机器（`servers.agent_version` 只记主实例），多机服务器的其余机器核不了，结论里写明 |
| 缺陷修复 | 提交标题是 `fix` 或带「修」 | 验收条件里的原触发条件再次出现，原错误没复发，行为符合预期；没登记验收条件的先从提交说明、关联线程补出来 |
| 新功能 | `feat` 提交 | 写 `Accept: <谁做什么> → <可观察的结果>`，上线后核对开放范围、预期结果和反例。按开工时的标准说清建议保留、调整还是撤掉；没有使用数据就不推断用户偏好，不自动扩大开放范围或下线功能 |
| 性能 | 提交标题是 `perf` | 同等请求量下改到的接口平均耗时、错误率达到提交说明里的预期 |

节点程序那一行的查询在 `node-versions.sql`，经巡检账号的标准输入跑（输出每行「名字 | agent_version | online 或 offline | 没在 running 的启用节点数」），日志用 grep：

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条
ssh prod-ro 'psql -h /var/run/postgresql -p "$(pg_lsclusters --no-header | awk "\$1 == 18 && \$2 == \"main\" { print \$3 }")" -d pandora -qXAt -F " | " -f -' < .agents/skills/verify/node-versions.sql
ssh prod-ro "grep -h '\"msg\":\"节点收敛' /var/log/pandora/serve.log | tail -n 20"
```

新功能和修复每项写一段 `Accept: <触发条件> → <可观察的预期>`，同段续行不空行，多项重复写 `Accept:`。也读「验收：」「验收条件：」段和旧 `track/` 标签。`.githooks/commit-msg` 报读到的段数，缺失只提醒。推送前用 `git log -1 --format=%B <提交> | bash .agents/skills/verify/verify-release.sh --accept` 预览，核对正反例都在，缺了补回提交说明。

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
