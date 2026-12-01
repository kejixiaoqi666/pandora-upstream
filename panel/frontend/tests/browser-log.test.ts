import { describe, expect, it } from 'vitest'
import * as browserLog from '../dev/browser-log'
import { clientScript, formatBrowserLine } from '../dev/browser-log'

const at = new Date('2026-12-01T00:00:00Z')

// 在假的浏览器环境里跑注入页面的那段脚本，返回它 POST 出去的条目
type Fn = (...a: unknown[]) => void
type FakeConsole = Record<'log' | 'info' | 'warn' | 'error' | 'debug', Fn>

function runClient(hash: string, call: (c: FakeConsole) => void) {
  const bodies: string[] = []
  const timers: Array<() => void> = []
  const noop: Fn = () => {}
  const fakeConsole: FakeConsole = { log: noop, info: noop, warn: noop, error: noop, debug: noop }
  const fakeFetch = (_url: string, init: { body: string }) => {
    bodies.push(init.body)
    return Promise.resolve()
  }
  new Function('console', 'fetch', 'location', 'setTimeout', 'addEventListener', clientScript)(
    fakeConsole,
    fakeFetch,
    { pathname: '/', hash },
    (fn: () => void) => timers.push(fn),
    () => {},
  )
  call(fakeConsole)
  for (const fn of timers.splice(0)) fn()
  return bodies.flatMap((b) => JSON.parse(b) as Array<{ level: string; msg: string; path: string }>)
}

describe('browser log line', () => {
  it('is one greppable line tagged [browser] with the app and page', () => {
    const line = formatBrowserLine('admin', { level: 'error', msg: 'boom\nat foo', path: '/#/plans' }, at)
    expect(line).toBe('2026-12-01T00:00:00.000Z [browser] admin error /#/plans boom ⏎ at foo\n')
  })

  it('caps huge messages and tolerates a non-string payload', () => {
    const line = formatBrowserLine('customer', { msg: 'x'.repeat(10_000) })
    expect(line.length).toBeLessThan(4200)
    expect(line).toContain('[browser] customer log ')
    expect(formatBrowserLine('customer', { msg: 42 })).toContain(' 42\n')
  })
})

// 审查 O1 第 1 条：凭据不能进 dev.log（页面脚本序列化前一次，落盘前再一次）
describe('browser log redaction', () => {
  const secrets = ['MAILTOK123', 'QUICKTOK321', 'ACCESS456', 'PW789', 'COOKIE000', 'REFRESH111', 'BEARER222']

  it('masks login-link tokens in the page path and secret-looking keys in the message before writing', () => {
    const line = formatBrowserLine(
      'customer',
      {
        level: 'log',
        path: '/#/mail-login/MAILTOK123',
        msg: '{"access_token":"ACCESS456","nested":{"password":"PW789"},"cookie":"pandora_rt=COOKIE000"} refresh=REFRESH111 Authorization: Bearer BEARER222 see /#/quick-login/QUICKTOK321',
      },
      at,
    )
    for (const s of secrets) expect(line).not.toContain(s)
    expect(line).toContain('/#/mail-login/[redacted]')
    // 不误伤：普通字段、错误码照常留着
    expect(formatBrowserLine('customer', { msg: '{"code":"validation_failed","email":"user@example.test"}' })).toContain(
      'validation_failed',
    )
  })

  it('redacting twice (page, then server) gives the same text', () => {
    const once = browserLog.redactText('{"access_token":"A1","password":"P2"} Authorization: Bearer B3 /#/mail-login/M4')
    expect(browserLog.redactText(once)).toBe(once)
    expect(once).not.toContain(']]')
  })

  it('page script redacts by key before serialising and masks the path it reports', () => {
    const entries = runClient('#/quick-login/QUICKTOK321', (c) => {
      c.log({ access_token: 'ACCESS456', nested: { password: 'PW789', ok: 'keep-me' }, cookie: 'COOKIE000' })
      c.warn('token in text: refresh_token=REFRESH111')
    })
    expect(entries).toHaveLength(2)
    const all = JSON.stringify(entries)
    for (const s of secrets) expect(all).not.toContain(s)
    expect(all).toContain('keep-me')
    expect(entries[0]?.path).toBe('/#/quick-login/[redacted]')
  })
})

// 审查 O1 第 2 条：上报端点只收同源的 JSON，字段不能拆出新行、level 只收固定几种
describe('browser log endpoint', () => {
  it('keeps a forged entry on one line and pins the level', () => {
    const line = formatBrowserLine('customer', {
      level: 'x\n2026-12-01T00:00:00.000Z [pandora-serve] FORGED',
      path: '/\r\n[pandora-worker] FORGED2',
      msg: 'a\u2028b\u0000c',
    })
    expect(line.split('\n')).toHaveLength(2) // 一行加结尾的换行
    expect(line).toContain('[browser] customer log ')
    // eslint-disable-next-line no-control-regex -- 断言控制字符没落盘
    expect(line).not.toMatch(/[\r\u2028\u0000]/)
  })

  it('accepts only same-origin application/json POSTs', () => {
    const check = (browserLog as Record<string, unknown>).checkLogRequest as (
      method: string,
      headers: Record<string, string | undefined>,
    ) => number
    expect(typeof check).toBe('function')
    const host = '127.0.0.1:5191'
    const json = 'application/json'
    expect(check('POST', { host, 'content-type': json, 'sec-fetch-site': 'same-origin', origin: `http://${host}` })).toBe(0)
    expect(check('POST', { host, 'content-type': json, origin: `http://${host}` })).toBe(0)
    expect(check('GET', { host, 'content-type': json, 'sec-fetch-site': 'same-origin' })).toBe(405)
    expect(check('POST', { host, 'content-type': 'text/plain', 'sec-fetch-site': 'same-origin' })).toBe(415)
    expect(check('POST', { host, 'content-type': json, 'sec-fetch-site': 'cross-site', origin: 'https://evil.example' })).toBe(403)
    expect(check('POST', { host, 'content-type': json, origin: 'https://evil.example' })).toBe(403)
    expect(check('POST', { host, 'content-type': json })).toBe(403)
  })
})
