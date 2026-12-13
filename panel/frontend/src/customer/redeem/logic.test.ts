import { describe, expect, it } from 'vitest'
import { callCard, errorText, expiryLine, normalizeInput, planLine, readCard, stateLabel, trafficLine } from './logic'

describe('礼品卡兑换页', () => {
  it('读卡：链接只收 http(s)，形状不对按空值', () => {
    const v = readCard({ code: 'TQ-AB12-····-CD34', plan: '月付', state: 'live', link: 'javascript:alert(1)', traffic_limit: 'x', traffic_used: -5 })
    expect(v).toMatchObject({ code: 'TQ-AB12-····-CD34', link: '', traffic_limit: null, traffic_used: 0, period_end: null })
    expect(readCard({ link: 'https://rsub.example.test/a/b' }).link).toBe('https://rsub.example.test/a/b')
    expect(readCard(null).code).toBe('')
  })

  it('输入规整与说法', () => {
    expect(normalizeInput(' tq-ab12 cd34-ef56 ')).toBe('TQAB12CD34EF56')
    expect(stateLabel('live')).toBe('使用中')
    expect(stateLabel('ended')).toBe('不可用')
    const now = new Date('2026-12-13T00:00:00Z')
    expect(expiryLine({ state: 'pending', permanent: false, period_end: null }, now)).toBe('第一次在 App 里更新后开始计时')
    expect(expiryLine({ state: 'live', permanent: true, period_end: null }, now)).toBe('长期有效')
    expect(expiryLine({ state: 'live', permanent: false, period_end: '2026-12-23T00:00:00Z' }, now)).toMatch(/（剩 10 天）$/)
    expect(trafficLine({ traffic_limit: null, traffic_used: 0 })).toContain('不限量')
    expect(planLine({ plan: '月付', traffic_limit: null })).toBe('月付')
  })

  it('错误：限频带秒数，校验取字段的话，5xx 不露原文', () => {
    expect(errorText(429, { error: { retry_after: 12 } })).toBe('操作太频繁，请 12 秒后再试')
    expect(errorText(404, { error: { message: '这张卡不能用，请核对卡密' } })).toBe('这张卡不能用，请核对卡密')
    expect(errorText(422, { error: { message: 'x', fields: { code: '请输入卡密' } } })).toBe('请输入卡密')
    expect(errorText(500, { error: { message: 'db down' } })).toBe('暂时连不上，请稍后再试')
  })

  it('请求：POST 同源接口、不带 cookie，失败回话', async () => {
    let seen: { url: string; init?: RequestInit } | null = null
    const ok = (async (url: string, init?: RequestInit) => {
      seen = { url, init }
      return new Response(JSON.stringify({ code: 'TQ-AB12-····-CD34', state: 'live', link: 'https://x.test/a/b' }), { status: 200 })
    }) as typeof fetch
    const got = await callCard('query', 'tq-ab12', ok)
    expect(got).toMatchObject({ ok: true, view: { link: 'https://x.test/a/b' } })
    expect(seen!.url).toBe('/v1/reseller-cards/query')
    expect(seen!.init).toMatchObject({ method: 'POST', credentials: 'omit', body: JSON.stringify({ code: 'tq-ab12' }) })
    const down = (async () => {
      throw new Error('offline')
    }) as typeof fetch
    expect(await callCard('redeem', 'x', down)).toEqual({ ok: false, message: '网络不通，请检查网络后再试' })
  })
})
