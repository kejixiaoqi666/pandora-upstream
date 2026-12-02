import type { Server } from 'node:http'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { usableDownloads } from '../src/portal/screens/common/downloads'
import { close, serve } from './mock-helpers'

// 内容取自后台假后端共享的文件，别的测试文件可能同时在改它，所以这里只断言形状与规则，不断言具体条目
describe('mock api · portal client downloads', () => {
  let server: Server
  let base: string
  beforeAll(async () => {
    ;({ server, base } = await serve('portal'))
  })
  afterAll(() => close(server))

  it('is public and returns an array of platform / name / url that survives the portal filter', async () => {
    const res = await fetch(`${base}/v1/client-downloads`)
    expect(res.status).toBe(200)
    const body = (await res.json()) as { apps: Array<{ platform: string; name: string; url: string }> }
    expect(Array.isArray(body.apps)).toBe(true)
    for (const a of body.apps) expect(Object.keys(a).sort()).toEqual(['name', 'platform', 'url'])
    expect(usableDownloads(body.apps)).toHaveLength(body.apps.length)
  })
})
