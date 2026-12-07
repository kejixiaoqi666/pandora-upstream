import type { Server } from 'node:http'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { MOCK_ACCOUNTS } from '../dev/mock-api'
import { usersSchema } from '../src/admin/screens/users/schemas'
import type { UserFilterBody } from '../src/admin/screens/users/user-filter'
import { bearer, close, loginAs, mockFetch, serve } from './mock-helpers'

// 照 Go ListUsers（11-12）：不选状态时列表不含已注销；选「已注销」、按 id 精确查照常能看到。
// 单独一个文件：要注销一个种子用户，会改掉别的文件依赖的总数。
describe('mock api · admin users list hides deleted by default', () => {
  let server: Server
  let base: string
  let auth: Record<string, string>
  beforeAll(async () => {
    ;({ server, base } = await serve('admin'))
    auth = bearer((await loginAs(base, MOCK_ACCOUNTS.admin)).access_token)
  })
  afterAll(() => close(server))

  const rows = async (filter: UserFilterBody) => {
    const res = await mockFetch(base, auth, 'GET', `/v1/users?filter=${encodeURIComponent(JSON.stringify(filter))}&limit=100`)
    expect(res.status).toBe(200)
    return usersSchema.parse(await res.json())
  }

  it('a deleted account leaves the default list but stays reachable', async () => {
    const before = await rows({})
    let goneId = ''
    for (const u of before.users.filter((x) => x.status === 'active')) {
      const res = await mockFetch(base, auth, 'POST', `/v1/users/${u.id}/delete`, {})
      if (res.status === 200) {
        goneId = u.id
        break
      }
    }
    expect(goneId).not.toBe('')

    const after = await rows({})
    expect(after.total).toBe(before.total - 1)
    expect(after.users.some((u) => u.id === goneId)).toBe(false)

    const deleted = await rows({ status: ['deleted'] })
    expect(deleted.users.map((u) => u.id)).toContain(goneId)
    const exact = await rows({ q: goneId })
    expect(exact.users.map((u) => u.id)).toEqual([goneId])
  })
})
