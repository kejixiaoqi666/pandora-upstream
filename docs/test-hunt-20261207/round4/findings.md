# 004 Pandora 第四轮问题与验证清单

- **审计对象**: Pandora `v2026.12.15`（基于 003 终态 `821aa51d8` → 分支 `agy/004-frontend-soak`，`HEAD` `799fe147a`）
- **专用库 / 端口**: `postgres://postgres@127.0.0.1:55441/pandora_agy4?sslmode=disable`；本机压测端口 `21xxx`
- **日志证据目录**: `<证据目录>/logs/`
- **发现问题数**: **0** 个本分支新增缺陷（前端全量门禁新增失败为 `0`，5 轮 50 分钟 A/B 混合压测 `0` 错误、`0` 泄漏、`0` 连接池耗尽、`0` 超阈值回退）。

---

## Block 1：前端全量门禁验证结论

- 使用可复用隔离脚本 [frontend_gate.sh](file://<仓库根>/panel/tests/agy/frontend_gate.sh)（提交 `e84a85443`）在不改动仓库工作树与锁文件公开包版本的前提下，用本地 66 图标桩模块替代私有源 `@hugeicons-pro/core-stroke-rounded@4.3.4`，在 `HEAD` 与上游基线 `1293572d5` 上完整跑通五项门禁：
  - `npm run typecheck`（3 份 tsconfig）：基线 `0` 错误 / `HEAD` `0` 错误（新增失败 `0`）；
  - `npm run lint`（`eslint . && knip`）：基线 `0` 错误 / `HEAD` `0` 错误（新增失败 `0`）；
  - `npm test`（`vitest run`）：基线 `244` 文件 `3110/3110` 通过 / `HEAD` `244` 文件 `3111/3111` 通过（新增失败 `0`，含前三轮修改的 `core/api.test.ts` `67/67` 与 `security.test.ts` `30/30`）；
  - `npm run build`（`admin` / `customer` / `import` 三模式）：基线与 `HEAD` 均 3 模式全部通过（新增失败 `0`）；
  - `npm audit --omit=dev`：基线与 `HEAD` 均 `0` 漏洞。
- **上游基线环境观察（只记录、不修改上游文件）**：
  - 在 macOS 默认大小写不敏感 APFS 上直接运行时，上游 `1293572d5` 与 `HEAD` 均存在两对同目录仅大小写不同的文件：`panel/frontend/src/admin/screens/nodes/RuleGroups.tsx` vs `ruleGroups.ts`，以及 `panel/frontend/src/customer/screens/orders/Legacy.tsx` vs `legacy.ts`。由于无扩展名导入 `./RuleGroups` / `./Legacy` 优先查找 `.ts`，在大小写不敏感文件系统上会错误解析到小写 `.ts` 文件导致 `tsc`/`knip`/`vite build` 失败。该现象源自上游既定命名，非本分支引入；`frontend_gate.sh` 在 macOS 自动挂载临时 `Case-sensitive APFS` 稀疏镜像对齐 Linux CI 文件系统语义，两边均 0 错误通过。

---

## Block 2：本机 5 万用户长时间压测与 A/B 交替对照结论

- 使用纯 Go 标准库混合压测器 [soakload/main.go](file://<仓库根>/panel/tests/agy/soakload/main.go)（拆分 `main.go`/`telemetry.go`/`flows.go`）与 [run_soak_ab.sh](file://<仓库根>/panel/tests/agy/run_soak_ab.sh)（提交 `0825cdb15`、`799fe147a`），每轮前从同一 5 万用户模板库克隆干净 `pandora_agy4`，按 `base-r1` → `head-r1` → `base-r2` → `head-r2` → `base-r3` 交替跑完 5 轮 × 10 分钟（共 50 分钟、200,260 请求，详表见 [soak.md](file://<证据目录>/soak.md)）：
  - **错误与稳定性**：5 轮全部 `0` 请求错误（`0.00%`）、`0` 个 `serve` 5xx、`0` 个 `serve`/`worker` panic，`nodesim` 3 节点 15,120 用户每轮均稳定确认 `360` 次流量上报。
  - **泄漏核查**：无内存或协程泄漏（`HEAD` `serve` RSS 终值 `171.4 / 171.6 MB` 低于基线 `174.8–180.0 MB`，`head-r2` `serve-heap` 在途内存起→终 `-14.75 MB`；`serve` 协程 `74–76`、`worker` 协程 `29–32` 平稳不涨）。
  - **连接池核查**：无连接池耗尽（全程 `pg_active <= 1`，`pg_total` 稳态 `11–15`）。
  - **性能对照**：对称 5 轮时间中心对齐后，全局稳态 `p50` `HEAD 3.02ms` vs `BASE 3.04ms`（`-0.55%`），`p95` `HEAD 10.14ms` vs `BASE 9.51ms`（`+6.59%`，在 `10%` 阈值及基线自身轮间波动 `8.42–10.38ms` 内）；且 15 份 `serve` CPU pprof 显示 `HEAD` CPU 占用（均 `4.28s / 15s`）较基线（均 `5.36s / 15s`）**降低约 20.1%**。

---

## HEAD 最终全量门禁结果（`799fe147a`）

- 改动 `.go` 文件 `gofmt -l`: `0`
- `panel`:
  - `go vet ./...`: `0` 错误；`go run ./tools/depguardgen -check`: 通过
  - `go test -p 4 -count=1 -json ./...`（`logs/head-panel-test.log`）: 顶层 `4523 通过 / 0 失败 / 19 跳过`（含子测试 `6287 通过 / 0 失败 / 20 跳过`，`exit=0`）
  - `go test -race -p 4 -count=1 -json ./...`（`logs/head-panel-race.log`）: 顶层 `4523 通过 / 0 失败 / 19 跳过`（含子测试 `6287 通过 / 0 失败 / 20 跳过`，**0 数据竞争**，`exit=0`）
- `panel/frontend`（`frontend_gate.sh`，`HEAD` vs `1293572d5`）：
  - `typecheck`: `0` vs `0`；`lint`（含 `knip`）: `0` vs `0`；`vitest`: `3111/3111` vs `3110/3110`；`build`（3 模式）: 通过 vs 通过；`audit --omit=dev`: `0` 漏洞 vs `0` 漏洞；**新增失败 `0`**。
- `pdnd`: 本轮未修改 `pdnd/` 代码，未重跑 `pdnd` 测试。
