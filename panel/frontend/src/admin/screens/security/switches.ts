// 降级开关：中文名与说明、列表视图、原因校验与请求体（12-07 从 logic.ts 拆出，只搬不改）

import type { SwitchAccount, SwitchRow } from './schemas'

// ---------------------------------------------------------------------------
// 降级开关（enabled = 功能可用；设计稿的「开启『暂停…』」= enabled=false）
// ---------------------------------------------------------------------------
interface SwitchMeta {
  title: string
  desc: string
  /** 打开（暂停）时的风险，一句 ≤ 25 字，只在确认框里出现 */
  note?: string
  /** 缺行时的实际效果：R58 的四个新开关缺行视为开启（true），auth.registration 缺行即关闭（false） */
  whenMissing: boolean
}

/** 按显示顺序。D-A-3 已决（5.A.2、R102）：设计稿的「订阅下发使用缓存」不做；三个没有代码读取的开关（ops.bulk_export / ops.reports / node.autoscale）后端从种子删除，字典也不再收；三个核心项（auth.login / subscription.renewal / client.config_sync）没有代码读取，迁移 00064 删去，essential 一并取消 */
export const SWITCH_META: Readonly<Record<string, SwitchMeta>> = {
  'auth.registration': { title: '暂停新用户注册', desc: '注册页与邀请链接都不可用', whenMissing: false },
  'billing.checkout': { title: '暂停下单与支付', desc: '新购、续费、充值与发起支付一律拒绝', whenMissing: true },
  'marketing.giftcard.redeem': { title: '暂停礼品卡兑换', desc: '用户端兑换一律拒绝，卡码泄露时用', whenMissing: true },
  'admin.writes': { title: '管理端只读模式', desc: '后台写操作一律拒绝，降级开关除外', whenMissing: true },
  'notify.email': { title: '暂停邮件投递', desc: '邮件留在队列，恢复后按序投递', note: '注册、找回密码与邮件登录将暂不可用', whenMissing: true },
  'notify.defense_telegram': { title: '防御告警发 Telegram', desc: '关掉后告警只进后台告警中心', whenMissing: true },
  'release.security.insider_group': { title: '暂停内鬼组假订阅', desc: '开着时内鬼组账号照旧拿真订阅', whenMissing: true },
  'release.security.watch_groups': { title: '暂停观察组诱饵', desc: '开着时观察组订阅照旧拿真地址', whenMissing: true },
  'release.subscription.legacy_link': { title: '停用旧版订阅地址', desc: '旧版 Xboard 订阅地址一律回 404', note: '还在用旧链接的用户将拉不到订阅', whenMissing: true },
  // 下面三个由迁移 00209 按库里是否在用来种：新装和没用过的种成暂停，升级前已在用的保持原样
  'security.access_evidence': { title: '暂停访问留证', desc: '不再接收节点上报的访问记录', note: '在线节点会重连一次，之后不再留证', whenMissing: true },
  'security.device_probe': { title: '暂停设备特征上报', desc: '不再接收用户端上报的设备特征', whenMissing: true },
  'security.ip_intel_fetch': { title: '暂停下载外部 IP 情报', desc: '不再从公网下载 ASN、Tor 与云厂商名单', whenMissing: true },
  'node.geosite_fetch': { title: '暂停下载域名分类数据', desc: '不再从 GitHub 下载 v2fly 域名表', note: '用「域名分类」的节点可能暂缓下发', whenMissing: true },
  // 三个售卖入口的发布开关（迁移 00210）：升级时库里已经在用的种成不暂停，新装和没用过的种成暂停
  'release.billing.node_shop': { title: '暂停用户端购买独立节点', desc: '用户端不能购买与续费独立节点', whenMissing: true },
  'release.billing.traffic_boost': { title: '暂停用户端购买流量加油包', desc: '用户端不能购买流量加油包', whenMissing: true },
  'release.billing.onchain': { title: '暂停链上 USDT 支付方式', desc: '用户端不显示 usdt 开头的支付方式', whenMissing: true },
  // 分销礼品卡（迁移 00231 种成暂停）：只管开新卡，已开出的照常取卡密、退款、兑换
  'release.reseller.gift_cards': { title: '暂停生成分销兑换码', desc: '分销商不能生成兑换码，已有的照常使用', whenMissing: true },
}

type SwitchKind = 'toggle' | 'missing'

export interface SwitchView {
  code: string
  title: string
  desc: string
  note?: string
  kind: SwitchKind
  /** 当前处于降级（功能被关掉）：enabled=false，缺行时按 whenMissing 推 */
  degraded: boolean
  reason: string | null
  status: string
  /** 收账号名单的发布开关：暂停时名单里的账号照样能用 */
  accountScoped: boolean
  accounts: SwitchAccount[]
}

const metaOrder = (code: string) => {
  const i = Object.keys(SWITCH_META).indexOf(code)
  return i < 0 ? Number.MAX_SAFE_INTEGER : i
}

export function switchViews(rows: readonly SwitchRow[]): SwitchView[] {
  const views: SwitchView[] = rows.map((r) => {
    const meta = SWITCH_META[r.code]
    const base = { code: r.code, title: meta?.title ?? r.code, desc: meta?.desc ?? '暂无说明', note: meta?.note, reason: r.reason, accountScoped: r.account_scoped, accounts: r.accounts }
    return { ...base, kind: 'toggle', degraded: !r.enabled, status: r.enabled ? '关闭' : '已开启' }
  })
  const present = new Set(rows.map((r) => r.code))
  for (const [code, meta] of Object.entries(SWITCH_META)) {
    if (present.has(code)) continue
    const degraded = !meta.whenMissing
    views.push({
      code,
      title: meta.title,
      desc: meta.desc,
      note: meta.note,
      kind: 'missing',
      degraded,
      reason: null,
      status: degraded ? '已开启' : '关闭',
      accountScoped: false,
      accounts: [],
    })
  }
  return views.sort((a, b) => metaOrder(a.code) - metaOrder(b.code) || a.code.localeCompare(b.code))
}

/** 降级时原因必填（数据库 CHECK，后端回 409 而不是 422，所以前端先拦）；恢复时可选 */
export function validateSwitchReason(degrade: boolean, reason: string): string {
  return degrade && !reason.trim() ? '暂停时必须写原因，会写入审计' : ''
}

/** 切换请求体：degrade = 要进入降级（enabled=false） */
export function switchBody(degrade: boolean, reason: string): { enabled: boolean; reason: string } {
  return { enabled: !degrade, reason: reason.trim() }
}

// ---------------------------------------------------------------------------
// 发布开关的账号名单：全站暂停时先给名单里的账号开（settings/service switch_accounts.go）
// ---------------------------------------------------------------------------

/** 每个开关最多几个账号，与后端 settings/service/switch_accounts.go 的 SwitchAccountsMax 一致 */
export const SWITCH_ACCOUNTS_MAX = 50

/** 名单里还算数的账号（停用、注销的留在名单里但不算） */
export function liveAccounts(v: SwitchView): number {
  return v.accounts.filter((a) => a.active).length
}

/** 行里那句名单摘要：暂停中写名单里几个账号能用；没暂停时有名单才写「暂不起作用」，没名单不写 */
export function accountsSummary(v: SwitchView): string {
  const n = liveAccounts(v)
  if (!v.degraded) return v.accounts.length === 0 ? '' : `全站已开放，名单暂不起作用`
  return n === 0 ? '全站暂停，还没有先用的账号' : `全站暂停，名单里 ${n} 个账号可以先用`
}

/** 暂停确认框里的提醒：名单里的人暂停后照样能用 */
export function pauseAccountsNote(v: SwitchView): string {
  const n = liveAccounts(v)
  return n === 0 ? '' : `名单里的 ${n} 个账号暂停后仍能使用，要一起停掉先在名单里移出`
}

/** 加入前的邮箱校验（后端还会查账号在不在、停没停用，同 fields.email） */
export function validateAccountEmail(email: string, count: number): string {
  const e = email.trim()
  if (!e) return '必填'
  if (!/^[^\s@]+@[^\s@]+$/.test(e)) return '邮箱格式不对'
  if (count >= SWITCH_ACCOUNTS_MAX) return `每个开关最多 ${SWITCH_ACCOUNTS_MAX} 个账号`
  return ''
}
