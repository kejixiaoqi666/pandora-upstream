---
globs:
  - "panel/frontend/src/admin/screens/nodes/**"
  - "panel/frontend/src/admin/screens/servers/**"
---

# 后台 · 节点与服务器

本文件只放节点与服务器页共用的（总的约定、地区、运行状态与端口）。其余按页面拆在下面几份，改到对应文件时自动加载，也可以直接打开；路由、路由组、权限组与订阅下发在 `screens-admin-nodes-routing.md`：

| 文件 | 管什么（原来这份里的哪几节） |
| --- | --- |
| `screens-admin-nodes-form.md` | 节点协议表单的后端口径（原开头一节） |
| `screens-admin-nodes-list.md` | 「生命周期与服务器」里的新建向导、节点列表、筛选、状态与批量启停 |
| `screens-admin-nodes-detail.md` | 「生命周期与服务器」里的节点详情：页头、概览、协议参数、设置、身份与操作、吊销、绑定 / 改绑 |
| `screens-admin-nodes-servers.md` | 「生命周期与服务器」里的服务器卡片、在线升级、服务器详情、换机、删除、安装令牌，以及服务器详情的机器列表 |
| `screens-admin-nodes-xboard.md` | 节点补齐 Xboard：标签、流量上限、中转、ECH、批量修改 |

生命周期与服务器：

- 节点没有复制、删除与「发布配置」入口（复制与发布配置没有后端接口；没有 `GET v1/servers/:id/nodes`，卡片节点标签取 `GET v1/nodes` 按 server_id 分组），详情里没有「运行信息」区；运行状态只在列表行上标非「运行中」的三种。没有「迁移」，用绑定 / 解绑（见 `screens-admin-nodes-detail.md`）。
- 地区（迁移 00189）：服务器接口给 `region_code` + `city`、节点接口另给 `region_code` + `city`（城市只在服务器与节点同国时有），显示一律用 ui 的 `Region`（旗 + MY 马来西亚，城市与英文名在悬停，认不出「—」）：服务器卡片与详情页头副行、详情右栏「地区」、节点列表行首（名字以国旗 emoji 开头时不画）、节点详情右栏「地区」、绑定弹窗。服务器表单的地区仍是一个文本框，编辑时预填「代码 城市」（`servers/server-form.serverFormFrom`），保存发 `region` 文本由后端识别，认不出回 422 `region`；下拉只能放文字，`bind.serverPickOptions` 写「JP 日本 大阪 · 名称」（core 的 `formatRegion` 加城市）并按它排序；搜索 `filterServers` 搜代码、中文名与城市。
- 权限组卡片（`PoolsTab.tsx`）没绑套餐时写「没有绑定套餐，暂时不服务任何用户」；「新建权限组」「添加服务器」都在 PageActions。

运行状态与端口：

- 节点行与详情的运行状态由 `runtime.ts` 的 `runState` 算：生效失败（回执失败或节点报端口被占、没起来、新配置装不上）→ 降级：用缓存服务 → 暂缓下发 → 待生效 → 运行中；列表只标非「运行中」的。暂缓下发是 `effective_state=pending` 加 `last_apply_failure.phase=held`（面板这边规则集要的数据没备好，Go `configSkipState`），黄色，详情是后端给的原因；诊断列里排在证书警告之后，不给「看服务器」（`diagnose.ts` 按 `HELD_LABEL` 认）。原因码中文化在 `runtimeReasonText`，端口冲突的占用者名字由后端 `runtime_reason_node` 给，前端不按 id 另查
- 节点没有健康分与配置代数（后端没有这些键）：配置是否生效只看 `effective_state`，在「运行状态」里显示（`runtime.ts` 的 `runState`）。
- 节点服务状态只有 draft / active / disabled / retired（没有 draining，draining 只属于服务器与权限组）；转换表 `logic.ts` 的 `EDGES` 与 mock 的 `EDGES` 都照后端 `node_status.go` 的 `nodeServingTransitions`
- 同机端口门禁的 409 带 `fields.server_port`，向导跳回第 2 步标到端口框，详情表单标到端口框
- 新加的运行状态字段在 `schemas.ts` 里带缺省（`catch` / `nullish`）：开发期假后端（`panel/frontend/dev/`）还没有这些字段，补上后可以收紧
