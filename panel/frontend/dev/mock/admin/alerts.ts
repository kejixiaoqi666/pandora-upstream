import { randomUUID } from 'node:crypto'
import type { MockContext, MockModule } from '../types.ts'
import { invalid, NOT_FOUND } from './billing-store.ts'
import { recordAdminAudit } from './security-audit.ts'
import { mockNow } from '../clock.ts'

// 告警中心（照 notify/handler/alerts.go、service/alerts.go）：GET /v1/alerts、POST /v1/alerts/ack-all、POST /v1/alerts/:id/ack。
// 确认没挂幂等（Go 路由同样不挂），重复确认照样 200、不再记审计。种子：每类来源各一条，外加一份拦截报告（带溯源），两条已确认。

interface Alert {
  id: string
  source: 'node_defense' | 'sub_defense' | 'access' | 'integrity' | 'system' | 'payment'
  severity: 'info' | 'warn' | 'critical'
  title: string
  server: string
  detail: string
  advice: string
  trace: string
  hits: number
  first_at: string
  last_at: string
  acked_at: string | null
}

const ago = (minutes: number) => new Date(mockNow() - minutes * 60_000).toISOString().replace(/\.\d+Z$/, 'Z')

function seed(): Alert[] {
  const rows: (Omit<Alert, 'id' | 'trace'> & { trace?: string })[] = [
    {
      source: 'sub_defense', severity: 'warn', title: '名单拦下了有效订阅', server: 'IP 黑名单',
      detail: '结论：疑似误拦正常用户。账号 k.***@example.com，套餐 标准版（剩 86.4 GB，到期 2026-12-20），令牌指纹 3f9a1c07be52。来源 198.51.100.23（广东 广州 电信 · 家宽 · CHINANET）。客户端 clash-verge/v2.5.8。风险 0 分。近 7 天：成功拉取 41 次、失败 3 次、2 个来源，最近成功 11-13 14:02。',
      advice: '这个账号最近从别的地方正常在用，被拦的是家宽或手机网络。核对溯源后，确认是误拦就到「安全 › 名单」删掉对应条目。',
      trace: 'account=00000000-0000-4000-8000-000000000002',
      hits: 1, first_at: ago(18), last_at: ago(18), acked_at: null,
    },
    {
      source: 'sub_defense', severity: 'warn', title: '订阅疑似泄露：同一条链接 24 小时内来自 38 个不同来源', server: '',
      detail: '令牌 3f9a1c0b77de… 在 24 小时内被 38 个不同来源拉取，超过设定的 20 个。', advice: '到「安全 › 待处理 › 溯源」按令牌查归属，确认后换发这条链接。',
      hits: 1, first_at: ago(42), last_at: ago(42), acked_at: null,
    },
    {
      source: 'node_defense', severity: 'warn', title: '断路器触发，规则包被节点拒收', server: '香港 02 · IPLC',
      detail: '这台节点累计 3 次拦下了规则包。', advice: '把策略切回仅观察，看节点日志里拒收的原因。',
      hits: 3, first_at: ago(190), last_at: ago(75), acked_at: null,
    },
    {
      source: 'sub_defense', severity: 'info', title: '有来源在猜订阅链接', server: '',
      detail: '今天已有 4 个来源在 10 分钟内试了大量不存在的链接。', advice: '多数是扫描器，已按「猜链接」规则处理；持续增多时考虑打开拦截模式。',
      hits: 2, first_at: ago(300), last_at: ago(120), acked_at: null,
    },
    {
      source: 'integrity', severity: 'critical', title: '数据巡检发现异常：账本与余额不一致', server: '',
      detail: '检查 ledger_balance 发现 1 条不一致的数据', advice: '照运维手册「数据巡检」一节处理。',
      hits: 1, first_at: ago(60 * 26), last_at: ago(60 * 26), acked_at: ago(60 * 25),
    },
    {
      source: 'access', severity: 'critical', title: '访问记录写入卡住', server: '',
      detail: '最近 10 分钟访问记录没有写进数据库，缓冲已满 80%。', advice: '看 worker 日志与数据库连接数。',
      hits: 4, first_at: ago(60 * 50), last_at: ago(60 * 49), acked_at: ago(60 * 48),
    },
  ]
  return rows.map((r) => ({ ...r, trace: r.trace ?? '', id: randomUUID() }))
}

const alerts: Alert[] = seed()
const byRecent = (a: Alert, b: Alert) => b.last_at.localeCompare(a.last_at) || b.id.localeCompare(a.id)

/** pagination.Parse 的口径：不是正整数（offset 非负）回 422，超上限截到上限 */
function page(ctx: MockContext): { limit: number; offset: number } | { fields: Record<string, string> } {
  const num = (k: string, def: number, min: number): number | null => {
    const raw = ctx.query.get(k)
    if (!raw) return def
    const v = Number(raw)
    return Number.isInteger(v) && v >= min ? v : null
  }
  const limit = num('limit', 20, 1)
  if (limit === null) return { fields: { limit: '格式不正确' } }
  const offset = num('offset', 0, 0)
  if (offset === null) return { fields: { offset: '格式不正确' } }
  return { limit: Math.min(limit, 100), offset }
}

export const alertsModule: MockModule = {
  routes: {
    'GET /v1/alerts': (ctx) => {
      const p = page(ctx)
      if ('fields' in p) return ctx.send(422, invalid(p.fields).body)
      const state = ctx.query.get('state') ?? ''
      if (state !== '' && state !== 'open' && state !== 'all') return ctx.send(422, invalid({ state: '只能是 open 或 all' }).body)
      const open = alerts.filter((a) => a.acked_at === null)
      const rows = (state === 'all' ? [...alerts] : open).sort(byRecent)
      ctx.send(200, { alerts: rows.slice(p.offset, p.offset + p.limit), total: rows.length, open: open.length })
    },
    'POST /v1/alerts/ack-all': (ctx) => {
      const now = ago(0)
      const open = alerts.filter((a) => a.acked_at === null)
      open.forEach((a) => (a.acked_at = now))
      if (open.length > 0) recordAdminAudit(ctx, { action: 'alert.acked_all', resource_type: 'admin_alert', resource_id: null })
      ctx.send(200, { acked: open.length })
    },
    'POST /v1/alerts/:id/ack': (ctx) => {
      const a = alerts.find((x) => x.id === ctx.params.id)
      if (!a) return ctx.send(NOT_FOUND.status, NOT_FOUND.body)
      if (a.acked_at === null) {
        a.acked_at = ago(0)
        recordAdminAudit(ctx, { action: 'alert.acked', resource_type: 'admin_alert', resource_id: a.id })
      }
      ctx.send(200, a)
    },
  },
}
