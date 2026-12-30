---
name: deps-upgrade
description: pandora 的依赖与工具链升级和漏洞扫描：govulncheck、升 Go 要同步的位置、升级后必跑的测试、新依赖审查、npm audit、fork 代码合上游、互通客户端版本。用户说「扫漏洞」「升 Go」「升依赖」「引入新库」「合上游」「dependabot PR」时使用。
---

# 依赖与工具链升级

本 skill 管「改哪些地方、额外跑哪些测试」；常规本地检查和推送后等哪个结论照 verify skill，CI 红了用 ci-triage 分流。

写到 pdnd 的部分（`pdnd/go.mod` 与依赖、第 6 节的 fork、第 9 节标 pdnd 的依赖）归节点端维护者，xiaobai 名下的线程照根 AGENTS.md「职责划分」不改 `pdnd/`：扫出 pdnd 的漏洞写进结尾说明；升 Go 只改面板这边，`nodeapi/go.mod` 的 go 指令不高过 `pdnd/go.mod`，否则 pdnd 不改自己的 go.mod 就构建不了。

背景：CI 有只报告、不挡合并的 govulncheck 扫描（`.github/workflows/go-vulncheck.yml`），改 Go 文件或 go.mod、go.sum 的 PR 与 `dev`、`main` 推送会触发，结论在 job summary 与 warning 注解里。dependabot 每周一开 Go 模块与 Actions、每周二开前端 npm 的升级 PR，只当提醒（第 8 节）；它不报被调用的漏洞，也有几个依赖它管不了（第 9 节）。CI 只告诉你有没有，不告诉你比升级前多了还是少了，所以升级前后都要本地扫（第 1 节），测试按第 3 节先跑基线、再比对：go 指令从 1.26.5 升到 1.26.9 那次，pdnd 的 `TestNaiveProbesServeFallback` 就因标准库行为变化变红。

## 1. 扫漏洞

```bash
bash .agents/skills/deps-upgrade/scripts/vulncheck.sh [输出目录]   # 缺省 /tmp/vulncheck-<提交>
```

- 要联网：拉 govulncheck、漏洞库和缺的工具链。
- 退出码：0 表示没有被调用的漏洞，3 表示有，1 表示扫描出错。
- 输出分两段，每条漏洞列出编号、模块版本、修复版本和第一条调用链：
  1. 三个模块各跑一次 `./...`。
  2. 发布物视图：`GOOS=linux` 下只扫 panel 的 `./cmd/...`（就是 `pandora` 一个二进制），以及 pdnd 的 `.` 与 `./cmd/pandora-h3-probe`。
  - `nodeapi` 经 replace 进了 panel 与 pdnd，跟着它们一起扫，不单独扫。
- 脚本替你避开了三个坑：
  - **工具链**：标准库漏洞按工具链版本报。脚本给每个模块设 `GOTOOLCHAIN=go<它的 go.mod 版本>`，结论才和 CI、发布物对得上（扫旧提交时会联网取那个版本的工具链）。
  - **tools 模块不 tidy**：`subscription-e2e/tools` 经 replace 跟随 pdnd，pdnd 的依赖一变它就不 tidy，`-mod=readonly` 下根本加载不了。脚本用 `-mod=mod` 扫，扫前备份 go.mod 和 go.sum，扫后还原。
  - **GOOS=linux 下的 `go run`**：在非 Linux 机器上会编出跑不了的 govulncheck，所以脚本先 `go install` 成文件再跑。

怎么读结果：

- **先看发布物视图**，它就是会上线的代码。
  - 第一段里调用链从 `tools/` 或测试辅助（xray-core 等互通参照客户端，见 `pdnd/AGENTS.md`）进来的，不上线。照样要升，但不算紧急。
  - 调用链经接口方法分派的是保守估计，要看完整调用链才能判断（脚本末尾打印了取法）。
- 「Found in: …@go1.x」是标准库漏洞，升 Go（第 2 节）；模块漏洞升那个模块（第 4 节）。
- **govulncheck 看不到 fork**：fork 进仓库的代码不是模块依赖，漏洞库对不上。下面这些上游出公告时，要人工去对应的 fork 目录里查有没有同样的代码：

  | 上游出公告的 | 要查的 fork 目录（都在 pdnd/） |
  |---|---|
  | crypto/tls（标准库） | `internal/reality`（XTLS/REALITY，本身基于 crypto/tls）。升 Go 不会顺带修到它 |
  | quic-go | `internal/realityquic` |
  | sing-shadowtls | `internal/nativewire/shadowtls` |
  | sing-anytls | `internal/nativewire/anytls` |
  | sing-quic | `internal/nativewire/hysteria2`、`internal/nativewire/tuic` |

  fork 的上游基点与合上游的约束见 `.agents/rules/pdnd-forks.md`，步骤见第 6 节。
- 基线看 CI 最近一次 go-vulncheck 的 job summary，或升级前先在旧提交上跑一遍本脚本，升级后对照新增还是旧账。

## 2. 升 Go 版本

要改的位置如下表。用这条命令复核，fork 目录里的上游注释不用管，`platform.sh` 的数字比较 grep 不到，要单独看：

```bash
git grep -nE 'go1\.2[0-9]|golang:1\.|Go 1\.2[0-9]|go 1\.2[0-9]' -- ':!pdnd/internal/reality*' ':!pdnd/internal/nativewire'
```

| 位置 | 补丁版（1.26.x） | 小版本（→1.27） |
|---|---|---|
| `panel/go.mod`、`pdnd/go.mod`、`nodeapi/go.mod` 的 `go` 指令 | 改 | 改 |
| `tests/subscription-e2e/tools/go.mod` 的 `go` 指令：不能低于 pdnd，在该目录 `go mod tidy` 会自动抬 | 改 | 改 |
| `panel/deploy/platform.sh` 的 `pandora_go_version_ok`（`-ge 26`） | 不用改 | 改，跟 go 指令的最低小版本一致 |
| `README.md`、`docs/architecture.md`、`.agents/rules/` 里写的「Go 1.26」（用上面的 grep 找行；说明某个补丁版起的行为，如「Go 1.26.9 起…」，是事实记录，不改） | 不用改 | 改 |
| `.agents/setup`：按 `panel/go.mod` 的 go 指令装 Go，没有写死版本。已有的 orb 重跑一次 `.agents/setup` 换上新版本 | 不用改 | 不用改 |
| **sing-box 的 go:linkname 前提**：sing-box v1.13.14 在 `transport/v2rayhttp/force_close.go:46` 用 `//go:linkname` 取 `golang.org/x/net/http2.(*Transport).connPool`，Go 1.27 下该符号不存在、链接失败。2026-10-14 起 pdnd 已不依赖 sing-box（兼容层删除，CI 查 `go list -deps -test ./...`），只剩 `subscription-e2e/tools` 受影响 | 不涉及 | pdnd 不再受限（升前用 `GOTOOLCHAIN=go1.27.x go test -run XXX ./...` 确认能链接，会联网取那个工具链）；subscription-e2e/tools 要换到不再依赖该符号的 sing-box 版本，或等 x/net 在 1.27 下可用 |
| `.github/workflows/*.yml`：setup-go 全部用 `go-version-file`，装 go 指令那个精确版本（go.mod 没有 `toolchain` 行），没有写死版本 | 不用改 | 不用改 |

## 3. 升级后重点跑的测试

**先跑基线**：在升级前的提交上，用旧工具链跑一遍下面这些测试，记下哪些本来就红。然后换上新版本再跑，两边对比。

orb 里装的是 go.mod 现在的版本。新旧两边都显式写工具链（orb 里没有的版本，go 会联网取）：

```bash
GOTOOLCHAIN=go<旧版本> go test ...    # 升级前的基线
GOTOOLCHAIN=go<新版本> go test ...    # 升级后
```

**对标准库敏感的地方**：Go 补丁版常改 net/http 的 CONNECT/HTTP2 处理、crypto/tls 的握手细节，下面这些代码最容易被波及：

| 地方 | 依赖的标准库或 x/net 行为 | 守卫 |
|---|---|---|
| naive 入站：`kernel/naive.go`（`http.Server.Protocols` 开 HTTP/1 与 h2） | net/http 的 CONNECT 与 HTTP/2。1.26.9 起 `httputil.ReverseProxy` 对 CONNECT 一律走 ErrorHandler，回落改由 `probeFallbackConnect` 转发（见 pdnd-kernel-accept 规则文件） | `kernel/probe_resistance_test.go` 的 `TestNaiveProbesServeFallback` |
| 防探测回落：`kernel/probe_fallback.go`（x/net 的 `http2.Server.ServeConn`，理由见代码注释；升 Go 1.27 时 ServeConn 改由 net/http 实现，到时重采 HTTP/2 指纹再看能不能换掉）、`probe_fallback_http.go`（`httputil.ReverseProxy`） | 回落站点的 HTTP/1.1、HTTP/2 响应形状 | 同一文件里的其余测试：Reality / TLS / Trojan 回落、`TestParseProbeFallback` |
| ShadowTLS 诱饵中继 | TLS 记录层与超时 | `internal/nativewire/shadowtls/service_test.go` |
| REALITY over QUIC / H3 | `internal/reality` 与 `internal/realityquic` 对标准库 crypto 的引用 | `kernel` 的 `TestNativeRealityH3RoundTrip`、`cmd/pandora-h3-probe` 的 `TestProcessProbeRoundTrip` |
| gRPC 与 XHTTP 服务端：`kernel/transport/httpstream/grpc.go`、`kernel/transport/xhttp/server.go`、`kernel/native_transport_server.go`（`inboundH2Protocols`：TLS 上 h2、明文与 REALITY 上 prior knowledge） | net/http 的 HTTP/2 与明文 HTTP/2 分派（非 `*tls.Conn` 且没有返回 `tls.ConnectionState` 的 `ConnectionState()` 方法才走明文 h2） | `-tags interop` 的 Xray XHTTP 测试 |
| 面板 SSE 推送：`panel/internal/pkg/realtime/sse.go` | net/http | panel 全量单测与 CI 的 PG 用例（panel-newstack 的 test job） |

**本地命令**（在 `pdnd/` 下；不要和 `npm ci` 并发；比基线时前面加 `GOTOOLCHAIN=go<版本>`）：

```bash
go test -count=1 ./kernel/ ./internal/reality/... ./internal/nativewire/... ./cmd/pandora-h3-probe/
go test -count=1 -tags interop -run 'TestExternalXray|TestAnyTLSNativeClientTCPAndUOTUDP$' ./kernel   # 约 3 秒；CI 的确切 -run 见 pandora-native.yml
```

面板一侧在 `panel/` 下 `make up` 后 `make test-pg`（见 verify「连库的测试」）。

**只在 CI 跑的**：
- runtime-acceptance（发布二进制在 Linux 上冷启动、SIGTERM 收尾）、ARM64 race、面板的 `-race` 全量与 e2e 只有 GitHub 跑，升 Go 或升 pdnd、panel 依赖都要等到 GitHub Actions 全绿。

**红了怎么判**：
- 用 ci-triage 分流。
- 只在新版本红、基线绿的，是升级引起的：修代码适配，或者说明理由后回退版本，不要放宽断言。
- 基线就红的，是旧账，在报告里写明，不归本次升级。

## 4. Go 依赖：升级、tidy、新依赖审查

**升级**：
- 在模块目录 `go get <模块>@<版本>`，然后 `go mod tidy`。看 `git diff go.mod`：会顺带抬哪些间接依赖（例如引入一个 DNS 服务商 SDK 时一起抬了 x/crypto、x/net、x/text）。
- pdnd 的依赖一变，再到 `tests/subscription-e2e/tools` 与 `pdnd/tests/perf/gate/tools` 各跑一次 `go mod tidy`。两个都经 replace 跟随 pdnd，不 tidy 的话 CI 用 `-mod=readonly` 直接失败（后者是 pandora-native.yml 的「Node perf gate tools」一步）；sing-box 只在 subscription-e2e/tools 自己的 go.mod 里（pdnd 不依赖 sing-box）。
- 升完重跑 `vulncheck.sh`，确认目标漏洞消失，也没有新增。

**tidy 检查**：
- CI 不查 tidy，三个模块各跑一次 `go mod tidy -diff`，没有输出才算 tidy。
- 10-09 前的教训：pdnd 一度把 xtls/reality、x/time 标成 indirect（实际是直接 import），go.sum 里还留着换版前的 sing-anytls v0.0.11。

**新依赖审查**：
- 只 import 用到的子包（例如一个库按服务商分子包时只引用到的几个，不引全量）。版本锁死。
- **它会不会自己读进程环境变量**：panel 的配置只经 `internal/pkg/config`（viper，`PANDORA_` 前缀）读环境变量，第三方库自己读的变量管不到。库会读的变量要登记在用它的模块里（启动时对已设置的变量打告警），并写进对应文档。
- 日志接到 zap：库自带的 `[WARN]`、`[INFO]` 一类前缀分别映射成 Warn、Info。HTTP 客户端能不能注入，决定了超时、代理和测试怎么做。
- 许可证：AGPL 不能链进发布物（juicity 的上游实现是 AGPL，NativeCore 的 juicity 是自研的）；GPL 的 fork 要保留 LICENSE。
- pdnd 只有 NativeCore：新依赖不能把 sing-box 拉进 `go list -deps -test ./...`（含测试）。CI 的「Default dependency boundary」步骤与 `release/build.sh` 会拦，推送前先自查。
- 引入后跑一遍 `vulncheck.sh`，结果写进交付说明。

## 5. npm 依赖

- 约束见 `panel/frontend/AGENTS.md`：
  - 运行时依赖只有 6 个（react、react-dom、@tanstack/react-query、zod 与两个 Hugeicons 图标包；Pro 包走私有源，令牌是项目 secret `HUGEICONS_NPM_TOKEN`）；
  - `package.json` 精确锁版本，不写 `^` 或 `~`；
  - 只用 `npm ci` 装；
  - typescript 停在 6.0.x。
- 扫描在 `panel/frontend/` 下：
  - 先跑 `npm audit --omit=dev`，它只看进页面的运行时依赖，这一项必须为 0；
  - 再跑 `npm audit`：开发依赖只在构建机、CI 上运行，按严重度排期。10-09 的结果：运行时 0；开发依赖 1 个 high（source-map-js，经构建链进来）。
- 升级：`npm install <包>@<版本> --save-exact` 改 package.json 与 lock，再 `npm ci` 确认 lock 能复现，lint、typecheck、test 照 verify，推送后等 CI（双入口构建、冒烟、Playwright）。
- 新旧对比（和第 3 节一样先跑基线）：升级前后各跑一次 `make frontend-check` 和两条 `npm audit`，新版不许多出红项或漏洞。升的是管界面样子的包（tailwindcss、@tailwindcss/vite、@base-ui/react、motion、tw-animate-css、Hugeicons 两个包）时，再用冻结时钟（`PANDORA_MOCK_NOW`）在升级前后各截一套 `ui-shots.sh`，`ui-diff.sh` 比出有差的页面逐张看（run-pandora skill）；有差就算要适配。
- 升 `@playwright/test` 时，CI 浏览器缓存的键会跟着变，第一次会慢。
- `npm ci` 不要和 `go build`、`go test` 并发（见根 AGENTS.md「开发环境」）。

## 6. fork 合上游

pdnd 里共有 6 处 fork。上游基点、导入时的差异和本仓库在基点之上的改动，全在 `.agents/rules/pdnd-forks.md`（6 处都在它的 globs 里），不在这里重复。

步骤：

1. **取基点**：读 `.agents/rules/pdnd-forks.md` 的「上游基点」表与「导入之后本仓库在基点之上的改动」，合的是上游「基点..目标」的 diff，这些改动要保住。
2. **合**：把上游「基点..目标」的 diff 打进 fork 目录，保持上游的文件划分（这两个目录整目录豁免 800 行规则）。
   - realityquic 只改 import 路径和 `go:generate` 的包路径，网页链接仍指向 quic-go（见目录内 README）。
   - 许可证文件原样保留。
3. **同步对照模块**：go.mod 里对应的上游模块一起升，否则对照测试比的还是旧上游。比如合 REALITY 就一起升 `github.com/xtls/reality`。
4. **测**：
   - `TestNativeRealityH3RoundTrip`、`TestProcessProbeRoundTrip`；
   - `kernel/probe_resistance_test.go`、shadowtls 的 `service_test.go`；
   - `-tags interop` 的 AnyTLS 与 Xray 组；
   - 改到 hysteria2 / tuic 的，还要跑 `internal/nativewire/...`，并在 Linux 上（orb 即可）复测 UDP。
5. **更新规则表**：把 `.agents/rules/pdnd-forks.md` 的基点改成目标 commit，提交说明也写上基点和目标 commit。

## 7. interop 与真机客户端的版本和 SHA

| 客户端 | 版本在哪 | 谁在用 | 升级时同步 |
|---|---|---|---|
| Xray（作 Go 模块） | `pdnd/go.mod` 的 `xtls/xray-core` | CI interop（`pandora-native.yml` 的 `-run` 正则）、gun 互通测试 `TestNativeGRPCInteropWithXrayGunClient` | 新加的 Xray interop 测试要补进 `-run`（`.agents/rules/pdnd-kernel.md`） |
| sing-anytls 客户端 | `pdnd/go.mod` | CI 的 AnyTLS interop | yaml 注释里写着版本，要一起改 |
| sing-box（作 Go 模块） | 只在 `tests/subscription-e2e/tools/go.mod`（pdnd 不依赖 sing-box） | subscription-e2e | tools 模块跑 tidy |
| mihomo 外部二进制 | CI `pandora-native.yml` 的「External Mihomo interoperability」一步与 `subscription-e2e.yml` 的「Download official mihomo」一步、外部探测站的 `tools/watch/build.sh`：`MIHOMO_VERSION` 与下载包的 `MIHOMO_GZ_SHA256` 成对写在 step 的 env 与脚本头里 | CI | 三处一起改 |
| sing-box、Juicity、Naive 外部二进制 | 不入库，跑测试时经 `*_BIN` + `*_SHA256` 环境变量传入（`interop_external` 标签） | 手动门禁（CI 不跑） | SHA 用 GitHub release 页公布的值，不用自己下载后算出来的；`pdnd/release/README.md` 里的 mihomo 实测记录是历史结论，换版本后要重测 |

给客户的 App 安装包地址在 `panel/frontend/src/customer/screens/common/apps.ts` 的 `APPS`（订阅导入页、「添加到 App」、帮助中心的 App 教程都读这一张表），带版本号的几个（Clash Meta for Android、Clash Mi、Clash Verge、v2rayNG、sing-box、FlClash）写死，处理每周的 dependabot PR 时顺手换成各仓库最新的正式版：文件名会跟着版本变，换完逐条请求确认拿得到文件（`curl -sL -r 0-15 -o /dev/null -w '%{http_code}'` 回 206）。

**FlClash 例外：停在 0.9.5，不跟最新版**：0.9.6 起换了新内核，社区反馈不稳。dependabot 或例行升级都不动它；xiaobai 点名要换时，仓库在 `concord-net/FlClash`（从 `chen08209/FlClash` 改名过去），核对它发布页的 `SHA256SUMS`。

## 8. dependabot PR

- 配置是默认分支 `main` 上的 `.github/dependabot.yml`：改它要等随 `dev` 合进 `main` 才生效。PR 指向 `dev`（`target-branch`）。
- 只动 `pdnd/` 的 PR（dependabot.yml 里 `/pdnd` 那一条开的）不接、不重做、不关，在 PR 的线程里回一句「pdnd 的依赖归节点端维护者」就停下（根 AGENTS.md「职责划分」）。下面几条只管别的 PR。
- PR 只当「哪个模块升到哪个版本」的通知，不在 GitHub 上合：Go 照第 4 节在工作分支上重做、第 3 节跑测试，npm 照第 5 节重做和对比，开自己的 PR、PR 上 CI 绿后合进 `dev`，再 `gh pr close <号> --comment "已在 <sha> 搬进 dev"`。提交说明带上 PR 号，如「pdnd：go.uber.org/mock v0.5.2 → v0.6.0（dependabot #28）」。
- 处理每周这批 PR 时，顺手按第 9 节看一眼 dependabot 管不了的那几个。

## 9. 需要人工跟进的依赖

dependabot 不管下面五个：登记处是 `.github/dependabot.yml` 两个 gomod 条目的 `ignore`，增减一项时那里和这张表一起改。它们仍是模块依赖，`vulncheck.sh` 扫得到；有没有新版本用 `go list -m -u <模块>` 看。

| 依赖 | 模块 | dependabot 为什么不管 | 怎么跟进 |
|---|---|---|---|
| `github.com/sagernet/quic-go` | pdnd | 最高到 `v0.59.0-sing-box-mod.5`（这条线上游的最后一个 tag），不进 `v0.61.0` 线：那条线发包绕过 Salamander 混淆（见下面「坑」） | 上游给出发送钩子或出漏洞时再越过 mod.5，和 sing-quic 一起；做法见 `.agents/rules/pdnd-forks.md` 的 hysteria2 / tuic 一条 |
| `github.com/apernet/quic-go` | pdnd | 钉在上游分支的提交上（伪版本）；上游仓库改名 HyNetworks/quic-go，按旧路径解析报 `go_module_path_mismatch` | 和 `internal/realityquic` 这份 fork 一起人工合：步骤见第 6 节，基点见 `.agents/rules/pdnd-forks.md` |
| `github.com/sagernet/sing-quic` | pdnd | 停在 v0.6.1：新版删了 `internal/nativewire/tuic` 用的 `congestion_bbr1`、`congestion_bbr2`，单独升解析不了 | 和 sing 的升级（PR #19）一起改代码；`internal/nativewire/hysteria2`、`tuic` 两份 fork 的基点同步改（`.agents/rules/pdnd-forks.md`） |
| `github.com/hibiken/asynq/x` | panel | asynq 仓库里的独立子模块（伪版本），dependabot 把它当主模块的子包解析 | 升 asynq 主模块时一起升到对应提交 |
| `github.com/lionsoul2014/ip2region/binding/golang` | panel | ip2region 仓库里的子目录模块（伪版本），按主仓库的 v3 标签解析失败 | 人工看上游。读取库与数据文件配套：升伪版本时，`panel/deploy/build-release.sh` 的 `GEOIP_V4_URL_DEFAULT`（URL 里的提交号要与伪版本同一提交）和 `GEOIP_V4_SHA256_DEFAULT` 一起改；用在 `panel/internal/pkg/geoip` |

这两条 quic-go 线上没修的公告（govulncheck 报不出：漏洞库只登记 `github.com/quic-go/quic-go`）：

- GHSA-vvgj-x9jq-8cj9（HTTP/3 trailer 解码不限解码后大小，上游 v0.59.1 修，438abf0e4673）：11-30 先在使用方挡住（XHTTP H3 的 `rejectH3RequestTrailers`、hy2 MASQUE 的 `masqueTrailerGuard`），`internal/realityquic` 摘了上游修复。使用方的这两层只管解出来的 trailer 占多久，管不了解码那一下的峰值（独立审查实测，认证前 16 条流）：
  - `github.com/apernet/quic-go`（普通 TLS 的 XHTTP H3）：`v0.59.0-mod-rename` 分支没有修复；`server_max_header_bytes` 缺省 8KB 时峰值小，调到 1MB 时 HeapInuse 峰值涨约 1.7GB。`v0.60.0-mod-rename` 到 `v0.65.0-mod-rename` 各分支都带解码后上限（`git ls-remote` 核过），**DU3 先做这一项**：升上去就补上，之后复核 `rejectH3RequestTrailers` 还要不要留。在那之前不收紧 `server_max_header_bytes` 的可配范围。
  - `github.com/sagernet/quic-go`（hy2 MASQUE，HY3 的 masque / auto 模式）：v0.59 线到 mod.5 为止没有带修复的版本，`v0.61.0` 以后的线又被 Salamander 发送路径卡住（见下面「坑」），DU3 补不上。MaxHeaderBytes 缺省 1MB，峰值涨约 1.9GB。现在接受（HY3 是实验协议、后台缺省隐藏、线上没启用、要有效口令）；**HY3 放开之前必须先补上**：fork 一份 http3 摘 438abf0e4673，或等 sagernet 出带修复的版本。细节见 `.agents/rules/pdnd-forks.md` 的 hysteria2 一条。
  - guard 依赖 http3 的两处内部行为（`WithContext` 在第一次读请求体之前；trailer 在 Read 里同步解码、那次 Read 返回 `(0, nil)`），升任何一条 quic-go 线都要复核，见 `.agents/rules/pdnd-kernel-protocols.md` 的 XHTTP 一条。

## 坑

- `GOFLAGS=-mod=mod` 跑 tools 模块会改写它的 go.mod 和 go.sum。扫描时用脚本（会还原），要改就正式 `go mod tidy` 并提交。
- 升级的提交只放版本改动和必要的适配。顺手修的旧账（如 tidy）单独提交，验收时才能把升级引起的红和旧账分开。
- **pdnd 的 `github.com/sagernet/quic-go` 最高到 `v0.59.0-sing-box-mod.5`、`sing-quic` 停在 v0.6.1，不要顺手再往上升**（用户 10-21 定「先不升，只摘修复」，11-30 定可以到 mod.5）：mod.5 相对 mod.4 只在 `config.go`、`connection.go`、`interface.go` 加了 `OmitMaxDatagramFrameSize`、`AssumePeerMaxDatagramFrameSize` 两个配置项（hysteria2 fork 的 `service.go` 用到后者），不碰发包路径；`v0.59.0` 这条线上游只有 mod.1 到 mod.5。再往上是 `v0.61.0-sing-box-mod.*` 线（sing-quic 0.7.0 要 `v0.61.0-sing-box-mod.6`；`sys_conn.go` 按 `syscall.Conn` 取 fd 的代码从 `v0.61.0-sing-box-mod.2` 起就有），越过 mod.5 之前先解决发送路径：那条线只要 conn 实现 `syscall.Conn` 就直接对 fd 收发，Linux 上的 `batchSalamanderConn` 正好实现了 `SyscallConn()`（给读侧批量用），发包会绕过 Salamander 混淆、以明文 QUIC 上线，开混淆的 hy2 入站整个不通。darwin 走逐包实现，在 Mac 上测不出来；守卫是只在 Linux 上跑的 `kernel/hysteria2_obfs_test.go` 的 `TestHysteria2SalamanderBulkTCPAndUDP`。上游给出发送钩子或出漏洞时再升，做法与已摘的修复见 `.agents/rules/pdnd-forks.md`（hysteria2 / tuic 那条）。
