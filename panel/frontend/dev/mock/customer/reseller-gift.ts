import { randomUUID } from 'node:crypto'
import { domainToASCII } from 'node:url'
import type { MockModule } from '../types.ts'
import { isUuid, moveBalance, readStrict } from './billing.ts'
import { findPlan, findPrice, PLANS } from './catalog.ts'
import { customerState, gate, linkUrl, newToken } from './fixtures.ts'
import { mockDate } from '../clock.ts'
import { DISABLED, linkAccounts, Refuse, requireActive, rs, run, setGiftAny, unitPrice, type ResellerState } from './reseller.ts'

// 分销礼品卡（Go reseller handler gift_cards.go）。形状、错误码、文案照 Go：
//   GET  /v1/me/reseller/gift-cards              卡列表（status、tail、limit）；只有卡号末尾，带 redeem_url
//   GET  /v1/me/reseller/gift-card-batches       开卡记录
//   POST /v1/me/reseller/gift-cards/open         开卡（幂等 reseller_gift_open，201）
//   POST /v1/me/reseller/gift-cards/reveal       取卡密（不挂幂等）
//   POST /v1/me/reseller/gift-cards/refund       新卡作废、旧卡退款（幂等 reseller_gift_refund）
//   POST /v1/me/reseller/intro                   简介与介绍（204）
//   匿名：POST /v1/redeem/preview、/v1/redeem、/v1/redeem/holder、/v1/redeem/holder/rotate
// 匿名的兑换拿不到分销商会话，卡密放在模块级的表里：开头有三张固定演示卡（取出未兑换、取出未兑换的永久卡、已兑换），
// 分销中心取卡密时把卡登记进来。演示卡密 PD-7K3M-Q9XA-2BHC-W5RT、PD-AAAA-BBBB-CCCC-DDDD 可兑换；
// PD-2222-3333-4444-5555 已兑换，管理编号 G7Q4-M2KX-9TPA、管理密码 demo-pass-1。

const ALPHA = '23456789ABCDEFGHJKMNPQRSTVWXYZ'
const REDEEM_URL = 'https://rsub.example.test/redeem'
const PREFIX = 'PD'
const UNUSABLE = '这个兑换码用不了：可能输错了、已经兑换过或已退款。请核对后再试，或联系卖家。'
const STD = '6f1c2a10-0000-4000-8000-000000000001'
const STD_MONTH = '6f1c2a10-0000-4000-8000-000000000011'
const FOREVER = '6f1c2a10-0000-4000-8000-000000000005'

type Status = 'stock' | 'revealed' | 'redeemed' | 'voided'

interface Card {
  shopManaged?: boolean
  redemption?: { subscriptionId: string; retryToken: string; link: string }
  // 兑换扣款的卡（含历史密码卡）需要找到卖家与原价格档位。
  settlement?: { userId: string; priceId: string }
  id: string
  batchId: string
  planId: string
  body: string
  unit: number
  createdAt: string
  revealedAt: string | null
  redeemedAt: string | null
  voidedAt: string | null
  holder?: { id: string; secret: string; link: string; pending: boolean }
}

interface Batch {
  payOnRedeem: boolean
  id: string
  planId: string
  count: number
  unit: number
  createdAt: string
}

const randomBody = (n: number) => Array.from({ length: n }, () => ALPHA[Math.floor(Math.random() * ALPHA.length)]).join('')
const group = (b: string) => b.match(/.{1,4}/g)!.join('-')
const norm = (raw: unknown, n: number) => {
  const s = (typeof raw === 'string' ? raw : '').toUpperCase().replace(/[^0-9A-Z]/g, '')
  const t = s.slice(-n)
  return t.length === n && [...t].every((c) => ALPHA.includes(c)) ? t : null
}
const statusOf = (c: Card): Status => (c.voidedAt ? 'voided' : c.redeemedAt ? 'redeemed' : c.revealedAt ? 'revealed' : 'stock')
const linkOf = () => `https://rsub.example.test/0123456789ab/${randomBody(22).toLowerCase()}`

// ---- 匿名兑换用的卡密表 ----
const byCode = new Map<string, Card>()
const byHolder = new Map<string, Card>()
function demoCards() {
  byCode.clear()
  byHolder.clear()
  const at = mockDate().toISOString()
  const mk = (body: string, planId: string): Card => ({ id: randomUUID(), batchId: 'demo', planId, body, unit: 1920, createdAt: at, revealedAt: at, redeemedAt: null, voidedAt: null })
  byCode.set('7K3MQ9XA2BHCW5RT', mk('7K3MQ9XA2BHCW5RT', STD))
  byCode.set('AAAABBBBCCCCDDDD', mk('AAAABBBBCCCCDDDD', FOREVER))
  const used = mk('2222333344445555', STD)
  used.redeemedAt = at
  used.holder = { id: 'G7Q4M2KX9TPA', secret: 'demo-pass-1', link: linkOf(), pending: true }
  byCode.set(used.body, used)
  byHolder.set(used.holder.id, used)
}
demoCards()

// ---- 分销商名下的卡 ----
const gifts = new WeakMap<ResellerState, { cards: Card[]; batches: Batch[] }>()
function giftsOf(r: ResellerState) {
  let g = gifts.get(r)
  if (!g) {
    g = { cards: [], batches: [] }
    gifts.set(r, g)
    // 演示：一批 5 张标准版，两张已取出（其中一张已兑换），一张已退款
    const now = mockDate().getTime()
    const at = (d: number) => new Date(now - d * 86400_000).toISOString()
    const b: Batch = { id: randomUUID(), planId: STD, count: 5, unit: 1920, createdAt: at(3), payOnRedeem: false }
    g.batches.push(b)
    for (let i = 0; i < 5; i++) g.cards.unshift({ id: randomUUID(), batchId: b.id, planId: STD, body: randomBody(16), unit: b.unit, createdAt: b.createdAt, revealedAt: null, redeemedAt: null, voidedAt: null })
    g.cards[4]!.revealedAt = at(2)
    g.cards[4]!.redeemedAt = at(1)
    g.cards[3]!.revealedAt = at(1)
    byCode.set(g.cards[3]!.body, g.cards[3]!)
    g.cards[0]!.voidedAt = at(1)
    // 兑换扣款上线后、本店管理上线前的密码卡。
    const legacy: Batch = { id: randomUUID(), planId: STD, count: 1, unit: 2320, createdAt: at(1), payOnRedeem: true }
    g.batches.push(legacy)
    g.cards.unshift({
      id: randomUUID(), batchId: legacy.id, planId: STD, body: randomBody(16), unit: 0,
      settlement: { userId: r.userId, priceId: STD_MONTH }, shopManaged: false,
      createdAt: legacy.createdAt, revealedAt: null, redeemedAt: null, voidedAt: null,
    })
  }
  return g
}

const planName = (id: string) => findPlan(id)?.name ?? ''
const pickIds = (raw: unknown): string[] => {
  const ids = [...new Set((Array.isArray(raw) ? raw : []).filter(isUuid))]
  if (ids.length < 1 || ids.length > 200) throw new Refuse(422, 'validation_failed', '请求参数校验未通过', { ids: '一次选 1–200 张' })
  return ids
}
const own = (cards: Card[], ids: string[]) => {
  const got = ids.map((id) => cards.find((c) => c.id === id))
  if (got.some((c) => !c)) throw new Refuse(404, 'not_found', '有的卡找不到，刷新后再试')
  return got as Card[]
}

function holding(c: Card) {
  const plan = findPlan(c.planId)
  return {
    holder_id: group(c.holder!.id),
    plan_name: plan?.name ?? '',
    state: c.holder!.pending ? 'pending' : 'live',
    period_end: c.holder!.pending ? null : new Date(mockDate().getTime() + 30 * 86400_000).toISOString(),
    permanent: c.planId === FOREVER,
    traffic_limit: plan?.trafficBytes ?? null,
    traffic_used: 0,
    link: c.holder!.link,
  }
}

const fail = (status: number, code: string, message: string) => ({ status, body: { error: { code, message, request_id: randomUUID().slice(0, 8) } } })

setGiftAny((r) => giftsOf(r).cards.length > 0)

const domains = new WeakMap<ResellerState, { host: string; txt: string; status: 'pending' | 'issuing' | 'active' | 'failed' }>()
function domainOf(r: ResellerState) {
  const d = domains.get(r)
  return {
    host: d?.host ?? '', status: d?.status ?? 'none', txt_name: d ? `_pandora.${d.host}` : '', txt_value: d?.txt ?? '',
    target: d ? 'rsub.example.test' : '', redeem_url: d?.status === 'active' ? `https://${d.host}/redeem` : REDEEM_URL,
  }
}

export const resellerGift: MockModule = {
  routes: {
    'GET /v1/me/reseller/domain': async (ctx) => {
      if (!(await gate(ctx))) return
      const r = rs(ctx.user.userId)
      const d = domains.get(r)
      if (d?.status === 'issuing') d.status = 'active'
      ctx.send(200, domainOf(r))
    },
    'POST /v1/me/reseller/domain': async (ctx) => {
      const body = await readStrict(ctx, ['host'])
      if (!body) return
      const r = rs(ctx.user.userId)
      if (r.status !== 'active') return ctx.fail(403, 'forbidden', '暂时不能绑定域名')
      const raw = typeof body.host === 'string' ? body.host.trim() : ''
      if (/[:/?#@\\]/.test(raw)) return ctx.fail(422, 'validation_failed', '请填写完整域名，不含协议、端口和路径')
      const host = domainToASCII(raw)
      if (host.length > 240 || host.split('.').some((part) => part.length > 63)) return ctx.fail(422, 'validation_failed', '域名转换后过长，请缩短域名')
      if (!/^(?:[a-z0-9](?:[a-z0-9-]*[a-z0-9])?\.)+[a-z](?:[a-z0-9-]*[a-z0-9])?$/.test(host)) return ctx.fail(422, 'validation_failed', '请填写完整域名，例如 redeem.example.com')
      if (domains.has(r)) return ctx.fail(409, 'conflict', '请先解绑已有域名')
      domains.set(r, { host, txt: randomUUID(), status: 'pending' })
      ctx.send(200, domainOf(r))
    },
    'POST /v1/me/reseller/domain/verify': async (ctx) => {
      if (!(await readStrict(ctx, []))) return
      const r = rs(ctx.user.userId)
      if (r.status !== 'active') return ctx.fail(403, 'forbidden', '暂时不能验证域名')
      const d = domains.get(r)
      if (!d) return ctx.fail(409, 'conflict', '请先绑定域名')
      if (d.status === 'pending' || d.status === 'failed') d.status = d.host === 'fail.example.test' ? 'failed' : 'issuing'
      ctx.send(200, domainOf(r))
    },
    'DELETE /v1/me/reseller/domain': async (ctx) => {
      const r = rs(ctx.user.userId)
      if (r.status !== 'active') return ctx.fail(403, 'forbidden', '暂时不能解绑域名')
      domains.delete(r)
      ctx.send(200, domainOf(r))
    },
    'POST /v1/me/reseller/gift-cards/lookup': async (ctx) => {
      const body = await readStrict(ctx, ['code'])
      if (!body) return
      const r = rs(ctx.user.userId)
      const code = norm(body.code, 16)
      const c = giftsOf(r).cards.find((card) => card.body === code)
      if (!c?.shopManaged || !c.redemption) return ctx.fail(404, 'not_found', '没找到本店管理的已兑换订阅')
      ctx.send(200, { subscription_id: c.redemption.subscriptionId })
    },
    'GET /v1/me/reseller/gift-cards': async (ctx) => {
      if (!(await gate(ctx))) return
      const r = rs(ctx.user.userId)
      if (r.status === '') return ctx.fail(403, 'forbidden', '你还不是分销商，先提交申请')
      const g = giftsOf(r)
      const status = ctx.query.get('status') ?? ''
      const tail = (ctx.query.get('tail') ?? '').toUpperCase().replace(/[^0-9A-Z]/g, '').slice(-4)
      const counts: Record<string, number> = {}
      for (const c of g.cards) counts[statusOf(c)] = (counts[statusOf(c)] ?? 0) + 1
      const rows = g.cards.filter((c) => (!status || statusOf(c) === status) && (!tail || c.body.endsWith(tail)))
      ctx.send(200, {
        items: rows.slice(0, 200).map((c) => ({
          id: c.id, plan_id: c.planId, plan_name: planName(c.planId), tail: c.body.slice(-4), status: statusOf(c), created_at: c.createdAt,
          revealed_at: c.revealedAt, redeemed_at: c.redeemedAt, voided_at: c.voidedAt, unit_price: c.unit, pay_on_redeem: !!c.settlement,
          shop_managed: !!c.shopManaged, subscription_id: c.redemption?.subscriptionId,
        })),
        total: rows.length,
        counts,
        prefix: PREFIX,
        redeem_url: domainOf(r).redeem_url,
        platform_redeem_url: REDEEM_URL,
      })
    },

    'GET /v1/me/reseller/gift-card-batches': async (ctx) => {
      if (!(await gate(ctx))) return
      const g = giftsOf(rs(ctx.user.userId))
      const items = [...g.batches].reverse().map((b) => {
        const k = { stock: 0, revealed: 0, redeemed: 0, voided: 0 }
        for (const c of g.cards) if (c.batchId === b.id) k[statusOf(c)]++
        return { id: b.id, plan_id: b.planId, plan_name: planName(b.planId), count: b.count, unit_price: b.unit, pay_on_redeem: b.payOnRedeem, total: b.payOnRedeem ? 0 : b.unit * b.count, created_at: b.createdAt, ...k }
      })
      ctx.send(200, { items, total: items.length })
    },

    'POST /v1/me/reseller/gift-cards/open': (ctx) =>
      ctx.idempotent('reseller_gift_open', async () => {
        const body = await ctx.body()
        if (!body || Object.keys(body).some((k) => !['plan_id', 'price_id', 'count', 'pay_on_redeem'].includes(k))) return fail(400, 'bad_request', '请求体不是合法的 JSON 对象')
        if (body.pay_on_redeem !== true) return fail(409, 'conflict', '兑换码已改为兑换时扣款，请刷新页面后再生成')
        return run(() => {
          const r = rs(ctx.user.userId)
          requireActive(r)
          const count = body.count
          if (typeof count !== 'number' || !Number.isInteger(count) || count < 1 || count > 200) throw new Refuse(422, 'validation_failed', '请求参数校验未通过', { count: '一次开 1–200 张' })
          if (!r.enabled) throw new Refuse(403, 'forbidden', DISABLED)
          if (!r.giftReleased) throw new Refuse(503, 'unavailable', '兑换码暂未开放')
          const plan = PLANS.find((p) => p.id === body.plan_id)
          const price = plan && findPrice(plan, body.price_id)
          if (!plan || !price || !plan.allowNew) throw new Refuse(404, 'not_found', '资源不存在或无权访问')
          const unit = unitPrice(price.unit_amount, r.discountBP)
          const g = giftsOf(r)
          const b: Batch = { id: randomUUID(), planId: plan.id, count, unit, createdAt: mockDate().toISOString(), payOnRedeem: true }
          g.batches.push(b)
          const settlement = { userId: ctx.user.userId, priceId: price.id }
          for (let i = 0; i < count; i++) g.cards.unshift({ id: randomUUID(), batchId: b.id, planId: plan.id, body: randomBody(16), unit: 0, settlement, shopManaged: true, createdAt: b.createdAt, revealedAt: null, redeemedAt: null, voidedAt: null })
          return { status: 201, body: { batch_id: b.id, count, unit_price: unit, total: 0 } }
        })
      }),

    'POST /v1/me/reseller/gift-cards/reveal': async (ctx) => {
      const body = await readStrict(ctx, ['ids'])
      if (!body) return
      const res = await run(() => {
        const r = rs(ctx.user.userId)
        requireActive(r)
        const cards = own(giftsOf(r).cards, pickIds(body.ids))
        if (cards.some((c) => c.redeemedAt || c.voidedAt)) throw new Refuse(409, 'conflict', '已使用或已退款的兑换码不能再取出')
        const at = mockDate().toISOString()
        for (const c of cards) {
          c.revealedAt ??= at
          byCode.set(c.body, c)
        }
        return { status: 200, body: { cards: cards.map((c) => ({ id: c.id, code: `${PREFIX}-${group(c.body)}` })) } }
      })
      ctx.send(res.status, res.body)
    },

    'POST /v1/me/reseller/gift-cards/refund': (ctx) =>
      ctx.idempotent('reseller_gift_refund', async () => {
        const body = await ctx.body()
        if (!body) return fail(400, 'bad_request', '请求体不是合法的 JSON 对象')
        return run(() => {
          const r = rs(ctx.user.userId)
          requireActive(r)
          const cards = own(giftsOf(r).cards, pickIds(body.ids))
          if (cards.some((c) => c.voidedAt)) throw new Refuse(409, 'conflict', '这个兑换码已经退过款了')
          if (cards.some((c) => c.redeemedAt || (!c.settlement && c.revealedAt))) throw new Refuse(409, 'conflict', '已取出的兑换码不能自助退款，有问题请提交工单')
          const at = mockDate().toISOString()
          let total = 0
          for (const c of cards) {
            c.voidedAt = at
            total += c.unit
          }
          if (total > 0) {
            moveBalance(customerState(ctx.user.userId), 'refund', total, `兑换码退款 ${cards.length} 个`)
            r.refunds.push({ at, amount: total })
          }
          return { status: 200, body: { count: cards.length, total } }
        })
      }),

    'POST /v1/me/reseller/intro': async (ctx) => {
      const body = await readStrict(ctx, ['tagline', 'intro'])
      if (!body) return
      const res = await run(() => {
        const r = rs(ctx.user.userId)
        requireActive(r)
        const tagline = typeof body.tagline === 'string' ? body.tagline.trim() : ''
        const intro = typeof body.intro === 'string' ? body.intro.replace(/\r\n/g, '\n').trim() : ''
        const fields: Record<string, string> = {}
        if ([...tagline].length > 60 || [...tagline].some((c) => c.charCodeAt(0) < 0x20)) fields.tagline = '简介最多 60 个字，不能换行'
        if ([...intro].length > 500) fields.intro = '介绍最多 500 个字'
        if (Object.keys(fields).length) throw new Refuse(422, 'validation_failed', '请求参数校验未通过', fields)
        r.tagline = tagline
        r.intro = intro
        return { status: 204 }
      })
      ctx.send(res.status, res.body)
    },
  },

  anonymous: {
    'POST /v1/redeem/preview': async (ctx) => {
      const body = (await ctx.body()) ?? {}
      const b = norm(body.code, 16)
      const c = b ? byCode.get(b) : undefined
      if (!c || c.voidedAt || !c.revealedAt) return ctx.fail(409, 'conflict', UNUSABLE)
      const plan = findPlan(c.planId)
      ctx.send(200, { plan_name: plan?.name ?? '', permanent: c.planId === FOREVER, traffic_limit: plan?.trafficBytes ?? null, redeemed: c.redeemedAt !== null, shop_managed: !!c.shopManaged })
    },

    'POST /v1/redeem': async (ctx) => {
      const body = (await ctx.body()) ?? {}
      const b = norm(body.code, 16)
      const c = b ? byCode.get(b) : undefined
      if (!c || c.voidedAt || !c.revealedAt) return ctx.fail(409, 'conflict', UNUSABLE)
      const pw = typeof body.password === 'string' ? body.password : ''
      const retryToken = typeof body.retry_token === 'string' ? body.retry_token.trim() : ''
      if (c.shopManaged && (!retryToken || pw)) return ctx.fail(422, 'validation_failed', '请重新发起兑换')
      if (c.redemption) {
        if (c.redemption.retryToken !== retryToken) return ctx.fail(409, 'conflict', UNUSABLE)
        return ctx.send(200, { link: c.redemption.link, import_url: c.redemption.link })
      }
      if (c.holder) {
        if (c.holder.secret !== pw) return ctx.fail(401, 'unauthorized', '管理密码不对')
        return ctx.send(200, holding(c))
      }
      if (!c.shopManaged && pw.length < 8) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { password: '密码至少 8 位' })
      const at = mockDate().toISOString()
      if (c.settlement) {
        const { userId, priceId } = c.settlement
        const r = rs(userId)
        const state = customerState(userId)
        const plan = findPlan(c.planId)
        const price = plan && findPrice(plan, priceId)
        if (!plan?.allowNew || !price || !giftsOf(r).cards.includes(c)) return ctx.fail(409, 'conflict', UNUSABLE)
        const unit = unitPrice(price.unit_amount, r.discountBP)
        if (!r.enabled || r.status !== 'active' || r.openedToday >= r.dailyLimit || state.balance < unit) return ctx.fail(409, 'conflict', UNUSABLE)
        moveBalance(state, 'balance_hold', -unit, '兑换码兑换')
        r.openedToday++
        c.unit = unit
        if (c.shopManaged) {
          const id = randomUUID()
          const token = newToken()
          const link = linkUrl(token)
          r.subs.unshift({
            id, label: '', planId: plan.id, priceId, periodEnd: null,
            permanent: price.billing_interval === 'one_time' && price.validity_days === null,
            activationPending: true, ended: false, token, lastFetchedAt: null, trafficUsed: 0, createdAt: at, paid: unit, account: '', password: null, sessions: [],
          })
          linkAccounts(r, [id])
          c.redemption = { subscriptionId: id, retryToken, link }
          c.redeemedAt = at
          return ctx.send(200, { link, import_url: link })
        }
        r.giftCharges.push({ at, amount: unit })
      }
      c.redeemedAt = at
      c.holder = { id: randomBody(12), secret: pw, link: linkOf(), pending: true }
      byHolder.set(c.holder.id, c)
      ctx.send(200, holding(c))
    },

    'POST /v1/redeem/holder': async (ctx) => {
      const body = (await ctx.body()) ?? {}
      const id = norm(body.holder_id, 12)
      const c = id ? byHolder.get(id) : undefined
      if (!c || c.holder!.secret !== body.password) return ctx.fail(401, 'unauthorized', '管理编号或密码不对')
      ctx.send(200, holding(c))
    },

    'POST /v1/redeem/holder/rotate': async (ctx) => {
      const body = (await ctx.body()) ?? {}
      const id = norm(body.holder_id, 12)
      const c = id ? byHolder.get(id) : undefined
      if (!c || c.holder!.secret !== body.password) return ctx.fail(401, 'unauthorized', '管理编号或密码不对')
      c.holder!.link = linkOf()
      ctx.send(200, holding(c))
    },
  },
}

// STD_MONTH 留给测试按价格开卡
export const GIFT_DEMO = { plan: STD, price: STD_MONTH }
