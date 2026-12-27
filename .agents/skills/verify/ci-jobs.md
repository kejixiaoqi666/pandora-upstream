# pandora 的 CI：每个 job 管什么

verify skill 的一部分：推送后要知道等哪几个 job、某个 job 为什么红、新加的测试该登记在哪时打开。CI 红了怎么查见 ci-triage skill。

job 清单以 `.github/workflows/` 为准，下表只写看 yaml 看不出的：每个 job 管什么、什么改动之后要特别看它。

| workflow / job | 管什么 | 什么时候要特别看它 |
|---|---|---|
| panel-newstack.yml / lint | golangci-lint（含 depguard 分层），带 `dev` 构建标签再跑一遍；`depguardgen -check` 防 `.golangci.yml` 漂移；Go 缓存裁剪的契约用例（`.github/scripts/go-cache_test.sh`）；deadcode（`.github/scripts/deadcode.sh`，从 `cmd/pandora` 与 `tools/` 出发，只剩测试在调的也算死代码，误报在 `panel/.deadcode-ignore`） | 改了 panel Go 代码、加删模块 |
| panel-newstack.yml / test | PG18 + Redis 上的 `go test -race -p 4 ./...`（PG 用例真跑，每个测试进程一个库；含正式构建不带 `/__dev` 的真编检查），再按 `dev` 标签跑 `TestDev*`；二进制 `migrate up → status → down → up`；`serve` 的 healthz / readyz | 改了 repo、service、迁移 |
| panel-newstack.yml / e2e | 新二进制上 `panel/tests` 的 e2e 脚本（清单是该步骤里的 `for s in …`）与 `invariants.sql` | 改了接口、钱、订单、订阅、风控，或 `panel/tests` |
| panel-newstack.yml / node-e2e | nodesim 冒烟、到期、真 pdnd 的删人断线 | 改了 node 模块、节点通道、`nodeapi`、pdnd 的 node / panel / kernel |
| rollback-compat.yml | PR 对最近已发布的祖先版本做源码演练；dev 对预测基准跑双架构验证。新程序迁移造数 → 旧程序与旧收权脚本接手 → 再升新版。打标签后的补验只提供凭据，不进绿灯闸 | 改了迁移、`configure-app-role.sql`、repo 的 SQL 或模型字段。先查失败原因；不兼容按 new-migration 分版上线。命中 `panel/db/ROLLBACK-BREAKING` 也会失败 |
| panel-frontend.yml / frontend-checks | 前端的 lint（eslint + knip）、typecheck、vitest，再构建 Storybook 并在无头 Chromium 里跑 `npm run test-storybook`（故事与无障碍检查，这一步限时 10 分钟）；装浏览器系统包的脚本（`.github/scripts/playwright-deps.sh`，缓存落空才联网，每次尝试限时、镜像慢就换源）的契约用例 `playwright-deps_test.sh` | 改了 `panel/frontend` |
| panel-frontend.yml / ui-guard | 界面守卫（`tests/ui/`，两端假后端、冻结时钟，job 限时 20 分钟）：运行时样式检查，加上和推送前那个提交逐页截图对比。有意改了界面的那一端，提交说明里要写 `UI-Changed: admin` 或 `UI-Changed: customer`，否则截图不同就红（只改后台页面也一样）；声明过的不同和新截图会对这次再截一遍，两遍不一样的声明了也红（假后端里有随机值或没冻结的时间）。本地复现：`UI_OUT=/tmp/pandora-ui tests/ui/run.sh <base 提交>`，产物名 `ui-guard` | 改了任何页面、组件、样式 |
| upgrade-drill.yml | 真机回滚演练：一次性 runner 上真装上一个 Release，再装起不来的新版核 `upgrade.sh` 自动回滚、启动检查之后才崩的新版核值班手动回滚（约 15 分钟）。只跟 `upgrade.sh`、`install.sh` 等安装升级链的文件走，PR 与 `dev` 都跑；`dev` 上红了绿灯闸不放行 | 改了安装与升级链（触发路径见 yaml）；orb 里跑不了，按 verify「从工作分支到 dev」先在草稿 PR 上过 CI |
| panel-smoke.yml / smoke | 构建真前端并嵌入 `web/`，跑真产物的内嵌契约（`./web/`、`./internal/pkg/webapp/`）；`run-smoke-stack.sh` 起 pandora，页面 schema 解析真响应，Playwright 购买路径（`panel/frontend/tests/browser/`） | 改了前端、接口形状、购买与支付流程 |
| pandora-native.yml | pdnd 的 lint（pdnd-lint：golangci-lint 与 deadcode，误报在 `pdnd/.deadcode-ignore`）、vet / race / 双架构构建、interop、`--self-check` 的能力个数。只跟 `pdnd/`、`nodeapi/`、`proto/` 走；ARM64 race 与 ARM64 vet、真机构建跟着 dev 的推送跑，另有指向 main 的 PR 与手动触发；指向 dev 的 PR 只跑 x64。发版不在 main 上重跑，release.yml 的绿灯闸（`.github/scripts/release-gate.sh`）核 dev 上的结果 | 改了 pdnd 内核或协议 |
| panel-deploy.yml | 已发布迁移冻结与不在事务里的迁移要有登记（`migrations-notx.sh`）；部署脚本桩测试；发版、合并外部 PR、绿灯闸、改动分档的脚本契约（`release_test.sh`、`pr-merge_test.sh`、`release-gate_test.sh`、`lane_test.sh`）；Redis 加固块在各支持版本上起得来；PG18 上属主迁移、收权限、以 pandora_app 跑 serve；备份链（root）；真 nginx 上面板不可用时 API 路径回 502 JSON 信封（root） | 改了 `panel/deploy`（尤其 `nginx-pandora.conf`、`render-nginx.sh`）、`configure-app-role.sql`、迁移里的授权或 SECURITY DEFINER 函数 |
| nodeapi.yml | buf lint、格式、生成代码一致、对上一提交不破坏兼容 | 改了 `nodeapi/` |
| go-vulncheck.yml | govulncheck 扫 panel、pdnd、`tests/subscription-e2e/tools`。**只报告、不挡合并**：结论在 job summary 与 warning 注解里 | 改了 go.mod / go.sum 后看 summary；怎么读见 deps-upgrade |
| subscription-e2e.yml | 订阅渲染端到端矩阵（`tests/subscription-e2e/scripts/run.sh`）：面板渲染的订阅交给 sing-box 与官方 mihomo，经本地 NativeCore 实连；矩阵有 FAIL 就红 | 改了订阅渲染、协议 schema、节点配置文档、pdnd 的 kernel / internal / go.mod；怎么读矩阵见 subscription-e2e |
| gitleaks.yml | 三个 job：用 `.gitleaks.toml` 扫全部历史；旧名守卫 `.github/scripts/legacy-names.sh`（用户端的旧名只许出现在脚本的例外清单里）；说明体检 `.github/scripts/docs-check.sh`（AGENTS.md、`.agents/rules`、`.agents/skills` 里写到的路径、`make` 目标、`npm run` 脚本、skill 名要还在，规则文件头的 globs 要匹配到文件；先跑契约用例 `docs-check_test.sh`）。两个守卫本地都是同一条命令；每个 PR 与 `dev`、`main` 的每次推送都跑，没有路径过滤 | 每次都看：gitleaks 红了就是有密钥或部署专属值进了历史，停下处理，不重跑碰运气；旧名守卫红了按输出改成 `customer` /「用户端」；说明体检红了按「文件:行」改说明（挪了、删了、改名了的东西），确实要写仓库里没有的路径（讲已删的东西、上游文件）才加进脚本的 `ALLOW` 并写原因。删、挪、改名文件和 Makefile 目标、npm 脚本后本地先跑一遍 |
| cache-gc.yml | 清 Actions 缓存，每天一次；`dev` 每次推送由 panel-newstack.yml 与 pandora-native.yml 最后的 cache-gc job 调同一个脚本（`.github/scripts/cache-gc.sh`）再清一次，用的是推上来的那个提交里的规则，清不掉不算红：写缓存的分支上同一前缀只留最新创建的一份，其余 ref（`main`、PR、别的分支、标签）下与不归该分支写的种类全删；用量写进 job summary，超过 8 GB 发 warning。规则与前缀的约定在文件头。只有 `.github/actions/branch-cache/writers` 里的分支写缓存（`dev` 写全套，`main` 不写），PR 与工作分支只读 | 新加缓存要走 branch-cache，键照文件头的格式起名；定时与手动触发只认 `main` 上的文件 |
| release.yml | 推 `v*` 标签后，`.github/scripts/release-gate.sh` 核对上次发布以来 dev 必跑工作流的最新结果、触发范围和节点端 ARM64 race。并行核对生产基准的回滚凭据，不匹配就重跑。必跑检查缺失、失败或查不到结果都不出包。通过后组双架构包、出来源证明、建 Release；手动演练只出 artifact | 发版与演练，见 release |

Go 构建缓存（`.github/actions/go-cache`）：job 开头只恢复，每个缓存名只有一个 job 在最后一步调 `go-cache/save` 存（面板普通构建的 `panel-build` 由 panel-newstack.yml 的 node-e2e 存，四个测试分片各存各的：`panel-binary`（lint 也读它）与 `panel-race-<分片>`），键带提交、`dev` 上每次推送重存一份（新编的内容不到一成就不存，除非恢复出来的那份裁掉了三成以上），存之前裁掉没用到的条目。模块缓存存之前删掉各模块的 zip（编译用不到，占一半体积）。新加要编 Go 的 job：读现成的缓存名就只调 `go-cache`；起新缓存名的，在最后一步加 `go-cache/save`，否则这份缓存永远是空的。

新加不需要数据库和 root 的部署桩测试，补进 panel-deploy.yml 里两处 `tests=(...)` 清单；新加 e2e 脚本，补进 panel-newstack.yml 对应步骤的 `for s in …`。

路径过滤：只改文档（仓库根的文档与任意目录下的 `*.md`，`panel/deploy/RUNBOOK.md` 除外）只触发 gitleaks.yml；改了哪个目录触发哪些 workflow，看各 yaml 的 `paths`。分支规则集 `protect-main-dev` 只管 `dev`、`main` 禁止强制推送和删除，不设必需检查：只有 gitleaks.yml 每次都跑，其余都按路径过滤，被跳过的必需检查会一直挂着，既卡 PR，也卡往 `main` 的快进推送（现在不走 PR）。以后要设，得先加一个总是运行的汇总 job 当必需检查。

取消旧 run：各 workflow 的 `concurrency` 让同一 PR 的新推送取消还在跑的旧 run（旧 sha 的 run 显示 cancelled）；`main`、`dev` 按提交分组，每次推送的 run 都跑完、不被下一次推送取消，所以「等 `dev` 上这次推送的结论」总等得到。被取消的 run 不算通过。
