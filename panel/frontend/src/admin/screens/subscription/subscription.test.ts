import { describe, expect, it } from 'vitest'
import { CLASH_META_DNS_MAX_BYTES, CLIENT_FORMATS, clashMetaDNSError, NO_DOH_FORMATS, REWRITE_CLIENTS, checkRewriteForm, extrasAutoBuild, extrasBody, extrasFormFrom, fetchLimitError, importMinutesError, subscriptionExtrasSchema, type SubscriptionExtras } from './subscription'

const saved: SubscriptionExtras = {
  info_nodes: false,
  protocol_prefix: true,
  clash_fake_ip: false,
  clash_meta_dns: '',
  fetch_limit_per_hour: 60,
  host_rewrites: [],
  import_shortlink_url: '',
  import_telegram_url: '',
  import_guard: 'off',
  import_guard_minutes: 5,
}

describe('extrasFormFrom', () => {
  it('keeps the two switches and the fetch limit', () => {
    expect(extrasFormFrom(saved)).toEqual({ infoNodes: false, protocolPrefix: true, clashFakeIP: false, fetchLimit: '60', shortlink: '', telegram: '', importGuard: 'off', importMinutes: '5' })
  })
})

describe('import guard (订阅导入限时)', () => {
  it('submits a changed mode and minutes', () => {
    const form = extrasFormFrom(saved)
    expect(extrasBody({ ...form, importGuard: 'first' }, saved)).toEqual({ body: { import_guard: 'first' } })
    expect(extrasBody({ ...form, importMinutes: ' 10 ' }, saved)).toEqual({ body: { import_guard_minutes: 10 } })
  })

  it('rejects minutes outside 1–60 before sending', () => {
    const form = extrasFormFrom(saved)
    expect(importMinutesError('0')).toBe('导入时限要在 1 到 60 分钟之间')
    expect(importMinutesError('61')).toBe('导入时限要在 1 到 60 分钟之间')
    expect(importMinutesError('60')).toBeNull()
    expect(extrasAutoBuild({ ...form, importMinutes: '90' }, saved)).toEqual({ errors: { import_guard_minutes: '导入时限要在 1 到 60 分钟之间' } })
  })

  it('treats an old backend without the fields as off / 5', () => {
    const old: Record<string, unknown> = { ...saved }
    delete old.import_guard
    delete old.import_guard_minutes
    const parsed = subscriptionExtrasSchema.parse(old)
    expect(parsed.import_guard).toBe('off')
    expect(parsed.import_guard_minutes).toBe(5)
  })
})

describe('extrasBody', () => {
  it('only includes changed fields', () => {
    const form = extrasFormFrom(saved)
    const out = extrasBody({ ...form, infoNodes: true }, saved)
    expect(out).toEqual({ body: { info_nodes: true } })
  })

  it('returns empty body when nothing changed', () => {
    const form = extrasFormFrom(saved)
    expect(extrasBody(form, saved)).toEqual({ body: {} })
  })

  it('submits a changed fetch limit as a number', () => {
    const form = extrasFormFrom(saved)
    expect(extrasBody({ ...form, fetchLimit: '120' }, saved)).toEqual({ body: { fetch_limit_per_hour: 120 } })
  })

  it('drops an invalid fetch limit from the body', () => {
    const form = extrasFormFrom(saved)
    expect(extrasBody({ ...form, fetchLimit: 'abc' }, saved)).toEqual({ body: {} })
  })
})

describe('fetchLimitError', () => {
  it('rejects out-of-range and non-integer input', () => {
    for (const text of ['0', '10001', '1.5', '', 'abc']) {
      expect(fetchLimitError(text)).toBe('每小时拉取上限要在 1 到 10000 之间')
    }
  })

  it('accepts integers within range, ignoring surrounding spaces', () => {
    for (const text of ['1', ' 60 ', '10000']) {
      expect(fetchLimitError(text)).toBeNull()
    }
  })
})

describe('CLIENT_FORMATS', () => {
  it('has exactly one fallback row as the last entry', () => {
    const fallbacks = CLIENT_FORMATS.filter((r) => r.fallback)
    expect(fallbacks).toHaveLength(1)
    expect(CLIENT_FORMATS[CLIENT_FORMATS.length - 1]?.fallback).toBe(true)
  })

  it('lists Surge and Quantumult X with their own formats, not the URI fallback', () => {
    const surge = CLIENT_FORMATS.find((r) => r.ua === 'surge')
    const qx = CLIENT_FORMATS.find((r) => r.ua === 'quantumult')
    expect(surge?.format).toBe('Surge')
    expect(qx?.format).toBe('Quantumult X')
    const fallback = CLIENT_FORMATS[CLIENT_FORMATS.length - 1]
    expect(fallback?.clients).not.toContain('Quantumult X')
  })
})

describe('extrasAutoBuild', () => {
  const s: SubscriptionExtras = { info_nodes: false, protocol_prefix: false, clash_fake_ip: false, clash_meta_dns: '', fetch_limit_per_hour: 60, host_rewrites: [], import_shortlink_url: '', import_telegram_url: '', import_guard: 'off', import_guard_minutes: 5 }
  const f = extrasFormFrom(s)
  it('没改动给 null，只带改了的键', () => {
    expect(extrasAutoBuild(f, s)).toBeNull()
    expect(extrasAutoBuild({ ...f, protocolPrefix: true }, s)).toEqual({ body: { protocol_prefix: true } })
    expect(extrasAutoBuild({ ...f, clashFakeIP: true }, s)).toEqual({ body: { clash_fake_ip: true } })
  })
  it('短链转换网站去首尾空白，没变不发', () => {
    expect(extrasAutoBuild({ ...f, shortlink: ' https://short.example.test/ ' }, s)).toEqual({ body: { import_shortlink_url: 'https://short.example.test/' } })
    const withURL = { ...s, import_shortlink_url: 'https://short.example.test/' }
    expect(extrasAutoBuild(extrasFormFrom(withURL), withURL)).toBeNull()
    expect(extrasAutoBuild({ ...extrasFormFrom(withURL), shortlink: '' }, withURL)).toEqual({ body: { import_shortlink_url: '' } })
  })
  it('TG 群链接去首尾空白，没变不发，清空发空串', () => {
    expect(extrasAutoBuild({ ...f, telegram: ' https://t.me/example_group ' }, s)).toEqual({ body: { import_telegram_url: 'https://t.me/example_group' } })
    const withTG = { ...s, import_telegram_url: 'https://t.me/example_group' }
    expect(extrasAutoBuild(extrasFormFrom(withTG), withTG)).toBeNull()
    expect(extrasAutoBuild({ ...extrasFormFrom(withTG), telegram: '' }, withTG)).toEqual({ body: { import_telegram_url: '' } })
  })
  it('拉取上限不合法时给错误、不发请求', () => {
    expect(extrasAutoBuild({ ...f, fetchLimit: '0' }, s)).toEqual({ errors: { fetch_limit_per_hour: '每小时拉取上限要在 1 到 10000 之间' } })
  })
})

describe('checkRewriteForm', () => {
  it('normalizes and requires both addresses and at least one client', () => {
    expect(checkRewriteForm(' Old.Example.com ', 'V6.example.com', ['surge'])).toEqual({
      ok: true,
      rule: { find: 'old.example.com', replace: 'v6.example.com', formats: ['surge'], enabled: true, note: '' },
    })
    expect(checkRewriteForm('', 'a.example.com', ['surge']).ok).toBe(false)
    expect(checkRewriteForm('a.example.com', 'A.example.com', ['surge']).ok).toBe(false)
    expect(checkRewriteForm('a.example.com', 'b.example.com', []).ok).toBe(false)
  })

  it('no-DoH preset only lists known clients', () => {
    const known = new Set(REWRITE_CLIENTS.map((c) => c.value))
    expect(NO_DOH_FORMATS.every((f) => known.has(f))).toBe(true)
  })
})

describe('clashMetaDNSError', () => {
  it('空白表示恢复内置；整段缩进或流式写法交给后端整理', () => {
    expect(clashMetaDNSError('')).toBeNull()
    expect(clashMetaDNSError('\r\n  \n')).toBeNull()
    expect(clashMetaDNSError('# 说明\nnameserver: ["https://223.5.5.5/dns-query"]\nfallback-filter:\n  geoip: true')).toBeNull()
    expect(clashMetaDNSError('  nameserver: [a]\n  ipv6: false')).toBeNull()
    expect(clashMetaDNSError('{nameserver: [a]}')).toBeNull()
  })
  it('挡掉常见的粘贴错误，文案与后端同字', () => {
    expect(clashMetaDNSError('dns:\n  nameserver: []')).toBe('不要写 dns: 这一行，直接写它下面的键')
    expect(clashMetaDNSError('nameserver:\n\t- a')).toBe('YAML 不能用 Tab 缩进，请改成空格')
    expect(clashMetaDNSError('nameserver: ["' + 'x'.repeat(CLASH_META_DNS_MAX_BYTES) + '"]')).toBe('自定义 DNS 段不能超过 16 KB')
  })
  it('老版本后端没有这一项时缺省为空', () => {
    const old: Partial<SubscriptionExtras> = { ...saved }
    delete old.clash_meta_dns
    expect(subscriptionExtrasSchema.parse(old).clash_meta_dns).toBe('')
  })
})
