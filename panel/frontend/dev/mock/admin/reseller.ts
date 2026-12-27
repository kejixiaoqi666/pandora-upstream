import type { Json, MockContext, MockModule } from '../types.ts'
import { recordAdminAudit } from './security-audit.ts'
import { userStore } from './users.ts'
import { mockNow, mockDate } from '../clock.ts'
import { customLinesCheck } from '../reseller-lines.ts'

// ---------------------------------------------------------------------------
// 后台「分销」（镜像 reseller/handler 的 RegisterAdmin 与 settings 的 v1/settings/reseller）：
// GET /v1/reseller/applications、POST …/:id/approve|reject（204）、GET /v1/resellers、GET /v1/resellers/:id/stats、PATCH /v1/resellers/:id（204）、
// GET|POST /v1/settings/reseller（整份写，缺字段 422「必填」）。都只要登录，没有幂等。校验文案照 Go。
// 用户端「分销中心」在另一个进程（dev/mock/customer/reseller.ts），两边状态不互通。
// ---------------------------------------------------------------------------

interface App {
  id: string
  user_id: string
  contact: string
  channel: string
  expected_volume: string
  status: 'pending' | 'approved' | 'rejected'
  reject_reason: string
  created_at: string
  reviewed_at: string | null
}
interface Member {
  user_id: string
  status: 'active' | 'suspended'
  brand_name: string
  /** 分销商填的 TG 群链接，空串 = 没填 */
  telegram_url: string
  /** 加群按钮文字，空串 = 缺省文字 */
  telegram_label: string
  /** 分销商自己店铺的续费页，空串 = 没填 */
  renew_url: string
  custom_lines: string[]
  /** 分销商填的品牌简介与介绍（礼品卡导入页显示） */
  tagline?: string
  intro?: string
  note: string
  /** 专属折扣（万分比）；null = 跟统一折扣（同 Go 00150） */
  discount_bp: number | null
  /** 专属每天上限（份）；null = 跟统一上限（同 Go 00193） */
  daily_limit: number | null
  approved_at: string
  /** 卖出的份数与花费、销毁退回（分），累计与本月；没卖过的不写，列表按全零给（同 Go 的 sales） */
  sales?: { all: SalesTotals; month: SalesTotals }
}
interface SalesTotals {
  opened: number
  renewed: number
  spent: number
  refunded: number
}
const NO_SALES = { all: { opened: 0, renewed: 0, spent: 0, refunded: 0 }, month: { opened: 0, renewed: 0, spent: 0, refunded: 0 } }

/** 近 30 天每天一行，起伏固定；本月、近 7 天从这些天里加出来的才对得上，所以本月的合计按权重摊到本月的每一天 */
function statsOf(sales: NonNullable<Member['sales']>) {
  const now = mockDate()
  const dates = Array.from({ length: 30 }, (_, i) => new Date(now.getFullYear(), now.getMonth(), now.getDate() - 29 + i))
  const inMonth = dates.filter((d) => d.getMonth() === now.getMonth())
  const weight = (d: Date) => [5, 3, 4, 6, 8, 11, 9][d.getDay()]! + ((d.getDate() * 7) % 5)
  const all = inMonth.reduce((n, d) => n + weight(d), 0)
  let seen = 0
  const days = dates.map((d) => {
    const date = `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`
    const w = weight(d)
    const mine = d.getMonth() === now.getMonth()
    const part = (n: number) => (mine ? Math.floor((n * (seen + w)) / all) - Math.floor((n * seen) / all) : Math.floor((n * w) / all))
    const row = { date, opened: part(sales.month.opened), renewed: part(sales.month.renewed), spent: part(sales.month.spent / 100) * 100, refunded: 0, destroyed: 0 }
    if (mine) seen += w
    return row
  })
  const back = days.at(-3)!
  back.refunded = sales.month.refunded
  const sum = (rows: typeof days) =>
    rows.reduce((t, d) => ({ opened: t.opened + d.opened, renewed: t.renewed + d.renewed, spent: t.spent + d.spent, refunded: t.refunded + d.refunded, destroyed: 0 }), { opened: 0, renewed: 0, spent: 0, refunded: 0, destroyed: 0 })
  return { today: sum(days.slice(-1)), week: sum(days.slice(-7)), month: { ...sales.month, destroyed: 0 }, all: { ...sales.all, destroyed: 0 }, days }
}

const DISCOUNT_BP_MAX = 9000
const DAILY_LIMIT_MAX = 2000

const dayAgo = (d: number) => new Date(mockNow() - d * 86_400_000).toISOString()
const u = (i: number) => userStore[i]!

// 种子：两条待审、一条已驳回、两位分销商（一位暂停）
/** 待审申请数：仪表盘待办与侧栏角标同一份数据（单向 import，本文件不 import dash.ts） */
export function pendingApplicationCount(): number {
  return apps.filter((a) => a.status === 'pending').length
}

const apps: App[] = [
  { id: 'ae5e0000-0000-4000-8000-000000000001', user_id: u(3).id, contact: 'Telegram @demo_seller', channel: '自己的发卡网，主要卖给游戏玩家\n也在两个群里卖', expected_volume: '每月 300 份左右', status: 'pending', reject_reason: '', created_at: dayAgo(0.2), reviewed_at: null },
  { id: 'ae5e0000-0000-4000-8000-000000000002', user_id: u(8).id, contact: 'seller-b@example.com', channel: '', expected_volume: '', status: 'pending', reject_reason: '', created_at: dayAgo(1), reviewed_at: null },
  { id: 'ae5e0000-0000-4000-8000-000000000003', user_id: u(12).id, contact: 'QQ 10001', channel: '闲鱼', expected_volume: '50', status: 'rejected', reject_reason: '渠道说明太少，补充后再申请', created_at: dayAgo(6), reviewed_at: dayAgo(5) },
  { id: 'ae5e0000-0000-4000-8000-000000000004', user_id: u(5).id, contact: 'Telegram @star_shop', channel: '独角数卡店铺', expected_volume: '每天 50 份', status: 'approved', reject_reason: '', created_at: dayAgo(20), reviewed_at: dayAgo(19) },
  { id: 'ae5e0000-0000-4000-8000-000000000005', user_id: u(9).id, contact: 'Telegram @old_shop', channel: '异次元发卡', expected_volume: '每天 20 份', status: 'approved', reject_reason: '', created_at: dayAgo(40), reviewed_at: dayAgo(39) },
]
let members: Member[] = [
  { user_id: u(5).id, status: 'active', brand_name: '星河加速', telegram_url: 'https://t.me/+StarDemo', telegram_label: '进群领教程，售后找群主', renew_url: 'https://shop.example.test/renew?gid=5', custom_lines: ['官网 star.example.test', 'TG 群 @star_demo'], tagline: '稳定好用，售后 24 小时在线', intro: '使用遇到问题请联系店铺客服。', note: '月结，渠道稳定', discount_bp: 3000, daily_limit: 50, approved_at: dayAgo(19),
    sales: { all: { opened: 1268, renewed: 342, spent: 3381600, refunded: 12600 }, month: { opened: 186, renewed: 57, spent: 510300, refunded: 2100 } } },
  { user_id: u(9).id, status: 'suspended', brand_name: '', telegram_url: 'https://t.me/old_shop_group', telegram_label: '', renew_url: '', custom_lines: [], note: '客户投诉多，先暂停', discount_bp: null, daily_limit: null, approved_at: dayAgo(39),
    sales: { all: { opened: 75, renewed: 4, spent: 189600, refunded: 48000 }, month: { opened: 0, renewed: 0, spent: 0, refunded: 4800 } } },
]
const settings = { enabled: true, discount_bp: 2000, daily_limit: 200, gift_card_prefix: 'PD' }

// 专属折扣的范围（同 Go 的 ownDiscountProblem）
const OWN_DISCOUNT_RANGE = `折扣要在 0 到 ${DISCOUNT_BP_MAX / 100}% 之间`

// confirm_above_unified 是 bool（同 Go 的 approveRequest / updateResellerRequest），别的类型 400
function confirmFlagOk(ctx: MockContext, body: Record<string, unknown>): boolean {
  const v = body.confirm_above_unified
  if (v === undefined || v === null || typeof v === 'boolean') return true
  ctx.fail(400, 'bad_request', '字段 "confirm_above_unified" 类型不正确')
  return false
}

// 比当时的统一折扣更优惠又没确认：409，fields 带 reason 与统一折扣（同 Go 的 aboveUnified）
function aboveUnifiedOk(ctx: MockContext, bp: number, confirmed: boolean): boolean {
  if (bp <= settings.discount_bp || confirmed) return true
  ctx.fail(409, 'conflict', `专属折扣比统一折扣（${settings.discount_bp / 100}%）更优惠，确认后再保存`, {
    reason: 'discount_above_unified',
    unified_discount_bp: String(settings.discount_bp),
  })
  return false
}

const emailOf = (id: string) => userStore.find((x) => x.id === id)?.email ?? ''
const runeLen = (s: string) => [...s].length
const hasControl = (s: string, allowNewline = false) => [...s].some((c) => (c.charCodeAt(0) < 0x20 && !(allowNewline && c === '\n')) || c.charCodeAt(0) === 0x7f)

/** pagination.Parse 的假实现：非法 422，超上限截到上限 */
function page(ctx: MockContext): { limit: number; offset: number } | null {
  const l = ctx.query.get('limit')
  const o = ctx.query.get('offset')
  const limit = l === null ? 20 : Number(l)
  const offset = o === null ? 0 : Number(o)
  if (!Number.isInteger(limit) || limit < 1 || !Number.isInteger(offset) || offset < 0) {
    ctx.fail(422, 'validation_failed', '请求参数校验未通过', { limit: '分页参数不正确' })
    return null
  }
  return { limit: Math.min(limit, 100), offset }
}

function strictBody(ctx: MockContext, body: Json | null, allowed: readonly string[]): body is Json {
  if (!body || Object.keys(body).some((k) => !allowed.includes(k))) {
    ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
    return false
  }
  return true
}

function lockPending(ctx: MockContext): App | null {
  const a = apps.find((x) => x.id === ctx.params.id)
  if (!a) {
    ctx.fail(404, 'not_found', '资源不存在或无权访问')
    return null
  }
  if (a.status !== 'pending') {
    ctx.fail(409, 'conflict', '这条申请已经审核过了')
    return null
  }
  return a
}

export const reseller: MockModule = {
  routes: {
    'GET /v1/reseller/applications': (ctx) => {
      const status = ctx.query.get('status') ?? ''
      if (!['', 'pending', 'approved', 'rejected'].includes(status)) {
        return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { status: '状态只能是 pending、approved、rejected' })
      }
      const p = page(ctx)
      if (!p) return
      const rows = apps.filter((a) => !status || a.status === status).sort((a, b) => b.created_at.localeCompare(a.created_at))
      ctx.send(200, {
        items: rows.slice(p.offset, p.offset + p.limit).map((a) => ({ ...a, email: emailOf(a.user_id) })),
        total: rows.length,
        pending: apps.filter((a) => a.status === 'pending').length,
      })
    },
    'POST /v1/reseller/applications/:id/approve': async (ctx) => {
      // 请求体可省；discount_bp、daily_limit 省掉或 null 跟统一值（同 Go 的 approveRequest）
      const body = (await ctx.body()) ?? {}
      if (!strictBody(ctx, body, ['discount_bp', 'daily_limit', 'confirm_above_unified'])) return
      for (const k of ['discount_bp', 'daily_limit'] as const) {
        const v = body[k]
        if (v !== undefined && v !== null && (typeof v !== 'number' || !Number.isInteger(v))) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      }
      if (!confirmFlagOk(ctx, body)) return
      const discount = typeof body.discount_bp === 'number' ? body.discount_bp : null
      const limit = typeof body.daily_limit === 'number' ? body.daily_limit : null
      const fields: Record<string, string> = {}
      if (discount !== null && (discount < 0 || discount > DISCOUNT_BP_MAX)) fields.discount_bp = OWN_DISCOUNT_RANGE
      if (limit !== null && (limit < 1 || limit > DAILY_LIMIT_MAX)) fields.daily_limit = `每天上限要在 1 到 ${DAILY_LIMIT_MAX} 份之间，留空跟统一上限`
      if (Object.keys(fields).length > 0) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', fields)
      const a = lockPending(ctx)
      if (!a) return
      // 同 Go：申请不存在、已审核过先说，再问要不要确认
      if (discount !== null && !aboveUnifiedOk(ctx, discount, body.confirm_above_unified === true)) return
      const now = mockDate().toISOString()
      a.status = 'approved'
      a.reviewed_at = now
      const m = members.find((x) => x.user_id === a.user_id)
      // 同 Go 的 UpsertReseller：以前做过分销商的恢复成 active，折扣与上限按这次填的
      if (m) Object.assign(m, { status: 'active', approved_at: now, discount_bp: discount, daily_limit: limit })
      else members = [{ user_id: a.user_id, status: 'active', brand_name: '', telegram_url: '', telegram_label: '', renew_url: '', custom_lines: [], note: '', discount_bp: discount, daily_limit: limit, approved_at: now }, ...members]
      recordAdminAudit(ctx, { action: 'reseller.approved', resource_type: 'reseller_application', resource_id: a.id })
      ctx.send(204)
    },
    'POST /v1/reseller/applications/:id/reject': async (ctx) => {
      const body = await ctx.body()
      if (!strictBody(ctx, body, ['reason'])) return
      if (body.reason !== undefined && typeof body.reason !== 'string') return ctx.fail(400, 'bad_request', '字段 "reason" 类型不正确')
      const reason = String(body.reason ?? '').trim()
      if (runeLen(reason) > 200 || hasControl(reason, true)) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { reason: '原因最多 200 个字' })
      const a = lockPending(ctx)
      if (!a) return
      a.status = 'rejected'
      a.reject_reason = reason
      a.reviewed_at = mockDate().toISOString()
      recordAdminAudit(ctx, { action: 'reseller.rejected', resource_type: 'reseller_application', resource_id: a.id, reason })
      ctx.send(204)
    },
    'GET /v1/reseller/subscription-lookup': (ctx) => {
      const id = '00000000-0000-4000-8000-00000abc1234'
      const q = ctx.query.get('q')?.trim().toLowerCase()
      ctx.send(200, members[0] && (q === id || q === id.slice(-8)) ? [{ id, owner: members[0].user_id, plan: '月付套餐', label: '山茶' }] : [])
    },
    'GET /v1/resellers': (ctx) => {
      const status = ctx.query.get('status') ?? ''
      if (!['', 'active', 'suspended'].includes(status)) {
        return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { status: '状态只能是 active、suspended' })
      }
      const p = page(ctx)
      if (!p) return
      const rows = members.filter((m) => !status || m.status === status).sort((a, b) => b.approved_at.localeCompare(a.approved_at))
      ctx.send(200, { items: rows.slice(p.offset, p.offset + p.limit).map((m) => ({ tagline: '', intro: '', sales: NO_SALES, ...m, email: emailOf(m.user_id) })), total: rows.length })
    },
    'GET /v1/resellers/:id/stats': (ctx) => {
      const m = members.find((x) => x.user_id === ctx.params.id)
      if (!m) return ctx.fail(404, 'not_found', '不存在或已删除')
      ctx.send(200, statsOf(m.sales ?? NO_SALES))
    },
    'PATCH /v1/resellers/:id': async (ctx) => {
      const body = await ctx.body()
      if (!strictBody(ctx, body, ['status', 'note', 'discount_bp', 'daily_limit', 'clear_telegram_url', 'clear_renew_url', 'clear_intro', 'custom_lines', 'confirm_above_unified'])) return
      if (!confirmFlagOk(ctx, body)) return
      // discount_bp：不传不改、null 改回统一折扣、整数是专属折扣（同 Go 的 updateResellerRequest）
      const hasDiscount = Object.prototype.hasOwnProperty.call(body, 'discount_bp')
      const discount = body.discount_bp
      if (hasDiscount && discount !== null && (typeof discount !== 'number' || !Number.isInteger(discount))) {
        return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { discount_bp: '折扣要填整数（万分比）或留空跟统一折扣' })
      }
      if (hasDiscount && typeof discount === 'number' && (discount < 0 || discount > DISCOUNT_BP_MAX)) {
        return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { discount_bp: OWN_DISCOUNT_RANGE })
      }
      // daily_limit 同理：不传不改、null 改回统一上限、整数是专属上限
      const hasLimit = Object.prototype.hasOwnProperty.call(body, 'daily_limit')
      const limit = body.daily_limit
      if (hasLimit && limit !== null && (typeof limit !== 'number' || !Number.isInteger(limit))) {
        return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { daily_limit: '每天上限要填整数或留空跟统一上限' })
      }
      if (hasLimit && typeof limit === 'number' && (limit < 1 || limit > DAILY_LIMIT_MAX)) {
        return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { daily_limit: `每天上限要在 1 到 ${DAILY_LIMIT_MAX} 份之间，留空跟统一上限` })
      }
      if (body.clear_telegram_url !== undefined && typeof body.clear_telegram_url !== 'boolean') return ctx.fail(400, 'bad_request', '字段 "clear_telegram_url" 类型不正确')
      for (const k of ['status', 'note'] as const) {
        if (body[k] !== undefined && body[k] !== null && typeof body[k] !== 'string') return ctx.fail(400, 'bad_request', `字段 "${k}" 类型不正确`)
      }
      const status = typeof body.status === 'string' ? body.status : undefined
      if (status !== undefined && status !== 'active' && status !== 'suspended') {
        return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { status: '状态只能是 active、suspended' })
      }
      const note = typeof body.note === 'string' ? body.note.trim() : undefined
      if (note !== undefined && (runeLen(note) > 200 || hasControl(note, true))) {
        return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { note: '备注最多 200 个字' })
      }
      if (body.clear_renew_url !== undefined && typeof body.clear_renew_url !== 'boolean') return ctx.fail(400, 'bad_request', '字段 "clear_renew_url" 类型不正确')
      // custom_lines：不传不改，[] 清掉（同 Go 的 ResellerUpdate.CustomLines）
      const lines = body.custom_lines === undefined || body.custom_lines === null ? undefined : customLinesCheck(body.custom_lines)
      if (lines === null) return ctx.fail(400, 'bad_request', '字段 "custom_lines" 类型不正确')
      if (lines && 'problem' in lines) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { custom_lines: lines.problem })
      const m = members.find((x) => x.user_id === ctx.params.id)
      if (!m) return ctx.fail(404, 'not_found', '资源不存在或无权访问')
      // 同通过申请：比统一折扣更优惠的要确认；只问改动，存量原样带回不用确认（同 Go 的 aboveUnified）
      if (hasDiscount && typeof discount === 'number' && discount !== m.discount_bp && !aboveUnifiedOk(ctx, discount, body.confirm_above_unified === true)) return
      // 同值不写、不审计（同 Go）
      if (hasDiscount && (discount ?? null) !== m.discount_bp) {
        m.discount_bp = (discount as number | null) ?? null
        recordAdminAudit(ctx, { action: 'reseller.discount_changed', resource_type: 'user', resource_id: m.user_id })
      }
      if (hasLimit && (limit ?? null) !== m.daily_limit) {
        m.daily_limit = (limit as number | null) ?? null
        recordAdminAudit(ctx, { action: 'reseller.daily_limit_changed', resource_type: 'user', resource_id: m.user_id })
      }
      if (status !== undefined && status !== m.status) {
        m.status = status
        recordAdminAudit(ctx, { action: 'reseller.status_changed', resource_type: 'user', resource_id: m.user_id })
      }
      if (note !== undefined && note !== m.note) {
        m.note = note
        recordAdminAudit(ctx, { action: 'reseller.note_changed', resource_type: 'user', resource_id: m.user_id })
      }
      // 后台只能清掉，不能代填（同 Go 的 ClearTelegram）
      if (body.clear_intro === true && (m.tagline || m.intro)) {
        m.tagline = ''
        m.intro = ''
        recordAdminAudit(ctx, { action: 'reseller.intro_changed', resource_type: 'user', resource_id: m.user_id })
      }
      // 按钮文字随链接一起清（同 Go）
      if (body.clear_telegram_url === true && (m.telegram_url !== '' || m.telegram_label !== '')) {
        m.telegram_url = ''
        m.telegram_label = ''
        recordAdminAudit(ctx, { action: 'reseller.telegram_changed', resource_type: 'user', resource_id: m.user_id })
      }
      if (body.clear_renew_url === true && m.renew_url !== '') {
        m.renew_url = ''
        recordAdminAudit(ctx, { action: 'reseller.renew_url_changed', resource_type: 'user', resource_id: m.user_id })
      }
      if (lines && lines.lines.join('\n') !== m.custom_lines.join('\n')) {
        m.custom_lines = lines.lines
        recordAdminAudit(ctx, { action: 'reseller.custom_lines_changed', resource_type: 'user', resource_id: m.user_id })
      }
      ctx.send(204)
    },
    'GET /v1/settings/reseller': (ctx) => {
      ctx.send(200, { ...settings })
    },
    'POST /v1/settings/reseller': async (ctx) => {
      const body = await ctx.body()
      if (!strictBody(ctx, body, ['enabled', 'discount_bp', 'daily_limit', 'gift_card_prefix'])) return
      if (body.enabled !== undefined && body.enabled !== null && typeof body.enabled !== 'boolean') return ctx.fail(400, 'bad_request', '字段 "enabled" 类型不正确')
      for (const k of ['discount_bp', 'daily_limit'] as const) {
        const v = body[k]
        if (v !== undefined && v !== null && (typeof v !== 'number' || !Number.isInteger(v))) return ctx.fail(400, 'bad_request', `字段 "${k}" 类型不正确`)
      }
      const fields: Record<string, string> = {}
      for (const k of ['enabled', 'discount_bp', 'daily_limit'] as const) if (body[k] === undefined || body[k] === null) fields[k] = '必填'
      if (Object.keys(fields).length) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', fields)
      const bp = body.discount_bp as number
      const limit = body.daily_limit as number
      if (bp < 0 || bp > DISCOUNT_BP_MAX) fields.discount_bp = `折扣要在 0 到 ${DISCOUNT_BP_MAX / 100}% 之间`
      if (limit < 1 || limit > DAILY_LIMIT_MAX) fields.daily_limit = `每天上限要在 1 到 ${DAILY_LIMIT_MAX} 份之间`
      if (Object.keys(fields).length) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', fields)
      // 卡密前缀可省（省了保留原值），同 Go setResellerSettingsRequest
      const prefix = typeof body.gift_card_prefix === 'string' ? body.gift_card_prefix.trim().toUpperCase() : settings.gift_card_prefix
      if (!/^[0-9A-Z]{0,8}$/.test(prefix)) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { gift_card_prefix: '卡密前缀最多 8 位，只能是字母和数字' })
      const next = { enabled: body.enabled as boolean, discount_bp: bp, daily_limit: limit, gift_card_prefix: prefix }
      if (JSON.stringify(next) !== JSON.stringify(settings)) {
        Object.assign(settings, next)
        recordAdminAudit(ctx, { action: 'settings.reseller_updated', resource_type: null, resource_id: null })
      }
      ctx.send(200, { ...settings })
    },
  },
}
