# 外部探测站（tools/watch）

从生产机外面看 pandora 正不正常：跑在 Amp Box 上，探测不花 AI，只在状态翻转时推值班插件的 webhook（单台节点的翻转只上状态页）（插件 `prod-oncall` 每条要处理的告警在运维项目开一个一次性值班线程；xiaobai 2026-12-19 定告警只走 Amp，不再推 Telegram）。
生产机里面的检查仍是 `panel/deploy/healthcheck.sh`（每 10 分钟），它把每一轮的结论作为心跳发到这里；
整机宕机、断网时它自己发不出告警，由这里的「死人开关」报。

## 两个应用

同一个程序，部署成同一台 Box 上的两个应用：

| 应用 | 目录 | 命令 | 访问 |
|---|---|---|---|
| 监控与状态页 | `tools/watch` | `watch monitor` | 私有：Box 主人登录 Amp 后才能打开 |
| 心跳接收端 | `tools/watch/hb` | `watch hb` | 公开：只认 `/hb/<令牌>` 与 `/run/<打卡令牌>`，别的一律 404 |

私有应用收不到生产机的请求，所以心跳单独一个公开应用；监控应用每分钟用同一个令牌去读它记下的最后一次心跳。

## 查什么

| 检查 | 多久一次（失败后） | 连续几次失败算异常 | 正常的样子 |
|---|---|---|---|
| 探测站出网（`WATCH_CONTROL_URL`） | 1 分钟 | 3 | 回 2xx。不通时这一轮别的都不跑、不计失败 |
| 页面（`http`） | 2 分钟（1 分钟） | 2 | 状态码等于 `status`，正文含 `contains`；不跟跳转 |
| 证书（`http` 里的 https 地址顺带） | 同上 | 1 | 剩余不少于寿命的 1/3（最多 14 天），与 healthcheck.sh 同口径 |
| 订阅（`subscriptions`） | 1 小时（5 分钟） | 2 | 带运维令牌、`flag=meta` 拉到 200，至少一个真实节点（信息节点不算） |
| 节点（`node_subscription` 那条订阅里、过了 `node_include` / `node_exclude` 的每个节点） | 30 分钟（5 分钟） | 2 | 官方 mihomo 完整握手后经节点打开 `node_test_url`。只记在状态页与事件、一律不推送（值班插件不推；xiaobai 12-12 定：节点机器停机、断网、线路与后台填的配置不归开发管，根 AGENTS.md「职责划分」。版本弄坏节点由面板的节点收敛停发（error 日志「节点收敛停发」，报错分组开线程）与面板机上的「节点集体失联」报）。从没通过的节点变异常时状态页也不算翻转（从探测站这个位置本来就连不到的线路） |
| 生产机心跳 | 1 分钟 | 1 | 25 分钟内收到过，且那一轮是 `status=ok`；接收端没有记录时为「待定」、不报 |
| 定时运行打卡 `run:<名字>`（配了 `WATCH_RUN_TOKEN` 才有） | 5 分钟 | 1 | 开发项目里定时开的运行（巡检兜底 `patrol`、报错分组 `errors`）每次跑到结论就打一次卡，带上自己该每隔几分钟来一次；离上次打卡不超过两个周期加 10 分钟。超过就报「没打卡」：日程停了、宿主线程被归档或运行开不出来时没有别的环节会报。读不到打卡记录连续 3 次也报。变更进行中照查 |
| 值班告警入口 `hook:alerts`、值班备用入口 `hook:fallback`（分别配了 `WATCH_AMP_WEBHOOK_URL`、`WATCH_AMP_FALLBACK_URL` 才有） | 6 小时（5 分钟）。每次 ping 都会叫醒宿主线程的 orb，而 Amp 没有不叫醒就能分辨归档的请求（GET 归档前后都回 405，重复的 `Idempotency-Key` 归档后照样回 200 或 409），所以只留这个底；真告警送不出去的入口立刻补一次 ping，宿主被归档另由「巡检兜底」日程每 4 小时查线程状态发现 | 2 | 签好名的 `kind=ping` POST 回 2xx。宿主线程被归档时地址回 404。两个入口互相看护：`hook:alerts` 的翻转只推备用入口，`hook:fallback` 的翻转单独一条推主入口；插件收到「对方不通」只 `notify_user`，写明是哪个宿主线程（不开值班线程，不自动恢复归档）。两个一起断时只剩状态页。变更进行中照查 |

**变更进行中**：最近一次心跳（25 分钟内）带 `maint=<种类>`（现在只有面板升级的 `panel`）时，页面、证书、订阅、节点与心跳本身变坏一律不记不推（面板升级会停服）；变更标记由 `upgrade.sh` 写在面板机上，到期或删掉后下一次心跳就不带了。心跳每 10 分钟一次，变更开始后到下一次心跳之间的翻转照常推。

**新报错叫醒报错分组**：心跳带 `errs=<标签,…>`（生产 `error-groups.sh` 此刻列出的新出现或变多的报错类，只有 `err-<12 位>`）时，24 小时内没报过的标签推一条 `errors` 告警（两次至少隔 30 分钟，其间冒出的攒到下一次一起推；不是检查项，不上状态表，只记进事件），值班插件 `prod-oncall` 收到它不开值班线程，直接在开发定时任务宿主（原报错分组宿主）下开一次报错分组（prod-ops「每小时报错分组」）。同一个标签 24 小时后还在报就再推一次。

**定时运行打卡**：prod-ops skill 的 `patrol.sh` 跑到结论后 `POST /run/<打卡令牌>`，表单 `job=<名字>&every=<分钟>`（地址在开发项目的 secret `PATROL_CHECKIN_URL` 里，周期写在脚本里，和日程一起改）；`every=0` 表示这条日程撤掉了，接收端删掉记录，监控把这一项从状态页删掉、不算恢复。打卡令牌和心跳令牌是两把：开发项目的 orb 拿到的那把不能冒充生产机心跳。翻转推 `run` 告警，值班插件只 `notify_user`、不开值班线程。

**发版兜底**：每 15 分钟读一次 `.github/workflows/release-watch.yml`（全天每 30 分钟只读地看一次标签与 `release.sh plan`）最近一次成功 run 的结论步骤「结论 <结论>」。`ready:<提交>`（只在自动发版关着时有）连续两次 run 是同一个提交、`stuck:<版本>`（交给升级 30 分钟还没过观察窗口，或过了观察窗口 60 分钟还没结果）或 `unclaimed:<版本>`（出包超过 60 分钟没人接）一次，就推一条 `release` 告警：值班插件对 `ready` 开一个独立的一次性发版运行，对 `stuck`、`unclaimed` 在运维项目开接手线程，它先 `notify_user` 再接手（release skill「兜底：接手」）；同一个结论 7 天内只推一次。最近一次成功的 run 超过 2 小时（兜底停了或一直失败）推一条 `verify-error`（种类沿用旧名），同一段停摆一次，值班插件在开发项目开修复线程。2026-12-19 之前的 run 里的「核验」「样本」步骤不再读（核验登记撤掉）。仓库公开，GitHub API 不带令牌。

**面板升级结果**由心跳的 `upgrade=` 推 `upgrade` 告警（下面「心跳」），值班插件补结果标签并 `notify_user`；`Panel receipt` 工作流失败时结果标签补不上，由发版兜底的 `stuck` 接手。探测站不再自己读 `prod/`、`prod-failed/` 标签直发消息（xiaobai 2026-12-19 定，去掉 Telegram）。

订阅里去掉或筛掉的节点、配置里删掉的页面与订阅（下次启动时）直接从列表里删，不算恢复、不推送。

## 不被自己的风控判成异常

- 打面板的请求都带 `X-Pandora-Ops: <WATCH_OPS_TOKEN>`（值等于生产 `secrets.ops_token`）：面板的风控不判不计，拉取日志记成运维，行为判定不算。
- 节点没有运维令牌：只用一个专用探测账号、一个固定出口（这台 Box），每 30 分钟一轮，只做完整握手的连接。探测账号不放进内鬼组、观察组。

## 配置（都在监控应用的 Box secret 里，改完重新部署才生效）

| 名字 | 是什么 |
|---|---|
| `WATCH_CONFIG` | JSON，见下面；有面板域名与后台前缀，也存成 secret |
| `WATCH_PROBE_SUB_URL` | 探测账号的订阅链接（带令牌） |
| `WATCH_OPS_TOKEN` | 运维令牌（至少 32 字节）；配了订阅就必填 |
| `WATCH_HB_BASE`、`WATCH_HEARTBEAT_TOKEN` | 心跳接收端的地址（`https://<心跳应用>.onamp.dev`）与令牌（至少 32 字节）；心跳接收端应用也要配同一个令牌 |
| `WATCH_RUN_TOKEN` | 可选（要和 `WATCH_HB_BASE` 一起配）：定时运行打卡的令牌，至少 32 字节，不能和心跳令牌相同；心跳接收端应用也要配同一个，没配的那一头 `/run/` 一律 404 |
| `WATCH_AMP_WEBHOOK_URL`、`WATCH_AMP_WEBHOOK_SECRET` | 可选：值班插件 `prod-oncall` 的 webhook 地址与签名密钥（插件注册在运维项目里专用的「值班插件 webhook 宿主」线程里，那个线程归档则地址失效；换宿主要换 webhook key，地址随之变） |
| `WATCH_AMP_FALLBACK_URL` | 可选（要和上一行一起配）：值班备用入口，同一个插件在运维项目另一个专用宿主线程「值班备用入口宿主」里注册的 webhook，签名用同一把 `WATCH_AMP_WEBHOOK_SECRET`。只收主入口不通与恢复的翻转、只 `notify_user` |
| `WATCH_CONTROL_URL` | 可选，缺省 `https://www.gstatic.com/generate_204` |
| `WATCH_RELEASE_REPO` | 可选（环境变量，不是秘密）：发版兜底读哪个仓库的 `release-watch.yml`，写成 `owner/name`；空的不读 |
| `WATCH_DISPATCH_TOKEN` | 可选：GitHub fine-grained token，只给 `WATCH_RELEASE_REPO` 那个仓库、权限只开 Actions: Read and write。配了就每 30 分钟在 `main` 上 `workflow_dispatch` 一次 `auto-release.yml` 与 `release-watch.yml`（GitHub 的 schedule 对这个仓库越拖越晚，每 30 分钟的 cron 一次都没落下来）；触发不了（过期、权限不够）记成检查项 `dispatch`、连续两次推告警。token 有到期日，到期前换 |

`WATCH_CONFIG`：

```json
{
  "http": [
    {"name": "用户端首页", "url": "https://<面板域名>/", "status": 200, "contains": "<div id=\"root\""},
    {"name": "用户端接口", "url": "https://<面板域名>/v1/site-config", "status": 200},
    {"name": "后台登录页", "url": "https://<面板域名>/<后台前缀>/", "status": 200}
  ],
  "subscriptions": [
    {"name": "默认组", "host": "<默认组的订阅域名>"},
    {"name": "分销专用组", "host": "<分销组的订阅域名>"}
  ],
  "node_subscription": "默认组",
  "node_exclude": ["IEPL", "IPv6"],
  "node_test_url": "https://www.gstatic.com/generate_204"
}
```

页面写完整地址：探测链接通常落在订阅域名上，那里的 nginx 只放行订阅路径。
`node_include`（非空时只测名字含其中任一词的）与 `node_exclude`（去掉名字含其中任一词的）按节点名子串筛，筛掉的完全不连。
订阅项不写 `url` 时拉 `WATCH_PROBE_SUB_URL`；写了 `host` 就把链接的主机换成它，每个订阅域名各拉一次。
告警与状态页里出现的订阅链接、令牌一律抹成「[已抹掉]」。

## 告警 JSON（第 1 版，推给 `WATCH_AMP_WEBHOOK_URL`）

一轮探测里翻转的几项合成一条 POST，没送成的下一轮重试，24 小时后放弃。

- 请求头 `Idempotency-Key` 是 `id`（重试同一条时不变），`X-Watch-Signature` 是 `sha256=<hex(HMAC-SHA256(WATCH_AMP_WEBHOOK_SECRET, 原始正文))>`，收的一方先验签再用。
- webhook 体检（`hook`）另发 ping：正文 `{"version":1,"source":"pandora-watch","kind":"ping","id":"watch-ping-<秒>-<12 位>","at":"<UTC>"}`，请求头同上。插件收到 `kind=ping` 验签后回 2xx、不开线程。
- `down` 是推送这一刻还异常的项数；`changes[].state` 是 `down`（变成异常）或 `ok`（从异常恢复），`previous` 是翻转前（`ok` 或 `unknown`）。
- `check` 是稳定的键：`control`、`http:<名字>`、`cert:<名字>`、`sub:<名字>`、`node:<节点名>`、`mihomo`、`heartbeat`、`hook:alerts`、`hook:fallback`（只推主入口，`hook:alerts` 的只推备用入口）、`dispatch`（定时触发发版兜底的两个 workflow）、`errors`（新报错，`message` 是逗号分隔的标签）、`release`（发版兜底，`message` 是结论）、`verify-error`（release-watch 停摆，`message` 以 `error：` 开头）、`upgrade`（面板升级或回滚的结果，每个升级单元一次，`message` 是 `<单元名>,<版本>,<结局>`）；后四种只有 `down`、没有恢复；`kind` 是冒号前那段。

```json
{
  "version": 1,
  "source": "pandora-watch",
  "id": "watch-1796700000-1a2b3c4d5e6f",
  "at": "2026-12-08T10:00:00Z",
  "status_url": "https://<监控应用>.onamp.dev/",
  "down": 1,
  "changes": [
    {"check": "heartbeat", "kind": "heartbeat", "name": "生产机心跳", "state": "down", "previous": "ok",
     "since": "2026-12-08T10:00:00Z", "message": "生产机 27 分钟没发心跳（整机宕机、断网或巡检停了）"}
  ]
}
```

## 心跳（生产 → 心跳接收端）

生产 `/etc/pandora/deploy.env` 的 `PANDORA_HEARTBEAT_URL=https://<心跳应用>.onamp.dev/hb/<WATCH_HEARTBEAT_TOKEN>`。
`healthcheck.sh` 每一轮 POST `status=ok|alert&problems=<条数>`（不带告警文案），变更标记没到期时另带 `maint=<种类>`，有新出现或变多的报错时带 `errs=<err-<12 位>,…>`（至多 20 个），24 小时内有面板升级结果时带 `upgrade=<单元名>,<版本>,<结局>`，`status=alert` 时带 `digest=<12 位十六进制>`（问题集合的摘要，去掉括号里的提示、长串 id 与数字后算，不含原文；心跳已经异常时摘要变了探测站再推一次 `heartbeat`，同一组问题不重复推，变更进行中不推也不记；xiaobai 2026-12-19 定）（这几项形状不对整条回 400；别的字段不看、不存，还没升级的面板机另带的 `freeze=` 与节点轮次的 `gate`、`gate_server`、`gate_count`、`gate_recheck`、`gate_only`、`round`、`progress` 照收、不因它们拒收，发布冻结与节点轮次都在 2026-12-19 撤掉），地址只经 curl 的标准输入传。
接收端回 204；令牌不对回 404；`GET` 同一地址回最后一次（从没收到过时 `received_at` 是零值）。

## 状态页

监控应用的 `/` 是给人看的表（异常在前，每分钟自动刷新），`/status.json` 是同样的内容加最近 50 次翻转，
值班线程要看时读它：`amp boxes sign-in <box> <应用> --cookie-jar <文件>` 后 `curl -b <文件> <地址>/status.json`。

## 本地跑

```bash
cd tools/watch && go test -race ./... && bash build.sh
```

`bash build.sh` 编出 `bin/watch` 并下载 `bin/mihomo`。`watch monitor` 读上面的环境变量，`PORT` 缺省 8080、数据目录缺省 `./data`；`watch hb` 缺省 8081。
