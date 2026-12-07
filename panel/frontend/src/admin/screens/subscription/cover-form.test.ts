import { describe, expect, it } from 'vitest'
import { ADDRESS_MSG, COVER_MSG, checkCoverForm, existingCover, type CoverHost } from './cover-form'

describe('checkCoverForm', () => {
  it('accepts an IPv4 or IPv6 address and a dotted domain, trimming and lowercasing', () => {
    expect(checkCoverForm(' 203.0.113.10 ', ' CDN.Example.org ')).toEqual({ ok: true, address: '203.0.113.10', coverHost: 'cdn.example.org' })
    expect(checkCoverForm('198.51.100.1', 'a-b.c1.example.test')).toMatchObject({ ok: true })
    expect(checkCoverForm(' 2001:DB8::10 ', 'cdn.example.org')).toEqual({ ok: true, address: '2001:db8::10', coverHost: 'cdn.example.org' })
  })

  it('accepts a domain as the address (DDNS), lowercased', () => {
    expect(checkCoverForm(' Entry.Example.Test ', 'cdn.example.org')).toEqual({ ok: true, address: 'entry.example.test', coverHost: 'cdn.example.org' })
  })

  it('rejects addresses that are neither IP nor domain', () => {
    for (const bad of ['', 'not-an-ip', 'nodots', 'a..example.test', 'under_score.example.test', 'host.example.test.', '1.2.3.4.5','fe80::1%eth0', '2001:db8::g', '2001:db8:::1', '[2001:db8::1]', '203.0.113.256', '203.0.113', '203.0.113.1.5', '01.2.3.4', '203.0.113.1:80']) {
      expect(checkCoverForm(bad, 'cdn.example.org')).toEqual({ ok: false, errors: { address: ADDRESS_MSG } })
    }
  })

  it('rejects domains that are not lowercase dotted names', () => {
    for (const bad of ['', 'nodots', 'a..b.com', '-a.example.org', 'a-.example.org', 'under_score.example.org', '示例.中国', 'a b.example.org', 'x.example.org.']) {
      expect(checkCoverForm('203.0.113.10', bad)).toEqual({ ok: false, errors: { cover_host: COVER_MSG } })
    }
    expect(checkCoverForm('203.0.113.10', `${'a'.repeat(64)}.example.org`)).toMatchObject({ ok: false })
    expect(checkCoverForm('203.0.113.10', `${'a.'.repeat(130)}org`)).toMatchObject({ ok: false })
  })

  it('reports both fields at once', () => {
    expect(checkCoverForm('x', 'y')).toEqual({ ok: false, errors: { address: ADDRESS_MSG, cover_host: COVER_MSG } })
  })
})

describe('existingCover', () => {
  const list: CoverHost[] = [{ address: '203.0.113.10', cover_host: 'cdn.example.org', created_at: '', updated_at: '' }]
  it('finds by trimmed address', () => {
    expect(existingCover(list, ' 203.0.113.10 ')?.cover_host).toBe('cdn.example.org')
    expect(existingCover(list, '198.51.100.1')).toBeUndefined()
  })
})
