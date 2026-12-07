import type { Server } from 'node:http'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { demoPng } from '../dev/mock/ticket-images'
import { MOCK_ACCOUNTS } from '../dev/mock-api'
import { ticketDetailSchema as adminDetailSchema } from '../src/admin/screens/tickets/queries'
import { ticketDetailSchema } from '../src/customer/screens/tickets/queries'
import { bearer, close, loginAs, mockFetch, serve } from './mock-helpers'

// 工单图片的假后端：形状过前端 zod，上传 → 建单 / 回复挂上 → 下载原字节 → 关单后 404，与 Go 同口径

function form(bytes: Uint8Array, type = 'image/png'): FormData {
  const f = new FormData()
  f.append('file', new Blob([bytes.slice()], { type }), 'shot.png')
  return f
}

describe('mock api · customer ticket images', () => {
  let server: Server
  let base: string
  let auth: Record<string, string>
  beforeAll(async () => {
    ;({ server, base } = await serve('customer'))
    auth = bearer((await loginAs(base, MOCK_ACCOUNTS.customer)).access_token)
  })
  afterAll(() => close(server))

  const upload = (path: string, body: FormData) => fetch(`${base}${path}`, { method: 'POST', headers: auth, body })
  const detail = async (id: string) => ticketDetailSchema.parse(await (await mockFetch(base, auth, 'GET', `/v1/support/tickets/${id}`)).json())

  it('stages an image, attaches it on create, serves the bytes, and drops it on close', async () => {
    const png = demoPng(40, 30)
    const res = await upload('/v1/support/attachments', form(png))
    expect(res.status).toBe(201)
    const staged = (await res.json()) as { id: string; width: number; height: number; remaining: number }
    expect(staged).toMatchObject({ width: 40, height: 30, remaining: 9 })

    const created = await mockFetch(base, auth, 'POST', '/v1/support/tickets', { subject: '截图里的报错', category: 'connect', body: '添加时报错，截图附上，麻烦看看', attachment_ids: [staged.id] }, crypto.randomUUID())
    expect(created.status).toBe(201)
    const { id } = (await created.json()) as { id: string }
    const t = await detail(id)
    expect(t.messages[0]!.attachments.map((a) => a.id)).toEqual([staged.id])

    const img = await mockFetch(base, auth, 'GET', `/v1/support/tickets/${id}/attachments/${staged.id}?thumb=1`)
    expect(img.status).toBe(200)
    expect(img.headers.get('content-type')).toBe('image/png')
    expect(Buffer.from(await img.arrayBuffer()).equals(Buffer.from(png))).toBe(true)

    // 已发出的不能再挂一次
    const again = await mockFetch(base, auth, 'POST', `/v1/support/tickets/${id}/reply`, { body: '再补一张', attachment_ids: [staged.id] }, crypto.randomUUID())
    expect(again.status).toBe(422)
    expect(((await again.json()) as { error: { fields: Record<string, string> } }).error.fields.attachment_ids).toBe('有图片已失效，请重新上传')

    // 只有图片、正文为空也能回复
    const second = (await (await upload(`/v1/support/tickets/${id}/attachments`, form(png))).json()) as { id: string; remaining: number }
    expect(second.remaining).toBe(8)
    const reply = await mockFetch(base, auth, 'POST', `/v1/support/tickets/${id}/reply`, { body: '', attachment_ids: [second.id] }, crypto.randomUUID())
    expect(reply.status).toBe(200)
    expect((await detail(id)).messages.at(-1)!.attachments).toHaveLength(1)

    expect((await mockFetch(base, auth, 'POST', `/v1/support/tickets/${id}/close`, undefined, crypto.randomUUID())).status).toBe(200)
    // 已解决不再删图（已解决满 7 天才由后台任务统一删），本人仍能看
    expect((await mockFetch(base, auth, 'GET', `/v1/support/tickets/${id}/attachments/${staged.id}`)).status).toBe(200)
  })

  it('rejects non-images and enforces the per-round limit', async () => {
    const gif = await upload('/v1/support/attachments', form(new TextEncoder().encode('GIF89a....'), 'image/gif'))
    expect(gif.status).toBe(422)
    expect(((await gif.json()) as { error: { fields: Record<string, string> } }).error.fields.file).toBe('只支持 JPG、PNG、WebP 图片')

    const created = await mockFetch(base, auth, 'POST', '/v1/support/tickets', { subject: '连续上传测试', category: 'other', body: '这张单用来测每轮上传上限' }, crypto.randomUUID())
    const { id } = (await created.json()) as { id: string }
    const png = demoPng(8, 8)
    for (let i = 0; i < 10; i++) expect((await upload(`/v1/support/tickets/${id}/attachments`, form(png))).status).toBe(201)
    const over = await upload(`/v1/support/tickets/${id}/attachments`, form(png))
    expect(over.status).toBe(409)
    expect(((await over.json()) as { error: { message: string } }).error.message).toBe('客服回复之前最多发 10 张图片，请等客服回复后再发')
  })

  it('requires a ticket category (same as Go normalizeCreate)', async () => {
    const missing = await mockFetch(base, auth, 'POST', '/v1/support/tickets', { subject: '没有选分类', body: '这里的内容超过十个字了' }, crypto.randomUUID())
    expect(missing.status).toBe(422)
    expect(((await missing.json()) as { error: { fields: Record<string, string> } }).error.fields.category).toBe('请选择问题类型')
    const old = await mockFetch(base, auth, 'POST', '/v1/support/tickets', { subject: '旧的分类代号', category: 'general', body: '这里的内容超过十个字了' }, crypto.randomUUID())
    expect(((await old.json()) as { error: { fields: Record<string, string> } }).error.fields.category).toBe('无效的分类')
  })
})

describe('mock api · admin ticket images', () => {
  let server: Server
  let base: string
  let auth: Record<string, string>
  beforeAll(async () => {
    ;({ server, base } = await serve('admin'))
    auth = bearer((await loginAs(base, MOCK_ACCOUNTS.admin)).access_token)
  })
  afterAll(() => close(server))

  it('shows the seeded screenshots and serves them', async () => {
    const queue = (await (await mockFetch(base, auth, 'GET', '/v1/tickets?limit=100')).json()) as { tickets: Array<{ id: string; subject: string }> }
    const row = queue.tickets.find((t) => t.subject.startsWith('订阅链接在 Clash'))!
    const t = adminDetailSchema.parse(await (await mockFetch(base, auth, 'GET', `/v1/tickets/${row.id}`)).json())
    const shots = t.messages[0]!.attachments
    expect(shots).toHaveLength(2)
    const img = await mockFetch(base, auth, 'GET', `/v1/tickets/${row.id}/attachments/${shots[0]!.id}`)
    expect(img.status).toBe(200)
    expect(img.headers.get('content-type')).toBe('image/png')
    expect((await mockFetch(base, auth, 'GET', `/v1/tickets/${row.id}/attachments/${crypto.randomUUID()}`)).status).toBe(404)
  })

  it('lets the agent upload and reply with images only', async () => {
    const queue = (await (await mockFetch(base, auth, 'GET', '/v1/tickets?limit=100')).json()) as { tickets: Array<{ id: string; status: string }> }
    const row = queue.tickets.find((t) => t.status === 'open')!
    const res = await fetch(`${base}/v1/tickets/${row.id}/attachments`, { method: 'POST', headers: auth, body: form(demoPng(20, 10)) })
    expect(res.status).toBe(201)
    const up = (await res.json()) as { id: string; width: number; remaining: number }
    expect(up).toMatchObject({ width: 20 })

    // 没字没图仍拒；格式不对的 id 422
    expect((await mockFetch(base, auth, 'POST', `/v1/tickets/${row.id}/reply`, { body: '' }, crypto.randomUUID())).status).toBe(422)
    expect((await mockFetch(base, auth, 'POST', `/v1/tickets/${row.id}/reply`, { body: 'x', attachment_ids: ['bad'] }, crypto.randomUUID())).status).toBe(422)

    const reply = await mockFetch(base, auth, 'POST', `/v1/tickets/${row.id}/reply`, { body: '', attachment_ids: [up.id] }, crypto.randomUUID())
    expect(reply.status).toBe(200)
    const t = adminDetailSchema.parse(await (await mockFetch(base, auth, 'GET', `/v1/tickets/${row.id}`)).json())
    const last = t.messages.at(-1)!
    expect(last).toMatchObject({ author_kind: 'agent', body: '' })
    expect(last.attachments.map((a) => a.id)).toEqual([up.id])
  })
})
