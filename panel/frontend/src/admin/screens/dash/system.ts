import { formatCount } from '../../../core/format'
import type { BackupStatus, ComponentState, SystemComponent, SystemStatus } from './queries'
import type { Target } from './logic'

// 仪表盘「系统状态」卡与备份抽屉的纯函数：组件状态 → 行（圆点、说明、指标、去处）。

export interface BackupSummary {
  state: ComponentState
  meta: string
}

function ageText(hours: number): string {
  return hours < 48 ? `${hours} 小时前` : `${Math.floor(hours / 24)} 天前`
}

/** 往返延迟：0.4 ms / 3 ms */
/** 页脚的「版本 · 提交」：提交取前 7 位，完整的放进 title；两样都拿不到时不显示。 */
export function buildLabel(build: SystemStatus['build']): { text: string; title: string } | null {
  if (!build || (!build.version && !build.commit)) return null
  const commit = build.commit ? build.commit.slice(0, 7) : '提交未记录'
  return { text: `${build.version || '版本未记录'} · ${commit}`, title: build.commit ? `构建提交 ${build.commit}` : '构建提交未记录' }
}

export function formatLatency(ms: number): string {
  return ms < 1 ? `${(Math.round(ms * 10) / 10).toFixed(1)} ms` : `${Math.round(ms)} ms`
}

export function backupSummary(b: BackupStatus): BackupSummary {
  if (!b.readable) return { state: 'unknown', meta: '读不到备份目录' }
  if (!b.latest) return { state: 'warn', meta: (b.count ?? 0) > 0 ? `${b.count} 份都恢复不了（缺封条或校验）` : '还没有备份' }
  const problems = [
    b.stale ? '过期' : '',
    b.identity_configured === false ? '未配解密私钥' : '',
    b.offsite_problem ? '异地备份出了问题' : '',
    (b.missing_checksum ?? 0) > 0 ? `${b.missing_checksum} 份缺校验` : '',
    (b.missing_seal ?? 0) > 0 ? `${b.missing_seal} 份缺封条` : '',
  ].filter(Boolean)
  const age = b.latest_age_hours !== undefined ? `最近一份 ${ageText(b.latest_age_hours)}` : '最近一份时间未知'
  return problems.length ? { state: 'warn', meta: problems.join(' · ') } : { state: 'ok', meta: age }
}

export interface SystemRow {
  key: SystemComponent['key']
  name: string // 组件名，同 COMPONENT_NAMES
  tone: 'ok' | 'warn' | 'bad' | 'off' // state：ok→ok、warn→warn、down→bad、unknown→off
  attention: boolean // state !== 'ok'
  why: string // 说明
  metric: string // 指标
  action?: { kind: 'go'; target: Target } | { kind: 'backup' } // node_fabric → nodes/nodes，有离线时带 f=offline；mail、telegram → system/notify；backup → { kind: 'backup' }；其余无
}

export interface SystemView {
  shown: SystemRow[] // 缺省只列要关注的行（12-06）；正常的点「显示正常的 N 项」再列
  rows: SystemRow[] // 8 行；attention 的在前，其余在后；两组内部保持 components 的顺序，backup 行放在各自组的最后
  attention: number // attention 行数
  label: string // attention > 0 ? `${attention} 项需要关注` : '全部正常'
  tone: 'neutral' | 'warn' // attention > 0 ? 'warn' : 'neutral'
}

const COMPONENT_NAMES: Record<SystemComponent['key'], string> = {
  postgres: 'PostgreSQL 主库',
  redis: 'Redis 缓存',
  node_fabric: '节点调度',
  payment_callbacks: '支付回调队列',
  payment_channels: '支付渠道连通',
  mail: '邮件投递',
  telegram: 'Telegram',
  sse: 'SSE 推送',
  backup: '数据库备份',
  disk: '磁盘空间',
  jobs: '后台作业',
  task_queues: '任务队列',
  subscription_pull: '订阅拉取',
  tls_certs: '域名与证书',
  node_access: '节点访问留证',
  geo_db: 'IP 归属地库',
  business_activity: '业务指标',
}

const ROW_ACTIONS: Partial<Record<SystemComponent['key'], Target>> = {
  payment_channels: { module: 'payment', tab: 'providers' },
  mail: { module: 'system', tab: 'notify' },
  telegram: { module: 'system', tab: 'notify' },
}

function rowTarget(c: SystemComponent): Target | undefined {
  if (c.key === 'node_fabric') {
    const { online, total } = c.metrics
    if (typeof online === 'number' && typeof total === 'number' && online < total) {
      return { module: 'nodes', tab: 'nodes', query: { f: 'offline' } }
    }
    return { module: 'nodes', tab: 'nodes' }
  }
  return ROW_ACTIONS[c.key]
}

const num = (v: number | null | undefined) => (v == null ? '—' : formatCount(v))

// 送达耗时：一分钟内写秒，以上写分钟（四舍五入）
const secondsText = (s: number) => (s < 60 ? `${s} 秒` : `${Math.round(s / 60)} 分钟`)

function stateTone(state: ComponentState): 'ok' | 'warn' | 'bad' | 'off' {
  switch (state) {
    case 'ok':
      return 'ok'
    case 'warn':
      return 'warn'
    case 'down':
      return 'bad'
    case 'unknown':
      return 'off'
  }
}

function computeWhy(c: SystemComponent, offlineNames: readonly string[]): string {
  if (c.state === 'ok') return '正常'
  const msg = c.message?.trim()
  if (msg) return msg

  switch (c.key) {
    case 'node_fabric': {
      const { online, total, config_lagging } = c.metrics
      const parts: string[] = []
      if (typeof total === 'number' && typeof online === 'number') {
        const offline = total - online
        // 点名：待办接口的 nodes_offline 带最多 3 个离线节点名，多出来的写「等」
        if (offline > 0) parts.push(`${offline} 个节点离线${offlineNames.length > 0 ? `：${offlineNames.join('、')}${offline > offlineNames.length ? ' 等' : ''}` : ''}`)
      }
      const lagging = config_lagging ?? 0
      if (lagging > 0) parts.push(`${lagging} 个节点配置未同步`)
      if (parts.length > 0) return parts.join(' · ')
      break
    }
    case 'mail': {
      const failed = c.metrics.failed_total ?? 0
      if (failed > 0) return `${failed} 封失败`
      break
    }
    case 'telegram': {
      const failed = c.metrics.failed_total ?? 0
      if (failed > 0) return `${failed} 条失败`
      break
    }
  }

  switch (c.state) {
    case 'warn':
      return '需要关注'
    case 'down':
      return '不可用'
    case 'unknown':
      return '状态未知'
  }
}

function computeMetric(c: SystemComponent): string {
  const latency = c.latency_ms !== undefined ? formatLatency(c.latency_ms) : ''
  if (Object.keys(c.metrics).length === 0) {
    return latency || '—'
  }

  switch (c.key) {
    case 'postgres': {
      const m = c.metrics
      const conn = `${num(m.connections)}/${num(m.max_connections)} 连接`
      return latency ? `${latency} · ${conn}` : conn
    }
    case 'redis':
      return latency || '—'
    case 'node_fabric':
      return `${num(c.metrics.online)}/${num(c.metrics.total)} 在线`
    case 'payment_callbacks':
      return `${num(c.metrics.pending)} 积压`
    case 'payment_channels': {
      const { providers, failed } = c.metrics
      if (providers == null) return '—'
      if (providers === 0) return '没有在线渠道'
      return failed ? `${failed}/${providers} 连不上` : `${providers} 个都连通`
    }
    case 'business_activity': {
      const h = c.metrics.paid_last_hours
      return h == null ? '—' : h === 0 ? '1 小时内有成交' : `上一笔成交 ${h} 小时前`
    }
    case 'mail':
    case 'telegram': {
      const m = c.metrics
      const queued = `${num(m.queued)} 排队`
      if (m.oldest_wait_minutes != null && m.oldest_wait_minutes > 0) return `${queued} · 最老 ${m.oldest_wait_minutes} 分钟`
      if (m.sent_p95_seconds != null) return `${queued} · p95 ${secondsText(m.sent_p95_seconds)}`
      return queued
    }
    case 'task_queues': {
      const m = c.metrics
      if (m.workers === 0) return '没有 worker'
      const pending = `${num(m.pending)} 积压`
      const wait = m.oldest_wait_seconds ?? 0
      return wait >= 60 ? `${pending} · 最老 ${Math.floor(wait / 60)} 分钟` : pending
    }
    case 'sse':
      return `${num(c.metrics.connections)} 连接`
    case 'backup':
      return ''
    case 'disk':
      return c.metrics.used_percent == null ? '—' : `已用 ${c.metrics.used_percent}%`
    case 'jobs':
      return c.metrics.last_run_minutes == null ? '—' : `${c.metrics.last_run_minutes} 分钟前运行`
    case 'subscription_pull':
      return c.metrics.last_pull_minutes == null ? '—' : `最近一次 ${c.metrics.last_pull_minutes} 分钟前`
    case 'node_access': {
      const n = (c.metrics.stale ?? 0) + (c.metrics.lossy ?? 0)
      return n === 0 ? '全部正常' : `${n} 台需关注`
    }
    case 'geo_db':
      return c.metrics.oldest_days == null ? '—' : `最旧 ${c.metrics.oldest_days} 天`
    case 'tls_certs':
      return c.metrics.min_days_left == null ? '—' : `最短剩 ${c.metrics.min_days_left} 天`
  }
}

export function systemView(status: SystemStatus, offlineNames: readonly string[] = []): SystemView {
  const backupServer = status.components.find((c) => c.key === 'backup')
  const backupSummaryResult = backupSummary(status.backup)
  const backupState = backupServer ? backupServer.state : backupSummaryResult.state
  const backupAttention = backupState !== 'ok'

  const backupRow: SystemRow = {
    key: 'backup',
    name: COMPONENT_NAMES.backup,
    tone: stateTone(backupState),
    attention: backupAttention,
    why: backupState === 'ok' ? '正常' : backupSummaryResult.meta,
    metric: status.backup.latest_age_hours !== undefined ? ageText(status.backup.latest_age_hours) : '—',
    action: { kind: 'backup' },
  }

  const otherComponents = status.components.filter((c) => c.key !== 'backup')

  const otherRows: SystemRow[] = otherComponents.map((c) => {
    const target = rowTarget(c)
    const attention = c.state !== 'ok'
    return {
      key: c.key,
      name: COMPONENT_NAMES[c.key],
      tone: stateTone(c.state),
      attention,
      why: computeWhy(c, offlineNames),
      metric: computeMetric(c),
      action: target ? { kind: 'go', target } : undefined,
    }
  })

  const attentionOthers = otherRows.filter((r) => r.attention)
  const healthyOthers = otherRows.filter((r) => !r.attention)

  const rows: SystemRow[] = []
  if (backupAttention) {
    rows.push(...attentionOthers, backupRow, ...healthyOthers)
  } else {
    rows.push(...attentionOthers, ...healthyOthers, backupRow)
  }

  const attentionCount = rows.filter((r) => r.attention).length
  const label = attentionCount > 0 ? `${attentionCount} 项需要关注` : '全部正常'
  const tone: 'neutral' | 'warn' = attentionCount > 0 ? 'warn' : 'neutral'

  return {
    rows,
    shown: rows.filter((r) => r.attention),
    attention: attentionCount,
    label,
    tone,
  }
}
