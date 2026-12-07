import { describe, expect, it } from 'vitest'
import { ruleBrief, ruleSummary } from './routing'
import type { Route } from './routing-schemas'

const route = (matcher: Record<string, unknown>, extra: Partial<Route> = {}) =>
  ({ matcher, outbound_tag: 'us', enabled: true, note: '', ...extra }) as Route

describe('ruleBrief（链式组勾选框的短名）', () => {
  it('只列前三个值，多出的写总数，备注在前', () => {
    const r = route({ domain_suffix: ['chatgpt.com', 'openai.com', 'oaistatic.com', 'claude.ai', 'anthropic.com'] }, { note: 'AI 走美国' })
    expect(ruleBrief(r)).toBe('AI 走美国 · 域名后缀 chatgpt.com, openai.com, oaistatic.com 等 5 个 → us')
    // 列表页的长文字不受影响
    expect(ruleSummary(r)).toContain('anthropic.com')
  })

  it('不超过三个值时原样列出，没有备注不加前缀', () => {
    expect(ruleBrief(route({ domain_suffix: ['netflix.com', 'nflxvideo.net'] }))).toBe('域名后缀 netflix.com, nflxvideo.net → us')
  })

  it('兜底与旧类型', () => {
    expect(ruleBrief(route({}, { outbound_tag: 'direct' }))).toBe('兜底（全部） → direct')
    expect(ruleBrief(route({ domain_suffix: ['a.com'], port: ['443', '80', '8443', '22'] }))).toMatch(/等 5 个 → us$/)
  })
})
