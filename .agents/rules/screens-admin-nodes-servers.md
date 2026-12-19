---
globs:
  - "panel/frontend/src/admin/screens/servers/**"
---

# 后台 · 服务器

节点与服务器页的总则在 `screens-admin-nodes.md`。

生命周期与服务器（服务器）：

- 服务器卡片（`ServersTab.tsx`）：头是 StatusDot 包等宽名称、非 ready 跟状态 Tag、右上角 IconButton「…」进详情；副行是 `Region` 加 IP · agent 版本（`servers/logic.serverSubtitle` 不含地区）；`status_reason` 与心跳过期提示来自 `servers/logic.serverNotes`；删除是次要按钮，不能删时禁用并在 title 说明原因（`infra.serverDeleteBlock`）。
- 在线升级：卡片副行照旧带 agent 版本，行里不挂「可升级」（发版后几乎每行都是），能升级的只在筛选「可升级 N」与页顶一条 kit `StatusBanner`「N 台可升级到 vX」+「一键升级」里说（一次最多 `UPGRADE_BATCH_MAX` 台）；`serial_not_newer`（节点端没变）与 `up_to_date` 一样不提示；可升级的行最前面出勾选框（只在 `upgrade.available` 且列表里有目标版本时）；勾选后 kit BulkBar 替换顶部说明，动作「升级到 vX（N 台）」→ ConfirmModal「开始升级」（`tone="danger"`，后台是长按，「一键升级」同一个确认框），文案 `servers/upgrade.upgradeConfirmBody`（会重启这些服务器上的全部节点、3 分钟连不上自动装回旧版、整个过程约几分钟）。勾选集合每次渲染经 `pruneUpgradePicks` 去掉已不能升的。`POST v1/servers/upgrade` 带幂等键（`useUpgradeServers`），结果逐台 toast（`upgradeResultToast`）。不能升且原因值得说时（不是未就绪、离线、已最新、升级中）卡片 note 写「不能在线升级：…」（`upgradeBlockNote`）；最近一次升级状态行 `lastUpgradeLine`（已升级超过 24 小时不显示），详情右栏「最近一次升级」用 `lastUpgradeDetail` 加时间。原因码中文表 `UPGRADE_REASON_TEXT` 与后端同一张，`servers/upgrade.test.ts` 逐码钉住。服务器详情页头不做升级按钮；机器列表里身份有效、自己能升的机器（instance 的 `upgrade.available`，`upgrade.instanceUpgradeOffer`）行尾有「升级到 vX」，确认框同样长按（`instanceUpgradeConfirmBody`：只重启这台、同服务器的其他机器不动），发 `POST v1/servers/upgrade` 带 `instance_ids`（`useUpgradeInstance`，结果 `instanceUpgradeToast`）。
- 服务器详情是整页 `/nodes/servers/<id>`（`ServerDetailPage.tsx`）：页头名称 + 状态，副行同卡片；主栏占用（没数据时 `servers/logic.meterEmptyText`：没接入「装好 agent 后这里显示占用」，已接入「还没收到占用数据：agent 每分钟上报一次，稍后再看」；卡片同口径）与这台服务器上的节点（用节点列表按 `server_id` 过滤，`servers/logic.serverNodeLines`，没有就「没有在役节点」）；右栏键值（含 `status_reason`、心跳）；改名称 / 容量 / 备注照旧弹窗；退役与删除用 DangerRow（不能删时禁用说明）。
- 服务器只有 draft / ready / draining / maintenance / retired 五态；卡片「标记维护」发 `draining`（显示「维护中」），maintenance 是进一步停机；草稿没有「投入服务」快捷按钮（后端进 ready 要有在役节点，草稿在节点「上线」时自动投入服务），改写一句下一步 `servers/logic.serverNextStep`：没接入「还没接入：签发安装令牌，在机器上用 root 执行」，已接入且 90 秒内有心跳「已接入：新建节点或把节点绑到这台，节点上线时这台自动投入服务」，另有心跳断了 / 从没心跳两句；草稿的心跳按 `last_heartbeat_at` 自己判（后端 `heartbeat_online` 只对 ready 为真）。没接入的草稿「安装令牌」是主按钮，已接入的草稿多一个「新建节点」。服务器详情页头的动作与卡片一致（快捷状态、安装令牌、新建节点、编辑）。退役要先标记维护；`servers/logic.ts` 与 mock 的状态边表照后端 `serverStatusTransitions` 原样写，`servers/logic.test.ts` 逐边钉住。
- 更换机器弹窗（`ServerCutoverModal.tsx`，纯函数在 `server-cutover.ts`）：选目标机器与要切的节点；选了目标后，目标以外身份仍有效的机器列在「旧机器」一段（`cutoverRevokeCandidates`），说明「切换后吊销这台机器的接入身份（它上面的节点会立即断开，验收前想留着回滚就别勾）」，勾上的随请求发 `revoke_instance_ids`。默认不勾，由运营按需勾选（`cutoverRevokeIds` 只认勾上的、且仍在候选里的）：吊销不可撤回，验收失败时还要能切回旧机器；底部提示与成功 toast 随有没有勾选换说法。
- 换代理身份弹窗（`ServerProxyRotateModal.tsx`，文案在 `proxy-rotation.ts`）：入口是服务器卡片「⋯」菜单与详情页头的「换代理身份」；从列表打开时可多选涉事服务器（最多 20 台），宽限下拉 0 / 6 / 24 / 72 小时、缺省 24；先 dry_run 预览要换几份再长按「按住换代理身份」（`POST v1/servers/rotate-proxy-identities`，没有幂等键，登记在 `high-risk-confirm.test.ts`）。
- 服务器删除只许草稿或已退役；名下节点不拒绝而是级联静默（身份吊销、摘掉 `server_id`），文案按此改写了设计稿的「先迁移或删除」。
- 安装令牌固定传 `ttl_minutes: 30`（后端缺省 20）。
- 叫法：后台签发的是「安装令牌」（动作一律说「签发安装令牌」，按钮「安装令牌」「添加并签发安装令牌」），在机器上用 root 执行的是「安装命令」（令牌就在命令里）；不说「生成安装命令」「注册」。Go 的 `serverNotEnrolledMsg` 与假后端副本同一说法。
- 添加服务器弹窗顶部写「不用填 IP：机器接入后，地区、IP、系统与规格会自动回填。」（免得以为漏了 IP 栏），页脚只留重新验证一句；服务器卡片「在役 N / 容量 M」悬停解释两个数。
- 签安装令牌在服务器卡片与服务器详情页头（`server-actions.ts` 的 `useIssueServerToken`，`v1/servers/:id/bootstrap-token`），签好后弹安装弹窗（`InstallModal.tsx`；第 1 步一条安装命令，自动换行不横向滚动，令牌就在命令里、脚本不另要；第 2 步「新建节点（预选这台）」跳 `?new=`；关闭即不再显示，别再加「粘贴令牌」那一步）；节点详情「身份与操作」只显示节点 ID、身份、证书指纹（`identity.fingerprint_sha256`）与服务器待用令牌数，不签发令牌、没有单节点令牌（没有 `v1/nodes/bootstrap-token` 与 UniProxy 服务端令牌）。
- 服务器详情的机器列表（`ServerInstances.tsx`）：在线机器的附加行依次是节点汇总与证书到期、缺的能力、出站组健康（`servers/upgrade.ts` 的 `groupHealthLines`：按组汇总心跳里的 `outbound_groups`，同一成员任一节点报不通就算不通、保持先后；全部正常只写一句，有不通的展开写明哪个组哪个成员被跳过）。离线机器不显示这些行。健康只来自节点端的主动探测，界面不写「延迟」之类没有的数据。
