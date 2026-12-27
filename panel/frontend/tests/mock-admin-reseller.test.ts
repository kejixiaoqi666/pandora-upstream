import type { Server } from 'node:http'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { MOCK_ACCOUNTS } from '../dev/mock-api'
import { applicationsSchema, resellerSettingsSchema, resellerStatsSchema, resellersSchema } from '../src/admin/screens/reseller/queries'
import { bearer, close, loginAs, mockFetch, serve } from './mock-helpers'

describe('mock api · admin reseller', () => {
  let server: Server
  let base: string
  let auth: Record<string, string>
  beforeAll(async () => {
    ;({ server, base } = await serve('admin'))
    auth = bearer((await loginAs(base, MOCK_ACCOUNTS.admin)).access_token)
  })
  afterAll(() => close(server))

  const call = (method: string, path: string, body?: unknown) => mockFetch(base, auth, method, path, body)
  const apps = async (q = '') => applicationsSchema.parse(await (await call('GET', `/v1/reseller/applications${q}`)).json())
  const members = async (q = '') => resellersSchema.parse(await (await call('GET', `/v1/resellers${q}`)).json())

  it('lists applications and resellers in the page schema shape', async () => {
    const all = await apps()
    expect(all.pending).toBe(2)
    expect(all.items.every((a) => a.email.endsWith('.com') || a.email.includes('@'))).toBe(true)
    expect((await apps('?status=pending')).items.map((a) => a.status)).toEqual(['pending', 'pending'])
    expect((await members()).items.map((m) => m.status).sort()).toEqual(['active', 'suspended'])
    expect((await call('GET', '/v1/reseller/applications?status=bogus')).status).toBe(422)
  })

  it('serves one reseller stats that agree with the list', async () => {
    const m = (await members()).items.find((x) => x.brand_name === '星河加速')!
    const stats = resellerStatsSchema.parse(await (await call('GET', `/v1/resellers/${m.user_id}/stats`)).json())
    expect(stats.days).toHaveLength(30)
    expect(stats.all).toEqual(m.sales.all)
    expect(stats.month).toEqual(m.sales.month)
    expect((await call('GET', '/v1/resellers/00000000-0000-4000-8000-000000000000/stats')).status).toBe(404)
  })

  it('approves with own discount and daily limit; a discount better than the unified one needs confirming', async () => {
    const pending = (await apps('?status=pending')).items[0]!
    const better = await call('POST', `/v1/reseller/applications/${pending.id}/approve`, { discount_bp: 2500 })
    expect(better.status).toBe(409)
    expect(await better.json()).toMatchObject({ error: { code: 'conflict', fields: { reason: 'discount_above_unified', unified_discount_bp: '2000' } } })
    expect((await call('POST', `/v1/reseller/applications/${pending.id}/approve`, { discount_bp: 9001 })).status).toBe(422)
    expect((await call('POST', `/v1/reseller/applications/${pending.id}/approve`, { discount_bp: 2500, confirm_above_unified: 'yes' })).status).toBe(400)
    expect((await call('POST', `/v1/reseller/applications/${pending.id}/approve`, { daily_limit: 0 })).status).toBe(422)
    expect((await apps('?status=pending')).items.some((a) => a.id === pending.id)).toBe(true)
    expect((await call('POST', `/v1/reseller/applications/${pending.id}/approve`, { discount_bp: 1500, daily_limit: 30 })).status).toBe(204)
    const again = await call('POST', `/v1/reseller/applications/${pending.id}/approve`)
    expect(again.status).toBe(409)
    expect(await again.json()).toMatchObject({ error: { message: '这条申请已经审核过了' } })
    const m = (await members()).items.find((x) => x.user_id === pending.user_id)!
    expect(m).toMatchObject({ status: 'active', discount_bp: 1500, daily_limit: 30 })
    expect((await call('PATCH', `/v1/resellers/${m.user_id}`, { daily_limit: 2001 })).status).toBe(422)
    expect((await call('PATCH', `/v1/resellers/${m.user_id}`, { daily_limit: null })).status).toBe(204)
    expect((await members()).items.find((x) => x.user_id === m.user_id)!.daily_limit).toBeNull()
  })

  it('rejects with an optional reason, capped at 200 chars', async () => {
    const pending = (await apps('?status=pending')).items[0]!
    const long = await call('POST', `/v1/reseller/applications/${pending.id}/reject`, { reason: '长'.repeat(201) })
    expect(long.status).toBe(422)
    expect(await long.json()).toMatchObject({ error: { fields: { reason: '原因最多 200 个字' } } })
    expect((await call('POST', `/v1/reseller/applications/${pending.id}/reject`, { reason: '再补充些渠道' })).status).toBe(204)
    const row = (await apps('?status=rejected')).items.find((a) => a.id === pending.id)
    expect(row?.reject_reason).toBe('再补充些渠道')
  })

  it('suspends, resumes and notes a reseller; unknown fields are 400', async () => {
    const m = (await members('?status=active')).items[0]!
    expect((await call('PATCH', `/v1/resellers/${m.user_id}`, { status: 'suspended', note: ' 先停 ' })).status).toBe(204)
    const after = (await members()).items.find((x) => x.user_id === m.user_id)!
    expect(after).toMatchObject({ status: 'suspended', note: '先停' })
    expect((await call('PATCH', `/v1/resellers/${m.user_id}`, { status: 'paused' })).status).toBe(422)
    expect((await call('PATCH', `/v1/resellers/${m.user_id}`, { brand_name: 'x' })).status).toBe(400)
  })

  it('shows the reseller TG link and clears it (admin cannot set one)', async () => {
    const m = (await members()).items.find((x) => x.telegram_url !== '')!
    expect(m.telegram_url).toMatch(/^https:\/\/t\.me\//)
    expect((await call('PATCH', `/v1/resellers/${m.user_id}`, { clear_telegram_url: 'yes' })).status).toBe(400)
    expect((await call('PATCH', `/v1/resellers/${m.user_id}`, { telegram_url: 'https://t.me/x' })).status).toBe(400)
    expect((await call('PATCH', `/v1/resellers/${m.user_id}`, { clear_telegram_url: true })).status).toBe(204)
    expect((await members()).items.find((x) => x.user_id === m.user_id)?.telegram_url).toBe('')
  })

  it('shows the reseller renewal link and clears it (admin cannot set one)', async () => {
    const m = (await members()).items.find((x) => x.renew_url !== '')!
    expect((await call('PATCH', `/v1/resellers/${m.user_id}`, { renew_url: 'https://shop.example.test/' })).status).toBe(400)
    expect((await call('PATCH', `/v1/resellers/${m.user_id}`, { clear_renew_url: true })).status).toBe(204)
    expect((await members()).items.find((x) => x.user_id === m.user_id)?.renew_url).toBe('')
  })

  it('sets, keeps and clears a reseller own discount like Go', async () => {
    const m = (await members()).items[0]!
    // 种子里统一折扣 20%：正好等于可以
    expect((await call('PATCH', `/v1/resellers/${m.user_id}`, { discount_bp: 2000 })).status).toBe(204)
    expect((await members()).items.find((x) => x.user_id === m.user_id)!.discount_bp).toBe(2000)
    // 不传不改
    expect((await call('PATCH', `/v1/resellers/${m.user_id}`, { note: '只改备注' })).status).toBe(204)
    expect((await members()).items.find((x) => x.user_id === m.user_id)!.discount_bp).toBe(2000)
    // 比统一折扣更优惠：没确认 409（带统一折扣），确认后保存
    const over = await call('PATCH', `/v1/resellers/${m.user_id}`, { discount_bp: 2500 })
    expect(over.status).toBe(409)
    expect(await over.json()).toMatchObject({ error: { code: 'conflict', fields: { reason: 'discount_above_unified', unified_discount_bp: '2000' } } })
    expect((await members()).items.find((x) => x.user_id === m.user_id)!.discount_bp).toBe(2000)
    expect((await call('PATCH', `/v1/resellers/${m.user_id}`, { discount_bp: 2500, confirm_above_unified: true })).status).toBe(204)
    expect((await members()).items.find((x) => x.user_id === m.user_id)!.discount_bp).toBe(2500)
    expect((await call('PATCH', `/v1/resellers/${m.user_id}`, { discount_bp: 9001 })).status).toBe(422)
    expect((await call('PATCH', `/v1/resellers/${m.user_id}`, { discount_bp: '30' })).status).toBe(422)
    // 种子里的 30%（比统一更优惠）：原样带回同时改上限不用确认，改成别的更优惠的值要确认
    const legacy = (await members()).items.find((x) => x.brand_name === '星河加速')!
    expect(legacy.discount_bp).toBe(3000)
    expect((await call('PATCH', `/v1/resellers/${legacy.user_id}`, { discount_bp: 3000, daily_limit: 60 })).status).toBe(204)
    expect((await call('PATCH', `/v1/resellers/${legacy.user_id}`, { discount_bp: 2900 })).status).toBe(409)
    // null 改回跟统一折扣
    expect((await call('PATCH', `/v1/resellers/${m.user_id}`, { discount_bp: null })).status).toBe(204)
    expect((await members()).items.find((x) => x.user_id === m.user_id)!.discount_bp).toBeNull()
  })

  it('saves settings as a whole with the Go wording', async () => {
    const cur = resellerSettingsSchema.parse(await (await call('GET', '/v1/settings/reseller')).json())
    const missing = await call('POST', '/v1/settings/reseller', { enabled: true })
    expect(await missing.json()).toMatchObject({ error: { fields: { discount_bp: '必填', daily_limit: '必填' } } })
    const bad = await call('POST', '/v1/settings/reseller', { enabled: true, discount_bp: 9500, daily_limit: 0 })
    expect(await bad.json()).toMatchObject({ error: { fields: { discount_bp: '折扣要在 0 到 90% 之间', daily_limit: '每天上限要在 1 到 2000 份之间' } } })
    const ok = await call('POST', '/v1/settings/reseller', { ...cur, discount_bp: 1500 })
    expect(resellerSettingsSchema.parse(await ok.json()).discount_bp).toBe(1500)
  })
})
