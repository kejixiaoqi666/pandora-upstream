import { describe, expect, it } from 'vitest'
import { calmLine, clampWindow, dispositionOf, inboundName, remainText, scenarioHint, scenarioLabel, severityTone, sourceReason, verdictLabel, windowOptions, ATTENTION_PATH } from './logic'
import type { DefenseAttention, SourceRisk } from './schemas'

const NOW = new Date('2026-11-09T12:00:00Z')
const later = (ms: number) => new Date(NOW.getTime() + ms).toISOString()

const attention = (over: Partial<DefenseAttention> = {}): DefenseAttention => ({
  items: [],
  verdicts: [],
  pending_l5: 0,
  auto_rules_24h: 0,
  active_rules: 0,
  high_risk_open: 0,
  ...over,
})

describe('总览结论层', () => {
  it('maps severities to tag tones, bad being the only danger', () => {
    expect(severityTone('bad')).toBe('danger')
    expect(severityTone('warn')).toBe('warn')
    expect(severityTone('info')).toBe('info')
    expect(severityTone('ok')).toBe('ok')
  })

  it('names every server verdict code the Go side emits, and admits unknown ones', () => {
    for (const code of ['ok', 'offline', 'tripped', 'breaker', 'rules_rejected', 'fw_helper_error', 'fw_no_helper', 'fw_truncated', 'settings_pending', 'settings_unknown']) {
      expect(verdictLabel(code)).not.toBe('未知')
    }
    expect(verdictLabel('from_the_future')).toBe('未知')
  })

  it('links attention targets into the node defense pages', () => {
    expect(ATTENTION_PATH).toEqual({ overview: '/security/nodeguard/overview', rules: '/security/nodeguard/rules', settings: '/security/nodeguard/settings' })
  })

  it('says the rules are running when nothing needs attention', () => {
    expect(calmLine(attention({ active_rules: 3 }))).toBe('没有要处理的事。此刻 3 条规则在生效。')
    expect(calmLine(attention({ active_rules: 3, auto_rules_24h: 2 }))).toBe('没有要处理的事。此刻 3 条规则在生效，24 小时内自动建了 2 条。')
  })
})

describe('来源一句话原因与处置', () => {
  const risk = (evidence: SourceRisk['evidence']): SourceRisk => ({ score: 50, band: 'elevated', evidence })

  it('takes the two biggest additions, never the reductions', () => {
    const r = risk([
      { code: 'down', points: -60, detail: '认证成功过' },
      { code: 'small', points: 5, detail: '小' },
      { code: 'big', points: 35, detail: '多端口' },
      { code: 'mid', points: 20, detail: '多台服务器' },
    ])
    expect(sourceReason(r)).toBe('多端口；多台服务器')
    expect(sourceReason({ ...r, score: 0, band: 'low' })).toBe('多端口；多台服务器；但认证成功过')
    expect(sourceReason(risk([{ code: 'down', points: -60, detail: '认证成功过' }]))).toBe('没有加分的依据')
    expect(sourceReason(null)).toBe('读不到画像数据')
  })

  it('writes remaining time in the coarsest sensible unit', () => {
    expect(remainText(later(30_000), NOW)).toBe('即将解除')
    expect(remainText(later(-5_000), NOW)).toBe('即将解除')
    expect(remainText(later(12 * 60_000), NOW)).toBe('12 分钟')
    expect(remainText(later(3 * 3600_000 + 59 * 60_000), NOW)).toBe('3 小时')
    expect(remainText(later(47 * 3600_000), NOW)).toBe('47 小时')
    expect(remainText(later(3 * 86400_000 + 3600_000), NOW)).toBe('3 天')
  })

  it('prefers a live rule over the node level, and marks observe-only levels', () => {
    expect(dispositionOf({ rule: { level: 4, expires_at: later(40 * 60_000) }, max_level: 2, observe_only: false }, NOW)).toMatchObject({ label: 'L4 临时封禁 · 剩 40 分钟', tone: 'danger' })
    expect(dispositionOf({ rule: { level: 5, expires_at: later(10 * 86400_000) }, max_level: 0, observe_only: true }, NOW).label).toBe('L5 长期封禁 · 剩 10 天')
    expect(dispositionOf({ rule: null, max_level: 3, observe_only: false }, NOW)).toMatchObject({ label: 'L3 拖延', tone: 'danger' })
    expect(dispositionOf({ rule: null, max_level: 1, observe_only: true }, NOW)).toMatchObject({ label: 'L1 关注 · 仅观察', tone: 'info' })
    expect(dispositionOf({ rule: null, max_level: 0, observe_only: true }, NOW)).toMatchObject({ label: '未处置', tone: 'neutral' })
  })

  it('names deleted nodes by a short id instead of a blank cell', () => {
    expect(inboundName({ inbound: 'abc', node_name: '香港 01' })).toBe('香港 01')
    expect(inboundName({ inbound: '6f1c2a9e-0d3b-4c7e', node_name: '' })).toBe('已删除的节点 6f1c2a9e')
  })

  it('explains every scenario the page labels', () => {
    for (const name of ['reality_reject', 'tls_garbage', 'handshake_reset', 'slow_handshake', 'protocol_garbage', 'auth_fail', 'replay_hit', 'fallback_abuse', 'multi_port', 'handshake_throttled', 'syn_scan', 'scanner_fp']) {
      expect(scenarioLabel(name)).not.toBe(name)
      expect(scenarioHint(name)).not.toContain('不认识')
    }
    expect(scenarioHint('new_thing')).toContain('不认识')
  })
})

describe('统计窗口跟着小时统计的保留期', () => {
  it('只给不超过保留期的几档', () => {
    // 缺省留 30 天：没有 90 天那档
    expect(windowOptions(720).map((o) => o.label)).toEqual(['24 小时', '3 天', '7 天', '30 天'])
    // 留 31 天：多一天也给不了 90 天
    expect(windowOptions(744).map((o) => o.value)).toEqual(['24', '72', '168', '720'])
    // 留满 90 天：90 天那档回来
    expect(windowOptions(2160).at(-1)).toEqual({ value: '2160', label: '90 天' })
  })

  it('已选的一档被调短时落到不超过上限的最长一档，没超就不动', () => {
    expect(clampWindow(2160, 720)).toBe(720)
    expect(clampWindow(2160, 1000)).toBe(720)
    expect(clampWindow(168, 720)).toBe(168)
    expect(clampWindow(2160, 2160)).toBe(2160)
  })

  it('落到的一档总在能选的几档里（页面拿它同时查询和显示）', () => {
    // 保留期从 90 天调到 45 天：原来选的 90 天落到 30 天，不是后端夹出来的 45 天（没有这一档）
    expect(clampWindow(2160, 1080)).toBe(720)
    for (const cap of [720, 744, 1080, 2159, 2160, 8760]) {
      const values = windowOptions(cap).map((o) => Number(o.value))
      for (const picked of [24, 72, 168, 720, 2160]) {
        expect(values).toContain(clampWindow(picked, cap))
      }
    }
  })
})
