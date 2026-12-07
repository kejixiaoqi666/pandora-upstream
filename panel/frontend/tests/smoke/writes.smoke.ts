import { randomUUID } from 'node:crypto'
import { existsSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, expect, it } from 'vitest'
import { z } from 'zod'
import { isApiError } from '../../src/core/api-error'
import { toggledSchema } from '../../src/admin/screens/billing/schemas'
import { toggleBody } from '../../src/admin/screens/payment/providers'
import { codesResponse, batchesResponse, toggleResponse } from '../../src/admin/screens/marketing/schemas'
import { orderItems } from '../../src/admin/screens/nodes/logic'
import { nodesResponse, okUpdated } from '../../src/admin/screens/nodes/schemas'
import { editBody, editForm, salesBody, salesForm } from '../../src/admin/screens/plans/form'
import { planOrderSchema, planResponseSchema, planSaveResponseSchema, plansSchema } from '../../src/admin/screens/plans/schemas'
import { switchesResponse, switchSaved } from '../../src/admin/screens/security/schemas'
import { templatesResponse, templateSaved } from '../../src/admin/screens/system/schemas'
import { okSchema as ticketOk, ticketDetailSchema } from '../../src/admin/screens/tickets/queries'
import { adjustedSchema } from '../../src/admin/screens/users/queries'
import { linksSchema } from '../../src/customer/screens/common/subscriptions'
import { NOTIFICATION_LIMIT, notificationSchema } from '../../src/customer/screens/messages/queries'
import { lastHeaders, pageClient, record, state } from './harness'

const s = state.seed

/** 一条写路径用例：跑 fn，结果进逐行表（入口 write） */
function writeCase(at: string, path: string, title: string, fn: () => Promise<string | void>, timeout?: number): void {
  it(`${title} ← ${at}`, async () => {
    try {
      const note = await fn()
      record('write', { at, path }, '已验', note ?? title)
    } catch (error) {
      record('write', { at, path }, '不一致', `${title}：${error instanceof Error ? error.message : String(error)}`)
      throw error
    }
  }, timeout)
}

// ============================================================================
//  上线后下发：nodesim 状态文件里的用户名单，用户端用户的订阅凭据要在里面
// ============================================================================

describe('新服务器 + 新节点一步上线后能下发用户', () => {
  writeCase('seed.ts（nodesim 接入 + POST activate）', 'nodesim/status.json', '节点会话收到的名单含用户端用户的订阅凭据', async () => {
    const status = JSON.parse(readFileSync(state.nodesimStatus, 'utf8')) as {
      servers?: { s1?: { nodes?: Record<string, { users?: string[] }> } }
    }
    const users = status.servers?.s1?.nodes?.[s.node_id]?.users ?? []
    const n = users.length
    expect(n).toBeGreaterThan(0)
    // 用户端用户拿不到裸的 proxy_uuid；它随订阅链接下发的配置里就是 shadowsocks 的 password
    const links = await pageClient('customer').get('v1/me/subscription-links', linksSchema)
    const link = links.links.find((l) => l.subscription_id === s.subscription_id)
    expect(link, '用户端订阅链接里没有种子订阅').toBeDefined()
    const config = await (await fetch(`${new URL(link!.url, state.customer)}${link!.url.includes('?') ? '&' : '?'}flag=sing-box`)).text()
    const hit = users.filter((u) => config.includes(u))
    expect(hit.length, '订阅配置里找不到节点用户列表里的任何凭据').toBeGreaterThan(0)
    return `节点名单 ${n} 个用户，用户端用户的凭据在其中`
  })
})

// ============================================================================
//  幂等：后台工单回复。同键同请求体重放回原响应（带 Idempotency-Replayed），换请求体 409；
//  消息只多一条
// ============================================================================

describe('幂等：2xx 同键重放与换请求体 409', () => {
  writeCase('tickets/Composer.tsx Composer', 'v1/tickets/{id}/reply', '同键重放不重做，换请求体 409 idempotency_key_reuse', async () => {
    const api = pageClient('admin')
    const before = (await api.get(`v1/tickets/${s.ticket_id}`, ticketDetailSchema)).messages.length
    const key = randomUUID()
    const path = `v1/tickets/${s.ticket_id}/reply`
    const body = { body: '冒烟：幂等首发' }
    await api.post(path, ticketOk, { body, idempotencyKey: key })
    await api.post(path, ticketOk, { body, idempotencyKey: key })
    const replayed = [...lastHeaders.entries()].reverse().find(([u]) => u.includes(`/${path}`))?.[1].get('Idempotency-Replayed')
    expect(replayed, '同键重放没有带 Idempotency-Replayed').toBe('true')
    const conflict = await api.post(path, ticketOk, { body: { ...body, body: '冒烟：换了请求体' }, idempotencyKey: key }).then(
      () => null,
      (e: unknown) => e,
    )
    expect(isApiError(conflict) && conflict.status === 409 && conflict.code === 'idempotency_key_reuse', `换请求体没有回 409 idempotency_key_reuse：${String(conflict)}`).toBe(true)
    const after = (await api.get(`v1/tickets/${s.ticket_id}`, ticketDetailSchema)).messages.length
    expect(after - before, '重放又写了一条消息').toBe(1)
    return '首发 200、同键重放 200 且 Idempotency-Replayed: true、换体 409 idempotency_key_reuse，消息只多一条'
  })
})

// ============================================================================
//  每个模块至少一个写操作：请求体用页面的构造函数，响应用页面的 schema。
//  仪表盘模块只读，没有写操作；工单由幂等用例覆盖
// ============================================================================

describe('各模块写操作的响应能被页面 schema 解析', () => {
  writeCase('users/AdjustDialog.tsx AdjustDialog', 'v1/subscriptions/{id}/adjust', '用户：经「调整」改设备上限', async () => {
    const r = await pageClient('admin').post(`v1/subscriptions/${s.subscription_id}/adjust`, adjustedSchema, { body: { devices: { limit: 5 } } })
    expect(r.applied).toEqual(['device_limit'])
  })

  writeCase('marketing/GiftCodes.tsx CodeActionCell', 'v1/gift-cards/codes/{id}/toggle', '营销：停用再恢复一张礼品卡码', async () => {
    const api = pageClient('admin')
    const batches = await api.get('v1/gift-cards/batches', batchesResponse, { query: { limit: 50, offset: 0 } })
    const codes = await api.get('v1/gift-cards/codes', codesResponse, { query: { batch_id: batches.items[0]!.id, limit: 50, offset: 0 } })
    const unused = codes.codes.find((c) => c.status === 'unused')
    expect(unused, '批次里没有未使用的码').toBeDefined()
    expect((await api.post(`v1/gift-cards/codes/${unused!.id}/toggle`, toggleResponse, { body: { disabled: true } })).disabled).toBe(true)
    expect((await api.post(`v1/gift-cards/codes/${unused!.id}/toggle`, toggleResponse, { body: { disabled: false } })).disabled).toBe(false)
  })

  writeCase('nodes/NodesTab.tsx NodesTab', 'v1/nodes/order', '节点：保存排序', async () => {
    const api = pageClient('admin')
    const nodes = await api.get('v1/nodes', nodesResponse, { query: { limit: 1000, include_retired: '1' } })
    await api.put('v1/nodes/order', okUpdated, { body: { items: orderItems(nodes.nodes) } })
  })

  writeCase('plans/PlanList.tsx PlanList', 'v1/plans/order', '套餐：原样保存排序', async () => {
    const api = pageClient('admin')
    const { plans } = await api.get('v1/plans', plansSchema)
    await api.put('v1/plans/order', planOrderSchema, { body: { ids: plans.map((p) => p.id) }, idempotencyKey: randomUUID() })
  })

  writeCase('plans/PlanEditForm.tsx PlanEditForm', 'v1/plans/{id}', '套餐：详情整张表单原样保存', async () => {
    const api = pageClient('admin')
    const { plan } = await api.get(`v1/plans/${s.plan_id}`, planResponseSchema)
    const out = await api.put(`v1/plans/${s.plan_id}`, planSaveResponseSchema, { body: editBody(editForm(plan), plan), idempotencyKey: randomUUID() })
    expect(out.synced_subscriptions).toBe(0)
  })

  writeCase('plans/PlanList.tsx 行内新购/续费开关', 'v1/plans/{id}/sales', '套餐：原样保存销售设置', async () => {
    const api = pageClient('admin')
    const { plan } = await api.get(`v1/plans/${s.plan_id}`, planResponseSchema)
    const body = salesBody(salesForm(plan), plan.kind, plan.row_version)
    await api.put(`v1/plans/${s.plan_id}/sales`, planResponseSchema, { body, idempotencyKey: randomUUID() })
  })

  writeCase('system/TemplatesTab.tsx TemplateEditor', 'v1/mail/templates', '系统：原样保存一个通知模板', async () => {
    const api = pageClient('admin')
    const t = (await api.get('v1/mail/templates', templatesResponse)).templates[0]
    expect(t, '没有任何通知模板').toBeDefined()
    await api.post('v1/mail/templates', templateSaved, { body: { code: t!.code, channel: t!.channel, subject: t!.subject, body: t!.body } })
  })

  writeCase('security/SwitchesTab.tsx ToggleModal', 'v1/switches/{code}', '安全：关闭再打开礼品卡兑换开关', async () => {
    const api = pageClient('admin')
    const sw = (await api.get('v1/switches', switchesResponse)).switches.find((x) => x.code === 'marketing.giftcard.redeem')
    expect(sw, '没有 marketing.giftcard.redeem 开关').toBeDefined()
    expect((await api.post('v1/switches/marketing.giftcard.redeem', switchSaved, { body: { enabled: false, reason: '冒烟：写路径校验' } })).enabled).toBe(false)
    expect((await api.post('v1/switches/marketing.giftcard.redeem', switchSaved, { body: { enabled: true, reason: '冒烟：写路径校验恢复' } })).enabled).toBe(true)
  })

  writeCase('payment/ProvidersTab.tsx ToggleDialog', 'v1/payment-providers/{code}/toggle', '财务：冒烟易支付渠道设为收新单', async () => {
    await pageClient('admin').post(`v1/payment-providers/${encodeURIComponent(s.provider_code)}/toggle`, toggledSchema, { body: toggleBody('on') })
  })

  writeCase('customer tickets/queries.ts useReplyTicket', 'v1/support/tickets/{id}/reply', '用户端：回复自己的工单', async () => {
    await pageClient('customer').post(`v1/support/tickets/${s.ticket_id}/reply`, z.object({ ok: z.literal(true) }), {
      body: { body: '冒烟：用户端补充一句' },
      idempotencyKey: randomUUID(),
    })
  })
})

// ============================================================================
//  插件投递：本机接收端真的收到了 ticket.created（不只是投递表里有一行 sent）
// ============================================================================

describe('插件钩子投递到本机接收端', () => {
  writeCase('system/queries.ts useDeliveries', 'v1/plugin-hooks/{code}/deliveries', '接收端收到带签名头的 ticket.created', async () => {
    const file = join(state.dir, 'hook-received.jsonl')
    // worker 的 plugin:dispatch：建工单提交后入队，另每分钟巡检；读表那行已经等到 sent，这里再给 90 秒兜底
    const deadline = Date.now() + 90_000
    while (!existsSync(file) && Date.now() < deadline) await new Promise((r) => setTimeout(r, 5000))
    const got = existsSync(file) ? readFileSync(file, 'utf8').trim().split('\n').map((l) => JSON.parse(l) as { event: string; signed: boolean }) : []
    const hit = got.find((g) => g.event === 'ticket.created')
    expect(hit, '接收端没有收到 ticket.created').toBeDefined()
    expect(hit!.signed, '投递缺 X-Pandora-Signature / X-Pandora-Timestamp').toBe(true)
    return `接收端收到 ${got.length} 次投递，含带签名头的 ticket.created`
  }, 120_000)
})

// ============================================================================
//  工单回复通知（R115）：后台非内部回复给提单人排 ticket.replied，变量 subject 取工单标题。
//  站内信的标题是模板自己的（「工单有新回复」），工单标题经变量渲染进正文「…」。
//  回复的事务里写待派发记录，由 worker 的 notify:dispatch 派发（每 30 秒，提交后也入队），
//  所以轮询到出现为止，6 分钟还没有才算失败
// ============================================================================

const REPLY_NOTICE_WAIT_MS = 6 * 60_000
const REPLY_NOTICE_POLL_MS = 15_000

describe('工单回复与站内通知', () => {
  writeCase('messages/queries.ts useNotifications', 'v1/me/notifications', '后台回复工单后用户端通知里出现 ticket.replied，正文带工单标题', async () => {
    const title = (await pageClient('admin').get(`v1/tickets/${s.ticket_id}`, ticketDetailSchema)).subject
    const customer = pageClient('customer')
    const listSchema = z.object({ notifications: z.array(notificationSchema), unread: z.number().int() })
    const started = Date.now()
    for (;;) {
      const list = await customer.get('v1/me/notifications', listSchema, { query: { limit: NOTIFICATION_LIMIT } })
      const replied = list.notifications.filter((n) => n.code === 'ticket.replied')
      const hit = replied.find((n) => n.body.includes(`「${title}」`))
      if (hit) {
        return `${Math.round((Date.now() - started) / 1000)} 秒后出现 ticket.replied（${replied.length} 条）：标题「${hit.subject}」，正文带工单标题「${title}」`
      }
      if (Date.now() - started > REPLY_NOTICE_WAIT_MS) {
        const seen = replied.map((n) => n.body).join(' / ') || '无'
        throw new Error(`等了 ${REPLY_NOTICE_WAIT_MS / 60_000} 分钟，用户端通知里没有正文带「${title}」的 ticket.replied（已有 ticket.replied：${seen}；全部 code：${[...new Set(list.notifications.map((n) => n.code))].join(', ') || '无'}）`)
      }
      await new Promise((r) => setTimeout(r, REPLY_NOTICE_POLL_MS))
    }
  }, REPLY_NOTICE_WAIT_MS + 60_000)
})
