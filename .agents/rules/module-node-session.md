---
globs:
  - "panel/internal/module/node/channel/**"
  - "panel/internal/module/node/grpc/**"
  - "panel/internal/module/node/wire/**"
  - "panel/internal/module/node/service/session*.go"
  - "panel/internal/module/node/service/channel*.go"
  - "panel/internal/module/node/service/enroll*.go"
  - "panel/internal/module/node/service/access*.go"
  - "panel/internal/module/node/service/ip_lists*.go"
  - "panel/internal/module/node/service/ip_intel*.go"
  - "panel/internal/module/node/service/devices*.go"
  - "panel/internal/module/node/service/online*.go"
  - "panel/internal/module/node/service/identity_session*.go"
  - "panel/internal/module/node/service/bootstrap*.go"
  - "panel/internal/module/node/repo/session*.go"
  - "panel/internal/module/node/repo/bootstrap.go"
---

# 节点模块：通道、会话与并发

## 通道与装配
- 签安装令牌（`IssueBootstrapToken`）带幂等认领时在业务事务里 `CompleteUnreplayable(201)`：响应含令牌明文，不许落进幂等表；端口经 `UseIdempotency` 装配，没装配时带认领的签发失败关闭。
- 节点通道有三种传输，业务共用一份（`wire.Enroll`、`wire.Driver`，业务在 `service/session*.go`、`session_store.go`、`session_inbound.go`）：
  - gRPC（主通道，`grpc/`，`grpc.node.addr` 缺省 :9443）：`EnrollmentService.Enroll`（首次接入）与 `ControlService.Session`（mTLS 双向流）。
  - WebSocket（备用，`channel/ws.go`，与下一种同在 `channel.node.addr` 缺省 :9444 的一个 TLS 监听上）：`/pandora/node/v1/ws/session` 帧内再跑一层 TLS 1.3 + 客户端证书（内层 mTLS），外层 TLS 可以由 CDN 终结，CDN 只见密文；`/pandora/node/v1/ws/enroll` 接入，内层只有服务端 TLS、节点钉 CA 指纹。经 CDN 时对端地址是 CDN 边缘，所以 WebSocket 接入标 `ViaProxy`：对端地址只用于限流、审计与机器记录，不回填 `servers` 的公网 IP 与地区（链式落地 `chainLinkHost` 会拿公网地址去连）；机器记录另存 `server_instances.remote_via_proxy`（迁移 00191），后台机器列表回 `remote_via_cdn`、在地址旁标「经 CDN，不是机器地址」，换机弹窗不拿它预填新地址（用例 `TestEnrollPublicIPFillPG` 末段）。
  - HTTPS 长轮询（备用，`channel/poll.go`，直连、外层 mTLS）：`/pandora/node/v1/poll/{open,send,recv,close}`，每个请求都按 mTLS 客户端证书现判身份，会话绑 server_id 与实例（证书序列号对应的机器），换机器的请求拒绝；`/pandora/node/v1/enroll` 是 HTTPS 接入。
  - 路径常量在 `channel/server.go`，节点端 `pdnd/panel/transport_*.go` 与 `release/acceptancepanel` 按同样的字面量实现，改了一起改。
- 会话管理器在启动时装配：`NewSessions` → `UseSessions`；`serve` 里 `go m.Run(ctx)`，gRPC `GracefulStop` 前先 `Sessions.Shutdown`（`service/session.go` 文件头注释）。
- 访问留证 `access_v1` 在建流时按 access 的开关协商（`service/access.go`，读开关出错按声明）；会话记下节点有没有提供（`accessOffered`）。开关切换后 `Sessions.RenegotiateAccess` 只给提供过且协商结果与新值不同的会话错开发 `OutReconnect`（`ErrSessionRenegotiate`，gRPC 映射 Unavailable）；实例页的能力原因按协商结果写。正在建流、还没登记的流由 Open 登记时按协商代数（`Sessions.accessGen`）补判，代数变了且协商结果与新值不同就同样让它重连。读开关失败时建流按声明 access_v1 处理，实例页会显示支持，直到下次重连。开关变化只在执行 `SetSwitch` 的那个 serve 进程里触发重协商（进程内的 `SwitchChangeListener`），多 serve 实例时要改成经 Redis 广播。
- 前缀名单分两路刷新：`RefreshIPLists` 只拉缺省的 Tor / 云名单（app 的 `ipIntelGate` 按开关 `security.ip_intel_fetch` 拦），`RefreshGreyLists` 只拉配置里的灰名单（不归开关管）；任务 `ipListsRefresh` 两路都调，一路失败不耽误另一路。
- 节点日志的 `server_id` 只由鉴权拦截器挂到流 ctx 的 logger 上（`grpc/interceptors.go` 的 `authorize`）；`control.go` 的 `withStreamLogger` 只管 req_id，会话层只加 `session_id`，不要再 `With` 一次 server_id。

## 设备窗口与 strict 名单
- 改设备策略（`SetDevicePolicy`）只在 settings 报告值真的变了时 `MarkUsersChanged`；在线设备总览 `OnlineDevices` 只统计 active 订阅。
- 在线统计窗口只读 `settings` 的 `DevicePolicy` / `ValidDeviceWindow`（`service/devices.go`）；strict 超限集合只由任务 `RecheckStrictDevices` 写 Redis `node:devices_strict_set`，`poolRosters` 只读，不在会话里按在线表现算。

## 并发与单进程假设
- `Sessions` 的纪元轮次、`MinRoundGap`（缺省 1s）合并推送；发送队列满则 `ErrSessionOverflow` 断流重连。心跳合写、PG LISTEN 纪元、多实例分流尚未做：会话状态在进程内，按单 `serve` 实例设计。
- 全量名单按 `UsersChunkSize`（450 人，一块编码后不到 32 KB：带 `conn_limit` 时最坏 31184 字节，500 人会到 34634）分块，发送循环逐块现转现发（`wire/convert.go` 的 `UsersFullChunks`），不要改成先转整份再发：gRPC 发送缓冲 32 KB 以上直接占 1 MB 一档，合批对齐后几百条流同时发全量，块大或整份先转就是几百 MB 的瞬时内存（守卫 `TestUsersFullChunkFitsSendBuffer`）。增量上限是另一个常量 `UsersDeltaMax`（5000），增量不分块。
- 建流对齐合批（`service/session_align.go`）：同一时段到达的建流共用一次 `ServerConfigs` + `Rosters`，批串行（同时只有一批读库）、一批一对序号（先配置后名单）；批的 ctx 用 `context.WithoutCancel` 派生，单条流断开不连累同批。`AlignTimeout`（缺省 10s）既是等待者的总时限（到期 `ErrAlignBusy`）也是一批读库的时限；没有并发数参数，不要再加逐流的对齐读。

## 在线升级
- 面板侧的发布包检查、能不能升、任务状态机与 `server_instance_upgrades` 在 fleet 模块（`module-fleet.md`）。node 只管会话那一侧：Hello 时记下 `build_serial`、arch、版本与二进制摘要（只在会话状态里，不落库）、按机器给出会话事实（`Sessions.UpgradeSessions`）、经那台机器的会话排 `Command.upgrade`（`SendUpgrade(服务器, 机器)`）、把 `UpgradeReport` 与 Hello 自报的结果连同机器 id（会话 ctx 里的实例，`instanceOrMain`）交给 fleet（`service/session_upgrade.go`、`service/fleet_port.go`）；每台机器的 Hello 都对账自己的任务，只有主实例写 `servers` 行上的版本与摘要（`session_store.go` 的 `RecordHello`）；任务 `node:upgrade_watch` 仍挂在 node 的 `task/task.go`，调 fleet 标超时。
