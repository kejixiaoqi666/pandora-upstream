---
name: ci-triage
description: pandora 的 CI 变红后怎么查：一条命令把某个提交在 GitHub Actions 上各失败 run 的失败测试、首条报错、SQL 报错、前端、e2e 与浏览器购买路径（Playwright）的失败压成一页，并按已知偶发项、整合问题、前提没满足、已登记的产品问题、真缺陷分流。CI 变红、订阅的 CI 结果回来是失败、合并后主线变红时使用。
---

# CI 变红怎么查

目标：几分钟内回答三件事——哪些测试红了、首条报错是什么、是偶发还是要改代码。各 job 管什么见 verify skill；本 skill 只管「红了之后」。

## 一条命令

```bash
bash .agents/skills/ci-triage/scripts/triage.sh <sha 或分支> [输出目录]
```

- 只读。完整失败日志按 run id 存进输出目录（`<id>.log` 原文、`<id>.txt` 去掉前缀与颜色码），默认 `$TMPDIR/ci-triage-<sha>`。
- 每个失败 run 打印：失败步骤、Go `--- FAIL` 与它上方最近一条 `_test.go:行号:` 报错、SQLSTATE 汇总、vitest 失败与接口状态码、e2e 脚本的首个失败段、浏览器购买路径的失败步骤（下一节）、命中的已知偶发项。
- 要查某个测试的上下文：`grep -n -B30 -- '--- FAIL: <测试名>' <输出目录>/<id>.txt`。

## 分流

0. **先核分支**：工作分支的 run 来自它的 PR（`pull_request`，headBranch 是工作分支），快进进 `dev` 后同一个 sha 还会有 `dev` 的 push run，同一个 sha 推到两个分支也可能把别的分支的 run 算进来。先 `gh run view <id> --json headBranch -q .headBranch` 核一下红的 run 是不是当前分支的；`triage.sh` 传分支名（或 sha 加第三个参数）时只取该分支的 run，只给 sha 时每行带 `[headBranch]`，跨了多个分支会提示。
1. **已知偶发**，不改代码，重跑：
   - Actions 因付款失败没启动 → `gh run rerun <id>`；
   - 同一提交有时先绿、再出一组新运行 → 以最新一组为准；
   - 下面两个 pdnd 测试偶发红过、重跑失败的 job 即绿（`gh run rerun <id> --failed`），根因没查。改动不碰 pdnd 时按偶发处理；重跑还红，或改动碰了对应的包，就当真缺陷查：
     - flesswire 的 `TestAsymmetricMigrationDuringContinuousDuplex`（pandora-native 的「Linux race (rest)」）：`asymmetric_concurrent_test.go:106: 持续传输期间迁移失败：`，后面是 `use of closed network connection` 或 `context canceled`。12-01 红过两次（run 46552999047、46569300651）。
     - kernel 的 `TestExternalMihomoVLESSXUDPInterop`（pandora-native 的「Linux interoperability」）：`vless_mux_udp_mihomo_interop_test.go:125: 目标 0 第 0 轮第 1 个回包没收到：… i/o timeout`。12-01 红过一次（run 46570736966）。
   - 别的红都不算已知偶发：重跑一次还红就当真缺陷查；重跑变绿的，在结论里写明测试名与两次的 run id，交用户决定要不要立项查。
2. **一处报错连带一片**：先看「SQL 报错」和 e2e 首个失败。同一条 SQLSTATE 出现在几个测试里，通常是一条共享查询坏了，修一处全好（旧栈 10-07 的例子：一条查询漏逗号 → 用户端链接 500、几个 PG 用例、expiry/risk e2e、两个前端冒烟一起红）。
3. **整合问题**（几路并行合并后才出现）：
   - 迁移撞号：两路各加了同号的 `panel/db/migrations/NNNNN_*.sql`，goose 报重复版本；后合的那路改号（new-migration skill）；
   - 种子与代码对照：通知模板（`TestSeedTemplatesMatchRegistry`，notify/service）、降级开关（`TestSeedSwitchesMatchMigration`，settings/service），一路加了种子、另一路加了代码常量；
   - depguard：一路加了模块，另一路没重新生成 `.golangci.yml`（lint job 的 `depguardgen -check` 红）；
   - 一路改了签名或口径，另一路的新测试还按旧的写（返回值个数、状态名、枚举个数）；
   - 夹具撞值：test job 里同一个包的 PG 用例共用一个库（包与包之间各用各的），两路在同一个包里的夹具用了同一个邮箱或代码；e2e job 里几个脚本共用一个库。
4. **审计、限频类 e2e**：e2e job 里各脚本从同一来源 IP 打同一个栈（限流已在 job 的 env 里放宽），按 IP 窗口去重的逻辑会被前一个脚本的记录吞掉。先确认是产品语义（要不要豁免）还是脚本假设，再改。
5. **浏览器购买路径**：见下一节。
6. **真缺陷**：先在 orb 里复现（PG 用例用 `make test-pg`，见 verify「连库的测试」；没有库时用例跳过，跳过不等于通过）。修完按 verify skill 重跑改到的包，推到已开 PR 的工作分支，等 PR 上的 CI 结论。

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

## 坑

- 一次推多个提交只有最新那个有 run，旧提交显示「没有 run」不代表没红。
- 前端冒烟里 `500 internal_error` 只有 requestId，没有后端堆栈；按 req_id 去同一 run 的「Stack logs」里找，对应的后端报错也常常在同一提交 panel-newstack 的 test job 里，先看那边。
