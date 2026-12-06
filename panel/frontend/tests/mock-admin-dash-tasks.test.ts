import type { Server } from 'node:http'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { MOCK_ACCOUNTS } from '../dev/mock-api'
import { bearer, close, loginAs, mockFetch, serve } from './mock-helpers'

// 仪表盘待办（侧栏徽标、「要处理」）与各页列表同一份数据现算：数字对得上，处理完一笔跟着变。
// 改前假后端写死「工单 7、最久 3 小时、提现 3」，与工单页、提现页的实数对不上（问题清单第 19 条）。
describe('mock api · admin dashboard tasks', () => {
  let server: Server
  let base: string
  let auth: Record<string, string>
  beforeAll(async () => {
    ;({ server, base } = await serve('admin'))
    auth = bearer((await loginAs(base, MOCK_ACCOUNTS.admin)).access_token)
  })
  afterAll(() => close(server))

  const get = async (path: string) => (await fetch(`${base}${path}`, { headers: auth })).json()
  const task = async (kind: string) => ((await get('/v1/dashboard/tasks')) as { items: (Record<string, number | null> & { kind: string })[] }).items.find((i) => i.kind === kind)!

  it('工单项 = 工单页「待处理」的张数，最久等待取自那批工单', async () => {
    const list = (await get('/v1/tickets?awaiting_agent=1&limit=100')) as { total: number }
    const t = await task('tickets_open')
    expect(t.count).toBe(list.total)
    expect(t.count).toBeGreaterThan(0)
    expect(t.oldest_wait_seconds).toBeGreaterThan(0)
  })

  it('提现项 = 提现页「待审核」的笔数与合计；通过一笔后少一笔', async () => {
    const { withdrawals } = (await get('/v1/withdrawals?status=requested')) as { withdrawals: { id: string; amount: number }[] }
    const before = await task('withdrawals_pending')
    expect(before).toMatchObject({ count: withdrawals.length, amount: withdrawals.reduce((s, w) => s + w.amount, 0) })
    const res = await mockFetch(base, auth, 'POST', `/v1/withdrawals/${withdrawals[0]!.id}/review`, { action: 'approve' })
    expect(res.status).toBe(200)
    expect((await task('withdrawals_pending')).count).toBe(withdrawals.length - 1)
  })
})
