import type { Server } from 'node:http'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { MOCK_ACCOUNTS } from '../dev/mock-api'
import { bulkBanSchema } from '../src/admin/screens/users/ops-schemas'
import { bearer, close, loginAs, mockFetch, serve } from './mock-helpers'

describe('mock api · admin bulk ban', () => {
  let server: Server
  let base: string
  let auth: Record<string, string>

  beforeAll(async () => {
    ;({ server, base } = await serve('admin'))
    auth = bearer((await loginAs(base, MOCK_ACCOUNTS.admin)).access_token)
  })
  afterAll(() => close(server))

  const send = (method: string, path: string, body?: unknown, key?: string) => mockFetch(base, auth, method, path, body, key)

  it('rejects without Idempotency-Key or with bad parameters', async () => {
    // 缺 Idempotency-Key
    const noKey = await send('POST', '/v1/users/bulk/ban', { filter: { status: ['suspended'] }, expected_total: 1, reason: '违规批量封禁测试' })
    expect(noKey.status).toBe(400)

    // 空条件 422 fields.filter
    const emptyFilter = await send(
      'POST',
      '/v1/users/bulk/ban',
      { expected_total: 1, reason: '违规批量封禁测试' },
      'ban-empty-filter',
    )
    expect(emptyFilter.status).toBe(422)
    const emptyJson = (await emptyFilter.json()) as { error: { fields: Record<string, string> } }
    expect(emptyJson.error.fields.filter).toBe('批量封禁至少要选一个筛选条件')

    // 原因 11-10 起选填，只拦超过 500 字：422 fields.reason
    const longReason = await send(
      'POST',
      '/v1/users/bulk/ban',
      { filter: { status: ['suspended'] }, expected_total: 1, reason: '长'.repeat(501) },
      'ban-long-reason',
    )
    expect(longReason.status).toBe(422)
    const longJson = (await longReason.json()) as { error: { fields: Record<string, string> } }
    expect(longJson.error.fields.reason).toBe('原因最多 500 个字')
  })

  it('rejects with 409 if expected_total does not match matcher hits', async () => {
    // 预览获取真实人数
    const previewRes = await send('POST', '/v1/users/bulk/preview', { filter: { status: ['suspended'] } })
    expect(previewRes.status).toBe(200)
    const preview = (await previewRes.json()) as { total: number }

    // 故意传错误的 expected_total
    const mismatch = await send(
      'POST',
      '/v1/users/bulk/ban',
      { filter: { status: ['suspended'] }, expected_total: preview.total + 99, reason: '违规批量封禁测试' },
      'ban-mismatch',
    )
    expect(mismatch.status).toBe(409)
    const errJson = (await mismatch.json()) as { error: { message: string } }
    expect(errJson.error.message).toContain('命中人数变了')
  })

  it('bans successfully, reports skipped accurately, and hits become 0 or reflect banned status', async () => {
    // 1. 预览
    const filter = { status: ['suspended'] }
    const previewRes = await send('POST', '/v1/users/bulk/preview', { filter })
    const preview = (await previewRes.json()) as { total: number }
    expect(preview.total).toBeGreaterThan(0)

    // 2. 执行批量封禁
    const banRes = await send(
      'POST',
      '/v1/users/bulk/ban',
      { filter, expected_total: preview.total, reason: '批量封禁违规暂停账号' },
      'ban-success-1',
    )
    expect(banRes.status).toBe(200)
    const banData = bulkBanSchema.parse(await banRes.json())

    const skippedTotal = Object.values(banData.skipped).reduce((acc, count) => acc + count, 0)
    expect(banData.banned + skippedTotal).toBe(preview.total)

    // 3. 幂等重放
    const replay = await send(
      'POST',
      '/v1/users/bulk/ban',
      { filter, expected_total: preview.total, reason: '批量封禁违规暂停账号' },
      'ban-success-1',
    )
    expect(replay.status).toBe(200)
    expect(await replay.json()).toEqual(banData)

    // 4. 再次按原条件预览，suspended 账号全变成了 banned，total 应为 0
    const previewAfter = await send('POST', '/v1/users/bulk/preview', { filter })
    const afterData = (await previewAfter.json()) as { total: number }
    expect(afterData.total).toBe(0)
  })

  // 批量运营与用户列表用同一套筛选：同一个 filter，列表总数 = 预览人数；新条件（邀请、余额、试用、备注…）批量也认
  it('previews exactly what the user list finds for the same filter, new conditions included', async () => {
    const filters: Array<Record<string, unknown>> = [
      { has_referrer: true },
      { status: ['suspended', 'banned'] },
      { traffic_pct_min: 50 },
      { traffic_used_max: 0 },
      { paid_min: 1 },
      { paid_max: 0 },
      { invitees_min: 1 },
      { has_note: true },
      { never_logged_in: true },
      { trial: true },
      { balance_min: 5000 },
      { balance_max: 0 },
      { email_verified: false, status: ['active'] },
      { group_id: 'none', sub_state: 'expired' },
    ]
    for (const filter of filters) {
      const list = await (await send('GET', `/v1/users?filter=${encodeURIComponent(JSON.stringify(filter))}&limit=1`)).json()
      const preview = (await (await send('POST', '/v1/users/bulk/preview', { filter })).json()) as { total: number }
      const expected = (list as { total: number }).total
      // 批量运营不圈已注销，列表不给状态时圈得到；种子里已注销的人不满足这些条件时两者相等，满足时批量更少
      expect(preview.total, JSON.stringify(filter)).toBeLessThanOrEqual(expected)
      if (!('status' in filter)) {
        const withStatus = await (await send('GET', `/v1/users?filter=${encodeURIComponent(JSON.stringify({ ...filter, status: ['active', 'suspended', 'banned'] }))}&limit=1`)).json()
        expect(preview.total, JSON.stringify(filter)).toBe((withStatus as { total: number }).total)
      }
    }
  })

  it('applies the bulk-only rules: no deleted accounts, bad filter shape is a 422 on filter', async () => {
    const deleted = await send('POST', '/v1/users/bulk/preview', { filter: { status: ['deleted'] } })
    expect(deleted.status).toBe(422)
    expect(((await deleted.json()) as { error: { fields: Record<string, string> } }).error.fields.status).toContain('批量运营')
    const bad = await send('POST', '/v1/users/bulk/preview', { filter: { nope: 1 } })
    expect(bad.status).toBe(422)
    expect(((await bad.json()) as { error: { fields: Record<string, string> } }).error.fields.filter).toBeTruthy()
    // 新条件也算「至少一个筛选条件」；只有空白文字不算
    const blank = await send('POST', '/v1/users/bulk/ban', { filter: { q: '  ' }, expected_total: 0, reason: '违规批量封禁测试' }, 'ban-blank-filter')
    expect(blank.status).toBe(422)
    const withNew = await send('POST', '/v1/users/bulk/ban', { filter: { has_referrer: false }, expected_total: 99999, reason: '违规批量封禁测试' }, 'ban-new-cond')
    expect(withNew.status).toBe(409)
  })
})
