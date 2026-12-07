# 004 Pandora 第四轮验证覆盖与基线对照

- **分支 / 基线**: `agy/004-frontend-soak`（基于 `821aa51d8`）vs 上游原版 `v2026.12.15`（`1293572d5`）
- **证据目录**: `<证据目录>/logs/`

---

## Block 1：前端全量门禁（`panel/frontend`）

### 1. 本地桩模块与隔离执行方式
- 可复用脚本：[frontend_gate.sh](file://<仓库根>/panel/tests/agy/frontend_gate.sh)（已入库，不修改仓库工作树，不提交任何本地桩文件）。
- 执行流程：
  1. 在隔离临时目录通过 `git archive <ref> panel/frontend` 提取源码（在 macOS 上自动挂载临时 `Case-sensitive APFS` 稀疏镜像，与 Linux CI 的大小写敏感文件系统对齐，退出时自动卸载清理）。
  2. 仅从临时 `package.json` / `package-lock.json` 剥离唯一私有源包 `@hugeicons-pro/core-stroke-rounded@4.3.4`，校验剩余全部依赖均锁定于 `https://registry.npmjs.org/` 且不改动任何公开包版本。
  3. 使用 `--registry=https://registry.npmjs.org --userconfig=/dev/null` 执行 `npm ci`（绝不读取 `~/.npmrc` 或任何私有令牌），随后运行 `npm audit --omit=dev`。
  4. 恢复原始 `package.json` / `package-lock.json` 字节一致副本，扫描源码中全部 `import/export { ... } from '@hugeicons-pro/core-stroke-rounded'`（共 66 个图标符号），在临时目录 `node_modules/@hugeicons-pro/core-stroke-rounded/` 生成符合 `@hugeicons/react` `IconSvgElement` 形状的本地桩模块（含 `dist/esm/index.min.js` 与 `dist/esm/index.d.ts`，兼容 `vite.config.ts` 的 `testIconAlias`、`tsc`、`knip`、`vitest` 与三模式 `vite build`）。
  5. 依次运行 `npm run typecheck`、`npm run lint`（含 `knip`）、`npm test`（`vitest run`）、`npm run build`（`admin` / `customer` / `import` 三模式）。

### 2. HEAD vs `1293572d5` 基线全量对照

| 门禁项 | 命令 | `1293572d5` 基线结果 | `HEAD` 结果 | 新增失败数 | 原始日志 |
|---|---|---|---|---|---|
| 类型检查 | `npm run typecheck`（3 份 tsconfig） | `0` 错误（exit `0`） | `0` 错误（exit `0`） | `0` | `logs/fe-base/typecheck.log`、`logs/fe-head/typecheck.log` |
| 代码检查与死代码 | `npm run lint`（`eslint . && knip`） | `0` 错误（exit `0`） | `0` 错误（exit `0`） | `0` | `logs/fe-base/lint.log`、`logs/fe-head/lint.log` |
| 单元测试（全量） | `npm test`（`vitest run`） | `244` 文件 / `3110` 通过 / `0` 失败（4.49s） | `244` 文件 / `3111` 通过 / `0` 失败（5.12s） | `0` | `logs/fe-base/test.log`、`logs/fe-head/test.log` |
| 生产构建（三模式） | `npm run build`（`admin` / `customer` / `import`） | 3 模式全部通过（exit `0`） | 3 模式全部通过（exit `0`） | `0` | `logs/fe-base/build.log`、`logs/fe-head/build.log` |
| 生产依赖安全审计 | `npm audit --omit=dev` | `0` 漏洞（exit `0`） | `0` 漏洞（exit `0`） | `0` | `logs/fe-base/audit.log`、`logs/fe-head/audit.log` |

### 3. 前三轮前端改动专项核对

| 核对点 | 位置 | 验证结果 | 说明 |
|---|---|---|---|
| `core/api.ts` 刷新 `409` 冲突处理 | `src/core/api.ts`、`src/core/api.test.ts`（提交 `24df58cdc`） | 已测通过 | `src/core/api.test.ts` 从基线 `66` 项增至 `67` 项全通过，覆盖 `refresh 409 keeps the token and throws conflict` 与 `refreshSession` 抛 `conflict` |
| 审计动作标签 `payment.succeeded_after_refund` | `src/admin/screens/security/logic.ts`（提交 `341d23032`） | 已测通过 | 字典排序、命名格式、非空中文标签（`已退款流水滞后付款拦截`）均过单测与类型/knip 检查 |
| `security.test.ts` 标签表断言 | `src/admin/screens/security/security.test.ts` | 已测通过 | `30/30` 测试全部通过（`covers action names dictionary completely and strictly ordered` 等） |

### 4. 上游基线环境观察（非本分支引入）
- 在 macOS 默认大小写不敏感 APFS 下（不挂载 `Case-sensitive APFS` 时），上游 `1293572d5` 与 `HEAD` 均存在两对同目录仅大小写不同的文件：`src/admin/screens/nodes/RuleGroups.tsx` vs `ruleGroups.ts`、`src/customer/screens/orders/Legacy.tsx` vs `legacy.ts`，导致无扩展名导入 `./RuleGroups` / `./Legacy` 在大小写不敏感文件系统上错误解析到 `.ts` 而令 `tsc` / `knip` / `vite build` 失败。该问题为上游基线既有限制，按卡规矩只记录、不改动上游文件，`frontend_gate.sh` 在 macOS 上通过临时 `Case-sensitive APFS` 镜像还原 Linux CI 文件系统语义，两边均 0 失败。

---

## Block 2：本机长时间压测（10 分钟 × 5 轮 A-B-A-B-A 交替）

详细曲线、分业务百分位与 pprof 分析见 [soak.md](file://<证据目录>/soak.md)。

| 验证维度 | 覆盖内容 | 结果 | 证据路径 |
|---|---|---|---|
| 5 万用户模板库 + 混合流量 | `seed_perf.sql`（5 万用户 / 500 节点 / 140 万流量拉取记录）+ 订阅 `200`/`304` + 3 节点 `nodesim`（15,120 用户每 5s 上报）+ 登录/刷新/用户端读 + 续费下单与易支付签名回调 | 已测通过（5 轮共 200,260 请求，0 错误、0 5xx、0 panic） | `logs/soak-*/metrics.csv`、`summary.json`、`log-audit.txt` |
| 同机交替 A/B 对照 | `base-r1` → `head-r1` → `base-r2` → `head-r2` → `base-r3`（每轮 10 分钟，共 `BASE` 3 轮、`HEAD` 2 轮时间重心对齐） | 已测通过（对称 `p95` 差值 `+6.59%` `< 10%`，`p50` `-0.55%`，`serve` CPU 降约 `20.1%`） | `soak.md`、`logs/soak-*/pprof/{start,mid,end}/` |
| 泄漏与连接池检查 | 每分钟采 `serve`/`worker` RSS、goroutine、PG 活跃/总连接，加开头/中间/结尾 `heap`/`cpu`/`goroutine` pprof | 已测通过（无 RSS/协程持续上涨，`serve` heap `-14.75MB`，PG `active <= 1`） | `logs/soak-*/pprof/` |

---

## 最终 HEAD 门禁核对（`799fe147a`）

| 门禁项 | 命令 / 范围 | 结果 | 日志路径 |
|---|---|---|---|
| `gofmt -l` | `821aa51d8..799fe147a` 全部改动 `.go` 文件 | `0` 个未格式化文件 | — |
| `panel` 静态检查 | `go vet ./...` + `depguardgen -check` + `tools/refactorcheck` | `0` 错误 | — |
| `panel` 全量单测 | `go test -p 4 -count=1 -json ./...` | 顶层 `4523/0/19`（含子测试 `6287/0/20`） | `logs/head-panel-test.log` |
| `panel` 全量 `-race` | `go test -race -p 4 -count=1 -json ./...` | 顶层 `4523/0/19`（含子测试 `6287/0/20`），`0` 竞争 | `logs/head-panel-race.log` |
| 前端全量门禁 | `bash panel/tests/agy/frontend_gate.sh --ref HEAD` vs `--ref 1293572d5` | 五项全部 exit `0`，新增失败 `0` | `logs/fe-head/`、`logs/fe-base/` |
