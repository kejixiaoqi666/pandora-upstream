import { formatPercent } from '../../../core/format'
import { EmptyValue } from '../../../ui'
import { KvList, KvRow } from '../../kit'
import { formatGb, TRACK_LABEL } from './behavior-logic'
import type { V2Evidence } from './behavior-schemas'
import css from './guard.module.css'

export interface TrackScoresProps {
  leak: number
  abuse: number
  resell: number
  primary?: string
}

/** 三轨风险分（外泄 Leak / 探测 Abuse / 合用倒卖 Resell）：tabular-nums 等宽数字，加粗突出主轨 */
export function TrackScores({ leak, abuse, resell, primary = '' }: TrackScoresProps) {
  const item = (track: 'leak' | 'abuse' | 'resell', label: string, val: number) => {
    const active = primary === track && val > 0
    return (
      <span key={track} className={active ? css.trackActive : css.muted}>
        {label} {val}
      </span>
    )
  }
  return (
    <span className={css.tracks}>
      {item('leak', '外泄', leak)}
      <span className={css.muted} aria-hidden="true">·</span>
      {item('abuse', '探测', abuse)}
      <span className={css.muted} aria-hidden="true">·</span>
      {item('resell', '合用', resell)}
    </span>
  )
}

export interface V2EvidencePanelProps {
  evidence: V2Evidence | undefined
  archiveOnlyNote?: string
  scores?: TrackScoresProps
  bare?: boolean
}

/** Guard v2 完整可解释证据链：拉取清洗对比、真实用量与阻尼、清洁家宽子网与省分布、风险命中与扫描抑制 */
export function V2EvidencePanel({ evidence, archiveOnlyNote = '', scores, bare = false }: V2EvidencePanelProps) {
  const note = archiveOnlyNote.trim()
  if (!evidence && !note && !scores) {
    return (
      <div className={bare ? undefined : css.evidenceWrap}>
        <span className={css.faint}>暂无 Guard v2 证据链明细。</span>
      </div>
    )
  }

  return (
    <div className={bare ? undefined : css.evidenceWrap}>
      <KvList labelWidth={136}>
        {scores && (
          <KvRow label="三轨评分">
            <TrackScores {...scores} />
            {scores.primary && TRACK_LABEL[scores.primary] ? (
              <span className={css.muted}>（主轨：{TRACK_LABEL[scores.primary]}）</span>
            ) : null}
          </KvRow>
        )}
        {note && <KvRow label="仅留档说明">{note}</KvRow>}
        {evidence && (
          <>
            {evidence.summary && <KvRow label="证据摘要">{evidence.summary}</KvRow>}
            <KvRow label="拉取与出口清洗">
              <span className="num">
                总拉取 {evidence.total_fetches} 条（成功 {evidence.ok_fetches}
                {evidence.revoked_fetches > 0 ? `，吊销 ${evidence.revoked_fetches}` : ''}）· 剔除自有出口 {evidence.excluded_own_fetches} 条 · 剔除共用出口 {evidence.excluded_shared_fetches} 条 · 清洁直连 {evidence.clean_direct_fetches} 条
              </span>
            </KvRow>
            <KvRow label="真实用量与阻尼">
              <span className="num">
                30 天 {formatGb(evidence.usage_30d_gb)} · 7 天 {formatGb(evidence.usage_7d_gb)} · 活跃 {evidence.active_usage_days} 天 · {evidence.real_usage_damped ? '已触发真实用量阻尼' : '未触发用量阻尼'}
              </span>
            </KvRow>
            <KvRow label="清洁拉取拓扑">
              <span className="num">
                24 小时 {evidence.clean_nets_24h} 子网 / {evidence.clean_asns_24h} AS · 7 天 {evidence.clean_nets_7d} 子网
                {evidence.clean_cross_country_10m > 0 ? ` · 10 分钟跨国并发 ${evidence.clean_cross_country_10m} 次` : ''}
              </span>
            </KvRow>
            <KvRow label="家宽子网与省分布">
              <span className="num">
                清洁家宽/移动 {evidence.clean_res_mob_nets} 子网 · 省份：{evidence.domestic_provinces.length > 0 ? evidence.domestic_provinces.join('、') : <EmptyValue />}
              </span>
            </KvRow>
            <KvRow label="客户端与测活占比">
              <span className="num">
                {evidence.clean_client_families.length > 0 ? evidence.clean_client_families.join('、') : <EmptyValue />} · 连通测活比 {formatPercent(evidence.dst_check_ratio)}
              </span>
            </KvRow>
            <KvRow label="命中与共用抑制">
              <span className="num">
                内鬼精确 {evidence.insider_exact_hits} / 网段 {evidence.insider_net_hits} · 黑名单 {evidence.blacklist_hits} · 脚本 UA {evidence.script_ua_hits}
                {evidence.cloud_cluster_peers.length > 0 ? ` · 云簇关联 ${evidence.cloud_cluster_peers.length} 个` : ''} · 共用出口扫描：{evidence.scanner_suppressed_shared ? '已抑制过滤' : '无'}
              </span>
            </KvRow>
          </>
        )}
      </KvList>
    </div>
  )
}
