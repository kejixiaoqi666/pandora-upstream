import { describe, expect, it } from 'vitest'
import { bannerOf, diagnose, lineStatus, noteHead, type BannerInput, type DiagnoseInput } from './diagnose'
import type { CertBadge, RunState } from './runtime'

const healthy: DiagnoseInput = {
  id: 'n1',
  serving_status: 'active',
  stale: false,
  server_id: 's1',
  pools: [{ id: 'p1', name: '亚太精选', status: 'active' }],
  delivered_to_users: true,
  delivery_note: '',
  traffic: { limit_bytes: null, reset_day: null, used_bytes: 0, reset_at: '2026-11-01T00:00:00Z', exceeded_at: null },
  cpu_percent: 30,
}

const run = (tone: RunState['tone'], label: string): RunState => ({ tone, label, detail: '' })
const cert = (tone: CertBadge['tone'], label: string): CertBadge => ({ tone, label, detail: '' })

describe('diagnose', () => {
  it('stays silent for a healthy node and for stopped ones', () => {
    expect(diagnose(healthy, run('ok', '运行中'), cert('ok', '证书正常'))).toBeNull()
    expect(diagnose({ ...healthy, serving_status: 'disabled', server_id: null }, null, null)).toBeNull()
    expect(diagnose({ ...healthy, serving_status: 'retired', server_id: null }, null, null)).toBeNull()
  })

  it('does not diagnose hidden nodes (draft or disabled)', () => {
    expect(diagnose({ ...healthy, serving_status: 'draft' }, null, null)).toBeNull()
    expect(diagnose({ ...healthy, serving_status: 'disabled' }, null, null)).toBeNull()
  })

  it('sends an unbound node to the bind dialog', () => {
    const d = diagnose({ ...healthy, server_id: null, delivered_to_users: false }, null, null)
    expect(d).toMatchObject({ tone: 'warn', text: '未绑定服务器', action: { path: '/nodes/nodes/n1/ops', query: { bind: '1' } } })
  })

  it('puts a lost heartbeat first and links to the server', () => {
    const d = diagnose({ ...healthy, stale: true, pools: [] }, run('danger', '生效失败'), null)
    expect(d).toMatchObject({ tone: 'danger', text: '心跳超时', action: { path: '/servers/s1' } })
  })

  it('reports run failures before pool and cert problems', () => {
    const d = diagnose({ ...healthy, pools: [] }, run('danger', '生效失败：端口 443/TCP 被本机其他服务占用'), cert('danger', '证书已过期'))
    expect(d?.text).toBe('生效失败：端口 443/TCP 被本机其他服务占用')
  })

  it('reports an exhausted traffic quota and where to raise it', () => {
    const traffic = { ...healthy.traffic, limit_bytes: 100, used_bytes: 100, exceeded_at: '2026-11-02T00:00:00Z' }
    const d = diagnose({ ...healthy, traffic, delivered_to_users: false, delivery_note: '本周期流量已达上限，已停止下发' }, null, null)
    expect(d).toMatchObject({ tone: 'danger', text: '本周期流量已达上限', action: { path: '/nodes/nodes/n1/settings' } })
  })

  it('flags a node without a pool', () => {
    const d = diagnose({ ...healthy, pools: [], delivered_to_users: false, delivery_note: '未划入权限组，不服务任何用户' }, null, null)
    expect(d).toMatchObject({ tone: 'warn', text: '未划入权限组', action: { path: '/nodes/nodes/n1/settings' } })
  })

  it('falls back to the first clause of the backend delivery note', () => {
    const d = diagnose(
      { ...healthy, delivered_to_users: false, delivery_note: '所在权限组没有绑定任何套餐，不会出现在任何用户的订阅里' },
      null,
      null,
    )
    expect(d?.text).toBe('所在权限组没有绑定任何套餐')
    expect(d?.detail).toContain('不会出现在任何用户的订阅里')
  })

  it('warns about a cert problem and a degraded run before soft warnings', () => {
    expect(diagnose(healthy, null, cert('warn', '证书 5 天后到期'))?.text).toBe('证书 5 天后到期')
    expect(diagnose(healthy, run('warn', '降级：用缓存服务'), null)?.text).toBe('降级：用缓存服务')
    // 暂缓下发卡在面板这边的数据：不给「看服务器」
    expect(diagnose(healthy, run('warn', '暂缓下发'), null)).toMatchObject({ tone: 'warn', text: '暂缓下发', action: null })
    expect(diagnose(healthy, run('info', '待生效'), null)).toMatchObject({ tone: 'info', text: '待生效', action: null })
  })

  it('raises high traffic use and high cpu last', () => {
    const traffic = { ...healthy.traffic, limit_bytes: 100, used_bytes: 93 }
    expect(diagnose({ ...healthy, traffic }, null, null)?.text).toBe('流量已用 93%')
    expect(diagnose({ ...healthy, cpu_percent: 91 }, null, null)?.text).toBe('CPU 偏高')
    expect(diagnose({ ...healthy, cpu_percent: 85 }, null, null)).toBeNull()
  })
})

describe('noteHead', () => {
  it('cuts at the first full-width comma, colon or dash clause', () => {
    expect(noteHead('心跳已超时：同套餐还有在线的节点时')).toBe('心跳已超时')
    expect(noteHead('所在服务器从未上报过心跳，不下发 —— 多半是还没装')).toBe('所在服务器从未上报过心跳')
    expect(noteHead('没有分隔')).toBe('没有分隔')
    expect(noteHead('')).toBe('')
  })
})

describe('bannerOf', () => {
  const full: BannerInput = { ...healthy, online_users: 12, pools: [{ id: 'p1', name: '亚太精选', status: 'active' }] }

  it('says healthy in plain words with who is online', () => {
    expect(bannerOf(full, run('ok', '运行中'), null)).toEqual({ tone: 'ok', title: '正常服务中', body: '12 人在线 · 权限组「亚太精选」', action: null })
    expect(bannerOf({ ...full, online_users: 0 }, null, null).body).toBe('暂时没有人在线 · 权限组「亚太精选」')
  })

  it('explains stopped and retired nodes without a diagnosis', () => {
    expect(bannerOf({ ...full, serving_status: 'disabled' }, null, null)).toMatchObject({ tone: 'neutral', title: '已隐藏' })
    expect(bannerOf({ ...full, serving_status: 'retired' }, null, null)).toMatchObject({ tone: 'neutral', title: '已下线', action: null })
  })

  it('carries the diagnosis with the full backend sentence and the next step', () => {
    const b = bannerOf({ ...full, pools: [], delivered_to_users: false, delivery_note: '未划入权限组，不服务任何用户' }, null, null)
    expect(b).toMatchObject({ tone: 'warn', title: '未划入权限组', body: '未划入权限组，不服务任何用户', action: { path: '/nodes/nodes/n1/settings' } })
  })

  it('tells a hidden node how to show, and an unbound one to bind first', () => {
    const b = bannerOf({ ...full, serving_status: 'draft' }, null, null)
    expect(b.title).toBe('已隐藏')
    expect(b.body).toContain('显示节点')
    const u = bannerOf({ ...full, serving_status: 'draft', server_id: null }, null, null)
    expect(u).toMatchObject({ title: '已隐藏，还没绑服务器', action: { path: '/nodes/nodes/n1/ops', query: { bind: '1' } } })
  })
})

describe('lineStatus', () => {
  it('says each thing once: online, the problem instead of online, nothing for hidden', () => {
    expect(lineStatus(healthy, null, null)).toMatchObject({ tone: 'ok', text: '在线', action: null })
    // 隐藏的节点开关已经说了，这一格不再写「已隐藏」
    expect(lineStatus({ ...healthy, serving_status: 'disabled' }, null, null)).toBeNull()
    expect(lineStatus({ ...healthy, serving_status: 'draft' }, null, null)).toBeNull()
    // 没绑服务器、开关灰着的：写出原因和去处
    expect(lineStatus({ ...healthy, serving_status: 'draft', server_id: null }, null, null)).toMatchObject({
      text: '未绑定服务器',
      action: { label: '去绑定', path: '/nodes/nodes/n1/ops', query: { bind: '1' } },
    })
    expect(lineStatus({ ...healthy, serving_status: 'retired' }, null, null)).toMatchObject({ text: '已下线' })
    // 离线不再「离线」旁边又写「心跳超时」：照筛选叫离线，原因进悬停，下一步保留
    const stale = lineStatus({ ...healthy, stale: true }, null, null)
    expect(stale).toMatchObject({ tone: 'danger', text: '离线', action: { label: '看服务器', path: '/servers/s1' } })
    expect(stale?.detail).toContain('失联')
    // 别的问题直接替掉「在线」
    expect(lineStatus({ ...healthy, pools: [] }, null, null)).toMatchObject({ tone: 'warn', text: '未划入权限组' })
    expect(lineStatus(healthy, null, cert('warn', '10 天内到期'))).toMatchObject({ tone: 'warn', text: '10 天内到期' })
  })
})
