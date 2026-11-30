import type { Server } from 'node:http'
import { afterAll, beforeAll, describe, expect, it } from 'vitest'
import { MOCK_ACCOUNTS } from '../dev/mock-api'
import { userStore } from '../dev/mock/admin/users'
import { profileSchema } from '../src/admin/screens/users/schemas'
import { bearer, close, loginAs, mockFetch, serve } from './mock-helpers'

// 用户详情里的防御块（DEF-701-c）：形状照 identity/handler 的 defenseViewResponse，
// 内容来自 node/service/defense_user_view.go —— 按 IP 给事实，不含其他账号的身份。
describe('mock api · user profile defense block', () => {
  let server: Server
  let base: string
  let auth: Record<string, string>
  beforeAll(async () => {
    ;({ server, base } = await serve('admin'))
    auth = bearer((await loginAs(base, MOCK_ACCOUNTS.admin)).access_token)
  })
  afterAll(() => close(server))

  const profile = async (id: string) => profileSchema.parse(await (await mockFetch(base, auth, 'GET', `/v1/users/${id}/profile`)).json())

  it('schemas accept the block for every seeded user', async () => {
    for (const u of userStore.slice(0, 12)) {
      const p = await profile(u.id)
      expect(p.defense.sources.every((s) => s.source !== '')).toBe(true)
      expect(p.defense.blocked).toBe(p.defense.sources.filter((s) => s.blocked).length)
      // worst 是 sources 里最高的档；空列表时为 ''
      const rank = (b: string) => ['low', 'watch', 'elevated', 'high', 'severe'].indexOf(b)
      const top = p.defense.sources.reduce((m, s) => (rank(s.band) > rank(m) ? s.band : m), '')
      expect(p.defense.worst).toBe(top)
    }
  })

  it('shows the shared-IP member blocked on the datacenter egress, sorted first', async () => {
    // 203.0.113.45 是三个账号共用的机房出口，节点上有一条 L4 生效中规则
    const member = userStore[5]!
    const p = await profile(member.id)
    expect(p.ips.some((r) => r.ip === '203.0.113.45')).toBe(true)
    const blocked = p.defense.sources.filter((s) => s.blocked)
    expect(blocked.length).toBe(1)
    expect(blocked[0]).toMatchObject({ source: '203.0.113.45', kind: 'datacenter', level: 4 })
    expect(blocked[0]!.rule_expires_at).not.toBeNull()
    expect(Date.parse(blocked[0]!.rule_expires_at!)).toBeGreaterThan(Date.now())
    // 被封的排在最前，其余按分数降序
    expect(p.defense.sources[0]!.source).toBe('203.0.113.45')
    expect(p.defense.worst).toBe('high')
    // 分数与证据同口径：封顶 0–100
    for (const s of p.defense.sources) {
      const sum = s.evidence.reduce((n, e) => n + e.points, 0)
      expect(s.score).toBe(Math.max(0, Math.min(100, sum)))
    }
  })

  it('keeps a row per distinct source and never leaks other accounts', async () => {
    const p = await profile(userStore[5]!.id)
    const keys = p.defense.sources.map((s) => s.source)
    expect(new Set(keys).size).toBe(keys.length)
    // 防御块里没有邮箱、账号 id 这类身份字段
    const raw = JSON.stringify(p.defense)
    for (const u of userStore) expect(raw.includes(u.email)).toBe(false)
  })

  it('has no defense rows for a source that never reached a node', async () => {
    // 每个来源都会有一行；事件数为 0 表示节点侧没有探测记录
    const p = await profile(userStore[2]!.id)
    const idle = p.defense.sources.filter((s) => s.events === 0)
    expect(idle.length).toBeGreaterThan(0)
    for (const s of idle) {
      expect(s.last_seen).toBeNull()
      expect(s.blocked).toBe(false)
      expect(s.level).toBe(0)
    }
  })
})
