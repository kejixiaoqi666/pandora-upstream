---
globs:
  - "panel/frontend/src/admin/screens/nodes/**"
  - "panel/frontend/src/admin/screens/servers/**"
  - "panel/frontend/src/admin/screens/subscription/**"
---

# 后台 · 节点与服务器

节点协议表单（`NodeForm.tsx` + `logic.ts`）的后端口径，改表单或 PATCH 体前必读：

- `protocol_config` 写入是整体替换（普通键缺席即删除）；读接口按名字在任意深度抹掉敏感键（`password`、`private_key`、`psk`、`mask_password`…，见 `nodes/protocol-form.ts` 的 `REDACTED_KEYS`），PATCH 里缺席的敏感键后端按原路径补回。所以 PATCH 只在协议字段真的改了（或换了协议）才带 `protocol_config`。
- 编辑同一协议时敏感字段留空 = 不改、不带这个键（必填的也不算缺）；选填的敏感字段可点「清空」，保存前确认后显式发 `null`；换协议后端不补旧密钥，必填照常要填。
- 协议 schema 由后端 `GET v1/node-protocol-schemas` 给出（`status` 有 stable 与 experimental）。新建只列 stable（`protocol-form.isSelectable`）；编辑已有节点用 `protocol-form.editableProtocols`：stable 加这个节点自己的实验协议（下拉标「（实验）」，照常能改能存，只改倍率也不会被当成旧协议），别的实验协议不列，后台没有新建实验协议的入口（用户 2026-11-30 定第 26 项按 B）。表单按 `fields`（10-16 起的表单元数据：中文名、`show_if` 条件显示、`advanced` 折叠、`default` 新建预填、`placeholder`、`option_labels`）的顺序渲染，没有 `fields` 时退回 `allowed_properties`；点号路径展开成嵌套对象；422 的 `protocol_config.<键>` 先按路径再按叶子名落回字段。不要在前端硬编码协议字段。
- 隐藏的字段（`show_if` 不满足）不写进 `protocol_config`、不校验必填；「有没有改动」按两次 `toProtocolConfig` 的结果比，只改隐藏字段不算改动。布尔字段表单值是 'true' / 'false'。
- 字段说明来自 schema 的 `hints`（回落、证书目录、REALITY 多值等），不在前端写死；`property_types` 的 `list`（REALITY 的 server_name / short_id）按逗号分隔录入，一个值存字符串、多个存数组。zod 里 `property_types` 是闭合枚举，后端加新类型要同步改 `schemas.ts`，否则整份 schema 解析失败。
- 新建时的默认值来自后端 `default`（`protocol-form.protocolDefaults`）；字段间联动只有一处：`protocol-form.withProtocolDefaults`（VLESS + REALITY + tcp 默认 `xtls-rprx-vision`，离开该组合清掉 Vision）；表单顶部提示在 `protocolNotices`（不加密的 CDN 传输要套 CDN 或 TLS；VMess 裸 tcp 特征明显；VLESS 不加密的裸 tcp 能保存但是明文、只适合可信线路，`VLESS_PLAINTEXT_TCP_NOTICE` 与后端 `vlessPlaintextTCPWarning` 同文）。保存后后端回的 `warnings` 照原文弹出。

生命周期与服务器：

- 10-16 设计稿删掉了节点的复制、删除与「发布配置」入口（复制与发布配置的后端接口 10-21 已删；`GET v1/servers/:id/nodes` 同日删，卡片节点标签取 `GET v1/nodes` 按 server_id 分组），以及详情里的「运行信息」区；运行状态只在列表行上标非「运行中」的三种。旧的「迁移」接口 10-20 已删，换成绑定 / 解绑（见下）。
- 新建节点是三步向导（`NodeCreateWizard.tsx` 的 `NodeCreateWizard`）：协议 → 连接信息（名称、地区、地址、端口、所在服务器、权限组，新建时地区与权限组必填）→ 协议参数；建成草稿后跳到详情「协议参数」。手机（≤639，`form.module.css`）步骤栏改成顶部一排三格、连接信息与协议参数单列（10-21：左侧 200 的步骤栏把 375 下的表单压到约 130 宽，REALITY 参数填不了）。服务器下拉（向导与绑定弹窗共用 `bind.serverPickOptions`）按「地区或名称」中文排序，每项写「地区 · 名称（在役 n/容量 c 个节点）」，没接入的（`enrolled` 为 false）再标「（未接入）」、已退役的置灰（10-21：测试员要往下滚才找到大阪）；端口框下面的提示 `bind.portHint(usedPorts(服务器, 节点列表, 本节点))` 写「同一台服务器上端口先到先得；这台已用 8388、8389，缺省已避开」（没有就写「这台还没有别的节点占端口」，最多列 6 个，多的「等 N 个」）；地址框提示「用户的 App 连这个地址：这台服务器的公网 IP，或解析到它的域名；选了服务器会先填上它的 IP，上线前要填」，选或预选服务器时地址为空、或仍是上次自动填的值，就填这台的公网 IP（`servers/logic.serverPublicIp`：IPv4 优先，没有用 IPv6；手改过的不覆盖）；权限组下拉给没绑套餐的（`plan_names` 空）标「· 没绑套餐，暂不服务用户」，两个 hint 随所选写下一步。服务器那句与建成后的 toast（`NodesTab` 的 `onCreated`）共用 `servers/logic.serverLink`（列表没取到 unknown / 没接入 unenrolled / 接入但从没心跳 never / 心跳断了 offline / 在线 online；ready 看 `heartbeat_online`，其余按 `last_heartbeat_at` 90 秒判），文案在 `servers/logic.wizardServerHint` / `nodeCreatedToast`：只有没接入才叫去签发安装令牌，在线的说可以直接上线，列表没到不猜。「生成密钥对」（REALITY）经 `protocol-form.withRealityKeypair` 写回：私钥公钥换新，short_id 已填就保留、空着才用生成的（向导与编辑表单共用）。列表地址带 `?new=<服务器 id>` 时自动打开向导并预选这台（服务器页的安装弹窗与草稿卡片的「新建节点」这样跳），关掉或建成后把 `new` 从地址去掉。编辑时 NodeForm 不再有权限组（`validateBasic` 只在新建时要求权限组）。10-21（ux-review 第 2 轮）：选中或预选服务器、且端口没手改过时，端口取 `bind.freePort(服务器, 节点列表)`（443、8443、2053、2083、2087、2096、10443 里第一个这台没人用的，都占了从 20000 往上找；列表只到一页，漏判的由后端 409 兜底）；动过任何内容后关闭（右上角、遮罩、Esc、「取消」）先确认「放弃这个节点？」，没动过直接关；进第 3 步时 REALITY 可见且私钥为空，自动调一次 reality-keypair（每开一次向导只自动一次，失败静默，仍可手点）。协议缺省在后端 schema：SS 加密方式 aes-256-gcm、REALITY 目标站 www.apple.com:443 与 SNI www.apple.com（`protocol/schema_form.go`）。
- 节点可以不绑服务器（用户 2026-10-20 定）：向导的服务器下拉缺省「暂不绑定」（`Select` 的 `emptyOption`，说明 `logic.UNBOUND_HINT`）；`validateBasic(b, creating, live)` 选了服务器才要端口、在役（live）才要地址；`createBody` 没选服务器 / 没填端口时不带这两个键，`patchBody` 不发空端口。
- 节点详情是整页（`NodeDetailPage.tsx`，kit `DetailPage`；外框 `DETAIL_ROUTES` 已登记 `nodes:nodes`），4 个页签 概览 / 协议参数 / 设置 / 身份与操作（`DETAIL_TABS`；「设置」10-21 由「路由与流量」改名，地址段仍是 `settings`），地址 `/nodes/nodes/<id>/<metrics|proto|settings|ops>`；`index.tsx` 按 `rest[0]` 分发到列表或详情。数据以 `useNodeDetail` 为主，列表缓存里有这一行时先拿来秒出，404 交给 QueryView。返回链接与切页签都带上列表的查询串（筛选不丢）。
- 页头：地区码 + 名称 + StatusDot，副行 地址 · 协议 · 服务器；右侧上线 / 停用（`NodeOps.tsx` 的 `NodeHeaderAction`，停用要确认）。右栏 SideFacts 六项：服务器（链到服务器详情）、地区（ui 的 `Region`，城市取接口的 `city`）、权限组、是否下发、本周期用量、运行状态（`runState`）。样稿的「内核」后端没有，不显示。
- 概览是 4 格指标加近 24 小时带宽曲线（探针数据，Mbps）。按本地整点分 24 桶，每桶带开始时刻（`bandwidth.bandwidthBuckets` → `{ start, mbps }`）；横轴是第 0/6/12/18/23 桶的整点（`bandwidthAxis`，绝对定位）；悬停读「昨天 23:00–24:00 · N Mbps」（`bucketRangeLabel`），标题「峰值 393.1 Mbps · 昨天 23:00」（`bandwidthPeakLabel`），日子说法只有今天 / 昨天 / M月D日。
- 「在线用户」格与列表「在线」列都用 `logic.onlineUsersView`：离线节点 `online_users` 还大于 0 时写「—」加小字「离线前 N 人在线」。只用现有字段：`online_users` 是设备识别窗口（缺省 5 分钟）内见过的人数，离线后过了窗口就降到 0、提示随之消失，不新做后端。
- 「协议参数」是只读键值摘要（`protocol-form.protocolSummary`：按后端 schema 的中文名与 `option_labels` 生成，敏感字段写「不回显」，隐藏字段不列），「编辑」开 760 弹窗装 NodeForm（`NodeProtocol.tsx`）；弹窗里有未保存修改时关闭要确认（NodeForm 的 `onDirtyChange`）。
- 「设置」是三块只读摘要（路由 / 流量与标签 / 访问，`NodeSettings.tsx`），「编辑」各开一个弹窗装现成的编辑器（`NodeRouting`、`NodeTraffic`、`NodeAccess`）。权限组选择在「访问」弹窗里单独保存（`NodePoolSection`，PATCH 只带 `row_version` 与 `pool_id`）；ECH 也在「访问」。
- 「身份与操作」：`NodeIdentity`（kit KvList + CopyButton）+「所在服务器」（未绑：绑定服务器；已绑：改绑 + DangerRow 解绑，确认框）+ DangerRow 吊销身份 / 退役（确认框）。退役后留在详情页显示已退役，文案「退役后不可恢复」，不写「可以删除」。
- 吊销身份吊销的是整台服务器（后端 `RevokeNodeIdentity` → `revokeServerIdentities`）：入口叫「吊销服务器身份」，文案由 `logic.revokeScope` 写出服务器名、同机未下线的节点（最多列 3 个名字）和在线人数，列表没加载时写「所有节点」。节点页的高风险操作（吊销、删除、解绑、删除中转、移除伪装域名、轮换 / 停用 ECH、重置用量、发布路由、批量显示 / 隐藏）一律 `ConfirmModal tone="danger"`，后台外框把它换成长按；放弃未保存的输入不算高风险，用普通确认。守卫 `tests/high-risk-confirm.test.ts`。
- 绑定 / 改绑弹窗选服务器 + 端口，`POST v1/nodes/:id/bind`（`bind.validateBind`、`bindBody`）；弹窗与新建向导的服务器下拉都经 `bind.serverPickOptions` 置灰已退役的（与后端 `lockServerForNodes` 同口径：只拒已退役，容量满靠 409）；端口冲突 / 容量满的 409 标到表单；解绑 `POST v1/nodes/:id/unbind`。能不能操作只看后端 `movable`（草稿或停用）经 `bind.bindBlock`，在役置灰写「节点在役，先停用再改绑 / 解绑」。没绑服务器时页头「上线节点」置灰（`logic.activateBlock`），右栏服务器写「未绑定 · 去绑定」链到「身份与操作」并带 `bind=1`（NodeOps 挂载时没绑且能操作就直接打开绑定弹窗，再用 replace 把 `bind` 从地址去掉），列表服务器列写「未绑定」。绑定弹窗：选或换服务器时、端口没手改过就取 `freePort(服务器, 节点列表, 本节点)`，改绑打开时端口仍是当前端口；选了服务器后下面一行灰字「这台服务器：<地区> · 这个节点：<地区>」（两处都是 ui 的 `Region`），只给信息不拦。上线成功的 toast 写影响范围：池绑了套餐时「权限组「名」绑定的套餐（最多 3 个，多了「等 N 个」）的用户更新订阅后就能用到这条线路」，否则原文。
- 节点列表的列（12-06 做减法）：勾选 | 节点（名称 + 灰字「协议 · 服务器（· 独立售卖）」）| 权限组（纯文字）| 在线 | 24h 流量 | 显示开关 | 状态 | ⋯。状态与诊断是一格（`diagnose.ts` 的 `lineStatus`：没问题写「在线」，有问题写问题本身加下一步，离线照旧叫「离线」，隐藏的留空，开关已经说了；没绑服务器、开关灰着的写「未绑定服务器 · 去绑定 →」，一下打开绑定弹窗）；行首地区按 `logic.regionLead`：名称里写了国旗或中文地区名只画旗，否则画完整 Region。行里不再画标签、ECH、地址、中转数、设备数、本周期用量：标签靠标签筛选找、详情「设置」里看，地址能搜、在名称的悬停与详情页头，设备数与本周期用量在对应数字的悬停里。没有「详情」按钮：整行可点（点到勾选框、开关、菜单、链接不跳），「⋯」第一项是「打开详情」。搜索也认中文地区名（本地模式并进 `filterNodes`，服务端模式经 `serverSearchTerm` 把整词地区名换成代码，后端只认代码）。
- 节点列表一次取 1000 条并总带 `include_retired=1`：「全部」里藏掉已退役是前端筛选的事，刚退役的节点详情页还要能继续显示。
- 列表的筛选 `f`、搜索 `q`、标签 `tag` 都在地址查询串里（`logic.parseNodeFilter`；`f=cert` 是仪表盘「证书要处理」链过来的筛选：不是新的筛选项，筛选栏多一个可清除的「证书异常 ×」chip，本地模式走 `logic.certAttention`（与后端 `CertAttention*Cond` 同口径：在役、报过证书状态、失败或 IP 2 天 / 域名 14 天内到期），服务端模式原样传 `state=cert`，空状态「没有证书要处理的节点」；replace 回写，搜索框本地状态 + 300ms 防抖写回）；勾选后实心 BulkBar（kit）替换筛选行；标签筛选是 Menu；筛选是 `FilterTabs`，只有「离线」带数（`logic.nodeCounts`，设计规范第 6 节不放总数），超过一页走服务端分页时不带数、表尾是 `<Pager inline>`；排序模式在「完成排序」旁写「用户订阅里按这个顺序排」；「新建节点」在 PageActions；≤639 次要列隐藏，名称下折一行摘要。
- 节点只有 `serving_status` 一个状态（接口里没有 `status`）。草稿节点用详情页头「上线节点」（activate）一步推到 active 并让服务器就绪（服务器没就绪也能用）；草稿时「启用」置灰并指向「上线」。停用后再恢复用「启用」（要求服务器已就绪）。
- 节点是否下发给用户直接显示后端的 `delivered_to_users` / `delivery_note`（无池节点不服务任何用户），不要按 `pool_id` 另判；说明是完整句子（多数自带「不下发」），详情右栏原样显示，不加前缀。在下发但说明非空（心跳超时仍下发）时用警示色显示说明，不写「正在下发给用户」。
- 批量启停整批有一条非法后端就整批 409，所以只提交能转的，其余计数告诉管理员（`batchPlan`）。
- 地区（迁移 00189）：服务器接口给 `region_code` + `city`、节点接口另给 `region_code` + `city`（城市只在服务器与节点同国时有），显示一律用 ui 的 `Region`（旗 + MY 马来西亚，城市与英文名在悬停，认不出「—」）：服务器卡片与详情页头副行、详情右栏「地区」、节点列表行首（名字以国旗 emoji 开头时不画）、节点详情右栏「地区」、绑定弹窗。服务器表单的地区仍是一个文本框，编辑时预填「代码 城市」（`servers/server-form.serverFormFrom`），保存发 `region` 文本由后端识别，认不出回 422 `region`；下拉只能放文字，`bind.serverPickOptions` 写「JP 日本 大阪 · 名称」（core 的 `formatRegion` 加城市）并按它排序；搜索 `filterServers` 搜代码、中文名与城市。
- 服务器卡片（`ServersTab.tsx`）：头是 StatusDot 包等宽名称、非 ready 跟状态 Tag、右上角 IconButton「…」进详情；副行是 `Region` 加 IP · agent 版本（`servers/logic.serverSubtitle` 不含地区）；`status_reason` 与心跳过期提示来自 `servers/logic.serverNotes`；删除是次要按钮，不能删时禁用并在 title 说明原因（`infra.serverDeleteBlock`）。
- 在线升级（10-20）：卡片副行照旧带 agent 版本，行里不挂「可升级」（12-06：发版后几乎每行都是），能升级的只在筛选「可升级 N」与页顶一条 kit `StatusBanner`「N 台可升级到 vX」+「一键升级」里说（一次最多 `UPGRADE_BATCH_MAX` 台）；`serial_not_newer`（节点端没变）与 `up_to_date` 一样不提示；可升级的行最前面出勾选框（只在 `upgrade.available` 且列表里有目标版本时）；勾选后 kit BulkBar 替换顶部说明，动作「升级到 vX（N 台）」→ ConfirmModal「开始升级」（`tone="danger"`，后台是长按，「一键升级」同一个确认框），文案 `servers/upgrade.upgradeConfirmBody`（会重启这些服务器上的全部节点、3 分钟连不上自动装回旧版、整个过程约几分钟）。勾选集合每次渲染经 `pruneUpgradePicks` 去掉已不能升的。`POST v1/servers/upgrade` 带幂等键（`useUpgradeServers`），结果逐台 toast（`upgradeResultToast`）。不能升且原因值得说时（不是未就绪、离线、已最新、升级中）卡片 note 写「不能在线升级：…」（`upgradeBlockNote`）；最近一次升级状态行 `lastUpgradeLine`（已升级超过 24 小时不显示），详情右栏「最近一次升级」用 `lastUpgradeDetail` 加时间。原因码中文表 `UPGRADE_REASON_TEXT` 与后端同一张，`servers/upgrade.test.ts` 逐码钉住。详情页不做升级按钮。
- 服务器详情是整页 `/nodes/servers/<id>`（`ServerDetailPage.tsx`）：页头名称 + 状态，副行同卡片；主栏占用（没数据时 `servers/logic.meterEmptyText`：没接入「装好 agent 后这里显示占用」，已接入「还没收到占用数据：agent 每分钟上报一次，稍后再看」；卡片同口径）与这台服务器上的节点（用节点列表按 `server_id` 过滤，`servers/logic.serverNodeLines`，没有就「没有在役节点」）；右栏键值（含 `status_reason`、心跳）；改名称 / 容量 / 备注照旧弹窗；退役与删除用 DangerRow（不能删时禁用说明）。
- 服务器只有 draft / ready / draining / maintenance / retired 五态；卡片「标记维护」发 `draining`（显示「维护中」），maintenance 是进一步停机；草稿没有「投入服务」快捷按钮（后端进 ready 要有在役节点，草稿在节点「上线」时自动投入服务），改写一句下一步 `servers/logic.serverNextStep`：没接入「还没接入：签发安装令牌，在机器上用 root 执行」，已接入且 90 秒内有心跳「已接入：新建节点或把节点绑到这台，节点上线时这台自动投入服务」，另有心跳断了 / 从没心跳两句；草稿的心跳按 `last_heartbeat_at` 自己判（后端 `heartbeat_online` 只对 ready 为真）。没接入的草稿「安装令牌」是主按钮，已接入的草稿多一个「新建节点」。服务器详情页头的动作与卡片一致（快捷状态、安装令牌、新建节点、编辑）。退役要先标记维护；`servers/logic.ts` 与 mock 的状态边表照后端 `serverStatusTransitions` 原样写，`servers/logic.test.ts` 逐边钉住。
- 更换机器弹窗（`ServerCutoverModal.tsx`，纯函数在 `server-cutover.ts`）：选目标机器与要切的节点；选了目标后，目标以外身份仍有效的机器列在「旧机器」一段（`cutoverRevokeCandidates`），说明「切换后吊销这台机器的接入身份（它上面的节点会立即断开，验收前想留着回滚就别勾）」，勾上的随请求发 `revoke_instance_ids`。默认不勾，由运营按需勾选（`cutoverRevokeIds` 只认勾上的、且仍在候选里的）：吊销不可撤回，验收失败时还要能切回旧机器；底部提示与成功 toast 随有没有勾选换说法。
- 服务器删除只许草稿或已退役；名下节点不拒绝而是级联静默（身份吊销、摘掉 `server_id`），文案按此改写了设计稿的「先迁移或删除」。
- 安装令牌固定传 `ttl_minutes: 30`（后端缺省 20）。
- 叫法（10-21 统一）：后台签发的是「安装令牌」（动作一律说「签发安装令牌」，按钮「安装令牌」「添加并签发安装令牌」），在机器上用 root 执行的是「安装命令」（令牌就在命令里）；不说「生成安装命令」「注册」。Go 的 `serverNotEnrolledMsg` 与假后端副本同一说法。
- 添加服务器弹窗顶部写「不用填 IP：机器接入后，地区、IP、系统与规格会自动回填。」（10-21 测试员以为漏了 IP 栏），页脚只留重新验证一句；服务器卡片「在役 N / 容量 M」悬停解释两个数。
- 权限组卡片（`PoolsTab.tsx`）没绑套餐时写「没有绑定套餐，暂时不服务任何用户」；「新建权限组」「添加服务器」都在 PageActions。
- 签安装令牌在服务器卡片与服务器详情页头（`server-actions.ts` 的 `useIssueServerToken`，`v1/servers/:id/bootstrap-token`），签好后弹安装弹窗（`InstallModal.tsx`；第 1 步一条安装命令，自动换行不横向滚动，令牌就在命令里、脚本不另要；第 2 步「新建节点（预选这台）」跳 `?new=`；关闭即不再显示，别再加「粘贴令牌」那一步）；节点详情「身份与操作」只显示节点 ID、身份、证书指纹（`identity.fingerprint_sha256`）与服务器待用令牌数，不签发令牌、没有单节点令牌（10-14 删了 `v1/nodes/bootstrap-token` 与 UniProxy 服务端令牌）。

运行状态与端口：

- 节点行与详情的运行状态由 `runtime.ts` 的 `runState` 算：生效失败（回执失败或节点报端口被占、没起来、新配置装不上）→ 降级：用缓存服务 → 暂缓下发 → 待生效 → 运行中；列表只标非「运行中」的。暂缓下发是 `effective_state=pending` 加 `last_apply_failure.phase=held`（面板这边规则集要的数据没备好，Go `configSkipState`），黄色，详情是后端给的原因；诊断列里排在证书警告之后，不给「看服务器」（`diagnose.ts` 按 `HELD_LABEL` 认）。原因码中文化在 `runtimeReasonText`，端口冲突的占用者名字由后端 `runtime_reason_node` 给，前端不按 id 另查
- 节点没有健康分与配置代数（后端已删这些恒 null 的键）：配置是否生效只看 `effective_state`，在「运行状态」里显示（`runtime.ts` 的 `runState`）。
- 节点服务状态只有 draft / active / disabled / retired（没有 draining，draining 只属于服务器与权限组）；转换表 `logic.ts` 的 `EDGES` 与 mock 的 `EDGES` 都照后端 `node_status.go` 的 `nodeServingTransitions`
- 同机端口门禁的 409 带 `fields.server_port`，向导跳回第 2 步标到端口框，详情表单标到端口框
- 新加的运行状态字段在 `schemas.ts` 里带缺省（`catch` / `nullish`）：开发期假后端（`panel/frontend/dev/`）还没有这些字段，补上后可以收紧

节点补齐 Xboard（迁移 00045；后端口径见 `module-node.md` 的同名一节）：

- 校验与上限照后端写在 `xb.ts`（标签 10 个 × 16 字、时段 12 段、重置日 1–31、批量 100、中转 20），文案与后端逐字相同，`xb.test.ts` 钉住；后端改了这里一起改。
- 详情「流量与标签」（`NodeTraffic.tsx`）一次 PATCH 只带改了的字段：标签整体替换、`traffic_limit_bytes` / `traffic_reset_day` 给 `null` 是清空、时段整体替换。上限输入按 GiB（1024³），倍率按输入原文存成编辑稿（`RateRangeDraft`），提交前转回。
- 手动重置用量、批量修改、ECH 开启/轮换带幂等键；ECH 停用不带。
- 中转（「中转与 ECH」页）只有名称、地址、端口、SNI、Host、启用、排序；其余继承父节点，不占端口、不下发配置。列表接口返回 `{ relays, sni_hint }`，`sni_hint` 非空时显示在说明下方和 SNI 输入框的提示里（REALITY 父节点只能填 server_names 之一，IP 地址父节点要填 SNI）。与「路由」页的链式出站是两回事，界面上的说明不要混写。
- ECH 能不能开以后端 `GET v1/nodes/{id}/ech` 的 `supported` / `unsupported_reason` 为准，前端不按协议另判；轮换后旧钥再下发 7 天（`retired_keys`）。停用的确认框写明会删光全部密钥、拿旧订阅的客户端在重新拉取前连不上。
- 列表行的标签、本周期用量、中转条数、ECH 在 `NODE_LINE_FIELDS` 里，靠 react-query 的结构共享保持引用；超限（`traffic.exceeded_at`）标「超限」代替「不下发」，原因文案仍取后端 `delivery_note`。
- 标签只在后台用（列表筛选、批量修改），用户端与订阅都不显示（用户 2026-10-14 定）；中转没有自己的标签，界面上不说「继承标签」。
- 标签筛选精确、区分大小写（与后端 `tags @> [tag]` 一致），搜索词不搜标签（与服务端 `q` 同一组字段）；超过一页时 `tag` 交给服务端。
- 批量修改（`NodeBatchEdit.tsx`）每项勾选才进 `set`；后端整批一个事务，出错文案已带节点名，原样 toast。
- 服务器详情的机器列表（`ServerInstances.tsx`）：在线机器的附加行依次是节点汇总与证书到期、缺的能力、出站组健康（`servers/upgrade.ts` 的 `groupHealthLines`：按组汇总心跳里的 `outbound_groups`，同一成员任一节点报不通就算不通、保持先后；全部正常只写一句，有不通的展开写明哪个组哪个成员被跳过）。离线机器不显示这些行。健康只来自节点端的主动探测，界面不写「延迟」之类没有的数据。
