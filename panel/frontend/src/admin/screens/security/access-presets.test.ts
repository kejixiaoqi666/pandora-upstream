import { describe, expect, it } from 'vitest'
import { addPreset, parsePresets, presetNameProblem, presetSummary, PRESETS_MAX, removePreset, serializePresets } from './access-presets'
import { accessExportQuery, EMPTY_ACCESS_FILTER, pickedIpList } from './access'

describe('访问日志筛选预设', () => {
  const f = { view: 'login' as const, ip: ' 203.0.113.9 ', user: 'u@example.test' }

  it('存取往返，名字与字段去空白', () => {
    const list = addPreset([], '  登录失败  ', f)
    expect(list).toEqual([{ name: '登录失败', filter: { view: 'login', ip: '203.0.113.9', user: 'u@example.test' } }])
    expect(parsePresets(serializePresets(list))).toEqual(list)
  })

  it('同名覆盖并挪到最前，超过上限丢最旧的', () => {
    let list = addPreset([], 'a', EMPTY_ACCESS_FILTER)
    list = addPreset(list, 'b', EMPTY_ACCESS_FILTER)
    list = addPreset(list, 'a', f)
    expect(list.map((p) => p.name)).toEqual(['a', 'b'])
    expect(list[0]!.filter.view).toBe('login')
    for (let i = 0; i < 20; i++) list = addPreset(list, `p${i}`, EMPTY_ACCESS_FILTER)
    expect(list).toHaveLength(PRESETS_MAX)
    expect(list[0]!.name).toBe('p19')
    expect(removePreset(list, 'p19').map((p) => p.name)).not.toContain('p19')
  })

  it('存储里的脏数据丢掉，不抛错', () => {
    expect(parsePresets(null)).toEqual([])
    expect(parsePresets('{')).toEqual([])
    expect(parsePresets('{"a":1}')).toEqual([])
    const raw = JSON.stringify([
      { name: 'ok', view: 'all', ip: '', user: '' },
      { name: 'bad-view', view: 'nope', ip: '', user: '' },
      { name: '', view: 'all', ip: '', user: '' },
      { name: 'ok', view: 'error', ip: '', user: '' },
      { name: 'x', view: 'all', ip: 1, user: '' },
      null,
    ])
    expect(parsePresets(raw).map((p) => p.name)).toEqual(['ok'])
  })

  it('名字校验与摘要', () => {
    expect(presetNameProblem(' ')).toBe('给预设起个名字')
    expect(presetNameProblem('x'.repeat(21))).toBe('名字最多 20 个字')
    expect(presetNameProblem('机房')).toBeNull()
    expect(presetSummary({ view: 'login', ip: '203.0.113.9', user: '' })).toBe('登录 · IP 203.0.113.9')
  })
})

describe('访问日志导出与勾选', () => {
  it('导出查询与列表同一套筛选，不带分页', () => {
    expect(accessExportQuery({ view: 'error', ip: ' 203.0.113.9 ', user: '' })).toEqual({ category: undefined, outcome: 'error', ip: '203.0.113.9', user: undefined })
    const q = accessExportQuery({ view: 'login', ip: '', user: 'u' })
    expect(q).not.toHaveProperty('limit')
    expect(q).not.toHaveProperty('offset')
    expect(q.category).toBe('login')
  })

  it('勾选的 IP 排好、去掉空串', () => {
    expect(pickedIpList(new Set(['203.0.113.9', '', '198.51.100.2']))).toEqual(['198.51.100.2', '203.0.113.9'])
  })
})
