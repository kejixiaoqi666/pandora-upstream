import { runInNewContext } from 'node:vm'
import { describe, expect, it } from 'vitest'
import { frozenClockScript, mockClock, parseMockNow } from '../dev/mock/clock'
import { insertHome } from '../dev/home-preview'

const T = Date.parse('2026-12-04T06:00:00Z')

// 在独立上下文里跑页面那一侧的脚本，返回被换掉的 Date
function pageDate(): DateConstructor {
  const window: { Date?: DateConstructor } = {}
  runInNewContext(frozenClockScript(T), { window, Date, Array, Function })
  return window.Date!
}

describe('mock clock', () => {
  it('parses PANDORA_MOCK_NOW, treats empty as the real clock and rejects typos instead of silently falling back', () => {
    expect(parseMockNow('2026-12-04T06:00:00Z')).toBe(T)
    expect(parseMockNow(undefined)).toBeNull()
    expect(parseMockNow('')).toBeNull()
    expect(() => parseMockNow('2026-13-45')).toThrow(/PANDORA_MOCK_NOW/)
  })

  it('freezes argument-less Date in the page but keeps dates built from arguments', () => {
    const D = pageDate()
    expect(D.now()).toBe(T)
    expect(new D().getTime()).toBe(T)
    // 倒计时按 expires_at 现算：带参构造必须照旧，否则过期时间也被拨成「现在」
    expect(new D('2026-12-04T06:18:30Z').getTime() - D.now()).toBe(18.5 * 60_000)
    expect(new D(2027, 0, 15).getFullYear()).toBe(2027)
    expect(new D(0).getTime()).toBe(0)
    expect(new D() instanceof D).toBe(true)
    expect(typeof (D as unknown as () => string)()).toBe('string')
    expect(D.parse('2026-12-04T06:00:00Z')).toBe(T)
  })

  it('only hooks into vite serve', () => {
    expect(mockClock(T).apply).toBe('serve')
  })
})

describe('dev home preview', () => {
  it('puts the fragment right before #root, like the Go insertBeforeRoot', () => {
    const html = '<body>\n    <div id="root"></div>\n</body>'
    expect(insertHome(html, '<div id="ph-home"></div>')).toBe('<body>\n    <div id="ph-home"></div>\n    <div id="root"></div>\n</body>')
    expect(insertHome('<body></body>', '<div id="ph-home"></div>')).toBe('<body></body>')
  })
})
