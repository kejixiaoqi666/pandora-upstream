---
name: ci-triage
description: pandora 的 CI 变红后怎么查：一条命令把某个提交各失败 run 的首条报错压成一页，按偶发、整合问题、前提没满足、已登记问题、真缺陷分流。CI 变红、订阅的 CI 结果是失败、合并后主线变红时使用。
---

# CI 变红怎么查

目标：几分钟内回答三件事——哪些测试红了、首条报错是什么、是偶发还是要改代码。各 job 管什么见 `.agents/skills/verify/ci-jobs.md`；本 skill 只管「红了之后」。

单纯修 CI 只重跑相关检查。修复引入新的承重逻辑时按 reviewing-changes skill「选哪种」判断新增范围。

## 一条命令

```bash
bash .agents/skills/ci-triage/scripts/triage.sh <sha 或分支> [输出目录]
```

- 查某一次推送就传那次的 sha 和分支：`triage.sh <sha> <输出目录> dev`。只传 `dev` 取的是 `origin/dev` 现在的头，可能已经不是红的那个提交。
- 只读（开头会 `git fetch origin`）。完整失败日志按 run id 存进输出目录（`<id>.log` 原文、`<id>.txt` 去掉前缀与颜色码），默认 `$TMPDIR/ci-triage-<sha>`。
- 每个失败 run 打印：是不是接着别人的红（分流第 1 条；比的是每个失败 job 最先红的那一步）、失败步骤、Go `--- FAIL` 与首条 `_test.go:行号:` 报错、SQLSTATE 汇总、vitest 失败与接口状态码、e2e 脚本的首个失败段、浏览器购买路径的失败步骤（下一节）、命中的已知偶发项。
- 要查某个测试的上下文：`grep -n -C30 -- '--- FAIL: <测试名>' <输出目录>/<id>.txt`。

## 分流

0. **先核分支**：工作分支的 run 来自它的 PR（`pull_request`，headBranch 是工作分支），快进进 `dev` 后同一个 sha 还会有 `dev` 的 push run，同一个 sha 推到两个分支也可能把别的分支的 run 算进来。先 `gh run view <id> --json headBranch -q .headBranch` 核一下红的 run 是不是当前分支的；`triage.sh` 传分支名（或 sha 加第三个参数）时只取该分支的 run，只给 sha 时每行带 `[headBranch]`，跨了多个分支会提示。
1. **先看是谁弄红的**：`triage.sh` 在每个失败 run 下先打印「是不是接着别人的红」（`dev` 的推送按提交先后判，PR 的 run 按它开跑时 `dev` 的样子判）。
   - 「这次推送新弄红的」「这条分支自己的红」，或接着别人的红但「失败步骤和它不同」：是这次改动的，往下查。
   - 「失败步骤和它相同」只说明同一步失败。用 `gh run view <先红的 run id> --log-failed` 对照本次日志。新增的失败测试、不同的报错或拿不到日志的，自己往下查。只有确认是同一个问题才交给先红的线程修，不重复修、不重跑。接着看「之后」那一行：
     - 「转绿了」：`dev` 上的不用再做什么（发版绿灯闸只看每个 workflow 最新的一次，转绿的那次已经含这次改动）；PR 上的把分支 rebase 到最新的 `origin/dev` 再推一次，重跑没用（重跑测的还是当时红着的那个 `dev`）。
     - 还没转绿：设一次性日程 15 分钟后重跑本脚本（building-schedules；面板提交并进已有的「面板跟踪」），不在 shell 里等。先红的线程（脚本打印的跟进线程）用 get_thread_status 看是停着的，才照 release skill「发版时 dev 的 CI 红了」提醒它一次（线程标签 `ci-red-<提交前 7 位>` 去重）；先红的提交没有尾注的，当成自己的红往下查。
   - 「暂时不判」：等前面的 run 跑完再重跑本脚本。「不判」：当成自己的红往下查。
2. **已知偶发**，不改代码，重跑：
   - Actions 因付款失败没启动 → `gh run rerun <id>`；
   - 同一提交有时先绿、再出一组新运行 → 以最新一组为准；
   - 别的红都不算已知偶发：重跑一次还红就当真缺陷查；重跑变绿的，在结论里写明测试名与两次的 run id；同一个测试 7 天内第二次这样，在开发项目开一个线程修掉偶发，不问用户；pdnd 的测试不开，照下面第 7 条的 pdnd 那一项通知。
3. **一处报错连带一片**：先看「SQL 报错」和 e2e 首个失败。同一条 SQLSTATE 出现在几个测试里，通常是一条共享查询坏了，修一处全好（旧栈 10-07 的例子：一条查询漏逗号 → 用户端链接 500、几个 PG 用例、expiry/risk e2e、两个前端冒烟一起红）。
4. **整合问题**（几路并行合并后才出现）：
   - 迁移撞号：两路各加了同号的 `panel/db/migrations/NNNNN_*.sql`，goose 报重复版本；后合的那路改号（new-migration skill）；
   - 种子与代码对照：通知模板（`TestSeedTemplatesMatchRegistry`，notify/service）、降级开关（`TestSeedSwitchesMatchMigration`，settings/service），一路加了种子、另一路加了代码常量；
   - depguard：一路加了模块，另一路没重新生成 `.golangci.yml`（lint job 的 `depguardgen -check` 红）；
   - 一路改了签名或口径，另一路的新测试还按旧的写（返回值个数、状态名、枚举个数）；
   - 夹具撞值：test job 里同一个包的 PG 用例共用一个库（包与包之间各用各的），两路在同一个包里的夹具用了同一个邮箱或代码；e2e job 里几个脚本共用一个库。
5. **审计、限频类 e2e**：e2e job 里各脚本从同一来源 IP 打同一个栈（限流已在 job 的 env 里放宽），按 IP 窗口去重的逻辑会被前一个脚本的记录吞掉。先确认是产品语义（要不要豁免）还是脚本假设，再改。
6. **浏览器购买路径**：见下一节。
7. **真缺陷**：红在 pdnd 的用例或 pdnd 的 job 上，先看是不是本线程的提交弄红的（比如改了 `proto/`、`nodeapi/` 的契约）：是就修自己的提交，照下面交付；不是就不修 pdnd，照根 AGENTS.md「职责划分」通知 xiaobai 后停下。其余的先在 orb 里复现（PG 用例用 `make test-pg`，见 verify「连库的测试」；没有库时用例跳过，跳过不等于通过）。修完按 verify skill 重跑改到的包，再按红在哪交付：
   - 红在已开的 PR 上：推到那个 PR 的工作分支，等 PR 上的 CI。
   - 红在 `dev` 上：从最新的 `origin/dev` 切工作分支修，照 verify「从工作分支到 dev」往前加提交合进 `dev`（orb 里复现不了、只在 CI 上红的先开 draft PR），不回退 `dev` 的历史。
8. **超时**不算已知偶发：重跑一次还超时就当真缺陷。要么修慢的地方，要么拿同机改前改后的耗时数字再调上限，不靠加大上限或加重试转绿。

## 浏览器购买路径（panel-smoke 的 Playwright 步骤）红了

做法与约定在 `.agents/rules/frontend-browser-e2e.md`（查 CI 时先读它）。`triage.sh` 已经做了前三步：

1. **先看结果表**：脚本从同一 run 的完整日志里取「Browser path table」那步的输出（job summary 里也是这张表），按最后一列分三类：
   - 「失败」：这次红的原因，逐条列出步骤 id、页面上看到的和截图名；
   - 「失败（产品问题）」：`paths.ts` 的 `PRODUCT_ISSUES` 里已登记、测试是 `test.fixme`，不跑，不是这次红的原因；
   - 「未执行」：同一个 test 里前一步先失败，或在步骤之外就报错了（登录、种子），看失败那步和报错。
2. **再看报错**：Playwright 的失败标题（`N) tests/browser/<文件>:<行> › <test> › <步骤>`）和 `Error:` 行。
3. **认出前提没满足**（不是页面回归，先查栈与种子）：
   - 「用户端报价的最低付款额 90 秒内没变成 100」：种子没能把站点最低付款额压到 ¥1.00（其他 CNY 渠道没暂停、或网关渠道缓存没过期）；凑最低额、免零头、低于最低额这几步都会跟着错；
   - 「返回 429」「rate_limited」：来源 IP 没换开、限流打满（每步要用 `freshIp`）；
   - 「套餐 … 没发布出去」「SQL 夹具「…」失败」：种子或夹具本身坏了；
   - `POST /v1/auth/login 返回 500` 一类接口 5xx：后端问题，按 requestId（`X-Request-ID`）去同一 run 的「Stack logs」步骤里找 pandora 的日志行。
4. **要看截图和 trace 时**才下产物（十几到几十 MB）：`gh run download <id> -n browser-paths -D <目录>`，看 `shots/<步骤>-fail.png` 和 `test-results/*/trace.zip`（`npx playwright show-trace`）。Playwright 的 `error-context.md` 取的不一定是出错的那个页面。
5. **分流**：页面文字或结构改了、测试没跟，就同改 `tests/browser`（规则 screens-customer.md、screens-admin-billing.md 有这条）；产品问题一时修不了的 `test.fixme` 与 `PRODUCT_ISSUES` 做法见 `.agents/rules/frontend-browser-e2e.md`；修好了已登记的问题要去掉那一行，否则表里一直显示「失败（产品问题）」。

## panel-frontend 的 Storybook 与界面守卫红了

`triage.sh` 不解析这两个，在它存下的 `<id>.txt` 里自己找：`grep -n -E 'Test Storybook|UI guard|has timed out|Timed out|TimeoutError|exceeded' <输出目录>/<id>.txt`。

- **Storybook**（frontend-checks 的「Test Storybook (headless Chromium)」，这一步限时 10 分钟）：看失败的 story 名和 `Error` 行。本地复现：先 `amp orb service stop storybook`，在 `panel/frontend/` 下跑 `npm run test-storybook`；2 核 orb 负载高时本身会超时，那不算 CI 失败的证据。
- **界面守卫**（ui-guard job，限时 20 分钟；超时值看 `tests/ui/playwright.config.ts` 文件头）：先看 job summary 是哪一种红。
  - 「截两遍不一样」（用例名带「截两遍一致」，run.sh 的第 3/3 遍）：这次的提交让同一份代码每次截图都不一样，补尾注没用。去 `dev/` 假后端把 summary 列出的那几张背后的随机值按账号或种子固定住、时间从 `mockNow()` 取，先例 be707e942（两步验证密钥）、44e7f02f5（种子订阅令牌）。改完本地跑同一条 `run.sh`，第 3/3 遍通过才算好；不加重试、不放宽像素容差。
  - 和 base 不同：有意改的就补 `UI-Changed: <端>` 尾注（`.agents/skills/verify/ci-jobs.md` 的 ui-guard 一行），红在 `dev` 上怎么补见 `panel/frontend/tests/ui/run.sh` 文件头。没改那一端却不同，多半是更早的提交带进了随机值：在 dev 上往前找第一个声明了这一端、summary 里有同一张的提交，按上一条修。
  - 运行时检查红了按报错改页面或 `tests/ui/pages.ts`。
  产物：`gh run download <id> -n ui-guard -D <目录>`；本地复现：`UI_OUT=/tmp/pandora-ui tests/ui/run.sh <推送前的 dev 提交>`。

## 坑

- 一次推多个提交只有最新那个有 run，旧提交显示「没有 run」不代表没红。
- 前端冒烟里 `500 internal_error` 只有 requestId，没有后端堆栈；按 req_id 去同一 run 的「Stack logs」里找，对应的后端报错也常常在同一提交 panel-newstack 的 test job 里，先看那边。
