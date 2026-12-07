import { randomUUID } from 'node:crypto'
import { describe, expect, it } from 'vitest'
import type { ApiClient } from '../../src/core/api'
import { extendedSchema, userDetailSchema } from '../../src/admin/screens/users/queries'
import { linksSchema } from '../../src/customer/screens/common/subscriptions'
import { lastHeaders, pageClient, record, state } from './harness'

// ============================================================================
//  后台加时长：对真实网关走一遍 权限 → 幂等 → 同事务完成幂等记录。
//  按文件名排在两张读表之后、writes.smoke.ts 之前；种子订阅延期后仍是 active，后面的写路径照常
// ============================================================================

const s = state.seed
const at = 'users/ExtendDialog.tsx ExtendDialog'
const path = `v1/subscriptions/${s.subscription_id}/extend`
const DAY = 86_400_000

describe('后台加时长', () => {
  it(`加 7 天：订阅与用户端链接的到期一起往后推，同键重放回同一份 ← ${at}`, async () => {
    try {
      const admin: ApiClient = pageClient('admin')
      const before = await admin.get(`v1/users/${s.customer.user_id}`, userDetailSchema)
      const sub = before.subscriptions.find((x) => x.id === s.subscription_id)
      expect(sub?.status, '种子订阅不是生效中').toBe('active')
      expect(sub?.current_period_end, '种子订阅没有到期时间').toBeTruthy()

      const body = { days: 7, reason: '冒烟：补偿线路故障' }
      const key = `smoke-extend-${randomUUID()}`
      const first = await admin.post(path, extendedSchema, { body, idempotencyKey: key })
      expect(first.subscription_id).toBe(s.subscription_id)
      expect(Date.parse(first.previous_end)).toBe(Date.parse(sub!.current_period_end!))
      const want = Math.max(Date.parse(first.previous_end), Date.now()) + 7 * DAY
      expect(Math.abs(Date.parse(first.period_end) - want), '新到期不是「原到期与现在里更晚的那个」+ 7 天').toBeLessThan(5 * 60_000)

      // 同键同体重放：回同一份结果、带 Idempotency-Replayed，不再多加 7 天
      const replay = await admin.post(path, extendedSchema, { body, idempotencyKey: key })
      expect(replay).toEqual(first)
      const replayed = [...lastHeaders.entries()].reverse().find(([u]) => u.includes(`/${path}`))?.[1].get('Idempotency-Replayed')
      expect(replayed, '同键重放没有带 Idempotency-Replayed').toBe('true')

      const after = await admin.get(`v1/users/${s.customer.user_id}`, userDetailSchema)
      const end = after.subscriptions.find((x) => x.id === s.subscription_id)?.current_period_end
      expect(Date.parse(end ?? ''), '用户详情里的到期没变').toBe(Date.parse(first.period_end))
      // 链接不单独过期，能不能用只看订阅本身：延期后照常可用
      const links = await pageClient('customer').get('v1/me/subscription-links', linksSchema)
      const link = links.links.find((l) => l.subscription_id === s.subscription_id)
      expect(link, '用户端链接列表里没有这份订阅').toBeTruthy()
      expect(link?.expired, '延期后用户端链接却显示已过期').toBe(false)

      record('write', { at, path }, '已验', `到期 ${first.previous_end} → ${first.period_end}，同键重放回同一份，用户端链接照常可用`)
    } catch (error) {
      record('write', { at, path }, '不一致', `后台加时长：${error instanceof Error ? error.message : String(error)}`)
      throw error
    }
  })
})
