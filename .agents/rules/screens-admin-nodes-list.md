---
globs:
  - "panel/frontend/src/admin/screens/nodes/NodesTab*"
  - "panel/frontend/src/admin/screens/nodes/NodeLine.tsx"
  - "panel/frontend/src/admin/screens/nodes/NodeCreateWizard.tsx"
  - "panel/frontend/src/admin/screens/nodes/diagnose*"
  - "panel/frontend/src/admin/screens/nodes/logic.ts"
  - "panel/frontend/src/admin/screens/nodes/nodes.test.ts"
  - "panel/frontend/src/admin/screens/nodes/nodes.module.css"
  - "panel/frontend/src/admin/screens/nodes/form.module.css"
  - "panel/frontend/src/admin/screens/nodes/bind.ts"
  - "panel/frontend/src/admin/screens/nodes/basic-form*"
  - "panel/frontend/src/admin/screens/nodes/row-toggle*"
  - "panel/frontend/src/admin/screens/nodes/index.tsx"
  - "panel/frontend/src/admin/screens/nodes/queries.ts"
  - "panel/frontend/src/admin/screens/servers/logic.ts"
  - "panel/frontend/src/admin/screens/servers/logic.test.ts"
---

# 后台 · 节点列表与新建向导

节点与服务器页的总则在 `screens-admin-nodes.md`。

生命周期与服务器（新建与列表）：

- 新建节点是三步向导（`NodeCreateWizard.tsx` 的 `NodeCreateWizard`）：协议 → 连接信息（名称、地区、地址、端口、所在服务器、权限组，新建时地区与权限组必填）→ 协议参数；建成草稿后跳到详情「协议参数」。手机（≤639，`form.module.css`）步骤栏改成顶部一排三格、连接信息与协议参数单列（左侧 200 的步骤栏会把 375 下的表单压到约 130 宽，REALITY 参数填不了）。服务器下拉（向导与绑定弹窗共用 `bind.serverPickOptions`）按「地区或名称」中文排序，每项写「地区 · 名称（在役 n/容量 c 个节点）」，没接入的（`enrolled` 为 false）再标「（未接入）」、已退役的置灰；端口框下面的提示 `bind.portHint(usedPorts(服务器, 节点列表, 本节点))` 写「同一台服务器上端口先到先得；这台已用 8388、8389，缺省已避开」（没有就写「这台还没有别的节点占端口」，最多列 6 个，多的「等 N 个」）；地址框提示「用户的 App 连这个地址：这台服务器的公网 IP，或解析到它的域名；选了服务器会先填上它的 IP，上线前要填」，选或预选服务器时地址为空、或仍是上次自动填的值，就填这台的公网 IP（`servers/logic.serverPublicIp`：IPv4 优先，没有用 IPv6；手改过的不覆盖）；权限组下拉给没绑套餐的（`plan_names` 空）标「· 没绑套餐，暂不服务用户」，两个 hint 随所选写下一步。服务器那句与建成后的 toast（`NodesTab` 的 `onCreated`）共用 `servers/logic.serverLink`（列表没取到 unknown / 没接入 unenrolled / 接入但从没心跳 never / 心跳断了 offline / 在线 online；ready 看 `heartbeat_online`，其余按 `last_heartbeat_at` 90 秒判），文案在 `servers/logic.wizardServerHint` / `nodeCreatedToast`：只有没接入才叫去签发安装令牌，在线的说可以直接上线，列表没到不猜。「生成密钥对」（REALITY）经 `protocol-form.withRealityKeypair` 写回：私钥公钥换新，short_id 已填就保留、空着才用生成的（向导与编辑表单共用）。列表地址带 `?new=<服务器 id>` 时自动打开向导并预选这台（服务器页的安装弹窗与草稿卡片的「新建节点」这样跳），关掉或建成后把 `new` 从地址去掉。编辑时 NodeForm 不含权限组（`validateBasic` 只在新建时要求权限组）。选中或预选服务器、且端口没手改过时，端口取 `bind.freePort(服务器, 节点列表)`（443、8443、2053、2083、2087、2096、10443 里第一个这台没人用的，都占了从 20000 往上找；列表只到一页，漏判的由后端 409 兜底）；动过任何内容后关闭（右上角、遮罩、Esc、「取消」）先确认「放弃这个节点？」，没动过直接关；进第 3 步时 REALITY 可见且私钥为空，自动调一次 reality-keypair（每开一次向导只自动一次，失败静默，仍可手点）。协议缺省在后端 schema：SS 加密方式 aes-256-gcm、REALITY 目标站 www.apple.com:443 与 SNI www.apple.com（`protocol/schema_form.go`）。
- 节点可以不绑服务器（用户 10-20 定）：向导的服务器下拉缺省「暂不绑定」（`Select` 的 `emptyOption`，说明 `logic.UNBOUND_HINT`）；`validateBasic(b, creating, live)` 选了服务器才要端口、在役（live）才要地址；`createBody` 没选服务器 / 没填端口时不带这两个键，`patchBody` 不发空端口。
- 节点列表的列：勾选 | 节点（名称 + 灰字「协议 · 服务器（· 独立售卖）」）| 权限组（纯文字）| 在线 | 24h 流量 | 显示开关 | 状态 | ⋯。状态与诊断是一格（`diagnose.ts` 的 `lineStatus`：没问题写「在线」，有问题写问题本身加下一步，离线照旧叫「离线」，隐藏的留空，开关已经说了；没绑服务器、开关灰着的写「未绑定服务器 · 去绑定 →」，一下打开绑定弹窗）；行首地区按 `logic.regionLead`：名称里写了国旗或中文地区名只画旗，否则画完整 Region。行里不画标签、ECH、地址、中转数、设备数、本周期用量：标签靠标签筛选找、详情「设置」里看，地址能搜、在名称的悬停与详情页头，设备数与本周期用量在对应数字的悬停里。没有「详情」按钮：整行可点（点到勾选框、开关、菜单、链接不跳），「⋯」第一项是「打开详情」。搜索也认中文地区名（本地模式并进 `filterNodes`，服务端模式经 `serverSearchTerm` 把整词地区名换成代码，后端只认代码）。
- 节点列表一次取 1000 条并总带 `include_retired=1`：「全部」里藏掉已退役是前端筛选的事，刚退役的节点详情页还要能继续显示。
- 列表的筛选 `f`、搜索 `q`、标签 `tag` 都在地址查询串里（`logic.parseNodeFilter`；`f=cert` 是仪表盘「证书要处理」链过来的筛选：不是新的筛选项，筛选栏多一个可清除的「证书异常 ×」chip，本地模式走 `logic.certAttention`（与后端 `CertAttention*Cond` 同口径：在役、报过证书状态、失败或 IP 2 天 / 域名 14 天内到期），服务端模式原样传 `state=cert`，空状态「没有证书要处理的节点」；replace 回写，搜索框本地状态 + 300ms 防抖写回）；勾选后实心 BulkBar（kit）替换筛选行；标签筛选是 Menu；筛选是 `FilterTabs`，只有「离线」带数（`logic.nodeCounts`，设计规范第 6 节不放总数），超过一页走服务端分页时不带数、表尾是 `<Pager inline>`；排序模式在「完成排序」旁写「用户订阅里按这个顺序排」；「新建节点」在 PageActions；≤639 次要列隐藏，名称下折一行摘要。
- 节点只有 `serving_status` 一个状态（接口里没有 `status`）。草稿节点用详情页头「上线节点」（activate）一步推到 active 并让服务器就绪（服务器没就绪也能用）；草稿时「启用」置灰并指向「上线」。停用后再恢复用「启用」（要求服务器已就绪）。
- 节点是否下发给用户直接显示后端的 `delivered_to_users` / `delivery_note`（无池节点不服务任何用户），不要按 `pool_id` 另判；说明是完整句子（多数自带「不下发」），详情右栏原样显示，不加前缀。在下发但说明非空（心跳超时仍下发）时用警示色显示说明，不写「正在下发给用户」。
- 批量启停整批有一条非法后端就整批 409，所以只提交能转的，其余计数告诉管理员（`batchPlan`）。
