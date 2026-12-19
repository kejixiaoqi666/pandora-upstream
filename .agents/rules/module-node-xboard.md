---
globs:
  - "panel/internal/module/node/service/node_xb_fields*.go"
  - "panel/internal/module/node/service/nodes_batch*.go"
  - "panel/internal/module/node/service/traffic_limit*.go"
  - "panel/internal/module/node/service/traffic_reset*.go"
  - "panel/internal/module/node/service/relays*.go"
  - "panel/internal/module/node/service/ech*.go"
  - "panel/internal/module/node/handler/nodes_xb.go"
  - "panel/internal/module/node/handler/relays.go"
  - "panel/internal/module/node/handler/dto_xb_nodes.go"
  - "panel/internal/module/node/handler/routes_xb.go"
  - "panel/internal/module/node/repo/relays*.go"
  - "panel/internal/module/node/repo/ech*.go"
  - "panel/internal/module/node/repo/traffic_reset*.go"
  - "panel/internal/module/node/model/relay.go"
  - "panel/internal/module/node/model/ech.go"
---

# 节点模块：补齐 Xboard 的字段

## 节点补齐 Xboard（迁移 00045）
- 标签 `nodes.tags`（jsonb 字符串数组）：规范化只有 `NormalizeNodeTags`（去首尾空白、非空、无控制字符、≤`NodeTagMaxRunes` 字、不分大小写去重留首次、≤`NodeTagsMax` 个，`service/node_xb_fields.go`）；库里 `nodes_tags_shape` 钉数组、≤10 个、元素都是字符串；后台列表 `?tag=` 按 `n.tags @> jsonb_build_array(?)` 精确筛；标签只在后台用（筛选、批量修改），订阅线路（`repo.DeliveryNodes`、`render.Node`）不取标签，用户端与订阅文件都不出（用户 2026-10-14 定）；中转没有自己的标签。
- 每周期流量上限：`traffic_used_bytes` 是实际字节（不乘倍率），在 `IngestTraffic` 同一事务由 `repo.AddNodeUsage` 累加（一条语句，CTE 按 id 升序 `FOR NO KEY UPDATE`，PG18 `RETURNING old/new` 判新超限），新超限推配置与名单纪元。超限只写 `traffic_exceeded_at`，不改 `serving_status`；它已并入 `DeliverableNodeCond` 与 `ServedOnServerCond`，库里 `nodes_traffic_exceeded_shape` 钉住它与「有上限且已用 >= 上限」同真同假：改上限的写（`patchNodeTx`）按锁住的行用 `nodeExceededAt` 重算，不要只改上限不改标记。
- 清零：任务 `node:traffic_reset`（每 5 分钟，`task/task.go`）按站点时区 `trafficPeriodStart`（短月取月末）清到期节点；后台手动重置 `ResetNodeTraffic` 要幂等、审计 `node.traffic_reset`。原来超限的清零后推两个纪元恢复下发。设或改重置日不清零已用（用户 2026-10-14 定）：`patchNodeTx` 在同一事务里把 `traffic_reset_at` 推到 max(原值, 按新重置日算的本周期起点)（`UpdateNodeSpec` 写 `GREATEST`，只推后不前拨），定时任务只在下一个重置日清零；重置日没变不推；批量修改走同一段；超限标记按锁住的行照常重算。例：9-01 上线、10-14 已用 600 GB 时设上限 1 TB、重置日 20 → 600 GB 照算，10-20 清零（`traffic_reset_day_pg_test.go`，含短月）。
- 时段倍率 `traffic_rate_schedule`：站点时区半开区间 `[start, end)`，不跨零点、不重叠、≤`NodeRateScheduleMax` 段（`ParseRateSchedule`）。扣量按面板收到上报的时刻取 `effectiveRate`（proto 的流量上报没有时间戳，收到时刻即窗口结束时刻），没命中用 `traffic_rate`；规则坏了记 Warn 按基础倍率。节点端断线后补报的流量按面板收到补报（重连后）那一刻的倍率计，是已定口径不是缺陷。站点时区只在本份上报（或本次装载的候选节点）里有节点配了时段时才读（`rateScheduleSet`），没配的不多一次读库。订阅与用户端显示的倍率是线路装载时刻的生效倍率。
- 中转节点 `node_relays`（Xboard `parent_id` 的等价物）：独立表，只出现在订阅里，紧跟父节点、继承父节点的协议配置、倍率、ECH、池与资格、分层事实，只换名称/地址/端口，可选 SNI / Host 覆盖（`relayRenderNode`，`service/node_source_relay.go`；父节点的 Config 被缓存共享，只能浅拷贝后改）。中转不占端口、不进配置文档与名单、没有状态机；父节点只能是 nodes 里的节点，天然不能挂中转；每个父节点最多 `relaysPerNodeMax`（20）条。REALITY 父节点的中转 SNI 只能填父节点 `server_names` 之一（否则握手必败，新建与修改回 422 `sni`，`relayCheckSNI`）；父节点地址是 IP、开了 TLS 又没配 server_name 时，列表接口的 `sni_hint` 提示给中转填 SNI（`relaySNIHint`，`service/relays_sni.go`）。改父节点的 server_names 不回头校验已有中转。与「自定义出站链式转发」（`node_outbounds`，节点出口再经别的代理）是两回事：那个改节点的出站，这个改用户的入口。订阅线路的中转与 ECH 都在 `repo.DeliveryNodes` 那一条 SQL 里用标量子查询取，不加往返。入口链式组的成员线路同样跟随入口节点的中转（xiaobai 12-19 接受外部 PR #278，自己重做）：每个成员在入口自身与每条中转各一条（只出中转线时只走中转），地址多于一个时名称为「成员名 · 入口名/中转名」，凭据（组、编号）与倍率不随地址变（`deliverableFromRows`，守卫 `TestDeliverableFromRowsChainFollowsEntryRelays`）。
- ECH `node_ech_keys`：密钥由 `protocol.GenerateECHKey` 生成（与 Xboard 同格式），私钥经 Sealer 封存（AAD `node_ech_key:<节点 id>`），审计、日志、错误里不出现私钥。每节点至多一把当前钥；轮换后旧钥再下发 `ECHRetiredKeyGrace`（7 天）供拿着旧订阅的客户端解密；满期只由任务 `node:ech_purge`（每小时）判定，它删行并推配置纪元，读路径（`ECHKeysByNodes`、`GetNodeECH`）不按时间过滤，库里还有的旧钥照常下发与计数（文档最多 `echDocKeysMax` 把），期望文档与节点端手里的才不会错开；停用 `DisableNodeECH` 立即删光。配置文档键 `ech_keys`（当前钥在前、`send_as_retry` 只有当前钥为 true），只在 `protocol.ECHCapable`（按翻译后的内核配置判）时写；订阅只用当前钥。不支持 REALITY 与 QUIC 类协议；开了 ECH 的节点只收 TLS 1.3。
- 批量修改 `BatchEditNodes`（`service/nodes_batch.go`）：白名单字段（池、倍率、标签、服务状态、流量上限与重置日、时段倍率），一个事务，按 id 升序锁全部节点，状态先走 `BatchNodeStatus`，其余逐个走 `patchNodeTx`；任一失败整批回滚，错误带 `node_id`；上限 `NodeBatchEditMax`；接口要幂等，审计 `node.batch_update`。
