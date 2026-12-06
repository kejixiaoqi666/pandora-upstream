import type { Tone } from './logic'
import { HELD_LABEL, type CertBadge, type RunState } from './runtime'
import type { NodeRow } from './schemas'
import { trafficPercent } from './xb'

/**
 * 节点列表的「诊断」一列：把散在状态、运行、证书、下发、流量里的信号合成一句话加一个下一步。
 * 一次只说最要紧的一件；健康的节点返回 null（列里留空，有问题的才显眼）。
 * 原因文字来自后端的 delivery_note 与 runState / certBadge，这里只排优先级、挑下一步去哪。
 */
export interface Diagnosis {
  tone: Extract<Tone, 'danger' | 'warn' | 'info'>
  text: string
  /** 悬停给的完整说明 */
  detail: string
  /** 下一步：去哪个页面处理；没有明确去处就是 null */
  action: DiagnosisAction | null
}

export interface DiagnosisAction {
  label: string
  path: string
  query?: Record<string, string>
}

export type DiagnoseInput = Pick<
  NodeRow,
  'id' | 'serving_status' | 'stale' | 'server_id' | 'pools' | 'delivered_to_users' | 'delivery_note' | 'traffic' | 'cpu_percent'
>

/** 流量用到这个比例开始提醒 */
export const TRAFFIC_WARN_PERCENT = 90
/** CPU 高于这个比例提醒（与列表负载条的红色阈值同一个数） */
export const CPU_WARN_PERCENT = 85

/** delivery_note 是一整段话（理由，后面跟处理办法）；列里只放第一句 */
export function noteHead(note: string): string {
  const cut = note.search(/[，：]| —— /)
  return (cut > 0 ? note.slice(0, cut) : note).trim()
}

export function diagnose(n: DiagnoseInput, run: RunState | null, cert: CertBadge | null): Diagnosis | null {
  // 隐藏（草稿或已停用）与退役不诊断：隐藏的节点本来就不下发，横幅单独说
  if (n.serving_status !== 'active') return null
  const node = (tab: string): DiagnosisAction['path'] => `/nodes/nodes/${n.id}/${tab}`
  const toSettings = (label: string): DiagnosisAction => ({ label, path: node('settings') })
  const toServer = (label: string): DiagnosisAction | null =>
    n.server_id ? { label, path: `/servers/${n.server_id}` } : null

  if (!n.server_id) {
    return {
      tone: 'warn',
      text: '未绑定服务器',
      detail: n.delivery_note,
      action: { label: '去绑定', path: node('ops'), query: { bind: '1' } },
    }
  }
  if (n.stale) {
    return {
      tone: 'danger',
      text: '心跳超时',
      detail: '节点端和面板失联了：先查这台服务器是否开机、节点端服务是否在跑。同套餐还有在线节点时，订阅里会先不给它。',
      action: toServer('看服务器'),
    }
  }
  if (run && run.tone === 'danger') return { tone: 'danger', text: run.label, detail: run.detail || run.label, action: toServer('看服务器') }
  if (n.traffic.exceeded_at !== null) {
    return { tone: 'danger', text: '本周期流量已达上限', detail: n.delivery_note, action: toSettings('调上限') }
  }
  if (n.pools.length === 0) return { tone: 'warn', text: '未划入权限组', detail: n.delivery_note, action: toSettings('去划入') }
  if (cert && (cert.tone === 'danger' || cert.tone === 'warn')) {
    return { tone: cert.tone, text: cert.label, detail: cert.detail || cert.label, action: toServer('看服务器') }
  }
  if (run && run.tone === 'warn') {
    return { tone: 'warn', text: run.label, detail: run.detail || run.label, action: run.label === HELD_LABEL ? null : toServer('看服务器') }
  }
  if (!n.delivered_to_users) {
    return { tone: 'warn', text: noteHead(n.delivery_note) || '不下发', detail: n.delivery_note, action: toServer('看服务器') }
  }
  if (run && run.tone === 'info') return { tone: 'info', text: run.label, detail: run.detail || run.label, action: null }
  const percent = trafficPercent(n.traffic)
  if (percent !== null && percent >= TRAFFIC_WARN_PERCENT) {
    return { tone: 'warn', text: `流量已用 ${percent}%`, detail: '到上限会停止下发，到重置日自动恢复', action: toSettings('调上限') }
  }
  if (n.cpu_percent !== null && n.cpu_percent > CPU_WARN_PERCENT) {
    return { tone: 'warn', text: 'CPU 偏高', detail: `CPU ${Math.round(n.cpu_percent)}%：用户多时会变慢，考虑加机器或把用户分流到别的节点`, action: null }
  }
  return null
}

/**
 * 列表「状态」一格：状态与诊断合成一句（12-06 起不再分两列，「离线」旁再写「心跳超时」是同一件事说两遍）。
 * 隐藏的节点回 null：行内开关已经说了「没显示」，这一格留空；下线的写「已下线」；
 * 在役的有问题就说问题（离线照旧叫「离线」，与筛选同名），没问题写「在线」
 */
export interface LineStatus {
  tone: Extract<Tone, 'ok' | 'danger' | 'warn' | 'info' | 'neutral'>
  text: string
  detail: string
  action: DiagnosisAction | null
}

export function lineStatus(n: DiagnoseInput, run: RunState | null, cert: CertBadge | null): LineStatus | null {
  if (n.serving_status === 'retired') return { tone: 'neutral', text: '已下线', detail: '', action: null }
  if (n.serving_status !== 'active') {
    // 没绑服务器的隐藏节点开关是灰的：原因与去处直接写出来，不要让人悬停去猜
    if (!n.server_id) return { tone: 'neutral', text: '未绑定服务器', detail: '先绑定服务器，才能显示给用户', action: { label: '去绑定', path: `/nodes/nodes/${n.id}/ops`, query: { bind: '1' } } }
    return null
  }
  const d = diagnose(n, run, cert)
  if (!d) return { tone: 'ok', text: '在线', detail: '', action: null }
  return { tone: d.tone, text: n.stale ? '离线' : d.text, detail: d.detail || d.text, action: d.action }
}

/**
 * 节点详情页顶部的状态横幅：用大白话说「现在怎么样、该做什么」。
 * 有问题就是诊断的那一条（说明取完整句子），没问题按状态说一句，管理员不用先读右栏一堆字段。
 */
export interface Banner {
  tone: 'ok' | 'warn' | 'danger' | 'info' | 'neutral'
  title: string
  body: string
  action: DiagnosisAction | null
}

export type BannerInput = DiagnoseInput & Pick<NodeRow, 'online_users' | 'pools'>

export function bannerOf(n: BannerInput, run: RunState | null, cert: CertBadge | null): Banner {
  if (n.serving_status === 'retired') {
    return { tone: 'neutral', title: '已下线', body: '所在服务器已删除，节点不再下发；历史流量与审计保留，可以直接删除。', action: null }
  }
  if (n.serving_status === 'draft' || n.serving_status === 'disabled') {
    return n.server_id
      ? { tone: 'neutral', title: '已隐藏', body: '不会下发给用户。要显示，点右上角「显示节点」或打开列表里的开关。', action: null }
      : {
          tone: 'neutral',
          title: '已隐藏，还没绑服务器',
          body: '先绑定服务器，再点右上角「显示节点」。',
          action: { label: '去绑定', path: `/nodes/nodes/${n.id}/ops`, query: { bind: '1' } },
        }
  }
  const d = diagnose(n, run, cert)
  if (d) {
    return {
      tone: d.tone,
      title: d.text,
      body: d.detail && d.detail !== d.text ? d.detail : '',
      action: d.action,
    }
  }
  const who = n.online_users > 0 ? `${n.online_users} 人在线` : '暂时没有人在线'
  return { tone: 'ok', title: '正常服务中', body: `${who}${n.pools.length > 0 ? ` · 权限组「${n.pools.map((p) => p.name).join('、')}」` : ''}`, action: null }
}
