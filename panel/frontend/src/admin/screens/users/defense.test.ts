import { describe, expect, it } from 'vitest'
import type { ProfileDefenseSource } from './queries'
import {
  defenseAsnText,
  defenseBandTone,
  defenseEvidenceTitle,
  defenseKindText,
  defenseKindTone,
  defenseLevelText,
  defenseLevelTone,
  defenseRiskText,
  defenseRuleText,
  defenseUntilText,
} from './defense'
import { defenseSummary, DEFENSE_BAND_LABEL } from './defense'

const NOW = new Date('2026-11-01T12:00:00Z')
const inMinutes = (n: number) => new Date(NOW.getTime() + n * 60_000).toISOString()

const src = (over: Partial<ProfileDefenseSource> = {}): ProfileDefenseSource => ({
  source: '203.0.113.45',
  kind: 'datacenter',
  domestic: false,
  asn: 14061,
  as_name: 'DIGITALOCEAN-ASN',
  country: 'US',
  confidence: 'high',
  score: 72,
  band: 'high',
  evidence: [],
  blocked: false,
  level: 0,
  rule_expires_at: null,
  events: 0,
  last_seen: null,
  ...over,
})

describe('网络归类', () => {
  it('只把机房与扫描器画得醒目，住宅宽带保持中性', () => {
    expect(defenseKindTone('scanner')).toBe('danger')
    expect(defenseKindTone('datacenter')).toBe('warn')
    for (const k of ['isp', 'mobile', 'education', 'tor', 'private', 'unknown', '']) expect(defenseKindTone(k)).toBe('neutral')
  })

  it('国内只在有归属时才缀上；未识别与内网不写国内外', () => {
    expect(defenseKindText('datacenter', true)).toBe('机房 · 国内')
    expect(defenseKindText('isp', false)).toBe('住宅宽带')
    expect(defenseKindText('unknown', true)).toBe('未识别')
    expect(defenseKindText('private', false)).toBe('内网')
    expect(defenseKindText('tor', true)).toBe('Tor 出口 · 国内')
  })

  it('ASN 一行：没有 ASN 记录时明确说没有，不写 AS0', () => {
    expect(defenseAsnText({ asn: 14061, as_name: 'DIGITALOCEAN-ASN', country: 'US' })).toBe('AS14061 · US（DIGITALOCEAN-ASN）')
    expect(defenseAsnText({ asn: 4134, as_name: '', country: 'CN' })).toBe('AS4134 · CN')
    expect(defenseAsnText({ asn: 0, as_name: '', country: '' })).toBe('无 ASN 记录')
  })
})

describe('画像档位', () => {
  it('高与极高用危险色，偏高用警示，其余中性', () => {
    expect(defenseBandTone('severe')).toBe('danger')
    expect(defenseBandTone('high')).toBe('danger')
    expect(defenseBandTone('elevated')).toBe('warn')
    expect(defenseBandTone('watch')).toBe('neutral')
    expect(defenseBandTone('low')).toBe('neutral')
    expect(defenseBandTone('')).toBe('neutral')
  })

  it('「分数 · 档」；没有画像写 —，不写 0 分', () => {
    expect(defenseRiskText({ score: 72, band: 'high' })).toBe('72 · 高')
    expect(defenseRiskText({ score: 0, band: '' })).toBe('—')
    expect(defenseRiskText({ score: 0, band: 'low' })).toBe('0 · 低')
  })

  it('档位名与节点防御页一致', () => {
    expect(DEFENSE_BAND_LABEL).toMatchObject({ low: '低', watch: '留意', elevated: '偏高', high: '高', severe: '极高', '': '无数据' })
  })

  it('证据压成一行，降分的带负号', () => {
    expect(defenseEvidenceTitle({ evidence: [] })).toBe('')
    expect(
      defenseEvidenceTitle({
        evidence: [
          { code: 'multi_port', points: 35, detail: '同一来源碰了本机多个端口' },
          { code: 'node_authenticated', points: -60, detail: '最近 30 天在节点上认证成功过' },
          { code: 'panel_shared', points: 0, detail: '共享出口' },
        ],
      }),
    ).toBe('+35 同一来源碰了本机多个端口｜−60 最近 30 天在节点上认证成功过｜0 共享出口')
  })
})

describe('处置级别', () => {
  it('级别名与节点防御页一致', () => {
    expect(defenseLevelText(0)).toBe('仅观察')
    expect(defenseLevelText(2)).toBe('L2 降级')
    expect(defenseLevelText(4)).toBe('L4 临时丢弃')
    expect(defenseLevelText(5)).toBe('L5 长期封禁')
  })

  it('L4 起是丢弃（危险色），L2 警示，L1 信息，0 中性', () => {
    expect(defenseLevelTone(5)).toBe('danger')
    expect(defenseLevelTone(4)).toBe('danger')
    expect(defenseLevelTone(3)).toBe('danger')
    expect(defenseLevelTone(2)).toBe('warn')
    expect(defenseLevelTone(1)).toBe('neutral')
    expect(defenseLevelTone(0)).toBe('neutral')
  })

  it('被封时写级别与「还有多久到期」，没封时只写级别', () => {
    expect(defenseRuleText(src({ blocked: true, level: 4, rule_expires_at: inMinutes(37) }), NOW)).toBe('L4 · 还有 37 分钟到期')
    expect(defenseRuleText(src({ blocked: true, level: 5, rule_expires_at: inMinutes(3 * 24 * 60) }), NOW)).toBe('L5 · 还有 3 天到期')
    expect(defenseRuleText(src({ blocked: true, level: 5, rule_expires_at: '9999-12-31T00:00:00Z' }), NOW)).toBe('L5 · 永久')
    expect(defenseRuleText(src({ blocked: true, level: 4, rule_expires_at: null }), NOW)).toBe('L4')
    expect(defenseRuleText(src({ blocked: false, level: 2 }), NOW)).toBe('L2 降级')
  })

  it('到期时间往前算，已过或读不出时写「已到期」', () => {
    expect(defenseUntilText(inMinutes(30), NOW)).toBe('30 分钟')
    expect(defenseUntilText(inMinutes(59), NOW)).toBe('59 分钟')
    expect(defenseUntilText(inMinutes(60), NOW)).toBe('1 小时')
    expect(defenseUntilText(inMinutes(26 * 60), NOW)).toBe('1 天')
    expect(defenseUntilText(inMinutes(-1), NOW)).toBe('已到期')
    expect(defenseUntilText('不是时间', NOW)).toBe('已到期')
    // 不到一分钟也算一分钟：「还有 0 分钟到期」读着像已经解了
    expect(defenseUntilText(inMinutes(0.4), NOW)).toBe('1 分钟')
  })
})

describe('防守区块的一句话结论', () => {
  it('没有任何来源时说清是没记录，而不是「0 个被封」', () => {
    expect(defenseSummary({ sources: [], blocked: 0, worst: '' })).toBe('这些 IP 在节点上没有防御记录。')
  })

  it('有来源时给最高风险档与被封数', () => {
    expect(defenseSummary({ sources: [1, 2], blocked: 1, worst: 'high' })).toBe('最高风险 高 · 1 个来源当前被封')
    expect(defenseSummary({ sources: [1], blocked: 0, worst: 'low' })).toBe('最高风险 低 · 没有被封的来源')
  })
})
