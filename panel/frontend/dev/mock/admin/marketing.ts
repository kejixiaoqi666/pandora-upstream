import { randomUUID } from 'node:crypto'
import type { Json, MockModule } from '../types.ts'
import { mockNow, mockDate } from '../clock.ts'
import { WITHDRAW_METHODS, awaitingReview, commission, reviewEntries, usdtPaidErrors, withdrawals } from './marketing-commission.ts'
import { COUPON_FIELDS, coupons, normalizeCoupon, randomCode, redemptions, safePrefix } from './marketing-coupons.ts'
import type { Coupon } from './marketing-coupons.ts'
import {
  CONDITION_FIELDS,
  LIMIT_FIELDS,
  PRIZE_FIELDS,
  REWARD_FIELDS,
  batchView,
  batches,
  codeView,
  codes,
  csvCell,
  mask,
  mintBatch,
  rewardsError,
  templateView,
  templates,
  usages,
} from './marketing-giftcards.ts'
import type { Code, Rewards, Template } from './marketing-giftcards.ts'
import { UUID, err, int, invalid, notFound, page, reply, text, unknownField } from './marketing-shared.ts'

// ---------------------------------------------------------------------------
// 路由
// ---------------------------------------------------------------------------
/** 已经不能用的券（照 Go repo/coupons.go 的 couponUnusable）：过了结束时间或总次数用完；种子另有 expired / exhausted 两个状态 */
const couponUnusable = (c: Coupon) =>
  c.status === 'expired' ||
  c.status === 'exhausted' ||
  (c.valid_until != null && new Date(c.valid_until).getTime() <= mockNow()) ||
  (c.max_redemptions != null && c.redeemed_count >= c.max_redemptions)

export const marketing: MockModule = {
  routes: {
    // --- 优惠券 -----------------------------------------------------------
    'GET /v1/coupons': (ctx) => {
      const q = text(ctx.query.get('q')).toLowerCase()
      const status = ctx.query.get('status') ?? ''
      const { limit, offset } = page(ctx.query, 25, 200)
      const hit = coupons
        .filter((c) => (!q || c.code.toLowerCase().includes(q) || c.name.toLowerCase().includes(q)) && (!status || c.status === status))
        // 与真后端同序：还能用的在前（repo/coupons.go 的 couponUnusable），各自按创建时间从新到旧
        .sort((a, b) => Number(couponUnusable(a)) - Number(couponUnusable(b)) || b.created_at.localeCompare(a.created_at))
      ctx.send(200, { coupons: hit.slice(offset, offset + limit).map((c) => ({ ...c, discounted_total: c.redeemed_count * 1200 })), total: hit.length })
    },
    'GET /v1/coupons/:id/redemptions': (ctx) => {
      if (!UUID.test(ctx.params.id!)) return ctx.fail(500, 'internal_error', '服务暂时不可用，请稍后重试')
      ctx.send(200, { redemptions: redemptions.get(ctx.params.id!) ?? [] })
    },
    'POST /v1/coupons': async (ctx) => {
      const body = await ctx.body()
      if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      const extra = unknownField(body, COUPON_FIELDS)
      if (extra) return ctx.fail(400, 'bad_request', `请求体包含未知字段 "${extra}"`)
      const norm = normalizeCoupon(body, true)
      if ('status' in norm) return reply(ctx, norm)
      if (coupons.some((c) => c.code === norm.code)) return ctx.fail(409, 'conflict', '这个优惠码已经存在（可能是已删除的券），换一个')
      const c: Coupon = { ...norm, id: randomUUID(), redeemed_count: 0, status: 'active', created_at: mockDate().toISOString() }
      coupons.unshift(c)
      ctx.send(200, { id: c.id, code: c.code })
    },
    'POST /v1/coupons/batch': async (ctx) => {
      const body = await ctx.body()
      if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      await ctx.idempotent('coupon_batch_generate', () => {
        const extra = unknownField(body, [...COUPON_FIELDS.filter((f) => f !== 'code'), 'count', 'prefix'])
        if (extra) return err(400, 'bad_request', `请求体包含未知字段 "${extra}"`)
        const count = int(body.count) ?? 0
        const prefix = text(body.prefix).trim().toUpperCase()
        const name = text(body.name).trim()
        if (count < 1 || count > 1000) return invalid({ count: '一次生成 1 到 1000 张。要更多就分批 —— 一次几万张会把事务拖很久，而且生成出来的码也没法在一个页面里交接' })
        if (!safePrefix(prefix)) return invalid({ prefix: '前缀只能用大写字母和数字，最多 8 位' })
        if (!name) return invalid({ name: '批量生成必须填活动名称，之后要靠它把整批券找回来' })
        const norm = normalizeCoupon({ ...body, max_redemptions: body.max_redemptions === undefined ? 1 : body.max_redemptions }, false)
        if ('status' in norm) return norm
        const made: string[] = []
        for (let i = 0; i < count; i++) {
          const code = prefix + randomCode(10)
          made.push(code)
          coupons.unshift({ ...norm, code, name, id: randomUUID(), redeemed_count: 0, status: 'active', created_at: mockDate().toISOString() })
        }
        return { status: 200, body: { count, codes: made, name } }
      })
    },
    'POST /v1/coupons/:id/status': async (ctx) => {
      const body = await ctx.body()
      if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      if (body.status !== 'active' && body.status !== 'paused') return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { status: '只能是 active 或 paused' })
      const c = coupons.find((x) => x.id === ctx.params.id)
      if (!c) return reply(ctx, notFound())
      c.status = body.status
      ctx.send(200, { ok: true })
    },

    // --- 礼品卡 -----------------------------------------------------------
    'GET /v1/gift-cards': (ctx) => {
      ctx.send(200, { templates: templates.filter((t) => t.status !== 'archived').map(templateView) })
    },
    'GET /v1/gift-cards/stats': (ctx) => {
      const used = codes.filter((c) => c.status === 'used')
      const sum = (pick: (t: Template) => number, list: Code[]) => list.reduce((s, c) => s + pick(templates.find((t) => t.id === c.template_id)!), 0)
      const general = (t: Template) => (t.type === 'general' ? (t.rewards.balance ?? 0) : 0)
      ctx.send(200, {
        templates: templates.filter((t) => t.status !== 'archived').length,
        codes_total: codes.length,
        codes_used: used.length,
        codes_unused: codes.filter((c) => c.status === 'unused').length,
        balance_out: sum(general, used),
        traffic_out: sum((t) => (t.type === 'general' ? (t.rewards.traffic_bytes ?? 0) : 0), used),
        balance_issued: sum(general, codes),
      })
    },
    'GET /v1/gift-cards/codes': (ctx) => {
      const status = ctx.query.get('status') ?? ''
      if (!['', 'unused', 'used', 'disabled', 'expired'].includes(status)) return ctx.fail(400, 'bad_request', '不支持的卡密状态')
      const templateId = ctx.query.get('template_id') ?? ''
      const batchId = ctx.query.get('batch_id') ?? ''
      if ((templateId && !UUID.test(templateId)) || (batchId && !UUID.test(batchId))) return ctx.fail(400, 'bad_request', '标识符格式不正确')
      const { limit, offset } = page(ctx.query, 50, 5000)
      const hit = codes.filter((c) => (!status || c.status === status) && (!templateId || c.template_id === templateId) && (!batchId || c.batch_id === batchId))
      ctx.send(200, { codes: hit.slice(offset, offset + limit).map(codeView), total: hit.length })
    },
    // 按筛选导出掩码报表（对账）：与列表同筛选，无幂等；只出掩码
    'GET /v1/gift-cards/codes/report': (ctx) => {
      const status = ctx.query.get('status') ?? ''
      if (!['', 'unused', 'used', 'disabled', 'expired'].includes(status)) return ctx.fail(400, 'bad_request', '不支持的卡密状态')
      const templateId = ctx.query.get('template_id') ?? ''
      const batchId = ctx.query.get('batch_id') ?? ''
      if ((templateId && !UUID.test(templateId)) || (batchId && !UUID.test(batchId))) return ctx.fail(400, 'bad_request', '标识符格式不正确')
      const hit = codes.filter((c) => (!status || c.status === status) && (!templateId || c.template_id === templateId) && (!batchId || c.batch_id === batchId))
      if (hit.length > 50_000) return ctx.fail(422, 'validation_failed', '超过 50000 行，请缩小筛选范围（按模板、批次或状态）')
      const stamp = (v?: string | null) => (v ? v.slice(0, 16).replace('T', ' ') : '')
      const safe = (v: string) => (/^[=+\-@\t\r]/.test(v) ? `'${v}` : v)
      const rows = [...hit]
        .sort((a, b) => b.created_at.localeCompare(a.created_at))
        .map((c) => [mask(c.code), c.status, safe(templates.find((t) => t.id === c.template_id)?.name ?? ''), c.batch_id, stamp(c.expires_at), stamp(c.created_at), safe(c.used_email ?? ''), stamp(c.used_at)].map(csvCell).join(','))
      const now = mockDate().toISOString().replace(/[-:]/g, '').replace('T', '-').slice(0, 15)
      ctx.sendRaw(200, {
        contentType: 'text/csv; charset=utf-8',
        text: `\uFEFF${['卡密（掩码）,状态,模板,批次,有效期,生成时间,兑换人,兑换时间', ...rows].join('\n')}\n`,
        headers: { 'Content-Disposition': `attachment; filename="gift-codes-report-${now}.csv"` },
      })
    },
    'GET /v1/gift-cards/batches': (ctx) => {
      const templateId = ctx.query.get('template_id') ?? ''
      if (templateId && !UUID.test(templateId)) return ctx.fail(400, 'bad_request', '标识符格式不正确')
      const { limit, offset } = page(ctx.query, 50, 200)
      const hit = batches.filter((b) => !templateId || b.template_id === templateId)
      ctx.send(200, { items: hit.slice(offset, offset + limit).map(batchView), total: hit.length })
    },
    'POST /v1/gift-cards/batches/:id/export': async (ctx) => {
      const raw = await ctx.body()
      // 后端解码 struct{}：空体与多字段都 400
      if (!raw || ctx.req.headers['content-length'] === '0' || Object.keys(raw).length > 0) return ctx.fail(400, 'bad_request', '请求体必须是 {}')
      await ctx.idempotent('giftcard_batch_export', () => {
        const b = batches.find((x) => x.id === ctx.params.id)
        if (!b) return notFound()
        if (b.exported_at) return err(409, 'conflict', '该批次已导出，完整卡码不可再次获取')
        b.exported_at = mockDate().toISOString()
        b.exported_by_email = ctx.user.email
        const name = templates.find((t) => t.id === b.template_id)?.name ?? ''
        const rows = codes.filter((c) => c.batch_id === b.id).map((c) => [c.code, c.status, c.expires_at ? c.expires_at.slice(0, 16).replace('T', ' ') : '', name].map(csvCell).join(','))
        return {
          status: 200,
          raw: {
            contentType: 'text/csv; charset=utf-8',
            text: `\uFEFF卡密,状态,有效期,模板\n${rows.join('\n')}\n`,
            headers: { 'Content-Disposition': `attachment; filename="gift-codes-${b.id.slice(0, 8)}.csv"` },
          },
        }
      })
    },
    'GET /v1/gift-cards/usages': (ctx) => {
      const templateId = ctx.query.get('template_id') ?? ''
      if (templateId && !UUID.test(templateId)) return ctx.fail(400, 'bad_request', '标识符格式不正确')
      const rows = usages
        .filter((u) => !templateId || u.template_id === templateId)
        .sort((a, b) => b.redeemed_at.localeCompare(a.redeemed_at))
        .slice(0, 200)
        .map((u) => ({
          template_name: templates.find((t) => t.id === u.template_id)?.name ?? '',
          code_masked: mask(codes.find((c) => c.id === u.code_id)?.code ?? ''),
          user_email: u.user_email,
          granted: u.granted,
          ...(u.prize_label ? { prize_label: u.prize_label } : {}),
          redeemed_at: u.redeemed_at,
        }))
      ctx.send(200, { usages: rows })
    },
    'POST /v1/gift-cards': async (ctx) => {
      const body = await ctx.body()
      if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      const r = (body.rewards ?? {}) as Rewards & Json
      const c = (body.conditions ?? {}) as Template['conditions'] & Json
      const l = (body.limits ?? {}) as Template['limits'] & Json
      const extra =
        unknownField(body, ['id', 'name', 'type', 'status', 'rewards', 'conditions', 'limits']) ??
        unknownField(r, REWARD_FIELDS) ??
        unknownField(c, CONDITION_FIELDS) ??
        unknownField(l, LIMIT_FIELDS) ??
        (r.pool ?? []).map((p) => unknownField(p as unknown as Json, PRIZE_FIELDS)).find(Boolean) ??
        null
      if (extra) return ctx.fail(400, 'bad_request', `请求体包含未知字段 "${extra}"`)
      const name = text(body.name).trim()
      if (name.length < 1 || [...name].length > 120) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { name: '名称必填，不超过 120 字' })
      const status = (text(body.status) || 'active') as Template['status']
      if (!['active', 'paused', 'archived'].includes(status)) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { status: '状态只能是 active / paused / archived' })
      const type = text(body.type) as Template['type']
      const rewardErr = rewardsError(type, r)
      if (rewardErr) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { rewards: rewardErr })
      const maxUse = l.max_use_per_user ?? 0
      if (maxUse < 0 || maxUse > 10000) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { limits: '每人限兑次数在 0 到 10000 之间' })
      if (c.new_user_only && c.paid_user_only) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { conditions: '「仅新用户」和「仅付费用户」互斥，同时勾选等于谁都不能兑' })
      const id = text(body.id)
      if (templates.some((t) => t.name === name && t.id !== id)) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { name: '已经有同名的礼品卡了（可能是已删除的），换一个名字' })
      const fields = { name, status, rewards: r, conditions: c, limits: l }
      if (id) {
        const t = templates.find((x) => x.id === id)
        if (!t) return ctx.fail(404, 'not_found', '资源不存在或无权访问')
        if (t.type !== type) return ctx.fail(409, 'conflict', '不能修改卡型：已经发出去的码是按原卡型生成的')
        Object.assign(t, fields)
        return ctx.send(200, { template: templateView(t) })
      }
      const t: Template = { id: randomUUID(), type, ...fields, created_at: mockDate().toISOString() }
      templates.push(t)
      ctx.send(200, { template: templateView(t) })
    },
    'POST /v1/gift-cards/:id/codes': async (ctx) => {
      const body = await ctx.body()
      if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      await ctx.idempotent('giftcard_codes_generate', () => {
        const extra = unknownField(body, ['count', 'prefix', 'expires_at'])
        if (extra) return err(400, 'bad_request', `请求体包含未知字段 "${extra}"`)
        const count = int(body.count) ?? 0
        const prefix = text(body.prefix)
        if (count < 1 || count > 5000) return invalid({ count: '一次生成 1 到 5000 个。要更多就分批 —— 单次几万个会把事务拖很久' })
        if (!safePrefix(prefix)) return invalid({ prefix: '前缀只能用大写字母和数字，最多 8 位' })
        let expires: string | null = null
        if (text(body.expires_at)) {
          const at = new Date(text(body.expires_at))
          if (Number.isNaN(at.getTime()) || !/T.*(Z|[+-]\d\d:\d\d)$/.test(text(body.expires_at))) return invalid({ expires_at: '时间格式不正确' })
          if (at.getTime() < mockNow()) return invalid({ expires_at: '有效期不能设在过去' })
          expires = at.toISOString()
        }
        const t = templates.find((x) => x.id === ctx.params.id)
        if (!t) return notFound()
        if (t.status === 'archived') return err(409, 'conflict', '已归档的礼品卡不能再生成新码')
        const b = mintBatch(t, count, prefix, expires, ctx.user.email)
        const sample = codes.filter((c) => c.batch_id === b.id).slice(0, 4).map((c) => c.code)
        return { status: 200, body: { batch_id: b.id, count, sample, batch: batchView(b) } }
      })
    },
    'POST /v1/gift-cards/codes/:id/toggle': async (ctx) => {
      const body = await ctx.body()
      if (!body || typeof body.disabled !== 'boolean') return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      const c = codes.find((x) => x.id === ctx.params.id)
      if (!c) return reply(ctx, notFound())
      if (c.status === 'used') return ctx.fail(409, 'conflict', '这个码已经被兑换了，不能停用。要收回权益请走调账或工单')
      if (c.status === 'expired') return ctx.fail(409, 'conflict', '这个码已经过期了')
      const from = body.disabled ? 'unused' : 'disabled'
      if (c.status !== from) return ctx.fail(409, 'conflict', '这个码当前的状态不需要该操作')
      c.status = body.disabled ? 'disabled' : 'unused'
      ctx.send(200, { disabled: body.disabled })
    },

    // --- 佣金与提现 ---------------------------------------------------------
    'GET /v1/commission/overview': (ctx) => {
      const waiting = withdrawals.filter((w) => ['requested', 'approved'].includes(w.status)).length
      ctx.send(200, {
        pending: 390400,
        available: 1528000,
        paid_out: withdrawals.filter((w) => w.status === 'paid').reduce((s, w) => s + w.amount, 3166000 - 260000),
        this_month: 482100,
        entries: 1840,
        need_review: awaitingReview().length,
        waiting_withdrawals: waiting,
        rate_percent: commission.rate_percent,
        freeze_days: commission.freeze_days,
        min_withdraw: commission.min_withdraw,
        total_earned: 4821000,
        invited_users: 2318,
        scope: commission.scope,
        distribution_enabled: commission.distribution_enabled,
        distribution_levels: commission.distribution_levels,
        withdraw_enabled: commission.withdraw_enabled,
        withdraw_methods: commission.withdraw_methods,
      })
    },
    'GET /v1/commission/entries': (ctx) => {
      if (ctx.query.get('review') !== 'required') return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { review: '只支持 review=required' })
      const limit = Math.min(Math.max(Number(ctx.query.get('limit')) || 50, 1), 100)
      const start = Number(ctx.query.get('cursor') || '0')
      const rows = awaitingReview()
      const page = rows.slice(start, start + limit).map((x) => ({
        id: x.id,
        order_no: x.order_no,
        referrer_email: x.referrer_email,
        referee_email: x.referee_email,
        amount: x.amount,
        review_reason: x.review_reason,
        review_source: x.review_source,
        created_at: x.created_at,
        frozen_until: x.frozen_until,
      }))
      const next = start + limit < rows.length ? String(start + limit) : ''
      ctx.send(200, { entries: page, next_cursor: next })
    },
    'POST /v1/commission/entries/:id/review': async (ctx) => {
      const body = await ctx.body()
      if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      const extra = unknownField(body, ['action', 'reason'])
      if (extra) return ctx.fail(400, 'bad_request', `请求体包含未知字段 "${extra}"`)
      if (body.action !== 'approve' && body.action !== 'void') return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { action: '操作只能是 approve 或 void' })
      const reason = text(body.reason).trim()
      if (body.action === 'void' && [...reason].length < 5) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { reason: '作废必须填写原因，至少 5 个字' })
      if ([...reason].length > 500) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { reason: '原因最多 500 个字' })
      const row = reviewEntries.find((x) => x.id === ctx.params.id)
      if (!row) return reply(ctx, notFound())
      if (row.status !== 'pending' || !row.review_required) return ctx.fail(409, 'conflict', '这条佣金不在待复核状态，可能已被处理，请刷新')
      // 与真实接口一致：余额不足来源的条目作废时冲回失败
      if (body.action === 'void' && row.review_source === 'underfunded') return ctx.fail(409, 'conflict', '待结佣金科目余额不足，无法冲回这条佣金，请先核对账本')
      if (body.action === 'approve' && row.review_source === 'order_refunded') return ctx.fail(409, 'conflict', '这单已退款，这条佣金只能作废')
      row.review_required = false
      if (body.action === 'void') row.status = 'voided'
      ctx.send(200, { status: row.status })
    },
    'GET /v1/withdrawals': (ctx) => {
      // 与后端同口径：status 收逗号分隔的多个状态，去空白、去空段、去重；有一个不认识就 422
      const wanted = [...new Set((ctx.query.get('status') ?? '').split(',').map((x) => x.trim()).filter(Boolean))]
      if (wanted.some((x) => !['requested', 'approved', 'rejected', 'paid'].includes(x))) {
        return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { status: '状态只能是 requested、approved、rejected 或 paid' })
      }
      const rows = withdrawals.filter((w) => wanted.length === 0 || wanted.includes(w.status)).sort((a, b) => b.requested_at.localeCompare(a.requested_at))
      ctx.send(200, { withdrawals: rows.slice(0, 200) })
    },
    'POST /v1/withdrawals/:id/review': async (ctx) => {
      const body = await ctx.body()
      if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      const extra = unknownField(body, ['action', 'reason'])
      if (extra) return ctx.fail(400, 'bad_request', `请求体包含未知字段 "${extra}"`)
      const reason = text(body.reason).trim()
      if (body.action !== 'approve' && body.action !== 'reject') return ctx.fail(422, 'validation_failed', '操作只能是 approve 或 reject')
      if (body.action === 'reject' && !reason) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { reason: '驳回时必须填写理由' })
      if (body.action === 'approve' && reason) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { reason: '批准时不能填写驳回理由' })
      const w = withdrawals.find((x) => x.id === ctx.params.id)
      if (!w) return reply(ctx, notFound())
      if (w.status !== 'requested') return ctx.fail(409, 'conflict', '该提现申请已被处理过')
      w.status = body.action === 'approve' ? 'approved' : 'rejected'
      if (body.action === 'reject') {
        w.reject_reason = reason
        w.completed_at = mockDate().toISOString()
      }
      ctx.send(200, { status: w.status })
    },
    'POST /v1/withdrawals/:id/paid': async (ctx) => {
      const body = await ctx.body()
      if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      await ctx.idempotent('commission_withdrawal_mark_paid', () => {
        const extra = unknownField(body, ['payout_reference', 'paid_usdt_amount'])
        if (extra) return err(400, 'bad_request', `请求体包含未知字段 "${extra}"`)
        const ref = text(body.payout_reference)
        if (!ref.trim()) return invalid({ payout_reference: '请填写转账流水号，日后对账要用' })
        const w = withdrawals.find((x) => x.id === ctx.params.id)
        if (!w) return notFound()
        if (w.status !== 'approved') return err(409, 'conflict', '只有已批准的提现才能标记为已打款')
        const usdtErr = usdtPaidErrors(w.method, ref, body.paid_usdt_amount)
        if (usdtErr) return invalid(usdtErr)
        w.status = 'paid'
        w.completed_at = mockDate().toISOString()
        w.payout_reference = ref.trim()
        const rawPaid = body.paid_usdt_amount
        w.paid_usdt_amount =
          rawPaid === undefined || rawPaid === null || rawPaid === '' ? null : typeof rawPaid === 'string' ? rawPaid : String(rawPaid)
        return { status: 200, body: { status: 'paid' } }
      })
    },
    'POST /v1/commission/config': async (ctx) => {
      const body = await ctx.body()
      if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      const extra = unknownField(body, [
        'rate_percent',
        'freeze_days',
        'min_withdraw',
        'scope',
        'distribution_enabled',
        'distribution_l1',
        'distribution_l2',
        'distribution_l3',
        'withdraw_enabled',
        'withdraw_methods',
      ])
      if (extra) return ctx.fail(400, 'bad_request', `请求体包含未知字段 "${extra}"`)
      const fields: Record<string, string> = {}
      const rate = body.rate_percent === undefined ? undefined : int(body.rate_percent)
      const freeze = body.freeze_days === undefined ? undefined : int(body.freeze_days)
      const min = body.min_withdraw === undefined ? undefined : int(body.min_withdraw)
      if (rate === null || (rate !== undefined && (rate < 0 || rate > 50))) fields.rate_percent = '佣金比例需在 0 到 50 之间'
      if (freeze === null || (freeze !== undefined && (freeze < 0 || freeze > 90))) fields.freeze_days = '冻结天数需在 0 到 90 之间'
      if (min === null || (min !== undefined && min < 0)) fields.min_withdraw = '最低提现金额不能为负'
      if (body.scope !== undefined && body.scope !== 'first_order' && body.scope !== 'every_order') fields.scope = '只能是 first_order 或 every_order'

      const l1In = body.distribution_l1 === undefined ? undefined : int(body.distribution_l1)
      const l2In = body.distribution_l2 === undefined ? undefined : int(body.distribution_l2)
      const l3In = body.distribution_l3 === undefined ? undefined : int(body.distribution_l3)
      if (l1In === null || (l1In !== undefined && (l1In < 0 || l1In > 100))) fields.distribution_l1 = '比例需在 0 到 100 之间'
      if (l2In === null || (l2In !== undefined && (l2In < 0 || l2In > 100))) fields.distribution_l2 = '比例需在 0 到 100 之间'
      if (l3In === null || (l3In !== undefined && (l3In < 0 || l3In > 100))) fields.distribution_l3 = '比例需在 0 到 100 之间'

      if (body.withdraw_methods !== undefined) {
        if (!Array.isArray(body.withdraw_methods) || body.withdraw_methods.some((m) => typeof m !== 'string' || !WITHDRAW_METHODS.includes(m as (typeof WITHDRAW_METHODS)[number]))) {
          fields.withdraw_methods = '提现方式不在可选范围内'
        }
      }

      const nextLevels: [number, number, number] = [
        l1In ?? commission.distribution_levels[0],
        l2In ?? commission.distribution_levels[1],
        l3In ?? commission.distribution_levels[2],
      ]
      const nextDistEnabled = body.distribution_enabled === undefined ? commission.distribution_enabled : body.distribution_enabled === true
      const nextWithdrawEnabled = body.withdraw_enabled === undefined ? commission.withdraw_enabled : body.withdraw_enabled === true
      let nextMethods: string[]
      if (body.withdraw_methods === undefined) nextMethods = [...commission.withdraw_methods]
      else if (!fields.withdraw_methods) nextMethods = WITHDRAW_METHODS.filter((m) => (body.withdraw_methods as string[]).includes(m))
      else nextMethods = [...commission.withdraw_methods]

      if (!fields.distribution_l1 && !fields.distribution_l2 && !fields.distribution_l3) {
        if (nextLevels[0] + nextLevels[1] + nextLevels[2] > 100) fields.distribution_l1 = '三级比例之和不能超过 100'
        else if (nextDistEnabled && nextLevels[0] === 0 && nextLevels[1] === 0 && nextLevels[2] === 0) fields.distribution_l1 = '开启多级分销时至少要给一级设比例'
      }
      // 与后端同口径（settings/service/commission_levels.go）：开关都至少留一种提现方式
      if (!fields.withdraw_methods && nextMethods.length === 0) {
        fields.withdraw_methods = nextWithdrawEnabled ? '开着提现时至少要选一种提现方式' : '关着提现时也至少要选一种提现方式，重新打开提现时直接生效'
      }

      if (Object.keys(fields).length) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', fields)
      if (rate != null) commission.rate_percent = rate
      if (freeze != null) commission.freeze_days = freeze
      if (min != null) commission.min_withdraw = min
      if (body.scope !== undefined) commission.scope = body.scope as typeof commission.scope
      if (body.distribution_enabled !== undefined) commission.distribution_enabled = body.distribution_enabled === true
      if (l1In != null) commission.distribution_levels[0] = l1In
      if (l2In != null) commission.distribution_levels[1] = l2In
      if (l3In != null) commission.distribution_levels[2] = l3In
      if (body.withdraw_enabled !== undefined) commission.withdraw_enabled = body.withdraw_enabled === true
      if (body.withdraw_methods !== undefined) commission.withdraw_methods = nextMethods
      ctx.send(200, { ok: true })
    },
  },
}
