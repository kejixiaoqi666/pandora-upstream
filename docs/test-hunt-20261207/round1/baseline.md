# Section A 门禁对照表（基线 → 终态 HEAD）

- **测试分支**: `agy/001-test-hunt`（基线 `1293572d5` → 终态 `9840bf799`）
- **环境**: macOS `darwin/arm64`（Apple M3 Max），Go `1.26.11`，本机 PostgreSQL 18（`127.0.0.1:55441/pandora_agy`）
- **日志目录**: `<reports>/logs/`

---

## 1. Go 测试与静态检查对照

注：`go test -v ./...` 日志中同时给出**顶层测试函数计数**（`^--- PASS/FAIL/SKIP`）与**含子测试总计数**（`--- PASS/FAIL/SKIP`），方便两种口径核对。

| 检查项 | 基线（`1293572d5`） | 终态 HEAD（`9840bf799`） | 变化 / 备注 |
| --- | --- | --- | --- |
| `panel` `go vet ./...` | 0 错误（`baseline-panel-vet.log`） | 0 错误（`final-panel-vet.log`） | 保持 clean |
| `pdnd` `go vet ./...` | 0 错误（`baseline-pdnd-vet.log`） | 0 错误（`final-pdnd-vet.log`） | 保持 clean（`b01ddec37` 后 `pdnd/` 无源码改动） |
| `panel` `depguardgen -check` | — | exit 0 | 跨模块边界校验通过 |
| `panel` `go test -p 4 -count=1 ./...`（`pandora_agy`） | 顶层 `4489 / 0 / 18`<br>含子测试 `6183 / 0 / 19`（`baseline-panel-test.log`） | 顶层 **`4501 / 0 / 19`**<br>含子测试 **`6222 / 0 / 20`**（`final-panel-test.log`） | 新增 12 个顶层合规/安全/回归/等价测试全过；SKIP+1 为未设 `PANDORA_PERF_DATABASE_URL` 时自动跳过的 `TestScalePerfHotspots` |
| `panel` `go test -race -p 4 -count=1 ./...`（`pandora_agy`） | 顶层 `4489 / 0 / 18`<br>含子测试 `6183 / 0 / 19`，`0 race`（`baseline-panel-race.log`） | 顶层 **`4501 / 0 / 19`**<br>含子测试 **`6222 / 0 / 20`**，`0 race`（`final-panel-race.log`） | 本轮 `HEAD=9840bf799` 终态 `-race` 全绿（注：前轮及未改动基线 `v2026.12.15` 上 `order/service` 的 `TestServerDeleteRetryExhaustedConflictPG` 均曾出现 PG 死锁牺牲方时序失败，属上游既有并发测试波动） |
| `pdnd` `go test -p 4 -count=1 ./...` | 顶层 `1865 / 20 / 19`、`PKG_FAIL=4`、`PANIC=1`<br>含子测试 `3053 / 25 / 19`（`baseline-pdnd-test.log`） | 顶层 **`1903 / 16 / 19`**、`PKG_FAIL=3`、`PANIC=0`<br>含子测试 **`3113 / 19 / 19`**（`final-pdnd-test.log`） | 修复 `certs` HTTP-01 macOS panic（`2d0b9411f`），新增 TLS 1.3 pin resumption 测试（`888bf6c20`）；FAIL 由 20 降至 16，`PANIC` 清零 |
| `pdnd` `go test -race -p 2 -count=1`（排除 `./kernel`） | 顶层 `1044 / 3 / 12`、`PKG_FAIL=3`、`PANIC=1`、`0 race`（`baseline-pdnd-race-rest.log`） | 顶层 **`1035 / 3 / 12`**、`PKG_FAIL=2`、`PANIC=0`、`0 race`（`final-pdnd-race-rest.log`） | `certs` 包进入 `ok` 集合（`PKG_FAIL` 3 → 2），0 data race |

---

## 2. Skip 与 Platform-Only Fail 明细（绝不隐瞒环境限制）

### A. `panel` SKIP（终态 19 项顶层 / 20 项含子测试）
全部均为可选外部依赖/Linux 特有测试条件未配置，**无一项因缺少 PostgreSQL 跳过**：
- macOS 默认 `/bin/bash` 为 3.2（`需要 bash 4+`）：`pdnd_install_*_test.go` 共 9 项
- 可选本地数据/环境变量未设：`IPINTEL_REAL_FILE`（3 项）、`GEOIP_REAL_CITY_DB`（1 项）、`IPLIST_REAL_DIR`（1 项）、`PANDORA_TEST_REDIS_URL`（1 项，`TestHubRealRedis`）、`PANDORA_HOME_PREVIEW_IN`（1 项）、`PANDORA_PERF_DATABASE_URL`（1 项，`TestScalePerfHotspots` 在普通回归门禁中跳过，已在 Section D 专库 `pandora_agy_perf` 单独实跑验证）
- 竞态取消窗口子测试（1 项，`TestRealDriverCancelDuringWrite/写阻塞时被取消`）

### B. `pdnd` 终态仍 FAIL 的 16 项（全属 macOS 宿主环境与 Linux 生产差）
1. **macOS `lo0` 默认未绑定 `127.0.0.2` / `127.0.0.3` 别名（15 项）**：
   - `TestDialNotSelfRejectsLoopbackOrSameIP`、`TestGuardedUDPDropsEmptyIPDestination`、`TestDirectSendThroughBindsSource`（这 3 项亦构成了 `-race` 集合中的全部 3 个失败）
   - `TestFlessPreauthSlotsEvictOldestPerSource`、`TestFlessPreauthGlobalNeedsSixteenSources`、`TestFlessRelayEntryKeepsAdmittedSessionUnderFlood`、`TestFlessOwnerRelayHandshakeSlotsPerSource`、`TestHY3TCPFallbackPerSourceCap`、`TestNativeMieruListensOnListenIP`、`TestNativeSOCKS5UDPAssociateBindsListenIP`、`TestUDPAddrCacheBoundToRouted`、`TestUDPFirstDomainRoutesOnce`、`TestRuntimeProxySendThroughBindsUpstream`、`TestRuntimeProxySendThroughBindsUDPUpstream`、`TestSniffedUDPSendsToSniffedRouteAddrs`
2. **macOS `net.inet.udp.maxdgram = 9216` 限制大 UDP 报文发送（1 项）**：
   - `TestServeUOTFrames`

基线中另有 4 项 `-p 4` 并发调度负载抖动用例（`TestNodeBandwidthPacketConnNeverBlocks`、`TestNodeBandwidthSSUDPUnderTCPLoad`、`TestSS2022MultiUserTCPInterop`、`TestSS2022UDPGarbageFloodKeepsEstablishedSessions`）在终态并行运行中也均通过。

---

## 3. 前端基线（`panel/frontend`）

- 日志：`logs/baseline-fe-npm-ci.log`（受阻）、`logs/fe-api-test.log`（工作区外临时无 `@hugeicons-pro` 副本单测）
- 工作区内全量门禁：**受阻未完成**：`npm ci` 返回 `E401 Unauthorized - GET https://npm.collectui.pro/@hugeicons-pro/core-stroke-rounded/-/core-stroke-rounded-4.3.4.tgz`。因本机无 `HUGEICONS_NPM_TOKEN`，前端全量 `npm test`、`npm run lint`、`npm run typecheck`、`npm run build`、`npm audit --omit=dev` 及真实打包产物体积/Lighthouse 均未在工作区内执行，已如实记入任务卡「没做到的」。
- `src/core/api.test.ts` 局部验证：将源码复制到工作区外临时目录并移除 `@hugeicons-pro/core-stroke-rounded` 依赖后，运行 `npx vitest run src/core/api.test.ts` **67/67 通过**（含新增 409 refresh 保持令牌抛 `conflict` 用例，`logs/fe-api-test.log`）。
