import { describe, expect, it } from 'vitest'
import {
  calmLine,
  clampWindow,
  dispositionOf,
  inboundName,
  remainText,
  scenarioHint,
  scenarioLabel,
  severityTone,
  sourceReason,
  verdictLabel,
  windowOptions,
  ATTENTION_PATH,
  barSpanHours,
  hourBars,
  levelLabel,
} from './overview'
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
    expect(severityTone('info')).toBe('neutral')
    expect(severityTone('ok')).toBe('neutral')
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
    expect(dispositionOf({ rule: { level: 4, expires_at: later(40 * 60_000), permanent: false }, max_level: 2, observe_only: false }, NOW)).toMatchObject({ label: 'L4 临时封禁 · 剩 40 分钟', tone: 'danger' })
    expect(dispositionOf({ rule: { level: 5, expires_at: later(10 * 86400_000), permanent: false }, max_level: 0, observe_only: true }, NOW).label).toBe('L5 长期封禁 · 剩 10 天')
    expect(dispositionOf({ rule: { level: 5, expires_at: '9999-12-31T00:00:00Z', permanent: true }, max_level: 5, observe_only: false }, NOW).label).toBe('L5 长期封禁 · 永久')
    expect(dispositionOf({ rule: null, max_level: 3, observe_only: false }, NOW)).toMatchObject({ label: 'L3 拖延', tone: 'danger' })
    expect(dispositionOf({ rule: null, max_level: 1, observe_only: true }, NOW)).toMatchObject({ label: 'L1 关注 · 仅观察', tone: 'neutral' })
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
})

describe('hourBars', () => {
  const END = '2026-10-30T12:20:00Z' // 当前整点 12:00，最后一根含它
  const h = (iso: string, events: number) => ({ hour: iso, events, sources: 1 })

  it('fills quiet hours with zero so the axis is even, ending at the current hour', () => {
    const bars = hourBars([h('2026-10-30T12:00:00Z', 200), h('2026-10-30T10:00:00Z', 100), h('2026-10-30T09:00:00Z', 1)], 24, END)
    expect(bars).toHaveLength(24)
    expect(bars[23]).toMatchObject({ start: '2026-10-30T12:00:00.000Z', span: 1, events: 200, pct: 100 })
    expect(bars[22]!.events).toBe(0)
    expect(bars[21]).toMatchObject({ events: 100, pct: 50 })
    expect(bars[20]).toMatchObject({ events: 1, pct: 4 })
    expect(bars[0]!.start).toBe('2026-10-29T13:00:00.000Z')
  })
  it('ignores rows outside the window and handles an empty window', () => {
    const bars = hourBars([h('2026-10-28T00:00:00Z', 999), h('2026-10-30T13:00:00Z', 999)], 24, END)
    expect(bars.every((b) => b.events === 0 && b.pct === 0)).toBe(true)
    expect(hourBars([], 24, END)).toHaveLength(24)
  })
  it('groups hours into wider bars for long windows', () => {
    expect(barSpanHours(24)).toBe(1)
    expect(barSpanHours(72)).toBe(1)
    expect(barSpanHours(168)).toBe(6)
    expect(barSpanHours(720)).toBe(24)
    const week = hourBars([h('2026-10-30T12:00:00Z', 5), h('2026-10-30T07:00:00Z', 7)], 168, END)
    expect(week).toHaveLength(28)
    // 最后一根是 07:00–12:00（含 12:00 这个小时），两行都落在里面
    expect(week[27]).toMatchObject({ span: 6, events: 12 })
    const month = hourBars([h('2026-10-30T12:00:00Z', 5), h('2026-10-29T13:00:00Z', 7)], 720, END)
    expect(month).toHaveLength(30)
    expect(month[29]!.events).toBe(12)
  })
})

describe('labels', () => {
  it('falls back to the raw name for scenarios the panel does not know yet', () => {
    expect(scenarioLabel('reality_reject')).toBe('Reality 校验失败')
    expect(scenarioLabel('syn_scan')).toBe('端口扫描（内核）')
    expect(scenarioLabel('scanner_fp')).toBe('扫描工具指纹')
    expect(scenarioLabel('scenario_42')).toBe('scenario_42')
    expect(levelLabel(2)).toBe('L2 降级')
    expect(levelLabel(7)).toBe('L7')
  })
})
