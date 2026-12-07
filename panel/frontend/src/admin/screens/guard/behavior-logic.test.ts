import { describe, expect, it } from 'vitest'
import { guardBadges, looksMarked, traceStartOf } from './behavior-logic'

const att = { watch: 196, would_ban: 1, open_cases: 3, challenged_24h: 0, would_block_24h: 0 }
const label = '建议封禁 1 个账号；处理中案件 3 个（另有关注 196 个，不计入）'

describe('guardBadges', () => {
  it('只数高风险：建议封禁 + 处理中案件，关注只写进悬停文字；侧栏数字 = 页签数字之和', () => {
    const b = guardBadges(att)
    expect(b.nav?.count).toBe(4)
    expect(b.tabs['security:todo']).toEqual({ count: 4, label })
    expect(b.subs).toEqual({ 'todo/behavior': 1, 'todo/cases': 3 })
    expect(b.nav?.label).toBe(label)
  })
  it('待确认告警算进侧栏，落在日志页签与告警分段', () => {
    const b = guardBadges(att, 2)
    expect(b.nav?.count).toBe(6)
    expect(b.tabs['security:logs']?.count).toBe(2)
    expect(b.subs['logs/alerts']).toBe(2)
    expect(b.nav?.label).toBe(`${label}；待确认告警 2 条`)
    expect(guardBadges(undefined, 1).nav).toEqual({ count: 1, label: '待确认告警 1 条' })
  })
  it('只有关注、没有高风险时不画（11-12：关注常年一两百个，角标一直 99+）', () => {
    expect(guardBadges({ ...att, would_ban: 0, open_cases: 0 })).toEqual({ nav: null, tabs: {}, subs: {} })
  })
  it('没有待处理或还没加载时不画', () => {
    expect(guardBadges(undefined).nav).toBeNull()
    expect(guardBadges({ ...att, watch: 0, would_ban: 0, open_cases: 0 })).toEqual({ nav: null, tabs: {}, subs: {} })
  })
})

describe('traceStartOf', () => {
  it('ip / account 打开画像，q 预填搜索', () => {
    expect(traceStartOf(new URLSearchParams('ip=203.0.113.7'))).toEqual({ q: '203.0.113.7', target: { kind: 'ip', key: '203.0.113.7' } })
    expect(traceStartOf(new URLSearchParams('account=u1&q=x'))).toEqual({ q: 'x', target: { kind: 'account', key: 'u1' } })
    expect(traceStartOf(new URLSearchParams('q=%20abcdef12%20'))).toEqual({ q: 'abcdef12', target: null })
    expect(traceStartOf(new URLSearchParams(''))).toEqual({ q: '', target: null })
  })
})

describe('looksMarked', () => {
  it('认水印标记的形状', () => {
    expect(looksMarked('# pdwm-abcdefghijklmnop')).toBe(true)
    expect(looksMarked('# pdwm-short')).toBe(false)
    expect(looksMarked('sni=edge-abcd2345.example.test')).toBe(true)
    expect(looksMarked('sni=edge.example.test')).toBe(false)
    expect(looksMarked('short_id=ab12cd3400c0ffee')).toBe(true)
    expect(looksMarked('sid=ab12cd34')).toBe(false)
  })
})
