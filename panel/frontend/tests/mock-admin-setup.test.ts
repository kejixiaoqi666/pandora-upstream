import type { Server } from 'node:http'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { MOCK_ACCOUNTS } from '../dev/mock-api'
import { setupSchema } from '../src/admin/screens/setup/schemas'
import { bearer, close, loginAs, mockFetch, serve } from './mock-helpers'

describe('mock api · admin setup checklist', () => {
  let server: Server
  let base: string
  let auth: Record<string, string>
  beforeAll(async () => {
    ;({ server, base } = await serve('admin'))
    auth = bearer((await loginAs(base, MOCK_ACCOUNTS.admin)).access_token)
  })
  afterAll(() => close(server))

  it('answers in the shape of the Go setupResponse, and counts only required + recommended', async () => {
    const res = await mockFetch(base, auth, 'GET', '/v1/dashboard/setup')
    expect(res.status).toBe(200)
    const list = setupSchema.parse(await res.json())
    const counted = list.items.filter((i) => i.level !== 'optional')
    expect(list.total).toBe(counted.length)
    expect(list.done).toBe(counted.filter((i) => i.state === 'done').length)
    expect(list.items.some((i) => i.level === 'optional')).toBe(true)
  })

  it('needs a login', async () => {
    const res = await mockFetch(base, {}, 'GET', '/v1/dashboard/setup')
    expect(res.status).toBe(401)
  })
})
