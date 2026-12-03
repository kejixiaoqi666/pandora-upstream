import { describe, expect, it } from 'vitest'
import { itemPath, itemTone, progressText, requiredLeft, setupGroups } from './model'
import { setupSchema, type SetupItem } from './schemas'

const item = (over: Partial<SetupItem>): SetupItem => ({ key: 'k', level: 'required', title: 't', state: 'todo', hint: '', module: 'payment', tab: 'providers', ...over })

describe('setup checklist model', () => {
  it('schema 按后端形状校验：状态与重要程度都是封闭集合', () => {
    const ok = setupSchema.safeParse({ items: [item({})], done: 0, total: 1 })
    expect(ok.success).toBe(true)
    expect(setupSchema.safeParse({ items: [{ ...item({}), state: 'maybe' }], done: 0, total: 1 }).success).toBe(false)
    expect(setupSchema.safeParse({ items: [{ ...item({}), level: 'nice' }], done: 0, total: 1 }).success).toBe(false)
    expect(setupSchema.safeParse({ items: [], done: -1, total: 0 }).success).toBe(false)
  })

  it('按 必做 / 建议 / 可选 分组，空组不出，组内顺序不变', () => {
    const list = setupSchema.parse({
      items: [item({ key: 'a', level: 'optional' }), item({ key: 'b' }), item({ key: 'c', level: 'recommended' }), item({ key: 'd' })],
      done: 0,
      total: 3,
    })
    const groups = setupGroups(list)
    expect(groups.map((g) => g.level)).toEqual(['required', 'recommended', 'optional'])
    expect(groups[0]!.items.map((i) => i.key)).toEqual(['b', 'd'])
    expect(setupGroups({ items: [item({ key: 'z', level: 'optional' })], done: 0, total: 0 }).map((g) => g.level)).toEqual(['optional'])
  })

  it('没配的可选项用灰点，必做项用红点；配好是绿点，有问题是黄点', () => {
    expect(itemTone(item({ level: 'optional', state: 'todo' }))).toBe('off')
    expect(itemTone(item({ level: 'required', state: 'todo' }))).toBe('bad')
    expect(itemTone(item({ state: 'done' }))).toBe('ok')
    expect(itemTone(item({ state: 'warn' }))).toBe('warn')
    expect(itemTone(item({ state: 'unknown' }))).toBe('off')
  })

  it('去处：空页签落到模块默认页；不认识的模块不给链接', () => {
    expect(itemPath(item({ module: 'payment', tab: 'providers' }))).toBe('/payment/providers')
    expect(itemPath(item({ module: 'plans', tab: '' }))).toBe('/plans')
    expect(itemPath(item({ module: 'system', tab: 'site' }))).toBe('/system/site')
    expect(itemPath(item({ module: 'servers', tab: '' }))).toBe('/servers')
    expect(itemPath(item({ module: 'nope', tab: '' }))).toBeNull()
    expect(itemPath(item({ module: 'toString', tab: '' }))).toBeNull()
  })

  it('进度文案与必做剩余数', () => {
    expect(progressText({ items: [], done: 3, total: 8 })).toBe('必做和建议共 8 项，已配好 3 项，还差 5 项')
    expect(progressText({ items: [], done: 8, total: 8 })).toBe('必做和建议的项都配好了')
    const list = { items: [item({ key: 'a', state: 'done' }), item({ key: 'b', state: 'warn' }), item({ key: 'c', level: 'recommended' })], done: 1, total: 3 }
    expect(requiredLeft(list)).toBe(1)
  })
})
