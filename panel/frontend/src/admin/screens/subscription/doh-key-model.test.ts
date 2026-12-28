import { describe, expect, it } from 'vitest'
import { checkDohKeyForm, hintText, lastUsedText } from './doh-key-model'

const MAX = 1_000_000

describe('checkDohKeyForm', () => {
  it('trims and sends 0 for an empty limit so the backend picks the default', () => {
    expect(checkDohKeyForm({ label: ' 示例云 ', note: ' 自用 ', limit: '' }, MAX)).toEqual({
      ok: true,
      body: { label: '示例云', note: '自用', limit_per_hour: 0 },
    })
  })

  it('accepts the limit bounds and rejects values outside 1..max with the Go message', () => {
    expect(checkDohKeyForm({ label: 'a', note: '', limit: '1' }, MAX)).toMatchObject({ ok: true })
    expect(checkDohKeyForm({ label: 'a', note: '', limit: String(MAX) }, MAX)).toMatchObject({ ok: true })
    for (const limit of ['0', String(MAX + 1), '-5', '1.5', 'abc', '1e3']) {
      expect(checkDohKeyForm({ label: 'a', note: '', limit }, MAX)).toEqual({
        ok: false,
        fields: { limit_per_hour: '每小时上限必须是 1–1000000 的整数' },
      })
    }
  })

  it('requires a label of at most 40 characters when creating, counted in characters not bytes', () => {
    const msg = '名称必填，最多 40 个字'
    expect(checkDohKeyForm({ label: '  ', note: '', limit: '' }, MAX)).toEqual({ ok: false, fields: { label: msg } })
    expect(checkDohKeyForm({ label: '字'.repeat(41), note: '', limit: '' }, MAX)).toEqual({ ok: false, fields: { label: msg } })
    expect(checkDohKeyForm({ label: '字'.repeat(40), note: '', limit: '' }, MAX)).toMatchObject({ ok: true })
  })

  it('does not check the label when editing (it cannot be changed)', () => {
    expect(checkDohKeyForm({ label: '', note: '', limit: '100' }, MAX, true)).toMatchObject({ ok: true })
  })

  it('limits the note to 200 characters and reports every field error at once', () => {
    expect(checkDohKeyForm({ label: 'a', note: '长'.repeat(201), limit: '0' }, MAX)).toEqual({
      ok: false,
      fields: { note: '备注最多 200 个字', limit_per_hour: '每小时上限必须是 1–1000000 的整数' },
    })
  })
})

describe('display helpers', () => {
  it('says never used for a null time and a relative time otherwise', () => {
    expect(lastUsedText(null)).toBe('从未使用')
    // 用本地时间构造，避免测试机时区影响
    const used = new Date(2026, 10, 11, 9, 5).toISOString()
    expect(lastUsedText(used, new Date(2026, 10, 11, 9, 8))).toBe('3 分钟前')
    expect(lastUsedText(used, new Date(2026, 10, 30, 9, 5))).toBe('2026-11-11')
  })

  it('shows the key hint as a trailing fragment', () => {
    expect(hintText('Qk3x')).toBe('…Qk3x')
  })
})
