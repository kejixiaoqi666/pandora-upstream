// 分销礼品卡的假接口（dev/mock/customer/reseller.ts 展开进 routes）：开卡、列表、开卡记录、取卡密。形状照 Go reseller/handler/cards.go。
// 开卡复用开通的校验与扣费（reseller.ts 的 openBatch），这里只多记一批卡；卡密不进开卡响应（幂等会存响应），另经 codes 取。
import { randomUUID } from 'node:crypto'
import { mockDate } from '../clock.ts'
import type { MockContext, MockRoute } from '../types.ts'

export interface MockCard {
  id: string
  batchId: string
  /** 完整卡密（已排横线） */
  code: string
  unitPrice: number
  planId: string
  subId: string
  redeemedAt: string | null
  createdAt: string
}

// 卡密：演示前缀 QQ + 12 位（同 Go 的字母表，去掉易混的 I、L、O、0、1），每 4 位一段
const CARD_ALPHABET = 'ABCDEFGHJKMNPQRSTUVWXYZ23456789'
function cardCode(): string {
  const body = Array.from({ length: 12 }, () => CARD_ALPHABET[Math.floor(Math.random() * CARD_ALPHABET.length)]).join('')
  return `QQ-${body.slice(0, 4)}-${body.slice(4, 8)}-${body.slice(8)}`
}

/** 同 Go 的 MaskCardCode：倒数第二段打码 */
function maskCard(code: string): string {
  const parts = code.split('-')
  if (parts.length >= 3) parts[parts.length - 2] = '····'
  return parts.join('-')
}

/** GET v1/me/reseller/cards：redeemed=1|0、batch_id、limit、offset；subscription 由调用方按订阅 id 给 */
function cardPage(cards: readonly MockCard[], q: URLSearchParams, subView: (subId: string) => unknown) {
  const redeemed = q.get('redeemed')
  const batch = q.get('batch_id')
  const rows = cards.filter((c) => (redeemed === '1' ? c.redeemedAt !== null : redeemed === '0' ? c.redeemedAt === null : true) && (!batch || c.batchId === batch))
  const limit = Math.min(Number(q.get('limit') ?? 50) || 50, 200)
  const offset = Number(q.get('offset') ?? 0) || 0
  return {
    items: rows.slice(offset, offset + limit).map((c) => ({
      id: c.id, batch_id: c.batchId, code: maskCard(c.code), unit_price: c.unitPrice, redeemed_at: c.redeemedAt, created_at: c.createdAt, subscription: subView(c.subId),
    })),
    total: rows.length,
  }
}

/** GET v1/me/reseller/card-batches：每批张数、已兑换张数，新的在前 */
function cardBatches(cards: readonly MockCard[]) {
  const batches = new Map<string, { batch_id: string; created_at: string; count: number; redeemed: number; unit_price: number; plan_id: string }>()
  for (const c of cards) {
    const b = batches.get(c.batchId) ?? { batch_id: c.batchId, created_at: c.createdAt, count: 0, redeemed: 0, unit_price: c.unitPrice, plan_id: c.planId }
    b.count++
    if (c.redeemedAt) b.redeemed++
    batches.set(c.batchId, b)
  }
  const items = [...batches.values()]
  return { items, total: items.length }
}

/** GET …/card-batches/:id/codes：这批还没兑换的完整卡密（按生成顺序）；批次不存在回 null */
function batchCodes(cards: readonly MockCard[], batchId: string): string[] | null {
  const rows = cards.filter((c) => c.batchId === batchId)
  if (rows.length === 0) return null
  return rows.filter((c) => c.redeemedAt === null).reverse().map((c) => c.code)
}

type Opened = { status: number; body?: unknown } | { ids: string[]; unit: number; total: number; plan: { id: string }; count: number }

interface CardDeps {
  /** 登录且是分销商才返回；否则已回错误 */
  owner: (ctx: MockContext) => Promise<{ cards: MockCard[] } | null>
  /** 开一批待激活分销订阅；不合格时回错误信封 */
  open: (ctx: MockContext, body: Record<string, unknown>) => Promise<Opened>
  cards: (ctx: MockContext) => MockCard[]
  subView: (ctx: MockContext, subId: string) => unknown
}

export function cardRoutes(d: CardDeps): Record<string, MockRoute> {
  return {
    'POST /v1/me/reseller/cards/open': (ctx) =>
      ctx.idempotent('reseller_open_cards', async () => {
        const body = await ctx.body()
        if (!body) return { status: 400, body: { error: { code: 'bad_request', message: '请求体不是合法的 JSON 对象' } } }
        // 礼品卡不带备注（同 Go 的 openCardsRequest）
        const got = await d.open(ctx, { ...body, labels: [] })
        if ('status' in got) return got
        const batchId = randomUUID()
        const now = mockDate().toISOString()
        const cards = d.cards(ctx)
        for (const subId of got.ids) cards.unshift({ id: randomUUID(), batchId, code: cardCode(), unitPrice: got.unit, planId: got.plan.id, subId, redeemedAt: null, createdAt: now })
        return { status: 201, body: { batch_id: batchId, count: got.count, unit_price: got.unit, total: got.total } }
      }),

    'GET /v1/me/reseller/cards': async (ctx) => {
      const r = await d.owner(ctx)
      if (r) ctx.send(200, cardPage(r.cards, ctx.query, (id) => d.subView(ctx, id)))
    },

    'GET /v1/me/reseller/card-batches': async (ctx) => {
      const r = await d.owner(ctx)
      if (r) ctx.send(200, cardBatches(r.cards))
    },

    'GET /v1/me/reseller/card-batches/:id/codes': async (ctx) => {
      const r = await d.owner(ctx)
      if (!r) return
      const codes = batchCodes(r.cards, ctx.params.id ?? '')
      if (codes === null) return ctx.fail(404, 'not_found', '资源不存在或无权访问')
      ctx.send(200, { codes })
    },
  }
}
