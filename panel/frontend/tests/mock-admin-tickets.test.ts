import type { Server } from 'node:http'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { MOCK_ACCOUNTS } from '../dev/mock-api'
import { bearer, close, loginAs, mockFetch, serve } from './mock-helpers'

describe('mock api · admin tickets', () => {
  let server: Server
  let base: string
  let auth: Record<string, string>
  beforeAll(async () => {
    ;({ server, base } = await serve('admin'))
    auth = bearer((await loginAs(base, MOCK_ACCOUNTS.admin)).access_token)
  })
  afterAll(() => close(server))

  interface Ticket { id: string; ticket_no: string; message_count: number; last_reply_at: string; related_order: { id: string; order_no: string } | null }
  const get = async <T>(path: string): Promise<T> => {
    const res = await mockFetch(base, auth, 'GET', path)
    expect(res.status).toBe(200)
    return (await res.json()) as T
  }

  it('客服消息允许连续编辑，拒绝旧版本与用户消息，撤回后不可修改', async () => {
    const queue = await get<{ tickets: Ticket[] }>('/v1/tickets?limit=100')
    const t = await get<Ticket & { messages: Array<{ id: string; author_kind: string }> }>(`/v1/tickets/${queue.tickets[0]!.id}`)
    const reply = await mockFetch(base, auth, 'POST', `/v1/tickets/${t.id}/reply`, { body: '原客服消息' }, crypto.randomUUID())
    expect(reply.status).toBe(200)
    const d = await get<typeof t>(`/v1/tickets/${t.id}`)
    const m = d.messages.at(-1)!
    const path = `/v1/tickets/${t.id}/messages/${m.id}`
    const key = crypto.randomUUID()
    expect((await mockFetch(base, auth, 'PATCH', path, { body: '第一次编辑', version: 1 }, key)).status).toBe(200)
    expect((await mockFetch(base, auth, 'PATCH', path, { body: '第一次编辑', version: 1 }, key)).status).toBe(200)
    expect((await mockFetch(base, auth, 'PATCH', path, { body: '过期编辑', version: 1 }, crypto.randomUUID())).status).toBe(409)
    expect((await mockFetch(base, auth, 'PATCH', path, { body: '第二次编辑', version: 2 }, crypto.randomUUID())).status).toBe(200)
    expect((await mockFetch(base, auth, 'POST', `${path}/withdraw`, { version: 3 }, crypto.randomUUID())).status).toBe(200)
    const result = await get<{ messages: Array<{ id: string; body: string; withdrawn: boolean; version: number; attachments: unknown[] }> }>(`/v1/tickets/${t.id}`)
    expect(result.messages.find((x) => x.id === m.id)).toMatchObject({ body: '', withdrawn: true, version: 4, attachments: [] })
    expect((await mockFetch(base, auth, 'PATCH', path, { body: '不可恢复', version: 4 }, crypto.randomUUID())).status).toBe(409)
    const user = t.messages.find((x) => x.author_kind === 'user')!
    expect((await mockFetch(base, auth, 'PATCH', `/v1/tickets/${t.id}/messages/${user.id}`, { body: '不可修改用户', version: 1 }, crypto.randomUUID())).status).toBe(409)
  })

  it('sort=recent 按最后消息时间倒序；坏 sort 回 422；搜索跨状态并含未撤回的正文', async () => {
    const all = await get<{ tickets: Ticket[] }>('/v1/tickets?limit=100&sort=recent')
    const times = all.tickets.map((t) => t.last_reply_at)
    expect(times).toEqual([...times].sort().reverse())
    const bad = await mockFetch(base, auth, 'GET', '/v1/tickets?sort=oldest')
    expect(bad.status).toBe(422)
    expect(((await bad.json()) as { error: { fields: Record<string, string> } }).error.fields.sort).toBeTruthy()
    // 正文里的词：取一张单的第一条消息的一段，搜得到这张单
    const first = all.tickets[0]!
    const d = await get<{ messages: Array<{ body: string; withdrawn: boolean }> }>(`/v1/tickets/${first.id}`)
    const word = d.messages.find((m) => !m.withdrawn && m.body.length >= 4)!.body.slice(0, 4)
    const hit = await get<{ tickets: Ticket[] }>(`/v1/tickets?limit=100&sort=recent&q=${encodeURIComponent(word)}`)
    expect(hit.tickets.map((t) => t.id)).toContain(first.id)
  })

  it('R114: detail joins the related order and counts messages like the queue', async () => {
    const queue = await get<{ tickets: Ticket[] }>('/v1/tickets?limit=100')
    expect(queue.tickets.every((t) => t.related_order === null)).toBe(true)
    const row = queue.tickets.find((t) => t.ticket_no.endsWith('4818'))!
    const detail = await get<Ticket & { messages: Array<{ created_at: string }> }>(`/v1/tickets/${row.id}`)
    expect(detail.related_order).toMatchObject({ order_no: expect.any(String) })
    expect(detail.message_count).toBe(row.message_count)
    expect(detail.message_count).toBe(detail.messages.length)
    expect(detail.last_reply_at).toBe(row.last_reply_at)
    expect(detail.last_reply_at).toBe(detail.messages.at(-1)!.created_at)
    // 关联的是一张真实存在的订单
    expect((await mockFetch(base, auth, 'GET', `/v1/orders/${detail.related_order!.id}`)).status).toBe(200)
  })
})
