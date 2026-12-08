import type { MockModule } from '../types.ts'
import { readStrict } from './billing.ts'
import { clientName, gate, linkUrl, newToken, customerState, subscriptionView } from './fixtures.ts'
import { normalizeLabel } from './purchase.ts'
import { mockNow } from '../clock.ts'
import { extras } from '../admin/subscription.ts'

/** 订阅导入限时（同 Go subscription/service/import_window.go）：每份的导入窗口关到什么时候 */
const importOpenUntil = new Map<string, string>()

function importWindow(subId: string) {
  const until = importOpenUntil.get(subId) ?? null
  const open = extras.import_guard !== 'off' && until !== null && new Date(until).getTime() > mockNow()
  return { mode: extras.import_guard, minutes: extras.import_guard_minutes, open_until: open ? until : null }
}

const MINUTE_MS = 60_000
const DAY_MS = 86_400_000

/**
 * 换新链接按份限频（设计稿 2.8）：每份每 10 分钟 1 次、每份每 24 小时 5 次，另按账号每 24 小时 20 次。
 * 超限 429 rate_limited「操作太频繁，请 X 分钟后再试」（middleware.RateLimit 的 RetryHint），Retry-After: 60
 */
function rotateWait(perSub: number[], all: number[], now: number): number | null {
  const recent = (list: number[], window: number) => list.filter((t) => now - t < window)
  const gap = recent(perSub, 10 * MINUTE_MS)
  if (gap.length >= 1) return Math.min(...gap) + 10 * MINUTE_MS - now
  const day = recent(perSub, DAY_MS)
  if (day.length >= 5) return Math.min(...day) + DAY_MS - now
  const account = recent(all, DAY_MS)
  if (account.length >= 20) return Math.min(...account) + DAY_MS - now
  return null
}

export const subs: MockModule = {
  routes: {
    'GET /v1/me/subscriptions': async (ctx) => {
      if (!(await gate(ctx))) return
      const state = customerState(ctx.user.userId)
      ctx.send(200, { subscriptions: state.subs.map(subscriptionView) })
    },

    // 自助恢复长期未用被系统暂停的那一份（12-08）；分销商、后台停的回 409
    'POST /v1/me/subscriptions/:id/resume': async (ctx) => {
      if (!(await gate(ctx))) return
      const sub = customerState(ctx.user.userId).subs.find((s) => s.id === ctx.params.id)
      if (!sub) return ctx.fail(404, 'not_found', '资源不存在或无权访问')
      if (sub.pausedBy !== 'system') return ctx.fail(409, 'conflict', '这份订阅没有因长期未用暂停，不能自己恢复')
      delete sub.pausedBy
      ctx.send(204)
    },

    // 设计稿 2.8：改名不推进节点纪元；空串或 null 清除；同一用户下不区分大小写唯一，冲突 409
    'PATCH /v1/me/subscriptions/:id': async (ctx) => {
      const body = await readStrict(ctx, ['label'])
      if (!body) return
      const state = customerState(ctx.user.userId)
      const sub = state.subs.find((s) => s.id === ctx.params.id)
      if (!sub) return ctx.fail(404, 'not_found', '资源不存在')
      if (body.label !== null && typeof body.label !== 'string') return ctx.fail(422, 'validation_failed', '参数不合法', { label: '须为字符串或 null' })
      const n = normalizeLabel(body.label ?? '')
      if ('error' in n) return ctx.fail(422, 'validation_failed', '参数不合法', { label: n.error })
      const label = n.ok || null
      const taken = label && state.subs.find((s) => s !== sub && s.label?.toLowerCase() === label.toLowerCase())
      if (taken) return ctx.fail(409, 'conflict', `这个名字已经用在「${taken.label} · ${taken.plan_name}」上了`, { label: '换一个名字' })
      sub.label = label
      ctx.send(200, { label: sub.label, client_name: clientName(sub) })
    },

    // 只含有可用凭据的订阅；拉取统计是凭据维度的。过期 30 天内的照常列出、标 expired（只读）
    'GET /v1/me/subscription-links': async (ctx) => {
      if (!(await gate(ctx))) return
      const closedBefore = mockNow() - 30 * DAY_MS
      const links = customerState(ctx.user.userId)
        .subs.filter((s) => s.token !== null && !s.renewalClosed && (s.status !== 'expired' || new Date(s.current_period_end).getTime() > closedBefore))
        .map((s) => ({
          subscription_id: s.id,
          url: linkUrl(s.token!),
          fetch_count: s.fetchCount,
          last_fetched_at: s.lastFetchedAt,
          distinct_sources_24h: s.sources24h,
          expired: s.status === 'expired' || new Date(s.current_period_end).getTime() <= mockNow(),
          import: importWindow(s.id),
        }))
      ctx.send(200, { links })
    },

    // 不属于本人、订阅不在生效中、没有有效凭据：一律 404（subscription/service nodes_preview.go）
    'GET /v1/me/subscriptions/:id/nodes': async (ctx) => {
      if (!(await gate(ctx))) return
      const sub = customerState(ctx.user.userId).subs.find((s) => s.id === ctx.params.id)
      if (!sub || sub.status !== 'active' || sub.token === null) return ctx.fail(404, 'not_found', '资源不存在')
      ctx.res.setHeader('Cache-Control', 'no-store')
      ctx.send(200, { count: sub.nodes.length, nodes: sub.nodes })
    },

    // 订阅导入限时：开着才开窗（关着回 mode=off）；不属于本人或没有有效凭据 404
    'POST /v1/me/subscriptions/:id/import-open': async (ctx) => {
      if (!(await gate(ctx))) return
      const sub = customerState(ctx.user.userId).subs.find((s) => s.id === ctx.params.id)
      if (!sub || sub.token === null) return ctx.fail(404, 'not_found', '资源不存在')
      if (extras.import_guard === 'off') return ctx.send(200, { mode: 'off', minutes: extras.import_guard_minutes, open_until: null })
      const until = new Date(mockNow() + extras.import_guard_minutes * MINUTE_MS).toISOString()
      importOpenUntil.set(sub.id, until)
      ctx.send(200, { mode: extras.import_guard, minutes: extras.import_guard_minutes, open_until: until })
    },

    // 无 body、不幂等：每次调用都再换一次，旧凭据立即作废，拉取统计从零开始；只换这一份
    'POST /v1/me/subscriptions/:id/rotate': (ctx) => {
      const state = customerState(ctx.user.userId)
      const sub = state.subs.find((s) => s.id === ctx.params.id)
      if (!sub) return ctx.fail(404, 'not_found', '资源不存在')
      // 导入限时开着时不能自助换链接（subscription.ErrRotateImportGuard）
      if (extras.import_guard !== 'off') return ctx.fail(409, 'conflict', '已开启订阅防泄露，不能自助换新链接；需要时请联系客服')
      const now = mockNow()
      const wait = rotateWait(
        sub.rotations,
        state.subs.flatMap((s) => s.rotations),
        now,
      )
      if (wait !== null) {
        ctx.res.setHeader('Retry-After', '60')
        return ctx.fail(429, 'rate_limited', `操作太频繁，请 ${Math.max(1, Math.ceil(wait / MINUTE_MS))} 分钟后再试`)
      }
      // 过期期间不许换（subscription.ErrRotateWhileExpired）
      if (sub.status === 'expired' || new Date(sub.current_period_end).getTime() <= now) {
        return ctx.fail(409, 'conflict', '这一份已过期，续费后原链接会自动恢复；过期期间不能换新链接')
      }
      sub.rotations.push(now)
      sub.token = newToken()
      sub.fetchCount = 0
      sub.lastFetchedAt = null
      sub.sources24h = 0
      ctx.send(200, { url: linkUrl(sub.token) })
    },
  },
}
