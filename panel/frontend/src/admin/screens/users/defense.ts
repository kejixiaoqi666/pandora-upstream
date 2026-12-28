import { EMPTY_VALUE } from '../../../core/format'
import type { TagTone } from '../../../ui'
import type { ProfileDefenseSource } from './queries'
import { NETWORK_KIND_LABEL } from '../../network-kind'
import { isPermanentUntil } from '../defense/rules'

// 用户详情「节点防御」区块的展示口径：纯函数，组件只负责摆放。
// 归类与档位的名字、颜色与节点防御模块（screens/defense）同一套说法，运维在两处看到的是同一个词；
// 归类的中文名用后台共用的 admin/network-kind.ts；档位两边读的是不同接口（这里是用户画像的 defense 块，那边是总览），各自留一份映射。

/** 只有会被策略处置的两类醒目，其余中性：用户在住宅宽带上出问题不该被画成红的 */
export function defenseKindTone(kind: string): TagTone {
  if (kind === 'scanner') return 'danger'
  if (kind === 'datacenter') return 'warn'
  return 'neutral'
}

/** 「机房 · 国内」；未识别不写国内国外 */
export function defenseKindText(kind: string, domestic: boolean): string {
  const base = NETWORK_KIND_LABEL[kind || 'unknown'] ?? kind
  if (kind === 'unknown' || kind === 'private' || kind === '') return base
  return domestic ? `${base} · 国内` : base
}

/** 「AS45102 · CN」；ASN 表里没有就写「无 ASN 记录」 */
export function defenseAsnText(s: Pick<ProfileDefenseSource, 'asn' | 'as_name' | 'country'>): string {
  if (s.asn === 0) return '无 ASN 记录'
  const name = s.as_name.split(' ')[0] ?? ''
  return [`AS${s.asn}`, s.country].filter((p) => p !== '').join(' · ') + (name ? `（${name}）` : '')
}

export function defenseBandTone(band: string): TagTone {
  if (band === 'severe' || band === 'high') return 'danger'
  if (band === 'elevated') return 'warn'
  return 'neutral'
}

/** 「72 · 高」；没有画像时写 — */
export function defenseRiskText(s: Pick<ProfileDefenseSource, 'score' | 'band'>): string {
  if (s.band === '') return EMPTY_VALUE
  return `${s.score} · ${DEFENSE_BAND_LABEL[s.band] ?? s.band}`
}

const LEVEL_LABEL: Readonly<Record<number, string>> = {
  0: '仅观察',
  1: 'L1 关注',
  2: 'L2 降级',
  3: 'L3 拖延',
  4: 'L4 临时丢弃',
  5: 'L5 长期封禁',
}

export const defenseLevelText = (level: number): string => LEVEL_LABEL[level] ?? `L${level}`

export function defenseLevelTone(level: number): TagTone {
  if (level >= 4) return 'danger'
  if (level === 3) return 'danger'
  if (level === 2) return 'warn'
  return 'neutral'
}

/** 还有多久到期：「37 分钟」「4 小时」「2 天」；已过或读不出时间写「已到期」。
 *  给「还有 …到期」这句话用，所以不带「后」，和 formatRelativeTime、formatExpiry 都不同。 */
export function defenseUntilText(at: string, now: Date): string {
  const ms = new Date(at).getTime() - now.getTime()
  if (!Number.isFinite(ms) || ms <= 0) return '已到期'
  const minutes = Math.floor(ms / 60_000)
  if (minutes < 60) return `${Math.max(1, minutes)} 分钟`
  const hours = Math.floor(minutes / 60)
  if (hours < 24) return `${hours} 小时`
  return `${Math.floor(hours / 24)} 天`
}

/** 「L4 · 还有 40 分钟到期」：运维最常问的就是什么时候解封 */
export function defenseRuleText(s: Pick<ProfileDefenseSource, 'blocked' | 'level' | 'rule_expires_at'>, now: Date): string {
  if (!s.blocked) return defenseLevelText(s.level)
  const level = `L${s.level}`
  if (s.rule_expires_at && isPermanentUntil(s.rule_expires_at)) return `${level} · 永久`
  return s.rule_expires_at ? `${level} · 还有 ${defenseUntilText(s.rule_expires_at, now)}到期` : level
}

/** 评分依据压成一行提示；降分的写「−」，与节点防御页的场景明细同口径 */
export function defenseEvidenceTitle(s: Pick<ProfileDefenseSource, 'evidence'>): string {
  if (s.evidence.length === 0) return ''
  return s.evidence
    .map((e) => {
      const sign = e.points > 0 ? `+${e.points}` : e.points < 0 ? `−${-e.points}` : '0'
      return `${sign} ${e.detail}`
    })
    .join('｜')
}

// ===========================================================================
// 防御视图（GET v1/users/{id}/profile 的 defense 块，node 侧按 IP 现算）
// 档位名与风险色统一用节点防御模块的口径，免得两处各写一套
// ===========================================================================
export const DEFENSE_BAND_LABEL: Readonly<Record<string, string>> = {
  low: '低',
  watch: '留意',
  elevated: '偏高',
  high: '高',
  severe: '极高',
  '': '无数据',
}

/** 一句话结论：给不看细节的人也说得清现在是什么状况 */
export function defenseSummary(d: { sources: readonly unknown[]; blocked: number; worst: string }): string {
  if (d.sources.length === 0) return '这些 IP 在节点上没有防御记录。'
  const band = DEFENSE_BAND_LABEL[d.worst] ?? DEFENSE_BAND_LABEL['']
  const blocked = d.blocked > 0 ? `${d.blocked} 个来源当前被封` : '没有被封的来源'
  return `最高风险 ${band} · ${blocked}`
}
