import type { MockContext, MockModule, MockResult } from '../types.ts'
import { traceRoutes } from './security-trace.ts'
import { uaFamily } from '../../../src/admin/screens/security/ua-family.ts'
import { userStore } from './users.ts'
import { mockNow, mockDate } from '../clock.ts'
import { accessExport, accessList, fetches, overseasReport, ringsReport, tick } from './security-access.ts'
import {
  BROWSER,
  atoi,
  audit,
  auditFilter,
  auditJson,
  auditMatch,
  csvCell,
  csvSafe,
  exportRange,
  labelOf,
  record,
} from './security-audit.ts'
import { NORMAL_TTL, clusterBy, clusterJson, computeClusters, disableAccounts, reviews } from './security-clusters.ts'
import { ADMIN_IP, NOT_FOUND, UUID, decode, err, geoOf, invalid, reply, runes } from './security-shared.ts'

// ---------------------------------------------------------------------------
// 降级开关（feature_switches：code 与 settings/service SeedSwitches 一致）
// ---------------------------------------------------------------------------
interface Switch {
  code: string
  enabled: boolean
  reason: string | null
}

// 收账号名单的发布开关（与 settings/service/switch_accounts.go 的 accountScopedSwitches 一致）：全站暂停时只对名单里 active 的账号开
const ACCOUNT_SCOPED = new Set(['release.billing.node_shop', 'release.billing.traffic_boost', 'release.billing.onchain', 'release.reseller.gift_cards'])
const SWITCH_ACCOUNTS_MAX = 50
const NOT_SCOPED = err(409, 'conflict', '这个开关只能全站开或关，不能按账号开放')
/** 名单按开关存用户 id（加入先后）；种子：独立节点给一个正常账号和一个已停用的账号先开 */
const switchAccounts = new Map<string, string[]>([
  ['release.billing.node_shop', [userStore.find((u) => u.status === 'active')?.id, userStore.find((u) => u.status === 'suspended')?.id].filter((x): x is string => !!x)],
])

/** GET v1/switches 的一项（handler switchItem）：邮箱与 active 读时从用户表现查，同 Go 经 identity 现查 */
function switchJson(s: Switch) {
  const scoped = ACCOUNT_SCOPED.has(s.code)
  const ids = scoped ? (switchAccounts.get(s.code) ?? []) : []
  const accounts = ids.map((id) => {
    const u = userStore.find((x) => x.id === id)
    return { user_id: id, email: u?.email ?? '', active: u?.status === 'active' }
  })
  return { ...s, account_scoped: scoped, accounts }
}

/** POST v1/switches/:code/accounts：与 settings/service AddSwitchAccount 同规则同文案 */
async function addSwitchAccount(ctx: MockContext): Promise<MockResult> {
  const d = await decode(ctx, { email: 'string' })
  if (!d.ok) return d.result
  // Go 先判收不收名单（不认识的码也是 409），再锁开关行
  if (!ACCOUNT_SCOPED.has(ctx.params.code ?? '')) return NOT_SCOPED
  const s = switches.find((x) => x.code === ctx.params.code)
  if (!s) return NOT_FOUND
  const email = typeof d.body.email === 'string' ? d.body.email.trim() : ''
  if (!email) return invalid({ email: '必填' })
  const u = userStore.find((x) => x.email.toLowerCase() === email.toLowerCase())
  if (!u) return invalid({ email: '没有这个邮箱的账号' })
  if (u.status !== 'active') return invalid({ email: '这个账号已停用或注销，不能加入' })
  const ids = switchAccounts.get(s.code) ?? []
  if (!ids.includes(u.id)) {
    if (ids.length >= SWITCH_ACCOUNTS_MAX) return invalid({ email: `每个开关最多 ${SWITCH_ACCOUNTS_MAX} 个账号` })
    switchAccounts.set(s.code, [...ids, u.id])
    record({ actor_kind: 'admin', actor_id: ctx.user.userId, actor_email: ctx.user.email, action: 'feature_switch.account_added', resource_type: 'feature_switch', resource_id: null, resource_label: null, api_domain: 'admin', outcome: 'success', reason: null, auth_context: 'session', source_ip: ADMIN_IP, user_agent: BROWSER, data: { code: s.code, user_id: u.id, email: u.email } })
    switchListeners.forEach((fn) => fn({ code: s.code, enabled: s.enabled }))
  }
  return { status: 200, body: switchJson(s) }
}

/** DELETE v1/switches/:code/accounts/:user_id：按 user_id 移出，不在名单里什么都不做 */
function removeSwitchAccount(ctx: MockContext): MockResult {
  if (!ACCOUNT_SCOPED.has(ctx.params.code ?? '')) return NOT_SCOPED
  const s = switches.find((x) => x.code === ctx.params.code)
  const id = ctx.params.user_id ?? ''
  if (!s || !UUID.test(id)) return NOT_FOUND
  const ids = switchAccounts.get(s.code) ?? []
  if (ids.includes(id)) {
    switchAccounts.set(s.code, ids.filter((x) => x !== id))
    const email = userStore.find((x) => x.id === id)?.email ?? ''
    record({ actor_kind: 'admin', actor_id: ctx.user.userId, actor_email: ctx.user.email, action: 'feature_switch.account_removed', resource_type: 'feature_switch', resource_id: null, resource_label: null, api_domain: 'admin', outcome: 'success', reason: null, auth_context: 'session', source_ip: ADMIN_IP, user_agent: BROWSER, data: { code: s.code, user_id: id, email } })
    switchListeners.forEach((fn) => fn({ code: s.code, enabled: s.enabled }))
  }
  return { status: 200, body: switchJson(s) }
}

const switches: Switch[] = [
  { code: 'auth.registration', enabled: true, reason: null },
  // 00250：种成关（原因与迁移同文）
  { code: 'behavior.tracking', enabled: false, reason: '缺省关闭：要记录用户的站内行为时在后台打开' },
  { code: 'billing.checkout', enabled: true, reason: null },
  { code: 'marketing.giftcard.redeem', enabled: true, reason: null },
  // 00171：种成关（原因与迁移同文）
  { code: 'notify.defense_telegram', enabled: false, reason: '缺省关闭，管理员确认后在后台打开' },
  { code: 'notify.email', enabled: true, reason: null },
  // 00259：种成关（原因与迁移同文）
  { code: 'release.admin.mcp', enabled: false, reason: '上线验收后打开' },
  { code: 'release.billing.node_shop', enabled: false, reason: '还没用过，要卖时在后台打开' },
  { code: 'release.billing.onchain', enabled: false, reason: '还没用过，要卖时在后台打开' },
  { code: 'release.billing.traffic_boost', enabled: false, reason: '还没用过，要卖时在后台打开' },
  { code: 'release.reseller.gift_cards', enabled: false, reason: '上线验收后打开' },
  { code: 'release.security.insider_group', enabled: false, reason: '上线验收后打开' },
  { code: 'release.security.watch_groups', enabled: false, reason: '上线验收后打开' },
  { code: 'release.subscription.legacy_link', enabled: false, reason: '从 Xboard 迁入的站点才需要，按需打开' },
  { code: 'admin.writes', enabled: true, reason: null },
  // 00209：新装种成暂停（原因与迁移同文）
  { code: 'security.access_evidence', enabled: false, reason: '缺省关闭：要留证时在后台打开' },
  { code: 'security.device_probe', enabled: false, reason: '缺省关闭：要收设备特征时在后台打开' },
  { code: 'security.ip_intel_fetch', enabled: false, reason: '缺省关闭：要下载外部 IP 情报时在后台打开' },
  // 00206：种成开启（有规则用到域名分类时才下载）
  { code: 'node.geosite_fetch', enabled: true, reason: null },
]

/** admin.writes 缺行视为开启（R58）；外壳 mock-api.ts 的只读门按它把非豁免写请求回 503 */
export const adminMcpEnabled = () => switches.find((s) => s.code === 'release.admin.mcp')?.enabled ?? true
export const adminWritesEnabled = () => switches.find((s) => s.code === 'admin.writes')?.enabled ?? true

/** 防御总览的 ip_intel_fetch_paused 读它：降级开关「下载外部 IP 情报」关着（enabled=false）时为真 */
export const ipIntelFetchPaused = () => !(switches.find((s) => s.code === 'security.ip_intel_fetch')?.enabled ?? true)

/** 仪表盘网站排行读它：访问留证开没开 */
export const accessEvidenceEnabled = () => switches.find((s) => s.code === 'security.access_evidence')?.enabled ?? false

/** 切换成功后通知外壳，外壳向后台所有 SSE 连接推 switches.changed { code, enabled }（只发管理端，与 Go 一致） */
const switchListeners = new Set<(payload: { code: string; enabled: boolean }) => void>()

export function onSwitchChanged(listener: (payload: { code: string; enabled: boolean }) => void): () => void {
  switchListeners.add(listener)
  return () => switchListeners.delete(listener)
}

async function setSwitch(ctx: MockContext): Promise<MockResult> {
  const d = await decode(ctx, { enabled: 'boolean', reason: 'string' })
  if (!d.ok) return d.result
  const s = switches.find((x) => x.code === ctx.params.code)
  if (!s) return NOT_FOUND
  const enabled = d.body.enabled === true
  const reason = typeof d.body.reason === 'string' ? d.body.reason : ''
  const stored = reason.trim() ? reason : null
  // 数据库 CHECK feature_switches_disable_needs_reason，Go 翻成 409 并换成中文原因（与 settings/service SetSwitch 同文）
  if (!enabled && stored === null) return err(409, 'conflict', `开关 ${s.code} 不允许该操作：关闭开关必须填写原因`)
  s.enabled = enabled
  s.reason = stored
  record({ actor_kind: 'admin', actor_id: ctx.user.userId, actor_email: ctx.user.email, action: 'feature_switch.toggle', resource_type: 'feature_switch', resource_id: null, resource_label: null, api_domain: 'admin', outcome: 'success', reason: reason || null, auth_context: 'session', source_ip: ADMIN_IP, user_agent: BROWSER })
  switchListeners.forEach((fn) => fn({ code: s.code, enabled }))
  return { status: 200, body: { ok: true, enabled } }
}

// 溯源总览在 security-trace.ts，由下面的审计行与拉取日志现算

// ---------------------------------------------------------------------------
// 路由表
// ---------------------------------------------------------------------------
export const security: MockModule = {
  routes: {
    'GET /v1/audit': (ctx) => {
      tick()
      let limit = atoi(ctx.query.get('limit'), 50)
      if (limit <= 0 || limit > 200) limit = 50
      const offset = Math.max(0, atoi(ctx.query.get('offset'), 0))
      const rows = audit.filter((r) => auditMatch(r, auditFilter(ctx.query)))
      ctx.send(200, { events: rows.slice(offset, offset + limit).map(auditJson), total: rows.length })
    },
    'GET /v1/audit/export': (ctx) => {
      const range = exportRange(ctx.query)
      if ('status' in range) return reply(ctx, range)
      const f = { ...auditFilter(ctx.query), ...range }
      const rows = audit.filter((r) => auditMatch(r, f))
      if (rows.length > 50_000) return reply(ctx, err(422, 'validation_failed', '超过 50000 行，请缩小时间范围'))
      const s = (v: string | null) => v ?? ''
      const lines = [
        'occurred_at,actor_kind,actor_email,action,resource_type,resource_id,resource_label,api_domain,outcome,reason,source_ip,auth_context',
        ...rows.map((r) =>
          [r.occurred_at.replace(/\.\d+Z$/, 'Z'), r.actor_kind, csvSafe(s(r.actor_email)), r.action, s(r.resource_type), s(r.resource_id), csvSafe(s(labelOf(r))), s(r.api_domain), r.outcome, csvSafe(s(r.reason)), s(r.source_ip), s(r.auth_context)].map(csvCell).join(','),
        ),
      ]
      record({ actor_kind: 'admin', actor_id: ctx.user.userId, actor_email: ctx.user.email, action: 'audit.export', resource_type: null, resource_id: null, resource_label: null, api_domain: 'admin', outcome: 'success', reason: null, auth_context: 'session', source_ip: ADMIN_IP, user_agent: BROWSER })
      const stamp = mockDate().toISOString().replace(/[-:]/g, '').replace('T', '-').slice(0, 15)
      ctx.sendRaw(200, { contentType: 'text/csv; charset=utf-8', text: `\ufeff${lines.join('\n')}\n`, headers: { 'Content-Disposition': `attachment; filename="audit-${stamp}.csv"` } })
    },

    'GET /v1/access-log': (ctx) => {
      tick()
      const r = accessList(ctx)
      reply(ctx, r)
    },
    'GET /v1/access-log/export': (ctx) => accessExport(ctx),
    'GET /v1/risk/overseas': (ctx) => reply(ctx, overseasReport(ctx)),
    'GET /v1/risk/rings': (ctx) => reply(ctx, ringsReport()),

    'GET /v1/ip-clusters': (ctx) => {
      const all = ctx.query.get('include_reviewed') === '1'
      const now = mockNow()
      const rows = computeClusters()
        .filter((c) => all || c.review?.decision !== 'normal' || (c.review.expires_at !== null && Date.parse(c.review.expires_at) <= now))
        .slice(0, 50)
        .map(clusterJson)
      ctx.send(200, { clusters: rows })
    },

    ...traceRoutes({
      audit,
      fetches,
      geoOf,
      uaFamily,
      users: () => userStore,
      onReveal: (ctx) =>
        record({
          actor_kind: 'admin',
          actor_id: ctx.user.userId,
          actor_email: ctx.user.email,
          action: 'security.source_ip_viewed',
          resource_type: null,
          resource_id: null,
          resource_label: null,
          api_domain: 'admin',
          outcome: 'success',
          reason: null,
          auth_context: 'session',
          source_ip: ADMIN_IP,
          user_agent: BROWSER,
        }),
    }),
    'POST /v1/ip-clusters/:key/review': async (ctx) => {
      const d = await decode(ctx, { note: 'string' })
      if (!d.ok) return reply(ctx, d.result)
      if (!/^([0-9a-f]{2})+$/i.test(ctx.params.key!)) return reply(ctx, NOT_FOUND)
      const note = String(d.body.note ?? '').trim()
      if (runes(note) > 500) return reply(ctx, invalid({ note: '备注不能超过 500 字' }))
      const c = clusterBy(ctx.params.key!)
      if (!c) return reply(ctx, NOT_FOUND)
      const expires = new Date(mockNow() + NORMAL_TTL).toISOString()
      reviews.set(c.hash, { decision: 'normal', decided_at: mockDate().toISOString(), expires_at: expires })
      record({ actor_kind: 'admin', actor_id: ctx.user.userId, actor_email: ctx.user.email, action: 'risk.ip_cluster.mark_normal', resource_type: 'ip_cluster_review', resource_id: null, resource_label: null, api_domain: 'admin', outcome: 'success', reason: null, auth_context: 'session', source_ip: ADMIN_IP, user_agent: BROWSER })
      ctx.send(200, { key: ctx.params.key, decision: 'normal', expires_at: expires.replace(/\.\d+Z$/, 'Z') })
    },
    'POST /v1/ip-clusters/:key/disable-accounts': async (ctx) => {
      await ctx.idempotent('ip_cluster_disable', () => disableAccounts(ctx))
    },

    'GET /v1/switches': (ctx) => {
      const rows = [...switches].sort((a, b) => a.code.localeCompare(b.code))
      ctx.send(200, { switches: rows.map(switchJson) })
    },
    'POST /v1/switches/:code': async (ctx) => {
      reply(ctx, await setSwitch(ctx))
    },
    'POST /v1/switches/:code/accounts': async (ctx) => {
      reply(ctx, await addSwitchAccount(ctx))
    },
    'DELETE /v1/switches/:code/accounts/:user_id': (ctx) => {
      reply(ctx, removeSwitchAccount(ctx))
    },
  },
}
