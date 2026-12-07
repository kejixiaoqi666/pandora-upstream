import { describe, expect, it } from 'vitest'
import { baitsText, joinResultText, localToRFC3339, parseBaits, parseUIDs } from './watch-logic'

describe('parseBaits', () => {
  it('解析真地址、诱饵与可选端口，跳过空行和注释', () => {
    const r = parseBaits('# 注释\nA.example.test  bait1.example.test\n\nb.example.test,198.51.100.7:8443')
    expect(r.error).toBeUndefined()
    expect(r.baits).toEqual([
      { real_host: 'a.example.test', bait_host: 'bait1.example.test', bait_port: 0 },
      { real_host: 'b.example.test', bait_host: '198.51.100.7', bait_port: 8443 },
    ])
    expect(baitsText(r.baits)).toBe('a.example.test bait1.example.test\nb.example.test 198.51.100.7:8443')
  })
  it('格式不对报行号', () => {
    expect(parseBaits('a.example.test').error).toBe('第 1 行要写成「真地址 诱饵地址」')
    expect(parseBaits('x y\na b:70000').error).toBe('第 2 行的端口不对')
  })
  it('IPv6 诱饵不拆端口', () => {
    expect(parseBaits('a.example.test 2001:db8::1').baits[0]).toEqual({ real_host: 'a.example.test', bait_host: '2001:db8::1', bait_port: 0 })
  })
})

describe('parseUIDs', () => {
  it('去重并接受中英文逗号与换行', () => {
    expect(parseUIDs('10001, 15001，10001\n200')).toEqual({ uids: [10001, 15001, 200] })
  })
  it('非数字报出来', () => {
    expect(parseUIDs('12 abc').error).toBe('「abc」不是订阅号')
  })
})

describe('其它', () => {
  it('时间换算', () => {
    expect(localToRFC3339('')).toBe('')
    expect(localToRFC3339('bad')).toBe('')
    expect(localToRFC3339('2026-12-01T08:00')).toMatch(/^2026-12-01T\d\d:00:00\.000Z$/)
  })
  it('入组结果文案', () => {
    expect(joinResultText({ joined: 3, moved: 1, unchanged: 0, skipped_insider: 2, not_found: [9] })).toBe('新入组 3，从别的组换过来 1，内鬼组账号跳过 2，没找到 9')
  })
})
