import { adminMeSchema } from '../../src/admin/me'
import { setupSchema } from '../../src/admin/screens/setup/schemas'
import { tasksSchema } from '../../src/admin/tasks'
import { adjustmentsSchema, latePaymentsSchema, orderResponseSchema, orderSourceSettingsSchema, ordersSchema, paymentHistorySchema, providersSchema } from '../../src/admin/screens/billing/schemas'
import { announcementsResponse, pageResponse, pagesResponse, planCatalogResponse, siteSettingsSchema, slotsResponse, themesResponse } from '../../src/admin/screens/content/schemas'
import { diagnosticsSchema, activitySchema, backlogSchema, overviewSchema, revenueSchema, systemStatusSchema } from '../../src/admin/screens/dash/queries'
import {
  batchesResponse,
  codesResponse,
  couponsResponse,
  giftStatsSchema,
  overviewSchema as commissionOverviewSchema,
  plansResponse as marketingPlansResponse,
  redemptionsResponse,
  templatesResponse as giftTemplatesResponse,
  usagesResponse,
  withdrawalsResponse,
} from '../../src/admin/screens/marketing/schemas'
import { globalRoutingSchema, nodeRoutingSchema } from '../../src/admin/screens/nodes/routing-schemas'
import {
  identitySchema,
  metricsSchema,
  nodeDetailResponse,
  nodesResponse,
  poolsResponse,
  protocolSchemasResponse,
} from '../../src/admin/screens/nodes/schemas'
import { serverSchema, serversResponse } from '../../src/admin/screens/servers/schemas'
import { ruleGroupsResponseSchema } from '../../src/admin/screens/subscription/rule-groups'
import { planPoolsSchema, planResponseSchema, plansSchema, poolOptionsSchema } from '../../src/admin/screens/plans/schemas'
import { accessResponse, auditResponse, clustersResponse, switchesResponse } from '../../src/admin/screens/security/schemas'
import { traceAccountsResponse, traceIPsResponse, traceSubscribersResponse } from '../../src/admin/screens/security/trace'
import { deliveriesResponse, hooksResponse, mailSettingsSchema, retentionSchema, tableSizesSchema, telegramExtrasSchema, telegramSettingsSchema, templatesResponse as mailTemplatesResponse } from '../../src/admin/screens/system/schemas'
import { macrosSchema, queueSchema, ticketDetailSchema } from '../../src/admin/screens/tickets/queries'
import { devicesSchema, planOptionsSchema, profileSchema, userDetailSchema, userGroupsSchema, usersSchema } from '../../src/admin/screens/users/queries'
import { nodeTrafficSchema, siteTrafficSchema, userTrafficSchema } from '../../src/admin/traffic/schemas'
import { rawGet, runTable, state, type Row } from './harness'

const s = state.seed

// 种子里没有、要从列表里取的 id：列表响应原样读（不经 schema，schema 由对应行去验）
const kbPages = (await rawGet(state.admin, 'v1/content-pages?kind=kb_article&limit=500')) as { pages?: Array<{ id: string }> }
const batches = (await rawGet(state.admin, 'v1/gift-cards/batches?limit=50&offset=0')) as { items?: Array<{ id: string }> | null }
const pageId = kbPages.pages?.[0]?.id ?? 'missing'
const batchId = batches.items?.[0]?.id ?? 'missing'

const rows: Row[] = [
  // ---- 外框 ----
  { at: 'admin/me.ts', path: 'v1/me', schema: adminMeSchema },
  { at: 'admin/tasks.ts', path: 'v1/dashboard/tasks', schema: tasksSchema },

  // ---- 仪表盘 ----
  { at: 'dash/queries.ts', seed: '开通事务写入、worker 派发的支付通知', path: 'v1/dashboard/backlog/notifications', schema: backlogSchema },
  { at: 'dash/queries.ts', path: 'v1/overview', schema: overviewSchema },
  { at: 'dash/queries.ts', path: 'v1/revenue/timeseries', query: { days: 30 }, schema: revenueSchema },
  { at: 'traffic/schemas.ts', seed: 'nodesim 经会话上报流量', path: 'v1/dashboard/traffic/nodes', query: { period: 'today' }, schema: nodeTrafficSchema },
  { at: 'traffic/schemas.ts', seed: 'nodesim 经会话上报流量', path: 'v1/dashboard/traffic/users', query: { period: 'today' }, schema: userTrafficSchema },
  { at: 'traffic/schemas.ts', seed: '访问留证缺省关，只核对空形状', path: 'v1/dashboard/traffic/sites', query: { period: 'today' }, schema: siteTrafficSchema },
  { at: 'dash/queries.ts', path: 'v1/system/status', schema: systemStatusSchema },
  { at: 'dash/queries.ts', path: 'v1/system/diagnostics', schema: diagnosticsSchema },
  { at: 'setup/queries.ts', path: 'v1/dashboard/setup', schema: setupSchema },
  { at: 'dash/queries.ts', path: 'v1/stats/timeseries', query: { days: 14 }, schema: activitySchema },

  // ---- 工单 ----
  { at: 'tickets/queries.ts', seed: '用户端 POST support/tickets', path: 'v1/tickets', query: { status: 'open', limit: 25, offset: 0 }, schema: queueSchema },
  { at: 'tickets/queries.ts', path: `v1/tickets/${s.ticket_id}`, schema: ticketDetailSchema },
  { at: 'tickets/queries.ts', seed: '后台 POST ticket-macros', path: 'v1/ticket-macros', schema: macrosSchema },

  // ---- 用户 ----
  { at: 'users/queries.ts', seed: '用户端注册两人 + 管理员', path: 'v1/users', query: { limit: 25, offset: 0 }, schema: usersSchema },
  { at: 'users/queries.ts', path: `v1/users/${s.customer.user_id}`, schema: userDetailSchema },
  { at: 'users/queries.ts', seed: '后台 POST user-groups', path: 'v1/user-groups', schema: userGroupsSchema },
  { at: 'users/queries.ts', path: `v1/users/${s.customer.user_id}/profile`, schema: profileSchema },
  { at: 'users/queries.ts', path: 'v1/users', query: { filter: JSON.stringify({ q: s.customer.email }), limit: 100, offset: 0 }, schema: usersSchema },
  { at: 'users/queries.ts', path: 'v1/users', query: { filter: JSON.stringify({ email_verified: false, never_logged_in: true, has_note: false }), limit: 25, offset: 0 }, schema: usersSchema },
  { at: 'users/queries.ts', path: 'v1/plans', schema: planOptionsSchema },
  { at: 'users/queries.ts', seed: '易支付回调开出订阅；nodesim 上报在线 IP', path: 'v1/devices', schema: devicesSchema },

  // ---- 营销 ----
  { at: 'marketing/queries.ts', path: 'v1/plans', schema: marketingPlansResponse },
  { at: 'marketing/queries.ts', seed: '后台 POST coupons', path: 'v1/coupons', query: { limit: 50, offset: 0 }, schema: couponsResponse },
  { at: 'marketing/queries.ts', seed: '用户端带 coupon_code 下单（兑换记录下单即落）', path: `v1/coupons/${s.coupon_id}/redemptions`, schema: redemptionsResponse },
  { at: 'marketing/queries.ts', seed: '后台 POST gift-cards', path: 'v1/gift-cards', schema: giftTemplatesResponse },
  { at: 'marketing/queries.ts', path: 'v1/gift-cards/stats', schema: giftStatsSchema },
  { at: 'marketing/queries.ts', seed: '后台 POST gift-cards/{id}/codes', path: 'v1/gift-cards/batches', query: { limit: 50, offset: 0 }, schema: batchesResponse },
  { at: 'marketing/queries.ts', seed: '后台 POST gift-cards/{id}/codes', path: 'v1/gift-cards/codes', query: { batch_id: batchId, limit: 50, offset: 0 }, schema: codesResponse },
  { at: 'marketing/queries.ts', seed: '用户端 POST gift-cards/redeem', path: 'v1/gift-cards/usages', query: { template_id: s.gift_card_id }, schema: usagesResponse },
  { at: 'marketing/queries.ts', path: 'v1/commission/overview', schema: commissionOverviewSchema },
  { at: 'marketing/queries.ts', seed: 'SQL 夹具：佣金只由 worker 每小时的 commission:settle 在冻结期满后解冻，冒烟等不了', path: 'v1/withdrawals', schema: withdrawalsResponse },

  // ---- 节点 ----
  { at: 'nodes/queries.ts', seed: 'nodesim 接入 + POST activate', path: 'v1/nodes', query: { limit: 1000, include_retired: '1' }, schema: nodesResponse },
  // 节点超过一页时 NodesTab 走服务端筛选与搜索（useNodePage）；抽屉与协议表单按 id 单取（useNodeDetail）
  { at: 'nodes/queries.ts', seed: 'nodesim 接入 + POST activate', path: 'v1/nodes', query: { limit: 1000, offset: 0, state: 'all', q: 'smoke' }, schema: nodesResponse },
  { at: 'nodes/queries.ts', seed: 'nodesim 接入 + POST activate', path: 'v1/nodes', query: { id: s.node_id, include_retired: '1' }, schema: nodeDetailResponse },
  { at: 'nodes/queries.ts', path: 'v1/node-protocol-schemas', schema: protocolSchemasResponse },
  { at: 'nodes/queries.ts', seed: '后台 POST servers', path: 'v1/servers', schema: serversResponse },
  // 单取服务器的接口前端目前没有调用处（死 hook 已删），接口仍验一遍
  { at: 'nodes/queries.ts', path: `v1/servers/${s.server_id}`, schema: serverSchema },
  { at: 'nodes/queries.ts', seed: '后台 POST node-pools', path: 'v1/node-pools', schema: poolsResponse },
  { at: 'nodes/queries.ts', path: `v1/nodes/${s.node_id}/identity`, schema: identitySchema },
  { at: 'nodes/queries.ts', seed: 'nodesim 心跳', path: `v1/nodes/${s.node_id}/metrics`, query: { minutes: 1440 }, schema: metricsSchema },
  { at: 'nodes/queries.ts', seed: '后台 PUT nodes/{id}/routing', list: 'routes', path: `v1/nodes/${s.node_id}/routing`, schema: nodeRoutingSchema },
  { at: 'nodes/queries.ts', seed: '后台 PUT nodes/routing（幂等）', list: 'routes', path: 'v1/nodes/routing', schema: globalRoutingSchema },
  { at: 'subscription/RuleGroups.tsx', path: 'v1/settings/subscription/rule-groups', schema: ruleGroupsResponseSchema },

  // ---- 内容与外观 ----
  { at: 'content/queries.ts', seed: '后台 POST announcements', path: 'v1/announcements', schema: announcementsResponse },
  { at: 'content/queries.ts', seed: '后台 POST content-pages', path: 'v1/content-pages', query: { kind: 'kb_article', limit: 500 }, schema: pagesResponse },
  { at: 'content/queries.ts', path: `v1/content-pages/${pageId}`, schema: pageResponse },
  { at: 'content/queries.ts', path: 'v1/plans', schema: planCatalogResponse },
  { at: 'content/queries.ts', path: 'v1/themes', schema: themesResponse },
  { at: 'content/queries.ts', path: 'v1/slots', schema: slotsResponse },
  { at: 'content/queries.ts', path: 'v1/settings/site', schema: siteSettingsSchema },

  // ---- 套餐 ----
  { at: 'plans/queries.ts', seed: '后台 POST plans', path: 'v1/plans', schema: plansSchema },
  { at: 'plans/queries.ts', path: `v1/plans/${s.plan_id}`, schema: planResponseSchema },
  { at: 'plans/queries.ts', seed: '后台 POST plans（kind=one_time）', path: `v1/plans/${s.one_time_plan_id}`, schema: planResponseSchema },
  { at: 'plans/queries.ts', path: `v1/plans/${s.plan_id}/pools`, schema: planPoolsSchema },
  { at: 'plans/queries.ts', path: 'v1/node-pools', schema: poolOptionsSchema },

  // ---- 系统 ----
  { at: 'system/queries.ts', path: 'v1/settings/mail', schema: mailSettingsSchema },
  { at: 'system/queries.ts', path: 'v1/settings/telegram', schema: telegramSettingsSchema },
  { at: 'system/queries.ts', path: 'v1/settings/telegram/extras', schema: telegramExtrasSchema },
  { at: 'system/RetentionTab.tsx', path: 'v1/settings/retention', schema: retentionSchema },
  { at: 'system/RetentionTab.tsx', path: 'v1/system/table-sizes', schema: tableSizesSchema },
  { at: 'system/queries.ts', path: 'v1/mail/templates', schema: mailTemplatesResponse },
  { at: 'system/queries.ts', seed: '后台 POST plugin-hooks', path: 'v1/plugin-hooks', schema: hooksResponse },
  {
    at: 'system/queries.ts', seed: '用户端建工单触发 ticket.created，扫描器投到本机接收端',
    path: `v1/plugin-hooks/${s.hook_code}/deliveries`,
    schema: deliveriesResponse,
    // 投递行随工单同事务入队（queued），worker 的 plugin:dispatch 提交后入队、另每分钟巡检；等到有一条 sent
    waitFor: {
      ok: (d: unknown) => ((d as { deliveries?: Array<{ status?: string }> | null }).deliveries ?? []).some((x) => x.status === 'sent'),
      timeoutMs: 3 * 60_000,
      why: '3 分钟内没有一条投递变成 sent（接收端没收到或扫描器没跑）',
    },
  },

  // ---- 安全 ----
  { at: 'security/queries.ts', seed: '各写操作的审计', path: 'v1/audit', query: { limit: 50, offset: 0 }, schema: auditResponse },
  { at: 'security/queries.ts', seed: '登录与写操作的审计', path: 'v1/access-log', query: { limit: 50, offset: 0 }, schema: accessResponse },
  { at: 'security/queries.ts', seed: '三个账号都从 127.0.0.1 登录（同一 IP 哈希）', path: 'v1/ip-clusters', schema: clustersResponse },
  { at: 'security/queries.ts', path: 'v1/switches', schema: switchesResponse },
  { at: 'security/queries.ts', seed: '登录审计与订阅拉取日志', path: 'v1/trace/ips', query: { window: '7d' }, schema: traceIPsResponse },
  { at: 'security/queries.ts', seed: '订阅拉取日志', path: 'v1/trace/subscribers', query: { window: '7d', sort: 'fetches' }, schema: traceSubscribersResponse },
  { at: 'security/queries.ts', seed: '登录审计与订阅拉取日志', path: 'v1/trace/accounts', query: { window: '7d' }, schema: traceAccountsResponse },

  // ---- 财务 ----
  { at: 'billing/queries.ts', seed: '用户端下单三张', path: 'v1/orders', query: { limit: 25, offset: 0 }, schema: ordersSchema },
  { at: 'billing/queries.ts', path: `v1/orders/${s.order_id}`, schema: orderResponseSchema },
  { at: 'billing/queries.ts', seed: '易支付回调两笔', path: `v1/orders/${s.order_id}/payments`, schema: paymentHistorySchema },
  { at: 'billing/queries.ts', path: 'v1/users', query: { filter: JSON.stringify({ q: 'smoke' }), limit: 8, offset: 0 }, schema: usersSchema },
  { at: 'billing/queries.ts', seed: '对已付订单再送一笔易支付回调（挂账）', path: 'v1/late-payments', query: { limit: 25, offset: 0 }, schema: latePaymentsSchema },
  // 每个渠道带最低付款额 min_amount（分，非负整数；易支付没配时是 100），购买模型统一 2.6；页面 schema 已收这一项
  { at: 'billing/queries.ts', seed: '迁移种子 offline + 后台建的 smokepay', path: 'v1/payment-providers', schema: providersSchema },
  { at: 'billing/queries.ts', seed: '后台 POST revenue/adjustments', path: 'v1/revenue/adjustments', schema: adjustmentsSchema },
  { at: 'billing/ClientUARulesDialog.tsx', path: 'v1/settings/order-source', schema: orderSourceSettingsSchema },

  // ---- 非 JSON：两个 CSV 导出与事件流，只验状态与内容类型 ----
  { at: 'security/AuditTab.tsx', path: 'v1/audit/export', query: { from: '2026-01-01', to: '2099-12-31' }, kind: 'raw' },
  { at: 'users/BulkTab.tsx', path: 'v1/users/bulk/export', query: { status: 'active' }, kind: 'raw' },
  { at: 'shell/runtime.tsx', path: 'v1/events', kind: 'sse' },
]

// 列表里没取到 id 时行照跑（路径里是 missing）：404 本身就是要报告的事
runTable('admin', rows)
