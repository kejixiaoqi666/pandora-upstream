import type { Server } from 'node:http'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { MOCK_ACCOUNTS } from '../dev/mock-api'
import { lookupNumber, requestLookupResponse } from '../src/admin/screens/security/request-lookup'
import { bearer, close, loginAs, mockFetch, serve } from './mock-helpers'

const both = '10000000-0000-4000-8000-00001234abcd'
const onlyFetch = '2' + both.slice(1), onlyGateway = '3' + both.slice(1), neither = '4' + both.slice(1)

describe('按请求全号读取两份独立证据', () => {
  let base: string, server: Server, auth: Record<string, string>
  beforeAll(async () => {
    ;({ base, server } = await serve('admin'))
    auth = bearer((await loginAs(base, MOCK_ACCOUNTS.admin)).access_token)
  })
  afterAll(() => close(server))
  const call = (id: string, headers = auth) => mockFetch(base, headers, 'GET', `/v1/guard/request-lookup?request_id=${encodeURIComponent(id)}`)
  it.each([[both, 2, 2], [onlyFetch, 0, 1], [onlyGateway, 1, 0], [neither, 0, 0]] as const)('同尾号也只命中本全号 %s', async (id, ng, nf) => {
    const raw = await (await call(id.toUpperCase())).json()
    const r = requestLookupResponse.parse(raw)
    expect(raw).toEqual(r) // schema 外的令牌、证据全文、UA 等字段一概不应返回。
    expect(r.request_id).toBe(id)
    expect(r.gateway.rows).toHaveLength(ng); expect(r.fetches.rows).toHaveLength(nf)
    expect(r.gateway.has_more || r.fetches.has_more).toBe(false)
    if (id === both) {
      expect(r.gateway.rows.map((v) => v.action)).toEqual(['allow', 'observe'])
      expect(new Set(r.fetches.rows.map((v) => v.user_id)).size).toBe(2)
      expect(r.fetches.rows[0]).toMatchObject({ user_id: r.gateway.rows[0]!.user_id, subscription_id: expect.any(String), credential_id: expect.any(String), ua_family: 'sing-box', result: 'ok', ops: false })
    }
  })
  it('不接受短号、无连字符或空编号，匿名不可查', async () => {
    expect(lookupNumber(` ${both.toUpperCase()} `)).toBe(both)
    for (const raw of ['', both.slice(-8), both.replaceAll('-', ''), both.slice(1)]) {
      expect(lookupNumber(raw)).toBeNull()
      expect((await call(raw)).status).toBe(422)
    }
    expect((await call(both, {})).status).toBe(401)
  })
  it('允许未识别属主和处置，不把缺失字段解析成空结果', async () => {
    const r = requestLookupResponse.parse(await (await call(both)).json())
    const f = { ...r.fetches.rows[0], user_id: null, email: '', subscription_id: null, credential_id: null, format: null, result: 'not_found' }
    const sample = { ...r, gateway: { rows: [{ ...r.gateway.rows[0], action: null }], has_more: true }, fetches: { rows: [f], has_more: false } }
    expect(requestLookupResponse.parse(sample)).toEqual(sample)
    expect(requestLookupResponse.safeParse({ ...sample, fetches: { rows: [{ ...f, credential_id: undefined }], has_more: false } }).success).toBe(false)
    expect(requestLookupResponse.safeParse({ ...sample, gateway: undefined }).success).toBe(false)
  })
})
