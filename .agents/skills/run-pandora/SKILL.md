---
name: run-pandora
description: 在 Amp orb 里把 pandora 跑起来看：起前端假后端（不要数据库）并给用户一条在 Amp 里点开就登录好、直达那一页的预览链接、截图读页面，构建 pandora 与 pdnd，起真面板，出发布包。改完页面要给用户看，或用户说「跑起来」「截个图」「看看页面」「给我看看」「build 一下」「出个包」时使用。
---

# 运行与驱动 pandora

路径都相对仓库根。面板是一个二进制 `pandora`（`panel/cmd/pandora`），子命令 `serve`（用户端 :9000、管理后台 :9001、节点 gRPC :9443，配了 `grpc.node.public_host` 才监听）、`worker`（队列与定时任务）、`migrate up|down|status|manifest|verify`、`admin …`。它要 PostgreSQL 18 与 Redis。

| 要看什么 | 起什么 |
|---|---|
| 页面长什么样、交互与文案 | 假后端（`panel/frontend/dev/mock-api.ts`，状态在内存） |
| 接口与页面一起、真数据流 | 真面板 + docker 数据基座：orb 里用 dev-server skill 的 `ensure-dev-server.sh` 一条起全，带种子账号与一键登录 |
| 生产方式安装（systemd、nginx、证书） | orb 里不做：要一台用户提供的 Linux 机器，按 `panel/deploy/install.sh` 与 README「部署」 |

真栈上的自动化（PG 用例、e2e、冒烟栈、Playwright 购买路径）走 CI，见 verify skill。

## 假后端（首选）

```bash
amp orb services ensure      # 起 .amp/services.yaml 声明的 customer-mock（5181）与 admin-mock（5182），另有 HTML 原型 prototype（5183，`dev/prototype/` 改文件自动刷新）与 storybook（6006），打印各自的 Amp portal 地址
```

- 要前端依赖：`.agents/setup` 在有项目 secret `HUGEICONS_NPM_TOKEN` 时已经 `npm ci` 过。环境里没有这个变量时假后端起不来，告诉用户，不绕过私有源。
- `ensure` 会把四个服务全起来；2 核 4 GB 的 orb 上再跑 tsc 和浏览器会被 OOM 杀掉（exit 137）。只看一端时，起好后停掉用不上的：`amp orb service stop storybook`（prototype 同理）。页面卡在「后台已更新，请刷新页面」、`.amp/in/dev.log` 停在 `optimizer bundling` 时，`amp orb service restart admin-mock`（或 customer-mock）。
- 自己看用 `http://localhost:5181`（用户端）、`http://localhost:5182`（后台）；给用户看发 `ensure` 打印的 Amp portal 地址，不发 localhost。
- 假账号：后台 `admin@example.test`，用户端 `user@example.test`，口令在 `panel/frontend/dev/mock-api.ts` 的 `MOCK_ACCOUNTS`。
- 用户端另有 empty / multi / error / slow 等假场景，用法见 `.agents/rules/frontend-mock-customer.md`。
- 订阅导入页（浏览器打开订阅链接时的那一页）在用户端假后端的 `/import/import.html?s=default` 看，不用登录；`s` 另有 `expired`、`unlimited`、`reseller`（夹具 `panel/frontend/dev/import-page.ts`）。改了共用令牌、kit 组件或 App 列表，顺手看一眼它。
- 截图与读文字用 `agent-browser`（using-agent-browser skill）：

  ```bash
  agent-browser --session admin open 'http://localhost:5182/'
  agent-browser --session admin set viewport 1280 900 2
  # 登录：snapshot -i 拿到邮箱、口令输入框与登录按钮的引用，fill、click
  agent-browser --session admin open 'http://localhost:5182/#/users/list'
  agent-browser --session admin wait --fn '/共 [\d,]+ 位/.test(document.body.innerText)'   # 等表尾「共 N 位」；侧栏也有「用户」，等它会截到空表
  agent-browser --session admin screenshot "$PWD/.amp/in/artifacts/admin-users.png"
  agent-browser --session admin get text body        # 页面可见文字
  ```

- 改了 `dev/` 假后端或 vite 配置后 `amp orb service restart customer-mock`（或 `admin-mock`）；页面源码改动 vite 自己热更新（实测 0.1–0.2 秒，不用重开页面）。
- 怎么选「直接改 + 热更新」还是「先出原型」，见 `panel/frontend/AGENTS.md`「UI 改动怎么做」。
- 同一入口要第二个 vite 实例（并行测试、冻结时钟的一份）时加 `--bypass-lock`：vite 8 发现同一工程已有 dev 进程就拒绝启动。

### 给用户一条登录好的预览链接

给用户看页面，一律给一个点开就登录好、直接停在那一页的链接，不让他先登录再自己找页面：

```text
<预览地址>/__mock/login?to=<# 后面的地址，URL 编码>[&email=<别的演示账号>]
```

- 例：看 `#/help?tutorial=flclash` 就是 `to=%2Fhelp%3Ftutorial%3Dflclash`，用 `node -p 'encodeURIComponent(process.argv[1])' '/help?tutorial=flclash'` 编码；不编码时 `&` 会把 to 截断。to 只收 ASCII（中文查询回 422），不带 to 时用户端到 `/subs`、后台到 `/dash`。预览地址取自 `amp orb services ensure` 打印的网址（去掉后面的路径），用户端与后台都有这个地址，能反复打开、不过期。
- **路径写错不报错**：不存在的页面会静默落回我的套餐。发出去之前用 agent-browser 打开这条链接，`get url` 核对 `#` 后面是不是目标页。
- `email` 每端只有两个：本端演示账号（缺省，`dev/mock-api.ts` 的 `MOCK_ACCOUNTS`）和 `totp@example.test`（跳过两步验证直接登好）。要看 empty、multi 等用户端场景，先 `POST /v1/__mock/customer-scenario {"name":"…"}` 切换（场景表在 `dev/mock/customer/fixtures.ts`），链接本身切不了。
- 每打开一次多一条「登录的设备」；要截账号安全页，用下面的 `ui-shots.sh`（复用会话）或重启假后端。
- 回复里写成 `[看教程页](<链接> "amp-portal")`，点开在线程旁边的预览窗格里显示，不跳出 Amp；要在回复里直接操作就写 `![看教程页](<链接> "amp-portal")`。
- 只有假后端有。真面板用 dev-server skill 的 `/__dev/login`。

### 一条命令截一组状态

```bash
bash .agents/skills/run-pandora/scripts/ui-shots.sh customer .amp/in/artifacts/shots/after /subs /plans   # 后台把 customer 换成 admin
```

- 免点登录（页面里调登录接口，浏览器会话里已登过就复用，不会每次多一台「登录的设备」），用户端 375 与 1280、后台 1280，浅色深色各一张，再拼一张 `<app>-contact.jpg` 总览图，一次 view_media 看完。
- 页面常驻：每种宽度 × 主题只刷新一次，地址之间改 `location.hash`，等「没有 `aria-busy`、正文 400ms 不再变」就截，不用固定 sleep；动画与过渡注入样式关掉。实测 8 张约 17–20 秒、12 张约 30 秒。
- 环境变量：`PORT`（另起的实例）、`WIDTHS`、`THEMES`、`NO_LOGIN=1`（截首页、登录页）。
- 总览图里看着不对的，打开那一张原图再判；带文字目标的 view_media 在缩小的总览图上会误判深色卡片。

### 改前改后逐像素对比

改共享组件、令牌、全局样式时，用它查「波及了哪些页面」，比人眼翻截图可靠：

```bash
# 冻结时钟的假后端（一份就够；同一个 PANDORA_MOCK_NOW，改前改后才可比）
amp orb service start fe-frozen --cwd panel/frontend --port 5191 \
  --command 'PANDORA_MOCK_NOW=2026-12-04T06:00:00Z npm run dev:customer -- --host 0.0.0.0 --port "$PORT" --strictPort --bypass-lock'
PORT=5191 bash .agents/skills/run-pandora/scripts/ui-shots.sh customer /tmp/shots/before /subs /plans /orders /account
# …改样式，vite 热更新…
PORT=5191 bash .agents/skills/run-pandora/scripts/ui-shots.sh customer /tmp/shots/after  /subs /plans /orders /account
bash .agents/skills/run-pandora/scripts/ui-diff.sh /tmp/shots/before /tmp/shots/after 0   # 有差的列出来，差异图在 after/diff/
```

- `PANDORA_MOCK_NOW`（`dev/mock/clock.ts`）：假后端的「现在」与页面里的 `Date` 停在同一刻，倒计时、「几分钟前」、登录时间不再变。实测隔一分钟拍两遍 8 张：冻结时 8/8 逐像素相同，真实时钟 8/8 有差（0.008%–0.1%）。
- 时间停住后，靠时间流逝才变的东西（冷却、会话过期、限频窗口、30 秒宽限）也不变，测这些时别设。
- 灵敏度：`Table.module.css` 的单元格内边距改 1px，用户列表差 4%、套餐页 1.5%。阈值缺省 0.1%；冻结时钟下不改代码就是 0，阈值可以给 0。
- 后台同样适用（`dev:admin` 加同一个变量）：实测 `/servers`、`/nodes/nodes`、`/users/list`、`/dash` 隔 25 秒两遍全部 0 差异；真实时钟下 `/servers` 有 0.06% 的心跳噪声。

### 用户端首页（Go 片段）不起真面板

```bash
amp orb service start home-dev --cwd panel/frontend --port 5193 \
  --command 'PANDORA_DEV_HOME=1 npm run dev:customer -- --host 0.0.0.0 --port "$PORT" --strictPort --bypass-lock'
```

- 入口页在 `#root` 前插入 Go 真模板（`panel/internal/pkg/webapp/home_render.go` 的 `renderHome`）渲染的首页片段，数据是夹具 `panel/frontend/dev/home-preview.json`（字段名照 `home.go` 的 `Home`）。经 `go test -run ^TestHomePreview$`（`home_preview_test.go`）渲染，不复刻模板。
- 改 `home.css` 走热更新；改 `home_render.go` 或夹具，页面整页刷新并重新渲染，实测 1.5–2.3 秒（第一次编译约 14 秒）。原来要起真面板，冷启动约 8 分钟。
- 未登录打开 `/` 看首页；已登录（会话提示在）时首页被藏起来，`localStorage.clear()` 后刷新。

## 构建 Go

```bash
(cd panel && go build -o /tmp/pandora-run/bin/ ./cmd/pandora)   # 出一个 pandora 二进制
(cd pdnd && go build -o /tmp/pandora-run/bin/pdnd .)
/tmp/pandora-run/bin/pandora --help
/tmp/pandora-run/bin/pdnd -self-check   # 能力矩阵自检
/tmp/pandora-run/bin/pdnd -version
```

## 起真面板

orb 里首选 dev-server skill：`bash .agents/skills/dev-server/ensure-dev-server.sh`（数据基座、开发构建、迁移、种子、serve、worker、两个前端 vite，端口在 `.amp/dev-ports.json`，日志在 `.amp/in/dev.log`，`/__dev/login` 一键登录）。种子数据里已有可服务的节点与上架的套餐，下面「让套餐能上架」只在自己新建线路时才要。以下是手动的做法（本机开发、或要一步步来时）。

`panel/dev/.env` 由 `.agents/setup` 照 `panel/dev/.env.example` 生成（随机口令，只给这个 orb 的数据基座用）。样例里没有 `PANDORA_GRPC_NODE_PUBLIC_HOST`（`grpc.node.public_host`，节点连面板用的主机名或 IP）：不设时 serve 照常起，但节点 gRPC 通道不启动，后台加服务器、签安装令牌都报「节点通道未配置（grpc.node.public_host），不能签发安装令牌」。要走加服务器、拿安装命令的流程，起 serve 之前补上（orb 里没有真节点来连，填本机回环地址就够）。在 `panel/` 下：

```bash
grep -q '^PANDORA_GRPC_NODE_PUBLIC_HOST=' dev/.env || echo 'PANDORA_GRPC_NODE_PUBLIC_HOST=127.0.0.1' >> dev/.env
make up                 # PG18 + Redis 8，只绑 127.0.0.1:5433 / 6380；docker 报 permission denied 时用 sg docker -c 'make up'
make migrate            # pandora migrate up（以 pandora_owner）；第一次要下载模块并编译，要几分钟；内存紧被杀时先停掉假后端等进程再跑
make frontend-embed     # 可选：把真前端嵌进二进制，否则 :9000 / :9001 的根路径只有占位页（要 npm 依赖）
```

serve 与 worker 是长驻进程，用受管服务起，不用 `&` 或 tmux：

```bash
amp orb service start pandora-serve --cwd panel --port 9000 --portal --title '用户端（真面板）' --command 'make serve'
amp orb service start pandora-worker --cwd panel --command 'make worker'
amp orb portal 9001 --title '管理后台（真面板）'
```

- 建管理员：`set -a && . ./dev/.env && set +a && go run ./cmd/pandora admin create --email <邮箱> --password-stdin`，口令从标准输入给（`printf '%s\n' "$pw" | …`），不写在命令行参数里。用户端账号在用户端注册，或在后台「用户 › 批量运营 › 批量生成用户」生成。
- `make` 的各目标先把 `dev/.env` 导进环境（viper 按 `PANDORA_` 前缀读）。`make invariants` 与 `deploy/psql.sh`（经 `PANDORA_DEPLOY_ENV=dev/.env`）要本机有 `psql` 客户端，orb 里默认没有；进库用下面「进库」的办法。
- 用完：`amp orb service stop pandora-serve`、`amp orb service stop pandora-worker`、`make down`（保留数据卷）。

### 进库

orb 里没有 `psql` 客户端，用 `bash .agents/skills/dev-server/devsql.sh "SELECT …"`（或 SQL 从标准输入给）：它进数据基座容器里的 psql，口令在容器自己的环境变量里，不上命令行。

### 让套餐能上架

套餐上架（新建时「创建后立即上架」默认打开）要求它绑的权限组里至少有一个可服务节点：节点在役（`serving_status = 'active'`），所在服务器 `status = 'ready'` 且有过心跳。真节点接入后由节点端完成这些；ensure-dev-server 起的真面板上，种子的「开发线路」已有本机真节点端（dev-server skill「本机节点端」），选它就能上架。自己新建的线路没有节点端，照 `panel/tests/e2e.sh` 第 3 节用 SQL 标上：

1. 后台建权限组：「节点 › 权限组」（`#/nodes/pools`）点「新建权限组」。
2. 后台建服务器：`#/servers` 点「添加服务器」（要先配好上面的 `PANDORA_GRPC_NODE_PUBLIC_HOST`，否则签令牌那一步报错，服务器照样建成草稿）。安装命令不用执行。
3. 后台建节点：`#/nodes/nodes` 点「新建节点」，选协议（e2e.sh 用 shadowsocks），地址填虚构值（如 `203.0.113.31`），端口任填，所在服务器选第 2 步那台，权限组选第 1 步那个；「保存后立即显示」关着，保存。
4. 从详情页地址取 id：服务器 `#/servers/<服务器id>`，节点 `#/nodes/nodes/<节点id>/…`。用上面「进库」的命令跑：

   ```sql
   UPDATE servers SET status = 'ready', last_heartbeat_at = now() WHERE id = '<服务器id>';
   UPDATE nodes SET serving_status = 'active' WHERE id = '<节点id>';
   ```

5. 回后台刷新，再去 `#/plans` 新建套餐、选这个权限组，就能上架。

心跳只写了一次，过一会儿节点会显示离线；可服务只看有没有过心跳，不影响上架。这是只给 orb 里一次性库用的捷径，不用在任何真实部署上。

## 出一份发布包

不在 orb 里凑包，用 CI 的发版演练出（和正式发版同一套流程，约 6 分钟）：

```bash
git push origin <分支>    # 要测的提交先推上去
gh workflow run release.yml --ref <分支> -f version=v0.0.0-dev.<短 sha>
gh run list --workflow release.yml --limit 1
gh run download <run id> -n pandora-panel-v0.0.0-dev.<短 sha> -D /tmp/release/
```

出来的是 `pandora-panel_<版本>_linux_{amd64,arm64}.tar.gz`（含 pdnd 二进制、`get.sh`、`SHA256SUMS`），artifact 留 14 天。演练不签节点端清单，用它装的节点端测不了在线升级（`signature_invalid`），要测升级得用正式 Release 的包。

## 测试

```bash
cd panel/frontend && npx vitest run   # 前端单测，几秒
```

Go 的检查、连库的测试见 verify skill；race 全量、冒烟栈与 Playwright 以 GitHub 为准。

## 坑

- 不要等 network idle：后台有 SSE 长连接，永远不空闲。等某个文字出现（`wait --text`）。
- 选择器只用角色与文字，项目约定不加 data-testid。
- 假后端状态在内存，vite 重启即复原；两个入口是两个进程，主题经 `node_modules/.cache/pandora-mock/appearance.json` 互通。
- 服务没起来：`amp orb service logs <名>`。多半是 `node_modules` 缺失（没有令牌）或端口被占。
- `pandora serve` 起来就退出：多半是配置校验没过（`PANDORA_DATABASE_URL`、`PANDORA_REDIS_URL`、三把密钥缺一个）或连不上 PG / Redis，看它打的第一条错误。
