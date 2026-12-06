import { describe, expect, it } from 'vitest'
import { buildExemptionBody, buildOwnBody, emptyExemptionForm, exemptTitle, exemptTone, expiryText, gateSummary, observedText, prefixOfSource, riskView, sourceTag } from './exempt'
import type { Exemption, ReplayReport, ReplaySource } from './schemas'

const NOW = new Date('2026-10-30T12:00:00Z')

const report = (over: Partial<ReplayReport> = {}): ReplayReport => ({
  observed_since: '2026-10-18T12:00:00Z',
  observed_days: 12,
  min_days: 30,
  domestic_total: 0,
  uncovered: 0,
  high_uncovered: 0,
  overseas_datacenter: 0,
  own_marked: 0,
  risk_level: 3,
  gate_ok: false,
  gate_reasons: [],
  sources: [],
  ...over,
})

const source = (over: Partial<ReplaySource> = {}): ReplaySource => ({
  source: '203.0.113.7',
  class: { kind: 'datacenter', confidence: 'high', domestic: true, asn: 64500, as_name: '示例云', country: 'CN', evidence: [] },
  first_seen: '2026-10-20T00:00:00Z',
  last_seen: '2026-10-29T00:00:00Z',
  hits: 3,
  exemption: '',
  exempt_note: '',
  own_id: null,
  own_note: '',
  blockable: true,
  ...over,
})

describe('prefixOfSource', () => {
  it('turns an IPv4 source into a /32 and leaves an IPv6 /64 source alone', () => {
    expect(prefixOfSource('203.0.113.7')).toBe('203.0.113.7/32')
    expect(prefixOfSource('2001:db8:77::/64')).toBe('2001:db8:77::/64')
  })
})

describe('gate wording', () => {
  it('says not started, then progress, and mirrors the server verdict', () => {
    expect(observedText(report({ observed_since: null, observed_days: 0 }))).toBe('还没开始')
    expect(observedText(report())).toBe('12 / 30 天')
    expect(gateSummary(report({ gate_ok: true, risk_level: 1 }))).toEqual({ tone: 'ok', label: '可以启用' })
    expect(gateSummary(report())).toEqual({ tone: 'warn', label: '3 级 · 警告' })
    expect(gateSummary(report({ risk_level: 4 }))).toEqual({ tone: 'danger', label: '4 级 · 危险' })
  })
  it('treats an unknown risk level as the most dangerous', () => {
    expect(riskView(0)).toBe(riskView(4))
    expect(riskView(9).label).toBe('危险')
  })
  it('shows an own-machine mark ahead of the exemption, and says it is not an exemption', () => {
    expect(sourceTag(source())).toEqual({ tone: 'warn', label: '未登记' })
    const own = source({ own_id: 'o1', own_note: '自家中转' })
    expect(sourceTag(own)).toEqual({ tone: 'neutral', label: '自己的机器' })
    expect(exemptTitle(own)).toContain('自家中转')
    expect(exemptTitle(own)).toContain('不是豁免')
  })
  it('does not alarm about sources the policy would not block', () => {
    const medium = source({ blockable: false, class: { ...source().class, confidence: 'medium' } })
    expect(sourceTag(medium)).toEqual({ tone: 'neutral', label: '不会被封' })
    expect(sourceTag({ ...medium, exemption: 'manual' })).toEqual({ tone: 'ok', label: '已登记' })
    expect(exemptTitle(medium)).toContain('不封这类')
    expect(exemptTitle(source())).toContain('会误伤')
  })
  it('flags an unregistered source as needing attention and a registered one as fine', () => {
    expect(exemptTone('')).toBe('warn')
    expect(exemptTone('manual')).toBe('ok')
    expect(exemptTone('infra')).toBe('ok')
  })
})

describe('buildExemptionBody', () => {
  it('requires a prefix and caps the note by characters, not bytes', () => {
    expect(buildExemptionBody(emptyExemptionForm, NOW)).toMatchObject({ ok: false, errors: { prefix: expect.any(String) } })
    const long = buildExemptionBody({ prefix: '203.0.113.0/24', note: '字'.repeat(201), days: '0' }, NOW)
    expect(long).toMatchObject({ ok: false, errors: { note: expect.any(String) } })
    expect(buildExemptionBody({ prefix: '203.0.113.0/24', note: '字'.repeat(200), days: '0' }, NOW).ok).toBe(true)
  })
  it('trims, and turns the lifetime in days into an absolute expiry (null = no expiry)', () => {
    const forever = buildExemptionBody({ prefix: ' 203.0.113.0/24 ', note: ' 探针 ', days: '0' }, NOW)
    expect(forever).toEqual({ ok: true, body: { prefix: '203.0.113.0/24', note: '探针', expires_at: null } })
    const week = buildExemptionBody({ prefix: '203.0.113.7', note: '临时放行', days: '7' }, NOW)
    expect(week).toEqual({ ok: true, body: { prefix: '203.0.113.7', note: '临时放行', expires_at: '2026-11-06T12:00:00.000Z' } })
  })
  it('keeps the note optional (stored empty) but caps its length', () => {
    for (const blank of ['', '   ']) {
      const out = buildExemptionBody({ prefix: '203.0.113.0/24', note: blank, days: '0' }, NOW)
      expect(out).toMatchObject({ ok: true, body: { note: '' } })
    }
    expect(buildExemptionBody({ prefix: '203.0.113.0/24', note: '字'.repeat(201), days: '0' }, NOW)).toMatchObject({ ok: false, errors: { note: expect.any(String) } })
  })
})

describe('buildOwnBody', () => {
  it('requires a prefix, trims, keeps the note optional and caps it', () => {
    expect(buildOwnBody({ prefix: ' ', note: '' })).toMatchObject({ ok: false, errors: { prefix: expect.any(String) } })
    expect(buildOwnBody({ prefix: ' 203.0.113.7/32 ', note: ' 自家中转 ' })).toEqual({ ok: true, body: { prefix: '203.0.113.7/32', note: '自家中转' } })
    expect(buildOwnBody({ prefix: '203.0.113.7', note: '' })).toEqual({ ok: true, body: { prefix: '203.0.113.7', note: '' } })
    expect(buildOwnBody({ prefix: '203.0.113.7', note: '字'.repeat(201) })).toMatchObject({ ok: false, errors: { note: expect.any(String) } })
  })
})

describe('expiryText', () => {
  const base: Exemption = { id: 'x', prefix: '203.0.113.0/24', note: '', created_at: '2026-10-01T00:00:00Z', expires_at: null, active: true }
  const fmt = (iso: string) => iso.slice(0, 10)
  it('distinguishes permanent, upcoming and lapsed', () => {
    expect(expiryText(base, fmt)).toBe('长期有效')
    expect(expiryText({ ...base, expires_at: '2026-12-01T00:00:00Z' }, fmt)).toBe('2026-12-01 到期')
    expect(expiryText({ ...base, expires_at: '2026-10-02T00:00:00Z', active: false }, fmt)).toBe('2026-10-02 已到期')
  })
})

describe('按域名豁免', () => {
  it('旧版后端没有 hosts 字段时按空列表解析', async () => {
    const { exemptionsResponse } = await import('./schemas')
    const l = exemptionsResponse.parse({ manual: [], infra: [], own: [] })
    expect(l.hosts).toEqual([])
  })
  it('新增的响应既可以是网段也可以是域名', async () => {
    const { exemptionCreatedSchema } = await import('./schemas')
    const host = exemptionCreatedSchema.parse({
      id: 'h1', hostname: 'entry.example.com', note: '', created_at: '2026-12-06T00:00:00Z', expires_at: null, active: true,
      addrs: ['203.0.113.9'], resolved_at: '2026-12-06T00:00:00Z', resolve_error: '',
    })
    expect('hostname' in host && host.hostname).toBe('entry.example.com')
    const net = exemptionCreatedSchema.parse({ id: 'e1', prefix: '203.0.113.0/24', note: '', created_at: '2026-12-06T00:00:00Z', expires_at: null, active: true })
    expect('prefix' in net && net.prefix).toBe('203.0.113.0/24')
  })
  it('写域名也能提交，只拦空串', () => {
    const ok = buildExemptionBody({ ...emptyExemptionForm, prefix: ' entry.example.com ' }, NOW)
    expect(ok.ok && ok.body.prefix).toBe('entry.example.com')
    const empty = buildExemptionBody({ ...emptyExemptionForm, prefix: '  ' }, NOW)
    expect(!empty.ok && empty.errors.prefix).toContain('域名')
  })
  it('到期文案对域名豁免同样适用', () => {
    expect(expiryText({ expires_at: null, active: true }, (s) => s)).toBe('长期有效')
  })
})
