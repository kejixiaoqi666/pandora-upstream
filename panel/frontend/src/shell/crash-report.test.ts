import { describe, expect, it } from 'vitest'
import { createCrashReporter, crashPayload, pageRoute, type CrashPayload } from './crash-report'

describe('前端报错上报', () => {
  it('页面只留路由的固定词：令牌、编号、查询都不发出去', () => {
    expect(pageRoute('')).toBe('/')
    expect(pageRoute('#/')).toBe('/')
    expect(pageRoute('#/orders')).toBe('/orders')
    expect(pageRoute('#/quick-login/aB3dE5fG7hI9jK1lM3nO5pQ')).toBe('/quick-login/:x')
    expect(pageRoute('#/mail-login/qwertyuiopasdfghjklzxcvb?next=/x')).toBe('/mail-login/:x')
    expect(pageRoute('#/subs/42?tab=nodes')).toBe('/subs/:x')
    expect(pageRoute('#/abcdefghijklmnopqrst')).toBe('/:x')
    expect(pageRoute('#/settings/security')).toBe('/settings/:x')
  })

  it('不是 Error 的对象只记类型名，不序列化内容', () => {
    class ApiProblem {
      email = 'a@example.test'
    }
    const p = crashPayload('unhandledrejection', new ApiProblem(), '#/')
    expect(p).toEqual({ source: 'unhandledrejection', name: 'ApiProblem', message: '', stack: '', page: '/' })
    expect(JSON.stringify(p)).not.toContain('example.test')
    expect(crashPayload('error', 'Script error.', '#/').message).toBe('Script error.')
    expect(crashPayload('error', undefined, '#/')).toMatchObject({ name: 'undefined', message: 'undefined' })
  })

  it('同样的报错只发一次，每页最多 5 条，分包取不到不发', () => {
    const sent: CrashPayload[] = []
    const report = createCrashReporter((p) => sent.push(p), () => '#/orders')
    report('screen', new TypeError('a'))
    report('error', new TypeError('a'))
    report('error', new Error('Failed to fetch dynamically imported module: x.js'))
    expect(sent.map((p) => [p.source, p.message, p.page])).toEqual([['screen', 'a', '/orders']])
    for (let i = 0; i < 10; i++) report('error', new Error(`e${i}`))
    expect(sent).toHaveLength(5)
  })
})
