import type { Server } from 'node:http'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { MOCK_ACCOUNTS } from '../dev/mock-api'
import { bearer, close, loginAs, mockFetch, serve } from './mock-helpers'

// 只在假后端有的演示开关：让实时事件流断开（后台「实时更新已暂停」提示，批 8.2）
describe('mock api · events switch', () => {
  let server: Server
  let base: string
  let auth: Record<string, string>
  beforeAll(async () => {
    ;({ server, base } = await serve('admin'))
    auth = bearer((await loginAs(base, MOCK_ACCOUNTS.admin)).access_token)
  })
  afterAll(() => close(server))

  const open = async () => {
    const ctl = new AbortController()
    const res = await fetch(`${base}/v1/events`, { headers: auth, signal: ctl.signal })
    return { res, ctl }
  }
  const setMode = (mode: string) => fetch(`${base}/__mock/events`, { method: 'POST', body: JSON.stringify({ mode }) })

  it('down：已开的流被掐断，重连回 503 带完整 UUID 的 request_id；stop 回 403；up 恢复', async () => {
    const first = await open()
    expect(first.res.status).toBe(200)
    const reader = first.res.body!.getReader()
    await reader.read()
    expect((await setMode('down')).status).toBe(200)
    // 流被服务端掐断：读到结束（或连接被重置报错）就算断了
    const ended = await (async () => {
      try {
        for (;;) if ((await reader.read()).done) return true
      } catch {
        return true
      }
    })()
    expect(ended).toBe(true)

    const down = await mockFetch(base, auth, 'GET', '/v1/events')
    expect(down.status).toBe(503)
    expect(((await down.json()) as { error: { request_id: string } }).error.request_id).toMatch(/^[0-9a-f-]{36}$/)

    await setMode('stop')
    expect((await mockFetch(base, auth, 'GET', '/v1/events')).status).toBe(403)

    expect((await setMode('bogus')).status).toBe(422)
    await setMode('up')
    const again = await open()
    expect(again.res.status).toBe(200)
    again.ctl.abort()
  })
})
