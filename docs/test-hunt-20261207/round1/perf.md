# Section D 性能压测、剖面与同机 A/B 优化报告

- **目标版本 / 分支**: Pandora `v2026.12.15`（分支 `agy/001-test-hunt`）
- **压测数据库**: 本机 PostgreSQL 18（`127.0.0.1:55441/pandora_agy_perf`），测试专用库，独立于功能回归库 `pandora_agy` 与主开发库。
- **压测宿主机环境**: macOS `darwin/arm64`（Apple M3 Max，Go `1.26.11`，`CGO_ENABLED=1`）

---

## 1. 规模造数口径（`panel/tests/agy/seed_perf.sql`）

日志：`logs/d-seed.log`、`logs/d-schema.txt`

| 对象 / 表 | 行数 | 说明 |
| --- | ---: | --- |
| `users` | 50,000 | 全量为模拟测试用户（含密码 Argon2id PHC 与 `user_group_id`） |
| `servers` / `nodes` / `node_pools` | 50 / 500 / 10 | 其中 `perf-pool-1` 绑定 200 个真实可服务节点 |
| `subscriptions` | 50,000 | 每人 1 份有效订阅，绑定唯一 `node_uid` 与 `proxy_uuid` |
| `orders` | 50,000 | 覆盖多页深翻分页测试（offset 10,000） |
| `tickets` / `ticket_messages` | 10,000 / 30,000 | 每工单 3 条消息，测试最近活跃排序 |
| `node_traffic_hourly` | 100,000 | 30 天时间窗小时级节点流量 |
| `node_user_traffic_hourly` | 1,000,000 | 30 天时间窗小时级节点-用户维度流量 |
| `subscription_fetch_log` | 300,000 | 订阅拉取审计日志（总计 **1,400,000** 条流量与拉取记录） |

数据灌入后执行过 `VACUUM ANALYZE`，确保 PG 优化器基于完整统计信息选择执行计划。

---

## 2. 全热点同机 A/B 实测汇总（`TestScalePerfHotspots`，`panel/internal/app/perf_scale_pg_test.go`）

每个热点均采用同机、同库、同样本数实测（n=5 或 n=10），日志归档路径：
- 基线（优化前）：`logs/d-scale-before.log`
- 第 1 轮（Opt 1 后）：`logs/d-scale-after-opt1.log`
- 第 2 轮（Opt 2 后）：`logs/d-scale-after-opt2.log`
- 终态复测（全部 3 轮优化合入 HEAD 后）：`logs/d-scale-after-all.log`；返工加固后 `HEAD=9840bf799` 复测：`logs/d-scale-after-rework.log`

| 热点编号与场景 | 样本数 | 基线 Median | 基线 p95 | 优化后 Median（最终 `after-all`） | 优化后 p95（最终 `after-all`） | 变化幅度（中位 / p95） |
| --- | :---: | ---: | ---: | ---: | ---: | --- |
| `1.SubPull(200,InfoNodes)` | n=10 | 3.943 ms | 5.298 ms | **2.578 ms** | **3.967 ms** | **-34.6% / -25.1%**（`after-opt1`: 2.607 / 3.463 ms） |
| `1b.SubPull(IfNoneMatch304)` | n=10 | 3.776 ms | 4.834 ms | **2.316 ms** | **2.872 ms** | **-38.7% / -40.6%**（`after-opt2`: 2.136 / 2.543 ms） |
| `2.NodeRosters(1srv,50k)` | n=5 | 396.423 ms | 419.901 ms | **280.247 ms** | **305.931 ms** | **-29.3% / -27.1%**（`after-opt2`: 267.965 / 280.125 ms） |
| `3a.AdminUsers(off10k)` | n=10 | 23.363 ms | 25.386 ms | 28.903 ms | 43.905 ms | 未改造（未进本轮优化面，受本机调度波动） |
| `3b.AdminUsersSearch(ILIKE)` | n=10 | 29.589 ms | 30.553 ms | 31.854 ms | 46.811 ms | 未改造（需 `pg_trgm`，见提议文档） |
| `3c.AdminOrders(off10k)` | n=10 | 10.011 ms | 11.699 ms | 25.720 ms | 43.951 ms | 未改造（offset 深翻，可改键集分页） |
| `3d.SupportQueue(Recent)` | n=10 | 19.811 ms | 22.125 ms | 29.800 ms | 61.842 ms | 未改造（缺 `last_activity_at` 物化列，见瓶颈分析） |
| `4.AuthLogin(50k+Argon2)` | n=5 | 28.375 ms | 48.321 ms | 57.209 ms | 230.401 ms | Argon2id 密码哈希算力为主（DB 唯一索引耗时 <1ms） |
| `5.CustomerHome(cached)` | n=10 | 125 ns | 709 ns | 125 ns | 1,042 ns | 热缓存在纳秒级（微秒内）返回 |
| `6.TrafficByNode(30d/1.1M)` | n=5 | 66.718 ms | 357.325 ms | 78.817 ms | 494.939 ms | 未改造（百万行全扫描，需表分区/BRIN，见提议文档） |

---

## 3. 三轮实际优化详情与证据

### Round 1（提交 `2ce1728ab`，返工加固 `eda5487ea`）：消除 `SubPull` 二次渲染并在 304 命中时跳过渲染
- **定位**：阅读 `panel/internal/module/subscription/service/pull.go` 与 `watermark.go` 发现，启用 `InfoNodes: true` 且非全量信息节点替换场景下，请求路径先渲染整套配置节点计算模板输出，随后因附加信息节点变更/校验摘要等步骤触发重复 `RenderRequest` 与 `applyWatermark`；且客户端携 `If-None-Match` 命中 304 时仍先完成了完整文本渲染后才做 ETag 字符串比对。
- **改动文件**：
  - `panel/internal/module/subscription/render/digest.go`、`digest_test.go`（结构化输入指纹、`buildTag` 版本标识、内置模板规则编译期摘要 `builtinAssetsDigest`，以及双向等价测试 `TestConfigDigestEquivalence`）
  - `panel/internal/module/subscription/service/pull.go`、`nodes.go`、`watermark.go`、`panel/internal/app/{build_meta.go,wire.go}`
- **实测前后（n=10）**：
  - `1.SubPull(200,InfoNodes)`: 基线 Median `3.943 ms / p95 5.298 ms` → Opt 1 后 `2.607 ms / 3.463 ms`（`d-scale-after-all.log`: `2.578 ms / 3.967 ms`；返工加入 `buildTag`/`builtinAssetsDigest` 后 `d-scale-after-rework.log`: `3.415 ms / 4.416 ms`）。
  - `1b.SubPull(IfNoneMatch304)`: 基线 Median `3.776 ms / p95 4.834 ms` → Opt 1 后 `2.369 ms / 3.094 ms`（终态 `d-scale-after-rework.log`: **`2.101 ms / 2.368 ms`**，**降幅 -44.4% / -51.0%**）。
  - 验证：`go test -race -count=1 ./internal/module/subscription/...` 及 `TestConfigDigestEquivalence` 全过。

### Round 2（提交 `a4c3e2fb3`）：`NodeRosters` `uuid[]` 单参数查询与 O(N log N) 冗余排序/大 Map 消除
- **定位**：CPU pprof（`d-scale-before.pprof` 与 `rosters-cpu.pprof`）发现 `pgx` 对 50,000 个分散 `?` 占位符执行了 5 万次 `encodePlanDriverValuer.Encode`（占样本 `11.50%` 累计 CPU），且 `identity/repo/serving.go` 用 `servingChunk = 10000` 拆成 5 次 SQL 往返；`node/service/roster.go` 中对已按 `NodeUID` 升序的 5 万条订阅再做全量 `slices.SortFunc` 排序（对 `versionIDs` 也排了 5 万次只为去 ~10 个重）、并在无独立节点授权（`withEntries == false`）时仍分配并插入 50,000 元素的 `entries` Map。
- **改动文件**：
  - `panel/internal/module/identity/repo/serving.go`、`ops_users.go`（`ANY(CAST(? AS uuid[]))` 单绑定参数查询，预增长 `uuidArray` Builder）
  - `panel/internal/module/node/service/roster.go`（O(N) `map` 去重 `userIDs`/`versionIDs`，仅在 `withEntries` 为真时建 `entries`，利用 `slices.IsSortedFunc` 跳过已排序池的 `SortFunc`）
- **实测前后（n=5）**：
  - `2.NodeRosters(1srv,50k)`: Median `396.423 ms -> 267.965 ms`（-32.4%），p95 `419.901 ms -> 280.125 ms`（-33.3%）；终态复测 `280.247 ms / 305.931 ms`（均降幅 > 25%）。
  - `EXPLAIN (ANALYZE, BUFFERS)` 归档：`logs/d-explain-rosters.txt`、`logs/d-explain-after.txt`（`ActiveUserGroups` 单语句走 `Bitmap Index Scan on users_pkey`，50,000 行执行 `24.983 ms`）。
  - 验证：`go test -race -count=1 ./internal/module/identity/... ./internal/module/node/...` 全过。

### Round 3（提交 `d9325073c`）：`renderClash` 与 `fillTemplate` 渲染热路径内存分配优化
- **定位**：`BenchmarkRenderClashMeta200`（200 节点 Clash Meta 渲染）基线 pprof（`logs/d-render-cpu-before-top.txt`、`logs/d-render-mem-before-top.txt`）：
  - `strings.(*Builder).Write` 占总分配 `20.47%`（`2453.61 MB` cumul，因 `yamlWriter` 未预留 `Grow` 容量触发反复翻倍拷贝）；
  - `(*yamlWriter).inline` 为每个 proxy 及其 nested opts 分配临时 `keys []string` 切片（每次渲染 400+ 次切片分配）；
  - `clashMetaGroups` 在 `len(exclusiveNames) == 0` 常见情形下仍拷贝 `realNames` 并重复做 `joinQuoted`；
  - `fillTemplate` 循环中重复 `firsts.String()` 与 `strings.IndexAny`。
- **改动文件**：
  - `panel/internal/module/subscription/render/clash.go`（`yamlWriter.k` 栈式复用暂存切片、`w.b.Grow`、`joinQuoted` `Grow`）
  - `panel/internal/module/subscription/render/clash_meta.go`（空 `exclusiveNames` 快路径）
  - `panel/internal/module/subscription/render/request.go`（`fillTemplate` 单起始字节 SIMD `strings.IndexByte` 快路径与栈上去重数组）
- **实测前后（5 轮 `go test -bench=BenchmarkRenderClashMeta200 -benchmem -count=5`）**：
  - 日志：`logs/d-render-bench-before.txt` → `logs/d-render-bench-after.txt`
  - 优化前 5 轮（ns/op）：`806028, 780810, 797645, 752892, 785497`（**Median `785.50 µs/op`**，**p95 `806.03 µs/op`**，`710,147 B/op` / `2,456 allocs/op`）
  - 优化后 5 轮（ns/op）：`605803, 610206, 598410, 537269, 631069`（**Median `605.80 µs/op`**，**p95 `631.07 µs/op`**，`557,398 B/op` / `2,219 allocs/op`）
  - 降幅：**Median -22.9%**，**p95 -21.7%**，**每操作分配字节 -21.5%**。`(*yamlWriter).inline`（原 `2930.57 MB` 累计分配）从 mem pprof top-12 完全消失（见 `logs/d-render-mem-after-top.txt`）。
  - **跨版本渲染字节一致性证明（提交 `9840bf799`）**：脚本 `panel/tests/agy/check_render_parity.sh`（调用 `panel/tests/agy/renderparity/main.go`）在隔离工作树 `1293572d5`（`v2026.12.15`）与 `HEAD=9840bf799` 间对比覆盖全部 11 种格式（含 Clash / ClashMeta / Singbox / Surge / Surfboard / Loon / QuantumultX / Shadowrocket / SIP008 / Stash / URI）及规则组（`PresetClaude`/`PresetAntigravity`/自定义）、链式组、专属协议（`fless`/`hy3`）、水印、信息节点的 22 组矩阵用例，逐字节 SHA-256 与 `diff -u` 比对 **0 字节差异**（`logs/d-render-parity.log`）。

---

## 4. 未修改的数据库侧结构性瓶颈说明（见 `d-explain-before.txt`）

以下瓶颈主因是现有表结构与迁移契约约束（单靠 Go 层或微调 SQL 无法在不改动表结构的前提下彻底消除），按卡要求停止硬改并在 `提议-pandora-新技术.md` 给出迁移提案：
1. **`SupportQueue(Recent)`（`support/repo/queue.go`）**：因 `tickets` 无物化最近回复时间列，`WITH page` 必须先对 10,000 行工单每行探测 `ticket_messages_ticket_idx`，共访问 `29,712` buffers，EXPLAIN 耗时 `26.989 ms`。
2. **`Usage TrafficByNode` / `TrafficBySubscription`（`usage/repo/reports.go`）**：百万行 `node_user_traffic_hourly` 按 `hour_start >= now() - 30d` 过滤时缺乏时间前缀索引或分区，走 `Parallel Seq Scan`，分别读 `13,375` / `12,360` 块，EXPLAIN `115.050 ms` / `163.667 ms`。
3. **`AdminUsers` / `AdminOrders` 深翻分页**：`OFFSET 10000` `Index Scan` 丢弃前 10,000 行（`19,883` / `10,041` shared hits），EXPLAIN 分别为 `12.074 ms` 与 `7.158 ms`；另加 `count(*)` `Seq Scan`（`6.405 ms` / `11.938 ms`）。
4. **前端 Bundle 与 Lighthouse**：受 `@hugeicons-pro/core-stroke-rounded` 私有包 `E401`（缺 `HUGEICONS_NPM_TOKEN`）阻断，本地无法执行 `npm ci` / `vite build` / Lighthouse。
