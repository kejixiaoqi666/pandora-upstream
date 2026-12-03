import { describe, expect, it } from 'vitest'
import { CLIENT_FORMATS, NO_DOH_FORMATS, REWRITE_CLIENTS, checkRewriteForm, extrasAutoBuild, extrasBody, extrasFormFrom, fetchLimitError, type SubscriptionExtras } from './subscription'

const saved: SubscriptionExtras = {
  info_nodes: false,
  protocol_prefix: true,
  clash_fake_ip: false,
  fetch_limit_per_hour: 60,
  host_rewrites: [],
}

describe('extrasFormFrom', () => {
  it('keeps the two switches and the fetch limit', () => {
    expect(extrasFormFrom(saved)).toEqual({ infoNodes: false, protocolPrefix: true, clashFakeIP: false, fetchLimit: '60' })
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
  const s: SubscriptionExtras = { info_nodes: false, protocol_prefix: false, clash_fake_ip: false, fetch_limit_per_hour: 60, host_rewrites: [] }
  const f = extrasFormFrom(s)
  it('没改动给 null，只带改了的键', () => {
    expect(extrasAutoBuild(f, s)).toBeNull()
    expect(extrasAutoBuild({ ...f, protocolPrefix: true }, s)).toEqual({ body: { protocol_prefix: true } })
    expect(extrasAutoBuild({ ...f, clashFakeIP: true }, s)).toEqual({ body: { clash_fake_ip: true } })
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
