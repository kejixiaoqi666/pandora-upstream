---
name: prod-admin
description: pandora 生产后台里「管理员点的事」由运维线程替 xiaobai 做的唯一入口：admin-op.sh 经 root 的 SSH 在面板机本机调后台接口，步骤文件照前端那个页面的保存函数拼请求体，脚本只管登录、分类（直接做 / 等本人点 / 一律拒绝）、核旧值、执行、回读、记录。xiaobai 说「后台帮我改」「帮我在后台点」「调排序」「标推荐」「加月付价」「建个券」「群发」「改注册后缀」「改支付类型顺序」，或清单里列了要他在后台做的事、开发线程派来给发布开关的名单加测试账号时使用。只在运维项目 xiaobai/pandora-ops 里用；只做他要的那几件。
---

# 生产后台操作（admin-op.sh）

xiaobai 12-24 授权（营收协调线程 T-01a2a387-0e7e-713a-9ed7-2eb1b3714965）：要他在后台点的事，运维线程用这个入口替他做，方法留在仓库里复用。它是通用执行器：一种操作不写一个动词，请求体由线程自己照前端拼。配方（9 种常见操作的可照抄步骤文件）在同目录 `recipes.md`。

## 什么时候用、不用

- **只在运维项目**（`xiaobai/pandora-ops`）里用：后台账号 `PROD_ADMIN_EMAIL`、`PROD_ADMIN_PASSWORD` 与 root 钥匙只在那里。开发线程要做后台操作，照 prod-ops skill「在哪个项目里做」开一次性运维线程。
- **只做 xiaobai 要的事**：步骤文件的 `reason` 写清谁在什么时候、在哪条消息里要的（开发线程照 verify「大功能拆步」第 3 条派来加测试账号的，算他事先要的，`reason` 写那个线程）；他没要的不顺手做，清单之外看到该改的写进回报。
- 动数据修复（调余额、加时长、开单、作废佣金）先走 data-repair skill 找清根因，执行那一步再用这里。
- 后台没有接口的事（改库、改面板机配置）不归这里：前者走 data-repair skill，后者走 prod-ops skill。

## 流程

```bash
exit 1  # 示例，勿执行：单独复制要用的那一条，替换 <…> 后再跑；计划号写字面值，不用变量
bash .agents/skills/prod-ops/connect.sh                                   # root，之后 ssh prod
bash .agents/skills/prod-admin/admin-op.sh get /plans                     # 看现状（只发 GET，输出已脱敏）
bash .agents/skills/prod-admin/admin-op.sh plan .amp/in/orb-backup/admin-op/steps/<名字>.json
bash .agents/skills/prod-admin/admin-op.sh apply <计划号>                 # 只有直接做的步骤
bash .agents/skills/prod-admin/admin-op.sh guard-probe                   # 每个线程第一次带 --confirmed 之前单独跑一次
bash .agents/skills/prod-admin/admin-op.sh apply <计划号> --confirmed     # 有要本人点的步骤
bash .agents/skills/prod-admin/admin-op.sh show <计划号>                  # 计划、进度与记录
```

1. `get` 读清现状，记下要用的 id 与 `row_version`。
2. 写步骤文件（放 `.amp/in/orb-backup/admin-op/steps/`，不进仓库），照下面「怎么拼一步」。
3. `plan`：不写任何东西，打印每步的类、现在是什么、要改成什么、旧值条件满不满足，把锁定的计划写到 `<检出根>/.amp/in/orb-backup/admin-op/<计划号>.json`。整张表单的步骤（PUT），「要改成」只列请求体里和现状不同的字段（脚本拿 `read.as_body` 把现状拼成请求体的形状逐字段比），应当正好是 xiaobai 要改的那几项：多出别的字段就是请求体拼错了，改了步骤文件再出计划；`→ （没有）` 的（漏带，会被清零）和一项都不同的，脚本直接不出计划号。出计划时还记下现状拼成的整张表单的摘要，`apply` 发之前重算，别人改了表单里 `pick` 之外的字段（支付渠道没有版本号）就退 8，不把它覆盖回旧值。逐行看一遍「要改成」是不是 xiaobai 要的，不要滤掉它。
4. `apply`：只有直接做的步骤就直接跑。有要本人点的：先**单独一条命令**跑 `guard-probe`（不和别的命令串在一起，串在一起会连别的一起被拒），看到 prod-guard 拒绝它（「prod-guard 在岗，认得后台操作入口 admin-op.sh」）才继续；它真的跑出了退出码 9，就用 `reload_configuration` 重新加载配置后再探，还不行就停下报告，不执行。守卫在岗后跑 `apply <计划号> --confirmed`，prod-guard 弹框、列出每步的 `summary`，等 xiaobai 本人点；他不在就 notify_user 后等着。`--confirmed` 只认命令行里字面的这一个参数，计划号也写字面值：带 `$变量`、`$(…)`、反引号的命令 prod-guard 看不出带没带它，会按要确认的弹框。
5. 做完把 `<计划号>.record.md`（同目录，已脱敏：时间、来由、每步改前改后、请求体和现状不同的字段、全量读数改前改后的每处变化、怎么撤）贴进运维记录，回报里写结果与撤回方法。`apply` 每步发之前和之后各取一次读现状的整个响应，逐字段比，越出这一步 `may_change` 的变化就停（退 1，那一步记成「做了，但越出 may_change」，重跑也不往下做；发之前的全量读数脱敏后存进进度，断线后重跑也拿它核对）：先看是这一步带出来的正常变化（加进 `may_change`、剩下的步骤重新出计划），还是被清掉了（照记录里的「改前」补回）。

**失败就停**：哪步失败脚本就停，不自动撤回，打印做了哪几步、各自怎么撤。面板回 4xx 的那一步算没做；断线、超时、5xx 算「已发出、结果不确定」。原样重跑同一条 `apply`：做完的步骤跳过；结果不确定的，现状已满足结果条件就记做完、不再发；现状看不出来时，只有面板对这条路由做幂等重放（`routes.json` 的 `replay_safe`：套餐、支付渠道、群发）才用同一个幂等键再发，别的（建券、各种设置、试发）脚本停下：先核对它生效没有（`get`、后台审计、收件箱），没生效就把没做的步骤重新出一份计划，生效了就不用再做。现状变了退 8：先 `get` 看清是谁改的，重新写步骤文件、出计划。同一个计划同时只许一个 `apply`。不连着重试。

**登录有限额**：每条 `get`、`plan`、`apply` 登录一次、用完登出；后台登录每分钟 10 次（全站共用，xiaobai 自己登录也算在里面）、同一来源 10 分钟 60 次，超了回 429（退出码 1），过 15 分钟再跑。几件事放进一份计划，不一条条 `get` 循环。

## 三类

分类表是同目录 `routes.json`（方法 + 路由模板，拿不准的归更严的一类），守卫是 `panel/internal/app/admin_op_routes_test.go`（每条模板在后台引擎上真有；带参数的白名单模板不被更具体的路由盖住）。

- **直接做（free）**：只有表里的白名单，且请求体满足它的条件。现在是：`PUT /plans/order`（整表排序）；`PUT /plans/:id/sales` 且只改「标为推荐」（另外四项照现状原样带上、读现状是 GET 这个套餐；这条路由还管新购、续费、升级与可见范围，所以改了它们就要本人点）；`POST /settings/subscription` 只含 `info_nodes`、`protocol_prefix`（改写地址、DNS、拉取限频、导入防护改错了所有人的订阅都受影响）；`POST /settings/signup` 只含邮箱后缀白名单的两个字段；`POST /switches/:code` 拨降级开关，请求体只含 `enabled`、`reason`，且开关是 `behavior.tracking`、`notify.defense_telegram`、`node.geosite_fetch`（开关两个方向），或 `security.ip_intel_fetch` 的打开（关掉是撤一层防护，要本人点）；`POST /switches/:code/accounts` 往 `release.*` 的名单里加测试账号，请求体只含 `email`，且它等于运维项目的环境变量 `PROD_TEST_ACCOUNT_EMAIL`（没配就不成立；配方 9）；`POST /mail/templates/test`、`POST /settings/mail/test` 且收件人是登录的管理员自己（发给别人就是单发邮件）。
- **等本人点（confirm）**：白名单之外的写操作都是：价格、券、支付、佣金这些钱的规则，群发与单发邮件（含试发给别的信箱），动用户的钱、时长、状态，任何 DELETE；降级开关里管注册、下单、礼品卡兑换、邮件、后台只读、`release.*`（售卖入口、内鬼组与观察组、旧版订阅地址）的，`security.access_evidence`、`security.device_probe`（打开就开始收客户的访问与设备数据），以及关掉防护类开关、改开关的账号名单（往 `release.*` 里加测试账号除外，移出一律要本人点）。
- **一律拒绝（refuse）**：请求体里任何一层有非空的密钥类字段（键名合 `routes.json` 的 `secret_field`：口令、secret、token、key、私钥、凭据、cookie），改管理员账号、口令、两步验证、登录会话和签发密钥的路由（`/auth/*`、`/me/*`、重置口令与两步验证、改登录邮箱、节点接入令牌、REALITY 密钥、DoH 密钥），以及响应里是明文卡密、口令的（生成礼品卡码、礼品卡批次的一次性导出、批量生成账号的结果，`get` 也不读）。这些只能 xiaobai 自己在后台做；有一步是这类，整份计划出不了计划号（退出码 5），手写的计划文件带着这类步骤 `apply` 也拒绝。`get` 读到的不是 JSON（CSV 之类）只报字节数、不打印。

读现状只能用 GET，或只读的 POST（`/users/bulk/preview`、`/mail/templates/preview`）。白名单要加一条：改 `routes.json`（写明为什么不动钱、改错了影响谁），跑契约用例与守卫，走 reviewing-changes skill 的合入前审查。`replay_safe` 只放挂了幂等中间件的路由，守卫 `admin_op_replay_pg_test.go` 逐条核对它不带幂等键就被拒。

## 步骤文件

```json
{
  "reason": "xiaobai 12-24 在 T-… 的消息里要的：……",
  "steps": [
    {
      "title": "一句话：做什么",
      "summary": "给确认框的一行：改什么、从什么改成什么、影响多少人（≤120 字，不写邮箱与密钥）",
      "method": "PUT",
      "path": "/plans/<套餐 id>/sales",
      "body": { "…": "照前端的保存函数拼，没有请求体写 null" },
      "read": { "method": "GET", "path": "/plans/<套餐 id>", "pick": ".plan | {recommended, row_version}",
        "as_body": ".plan | {expected_row_version: .row_version, visibility, visible_group_ids, allow_new_purchase, allow_renewal, allow_upgrade, recommended}" },
      "before": ".recommended == false and .row_version == 7",
      "after": ".recommended == true",
      "may_change": ["plan.recommended", "plan.row_version", "plan.active_subscriptions"],
      "undo": "一句怎么撤回"
    }
  ]
}
```

- 路径以 `/` 开头、不带 `/v1`，写操作不带查询串；一份计划 1 到 20 步，要本人点的最多 10 步（确认框只列 10 步）。
- `read.pick` 从读现状的响应里取要比的那一小块（jq，缺省整个响应）。出计划时记下它的摘要，`apply` 时重读、不一样就退 8：取会被别人随手改动的计数（在用订阅数、今日笔数）会白白退 8，只取这一步要改的字段与 `row_version`。
- `read.as_body`（PUT 必须写，别的可写）：jq 表达式，把读现状的整个响应拼成和 `body` 同形状的请求体，即什么都不改时前端会发的那份；照前端的保存函数写一次，请求体就从它在现状上换掉要改的几项得来（配方 2、7 的写法）。`plan` 拿它和 `body` 逐字段比。
- `may_change`（PUT 必须写，别的可写）：改完以后读现状的整个响应里只许变的路径。点分，数组下标写数字，元素带不重复 `id` 的数组按 id 配对、路径里写 id（`providers.<渠道 id>.methods`），换了先后的报在 `<数组>.（顺序）` 上；`*` 配任意一段，写到哪一段就管住它下面的一切（`plan.prices`）。顾客操作会自己变的计数（`plan.active_subscriptions`、渠道的 `today`）也写进去，免得撞上就停。
- `before` 对取出的值（带旧值条件：写清改前是什么，不只写 true）；`after` 对写完后重读取出的值，`$response` 是写请求的响应（发信类用它：`$response.queued == 1`）。都是 jq 表达式，在清空的环境里算（拿不到环境变量），不用 `import`、`include`。
- 同一个资源一份计划只写一次：第一步写完 `row_version` 变了，第二步带的旧版本号会被 409 拒。要改两次就分两份计划。不同的资源（三个套餐各加一档价）放进同一份计划，xiaobai 点一次确认。`apply` 每步发之前再核一次 `pick`，所以 `pick` 别取到前面步骤会改的东西，否则退 8。
- 每个写请求自动带幂等键 `admin-op-<计划号>-<步号>`，不用自己写。

## 怎么照前端的保存函数拼一步

1. 在后台页面找那个按钮的保存函数：`rg -n "api\.(post|put|patch|delete)\('v1/<路径>" panel/frontend/src/admin/screens`，读它拼 `body` 的那个函数（如套餐整张表单 `plans/form.ts` 的 `editBody`，销售开关 `salesBody`，券 `marketing/logic.ts` 的 `buildCouponRequest`，支付渠道 `payment/provider-form.ts` 的 `providerBody`）。
2. 对照后端的请求 DTO（`panel/internal/module/<模块>/handler/` 里 `BindJSON` 进去的那个结构）：非指针字段漏传会被当成零值（布尔是 false、数字是 0），所以整张表单的接口要从 `get` 的结果把每个字段原样带上，只换要改的那几个；指针字段（`*bool`、`*[]string`）漏传就是不改，只发要改的键。
3. 单位照前端：金额是整数分，百分比折扣是万分比（20% = 2000），流量是字节，时间是带时区的 ISO（站点时区北京时间，`2027-01-01 00:00` 写 `2026-12-31T16:00:00Z`）。
4. 密钥类字段（支付渠道的 `key`、`webhook_secret`）留空串就是不改，别填。
5. 整张表单（PUT）把「什么都不改时会发的那份」写成 `read.as_body`，请求体由它在现状上换掉要改的几项；拼好先 `plan`，打印的「要改成」应当只剩要改的那几项。

## 退出码

0 正常；1 出错（连不上、接口报错、某步执行或回读没过、全量读数越出 may_change、结果不确定、同一计划另有 apply 在跑：已停，做过的步骤与撤法已打印；登录限频也是 1）；4 登不进后台（两步验证、人机验证、口令不对、被拦：停下问 xiaobai，不绕过）；5 有一律拒绝的步骤（没出计划号）；6 有要本人点的步骤但没带 `--confirmed`（什么都没做）；8 现状和出计划时不一样、计划文件被改过、分类变了（什么都没做，重新出计划；某步发出之前现状变了也是 8，那一步与之后的没做）；9 旧值条件不满足（没出计划号），或 `guard-probe` 真跑起来了（守卫不在岗）；64 用法或步骤文件不合格（含整张表单的请求体漏带现状里有的字段、和现状一模一样）。

## 脚本自己守的

- 只从检出里本目录的 `admin-op.sh` 运行（prod-guard 按「`.agents/skills/` 下的 prod-admin 目录里的 admin-op.sh」这个路径认它，拷走、改名都不跑），计划只放 `<检出根>/.amp/in/orb-backup/admin-op/`，没有改目录的开关。
- 口令、令牌、cookie 只经标准输入交给面板机上的 `curl --config -`（登录、请求、登出与 node-upgrade.sh 共用 prod-ops 目录里的 `admin-api.sh`），不进命令行参数与输出；打印与记录里密钥类字段的值换成 `***`、邮箱只留前后两位（客户邮箱不进线程记录）。
- 计划号由计划内容的摘要算出，文件改过就对不上（退 8）；摘要对得上也不当可信：`apply` 发任何请求之前照 `plan` 同一套校验再过一遍（读现状只能是 GET 或只读的 POST，退 64），先拒绝拒绝类的步骤（退 5），读完现状再按当前的分类表重算每步的类，和计划里不一样退 8。
- 请求体、响应、计划经 0700 临时目录里的文件交给 jq，不进命令行参数。
- 契约用例 `admin-op_test.sh`（假 ssh 扮后台接口，在 panel-deploy.yml 里和 node-upgrade_test.sh 同一处跑）。
