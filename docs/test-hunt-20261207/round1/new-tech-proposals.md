# Pandora 新技术演进提议

- **status**: 待做
- **owner**: antigravity
- **基线版本**: `v2026.12.15`（基准提交 `1293572d5`，本轮审计分支 `agy/001-test-hunt`）
- **原则**: 仅针对本轮 5 万用户 / 500 节点 / 140 万流量记录本地实测暴露出的瓶颈与安全加固空间提出可量化收益的演进方案；收益不清楚的技术不列入。

---

## 1. PostgreSQL 按时间分区 + BRIN 索引（小时流量聚合表）

- **现状问题**（本机 PG18，500 节点、50,000 订阅、1,000,000 行 `node_user_traffic_hourly` + 100,000 行 `node_traffic_hourly` + 300,000 行 `subscription_fetch_log`）：
  - `Usage TrafficByNode`（30 天窗口）执行计划走 `Parallel Seq Scan on node_user_traffic_hourly` 与 `node_traffic_hourly`，`EXPLAIN (ANALYZE, BUFFERS)` 实测读取 `13,375` 个块，耗时 `115.050 ms`（Go 端实测中位数 `66.72 ms`，`p95=357.33 ms`，优化后仍为 `78.82 ms` / `494.94 ms`）。
  - `Usage TrafficBySubscription`（30 天窗口）`EXPLAIN` 耗时 `163.667 ms`，读取 `12,360` 个块。
  - `subscription_fetch_log`、`node_traffic_reports` 按 `retention` 定期删除旧行时也会带来大量 vacuum 写放大。
- **方案**：
  - 使用 PostgreSQL 原生声明式时间分区（`PARTITION BY RANGE (hour_start)`，按月/周自动建分区，直接执行 `DROP TABLE` 替代逐行 `DELETE` 清理过期分区）；
  - 对仅按时间顺序追加、主要做时间范围过滤的时序分区列（`hour_start` / `fetched_at`）增加 **BRIN 索引**（例如 `pages_per_range = 32`）配合现有复合主键，体积通常只有 B-Tree 的 1%–3%。
- **预期收益**：
  - 热窗口查询仅扫描目标时间分区内的少数连续页，消除跨月历史数据的全表并行扫描与 `DELETE` 引起的 autovacuum 抖动；
  - 过期日志回收从 O(删除行数) 的 WAL 写入降至 O(1) DDL 瞬时脱钩，直接缓解百万行以上时的 p95 尾部毛刺（从 `350–610 ms` 区间收敛至分区窗口线性相关）。
- **迁移代价与风险**：
  - PostgreSQL 对已有普通大表转分区表不能原地 `ALTER`，需要通过新建分区表 + 迁移/双写切换窗口（或仅对历史数据保留旧表、新分区按截止时刻切换视图/查询）完成；
  - BRIN 索引仅在物理行按时间大体有序写入时效果显著，需在乱序回补写入场景配合定期 `VACUUM` 维持索引摘要准确性。
- **小步验证方式**：
  1. 先对只读审计/归档性质最强的单表 `subscription_fetch_log` 或单独一份压测副本做按月分区 + BRIN 实验；
  2. 在 `pandora_agy_perf` 灌入同样 140 万行数据后，对比 `EXPLAIN (ANALYZE, BUFFERS)` 的 `shared read` 块数与 `TestScalePerfHotspots` 第 6 项 `p95`。

---

## 2. 工单队列物化 `last_activity_at` + PG `pg_trgm` GIN 模糊检索

- **现状问题**：
  - `SupportQueue(Recent)`（`panel/internal/module/support/repo/queue.go`）：`ORDER BY coalesce((SELECT max(m.created_at) FROM ticket_messages m WHERE m.ticket_id = t.id), t.created_at) DESC, t.id DESC` 在 10,000 工单 / 30,000 消息规模下对每行执行一次相关子查询，实测消耗 `29,712` 次共享缓冲命中，PG 执行耗时 `26.989 ms`，Go 端中位数 `19.81 ms`（区间波动 `16.79–29.80 ms`、`p95=22.12–61.84 ms`）。
  - `AdminUsersSearch(ILIKE '%...%')`（50,000 用户）：触发 `Seq Scan on users`（`Rows Removed by Filter: 48,889`），PG `EXPLAIN` 为 `11.866 ms`，Go 端为 `25.18–51.46 ms`。
- **方案**：
  - 在 `tickets` 表新增 `last_activity_at` 与 `last_author_kind` 冗余列（在发消息事务或数据库触发器内原子推进），建部分/降序索引 `ON tickets (last_activity_at DESC, id DESC)`，将列表排序降为 `Index Scan ... LIMIT 50`。
  - 对后台 `users.email`、`tickets.subject` 等含 `%term%` 两侧通配符查询列，启用 PostgreSQL 官方内置扩展 `pg_trgm` 并建立 `GIN (email gin_trgm_ops)` 索引。
- **预期收益**：
  - 工单队列排序从扫描全部命中工单 + N 次消息表探测降为 `Index Scan Backward` 读取前 50 行，缓冲访问从 ~3 万页降至数百页以内；
  - 后台邮箱模糊搜索在 10 万+ 用户时不随总用户数线性退化。
- **迁移代价与风险**：
  - `tickets` 需新增数据库迁移（含历史回填）并遵守 `panel/db/migrations` 契约与 `ledger_test.go` 验证；
  - `pg_trgm` GIN 索引会增加写入维护成本与约 20–40 MB 索引存储，适合用户表而非高频日志表。
- **小步验证方式**：
  1. 优先仅落 `tickets.last_activity_at` 迁移与 `queue.go` 排序切换，用 `perf_scale_pg_test.go` 第 `3d` 项同机对比 5 次中位数/p95 及缓冲命中数；
  2. 第二步再评估是否启用 `pg_trgm`。

---

## 3. 节点流量入库 `pgx.CopyFrom` 批写 + 名单版本二进制增量编码

- **现状问题**：
  - 虽然本轮通过改写 `ActiveUserGroups` 为单参数 `ANY(CAST(? AS uuid[]))` 与去除无用 5 万项 map 分配/排序，将 `NodeRosters(1srv,50k)` 中位数从 `396.42 ms` 降至 `267.97–280.25 ms`（`p95` 从 `419.90 ms` 降至 `280.13–305.93 ms`），但仍处于 ~270 ms 量级；进一步剖析可见 `ServingSubscriptions` 查询（~48 ms）与 `rosterVersion` 对每个池重复做 5 万次 `UUID.String()` + SHA-256 格式化、以及节点上报高频写库开销仍占主要耗时。
- **方案**：
  - **节点名单版本计算**：利用当前 `panel` 已直接依赖 `github.com/jackc/pgx/v5`，在内存层直接按固定 16 字节 `UUID` 或复用栈上 `[36]byte`（`hex` 编码）算哈希，消除每池 5 万次 `UUID.String()` 堆逃逸；进一步对多台节点共享的池名单结果增加 short-lived singleflight/epoch 缓存，避免 50 台服务器同时重算同一份 5 万用户池名单。
  - **高并发流量上报批写**：在节点集中上报窗口期（例如几十台节点每 5–10 秒上报数千用户增量），于 `usage/service` 侧按微批（50–200ms 或 5000 条阈值）合并同 `(node_id, subscription_id, hour_start)` 增量后，使用已内置的 `pgx.CopyFrom` 写入 `UNLOGGED`/临时表再 `INSERT ... ON CONFLICT DO UPDATE`，替代高频逐批大 SQL 绑定参数。
- **预期收益**：
  - 多服务器同池拉名单场景下消除重复 5 万用户 SQL + SHA-256 重复计算，CPU 随服务器数呈 O(1) 而非 O(服务器数 × 5万)；
  - `CopyFrom` 合并写在高并发节点上报期显著减少行锁争用和 SQL 解析开销。
- **迁移代价与风险**：
  - 节点名单缓存必须严格与现有的 Redis `UsersEpochKey` / 套餐 / 订阅变更广播对齐（兜底短 TTL 例如 2–5s），避免节点侧授权吊销延迟；
  - 微批流量合并需要处理进程优雅停机时的 flush 排空，防止节点已 ack 的窗口统计在重启瞬间丢失（需先确认仅在 DB 提交成功后再向节点返回 `ReportTraffic` ack，维持现有语义）。
- **小步验证方式**：
  1. 先对 `rosterVersion` 的 36 字节十六进制栈编码与池名单同纪元缓存写独立单测 + `NodeRosters` 并发多服务器 benchmark 验证；
  2. 通过 `nodesim` 多节点高频上报场景验证流量账本一致性不退化。

---

## 4. 订阅渲染分离（池模板预编译 + Redis 摘要缓存）

- **现状问题**：
  - 本轮 Optimization 1（移除 `InfoNodes: true` 下的二次渲染，以及 `If-None-Match` 304 前置返回）已将 `SubPull(200,InfoNodes)` 中位数从 `3.94 ms` 降至 `2.58–2.61 ms`（`p95` 从 `5.30 ms` 降至 `3.46–3.97 ms`），304 命中路径从 `3.78 ms` 降至 `2.14–2.32 ms`。
  - `BenchmarkRenderClashMeta200` 在本轮 Optimization 3 复用 `yamlWriter` 键缓冲、跳过空专属节点克隆、优化 `fillTemplate` 单字符 SIMD 扫描后，耗时从 `785.50 µs/op`（`710,147 B/op`、`2,456 allocs/op`）降至 `605.80 µs/op`（`557,398 B/op`、`2,219 allocs/op`）。pprof 显示剩余 `30.77%`（`1813 MB`）内存分配来自每次请求为 200 个节点逐个重建 `map[string]any`（`nodeToClash` + `setClashStream`）及 `uniqueNodeNames`。
- **方案**：
  - 将「与具体用户无关、只随节点池和分流规则变化」的结构（代理公共字段模板、规则集文本、ClashMeta 策略组名）在节点/池/规则版本变更时预编译为模板字节片段，用户拉取时仅做信息节点注入与 `proxy_uuid` / `node_uid` 字段替换；
  - 将 `(plan_version_id, format, rule_group_hash, template_ver)` 的 ETag/ETag 依赖版本向量缓存于现有 Redis，配合本地 `golang-lru/v2`（已在 `panel/go.mod` 中），在热点并发订阅拉取时先查摘要再回库。
- **预期收益**：
  - 订阅拉取单次分配量可进一步从 ~557 KB 降至接近最终 YAML 输出尺寸（约几十 KB），大规模并发拉订阅（如机场订阅更新客户端同时唤醒）下显著降低 GC STW 频率与 DB 压力。
- **迁移代价与风险**：
  - 需严格保证用户组限制、节点权限覆写、伪装域名覆盖（`covers`）等按用户变化的字段绝不跨用户串缓存；因此缓存键只能覆盖「同组同模板同节点集输出」或只缓存在计算后的模板切片，不能直接缓存含 `proxy_uuid` 的整包。
- **小步验证方式**：
  1. 先对 `nodeToClash` 引入类型化静态 struct 直接输出 YAML（绕开每节点建 2 个 `map[string]any`），用现有全量渲染 golden tests 保证字节级一致，跑 `BenchmarkRenderClashMeta200`。

---

## 5. 节点控制面 gRPC 双向长流升级与增量名单推送

- **现状问题**：
  - 当前 `pdnd` 通过 `PullRoster` / `ReportTraffic` 等 RPC 与面板同步。当节点数升至数百台、每台名单规模达数万用户时，若同时触发变更重拉或周期轮询，会造成全量名单字节流（5 万用户 × 数百字节）在短时间内密集重复序列化。
- **方案**：
  - 在现有 `panel/internal/module/node/grpc`（`google.golang.org/grpc v1.85.0` 已在依赖中）维持现有协议向后兼容的前提下，演进增量 Delta 下发协议（仅推增删改用户记录 + 版本链式校验），配合服务端 `LISTEN/NOTIFY` 或现有 Redis Pub/Sub 唤醒长连流（取代高频轮询）及 `zstd` 压缩选项。
- **预期收益**：
  - 用户变更/到期/充值时从全量名单重传变为单条几百字节的增量事件推送，把网络带宽与 PB 序列化开销从 O(节点数 × 活跃用户数) 降至 O(变化用户数)。
- **迁移代价与风险**：
  - 必须保留 `version` 全量校验与错序回退重拉全量兜底机制，否则一旦节点遗漏一个增量包就会出现权限幽灵账号；且改动涉及 proto 契约与 `panel`/`pdnd` 协同发版。
- **小步验证方式**：
  1. 在隔离的 `node/protocol` / `nodesim` 仿真测试中增加「随机丢增量包 → hash 校验失败 → 自动回退全量重拉」混沌用例。

---

## 6. 前端构建、按路由拆包与 React 19 Compiler（及 RSC 适用性说明）

- **现状与核查**（`panel/frontend/package.json`）：
  - 前端已采用 **React `19.3.1`**、**Vite `8.4.0`**、`@tanstack/react-query v5.108.4`、`@vitejs/plugin-react v6.3.0`，且构建脚本已拆为 `admin` / `customer` / `import` 三套独立模式。因本地缺少 `@hugeicons-pro/core-stroke-rounded` 的 npm registry token（`HUGEICONS_NPM_TOKEN`），本轮无法跑通 `npm ci` 与真实产物体积测量。
- **方案与收益判断**：
  - **React Compiler（`babel-plugin-react-compiler`）**：项目已运行在 React 19.3.1，可在表格页（用户列表、订单列表、节点监控实时刷新页）试点开启编译期自动 memoization，减少管理员高频筛选与轮询时的无效重渲染；风险是需确保现有自定义 Hooks 与第三方图表/组件满足 React 严格纯度规则（可通过 ESLint 插件增量启用单个目录）。
  - **按页面级路由动态 `import()` 拆包**：确保用户端首页与管理员侧重型图表/编辑器/账务明细页不打进首屏入口 chunk（尤其 `import` 订阅页只需极小运行时）。
  - **RSC（React Server Components）明确不适用**：Pandora 面板架构为单一 Go 二进制内嵌静态 SPA 资源 + REST/JSON API（无长期常驻 Node.js SSR 运行时），引入 RSC 会强制依赖 Node 服务端进程、增加部署拓扑与 CSRF/会话边界复杂度，收益远小于运维代价，**明确不建议采用**。
- **小步验证方式**：
  1. 在具备 `HUGEICONS_NPM_TOKEN` 的 CI/本地环境中先采集一次 `vite build` 各 chunk gzip 大小与 Lighthouse 基线；
  2. 先只针对单个管理员重页面启用动态 `import()` 和 React Compiler，验证 chunk 缩减与 Vitest/Playwright 全绿后再扩面。

---

## 7. 安全架构加固：管理员 WebAuthn / Passkey 与严格 CSP Nonce

- **现状问题**：
  - 当前认证体系已具备 Argon2id PHC 口令哈希、JWT `aud` 隔离（`public` vs `admin`）、Refresh Token 家族追踪及 `CrossOriginProtection`，但后台管理员仍高度依赖口令+邮箱/TOTP 式凭证；此外静态 SPA 若未配合服务端下发每请求随机 CSP `nonce`，在富文本/工单预览场景存在更高的纵深防御缺失风险。
- **方案**：
  - **管理员 WebAuthn / Passkey**：在 `identity`/`auth` 模块增加管理员 FIDO2/WebAuthn 注册与断言校验端点（绑定管理员账号与 `admin` 受众，不改变用户端主流程），要求高危操作（修改支付通道、调整节点授权、修改全局配置）可配置 Passkey 二次确认。
  - **严格 CSP `script-src 'nonce-<random>'`**：在面板 Go HTTP 静态托管中间件注入每响应加密随机 `nonce` 并改写 HTML 入口 `<script>` 标签，禁止内联未知脚本执行。
- **预期收益**：
  - 将高权限后台从纯静态口令泄露风险中剥离（绑定硬件密钥/系统生物识别且域名防钓鱼），为静态前端与工单富文本展示增加最后一道浏览器端 XSS 缓解层。
- **迁移代价与风险**：
  - WebAuthn 强绑定 Origin/RP ID，本地多域名反向代理或反代头配置不当会导致校验失败；需要清晰回退路径（管理员恢复码）与配置文档；
  - 引入严格 CSP 需先核查前端所有第三方/构建产物的内联脚本与 `style-src` 写法，否则会直接阻断页面加载。
- **小步验证方式**：
  1. CSP 先以 `Content-Security-Policy-Report-Only` + 本地上报端点模式跑完整套 E2E 与人工走查，确认 0 误杀违规后再切换强制模式；
  2. WebAuthn 先作为可选的管理员 MFA 第二因子上线灰度测试。

---

## 8. 可观测性：OpenTelemetry 请求→DB→gRPC 链路串联

- **现状问题**：
  - 目前系统已有 Prometheus 指标（`prometheus/client_golang`、`grpc-middleware/providers/prometheus`、`redisprometheus`）与 zap 结构化日志，但像本轮排查「订阅拉取耗时在 DB、Redis 还是模板渲染」「`NodeRosters` 慢在 SQL 查询还是 Go 侧重排」仍需人工构造压测用例+`pprof`+`EXPLAIN` 拼接定位，缺乏单次慢请求自动 Span 剖面。
- **方案**：
  - 在 `panel/internal/app` HTTP 入口、`gorm.io/gorm` / `pgx` 钩子与 `node/grpc` 拦截器挂载轻量 OpenTelemetry Trace 采样器（例如对错误请求及耗时 > 100ms 请求做尾采样导出 OTLP，正常流量 1% 采样或零导出），仅标注操作名（如 `sub.pull.render`、`node.roster.compute`），严禁将订阅 `token`、JWT、用户邮箱或密钥写入 Span 属性。
- **预期收益**：
  - 线上出现尾部延迟放大（如某时间段 PG 连接池抖动 vs CPU 饱和）时可在秒级定位慢在具体 SQL 还是 Go 计算阶段，替代线上盲测。
- **迁移代价与风险**：
  - 增加少量库依赖与每次请求约微秒级上下文传递开销；全量无过滤采集会带来存储成本与高并发性能损耗，必须强制头部低采样 + 慢请求尾采样并经敏感字段脱敏审查。
- **小步验证方式**：
  1. 在本地仅启用 stdout/内存 OTLP collector 对 `TestScalePerfHotspots` 或 `e2e.sh` 跑一轮链路追踪，验证关键 Span 层级正确、0 凭据字段泄漏及对吞吐影响 < 2%。
