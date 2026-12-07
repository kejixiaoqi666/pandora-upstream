// 防御的来源：网络归类与证据（ASN 表 + ip2region）、ASN 数据集与前缀名单状态、来源画像的评分与证据（12-07 从 logic.ts 拆出，只搬不改）

import { formatCount, relativeTime } from '../../../core/format'
import type { TagTone } from '../../../ui'
import type { DefenseIntel, DefenseList, NetworkKind, RiskBand, RiskEvidence, SourceClass, SourceRisk } from './schemas'

// ---------------------------------------------------------------------------
// 来源归类（ASN 表 + ip2region）
// ---------------------------------------------------------------------------
export const KIND_LABEL: Readonly<Record<NetworkKind, string>> = {
  datacenter: '机房',
  scanner: '扫描器',
  tor: 'Tor 出口',
  education: '教育网',
  mobile: '移动网络',
  isp: '运营商',
  private: '内网',
  unknown: '未识别',
}

/** 只有机房和扫描器会被策略处置，所以只有它们醒目；其余一律中性 */
export function kindTone(kind: NetworkKind): TagTone {
  if (kind === 'scanner') return 'danger'
  if (kind === 'datacenter') return 'warn'
  return 'neutral'
}

const CONFIDENCE_LABEL: Readonly<Record<string, string>> = { high: '高', medium: '中', low: '低' }

/** 「机房 · 国内」这样的标签文字；未识别不写把握 */
export function kindText(c: SourceClass): string {
  const base = KIND_LABEL[c.kind]
  if (c.kind === 'unknown' || c.kind === 'private') return base
  return c.domestic ? `${base} · 国内` : base
}

export function confidenceText(c: SourceClass): string {
  return c.confidence === '' ? '' : `把握${CONFIDENCE_LABEL[c.confidence] ?? c.confidence}`
}

/** 「AS45102 ALIBABA-CN-NET · CN」；ASN 表里没有就写「无 ASN 记录」 */
export function asnLine(c: SourceClass): string {
  if (c.asn === 0) return '无 ASN 记录'
  const name = c.as_name.split(' ')[0] ?? ''
  return [`AS${c.asn}`, name, c.country].filter((p) => p !== '').join(' · ')
}

const LIST_EVIDENCE: Readonly<Record<string, string>> = { tor_exit: 'Tor 出口名单', aws: 'AWS 公布的地址段', gcp: 'Google Cloud 公布的地址段' }

const EVIDENCE_LABEL: ReadonlyArray<readonly [string, string]> = [
  ['asn_vendor:', '云厂商 AS 名：'],
  ['asn_name:', 'AS 名含：'],
  ['asn_word:', 'AS 名含通用词：'],
]

/** 把依据短码写成人话，悬停时给运维看「为什么这么判」 */
export function evidenceText(code: string): string {
  if (code.startsWith('list:')) return '名单命中：' + (LIST_EVIDENCE[code.slice(5)] ?? code.slice(5))
  if (code.startsWith('geo:')) return `ip2region 判为${KIND_LABEL[code.slice(4) as NetworkKind] ?? code.slice(4)}`
  for (const [prefix, label] of EVIDENCE_LABEL) if (code.startsWith(prefix)) return label + code.slice(prefix.length).replace('_', ' ')
  return code
}

export function classTitle(c: SourceClass): string {
  const why = c.evidence.map(evidenceText).join('；')
  return [asnLine(c), confidenceText(c), why].filter((p) => p !== '').join(' ｜ ')
}

// ---------------------------------------------------------------------------
// ASN 数据集状态
// ---------------------------------------------------------------------------
export interface IntelNote {
  /** warn = 需要人看一眼；neutral = 一切正常，只是告知 */
  tone: 'warn' | 'neutral'
  text: string
}

/** 开关「暂停下载外部 IP 情报」开着时，数据不更新是预期的：写「已暂停」，不当成过期或失败报 */
const FETCH_PAUSED_HINT = '要更新时到「安全 › 防御 › 设置」关掉「暂停下载外部 IP 情报」'

export function intelNote(intel: DefenseIntel | null, now: Date, fetchPaused = false): IntelNote | null {
  if (intel === null) return null
  const ago = (iso: string | null) => (iso === null ? '' : relativeTime(iso, now))
  if (fetchPaused && !intel.loaded) return { tone: 'neutral', text: `外部 IP 情报下载已暂停，还没有 ASN 数据，来源暂时无法归类。${FETCH_PAUSED_HINT}。` }
  if (!intel.loaded) {
    return {
      tone: 'warn',
      text: intel.last_error ? `还没有 ASN 数据，来源暂时无法归类。最近一次拉取失败：${intel.last_error}` : '还没有 ASN 数据，来源暂时无法归类；定时任务每小时拉取一次，第一次成功后这里会显示规模。',
    }
  }
  const size = `ASN 数据 IPv4 ${formatCount(intel.rows4)} 段 · IPv6 ${formatCount(intel.rows6)} 段 · ${formatCount(intel.asns)} 个 AS`
  if (intel.fell_back) return { tone: 'warn', text: `${size}。生效的数据集读不出来，已退回上一版，请检查数据库里的 ip_intel_datasets。` }
  if (fetchPaused) return { tone: 'neutral', text: `${size} · 已暂停更新，沿用 ${ago(intel.last_success_at ?? intel.fetched_at)}前下载的数据。${FETCH_PAUSED_HINT}。` }
  if (intel.failures > 0) {
    return { tone: 'warn', text: `${size}。最近 ${intel.failures} 次更新失败，仍在使用旧数据：${intel.last_error}` }
  }
  if (intel.stale) return { tone: 'warn', text: `${size}。已超过 48 小时没有成功更新（上次成功 ${ago(intel.last_success_at)}前）。` }
  return { tone: 'neutral', text: `${size} · 上次更新 ${ago(intel.last_success_at ?? intel.fetched_at)}前` }
}

// ---------------------------------------------------------------------------
// 前缀名单状态（Tor 出口、云厂商地址段）
// ---------------------------------------------------------------------------
export const LIST_LABEL: Readonly<Record<string, string>> = { list_tor_exit: 'Tor 出口', list_aws: 'AWS 地址段', list_gcp: 'Google Cloud 地址段' }

/** 前缀名单的一行状态：有名单出问题时只写问题（警示色），一切正常时写各名单规模与最旧的一次更新。
 * 外部 IP 情报下载暂停时，缺省名单（LIST_LABEL 里那三份）不更新、没数据都不算问题，只在末尾写「已暂停」；灰名单照常判 */
export function listsNote(lists: readonly DefenseList[], now: Date, fetchPaused = false): IntelNote | null {
  if (lists.length === 0) return null
  // 一天以内是「40 分钟」，更早是日期；只有前者要补「前」
  const ago = (iso: string | null) => {
    const r = iso === null ? '' : relativeTime(iso, now)
    return /\d-\d/.test(r) ? r : `${r}前`
  }
  const isPaused = (l: DefenseList) => fetchPaused && l.name in LIST_LABEL
  const problems: string[] = []
  for (const l of lists) {
    const label = LIST_LABEL[l.name] ?? l.name
    if (isPaused(l)) {
      if (l.loaded && l.fell_back) problems.push(`${label}：生效的数据读不出来，已退回上一版`)
      continue
    }
    if (!l.loaded) problems.push(l.last_error ? `${label}：还没有数据，最近拉取失败：${l.last_error}` : `${label}：还没有数据`)
    else if (l.fell_back) problems.push(`${label}：生效的数据读不出来，已退回上一版`)
    else if (l.failures > 0) problems.push(`${label}：最近 ${l.failures} 次更新失败，仍在使用旧数据：${l.last_error}`)
    else if (l.stale) problems.push(`${label}：已超过 72 小时没有成功更新（上次成功 ${ago(l.last_success_at)}）`)
  }
  if (problems.length > 0) return { tone: 'warn', text: `名单 ${problems.join('；')}` }
  const shown = lists.filter((l) => l.loaded || !isPaused(l))
  const sizes = shown.map((l) => `${LIST_LABEL[l.name] ?? l.name} ${formatCount(l.rows4 + l.rows6)} 段`).join(' · ')
  const oldest = shown.map((l) => l.last_success_at ?? l.fetched_at ?? '').sort()[0] ?? ''
  const paused = lists.some(isPaused) ? `Tor 出口与云厂商地址段已暂停更新。${FETCH_PAUSED_HINT}` : ''
  if (sizes === '') return { tone: 'neutral', text: `名单还没有数据：${paused}` }
  return { tone: 'neutral', text: `名单 ${sizes}${oldest ? ` · 最旧一份更新于 ${ago(oldest)}` : ''}${paused ? `。${paused}` : ''}` }
}

// ---------------------------------------------------------------------------
// 来源画像（评分 + 证据）
// ---------------------------------------------------------------------------
export const BAND_LABEL: Readonly<Record<RiskBand, string>> = { low: '低', watch: '留意', elevated: '偏高', high: '高', severe: '极高' }

export function riskTone(band: RiskBand): TagTone {
  if (band === 'severe' || band === 'high') return 'danger'
  if (band === 'elevated') return 'warn'
  return 'neutral'
}

export const riskText = (r: SourceRisk): string => `${r.score} · ${BAND_LABEL[r.band]}`

/** 证据一行：「+35 同一来源碰了本机多个端口」「−60 最近 30 天在节点上认证成功过」；0 分的只是说明，不带符号 */
export function evidenceLine(e: RiskEvidence): string {
  const sign = e.points > 0 ? `+${e.points}` : e.points < 0 ? `−${-e.points}` : '0'
  return `${sign} ${e.detail}`
}

/** 加分的在前（分高的在前），降分的在后，0 分说明最后 */
export function sortedEvidence(r: SourceRisk): RiskEvidence[] {
  const rank = (e: RiskEvidence) => (e.points > 0 ? 0 : e.points < 0 ? 1 : 2)
  return [...r.evidence].sort((a, b) => rank(a) - rank(b) || Math.abs(b.points) - Math.abs(a.points) || a.code.localeCompare(b.code))
}
