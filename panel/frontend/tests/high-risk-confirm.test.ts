import { readdirSync, readFileSync, statSync } from 'node:fs'
import { join, relative } from 'node:path'
import { describe, expect, it } from 'vitest'

// ---------------------------------------------------------------------------
// 后台高风险操作一律长按确认（12-06 xiaobai 定：「所有高风险操作，都加上长按确认」，没有例外）。
// 高风险 = 命中任一条：不可撤销、影响他人或大范围、删数据、踢人下线、动钱。
// 口径见 .agents/rules/design-spec.md 第 7 节与 design-spec-admin.md 第 10 节，这里是它的守卫：
//   1. 后台每个「看起来危险」的写接口（DELETE，或路径带删除、吊销、停用、重置、动钱等字样）都必须登记：
//      进 HIGH_RISK，或进 NOT_HIGH_RISK 并写理由。新加的写接口不登记就红，漏不掉。
//   2. HIGH_RISK 的每一项，在确认所在的文件里必须是长按：危险确认框（后台的 tone="danger" 由外框换成长按）、
//      DangerConfirm 或 HoldButton；给了 label 时，要找到带这个确认文字的那一个。
//   3. 长按只给高风险用：用了长按的文件必须是某个 HIGH_RISK 项的确认所在文件。
// PENDING 是还没接入长按的项（各页面线程正在改），只许变少；合并进 dev 前必须清空。
// ---------------------------------------------------------------------------

const ADMIN = new URL('../src/admin/', import.meta.url).pathname

function walk(dir: string): string[] {
  return readdirSync(dir).flatMap((name) => {
    const p = join(dir, name)
    if (statSync(p).isDirectory()) return walk(p)
    return /\.tsx?$/.test(name) && !/\.(test|stories)\.tsx?$/.test(name) ? [p] : []
  })
}

const files = new Map(walk(ADMIN).map((p) => [relative(ADMIN, p), readFileSync(p, 'utf8')]))

/** 源码里的写调用，规范成「方法 路径」，路径里的 ${…} 写成 :x，如「post v1/users/:x/purge」 */
function writeCalls(): Map<string, Set<string>> {
  const out = new Map<string, Set<string>>()
  for (const [file, src] of files) {
    for (const m of src.matchAll(/api\.(post|patch|put|delete|requestRaw)\(\s*(`[^`]*`|'[^']*'|"[^"]*")/g)) {
      const call = `${m[1] === 'requestRaw' ? 'raw' : m[1]} ${m[2]!.slice(1, -1).replace(/\$\{[^}]*\}/g, ':x')}`
      out.set(call, (out.get(call) ?? new Set()).add(file))
    }
    // api.request(路径, schema, { method: 'PATCH', … })：方法写在选项里
    for (const m of src.matchAll(/api\.request\(\s*(`[^`]*`|'[^']*')[^;]*?method:\s*'(\w+)'/g)) {
      const call = `${m[2]!.toLowerCase()} ${m[1]!.slice(1, -1).replace(/\$\{[^}]*\}/g, ':x')}`
      out.set(call, (out.get(call) ?? new Set()).add(file))
    }
  }
  return out
}

/** 看起来危险、必须登记的写调用 */
const RISKY = /^delete |\/(delete|purge|revoke|revoke-identity|suspend|disable-accounts|ban|reset-password|reset|rotate|terminate|traffic-reset|cancel|mark-paid|balance|paid|review|reverse|archive|withdraw|unbind|cutover|status|status:batch|toggle|export|ech|routing|mail|adjustments|approve|reject)$|late-payments/

interface Risk {
  op: string
  /** 写接口（规范后的「方法 路径」）；路径在变量里、守卫认不出的不写，只按确认文件核对 */
  call?: string
  /** 确认弹窗所在的文件（相对 src/admin） */
  confirmIn: string[]
  /** 确认键上的文字（ConfirmModal 的 confirmLabel、HoldButton 的文字），给了就逐个核对 */
  label?: string
}

export const HIGH_RISK: Risk[] = [
  // 删数据
  { op: '删除套餐', call: 'delete v1/plans/:x', confirmIn: ['screens/plans/PlanList.tsx'], label: '删除套餐' },
  { op: '删除权限组', call: 'delete v1/node-pools/:x', confirmIn: ['screens/nodes/PoolsTab.tsx'], label: '删除权限组' },
  { op: '删除节点', call: 'delete v1/nodes/:x', confirmIn: ['screens/nodes/NodeOps.tsx'], label: '删除' },
  { op: '删除服务器', call: 'delete v1/servers/:x', confirmIn: ['screens/servers/ServersTab.tsx', 'screens/servers/ServerDetailPage.tsx'], label: '删除服务器' },
  { op: '删除链式组', call: 'delete v1/chain-groups/:x', confirmIn: ['screens/nodes/ChainTab.tsx'], label: '删除链式组' },
  { op: '移除落地', call: 'delete v1/chain-members/:x', confirmIn: ['screens/nodes/ChainTab.tsx'], label: '移除' },
  { op: '删除中转', call: 'delete v1/node-relays/:x', confirmIn: ['screens/nodes/NodeRelays.tsx'], label: '删除' },
  { op: '删除路由组', call: 'delete v1/route-groups/:x', confirmIn: ['screens/nodes/RouteGroupPanel.tsx'], label: '删除' },
  { op: '删除伪装域名', call: 'delete v1/node-cover-hosts/:x', confirmIn: ['screens/subscription/CoverHosts.tsx'] },
  { op: '删除主题', call: 'delete v1/themes/:x', confirmIn: ['screens/content/ThemeTab.tsx'], label: '删除主题' },
  { op: '删除钩子', call: 'delete v1/plugin-hooks/:x', confirmIn: ['screens/system/HooksTab.tsx'], label: '删除钩子' },
  { op: '删除快捷回复', call: 'delete v1/ticket-macros/:x', confirmIn: ['screens/tickets/MacroManager.tsx'], label: '删除' },
  { op: '删除用户组', call: 'delete v1/user-groups/:x', confirmIn: ['screens/users/GroupsTab.tsx'], label: '删除' },
  { op: '删除佣金单独设置', call: 'delete v1/commission/overrides/:x', confirmIn: ['screens/payment/CommissionOverrides.tsx'], label: '删除' },
  { op: '删除风控名单规则', call: 'delete v1/guard/rules/:x', confirmIn: ['screens/guard/ListsTab.tsx'] },
  { op: '删除防御规则', call: 'delete v1/node-defense/rules/:x', confirmIn: ['screens/defense/RulesModals.tsx'] },
  { op: '删除防御分组', call: 'delete v1/node-defense/groups/:x', confirmIn: ['screens/defense/SettingsTab.tsx'] },
  { op: '删除防御豁免', call: 'delete :x/:x', confirmIn: ['screens/defense/ExemptModals.tsx'] },
  { op: '注销账号', call: 'post v1/users/:x/delete', confirmIn: ['screens/users/UserEditDialogs.tsx', 'screens/users/UserActions.tsx'] },
  { op: '彻底删除用户', call: 'post v1/users/:x/purge', confirmIn: ['screens/users/PurgeDialog.tsx'] },
  { op: '撤回客服消息', confirmIn: ['screens/tickets/MessageActions.tsx'], label: '撤回消息' },
  { op: '清空节点敏感字段', confirmIn: ['screens/nodes/NodeForm.tsx'], label: '清空并保存' },
  { op: '调短日志保留期', call: 'post v1/settings/retention', confirmIn: ['screens/system/RetentionTab.tsx'], label: '调短并保存' },
  { op: '邮件模板恢复默认', call: 'post v1/mail/templates/reset', confirmIn: ['screens/system/TemplatesTab.tsx'], label: '恢复默认' },
  { op: '移除订阅域名', call: 'put v1/subscription-domains', confirmIn: ['screens/subscription/SubscriptionDomains.tsx'], label: '移除' },
  { op: '归档知识库文章', call: 'post v1/content-pages/:x/archive', confirmIn: ['screens/content/KbTab.tsx', 'screens/content/KbEditor.tsx'], label: '归档' },
  // 踢人下线、影响他人
  { op: '停用 / 封禁用户', call: 'post v1/users/:x/status', confirmIn: ['screens/users/UserActions.tsx', 'screens/users/status-action.tsx'] },
  { op: '批量封禁', call: 'post v1/users/bulk/ban', confirmIn: ['screens/users/BulkBanForm.tsx'], label: '封禁' },
  { op: '风控案件停用账号', call: 'post v1/guard/cases/:x/suspend', confirmIn: ['screens/guard/CasePanel.tsx'], label: '停用' },
  { op: '共享 IP 聚类停用账号', call: 'post v1/ip-clusters/:x/disable-accounts', confirmIn: ['screens/security/RiskTab.tsx'] },
  { op: '重置用户密码', call: 'post v1/users/:x/reset-password', confirmIn: ['screens/users/dialogs.tsx'] },
  { op: '重置用户两步验证', call: 'post v1/users/:x/two-factor/reset', confirmIn: ['screens/users/UserEditDialogs.tsx'] },
  { op: '换发订阅链接', call: 'post v1/subscriptions/:x/rotate', confirmIn: ['screens/users/dialogs.tsx'] },
  { op: '终止订阅', call: 'post v1/subscriptions/:x/terminate', confirmIn: ['screens/users/dialogs.tsx'] },
  { op: '收回独立节点授权', call: 'delete v1/node-grants/:x', confirmIn: ['screens/users/NodeGrantsTab.tsx'] },
  { op: '吊销节点身份（整台服务器）', call: 'post v1/nodes/:x/revoke-identity', confirmIn: ['screens/nodes/NodeOps.tsx'], label: '吊销服务器身份' },
  { op: '解绑节点的服务器', call: 'post v1/nodes/:x/unbind', confirmIn: ['screens/nodes/NodeOps.tsx'], label: '解绑' },
  { op: '吊销机器', call: 'post v1/servers/:x/instances/:x/revoke', confirmIn: ['screens/servers/ServerInstances.tsx'], label: '吊销' },
  { op: '停用 / 退役服务器', call: 'post v1/servers/:x/status', confirmIn: ['screens/servers/ServersTab.tsx', 'screens/servers/ServerDetailPage.tsx'] },
  { op: '切换服务器机器', call: 'post v1/servers/:x/cutover', confirmIn: ['screens/servers/ServerCutoverModal.tsx'] },
  { op: '按服务器换代理身份', call: 'post v1/servers/rotate-proxy-identities', confirmIn: ['screens/servers/ServerProxyRotateModal.tsx'] },
  { op: '吊销 DoH 密钥', call: 'post v1/doh-keys/:x/revoke', confirmIn: ['screens/subscription/DohKeys.tsx'], label: '吊销' },
  { op: '吊销 AI 运维令牌', call: 'delete v1/api-tokens/:x', confirmIn: ['screens/system/AiTab.tsx'], label: '吊销' },
  { op: '停用 ECH', call: 'delete v1/nodes/:x/ech', confirmIn: ['screens/nodes/NodeECH.tsx'], label: '确认停用' },
  { op: '轮换 ECH 密钥', call: 'post v1/nodes/:x/ech', confirmIn: ['screens/nodes/NodeECH.tsx'], label: '确认轮换' },
  // 单个节点的显示开关也走这个接口，但只是可随时改回的开关；长按只要求在列表的批量操作上
  { op: '批量上线 / 下线节点', call: 'post v1/nodes/status:batch', confirmIn: ['screens/nodes/NodesTab.tsx'] },
  { op: '撤回公告', call: 'post v1/announcements/:x/withdraw', confirmIn: ['screens/content/AnnounceTab.tsx', 'screens/content/AnnounceEditor.tsx'], label: '撤回' },
  { op: '停用支付渠道', call: 'post v1/payment-providers/:x/toggle', confirmIn: ['screens/payment/ProvidersTab.tsx'] },
  { op: '降级开关（关注册、登录等）', call: 'post v1/switches/:x', confirmIn: ['screens/security/SwitchesTab.tsx'] },
  { op: '开始拦截', call: 'put v1/guard/settings', confirmIn: ['screens/guard/GuardSettingsTab.tsx'], label: '开始拦截' },
  { op: '调低防御档位', call: 'put v1/node-defense/settings', confirmIn: ['screens/defense/SettingsTab.tsx'], label: '保存并下发' },
  // 大范围
  { op: '发布路由到全部节点', call: 'put v1/nodes/routing', confirmIn: ['screens/nodes/RoutingTab.tsx'], label: '发布' },
  { op: '发布路由到组内节点', call: 'put v1/route-groups/:x/routing', confirmIn: ['screens/nodes/RouteGroupPanel.tsx'], label: '发布' },
  { op: '群发邮件', call: 'post v1/users/bulk/mail', confirmIn: ['screens/users/BulkTab.tsx'], label: '发送' },
  { op: '重置节点用量', call: 'post v1/nodes/:x/traffic/reset', confirmIn: ['screens/nodes/NodeTraffic.tsx'], label: '确认重置' },
  { op: '重置订阅流量', call: 'post v1/subscriptions/:x/traffic-reset', confirmIn: ['screens/users/SubEditDialogs.tsx'] },
  // 动钱
  { op: '调整余额', call: 'post v1/users/:x/balance', confirmIn: ['screens/users/dialogs.tsx'] },
  { op: '标记订单已支付', call: 'post v1/orders/:x/mark-paid', confirmIn: ['screens/billing/OrderActions.tsx'], label: '按住标记已支付' },
  { op: '取消订单', call: 'post v1/orders/:x/cancel', confirmIn: ['screens/billing/OrderActions.tsx'] },
  { op: '驳回提现', call: 'post v1/withdrawals/:x/review', confirmIn: ['screens/payment/WithdrawalDialogs.tsx'], label: '按住驳回' },
  { op: '提现标记已打款', call: 'post v1/withdrawals/:x/paid', confirmIn: ['screens/payment/WithdrawalDialogs.tsx'], label: '按住记录打款' },
  { op: '登记收入调整', call: 'post v1/revenue/adjustments', confirmIn: ['screens/billing/AdjustTab.tsx'], label: '按住登记' },
  { op: '冲销收入调整', call: 'post v1/revenue/adjustments/:x/reverse', confirmIn: ['screens/billing/AdjustTab.tsx'] },
  { op: '处理待处理到账（入余额 / 补单）', call: 'post v1/late-payments/:x/:x', confirmIn: ['screens/billing/ArrearsTab.tsx'] },
  { op: '一次性导出礼品卡码', call: 'raw v1/gift-cards/batches/:x/export', confirmIn: ['screens/marketing/Gifts.tsx'], label: '导出 CSV' },
  { op: '下架独立节点商品', call: 'post v1/node-products/:x/archive', confirmIn: ['screens/nodes/ProductsTab.tsx'] },
  // 批量处理动钱操作（提现打款、待处理到账）共用的长按确认组件：逐条调上面各项的单条接口，
  // 确认在这里长按一次处理整批。调用点（call）在各页面文件里，已分别登记在上面；这条只登记它是合法的长按所在。
  { op: '批量处理（提现、待处理到账）共用确认组件', confirmIn: ['BatchRunModal.tsx'] },
]

/** 路径看起来危险、但判定不算高风险的写调用：每条写理由，改判时挪进 HIGH_RISK */
export const NOT_HIGH_RISK: Record<string, string> = {
  'delete v1/me/telegram': '只解绑管理员自己的 Telegram，随时能再绑',
  'delete v1/switches/:x/accounts/:x': '把一个账号移出发布开关的先用名单，随时能再加回',
  'delete v1/dashboard/integrity/:x/ack': '只是把巡检告警标成已知，不改数据',
  'post v1/dashboard/integrity/:x/ack': '同上',
  'post v1/coupons/:x/status': '停用优惠券可以再启用，已用掉的不受影响',
  'post v1/gift-cards/codes/:x/toggle': '停用单张卡码可以再启用',
  'post v1/tickets/:x/status': '工单状态可以再改回',
  'post v1/user-groups/:x/status': '停用用户组可以再启用，组里的用户照常使用',
  'post v1/commission/entries/:x/review': '佣金复核是标记，不打款；打款在提现',
  'post v1/guard/reseller-verdicts/:x/review': '复核结论只是标记，能再改',
  'post v1/guard/verdicts/:x/review': '同上',
  'post v1/ip-clusters/:x/review': '同上',
  'post v1/reseller/applications/:x/approve': '通过分销申请：给对方开权限，可以再停用',
  'post v1/reseller/applications/:x/reject': '驳回分销申请：对方可以再申请',
  'post v1/users/:x/mail': '给一个用户发一封信',
  'post v1/settings/mail': '改发信设置，可以改回',
  'post v1/settings/mail/test': '发测试信',
  'post v1/mail/templates/test': '发测试信',
  'raw v1/access-log/export': '导出只读数据，不改任何东西',
  'raw v1/audit/export': '同上',
  'raw v1/users/bulk/export': '同上',
  'put v1/nodes/:x/routing': '单个节点的路由，保存前有差异预览，可以改回',
}

/** 还没接入长按的高风险项（页面线程正在改）。只许变少，合并进 dev 前必须为空 */
const PENDING = new Set<string>([
])

/** 用了长按、但不是高风险的文件（第 17 条：长按用在了不危险的地方）。只许变少，合并前必须为空 */
const OVERUSE_PENDING = new Set<string>([
])

/** 文件里的长按：危险确认框、DangerConfirm、HoldButton 的源码片段 */
function holdTags(src: string): string[] {
  const out: string[] = []
  for (const m of src.matchAll(/<(ConfirmModal|DangerConfirm|HoldButton)\b/g)) {
    let i = m.index! + m[0].length
    let depth = 0
    for (; i < src.length; i++) {
      const c = src[i]
      if (c === '{') depth++
      else if (c === '}') depth--
      else if (c === '>' && depth === 0) break
    }
    const tag = src.slice(m.index!, i + 1)
    const hold = m[1] !== 'ConfirmModal' || /tone=(\{[^}]*'danger'[^}]*\}|"danger")/.test(tag)
    if (!hold) continue
    // HoldButton 的文字在标签之后；带上收尾的「<」，按文字登记的才匹配得到
    out.push(m[1] === 'HoldButton' ? tag + src.slice(i + 1, src.indexOf('</HoldButton>', i) + 1) : tag)
  }
  return out
}

const usesHold = (file: string, label?: string): boolean => {
  const tags = holdTags(files.get(file) ?? '')
  if (label === undefined) return tags.length > 0
  return tags.some((t) => t.includes(`"${label}"`) || t.includes(`'${label}'`) || t.includes(`>${label}<`) || new RegExp(`>\\s*${label}\\s*<`).test(t))
}

describe('后台高风险操作一律长按确认', () => {
  it('看起来危险的写接口都登记了：高风险，或写明为什么不算', () => {
    const known = new Set([...HIGH_RISK.flatMap((r) => (r.call ? [r.call] : [])), ...Object.keys(NOT_HIGH_RISK)])
    const unregistered = [...writeCalls()].filter(([call]) => RISKY.test(call) && !known.has(call)).map(([call, at]) => `${call}（${[...at].join('、')}）`)
    expect(unregistered, '新的危险写接口：登记进 HIGH_RISK（并接长按），或进 NOT_HIGH_RISK 写理由').toEqual([])
  })

  it('登记的写接口都还在源码里（改了路径要同步清单）', () => {
    const calls = writeCalls()
    const gone = [...HIGH_RISK.flatMap((r) => (r.call ? [r.call] : [])), ...Object.keys(NOT_HIGH_RISK)].filter((c) => !calls.has(c))
    expect(gone).toEqual([])
  })

  it('每个高风险操作的确认键都是长按', () => {
    const missing = HIGH_RISK.filter((r) => !PENDING.has(r.op)).flatMap((r) => r.confirmIn.filter((f) => !usesHold(f, r.label)).map((f) => `${r.op}：${f}${r.label ? `「${r.label}」` : ''}`))
    expect(missing).toEqual([])
  })

  it('长按只给高风险用', () => {
    const allowed = new Set(HIGH_RISK.flatMap((r) => r.confirmIn))
    const extra = [...files.keys()].filter((f) => holdTags(files.get(f)!).length > 0 && !allowed.has(f) && !OVERUSE_PENDING.has(f))
    expect(extra, '不是高风险的操作不用长按：改成普通确认（tone="primary"）或普通按钮').toEqual([])
  })

  it('待接入名单只记还没接入的', () => {
    // 已经接好长按的项要从 PENDING 删掉，免得名单只增不减
    const done = HIGH_RISK.filter((r) => PENDING.has(r.op) && r.label !== undefined && r.confirmIn.every((f) => usesHold(f, r.label))).map((r) => r.op)
    expect(done).toEqual([])
    const unknown = [...PENDING].filter((op) => !HIGH_RISK.some((r) => r.op === op))
    expect(unknown).toEqual([])
  })
})
