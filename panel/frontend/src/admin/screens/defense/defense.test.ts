import { describe, expect, it } from 'vitest'
import {
  buildGroupBody,
  buildGroupDelete,
  buildSettingsBody,
  changeLines,
  effectiveLine,
  presetOf,
  PRESETS,
  effectiveMode,
  formOf,
  NOTE_MAX,
  weakens,
  groupSummary,
  type SettingsForm,
} from './logic'
import { ago, desired } from './testing'

describe('effectiveMode', () => {
  const f = formOf(desired)
  it('is the lower of the master switch and the level', () => {
    expect(effectiveMode(f, 'level2')).toBe('enforce')
    expect(effectiveMode({ ...f, mode: 'monitor' }, 'level2')).toBe('monitor')
    expect(effectiveMode({ ...f, mode: 'off' }, 'level2')).toBe('off')
    expect(effectiveMode({ ...f, level2: 'off' }, 'level2')).toBe('off')
    expect(effectiveMode(f, 'level3')).toBe('monitor')
  })
})

describe('预设档位', () => {
  const byKey = (k: string) => PRESETS.find((p) => p.key === k)!.form
  it('四个预设两两不同，并能从表单认回来', () => {
    expect(new Set(PRESETS.map((p) => JSON.stringify(p.form))).size).toBe(PRESETS.length)
    for (const p of PRESETS) expect(presetOf(p.form)?.key).toBe(p.key)
  })
  it('标准是香港现状：L2、L3 强制，L4、L5 只观察', () => {
    expect(byKey('standard')).toEqual({ mode: 'enforce', level2: 'enforce', level3: 'enforce', level4: 'monitor', level5: 'monitor' })
  })
  it('严格全部强制，关闭全部关，观察全部仅观察', () => {
    expect(Object.values(byKey('strict')).every((m) => m === 'enforce')).toBe(true)
    expect(Object.values(byKey('off')).every((m) => m === 'off')).toBe(true)
    expect(Object.values(byKey('monitor')).every((m) => m === 'monitor')).toBe(true)
  })
  it('改过任何一项就是自定义，说明按总开关取较低的一档', () => {
    const custom = { ...byKey('standard'), level4: 'enforce' as const }
    expect(presetOf(custom)).toBeNull()
    expect(effectiveLine({ ...custom, mode: 'monitor' })).toBe('L2 仅观察，L3 仅观察，L4 仅观察，L5 仅观察')
    expect(effectiveLine(custom)).toBe('L2 强制执行，L3 强制执行，L4 强制执行，L5 仅观察')
  })
})

describe('weakens and changeLines', () => {
  const base: SettingsForm = formOf(desired)
  it('flags only downgrades', () => {
    expect(weakens(base, { ...base, level3: 'enforce' })).toBe(false)
    expect(weakens(base, { ...base, level2: 'monitor' })).toBe(true)
    expect(weakens(base, { ...base, mode: 'off' })).toBe(true)
    expect(weakens(base, { ...base, level3: 'off' })).toBe(true)
    expect(weakens(base, base)).toBe(false)
  })
  it('lists each change once, master first', () => {
    expect(changeLines(base, { ...base, mode: 'monitor', level3: 'enforce' })).toEqual(['总开关：强制执行 → 仅观察', 'L3 拖延：仅观察 → 强制执行'])
    expect(changeLines(base, base)).toEqual([])
  })
})

describe('buildSettingsBody', () => {
  const base: SettingsForm = formOf(desired)
  it('keeps the reason optional and carries it trimmed', () => {
    expect(buildSettingsBody(base, '  ')).toEqual({ ok: true, body: { ...base, note: '' } })
    expect(buildSettingsBody(base, '  压测前临时降档  ')).toEqual({ ok: true, body: { ...base, note: '压测前临时降档' } })
  })
  it('caps the reason at NOTE_MAX characters, not bytes', () => {
    // 200 个汉字 = 600 字节，按字符计仍然合法
    expect(buildSettingsBody(base, '改'.repeat(NOTE_MAX)).ok).toBe(true)
    expect(buildSettingsBody(base, '改'.repeat(NOTE_MAX + 1))).toEqual({ ok: false, errors: { note: `原因最多 ${NOTE_MAX} 字` } })
  })
})

describe('group overrides', () => {
  const base = { pool_id: 'p1', form: formOf(desired), note: ' 先观察 ' }
  it('needs a pool; the reason is optional but capped', () => {
    expect(buildGroupBody({ ...base, pool_id: '' })).toMatchObject({ ok: false, errors: { pool_id: expect.any(String) } })
    expect(buildGroupBody({ ...base, note: '  ' })).toMatchObject({ ok: true, body: { note: '' } })
    expect(buildGroupBody({ ...base, note: '改'.repeat(NOTE_MAX + 1) })).toMatchObject({ ok: false, errors: { note: `原因最多 ${NOTE_MAX} 字` } })
  })
  it('carries all five levels and the trimmed reason', () => {
    expect(buildGroupBody(base)).toEqual({
      ok: true,
      body: { pool_id: 'p1', mode: 'enforce', level2: 'enforce', level3: 'monitor', level4: 'monitor', level5: 'monitor', note: '先观察' },
    })
  })
  it('removing an override takes an optional reason', () => {
    expect(buildGroupDelete('')).toEqual({ ok: true, body: { note: '' } })
    expect(buildGroupDelete('改'.repeat(NOTE_MAX + 1))).toMatchObject({ ok: false })
    expect(buildGroupDelete(' 撤掉 ')).toEqual({ ok: true, body: { note: '撤掉' } })
  })
  it('summarises how a pool differs from the global switch', () => {
    const g = { pool_id: 'p1', pool_name: '灰度池', mode: 'monitor' as const, level2: 'monitor' as const, level3: 'off' as const, level4: 'monitor' as const, level5: 'monitor' as const, revision: 1, note: '', updated_at: ago(0), disabled: false }
    expect(groupSummary(g, desired)).toBe('总开关 强制执行 → 仅观察；L2 降级 强制执行 → 仅观察；L3 拖延 仅观察 → 关闭')
    expect(groupSummary({ ...g, ...formOf(desired) }, desired)).toBe('与全局开关相同')
  })
})
