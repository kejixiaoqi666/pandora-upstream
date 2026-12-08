---
globs:
  - "panel/internal/module/node/**"
---

# 节点模块：编排、下发与会话

节点授权、删节点与删服务器的退款预检、流量入账与链式倍率的改动先逐条对照 `money-checklist.md`（动钱代码自查清单）。本文件里同类的零散说法照旧有效。

这份只放全模块共用的下发纪元。其余按子领域放在下面几份，改到对应代码时自动加载；要用到某一节而它没加载时，直接打开那份。协议定义与校验在 `module-node-protocol.md`。

| 文件 | 管什么（原来这份里的哪几节） |
|---|---|
| `module-node-session.md` | 通道与装配、设备窗口与 strict 名单、并发与单进程假设、在线升级 |
| `module-node-delivery.md` | 名单与线路资格、订阅线路缓存、订阅线路的能力门 |
| `module-node-routing.md` | 生效路由与配置文档：合并、出站组、出站源 IP、分流规则审计、降级门、跳过门、`app_protocol` |
| `module-node-rulesets.md` | 分流规则集（国家网段、域名表、暂缓与跳过） |
| `module-node-xboard.md` | 节点补齐 Xboard：标签、每周期流量上限与清零、时段倍率、中转、ECH、批量修改 |
| `module-node-inventory.md` | Shadowsocks 2022 服务端身份密钥、同机端口、节点与服务器的绑定、服务状态与运行态 |
| `module-node-region.md` | 服务器地区（规整、后台写、接入时回填） |
| `module-node-traffic.md` | 流量上报、链式成员线路计费、链式组的路由组 |
| `module-node-lifecycle.md` | 删节点、删服务器、删权限组、发布检查的提示 |
| `module-node-ops.md` | 数据巡检、保留期 |

## 下发纪元（Redis）
- 会影响名单的写：事务里 `MarkUsersChanged`；会影响节点配置文档的写：`MarkConfigChanged`（`service/epoch.go`）。提交后 `INCR node:users_epoch` / `node:config_epoch` 并 `PUBLISH node:changed`；丢通知时 `EpochPoll`（缺省 5s）与 `FullResync`（缺省 15s）兜底（`service/session.go`）。
- 订阅侧影响名单的事实经 `SubscriptionsChanged` 直接 bump，不经过 `MarkUsersChanged` 登记（`epoch.go`）。
- 改协议/端口/路由/删除等具体入口以代码里是否调 `MarkConfigChanged` / `MarkUsersChanged` 为准；`PatchNode`（事务内主体是 `patchNodeTx`，批量修改复用它）只在 `protocolChanged` 时推配置纪元、换池推名单纪元、超限标记变了两个都推，每次都 `MarkLinesChanged`（`service/nodes.go`）。
- 只影响订阅线路、不影响节点端配置与名单的写（中转、标签、倍率）用 `MarkLinesChanged`：提交后只清本进程的线路缓存，不推纪元（`epoch.go`）。
