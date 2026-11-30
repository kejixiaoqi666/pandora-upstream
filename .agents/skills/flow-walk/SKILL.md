---
name: flow-walk
description: pandora 的产品验证：像用户一样用浏览器（orb 里的 agent-browser）把用户端和后台的业务流程真点一遍（注册登录、买套餐、续费、换套餐看报价、添加到 App、兑换卡、换新链接、钱包；后台开单、换发链接、加时长、加流量、重置流量、加服务器拿接入命令、建节点），每步读页面文字或截图核对，出一张记录表证明功能真能用。改了用户端或后台的页面和流程后、验收前端改动、用户说「点一遍」「走一遍流程」「像用户一样验证」「功能真能用吗」时使用；新手看不看得懂、符合不符合直觉用 ux-review。不覆盖单元测试与 CI（见 verify）、接口级 e2e（panel/tests/*.sh）、订阅渲染（subscription-e2e）。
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
| 购买路径（新购、续费、换套餐、礼品卡、换链接、后台开单）每次改动后自动在页面上点一遍 | `panel/frontend/tests/browser/paths.ts`（Playwright，CI 冒烟栈上跑，见 `.agents/rules/frontend-browser-e2e.md`） |
| 新手看不看得懂、好不好用 | ux-review |
| **CI 测不到的「点得通」**：手机宽度、视觉、注册登录、添加到 App、后台加时长与重置流量等 | **本 skill** |

浏览器用 orb 自带的 `agent-browser`，命令与截图的规矩见 using-agent-browser skill，这里只写本项目要注意的。

## 先选环境

| | 假后端 | 真面板（orb 里起） |
|---|---|---|
| 起法 | 仓库根 `amp orb services ensure`：用户端 `http://localhost:5181`、后台 `http://localhost:5182`（`.amp/services.yaml`） | run-pandora skill「起真面板」：用户端 `http://localhost:9000`、后台 `http://localhost:9001` |
| 速度 | 秒级起，状态在内存，重启复原 | 要数据基座、迁移、嵌入前端，状态累积 |
| 能验 | 页面交互、文案、表单校验、错误态；页面按契约走通 | 真实数据流：下单入账、佣金、订阅文件、权限 |
| 不能验 | 后端逻辑、真支付、真节点、邮件 | 破坏性场景（空/错/慢）造不出来；真支付、真节点、邮件 |
| 账号 | 用户端 `user@example.test`，后台 `admin@example.test`，口令见 `panel/frontend/dev/mock-api.ts` 的 `MOCK_ACCOUNTS`（以它为准） | 管理员用 `pandora admin create --email … --password-stdin` 现建（run-pandora），用户端用户走注册或由后台建；都是这个 orb 里的虚构数据 |

怎么选：
- 改的是页面布局、文案、表单、前端状态：只跑假后端。
- 改的是接口、金额、履约、权限：假后端过一遍，再在真面板上过一遍。
- 假后端上的「通」只证明页面符合契约。钱和订阅的对错以真面板与 CI 的 e2e 为准。
- 两种环境都要前端依赖（`npm ci` 要项目 secret `HUGEICONS_NPM_TOKEN`）。环境里没有它时这个 skill 跑不了：写明没做页面验证、哪些结论只来自 CI，不拿读代码充数。
- 用户部署的服务器 orb 连不到，也不拿来点流程。

### 假后端

- 两个 vite 进程由 `amp orb services ensure` 起、`amp orb service restart customer-mock`（或 `admin-mock`）重启；它同时给出两个 Amp portal 地址，交给用户看页面时发那两个地址，自己点用 `localhost`。
- 登录：假账号是项目夹具里的测试值，自己在登录页填。
- 用户端场景：`POST /v1/__mock/customer-scenario {"name": "..."}`，不需要令牌，切换即重建全部状态；场景名与含义见 `panel/frontend/dev/mock/customer/scenario.ts` 与 `.agents/rules/frontend-mock.md`。
  - 在页面里切：`agent-browser eval "fetch('/v1/__mock/customer-scenario', { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify({ name: 'empty' }) }).then(r => r.status)"`，然后重新 `open` 当前地址。
  - 流程默认在 `default` 场景走，空态与错误态各挑一个场景补一遍。
- 走「验证身份后继续」流程：先在页面里 `fetch('/__mock/expire-reauth', { method: 'POST' })`（路径没有 `/v1`），再做写操作。
- 假收银台：用户端下单选支付方式后，页面跳 `/v1/__mock/cashier?...`，点「模拟支付成功」回到用户端；「模拟支付成功但回调丢失」用来看确认中状态。
- 注册：验证码固定 `123456`，也会显示在表单提示里。

### 真面板

- 支付：真支付渠道没配。买套餐有三条路，走哪条由当次任务定：
  - 先在后台给用户调余额，结账页的「用余额」开关（默认打开）全额抵扣；
  - 后台人工开单选「赠送」或「线下已收款」；
  - 配了演示渠道时，走渠道自己的回调（参考 `panel/tests/epay_e2e.sh`）。
- 注册要邮件验证码：没配邮件渠道就不测注册，用建好的账号走登录，在记录里写明原因。
- 登录、注册等认证入口按来源每分钟限 `ratelimit.auth_per_min` 次（缺省 10），同一账号连续输错 10 次停 15 分钟；反复登录会撞上，别循环刷新、别反复重登（撞上了用 `panel/dev/clear-ratelimit.sh`）。

## 操作方法

1. **一次走查用固定的会话名**：用户端 `--session customer`，后台 `--session admin`，各自保留登录态；走完 `close`。
2. **两种尺寸都走。** 桌面 `agent-browser --session customer set viewport 1280 900 2`，手机宽度 `set viewport 375 812 2`。每条流程至少在桌面完整走一遍，手机宽度走关键几步（导航、表单、弹窗是否可点、有没有横向滚动：`eval "document.documentElement.scrollWidth > document.documentElement.clientWidth"`）。375 宽只证明窄屏布局，不是真手机（没有触摸）；记录里照实写。
3. **深色**：面板只认 `<html data-theme>`，来源是 `localStorage['pandora-theme']`，不跟随系统，所以改 `prefers-color-scheme` 没用。切深色 `eval "localStorage.setItem('pandora-theme', 'dark')"` 后重新 `open`，切回 `removeItem`。
4. **文字用 `snapshot`，截图只核视觉**（布局错位、遮挡、截断、颜色与状态标签、深浅色、窄屏）。要给用户看的截图存 `.amp/in/artifacts/`（绝对路径），存完用 view_media 看过再引用。
5. **选择器只用角色与可见文字**（`find role button click --name "…"`、`find text "…"`、`find label "…"`）：项目约定不给组件加 `data-testid`。
6. **写操作要核对两层。**
   - 页面层：toast 文字、列表里的新行、状态标签。
   - 接口层（标了「接口」的步骤才看）：动手前在页面里装一个只记录不改动的 fetch 记录器（前端经全局 `fetch` 发请求，`src/core/api.ts`），操作后取出来看状态码和响应体。把下面这段存成文件，用 `agent-browser eval "$(cat <文件>)"` 装上，点完用 `eval "JSON.stringify(window.__pdLog.splice(0))"` 取：

     ```js
     (() => {
       if (window.__pdLog) return
       window.__pdLog = []
       const orig = window.fetch
       window.fetch = async (...args) => {
         const res = await orig(...args)
         const url = String(args[0] instanceof Request ? args[0].url : args[0])
         if (url.includes('/v1/')) res.clone().text().then((body) => window.__pdLog.push({ url, status: res.status, body: body.slice(0, 2000) }))
         return res
       }
     })()
     ```

     记录器在重新加载、整页跳转（假收银台）后就没了，要重装。响应里的令牌、链接尾号以外的密钥不抄进记录。
   - JS 报错：`agent-browser errors` 与 `console`，每条流程走完看一次。
7. **每步记一行**，不攒到最后补（格式见下）。失败不重试到绿：记下实际表现，截图，停下报告。

### 记录格式

一张表，一步一行：

| 流程 | 步骤 | 期望 | 实际 | 截图 | 结论 |
|---|---|---|---|---|---|
| 用户端·买套餐 | 3 提交订单 | 弹出支付方式选择 | 同期望 | 无 | 通过 |
| 用户端·换套餐 | 2 看报价 | 出现「剩余天数折算」一行 | 一直显示「计算中…」 | change-2.png | 失败 |

- 期望写页面上会出现的字，不写「正常」。
- 实际写看到的原文；一致就写「同期望」。
- 截图只有失败和视觉核对才有；在回复里用图片语法嵌出来，不进仓库。
- 结论三选一：通过 / 失败 / 未测（写原因）。
- 收尾给一行总结：环境（假后端 / 真面板）、提交号、桌面与手机宽度是否都走了、失败几条。

## 用户端流程

入口 `http://localhost:5181/`（假后端）或 `http://localhost:9000/`（真面板）。路由是 hash：`/#/<页面>`，页面有 overview、subs、plans、checkout、orders、wallet、referral、tickets、messages、help、account。以下按 `default` 场景写。表里只写「核对哪一类结果」，按钮名、toast、预览行的原文以页面当前文案为准，记录表里抄页面上看到的原文；文案对不上先怀疑本表过时，不要直接判失败。

| 流程 | 起点 | 步骤 | 要核对的结果 |
|---|---|---|---|
| 登录 | `/#/`（未登录） | 填账号登录 | 落到「我的套餐」（`/#/subs`），顶部导航（我的套餐、选购、钱包）出现；错口令有错误提示且不跳转；`reload` 后仍是登录态（靠刷新 cookie 恢复，见「坑·登录态」） |
| 注册 | 同上，切注册 | 填邮箱（需邀请码时填邀请码）取验证码；填验证码和密码（至少 8 位含字母和数字）提交 | 步骤条从第 1 步走到第 2 步；成功有提示并进入已登录状态。假后端验证码 `123456`；真面板没配邮件渠道则标未测 |
| 买套餐（新购） | `/#/plans` | 见 `paths.ts` 的 A0、A1 | CI 已覆盖；本 skill 只核对手机宽度与视觉 |
| 续费 | `/#/subs` | 见 `paths.ts` 的 A4、B1、B2 | 同上 |
| 换套餐看报价 | `/#/plans` | 见 `paths.ts` 的 B3、B4、B5 | 同上；另核**接口**：`POST …/change-plan/preview` 返回 `direction`、`proration_credit`、`total`，与页面数字一致 |
| 添加到 App | `/#/subs` | 点某份卡片上的「添加到 App」（弹层「把这份添加到 App」）；选「就是现在这台」，看各 App 一行的「添加」，试一行「复制链接」；再回头选「别的设备」 | 「添加」是深链（`clash://…`，用 `snapshot` 或 `eval` 读 href，不用真唤起），点后 toast「正在打开 …」且弹层关闭；复制行 toast「已复制链接，打开 …」；「别的设备」给出「复制链接和说明，发给对方」。节点列表在 `/#/subs/<id>/detail` 的「可用节点」卡 |
| 兑换卡 | `/#/wallet` | 见 `paths.ts` 的 C6a–C6g | 假后端卡密：`GC-0923-H2K9-7QPA`（余额 ¥100）、`GC-1001-TRAF-0200`（200 GB 流量）、`GC-EXTD-0007-DAYS`（顺延 7 天）、`GC-0000-NEWU-0001`（报仅限新用户）；点完等约 1 秒再读。真面板的卡密由后台「营销 → 礼品卡」现发 |
| 换新链接 | `/#/subs` | 卡片底部「换新链接」，弹层「换一个新链接？」确认；见 `paths.ts` 的 C8b | 进完成页「已换新链接」，新链接与「添加到 App」在最上面，尾号变了；每份 10 分钟内只能换一次，再换时按钮置灰写剩余冷却（限频是后端 429，只在真面板上核对，假后端不模拟） |
| 钱包余额 | `/#/wallet` | 看账户余额；选充值金额，走支付；回来看余额明细 | 金额与概览、结账页的可用余额一致；充值成功后余额增加，明细多一行 |
| 订单 | `/#/orders` | 看待支付单；取消订单并确认 | 取消见 `paths.ts` 的 A0、C5b；已取消的单不能再支付 |
| 退出 | `/#/account` | 点退出登录 | 回登录页；`localStorage` 里用户端登录标志 `pandora-customer-session` 被删掉；刷新 cookie `pandora_rt` 被清（按下面「坑·登录态」的办法看 cookie，输出里没有它；只看名字不抄值）；`reload` 后仍是未登录 |

上表没有逐行对照当前页面复核过；对不上的先改上表，再走流程。叫法以 `tests/mock-customer-wording.test.ts` 的禁用词为准。还没有现成页面的流程不写进来。

## 后台流程

入口 `http://localhost:5182/`（假后端）或 `http://localhost:9001/`（真面板）。路由是 hash：`#/<模块>/<标签>`，如 `#/users/list`、`#/billing/orders`、`#/nodes/nodes`、`#/nodes/servers`。抽屉由路径带出：用户 `#/users/list/<用户id>`，节点 `#/nodes/nodes/<节点id>/<标签>`（标签有 `metrics`、`proto`、`routing`、`identity`、`ops`）。写操作会弹「验证身份后继续」，输入口令后原操作随后继续。表里同样只写核对哪类结果，文案以页面为准。

| 流程 | 起点 | 步骤 | 要核对的结果 |
|---|---|---|---|
| 登录 | `#/`（未登录） | 填后台账号登录 | 落到仪表盘，侧栏列出全部模块 |
| 开单（待用户支付、线下已收款、赠送） | `#/billing/orders` | 见 `paths.ts` 的 C1–C4b | CI 已覆盖页面部分；本 skill 在真面板上补**接口**核对：线下已收款后账本有一笔入账，收入与佣金计入；赠送不计收入 |
| 换发链接 | `#/users/list`，点用户行开抽屉 | 点更换订阅地址，弹窗确认 | 弹窗里能看到「连节点密码一起换」的说明；成功 toast 提示让用户到用户端重新复制；用该用户的用户端核对：订阅页地址变了，旧地址不再可用（真面板上用 curl 拉旧地址应失败） |
| 加时长 | 同上 | 点加时长，选订阅与天数，确认延长 | toast 给出延长天数和新到期；抽屉里到期时间变化，流量配额一起往后推，已用流量不清零；已过期订阅走「确认救回并延长」 |
| 加流量 | 同上 | 点加流量，选订阅与容量，确认 | toast「已为 <邮箱> 的<订阅>加 N GB 流量」；用户端该订阅本期的流量上限同步增加（当期有效，周期结束作废） |
| 重置流量 | 同上，抽屉「流量重置」标签；或 `#/users/resets` 顶部 | 点立即重置本期，或在列表页输入邮箱点手动重置；填重置原因（5 到 500 字）并确认 | 成功 toast 写明清零量；重置历史多一行，用户端该订阅本期已用归零。试用订阅与无生效订阅的用户，按钮置灰或报 422 原话 |
| 建节点 | `#/nodes/nodes` | 点新建节点，按表单填名称、协议、服务器等，保存 | 建好后提示节点是草稿、所在服务器没接入的到「服务器」页签发安装令牌，并跳到该节点抽屉的「协议参数」；抽屉「身份与令牌」只读，有「去服务器」按钮、没有签令牌按钮（令牌只在服务器页签） |
| 加服务器拿接入命令 | `#/nodes/servers` | 点添加服务器，填名称，提交 | toast 说明已添加为草稿、正在签发安装令牌；页面出现安装命令区域 |

注意：
- 命令与令牌是密钥，**不要抄进记录表或报告**，只记「出现了命令和令牌两行」；snapshot 输出里带着它们时，不要原样转贴。
- 真节点接入（用命令在机器上装 pdnd）不在本 skill 内；订阅能不能连用 subscription-e2e。
- 假后端建的节点没有真机，不会上线。

## 坑

- **登录态**：访问令牌只在页面内存里；刷新靠 HttpOnly cookie（用户端 `pandora_rt`、后台 `pandora_admin_rt`，`Path=/v1/auth`）；本地只存不含秘密的「登录过」标志：用户端 `pandora-customer-session`、后台 `pandora-admin-session`，值是 `"1"`（`panel/frontend/src/core/token.ts`、`shell/session.ts`）；`localStorage` 里出现任何 `*-token` 键都是缺陷。
  - 刷新页面、新开标签会自动用 cookie 换新令牌恢复登录，这是设计行为；令牌不在 `localStorage` 里，别去那里找。
  - 验退出、验登录态保持：看重新加载后的页面，加上 cookie 在不在。`agent-browser cookies` 只列当前地址带得上的 cookie，而刷新 cookie 的路径是 `/v1/auth`：先 `open <入口>/v1/auth/`（页面是 404 没关系）再 `cookies --json`，看完 `open` 回原来的页面。HttpOnly 的 `document.cookie` 读不到。不把 cookie 值、令牌贴进记录。
  - cookie **按主机名、不按端口**区分：同一个浏览器会话里开两个用户端实例会互相覆盖 `pandora_rt`。用户端和后台 cookie 名不同，不受影响；要同时开两个用户端，用两个 `--session`。
  - 刷新后先有一瞬空白（开机恢复登录），再进外框；接口 429、5xx 或断网时显示「暂时连不上服务器，还没确认你的登录状态」和「重试」，不会掉回登录页。
  - 一个标签页退出，同入口的其它标签页跟着回登录页（BroadcastChannel）；一个标签页登录，其它停在登录页的标签页自己恢复登录。
  - vite 重启后假后端的刷新记录全丢，页面会掉线，重新登录即可。
- **SSE 让网络永远不空闲**：页面开着实时事件长连接，不要等 network idle，等某个文字出现（`wait --text "…"`）。只差 `#路由` 的跳转是同文档跳转，不重新加载、渲染晚 1 到 2 秒：要验「刷新后还在」就显式重新加载。
- **假后端状态在内存**：vite 重启即复原，每次验收从干净状态开始比较稳；写操作做完想重来就 `amp orb service restart <名>`。
- **后台主题互通**：两个 vite 进程经 `node_modules/.cache/pandora-mock/appearance.json` 共享生效主题，后台启动时会重写它；先起后台再看用户端外观，别被上次激活的主题误导。
- **弹窗里的按钮在 `<dialog>` 里**：snapshot 能读到，但页面背景被遮；点完弹窗再读背景页的文字。
- **toast 很快消失**，住在 `[role=status]` 里。要核对文字，在同一个 `eval` 里点按钮并每 200 毫秒读一次（按钮文字换成要点的那个）：

  ```js
  (async (label) => {
    const out = new Set()
    ;[...document.querySelectorAll('button')].find((b) => b.textContent.trim() === label)?.click()
    for (let i = 0; i < 25; i++) {
      const t = document.querySelector('[role=status]')?.textContent?.trim()
      if (t) out.add(t)
      await new Promise((r) => setTimeout(r, 200))
    }
    return [...out]
  })('确认延长')
  ```

- **支付页是整页跳转**：假收银台会离开用户端再回来，`wait --url` 等回到用户端再核对；订单状态可能还在「确认中」，等 3 到 6 秒再读。fetch 记录器要重装。
- 记录表、截图和报告里不出现任何真实部署的 IP、域名、后台前缀（仓库公开红线见根 AGENTS.md）。
