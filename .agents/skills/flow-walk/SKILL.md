---
name: flow-walk
description: pandora 的产品验证：用 agent-browser 像用户一样把用户端和后台的业务流程真点一遍，每步核对页面，出记录表；用 steady.mjs 量一次操作之后页面挪没挪、录屏。改了页面或流程后验收、用户说「点一遍」「走一遍流程」「功能真能用吗」，或用户报了页面跳动、点不准、一操作就挪位时使用；新手看不看得懂用 ux-review。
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
| 点一下之后页面挪没挪、点不点得准（用户报的跳动，修完自己验） | **本 skill 的 `steady.mjs`**（下面「操作后挪没挪」） |
| **CI 测不到的「点得通」**：用户端手机宽度、视觉、注册登录、添加到 App、后台加时长与重置流量等 | **本 skill** |

浏览器用 orb 自带的 `agent-browser`，命令与截图的规矩见 using-agent-browser skill，这里只写本项目要注意的。

## 先选环境

| | 假后端 | 真面板（orb 里起） |
|---|---|---|
| 起法 | 仓库根 `amp orb services ensure`：用户端 `http://localhost:5181`、后台 `http://localhost:5182`（`.amp/services.yaml`） | run-pandora skill「起真面板」：用户端 `http://localhost:9000`、后台 `http://localhost:9001` |
| 速度 | 秒级起，状态在内存，重启复原 | 要数据基座、迁移、嵌入前端，状态累积 |
| 能验 | 页面交互、文案、表单校验、错误态；页面按契约走通 | 真实数据流：下单入账、佣金、订阅文件、权限 |
| 不能验 | 后端逻辑、真支付、真节点、邮件 | 破坏性场景（空/错/慢）造不出来；真支付、真节点、邮件 |
| 账号 | 用户端 `user@example.test`，后台 `admin@example.test`，口令见 `panel/frontend/dev/mock-api.ts` 的 `MOCK_ACCOUNTS`（以它为准） | 管理员用 `pandora admin create --email … --password-stdin` 现建（run-pandora）；用户端用户在用户端注册，或在后台「用户 › 批量运营 › 批量生成用户」（`#/users/bulk`）生成（下载的文件里带初始密码，不抄进记录）；都是这个 orb 里的虚构数据 |

怎么选：
- 改的是页面布局、文案、表单、前端状态：只跑假后端。
- 改的是接口、金额、履约、权限：假后端过一遍，再在真面板上过一遍。
- 假后端上的「通」只证明页面符合契约。钱和订阅的对错以真面板与 CI 的 e2e 为准。
- 两种环境都要前端依赖（`npm ci` 要项目 secret `HUGEICONS_NPM_TOKEN`）。环境里没有它时这个 skill 跑不了：写明没做页面验证、哪些结论只来自 CI，不拿读代码充数。
- 用户部署的服务器 orb 连不到，也不拿来点流程。

### 假后端

- 两个 vite 进程由 `amp orb services ensure` 起、`amp orb service restart customer-mock`（或 `admin-mock`）重启；它同时给出两个 Amp portal 地址，交给用户看页面时发那两个地址，自己点用 `localhost`。
- 登录：假账号是项目夹具里的测试值，自己在登录页填。
- 用户端场景：`POST /v1/__mock/customer-scenario {"name": "..."}`，不需要令牌，切换即重建全部状态；场景名与含义见 `panel/frontend/dev/mock/customer/scenario.ts` 与 `.agents/rules/frontend-mock-customer.md`。
  - 在页面里切：`agent-browser eval "fetch('/v1/__mock/customer-scenario', { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify({ name: 'empty' }) }).then(r => r.status)"`，然后重新 `open` 当前地址。
  - 流程默认在 `default` 场景走，空态与错误态各挑一个场景补一遍。
- 假收银台：用户端下单选支付方式后，页面跳 `/v1/__mock/cashier?...`，点「模拟支付成功」回到用户端；「模拟支付成功但回调丢失」用来看确认中状态。
- 注册：缺省同 Go，不验证邮箱，一张表单填邮箱、密码（邀请码选填）就注册完。要走验证码那两步，先在用户端页面里 `fetch('/__mock/customer-signup', { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify({ email_verification: true }) })`（路径没有 `/v1`，切用户端场景时复原）；验证码固定 `123456`，表单提示里写着「开发模式验证码：123456」。
- 后台加服务器、签安装令牌后约 15 秒，假后端模拟机器接入（令牌标为已用、开始心跳），所以假后端上节点能上线；真面板上只有种子线路有真节点端，见下一节。

### 真面板

- 支付：真支付渠道没配。买套餐有三条路，走哪条由当次任务定：
  - 先在后台给用户调余额，结账页的「用余额」开关（默认打开）全额抵扣；
  - 后台人工开单选「赠送」或「线下已收款」；
  - 配了演示渠道时，走渠道自己的回调（参考 `panel/tests/epay_e2e.sh`）。
- 注册：缺省不验证邮箱，直接注册就能测。后台开了验证邮箱（要先配好发信）时，开发模式（`PANDORA_ENV=development`）下验证码同样显示在表单提示里。
- 节点端：种子里的「开发服务器 1」接着一个本机真 pdnd（dev-server skill「本机节点端」），节点「开发 · 东京 01」在线、真能连；用户买了种子套餐之后能不能用，跑 `bash .agents/skills/dev-server/dev-node.sh probe`（真客户端经它下载，再看面板记下流量）。自己在后台新加的服务器没有节点端，一直是未接入；新建套餐上架要求它的权限组里至少有一个可服务节点，选种子的「开发线路」，或按 run-pandora「起真面板」里「让套餐能上架」一节准备。
- 签安装令牌要面板配了 `grpc.node.public_host`（环境变量 `PANDORA_GRPC_NODE_PUBLIC_HOST`），没配时后台报「节点通道未配置（grpc.node.public_host），不能签发安装令牌」；起法见 run-pandora。
- 登录、注册等认证入口按来源每分钟限 `ratelimit.auth_per_min` 次（缺省 10），同一账号连续输错 10 次停 15 分钟；反复登录会撞上，别循环刷新、别反复重登（撞上了用 `panel/dev/clear-ratelimit.sh`）。

## 操作方法

1. **一次走查用固定的会话名**：用户端 `--session customer`，后台 `--session admin`，各自保留登录态；走完 `close`。
2. **用户端两种宽度都走，后台只走桌面。** 桌面 `agent-browser --session customer set viewport 1280 900 2`，手机宽度 `set viewport 375 812 2`。用户端每条流程至少在桌面完整走一遍，手机宽度走关键几步（底部标签栏、表单、弹窗是否可点、有没有横向滚动：`eval "document.documentElement.scrollWidth > document.documentElement.clientWidth"`）。375 宽只证明窄屏布局，不是真手机（没有触摸）；记录里照实写。后台只做桌面（已定），在 1280 或更宽下走，不查 375。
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

### 操作后挪没挪

用户报了「一点页面就跳」「点不准」「勾选后表格挪了」，或改了会在某个状态下才出现的东西（批量条、报错、提示、展开块）：修完自己量，回话里给数字和录屏，不把「现在还跳不跳」问回给用户。开发线程进不了生产后台不是理由：在真面板上照他的操作重放，再核对生产运行版含这个提交（verify skill「上线后只读验收」）。

```bash
# 假后端（amp orb services ensure 之后）；加 --real 量真面板（先跑 dev-server 的 ensure-dev-server.sh）
node .agents/skills/flow-walk/steady.mjs admin /users/list --video .amp/in/artifacts/steady -- \
  selfcheck 'css=main tbody input[type="checkbox"]' 'css=main tbody input[type="checkbox"]#2' 'button=取消选择'
```

- 每一步用真鼠标点在量好的位置上，从点下去起逐帧量 700ms：报被点的那个挪了多少，其余看得见的控件、标题、行里哪几个挪了、挪了多少。被点的挪了 1px 以上退出码是 1；其余的挪位只列出来，点一下展开一段是允许的（`design-spec.md` 第 16 节），要不要紧自己判。
- 步骤写法、选项在脚本文件头。第一步放 `selfcheck`：它往内容顶上塞 30px 再量，报出 30 才说明这把尺子量得出挪位，后面的 0 才可信。
- 照用户的操作量全套，不只量第一下：连做几次、做了再撤、全选与取消、先滚下去再做、手机宽度（`--width 375`）。12-25 用它重放勾选，第一下是 0，第二下才露出批量条横移（数字不等宽 1px；提现页多出一句提示 86px）。
- 换页的跳动（「切页面标题左右跳」）也用它量：步骤里依次点侧栏（`'css=nav[aria-label="主导航"] >> text=选购'`），点完地址变了，脚本另报新旧两页的标题左缘、上缘和内容列左右缘差了多少，1px 以上记 ✗。浏览器显示滚动条，长短页之间滚动条占宽也量得到。12-25 用它对照：改前 1440 宽每换一次跳 160px，统一 960 后是 0；守卫是 `steady.spec.ts`「侧栏换页时……」。
- 修之前先跑一遍留下数字，修完同一条命令再跑；量出来的毛病修掉后，在 `panel/frontend/tests/ui/steady.spec.ts` 加一条守卫。
- 修已经合进去、要补改前的数字时做对照：`git worktree add --detach /tmp/<名字> <改前提交>`，锁文件相同就把 `panel/frontend/node_modules` 软链过去，在那里另起一个 vite（`amp orb service start <名字> --command 'cd /tmp/<名字>/panel/frontend && PANDORA_API= node_modules/.bin/vite --mode customer --host 127.0.0.1 --port 5391 --strictPort --bypass-lock' --port 5391`），同一条命令加 `--base http://127.0.0.1:5391` 量改前那份。新守卫也拿改前那份跑一次（`UI_ROOT=/tmp/<名字>/panel/frontend`，见 `tests/ui/playwright.config.ts` 文件头），要看到它红；改前量不出毛病的守卫没有用。用完停服务、删 worktree。
- 录屏是 webm，带一个跟着鼠标的圆点；发给用户前自己用 view_media 看过。给用户看的那一段不放 `selfcheck`（它会让页面真跳一下）。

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
- 收尾给一行总结：环境（假后端 / 真面板）、提交号、用户端桌面与手机宽度是否都走了、失败几条。

## 用户端流程

入口 `http://localhost:5181/`（假后端）或 `http://localhost:9000/`（真面板）。路由是 hash：`/#/<页面>`，页面有 subs、plans、checkout、orders、wallet、referral、tickets、messages、help、account，另有只在手机宽度才有的 me（桌面打开落回 subs；页面表在 `panel/frontend/src/customer/pages.ts`）。以下按 `default` 场景写。表里只写「核对哪一类结果」，按钮名、toast、预览行的原文以页面当前文案为准，记录表里抄页面上看到的原文；文案对不上先怀疑本表过时，不要直接判失败。

| 流程 | 起点 | 步骤 | 要核对的结果 |
|---|---|---|---|
| 登录 | `/#/`（未登录） | 填账号登录 | 落到「我的套餐」（`/#/subs`）；桌面左侧导航（我的套餐、选购、钱包……）出现，375 宽是底部标签栏（套餐、选购、钱包、我的）；错口令有错误提示且不跳转；`reload` 后仍是登录态（靠刷新 cookie 恢复，见「坑·登录态」） |
| 注册 | 同上，切注册 | 缺省（不验证邮箱）：一张表单填邮箱、密码（至少 8 位含字母和数字），邀请码选填，提交。开了验证邮箱：先填邮箱点「发送验证码」，再填验证码和「设置密码」点「完成注册」 | 成功有提示并进入已登录状态；开了验证邮箱时步骤条从第 1 步走到第 2 步，验证码见上文「假后端」「真面板」 |
| 买套餐（新购） | `/#/plans` | 见 `paths.ts` 的 A0、A1 | CI 已覆盖；本 skill 只核对手机宽度与视觉 |
| 续费 | `/#/subs` | 见 `paths.ts` 的 A4、B1、B2 | 同上 |
| 换套餐看报价 | `/#/plans` | 见 `paths.ts` 的 B3、B4、B5 | 同上；另核**接口**：`POST …/change-plan/preview` 返回 `direction`、`proration_credit`、`total`，与页面数字一致 |
| 添加到 App | `/#/subs` | 点某份卡片上的「添加到 App」（弹层「把这份添加到 App」）；默认停在「这台设备」，看各 App 一行的「添加」，试「手动添加」那行的「复制」；再切到「别的设备」 | 「添加」是深链（`clash://…`，用 `snapshot` 或 `eval` 读 href，不用真唤起），点后 toast「正在打开 …」且弹层关闭；复制 toast「已复制链接，打开 …」；「别的设备」给出「复制链接和说明，发给对方」。节点列表在 `/#/subs/<id>/detail` 的「可用节点」卡 |
| 兑换卡 | `/#/wallet` | 见 `paths.ts` 的 C6a–C6g | 假后端卡密：`GC-0923-H2K9-7QPA`（余额 ¥100）、`GC-1001-TRAF-0200`（200 GB 流量）、`GC-EXTD-0007-DAYS`（顺延 7 天）、`GC-0000-NEWU-0001`（报仅限新用户）；点完等约 1 秒再读。真面板的卡密由后台「优惠与礼品卡 › 礼品卡」（`#/marketing/gifts`）现发 |
| 换新链接 | `/#/subs` | 卡片「这一份」里点「换新链接」（近 24 小时用的地方超过设备上限时，卡上的泄露提示里也有这个按钮），弹层「换一个新链接？」点「换新链接」；见 `paths.ts` 的 C8b | 进完成页「已换新链接」，新链接与「添加到 App」在最上面，尾号变了。每份 10 分钟内只能换一次（另有每份每天 5 次），假后端也模拟这条限频：10 分钟内再换，卡片上的「换新链接」照样能点、弹层照常打开，点确认后弹层里的按钮才置灰成「刚换过，N 分钟后才能再换」；冷却只在弹层里出现。另一份照样能换 |
| 钱包余额 | `/#/wallet` | 看账户余额；选充值金额，走支付；回来看余额明细 | 金额与外框显示的余额、结账页的可用余额一致；充值成功后余额增加，明细多一行 |
| 订单 | `/#/orders` | 看待支付单；取消订单并确认 | 取消见 `paths.ts` 的 A0、C5b；已取消的单不能再支付 |
| 退出 | `/#/account` | 点退出登录 | 回登录页；`localStorage` 里用户端登录标志 `pandora-customer-session` 被删掉；刷新 cookie `pandora_rt` 被清（按下面「坑·登录态」的办法看 cookie，输出里没有它；只看名字不抄值）；`reload` 后仍是未登录 |

上表没有逐行对照当前页面复核过；对不上的先改上表，再走流程。叫法以 `tests/mock-customer-wording.test.ts` 的禁用词为准。还没有现成页面的流程不写进来。

## 后台流程

入口 `http://localhost:5182/`（假后端）或 `http://localhost:9001/`（真面板）。后台只做桌面。路由是 hash：`#/<模块>/<标签>`，没有标签的模块只有 `#/<模块>`；模块与标签以 `panel/frontend/src/admin/modules.ts` 的 `MODULES` 为准，如 `#/users/list`、`#/users/bulk`、`#/billing/orders`、`#/plans`、`#/nodes/nodes`、`#/nodes/pools`（权限组）、`#/servers`、`#/marketing/gifts`。挪过位置的旧地址自动改写（如 `#/nodes/servers` → `#/servers`），记录里写改写后的地址。打开一条是整页详情，不是抽屉：用户 `#/users/list/<用户id>/<标签>`（`profile` 资料、`sub` 订阅与设备、`traffic` 流量……），节点 `#/nodes/nodes/<节点id>/<标签>`（`metrics` 概览、`proto` 协议参数、`settings` 设置、`ops` 身份与操作），服务器 `#/servers/<服务器id>`，套餐 `#/plans/<套餐id>`。写操作点确认就提交，没有再输一次口令的步骤；多数写操作不要填原因（调整余额仍要填，原因用户看得到）。表里同样只写核对哪类结果，文案以页面为准。

| 流程 | 起点 | 步骤 | 要核对的结果 |
|---|---|---|---|
| 登录 | `#/`（未登录） | 在「登录 Pandora 控制台」填管理员邮箱与密码登录 | 落到仪表盘，侧栏列出全部模块 |
| 生成用户端账号 | `#/users/bulk` | 展开「批量生成用户」，填数量等提交，任务跑完下载文件 | toast「已提交，正在后台生成 N 个账号」；下载后 toast 提醒文件里有初始密码。文件内容不抄进记录 |
| 开单（待用户支付、线下已收款、赠送） | `#/billing/orders` | 见 `paths.ts` 的 C1–C4b | CI 已覆盖页面部分；本 skill 在真面板上补**接口**核对：线下已收款后账本有一笔入账，收入与佣金计入；赠送不计收入 |
| 换发链接 | `#/users/list`，点用户行进详情，切「订阅与设备」 | 那一份的「操作」菜单点「换发订阅链接」，弹窗「更换订阅地址？」点「更换」 | 弹窗里写着旧链接立即失效、节点密码一起换；toast「已换发，已通知 <邮箱> 到用户端重新复制订阅地址」；用该用户的用户端核对：链接尾号变了，旧地址不再可用（真面板上用 curl 拉旧地址应失败） |
| 加时长 | 同上 | 「操作」菜单点「加时长」，填延长天数（多份时选订阅），点「确认延长」 | toast「已为 <邮箱> 延长 N 天，新到期 …」；到期时间变化，已用流量不清零；已过期的订阅按钮变成「确认救回并延长」，要再点一次才提交 |
| 加流量 | 同上；或详情页头的「加流量」 | 填流量（GB），点「确认发放」 | toast「已为 <邮箱> 的<订阅>加 N GB 流量」；弹窗写明加到本周期上限、本周期结束作废（一次性套餐是加到总流量、不清零）；用户端该份的流量上限同步增加 |
| 重置流量 | 同上 | 「操作」菜单点「重置流量」，弹窗「立即重置已用流量？」点「重置」（没有原因输入框） | toast「已重置 <邮箱> 的<订阅>的本期流量，清零 …」；用户端该份本期已用归零。不在生效中的订阅这一项置灰并写原因；后端回 422 时原话显示在弹窗里 |
| 加服务器拿接入命令 | `#/servers` | 点「添加服务器」，填名称（容量、备注选填），点「添加并签发安装令牌」 | toast「服务器 <名> 已添加，正在签发安装令牌」；接着弹出「接入 <名>」，里面是一条安装命令（令牌就在命令里）、「复制命令」、「等机器连上来…」与「新建节点」；机器连上后就地变成「已连上」。真面板没配 `grpc.node.public_host` 时签发失败，见上文「真面板」 |
| 建节点 | `#/nodes/nodes` | 点「新建节点」，先选所在服务器（没接入的标「（未接入）」，选了自动填地址和端口），再选协议，填名称、地区、权限组，协议参数收成一行的不用动，点「保存」（底部「保存后立即显示」开关按任务定） | 弹窗关掉、留在列表，新行就在列表里，不跳详情；toast「节点已保存为隐藏：要显示时在列表打开开关」或「节点已保存并显示，用户更新订阅后就能用到」。点进详情是整页，页签「概览 / 协议参数 / 设置 / 身份与操作」；「身份与操作」里的身份只读，写着安装令牌到「服务器」页给所在服务器签发，没有签令牌按钮；右侧「服务器」一栏链到 `#/servers/<服务器id>` |
| 建套餐 | `#/plans` | 点「新建」，选类型，填名称、价格、用量，在「服务器分组」里选一个权限组，「创建后立即上架」默认打开，点「创建订阅套餐」（或「创建一次性套餐」） | toast「已创建并上架」（关掉上架开关是「已保存，还没上架」）。要上架，选的权限组里至少要有一个可服务节点（未删除、在役、未超流量，所在服务器 ready 且有过心跳），否则报「绑定池中至少需要一个可服务节点」；真面板先按 run-pandora「让套餐能上架」准备 |

注意：
- 安装命令里带一次性令牌，是密钥，**不要抄进记录表或报告**，只记「出现了安装命令」；snapshot 输出里带着它时，不要原样转贴。
- 真节点接入（用命令在机器上装 pdnd）不在本 skill 内；订阅能不能连用 subscription-e2e。
- 假后端签令牌约 15 秒后服务器显示已接入，上面的节点能显示（上线），但没有真机、没有真流量。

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
