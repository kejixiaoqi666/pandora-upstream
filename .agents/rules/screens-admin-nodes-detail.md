---
globs:
  - "panel/frontend/src/admin/screens/nodes/NodeDetailPage.tsx"
  - "panel/frontend/src/admin/screens/nodes/NodeOps.tsx"
  - "panel/frontend/src/admin/screens/nodes/NodeSettings.tsx"
  - "panel/frontend/src/admin/screens/nodes/NodeIdentity.tsx"
  - "panel/frontend/src/admin/screens/nodes/NodeMonitor.tsx"
  - "panel/frontend/src/admin/screens/nodes/NodeProtocol*"
  - "panel/frontend/src/admin/screens/nodes/NodeAccess.tsx"
  - "panel/frontend/src/admin/screens/nodes/bandwidth*"
  - "panel/frontend/src/admin/screens/nodes/detail.module.css"
  - "panel/frontend/src/admin/screens/nodes/bind.ts"
  - "panel/frontend/src/admin/screens/nodes/logic.ts"
  - "panel/frontend/src/admin/screens/nodes/index.tsx"
---

# 后台 · 节点详情

节点与服务器页的总则在 `screens-admin-nodes.md`。

生命周期与服务器（节点详情）：

- 节点详情是整页（`NodeDetailPage.tsx`，kit `DetailPage`；外框 `DETAIL_ROUTES` 已登记 `nodes:nodes`），4 个页签 概览 / 协议参数 / 设置 / 身份与操作（`DETAIL_TABS`；「设置」的地址段是 `settings`），地址 `/nodes/nodes/<id>/<metrics|proto|settings|ops>`；`index.tsx` 按 `rest[0]` 分发到列表或详情。数据以 `useNodeDetail` 为主，列表缓存里有这一行时先拿来秒出，404 交给 QueryView。返回链接与切页签都带上列表的查询串（筛选不丢）。
- 页头：地区码 + 名称 + StatusDot，副行 地址 · 协议 · 服务器；右侧上线 / 停用（`NodeOps.tsx` 的 `NodeHeaderAction`，停用要确认）。右栏 SideFacts 六项：服务器（链到服务器详情）、地区（ui 的 `Region`，城市取接口的 `city`）、权限组、是否下发、本周期用量、运行状态（`runState`）。样稿的「内核」后端没有，不显示。
- 概览是 4 格指标加近 24 小时带宽曲线（探针数据，Mbps）。按本地整点分 24 桶，每桶带开始时刻（`bandwidth.bandwidthBuckets` → `{ start, mbps }`）；横轴是第 0/6/12/18/23 桶的整点（`bandwidthAxis`，绝对定位）；悬停读「昨天 23:00–24:00 · N Mbps」（`bucketRangeLabel`），标题「峰值 393.1 Mbps · 昨天 23:00」（`bandwidthPeakLabel`），日子说法只有今天 / 昨天 / M月D日。
- 「在线用户」格与列表「在线」列都用 `logic.onlineUsersView`：离线节点 `online_users` 还大于 0 时写「—」加小字「离线前 N 人在线」。只用现有字段：`online_users` 是设备识别窗口（缺省 5 分钟）内见过的人数，离线后过了窗口就降到 0、提示随之消失，不新做后端。
- 「协议参数」是只读键值摘要（`protocol-form.protocolSummary`：按后端 schema 的中文名与 `option_labels` 生成，敏感字段写「不回显」，隐藏字段不列），「编辑」开 760 弹窗装 NodeForm（`NodeProtocol.tsx`）；弹窗里有未保存修改时关闭要确认（NodeForm 的 `onDirtyChange`）。
- 「设置」是三块只读摘要（路由 / 流量与标签 / 访问，`NodeSettings.tsx`），「编辑」各开一个弹窗装现成的编辑器（`NodeRouting`、`NodeTraffic`、`NodeAccess`）。权限组选择在「访问」弹窗里单独保存（`NodePoolSection`，PATCH 只带 `row_version` 与 `pool_id`）；ECH 也在「访问」。
- 「身份与操作」：`NodeIdentity`（kit KvList + CopyButton）+「所在服务器」（未绑：绑定服务器；已绑：改绑 + DangerRow 解绑，确认框）+ DangerRow 吊销身份 / 退役（确认框）。退役后留在详情页显示已退役，文案「退役后不可恢复」，不写「可以删除」。
- 吊销身份吊销的是整台服务器（后端 `RevokeNodeIdentity` → `revokeServerIdentities`）：入口叫「吊销服务器身份」，文案由 `logic.revokeScope` 写出服务器名、同机未下线的节点（最多列 3 个名字）和在线人数，列表没加载时写「所有节点」。节点页的高风险操作（吊销、删除、解绑、删除中转、移除伪装域名、轮换 / 停用 ECH、重置用量、发布路由、批量显示 / 隐藏）一律 `ConfirmModal tone="danger"`，后台外框把它换成长按；放弃未保存的输入不算高风险，用普通确认。守卫 `tests/high-risk-confirm.test.ts`。
- 绑定 / 改绑弹窗选服务器 + 端口，`POST v1/nodes/:id/bind`（`bind.validateBind`、`bindBody`）；弹窗与新建向导的服务器下拉都经 `bind.serverPickOptions` 置灰已退役的（与后端 `lockServerForNodes` 同口径：只拒已退役，容量满靠 409）；端口冲突 / 容量满的 409 标到表单；解绑 `POST v1/nodes/:id/unbind`。能不能操作只看后端 `movable`（草稿或停用）经 `bind.bindBlock`，在役置灰写「节点在役，先停用再改绑 / 解绑」。没绑服务器时页头「上线节点」置灰（`logic.activateBlock`），右栏服务器写「未绑定 · 去绑定」链到「身份与操作」并带 `bind=1`（NodeOps 挂载时没绑且能操作就直接打开绑定弹窗，再用 replace 把 `bind` 从地址去掉），列表服务器列写「未绑定」。绑定弹窗：选或换服务器时、端口没手改过就取 `freePort(服务器, 节点列表, 本节点)`，改绑打开时端口仍是当前端口；选了服务器后下面一行灰字「这台服务器：<地区> · 这个节点：<地区>」（两处都是 ui 的 `Region`），只给信息不拦。上线成功的 toast 写影响范围：池绑了套餐时「权限组「名」绑定的套餐（最多 3 个，多了「等 N 个」）的用户更新订阅后就能用到这条线路」，否则原文。
