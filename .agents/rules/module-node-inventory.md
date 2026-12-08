---
globs:
  - "panel/internal/module/node/service/nodes*.go"
  - "panel/internal/module/node/service/node_*.go"
  - "panel/internal/module/node/service/servers*.go"
  - "panel/internal/module/node/service/ss2022*.go"
  - "panel/internal/module/node/handler/nodes.go"
  - "panel/internal/module/node/handler/servers.go"
  - "panel/internal/module/node/handler/dto_inventory_*.go"
  - "panel/internal/module/node/repo/nodes*.go"
  - "panel/internal/module/node/repo/servers*.go"
  - "panel/internal/module/node/repo/instance*.go"
  - "panel/internal/module/node/model/node.go"
  - "panel/internal/module/node/model/server.go"
  - "panel/internal/module/node/protocol/ss2022*.go"
  - "panel/internal/module/node/protocol/port_l4*.go"
---

# 节点模块：节点与服务器

服务器地区在 `module-node-region.md`，删节点、删服务器在 `module-node-lifecycle.md`。

## Shadowsocks 2022 服务端身份密钥（共用约定 2026-10-14）
- 每个 2022 节点一把 iPSK，不存库：`HKDF-SHA256(主密钥, info = crypto.InfoSS2022ServerPSK || 0x00 || 方法名 || 0x00 || 节点 id 的 16 字节)`（带方法名：同一节点 128 与 256 两把彼此独立，不是前缀关系），长度按方法（`protocol.SS2022KeyLen`）；派生只有 `service/ss2022.go` 的 `applySS2022ServerPSK`（端口 `PSKDeriver` = `*crypto.Keys`，`UsePSKDeriver` 装配，进 `MissingPorts`）。向量钉在 `service/ss2022_test.go`。
- 配置文档（`buildNodeConfigDoc`）与订阅线路（`deliverableFromRows`）都在 `protocol.KernelConfig` 之后调它：2022 方法写 `password` = base64(iPSK)，其它 shadowsocks 删掉 `password`；没装配派生器时文档只跳过该节点、线路装载回错误。中转经 `relayRenderNode` 浅拷贝父节点 Config，自然用父节点那把。
- 换主密钥会让全部 2022 节点的 iPSK 一起变（节点与订阅同时变，客户端重新拉订阅），是接受的代价；iPSK 只取决于节点 id，线路缓存键不用改。

## 同机端口（先到先得）
- L4 唯一口径：`protocol.ListenL4` = 写入 `nodes.listen_l4` = pdnd `kernel/port_claims.go`（`protocol/port_l4.go`、`protocol/port_l4_test.go`）。
- L4 三种取值 `tcp` / `udp` / `tcp+udp`；shadowsocks 无条件 `tcp+udp`（同端口 TCP、UDP 都听，用户 2026-10-14 定）。冲突口径 `protocol.L4Conflicts`：相等，或一方是 `tcp+udp`；`tcp` 与 `udp` 同端口可共存。门禁按 `protocol.ConflictingL4s` 查占用者（`repo.NodePortHolder`），提示标签 `443/TCP+UDP`。
- 库里兜底是两条部分唯一索引 `nodes_listen_tcp_claim_key`（`listen_l4 IN ('tcp','tcp+udp')`）与 `nodes_listen_udp_claim_key`（`IN ('udp','tcp+udp')`），都译成 `repo.ErrListenClaimTaken`（00038）。改 L4 规则时两条索引、`repo.inventoryErrs` 映射、pdnd 用例表一起改。
- 建（绑了服务器时）、改、绑定 / 改绑都在服务器行锁内 `claimNodePort`；冲突 409。锁序：节点行 → 服务器行（`PatchNode`、`BindNode`）。没绑服务器的节点不占端口：端口唯一索引带 `server_id IS NOT NULL`，端口值只是配置。

## 节点与服务器的绑定（用户 2026-10-20 定）
- 节点是配置，可以不绑服务器（`nodes.server_id` 可空，不用迁移）：新建时 `NodeInput.ServerID` 为 nil 即「暂不绑定」，不锁服务器、不查端口，端口与地址都可以先空着；绑了服务器时端口必填。地址只在在役时必填（`nodeValidateProtocol` 的 `nodeEndpointNeed`：在役要地址，绑了服务器要端口；端口留空时丢掉 protocol 包的端口范围错误）。PATCH 不能把端口清成 0。
- 绑定 / 改绑 `BindNode`、解绑 `UnbindNode`（`service/nodes_binding.go`，接口 `POST /nodes/:id/bind`、`/unbind`）：只许草稿或已停用（`nodeMovableState`，列表的 `movable` 也用它），在役 409「节点在役，先停用再改绑 / 解绑」，退役 409。绑定要有端口（请求可带 `server_port`），换服务器走 `lockServerForNodes`（容量、退役），同一台只锁行；都过 `claimNodePort`。解绑只把 `server_id` 置空（端口释放，端口值留着）。两者都经 `repo.SetNodeServer` 一并清掉运行状态与配置回执（上一台报的不算数），推进配置与名单纪元，审计 `node.server_bind` / `node.server_unbind`。
- 改绑不吊销任何身份（11-30 定）：节点没有身份，身份与机器（`server_identities`、`server_instances`）都属于服务器；旧服务器下一份配置文档里就没有这个节点，节点端自己停掉它的入站。吊销旧服务器的身份会断掉它上面别的节点。
- 换机 `CutoverServer`（`service/servers_cutover.go`，`POST /servers/:id/cutover`）只切所选节点的对外地址；请求可带 `revoke_instance_ids`（管理员勾选，11-30 定），在同一个事务里经 `revokeInstanceLocked`（与单台吊销 `RevokeInstance` 共用，`service/instances.go`）吊销这几台的有效与待生效身份，每台一条审计 `server.instance.revoke`（带 `via: server.cutover` 与 `target_instance_id`），提交后只断这几台的流。不能含目标机器（422 `revoke_instance_ids`），任一台不属于这台服务器或已没有有效身份整笔回滚（409，地址也不切）；响应回 `revoked_instance_ids`（没有为 []）。不自动猜旧机器：多机并行可能是有意的，换完常要留着旧机器验收回滚；后台弹窗也默认不勾，由运营按需勾选。守卫 `servers_cutover_pg_test.go`。
- 上线与批量启用：没绑服务器回 409 `fields.server_id`（`nodeUnboundActivateMsg`），先于协议就绪的检查；库里 `nodes_active_shape` 兜底。
- 后台「是否下发」第一项就是绑没绑（`nodeDeliveryFacts.Bound` → `nodeNoteUnbound`）。下发、名单、配置文档天然排除未绑节点（只取在役节点、INNER JOIN servers），不改那些 SQL。

## 服务状态与运行态
- 只有 `serving_status`（`draft` / `active` / `disabled` / `retired`），边表在 `nodeServingTransitions`（`service/node_status.go`）；无旧版 17 态生命周期触发器。
- 给后台看的 409 文案不出英文状态码，用 `statusLabel(nodeStatusLabels / serverStatusLabels, …)` 换成中文状态名（与前端 `servers/logic.ts` 的 `serverStateView` 同一组说法），并写明下一步；`fields` 里的 `"<from> -> <to>"` 与错误码照旧给前端判断。服务器进 ready 没有在役节点用 `serverNoActiveNodeMsg`（`fields.nodes: requires_valid_active_node` 不变）。
- 上线结果的 `warnings`（`activationWarnings`，`service/nodes_lifecycle.go`）：无池 `nodeNoPoolWarning`；池没绑在用套餐 `nodePoolUnboundWarning`（与列表下发说明同一口径：`poolLivePlans` / `livePlansFromUsage`，`service/pool_live_plans.go`，列表的 `nodeListExtrasFor` 也调它）；读 catalog 出错只记警告、不挡上线。前端 `logic.activationHint` 按这两句原文匹配，改文案两边一起改。
- 服务器 DTO 的 `enrolled`：有没有有效接入身份（`HasActiveIdentity` 口径；列表一次 `ActiveIdentitySeqs` 批量读，详情 `HasActiveIdentity`）。后台据此区分「还没接入」与「已接入」，不要按心跳猜。`heartbeat_online` 只对 ready 为真，草稿的心跳新鲜与否前端按 `last_heartbeat_at` 自己判。
- 上线时服务器没接入回 409 `serverNotEnrolledMsg`（「先到「服务器」页签发安装令牌，在机器上用 root 执行安装命令」；叫法与后台一致，假后端 `nodes.ts` 有逐字副本）。
- 接入时按对端地址（gRPC 与 HTTPS 接入；WebSocket 接入不回填，见 `module-node-session.md`「通道与装配」）回填空的 `servers.public_ipv4` / `public_ipv6`（`enrollPublicIP`：只认公网地址，内网、回环、链路本地、CGNAT 不填；按族各填各的列；管理员填过的不覆盖，`repo.FillServerPublicIPIfEmpty`，推进 row_version）。只在接入时填，之后换 IP 不跟（Hello 不改），重新接入也不覆盖已填的值。对端地址是节点连面板的出口地址，可能与用户该连的入口不同（WARP、NAT64、负载均衡、IPv6 临时地址），回填的值只当预填，管理员上线前核对节点地址。双栈机器多半只填到 IPv6，前端预填用 `infra.serverPublicIp`（v4 优先，没有用 v6）。后台「添加服务器」不让填 IP、新建节点地址框按服务器 IP 预填都依赖它。
- 服务器心跳在 `servers.last_heartbeat_at`；后台失联 `NodeStaleAfter`（90s，`service/node_types.go`）。`RecordHeartbeat` 每拍写服务器心跳，节点 `runtime_status` 只在变化时写（`service/session_store.go`）。
- 配置回执 `RecordConfigAck`：`switched`/`health_passed` 写 `applied_config_*` 并清 `apply_failed_*`；`failed` 只写失败台账，已应用版本不动。
