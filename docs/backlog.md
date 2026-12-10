# 面板待办清单

有想法就记进来，做完就删掉：

- 记：在 Space 里说「记一下：……」，就开线程把这条按下面的格式写进对应的节，合进 `dev`。合入前审查的小建议也记在这里（见 reviewing-changes skill）。
- 做：说要做哪一条，做它的线程做完在同一次改动里把这条删掉；只做了一部分的，改写现状与要做，留下没做的。
- 清：每周二的维护任务对照代码，删掉已经做完的条目。
- 删条目不重排编号，代码和别的说明按「第 N 条」引用；新条目接着本节现有最大的编号往下排。

面板重构时的前后端接口契约（原在 `panel/docs/redesign/`）已删除，以后以代码为准。删除前（2026-10-06）逐条核对过契约里的全部「待补」标记、第 5 节待决与定案（D-x-n）、第 7 节既有缺陷；下面只列核对时仍未实现或只实现了一部分的条目。2026-10-13 换栈（P7）后按新代码复核：原第 1、2 条已修，原第 3、4 条随旧代码删除不再适用（新栈 node 模块没有「换池冻结」这一概念，`PATCH` 改池不另做冻结检查）。11-30 复核：「前端」原第 1 条（设备策略「接近上限」按邮箱找用户）已修（`DevicePolicy.tsx` 按行里的 `user_id` 直接打开用户详情），删去；原第 2 条（续费遇价格下架不进改价视图）已由 C1a 做完（确认页按 `fields.reason = price_gone` 重新报价、改选同样时长、标「原价格已调整」），删去；12-03：「前端」第 4 条（中转线路不打 Reality 专属 short_id 水印）已修（`relayRenderNode` 随父节点带上 `RealitySIDMark`，单测与 subscription-e2e 的 `<id>-relay-sid` 用例守着），删去；其余条目保留原编号。

「出处」指原契约的节号或条目，原文可在 git 历史里按契约路径查。

## 前端

3. **到期删掉用户端浏览器存储的改名搬迁（2027-01-29 起）**
   - 要做：2027-01-29（N1 合入日 2026-11-30 加 60 天；实际合入晚了就顺延同样天数）之后，删掉 `panel/frontend/src/core/theme-boot.js` 里「一次性搬迁」那一段，和 `panel/frontend/tests/theme-boot.test.ts` 的 `moves the pre-rename customer keys` 与 `panel/frontend/tests/browser/customer-session.spec.ts` 的 S2 一起删。
   - 现状：改名批次 N1 把 localStorage 的 `pandora-portal-session`、`pandora-portal-appearance` 改名为 `pandora-customer-*`。升级前就登录着的浏览器，第一次打开新版页面时由这段搬过去。用户端会话最长 30 天，留够 60 天，之后还没打开过的浏览器本来也该重新登录了。
   - 同一天一起删：`.gitignore` 里的 `/panel/web/portal/*`（本机构建过旧版的开发机上留着的旧嵌入目录，删之前提醒开发者删掉那个目录），以及 `.github/scripts/legacy-names.sh` 里对应的例外。
   - 新旧页面同时开着时的副作用（不掉线，搬迁删掉时自然消失，不用修）：两边的跨标签页广播频道名不同（`core/token.ts` 的 `authChannelName`，旧 `pandora-portal-auth`、新 `pandora-customer-auth`），
     - 在新标签页退出，旧标签页收不到广播，要等它下一次请求回 401 才知道已退出；
     - 没有 BroadcastChannel 的老浏览器（如 Safari 15.4 以前）改听 storage 事件，新页面搬迁时删掉旧登录标志，旧标签页就把自己清成未登录（`token.ts` 的 `onStorage`）。服务端会话还在，刷新就好。
   - 出处：合并规划第 11 节「浏览器里已有的登录状态不掉线」。

5. **发版绿灯闸的两处小缺口**
   - 现状：`.github/scripts/release-gate.sh` 比对 ARM64 覆盖时只比 `pdnd/`、`nodeapi/`、`proto/`（不含 .md）。`pdnd-race-shard.sh`、`pandora-native.yml` 改了以后，被认的祖先 run 跑的测试脚本可能和现在的不同；`pdnd/upgrade/keys/` 整个目录被 `go:embed`，里面的 `.md` 也不参与比对，目前无害。找 ARM64 run 时翻全部成功的 pandora-native run，很久没动节点端时会慢一些，找不到时拒绝而不是放行。
   - 要做：真碰到误放或太慢时再收紧比对范围、限定翻页。
   - 出处：发版提速（main 快进、ARM64 挪到 dev）合入前审查的小建议，2026-12-04。

6. **节点闸门 README 的端口说明漏了 19003**
   - 现状：`pdnd/tests/perf/gate/README.md` 安全前提一段写 target 监听「19000–19002」，`vless_vision_tls13` 吞吐场景加了 target 的 `--tls-sink`（19003，同样监听 load1 内网地址、前提相同），文档没跟上。不影响运行。
   - 要做：把端口范围改成 19000–19003。
   - 出处：#157（节点闸门补回三项）合入前审查的小建议，2026-12-04。

7. **分享文字里的下载地址没过 `usableDownloads`**
   - 现状：`common/downloads.ts` 的 `usableDownloads` 只放行 https，但 `shareMessage` 把后台填的地址原样拼进分享文字（来源是管理员，风险低）。同条原有的「加油包入口按开关隐藏」「加油包空状态单独一句话」12-04 已做（`MySubscriptions` 按开关回空 `boosts`，确认页加油包空状态「现在买不了流量加油包」），删去。
   - 要做：分享文字里的下载地址也过一遍 `usableDownloads`。
   - 出处：#156（流量加油包用户端入口）合入前审查的小建议，2026-12-04。

8. **深色主题迁移 00215（原 00213，合 #161 时改号）的行为回归**
   - 现状：`appearance/service/tokens_test.go` 的种子对照只解析迁移里 SET 的 JSON，不执行 WHERE 与 Down。审查时用临时 PG 实测过：旧默认值会升级，改过的内置主题与自定义主题不动，Down 能还原。但这些没有固化成用例。
   - 要做：补一条 PG 用例，覆盖旧默认升级、改过与自定义不动、Down 还原。
   - 出处：#162（用户端三页按展示稿落地）合入前审查的小建议，2026-12-04。

9. **用户端提醒卡的本地存储只许存什么值**
   - 现状：`tests/xss-sinks.test.ts` 只把 `customer/Notices.tsx` 登记进 localStorage 文件白名单。审查时核过它只存公告 id 与「o:订单 id / a:公告 id」这类键，不含金额、正文、令牌，但没有用例钉住值的形状。
   - 要做：给 Notices 的存储读写补一条用例，断言写进去的键与值只有 id 形状。
   - 出处：用户端最少样式版（v2026.12.11）合入前审查的小建议，2026-12-06。

10. **假后端里分销商改客户密码还按「8–128 位」校验**
   - 现状：口令预检收成 `core/password.ts` 的 `passwordProblem`（与后端 `crypto.ValidatePassword` 共用 `core/password-cases.json`）时，换掉了前端 5 处预检和假后端 3 处校验。`panel/frontend/dev/mock/customer/reseller.ts` 的 `POST /v1/me/reseller/subscriptions/:id/password` 还按长度 8–128 拒绝。只影响假后端演示，真接口不受影响。
   - 要做：先对照 Go 里这个接口实际用哪条规则（客户账号密码不一定是登录口令规则），假后端照它改，有现成的就用 `passwordProblem`。
   - 出处：口令预检与后端同规则（#184）合入前审查的小建议，2026-12-07。

## 面板

1. **后台用户搜索审计摘要隐去令牌的判定**
   - 现状：后台用户搜索支持贴订阅令牌找人（identity `maybeSubToken`）。审计摘要（`userFilterDigest`，批量预览、导出、封禁、群发共用）按同一个判定隐去搜索词：不含 @ 与空白、不短于 16 字符、不是 UUID 的才隐去。两个边角：搜索词连着别的文字（「链接 https://…/令牌」）或查询串里带 @ 时不隐去，令牌原文会进审计（改动前就这样）；反过来，像 `corp-example.com` 这样的长普通词也会被隐去，事后查不到当时按什么圈的人。
   - 要做：真碰到时改成「搜索词里能取出不短于 16 位的令牌形片段就隐去」，或改记搜索词的截短哈希。
   - 出处：按订阅令牌找用户合入前审查的小建议，2026-12-06。

2. **订阅不活跃暂停：预告的去重轮次与重新计时的入口**
   - 现状：预告通知的去重键带「轮次」（判定起点的 Unix 秒）。预告后又用起来会清掉预告标记，但轮次不变，同一轮里再次不用时，第二次预告被 notify 去重吞掉，标记照记，3 天后照停，用户只收到过第一次预告。另外，重新计时（`restartInactivity`）只接在用户续费、延期、换套餐上，后台换套餐（`AdminChangePlan`）、后台改到期（`AdminSetPeriodEnd`）和分销首次激活仍按旧起点算。
   - 要做：清预告时换一个新轮次（或把清除次数并进去重键）；后台换套餐、改到期、分销激活是否重新计时，按已定的「续费、延期、换套餐重新计时」口径补齐。
   - 出处：订阅不活跃暂停（原 PR #201）合入前审查的小建议，2026-12-10。
