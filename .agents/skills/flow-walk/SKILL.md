---
name: flow-walk
description: pandora 的产品验证：像用户一样用浏览器（一律 ego-browser，`ego-browser nodejs` 跑脚本；不用内置浏览器）把门户和后台的业务流程真点一遍（注册登录、买套餐、续费、换套餐看报价、加流量包、添加到 App、兑换卡、换新链接、钱包；后台开单、换发链接、加时长、重置流量、加服务器拿接入命令、建节点），每步读页面文字或截图核对，出一张记录表证明功能真能用。改了门户或后台的页面和流程后、验收前端分支、用户说「点一遍」「走一遍流程」「像用户一样验证」「功能真能用吗」时使用；新手看不看得懂、符合不符合直觉用 ux-review。不覆盖单元测试与 CI（见 verify）、接口级 e2e（panel/tests/*.sh）、订阅渲染（subscription-e2e）。
---

# 像用户一样走一遍流程

目标：改完页面后，证明「在浏览器里点得通」，不是「测试绿了」。每一步有页面上的文字或截图作证据。

和别的验证的分工：

| 要证明什么 | 用什么 |
|---|---|
| 代码对不对、CI 绿不绿 | verify |
| 接口在真库上的行为 | `panel/tests/*.sh`（CI 冒烟栈上跑） |
| 页面拿真数据不崩 | `panel/frontend/tests/smoke/`（CI） |
| 订阅文件能渲染、能连 | subscription-e2e |
| 购买路径（新购、续费、换套餐、流量包、礼品卡、换链接、后台开单）每次改动后自动在页面上点一遍 | `panel/frontend/tests/browser/paths.ts`（Playwright，CI 冒烟栈上跑，见 `.claude/rules/frontend-browser-e2e.md`） |
| 新手看不看得懂、好不好用 | ux-review |
| **CI 测不到的「点得通」**：测试机真后端、手机宽度、视觉、注册登录、添加到 App、后台加时长与重置流量等 | **本 skill** |

用哪个浏览器：**一律 ego-browser**（用户 10-20 定默认，10-21 定不再用内置浏览器 `mcp__Claude_Browser__*`）。`ego-browser` 报连接错误时按它的 `references/install.md` 排查，仍不行就停下告诉用户，不换别的浏览器。

## 先选环境

| | 假后端（本机） | 测试机真后端 |
|---|---|---|
| 起法 | `bash .agents/skills/flow-walk/scripts/mock-up.sh up` | 按 `panel/deploy/install.sh` 装好的面板，别名与后台前缀看 `~/ai/servers/README.md` 和 `ops-local/` |
| 速度 | 秒级起，状态在内存，重启复原 | 数据真实，状态累积 |
| 能验 | 页面交互、文案、表单校验、错误态；页面按契约走通 | 真实数据流：下单入账、佣金、订阅文件、节点接入、权限 |
| 不能验 | 后端逻辑、真支付、真节点、邮件 | 破坏性场景（空/错/慢）造不出来 |
| 账号 | 门户 `user@example.test`，后台 `admin@example.test`，口令见 `panel/frontend/dev/mock-api.ts` 的 `MOCK_ACCOUNTS`（以它为准） | 管理员由 `install.sh` 首装时建，或按 `panel/deploy/RUNBOOK.md`「管理员进不来」一节用 `pandora admin create --email … --password-stdin` 建；凭据在 `ops-local/<目录>/admin-cred.txt`、`admin-path.txt`（0600；一次性测试机不建 1Password 条目，红线见根 CLAUDE.md） |

怎么选：
- 改的是页面布局、文案、表单、前端状态：只跑假后端。
- 改的是接口、金额、履约、权限，或要出验收结论：假后端过一遍，再在测试机上过一遍。
- 假后端上的「通」只证明页面符合契约。钱和订阅的对错以测试机为准。
- 测试机只有一台时，**压测、复测期间不要跑**（先和主 Agent 确认），登录和下单会混进压测的数据与限流里。

### 假后端

- 起停（从仓库根执行）：`mock-up.sh up [前端目录]`、`down`、`status`。
  - 起 `npm run dev:portal`（`http://127.0.0.1:5181`）和 `npm run dev:admin`（`http://127.0.0.1:5182`），绑 127.0.0.1，端口写死并加 `--strictPort`，被占就报错，不换端口、不抢。
  - 避开 8766（别的任务的原型服务器）和 5191 起的端口（ux-review 的 `mock-multi.sh`）。
  - 要测 worktree 就传它的 `panel/frontend`；没有 `node_modules` 先在那里 `npm ci`（期间别跑 go 命令，见根 CLAUDE.md）。
  - 用完 `mock-up.sh down`。
  - 只想截几张图、读几页文字，不必点流程：用 run-pandora 的 `driver.mjs`（Playwright，自带起停）。
- 登录：假账号是项目夹具里的测试值，agent 可以自己在登录页填（只限本机假后端）。
- 门户场景：`POST /v1/__mock/portal-scenario {"name": "..."}`，不需要令牌，切换即重建全部状态；场景名与含义见 `panel/frontend/dev/mock/portal/scenario.ts` 与 `.claude/rules/frontend-mock.md`。
  - 在页面里切：`await page.fetch('/v1/__mock/portal-scenario', { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify({ name: 'empty' }) })`，然后 `page.reload()`。
  - 流程默认在 `default` 场景走，空态与错误态各挑一个场景补一遍。
- 假收银台：门户下单选支付方式后，页面跳 `/v1/__mock/cashier?...`，点「模拟支付成功」回到门户；「模拟支付成功但回调丢失」用来看确认中状态。
- 注册：验证码固定 `123456`，也会显示在表单提示里。

### 测试机

- 面板怎么装、后台前缀、管理员账号：先读 `~/ai/servers/README.md` 找到那台，再读它目录下的 `AGENTS.md`，装机用 `panel/deploy/install.sh`。仓库里不写任何 IP、域名、前缀。
- **登录由用户本人在浏览器里完成**（门户口令、后台口令、后台写操作弹出的重新认证口令都一样）。agent 不输入口令和令牌：打开登录页后 `await task.handOff()` 结束本轮，告诉用户在哪个标签登录；用户说「已登录」后 `takeOverTaskSpace(<spaceId>)` 接回同一个 TaskSpace 接着点（见下「操作方法」）。
- 支付：真支付渠道在测试机上通常没配。买套餐有三条路，走哪条由当次任务定：
  - 先在后台给用户调余额，结账页的「用余额」开关（默认打开）全额抵扣；
  - 后台人工开单选「赠送」或「线下已收款」；
  - 配了演示渠道时，走渠道自己的回调（参考 `panel/tests/epay_e2e.sh`）。
- 注册要邮件验证码：测试机没配邮件渠道就不测注册，用管理员建好的账号走登录，在记录里写明原因。
- 登录、注册等认证入口按来源每分钟限 `ratelimit.auth_per_min` 次（缺省 10），同一账号连续输错 10 次停 15 分钟；反复登录会撞上，别循环刷新、别反复重登。

## 操作方法（ego-browser）

动手前先跑一次 `ego-browser skill` 读当期用法（输出长就重定向到 scratchpad 分段读，见 ego-browser skill）。下面只写本项目要注意的。

1. **一个目标一个 TaskSpace。** 一次 flow-walk（例如「门户买套餐 + 后台开单，提交 abc123」）只开一个 TaskSpace，第一轮打印 `spaceId`，之后每轮 `taskSpace(<spaceId>)` 续上；页面用 `p1`，要同时开门户和后台再 `task.newPage()` 得 `p2`。卡住、超时也在同一个 space 里恢复，不新开 space。全部走完最后一轮 `await task.finish({ keep: [] })`；停下等用户（handOff）或出错中止时不调 `finish`。
2. **它跑在用户真实的浏览器资料里。** 带着用户自己的登录态与 cookie：只开任务要的地址，不碰无关站点和账号，不读别的站点的 cookie。要清登录态先读 ego-browser 的 `references/clearing-state.md`：只用 `Storage.clearDataForOrigin`（本源）或 `Network.deleteCookies`（单个 cookie），**不用** `Network.clearBrowserCookies`、`Network.clearBrowserCache`，那会清掉用户整个资料、无法恢复。
3. **每轮一个完整脚本**（heredoc 喂给 `ego-browser nodejs`）。脚本跑在 Node 里，页面里的代码放进 `page.evaluate()`；文件路径一律绝对路径，截图写会话 scratchpad。一轮里把能预见的几步连着做完，最后打印 `page.snapshot()` 给下一轮用。样板：

   ```bash
   ego-browser nodejs <<'EOF'
   const task = await taskSpace("flow-walk 门户买套餐 abc123");   // 之后各轮：await taskSpace(<spaceId>)
   const page = task.page("p1");
   // 视口每轮都要重设：仿真只在本轮生效，脚本一结束就复原（10-20 实测）
   await page.cdp("Emulation.setDeviceMetricsOverride", { width: 1280, height: 900, deviceScaleFactor: 1, mobile: false });
   await page.goto("http://127.0.0.1:5181/#/plans");
   await page.waitForSelector("text=选购", { timeout: 10_000 });
   console.log({ spaceId: task.spaceId });
   console.log(await page.snapshot());
   EOF
   ```

4. **两种尺寸都走。** 桌面 `{ width: 1280, height: 900, deviceScaleFactor: 1, mobile: false }`，手机 `{ width: 375, height: 812, deviceScaleFactor: 3, mobile: true }`，都用 `Emulation.setDeviceMetricsOverride`，**放在每轮脚本开头**（上一轮设的不会留下来）。每条流程至少在桌面完整走一遍，手机上走关键几步（导航、表单、弹窗是否可点、有没有横向滚动：`document.documentElement.scrollWidth > clientWidth`）。
5. **深色**：面板只认 `<html data-theme>`，来源是 `localStorage['pandora-theme']`，不跟随系统，所以 `Emulation.setEmulatedMedia` 的 `prefers-color-scheme` 没用。切深色 `page.evaluate(() => localStorage.setItem('pandora-theme', 'dark'))` 后 `page.reload()`，切回 `removeItem`。
6. **文字用 snapshot，截图只核视觉**（布局错位、遮挡、截断、颜色与状态标签、深浅色、手机宽度）。`page.snapshot()` 只拍当前视口，长页面用 `{ scope: "full_page" }`；截图 `page.screenshot({ path: "<scratchpad 绝对路径>/x.png" })` 后用 Read 看。
7. **`page.evaluate` 有约 15 秒的安全上限**：轮询、批量读取都要在 15 秒内结束，长循环按页面或模块拆成几次调用。超时报错里看 `mayHaveLateEffects`，为真就先 `reload` 再继续，免得重复点。
8. **写操作要核对两层。**
   - 页面层：toast 文字、列表里的新行、状态标签。
   - 接口层（需要时）：ego 没有网络面板，在动手前装一个只记录不改动的 fetch 记录器（前端经全局 `fetch` 发请求，`src/core/api.ts`），操作后取出来看状态码和响应体：

     ```js
     await page.evaluate(() => {
       if (window.__pdLog) return
       window.__pdLog = []
       const orig = window.fetch
       window.fetch = async (...args) => {
         const res = await orig(...args)
         const url = String(args[0] instanceof Request ? args[0].url : args[0])
         if (url.includes('/v1/')) res.clone().text().then((body) => window.__pdLog.push({ url, status: res.status, body: body.slice(0, 2000) }))
         return res
       }
     })
     // ……点按钮……
     console.log(await page.evaluate(() => window.__pdLog.splice(0)))
     ```

     记录器在 `reload`、整页跳转（假收银台）后就没了，要重装。响应里的令牌、链接尾号以外的密钥不抄进记录。
   - JS 报错：本轮开头 `page.cdp("Page.addScriptToEvaluateOnNewDocument", { source: "window.__pdErr=[];addEventListener('error',e=>__pdErr.push(String(e.message)));addEventListener('unhandledrejection',e=>__pdErr.push(String(e.reason)));const ce=console.error;console.error=(...a)=>{__pdErr.push(a.map(String).join(' '));ce(...a)}" })`，再 `reload`，最后读 `window.__pdErr`（只在本轮有效，加载期的报错也收得到）。
   - 本表「要核对的结果」一列写的是页面文字，接口层只在标了「接口」的步骤看。
9. **每步记一行**，不攒到最后补（格式见下）。失败不重试到绿：记下实际表现，截图，停下报告。
10. **别在已有数据上做不可逆的事。** 测试机上只动自己建的测试用户和订单；删除、取消订单类操作只对自己下的单做。
11. 收尾：`task.finish({ keep: [] })`，`mock-up.sh down`。

### 记录格式

一张表，一步一行：

| 流程 | 步骤 | 期望 | 实际 | 截图 | 结论 |
|---|---|---|---|---|---|
| 门户·买套餐 | 3 提交订单 | 弹出支付方式选择 | 同期望 | 无 | 通过 |
| 门户·换套餐 | 2 看报价 | 出现「剩余天数折算」一行 | 一直显示「计算中…」 | shots/change-2.png | 失败 |

- 期望写页面上会出现的字，不写「正常」。
- 实际写看到的原文；一致就写「同期望」。
- 截图只有失败和视觉核对才有路径，截图放会话 scratchpad，不进仓库。
- 结论三选一：通过 / 失败 / 未测（写原因）。
- 收尾给一行总结：环境（假后端 / 测试机别名）、提交号、桌面与手机是否都走了、失败几条。

## 门户流程

入口 `http://127.0.0.1:5181/`（假后端）或测试机站点根。路由是 hash：`/#/<页面>`，页面有 overview、subs、plans、checkout、orders、wallet、referral、tickets、messages、help、account。以下按 `default` 场景写。表里只写「核对哪一类结果」，按钮名、toast、预览行的原文以页面当前文案为准，记录表里抄页面上看到的原文；文案对不上先怀疑本表过时，不要直接判失败。

| 流程 | 起点 | 步骤 | 要核对的结果 |
|---|---|---|---|
| 登录 | `/#/`（未登录） | 填账号登录 | 落到「我的套餐」（`/#/subs`），顶部导航（我的套餐、选购、钱包）出现；错口令有错误提示且不跳转；`reload` 后仍是登录态（靠刷新 cookie 恢复，见「坑·登录态」） |
| 注册 | 同上，切注册 | 填邮箱（需邀请码时填邀请码）取验证码；填验证码和密码（至少 8 位含字母和数字）提交 | 步骤条从第 1 步走到第 2 步；成功有提示并进入已登录状态。假后端验证码 `123456`；测试机无邮件渠道则标未测 |
| 买套餐（新购） | `/#/plans` | 见 `paths.ts` 的 A0、A1 | CI 已覆盖；本 skill 只在测试机真后端上走一次并核对手机宽度 |
| 续费 | `/#/subs` | 见 `paths.ts` 的 A4、B1、B2 | 同上 |
| 换套餐看报价 | `/#/plans` | 见 `paths.ts` 的 B3、B4、B5 | 同上；另核**接口**：`POST …/change-plan/preview` 返回 `direction`、`proration_credit`、`total`，与页面数字一致 |
| 加流量包 | `/#/plans?tab=packs` | 见 `paths.ts` 的 A5 | 同上；没有生效订阅时的提示记原文 |
| 添加到 App | `/#/subs` | 点某份卡片上的「添加到 App」（弹层「把这份添加到 App」）；选「就是现在这台」，看各 App 一行的「添加」，试一行「复制链接」；再回头选「别的设备」 | 「添加」是深链（`clash://…`，用 snapshot 或 `page.evaluate` 读 href，不用真唤起），点后 toast「正在打开 …」且弹层关闭；复制行 toast「已复制链接，打开 …」；「别的设备」给出「复制链接和说明，发给对方」。节点列表在 `/#/subs/<id>/detail` 的「可用节点」卡 |
| 兑换卡 | `/#/wallet` | 见 `paths.ts` 的 C6a–C6g | 假后端卡密：`GC-0923-H2K9-7QPA`（余额 ¥100）、`GC-1001-TRAF-0200`（200 GB 流量）、`GC-EXTD-0007-DAYS`（顺延 7 天）、`GC-0000-NEWU-0001`（报仅限新用户）；点完等约 1 秒再读。测试机的卡密由后台「营销 → 礼品卡」现发 |
| 换新链接 | `/#/subs` | 卡片底部「换新链接」，弹层「换一个新链接？」确认；见 `paths.ts` 的 C8b | 进完成页「已换新链接」，新链接与「添加到 App」在最上面，尾号变了；每份 10 分钟内只能换一次，再换时按钮置灰写剩余冷却（限频是后端 429，只在测试机上核对，假后端不模拟） |
| 钱包余额 | `/#/wallet` | 看账户余额；选充值金额，走支付；回来看余额明细 | 金额与概览、结账页的可用余额一致；充值成功后余额增加，明细多一行 |
| 订单 | `/#/orders` | 看待支付单；取消订单并确认 | 取消见 `paths.ts` 的 A0、C5b；已取消的单不能再支付 |
| 退出 | `/#/account` | 点退出登录 | 回登录页；`localStorage` 里门户登录标志 `pandora-portal-session` 被删掉；刷新 cookie `pandora_rt` 被清（`page.cdp("Network.getCookies", { urls: [origin + "/v1/auth/refresh"] })` 里没有它，只看名字不抄值）；`reload` 后仍是未登录 |

上表没有逐行对照当前页面复核过；对不上的先改上表，再走流程。叫法以 `tests/mock-portal-wording.test.ts` 的禁用词为准。还没有现成页面的流程不写进来。

## 后台流程

入口 `http://127.0.0.1:5182/`（假后端）或测试机的 `<后台前缀>`。路由是 hash：`#/<模块>/<标签>`，如 `#/users/list`、`#/billing/orders`、`#/nodes/nodes`、`#/nodes/servers`。抽屉由路径带出：用户 `#/users/list/<用户id>`，节点 `#/nodes/nodes/<节点id>/<标签>`（标签有 `metrics`、`proto`、`routing`、`identity`、`ops`）。写操作会弹「验证身份后继续」，输入口令后原操作随后继续（测试机上这一步也交给用户）。表里同样只写核对哪类结果，文案以页面为准。

| 流程 | 起点 | 步骤 | 要核对的结果 |
|---|---|---|---|
| 登录 | `#/`（未登录） | 填后台账号登录 | 落到仪表盘，侧栏列出全部模块 |
| 开单（待用户支付、线下已收款、赠送） | `#/billing/orders` | 见 `paths.ts` 的 C1–C4b | CI 已覆盖页面部分；本 skill 在测试机上补**接口**核对：线下已收款后账本有一笔入账，收入与佣金计入；赠送不计收入 |
| 换发链接 | `#/users/list`，点用户行开抽屉 | 点更换订阅地址，弹窗确认 | 弹窗里能看到「连节点密码一起换」的说明；成功 toast 提示让用户到门户重新复制；用该用户的门户核对：订阅页地址变了，旧地址不再可用（测试机上用 curl 拉旧地址应失败） |
| 加时长 | 同上 | 点加时长，选订阅与天数，确认延长 | toast 给出延长天数和新到期；抽屉里到期时间变化，流量配额一起往后推，已用流量不清零；已过期订阅走「确认救回并延长」 |
| 加流量包 | 同上 | 点加流量包，选订阅与容量，确认发放 | toast 给出流量包剩余合计；用户门户用量卡里流量包剩余同步增加 |
| 重置流量 | 同上，抽屉「流量重置」标签；或 `#/users/resets` 顶部 | 点立即重置本期，或在列表页输入邮箱点手动重置；填重置原因（5 到 500 字）并确认 | 成功 toast 写明清零量；重置历史多一行，门户该订阅本期已用归零。试用订阅与无生效订阅的用户，按钮置灰或报 422 原话 |
| 建节点 | `#/nodes/nodes` | 点新建节点，按表单填名称、协议、服务器等，保存 | 建好后提示节点是草稿、所在服务器没接入的到「服务器」页签发安装令牌，并跳到该节点抽屉的「协议参数」；抽屉「身份与令牌」只读，有「去服务器」按钮、没有签令牌按钮（令牌只在服务器页签） |
| 加服务器拿接入命令 | `#/nodes/servers` | 点添加服务器，填名称，提交 | toast 说明已添加为草稿、正在签发安装令牌；页面出现安装命令区域 |

注意：
- 命令与令牌是密钥，**不要抄进记录表或报告**，只记「出现了命令和令牌两行」；snapshot 输出里带着它们时，不要原样转贴。
- 真节点接入（用命令在机器上装 pdnd）和协议逐个验证不在本 skill 内，见 node-e2e skill；测试机见 test-machine。
- 假后端建的节点没有真机，不会上线。

## 坑

- **登录态**（安全加固合入后的口径）：访问令牌只在页面内存里；刷新靠 HttpOnly cookie（门户 `pandora_rt`、后台 `pandora_admin_rt`，`Path=/v1/auth`）；本地只存不含秘密的「登录过」标志：门户 `pandora-portal-session`、后台 `pandora-admin-session`，值是 `"1"`（`panel/frontend/src/core/token.ts`、`shell/session.ts`）；`localStorage` 里出现任何 `*-token` 键都是缺陷。
  - 刷新页面、新开标签会自动用 cookie 换新令牌恢复登录，这是设计行为；令牌不在 `localStorage` 里，别去那里找。
  - 验退出、验登录态保持：看 `reload` 后的页面，加上 `Network.getCookies` 里那个 cookie 在不在。HttpOnly 的 `document.cookie` 读不到。不把 cookie 值、令牌贴进记录。
  - cookie **按主机名、不按端口**区分，而且 ego 的所有 TaskSpace 共用用户资料的 cookie 罐（10-20 实测）。同一主机上的两个门户实例会互相覆盖 `pandora_rt`；本 skill 只起一个门户、一个后台（cookie 名不同），不受影响，多实例的隔离办法见 ux-review。
  - 刷新后先有一瞬空白（开机恢复登录），再进外框；接口 429、5xx 或断网时显示「暂时连不上服务器，还没确认你的登录状态」和「重试」，不会掉回登录页。
  - 一个标签页退出，同入口的其它标签页跟着回登录页（BroadcastChannel）；一个标签页登录，其它停在登录页的标签页自己恢复登录。
  - vite 重启后假后端的刷新记录全丢，页面会掉线，重新登录即可。
- **SSE 让网络永远不空闲**：页面开着实时事件长连接，`goto` / `reload` 不要用 `waitUntil: "networkidle"`（默认 `load` 就好），之后等某个文字出现（`waitForSelector("text=…")`）。只差 `#路由` 的 `goto` 是同文档跳转，不重新加载、渲染晚 1 到 2 秒：要验「刷新后还在」就显式 `reload`。
- **假后端状态在内存**：vite 重启即复原，每次验收从干净状态开始比较稳；写操作做完想重来就重启（`mock-up.sh down` 再 `up`）。
- **后台主题互通**：两个 vite 进程经 `node_modules/.cache/pandora-mock/appearance.json` 共享生效主题，后台启动时会重写它；先起后台再看门户外观，别被上次激活的主题误导。
- **弹窗里的按钮在 `<dialog>` 里**：snapshot 能读到，但页面背景被遮；点完弹窗再读背景页的文字。
- **toast 很快消失**，住在 `[role=status]` 里。要核对文字，在同一个 `page.evaluate` 里点按钮并每 200 毫秒读一次，总时长控制在 15 秒内：

  ```js
  const seen = await page.evaluate(async (label) => {
    const out = new Set()
    ;[...document.querySelectorAll('button')].find((b) => b.textContent.trim() === label)?.click()
    for (let i = 0; i < 25; i++) {
      const t = document.querySelector('[role=status]')?.textContent?.trim()
      if (t) out.add(t)
      await new Promise((r) => setTimeout(r, 200))
    }
    return [...out]
  }, '确认延长')
  ```

- **支付页是整页跳转**：假收银台会离开门户再回来，Page 标签不变，`waitForURL(/#\//)` 等回到门户再核对；订单状态可能还在「确认中」，等 3 到 6 秒再读。fetch 记录器要重装。
- **ego 的视口与报错收集只活在本轮**：`Emulation.*`、`addScriptToEvaluateOnNewDocument` 在脚本结束时就失效，下一轮要重设；漏设时截到的是用户窗口的实际宽度。
- **ego 是用户看得见的真窗口**：用户可能正在用它；用户接管（`waitForControl`、空间变成非活动）时停下，不绕开。
- 记录表、截图和报告里的测试机一律写别名或 `<后台前缀>`（仓库公开红线见根 CLAUDE.md）。
