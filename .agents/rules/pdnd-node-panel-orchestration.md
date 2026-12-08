---
globs:
  - "pdnd/node/**"
  - "proto/pandora/node/**"
---

# 节点端与面板 · 编排不变式

通道总述与分层在 `pdnd-node-panel.md`。

## 编排不变式

- `node.Server` 是单 goroutine 主循环：会话事件、上报、心跳、内务（1 秒）节拍在同一个 select 里串行处理，节点状态不加锁。唯一例外是给 Hello 用的已应用版本快照（`Applied()`），改了 appliedSHA / started / userVersion 之后经 `publishApplied` 刷新。
- ServerConfig 是全量：按列表顺序装（同机端口先到先得，赢家固定），不在列表的节点停掉（先收最后一轮流量）。冷启动按缓存里记的顺序装。
- 配置版本身份只认 `content_sha256`（config_json 原字节的摘要）。坏版本台账每节点一个槽：旧配置在服务时按 1、2、4、5 分钟退避重试，节点已停时每分钟重试；面板重发同一个坏版本不重装，只补报 failed。
- 配置回执 switched / health_passed / failed 按「摘要 + 阶段」每条流各报一次（`n.acked` 每次 Welcome 复位），丢在断开的流上的由Hello 对齐兜底。health_passed 要切换后稳定 5 秒且内核 `InboundReady`。
- 用户镜像：`n.known` 与 `n.userVersion` 说的是同一件事「内核里已是这一版」，内核用户表被清空（入站重建失败、回滚失败、名单预装失败）时只能经 `resetUserMirror` 一起作废，并回 `UsersAck{ok:false, reason:resync}`。
- 名单增量只在本地确是 from_version 时打，否则回 `version_mismatch`；装不进内核回 `apply_failed`。面板对任何 ok=false 都应发全量。节点被面板从 ServerConfig 里拿掉时（`removeNode`）连用户表与缓存一起丢掉，再加回来时是空名单、不会主动要；补全量是面板的事（`module-node-delivery.md`「名单与线路资格」）。
- 先有名单、再开 accept：入站起来之前收到的全量存在 `n.staged`，装入站时经 `ApplyInboundWithUsers` 一起交给内核（名单来源依次是内核里现有的 `n.known`、`n.staged`、冷启动时的落盘缓存，都没有就带空名单）；入站起来了、名单没装上（`UsersPreloadFailed`）按内核用户表已空处理。只有回滚装回旧配置时走 `ApplyInbound`，随后 `AddUsers` 补回旧名单。
- 流量不丢：按 (节点, uid, 入口链式成员) 合并、排序，成员是 (组, 编号)，写进 `chain_group` / `chain_code`（面板按成员倍率计费；编号在组内单调、删组重建会重用，不带组会把旧组的迟到流量按新成员的倍率扣）。`trafficKey` 里的成员用线格式的值（`chainWire`：越界或非正的编号为 0、不带组），`seal` 按封好的条目删键，两边必须是同一个值，否则越界编号的键删不掉、每份重报一次（守卫 `TestTrafficSplitByChainMember`）。内核侧 `userSessions` 与 `core/counter.Registry` 同样按 (uid, 组, 编号) 分开计数，撤销与 `Remove` 仍按 uid 一起清；mieru 的计数器因此每个用户最多 1 + 成员数个（上报后不清，用户删了才清），成员多的入口内存随之线性涨，量级可以接受；inflight 收到 TrafficAck 才丢，每个上报节拍与每次 Welcome 原样重发（同一 report_id）；缓冲上限 2^17 条，超限先丢最旧的 inflight 并计数；inflight 封好超过 `maxInflightAge`（48 小时）还没确认也丢掉、计数、记 Error，不再重发（面板的去重行最少留 3 天，再晚重发会重复扣量；宁少扣不多扣，用户 12-01 定；改时限要低于面板去重行的清理下限，守卫 `TestTrafficInflightDroppedAfterMaxAge`）。封好的时长按墙上时间（`Round(0)` 去掉单调钟读数）与单调时钟（`Options.Mono`）各量一遍，任一个到时限就丢（`sealedReport.expired`）：VM 挂起期间单调钟不走，只能靠墙上时间；墙钟回拨时只能靠单调钟，两把都要（守卫 `TestTrafficInflightDroppedByEitherClock`）。退出时先关内核让在途连接入账，再报最后一轮并等 ack。
- 落盘缓存（`<cache_dir>/nodes/`）：`server.json` 记身份与节点顺序，每节点 `config.json`（原字节 base64 + 摘要）与 `users.json`，0600 / 0700。读回时核对摘要，换了身份的缓存整个丢弃。冷启动先装缓存再连面板，心跳报 `serving_cached_config` 直到 Welcome。`users.json` 带每个用户的 `conn_limit` 和文件级的 `conn_limits: true`；没有这个标记的是认连接数上限之前的版本写的（丢了上限、版本却和面板算的一样），读回时名单照用、版本报空，让面板补发全量（守卫 `TestCachedUsersWithoutConnLimitsDropVersion`）。名单里的 `User.conn_limit` 由 `node/users.go` 读进 `core.User.ConnLimit`；Hello 声明 `conn_limit_v1`（`panel.FeatureConnLimit`），面板只拿它写能力说明，不设门。
