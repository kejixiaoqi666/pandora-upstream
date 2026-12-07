import { describe, expect, it } from 'vitest'
import { activateBlock } from './logic'
import {
  activationHint,
  bindBlock,
  bindBody,
  serverAcceptsNodes,
  validateBind,
  freePort,
  portHint,
  serverPickOptions,
  usedPorts,
} from './bind'
import { basicFromRow, createBody, emptyBasic, patchBody, BASIC_STEP_KEYS, validateBasic, NO_POOL_HINT } from './basic-form'
import { row } from './testing'

describe('basic info and PATCH', () => {
  const filled = {
    name: 'A',
    displayName: '',
    serverId: 's',
    poolIds: ['p1'],
    nodeType: 'shadowsocks',
    host: 'h',
    port: '443',
    rate: '1',
    country: 'HK',
  }

  it('validateBasic: creating requires country; editing does not', () => {
    expect(validateBasic({ ...filled, country: '' }, true).country_code).toBe('请选择地区')
    expect(validateBasic({ ...filled, country: '' }, false).country_code).toBeUndefined()
    expect(validateBasic(filled, true)).toEqual({})
  })

  it('uses new error copy for name and port', () => {
    const e = validateBasic({ ...filled, name: '', port: '70000' }, true)
    expect(e.name).toBe('必填')
    expect(e.server_host).toBeUndefined()
    expect(e.server_port).toBe('1–65535')
  })

  it('requires a pool on create only', () => {
    expect(validateBasic({ ...filled, poolIds: [] }, true)).toEqual({ pool_ids: NO_POOL_HINT })
    expect(validateBasic({ ...filled, poolIds: [] }, false).pool_ids).toBeUndefined()
  })

  it('emptyBasic defaults port to 443', () => {
    expect(emptyBasic().port).toBe('443')
  })

  it('creates with only filled optionals, uppercasing the country', () => {
    const body = createBody({ ...filled, poolIds: ['p1'], port: '8388', rate: '1.5', country: 'hk' }, { cipher: 'aes-256-gcm' })
    expect(body).toMatchObject({ name: 'A', server_id: 's', server_port: 8388, country_code: 'HK', pool_ids: ['p1'] })
  })

  it('validateBasic: unbound create allows empty server, port and host', () => {
    const base = { ...filled, serverId: '', port: '', host: '' }
    const e = validateBasic(base, true)
    expect(e.server_id).toBeUndefined()
    expect(e.server_port).toBeUndefined()
    expect(e.server_host).toBeUndefined()
    expect(validateBasic({ ...base, serverId: 's1', port: '' }, true).server_port).toBe('选了服务器就要填端口（1–65535）')
    expect(validateBasic({ ...filled, host: '' }, false, true).server_host).toBe('必填：在役节点要有对外地址')
  })

  it('createBody omits server_id and server_port when empty', () => {
    const body = createBody({ ...filled, serverId: '', port: '', host: '' }, {})
    expect(body).not.toHaveProperty('server_id')
    expect(body).not.toHaveProperty('server_port')
  })

  it('patchBody omits server_port when port cleared', () => {
    const n = row()
    const b = { ...basicFromRow(n), port: '' }
    const body = patchBody(n, b, { changed: false, config: {} })
    expect(body).not.toHaveProperty('server_port')
  })

  it('activateBlock and bindBlock', () => {
    expect(activateBlock({ server_id: null })).toBe('先在「身份与操作」里绑定服务器再显示')
    expect(activateBlock({ server_id: 's1' })).toBeNull()
    expect(bindBlock({ serving_status: 'draft', movable: true })).toBeNull()
    expect(bindBlock({ serving_status: 'disabled', movable: true })).toBeNull()
    expect(bindBlock({ serving_status: 'active', movable: true })).toBeNull()
    expect(bindBlock({ serving_status: 'retired', movable: false })).toBe('节点已下线')
  })

  it('serverAcceptsNodes 与后端 lockServerForNodes 一致：只拒已退役', () => {
    for (const status of ['draft', 'ready', 'draining', 'maintenance'] as const) expect(serverAcceptsNodes({ status })).toBe(true)
    expect(serverAcceptsNodes({ status: 'retired' })).toBe(false)
  })

  it('validateBind and bindBody', () => {
    expect(validateBind('', '443')).toEqual({ server_id: '选择要绑定的服务器' })
    expect(validateBind('s1', 'x').server_port).toBe('1–65535')
    expect(bindBody({ row_version: 3 }, 's1', '443')).toEqual({ row_version: 3, server_id: 's1', server_port: 443 })
  })

  it('freePort skips ports taken on the same server', () => {
    const n = (id: string, server_id: string | null, server_port: number | null) => ({ id, server_id, server_port })
    expect(freePort('s1', [])).toBe(443)
    expect(freePort('s1', [n('a', 's1', 443), n('b', 's2', 8443)])).toBe(8443)
    expect(freePort('s1', [n('a', 's1', 443)], 'a')).toBe(443)
    expect(freePort('s1', [443, 8443, 2053, 2083, 2087, 2096, 10443, 20000].map((p, i) => n(String(i), 's1', p)))).toBe(20001)
  })

  it('usedPorts and portHint list ports taken on the chosen server', () => {
    const n = (id: string, server_id: string | null, server_port: number | null) => ({ id, server_id, server_port })
    const nodes = [n('a', 's1', 8389), n('b', 's1', 8388), n('c', 's1', 8388), n('d', 's2', 443), n('e', 's1', null)]
    expect(usedPorts('s1', nodes)).toEqual([8388, 8389])
    expect(usedPorts('s1', nodes, 'a')).toEqual([8388])
    expect(portHint([])).toBe('同一台服务器上端口先到先得；这台还没有别的节点占端口')
    expect(portHint([8388, 8389])).toBe('同一台服务器上端口先到先得；这台已用 8388、8389，缺省已避开')
    expect(portHint([1, 2, 3, 4, 5, 6, 7])).toBe('同一台服务器上端口先到先得；这台已用 1、2、3、4、5、6 等 7 个，缺省已避开')
  })

  it('serverPickOptions sorts by region and puts the region first', () => {
    const s = (id: string, name: string, region_code: string | null, city: string, extra: Partial<{ enrolled: boolean; status: 'ready' | 'draft' | 'retired' }> = {}) => ({
      id,
      name,
      region_code,
      city,
      node_count: 2,
      capacity_nodes: 16,
      status: extra.status ?? ('ready' as const),
      enrolled: extra.enrolled ?? true,
    })
    const opts = serverPickOptions([s('1', 'jp-tyo-edge-2', 'JP', '东京'), s('2', 'kr-sel-edge-1', 'KR', ''), s('3', 'zz-new', null, '', { enrolled: false, status: 'draft' }), s('4', 'old', 'HK', '', { status: 'retired' })])
    expect(opts.map((o) => o.value)).toEqual(['4', '1', '2', '3'])
    expect(opts[1]).toEqual({ value: '1', label: 'JP 日本 东京 · jp-tyo-edge-2（2/16 个节点）', disabled: false })
    expect(opts[2]!.label).toBe('KR 韩国 · kr-sel-edge-1（2/16 个节点）')
    expect(opts[0]!.disabled).toBe(true)
    expect(opts[3]!.label).toBe('zz-new（2/16 个节点）（未接入）')
  })

  it('sends only changed fields and leaves protocol_config out unless the protocol changed', () => {
    const n = row()
    const b = { ...basicFromRow(n), name: '香港 01 · 新', country: '', poolIds: ['p1'] }
    expect(patchBody(n, b, { changed: false, config: { x: 1 } })).toEqual({ row_version: 5, name: '香港 01 · 新', pool_ids: ['p1'], country_code: null })
    expect(patchBody(n, basicFromRow(n), { changed: true, config: { network: 'ws' } })).toEqual({ row_version: 5, protocol_config: { network: 'ws' } })
  })

  it('lists basic wizard step keys', () => {
    expect(BASIC_STEP_KEYS).toContain('country_code')
    expect(BASIC_STEP_KEYS).toContain('server_port')
  })
})

describe('activationHint and NO_POOL_HINT', () => {
  it('returns updated hint when node is not assigned to a pool', () => {
    expect(activationHint('未划入权限组，不服务任何用户')).toBe(
      '已上线。节点还没划入权限组，不服务任何用户——下一步在「设置」页签的「访问」里点「编辑」选一个权限组。',
    )
  })

  it('keeps pool not bound to plans hint intact', () => {
    expect(activationHint('所在权限组没有绑定任何套餐，暂时不服务任何用户')).toBe(
      '已上线。所在权限组还没绑定套餐，暂时不服务用户——下一步到「套餐」页，在套餐版本里选上这个权限组并发布。',
    )
  })

  it('appends other warnings after 已上线。', () => {
    expect(activationHint('其他警告')).toBe('已上线。其他警告')
  })

  it('NO_POOL_HINT matches standard node pool wording', () => {
    expect(NO_POOL_HINT).toBe('至少选一个权限组：不在任何权限组里的节点不服务任何用户')
  })
})
