import { z } from 'zod'
import { appearanceSchema, balanceSchema, commissionSchema, meSchema, notificationsSchema, resellerMeSchema, siteConfigSchema, subscriptionsSchema } from '../../src/customer/queries'
import { preferencesSchema, sessionSchema, telegramSchema } from '../../src/customer/screens/account/queries'
import { listSchema as announcementListSchema } from '../../src/customer/screens/common/announcements'
import { paymentMethodSchema, plansSchema } from '../../src/customer/screens/common/catalog'
import { landingsSchema } from '../../src/customer/screens/checkout/landings'
import { orderDetailSchema, ordersPageSchema } from '../../src/customer/screens/common/orders'
import { linksSchema, nodesSchema, usageReportSchema } from '../../src/customer/screens/common/subscriptions'
import { contentDetailSchema, contentPageSchema } from '../../src/customer/screens/help/queries'
import { NOTIFICATION_LIMIT, notificationSchema } from '../../src/customer/screens/messages/queries'
import { inviteSchema } from '../../src/customer/screens/referral/queries'
import { ticketDetailSchema, ticketRowSchema } from '../../src/customer/screens/tickets/queries'
import { redemptionSchema } from '../../src/customer/screens/wallet/queries'
import { runTable, state, type Row } from './harness'

const s = state.seed

// 支付开通的通知在开通事务里写待派发记录，由 worker 的 notify:dispatch 每 30 秒派发。
// 等到非空或超时：8 分钟覆盖「第一次扫描早于付款」时的下一轮（5 分钟一轮，外加起栈与造数据的时间）
const notifications = {
  ok: (d: unknown) => ((d as { notifications?: unknown[] }).notifications?.length ?? 0) > 0,
  timeoutMs: 8 * 60_000,
  why: '8 分钟内通知列表仍为空（开通事务写入、worker 派发），空数组验不出行 schema',
}

const rows: Row[] = [
  // ---- 外框 ----
  { at: 'customer/queries.ts', path: 'v1/site-config', auth: false, schema: siteConfigSchema },
  { at: 'customer/queries.ts', path: 'v1/appearance', auth: false, schema: appearanceSchema },
  { at: 'customer/queries.ts', path: 'v1/me', schema: meSchema },
  { at: 'customer/queries.ts', path: 'v1/me/balance', schema: balanceSchema },
  { at: 'customer/queries.ts', path: 'v1/me/subscriptions', schema: subscriptionsSchema },
  { at: 'customer/queries.ts', seed: '被邀请人下单并经易支付渠道付清', path: 'v1/me/commission', schema: commissionSchema },
  // 分销总览：外框按 enabled 决定显不显示「分销中心」入口；种子用户不是分销商（status 空串、application 为 null）
  { at: 'customer/queries.ts', path: 'v1/me/reseller', schema: resellerMeSchema },
  // 外框只取角标：它的 schema 只有 unread，解析结果里没有 notifications 数组，等待条件改看 unread
  {
    at: 'customer/queries.ts', seed: '开通事务写入、worker 派发的支付通知',
    path: 'v1/me/notifications',
    query: { limit: 1 },
    schema: notificationsSchema,
    waitFor: { ...notifications, ok: (d: unknown) => ((d as { unread?: number }).unread ?? 0) > 0 },
  },

  // ---- 套餐与下单 ----
  { at: 'common/catalog.ts', seed: '后台 POST plans（订阅套餐两档价 + 一次性套餐）', path: 'v1/plans', schema: plansSchema },
  // 落点：订阅套餐那份挂着待付的续费单（不列），一次性套餐那份可叠加
  { at: 'checkout/landings.ts', seed: '订阅套餐一份（挂着待付续费单）', path: 'v1/me/checkout/landings', query: { plan_id: s.plan_id }, schema: landingsSchema },
  { at: 'checkout/landings.ts', seed: '用户端用余额新购并叠加一次性套餐', path: 'v1/me/checkout/landings', query: { plan_id: s.one_time_plan_id }, schema: landingsSchema },
  { at: 'common/catalog.ts', seed: '后台建的 smokepay 易支付渠道', path: 'v1/payment-methods', schema: z.object({ methods: z.array(paymentMethodSchema) }) },

  // ---- 订阅 ----
  { at: 'common/subscriptions.ts', path: 'v1/me/subscription-links', schema: linksSchema },
  { at: 'common/subscriptions.ts', seed: 'nodesim 接入 + POST activate，池绑在套餐版本上', path: `v1/me/subscriptions/${s.subscription_id}/nodes`, schema: nodesSchema },
  { at: 'common/subscriptions.ts', seed: 'nodesim 上报流量，入账同事务写按日用量', path: `v1/me/subscriptions/${s.subscription_id}/usage`, schema: usageReportSchema },
  { at: 'common/subscriptions.ts', seed: '用户端用余额新购一次性套餐', path: `v1/me/subscriptions/${s.one_time_subscription_id}/nodes`, schema: nodesSchema },

  // ---- 订单 ----
  { at: 'common/orders.ts', path: 'v1/orders', query: { status: 'pending_payment' }, schema: ordersPageSchema },
  { at: 'common/orders.ts', path: `v1/orders/${s.order_id}`, schema: orderDetailSchema },
  { at: 'common/orders.ts', path: `v1/orders/${s.pending_order_id}`, schema: orderDetailSchema },
  { at: 'common/orders.ts', path: 'v1/orders', query: { status: 'paid,fulfilled,cancelled,expired', limit: 6, offset: 0 }, schema: ordersPageSchema },

  // ---- 工单 ----
  { at: 'tickets/queries.ts', path: 'v1/support/categories', schema: z.object({ categories: z.array(z.object({ code: z.string(), name: z.string() })), notice: z.string() }) },
  { at: 'tickets/queries.ts', path: 'v1/support/tickets', schema: z.object({ tickets: z.array(ticketRowSchema) }) },
  { at: 'tickets/queries.ts', path: `v1/support/tickets/${s.ticket_id}`, schema: ticketDetailSchema },
  { at: 'tickets/queries.ts', path: 'v1/orders', query: { limit: 20 }, schema: ordersPageSchema },

  // ---- 消息、推荐、钱包、账号、帮助 ----
  {
    at: 'messages/queries.ts', seed: '开通事务写入、worker 派发的支付通知',
    path: 'v1/me/notifications',
    query: { limit: NOTIFICATION_LIMIT },
    schema: z.object({ notifications: z.array(notificationSchema), unread: z.number().int() }),
    waitFor: notifications,
  },
  { at: 'common/announcements.ts', path: 'v1/me/announcements', schema: announcementListSchema },
  { at: 'referral/queries.ts', seed: '邀请码注册第二个用户', path: 'v1/me/invite', schema: inviteSchema },
  { at: 'wallet/queries.ts', seed: '用户端 POST gift-cards/redeem', path: 'v1/me/gift-cards', schema: z.object({ redemptions: z.array(redemptionSchema) }) },
  { at: 'account/queries.ts', seed: '用户端登录', path: 'v1/me/sessions', schema: z.object({ sessions: z.array(sessionSchema) }) },
  { at: 'account/queries.ts', path: 'v1/me/telegram', schema: telegramSchema },
  { at: 'account/queries.ts', path: 'v1/me/notification-preferences', schema: preferencesSchema },
  { at: 'help/queries.ts', path: 'v1/content/pages', schema: z.object({ pages: z.array(contentPageSchema) }) },
  { at: 'help/queries.ts', path: `v1/content/pages/${s.page_slug}`, schema: contentDetailSchema },

  // ---- 事件流 ----
  { at: 'shell/runtime.tsx', path: 'v1/events', kind: 'sse' },
]

runTable('customer', rows)
