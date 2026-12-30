import { randomUUID } from 'node:crypto'
import { domainToASCII } from 'node:url'
import type { MockModule } from '../types.ts'
import { isUuid, moveBalance, readStrict } from './billing.ts'
import { findPlan, findPrice, PLANS } from './catalog.ts'
import { customerState, gate, linkUrl, newToken } from './fixtures.ts'
import { mockDate } from '../clock.ts'
import { DISABLED, Refuse, requireActive, rs, run, setGiftAny, unitPrice, type ResellerState } from './reseller.ts'

// 分销礼品卡（Go reseller handler gift_cards.go）。形状、错误码、文案照 Go：
//   GET  /v1/me/reseller/gift-cards              卡列表（status、tail、limit）；只有卡号末尾，带 redeem_url
//   GET  /v1/me/reseller/gift-card-batches       开卡记录
//   POST /v1/me/reseller/gift-cards/open         开卡（幂等 reseller_gift_open，201）
//   POST /v1/me/reseller/gift-cards/reveal       取卡密（不挂幂等）
//   POST /v1/me/reseller/gift-cards/void         作废没兑换的本店管理码（幂等 reseller_gift_void）
//   POST /v1/me/reseller/intro                   简介与介绍（204）
//   匿名：POST /v1/redeem/preview、/v1/redeem
// 匿名的兑换拿不到分销商会话，卡密放在模块级的表里：开头有三张固定演示卡（取出未兑换、取出未兑换的永久卡、已兑换），
// 分销中心取卡密时把卡登记进来。演示卡密 PD-7K3M-Q9XA-2BHC-W5RT、PD-AAAA-BBBB-CCCC-DDDD 可兑换（演示卡不扣款）；
// PD-2222-3333-4444-5555 已兑换。旧密码卡已下线：分销商名下只留历史记录，不能取出、作废或兑换。

const ALPHA = '23456789ABCDEFGHJKMNPQRSTVWXYZ'
const REDEEM_URL = 'https://rsub.example.test/redeem'
const PREFIX = 'PD'
const UNUSABLE = '这个兑换码用不了：可能输错了或已作废。请核对后再试，或联系卖家。'
const STD = '6f1c2a10-0000-4000-8000-000000000001'
const STD_MONTH = '6f1c2a10-0000-4000-8000-000000000011'
const FOREVER = '6f1c2a10-0000-4000-8000-000000000005'

type Status = 'stock' | 'revealed' | 'redeemed' | 'voided'

interface Card {
  shopManaged?: boolean
  redemption?: { subscriptionId: string; link: string }
  // 兑换扣款的卡需要找到卖家与原价格档位；演示卡没有，兑换不扣款。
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
function demoCards() {
  byCode.clear()
  const at = mockDate().toISOString()
  const mk = (body: string, planId: string): Card => ({ id: randomUUID(), batchId: 'demo', planId, body, unit: 0, shopManaged: true, createdAt: at, revealedAt: at, redeemedAt: null, voidedAt: null })
  byCode.set('7K3MQ9XA2BHCW5RT', mk('7K3MQ9XA2BHCW5RT', STD))
  byCode.set('AAAABBBBCCCCDDDD', mk('AAAABBBBCCCCDDDD', FOREVER))
  const used = mk('2222333344445555', STD)
  used.redeemedAt = at
  used.redemption = { subscriptionId: randomUUID(), link: linkOf() }
  byCode.set(used.body, used)
}
demoCards()

// ---- 分销商名下的卡 ----
const gifts = new WeakMap<ResellerState, { cards: Card[]; batches: Batch[] }>()
function giftsOf(r: ResellerState) {
  let g = gifts.get(r)
  if (!g) {
    g = { cards: [], batches: [] }
    gifts.set(r, g)
    // 演示：下线前的一批 2 张旧密码卡（一张已兑换、一张已退款），只剩历史记录
    const now = mockDate().getTime()
    const at = (d: number) => new Date(now - d * 86400_000).toISOString()
    const legacy: Batch = { id: randomUUID(), planId: STD, count: 2, unit: 1920, createdAt: at(3), payOnRedeem: false }
    g.batches.push(legacy)
    const old = (redeemed: boolean): Card => ({
      id: randomUUID(), batchId: legacy.id, planId: STD, body: randomBody(16), unit: legacy.unit, createdAt: legacy.createdAt,
      revealedAt: redeemed ? at(2) : null, redeemedAt: redeemed ? at(1) : null, voidedAt: redeemed ? null : at(2),
    })
    g.cards.unshift(old(true), old(false))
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
  if (got.some((c) => !c!.shopManaged)) throw new Refuse(409, 'conflict', '旧密码卡已停用，有问题请提交工单')
  return got as Card[]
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
          subscription_id: c.redemption?.subscriptionId,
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
          const ids: string[] = []
          for (let i = 0; i < count; i++) {
            const id = randomUUID()
            ids.push(id)
            g.cards.unshift({ id, batchId: b.id, planId: plan.id, body: randomBody(16), unit: 0, settlement, shopManaged: true, createdAt: b.createdAt, revealedAt: null, redeemedAt: null, voidedAt: null })
          }
          return { status: 201, body: { batch_id: b.id, card_ids: ids, count, unit_price: unit, total: 0 } }
        })
      }),

    'POST /v1/me/reseller/gift-cards/reveal': async (ctx) => {
      const body = await readStrict(ctx, ['ids'])
      if (!body) return
      const res = await run(() => {
        const r = rs(ctx.user.userId)
        requireActive(r)
        const cards = own(giftsOf(r).cards, pickIds(body.ids))
        if (cards.some((c) => c.redeemedAt || c.voidedAt)) throw new Refuse(409, 'conflict', '已兑换或已作废的兑换码不能再取出')
        const at = mockDate().toISOString()
        for (const c of cards) {
          c.revealedAt ??= at
          byCode.set(c.body, c)
        }
        return { status: 200, body: { cards: cards.map((c) => ({ id: c.id, code: `${PREFIX}-${group(c.body)}` })) } }
      })
      ctx.send(res.status, res.body)
    },

    'POST /v1/me/reseller/gift-cards/void': (ctx) =>
      ctx.idempotent('reseller_gift_void', async () => {
        const body = await ctx.body()
        if (!body) return fail(400, 'bad_request', '请求体不是合法的 JSON 对象')
        return run(() => {
          const r = rs(ctx.user.userId)
          requireActive(r)
          const cards = own(giftsOf(r).cards, pickIds(body.ids))
          if (cards.some((c) => c.voidedAt)) throw new Refuse(409, 'conflict', '这个兑换码已经作废了')
          if (cards.some((c) => c.redeemedAt)) throw new Refuse(409, 'conflict', '已兑换的兑换码不能作废')
          const at = mockDate().toISOString()
          for (const c of cards) c.voidedAt = at
          return { status: 200, body: { count: cards.length } }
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
      if (!c?.shopManaged || c.voidedAt || !c.revealedAt) return ctx.fail(409, 'conflict', UNUSABLE)
      const plan = findPlan(c.planId)
      ctx.send(200, { plan_name: plan?.name ?? '', permanent: c.planId === FOREVER, traffic_limit: plan?.trafficBytes ?? null, redeemed: c.redeemedAt !== null })
    },

    'POST /v1/redeem': async (ctx) => {
      const body = (await ctx.body()) ?? {}
      const b = norm(body.code, 16)
      const c = b ? byCode.get(b) : undefined
      if (!c?.shopManaged || c.voidedAt || !c.revealedAt) return ctx.fail(409, 'conflict', UNUSABLE)
      const retryToken = typeof body.retry_token === 'string' ? body.retry_token.trim() : ''
      if (!retryToken) return ctx.fail(422, 'validation_failed', '请刷新页面后重新兑换')
      if (c.redemption) {
        // 凭码取回（Go redeemAgain）：给那份订阅当前的链接，卖家销毁了就说已停用
        const sub = c.settlement && rs(c.settlement.userId).subs.find((x) => x.id === c.redemption?.subscriptionId)
        if (sub?.ended) return ctx.fail(409, 'conflict', '这份订阅已被卖家停用，不能再取回链接。请联系卖家。')
        const link = sub ? linkUrl(sub.token) : c.redemption.link
        return ctx.send(200, { ...holdingOf(c.planId), link, import_url: link })
      }
      const at = mockDate().toISOString()
      if (!c.settlement) {
        c.redemption = { subscriptionId: randomUUID(), link: linkOf() }
        c.redeemedAt = at
        return ctx.send(200, { ...holdingOf(c.planId), link: c.redemption.link, import_url: c.redemption.link })
      }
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
      const id = randomUUID()
      const token = newToken()
      const link = linkUrl(token)
      r.subs.unshift({
        id, label: '', planId: plan.id, priceId, periodEnd: null,
        permanent: price.billing_interval === 'one_time' && price.validity_days === null,
        activationPending: true, ended: false, token, lastFetchedAt: null, trafficUsed: 0, createdAt: at, paid: unit, account: '', password: null, sessions: [],
      })
      c.redemption = { subscriptionId: id, link }
      c.redeemedAt = at
      ctx.send(200, { ...holdingOf(c.planId), link, import_url: link })
    },
  },
}

// 兑换回答里除链接外的几项（Go holdingResponse）：演示里兑换出的订阅都还没开始计时
function holdingOf(planId: string) {
  const plan = findPlan(planId)
  return { plan_name: plan?.name ?? '', state: 'pending', period_end: null, permanent: planId === FOREVER, traffic_limit: plan?.trafficBytes ?? null, traffic_used: 0 }
}

// STD_MONTH 留给测试按价格开卡
export const GIFT_DEMO = { plan: STD, price: STD_MONTH }
