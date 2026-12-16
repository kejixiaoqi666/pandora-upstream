import { readdirSync, readFileSync, statSync } from 'node:fs'
import { join, relative } from 'node:path'
import { describe, expect, it } from 'vitest'

// ---------------------------------------------------------------------------
// 用户端高风险操作长按确认（12-06 xiaobai 定「所有高风险操作都加上长按确认」，两端都适用）。
// 口径与清单见 .agents/rules/design-spec.md 第 7 节与 design-spec-customer.md 第 9 节；后台的同名守卫是 tests/high-risk-confirm.test.ts。
// 用户端不经外框自动换长按：每一项在自己的确认里用 ui/HoldButton 或 DangerConfirm（或自己包一层 HoldDangerConfirms）。
//   1. 用户端每个「看起来危险」的写接口（DELETE，或路径带吊销、停用、销毁、转账、恢复码、会话、取消、撤回、解绑、密码等字样）
//      都必须登记：进 HIGH_RISK（第 9 节的长按表），或进 NOT_HIGH_RISK 并写理由（第 9 节「点一下就行的」）。不登记就红。
//   2. HIGH_RISK 的每一项，在确认所在的文件里必须有一个长按，确认键文字就是登记的 label（「按住<动作>」）。
//   3. 长按只给 HIGH_RISK 用：用户端里每一个长按都要对得上某一项的（文件，label）。
// ---------------------------------------------------------------------------

const CUSTOMER = new URL('../src/customer/', import.meta.url).pathname

function walk(dir: string): string[] {
  return readdirSync(dir).flatMap((name) => {
    const p = join(dir, name)
    if (statSync(p).isDirectory()) return walk(p)
    return /\.tsx?$/.test(name) && !/\.(test|stories)\.tsx?$/.test(name) ? [p] : []
  })
}

const files = new Map(walk(CUSTOMER).map((p) => [relative(CUSTOMER, p), readFileSync(p, 'utf8')]))

/** 源码里的写调用，规范成「方法 路径」，路径里的 ${…} 写成 :x，如「post v1/me/subscriptions/:x/rotate」（与后台守卫同一写法） */
function writeCalls(): Map<string, Set<string>> {
  const out = new Map<string, Set<string>>()
  const add = (call: string, file: string) => out.set(call, (out.get(call) ?? new Set()).add(file))
  for (const [file, src] of files) {
    for (const m of src.matchAll(/api\.(post|patch|put|delete|requestRaw)\(\s*(`[^`]*`|'[^']*'|"[^"]*")/g)) {
      add(`${m[1] === 'requestRaw' ? 'raw' : m[1]} ${m[2]!.slice(1, -1).replace(/\$\{[^}]*\}/g, ':x')}`, file)
    }
    // api.request(路径, schema, { method: 'PATCH', … })：方法写在选项里
    for (const m of src.matchAll(/api\.request\(\s*(`[^`]*`|'[^']*')[^;]*?method:\s*'(\w+)'/g)) {
      add(`${m[2]!.toLowerCase()} ${m[1]!.slice(1, -1).replace(/\$\{[^}]*\}/g, ':x')}`, file)
    }
  }
  return out
}

/** 看起来危险、必须登记的写调用 */
const RISKY = /^delete |rotate|revoke|disable|destroy|transfer|recovery-codes|sessions|cancel|withdraw|close|unbind|telegram|password|\/pay$|redeem|read-all|balance|refund/

interface Risk {
  op: string
  /** 写接口（规范后的「方法 路径」） */
  call: string
  /** 长按确认所在的文件（相对 src/customer） */
  confirmIn: string
  /** 长按键上的文字：「按住<动作>」 */
  label: string
}

/** design-spec-customer 第 9 节的长按表，一行一项 */
const HIGH_RISK: Risk[] = [
  { op: '换新链接（重置订阅链接）', call: 'post v1/me/subscriptions/:x/rotate', confirmIn: 'screens/subs/RotateSheet.tsx', label: '按住换新链接' },
  { op: '移除一台登录设备', call: 'delete v1/me/sessions/:x', confirmIn: 'screens/account/DeviceList.tsx', label: '按住下线' },
  { op: '退出其他所有设备', call: 'post v1/me/sessions/revoke-others', confirmIn: 'screens/account/DeviceList.tsx', label: '按住下线其他设备' },
  { op: '关闭两步验证', call: 'post v1/me/two-factor/disable', confirmIn: 'screens/account/TwoFactorSheet.tsx', label: '按住关闭两步验证' },
  { op: '重新生成恢复码', call: 'post v1/me/two-factor/recovery-codes', confirmIn: 'screens/account/TwoFactorSheet.tsx', label: '按住重新生成' },
  { op: '佣金转入余额', call: 'post v1/me/commission/transfer', confirmIn: 'screens/referral/UseSheets.tsx', label: '按住转入余额' },
  { op: '分销：重置某份订阅的链接', call: 'post v1/me/reseller/subscriptions/:x/rotate', confirmIn: 'screens/reseller/ItemSheets.tsx', label: '按住重置链接' },
  { op: '分销：踢下线某份订阅的设备', call: 'post v1/me/reseller/subscriptions/:x/sessions/revoke', confirmIn: 'screens/reseller/Detail.tsx', label: '按住全部踢下线' },
  { op: '分销：改客户账号的密码', call: 'post v1/me/reseller/subscriptions/:x/password', confirmIn: 'screens/reseller/Detail.tsx', label: '按住改密码' },
  { op: '分销：销毁订阅', call: 'post v1/me/reseller/subscriptions/:x/destroy', confirmIn: 'screens/reseller/ItemSheets.tsx', label: '按住销毁' },
  { op: '分销：解绑兑换域名', call: 'delete v1/me/reseller/domain', confirmIn: 'screens/reseller/GiftDomain.tsx', label: '按住解绑' },
  { op: '分销：兑换码退款', call: 'post v1/me/reseller/gift-cards/refund', confirmIn: 'screens/reseller/GiftSheets.tsx', label: '按住退款' },
  { op: '分销：礼品卡作废', call: 'post v1/me/reseller/gift-cards/refund', confirmIn: 'screens/reseller/GiftSheets.tsx', label: '按住作废' },
]

/** 路径看起来危险、但判定不算高风险的写调用（第 9 节「点一下就行的」）：每条写理由，改判时挪进 HIGH_RISK 并接长按 */
const NOT_HIGH_RISK: Record<string, string> = {
  'post v1/orders/:x/cancel': '取消自己没付的订单，想买再下一单',
  'post v1/support/tickets/:x/withdraw': '撤回自己的工单，可以再提',
  'post v1/support/tickets/:x/close': '关闭自己的工单，可以再提',
  'delete v1/me/telegram': '解绑自己的 Telegram，随时能再绑',
  'post v1/me/telegram/bind-code': '只生成绑定码，不改账号',
  'post v1/me/password': '改密码：输旧口令就是确认',
  'post v1/auth/password-reset/start': '忘记密码：只发一封重置邮件',
  'post v1/auth/password-reset/complete': '忘记密码：邮件链接本身就是确认',
  'post v1/orders/:x/pay': '付款：结算页本身就是确认，长按只会拖慢',
  'post v1/gift-cards/redeem': '兑换卡：兑换前已看过卡面与去向，本身就是确认',
  'post v1/me/withdrawals': '提现申请要后台审核，驳回会退回',
  'post v1/me/notifications/read-all': '全部已读，只改自己的已读标记',
  'post v1/me/reseller/telegram': '分销商改自己的联系方式，可以改回',
}

interface Hold {
  kind: 'HoldButton' | 'DangerConfirm' | 'ConfirmModal'
  /** 确认键上的文字（字符串字面量） */
  labels: string[]
}

/** 标签的源码片段（到配对的 > 为止，跳过 {…} 里的 >） */
function tagAt(src: string, start: number): { tag: string; end: number } {
  let i = start
  let depth = 0
  for (; i < src.length; i++) {
    const c = src[i]
    if (c === '{') depth++
    else if (c === '}') depth--
    else if (c === '>' && depth === 0) break
  }
  return { tag: src.slice(start, i + 1), end: i + 1 }
}

const literals = (s: string): string[] => [...s.matchAll(/'([^']*)'|"([^"]*)"/g)].map((m) => m[1] ?? m[2]!)

/** 文件里的长按：HoldButton、DangerConfirm、外面包了 HoldDangerConfirms 的危险确认框 */
function holds(src: string): Hold[] {
  const out: Hold[] = []
  const wrapped = /<HoldDangerConfirms\b/.test(src)
  for (const m of src.matchAll(/<(HoldButton|DangerConfirm|ConfirmModal)\b/g)) {
    const kind = m[1] as Hold['kind']
    const { tag, end } = tagAt(src, m.index!)
    if (kind === 'HoldButton') {
      // 文字写在标签之间：纯文本，或 {a ?? '按住…'} 这类表达式里的字面量
      const body = src.slice(end, src.indexOf('</HoldButton>', end))
      out.push({ kind, labels: [body.trim(), ...literals(body)] })
    } else if (kind === 'DangerConfirm') {
      out.push({ kind, labels: literals(/confirmLabel=(\{[^}]*\}|"[^"]*")/.exec(tag)?.[1] ?? '') })
    } else if (wrapped && /tone=(\{[^}]*'danger'[^}]*\}|"danger")/.test(tag)) {
      // ConfirmModal 在 HoldDangerConfirms 里把确认键写成「按住<confirmLabel 去掉开头的「确认」>」
      out.push({ kind, labels: literals(/confirmLabel=(\{[^}]*\}|"[^"]*")/.exec(tag)?.[1] ?? '').map((l) => `按住${l.replace(/^确认/, '')}`) })
    }
  }
  return out
}

const holdsIn = (file: string) => holds(files.get(file) ?? '')

describe('用户端高风险操作长按确认', () => {
  it('看起来危险的写接口都登记了：高风险，或写明为什么不算', () => {
    const known = new Set([...HIGH_RISK.map((r) => r.call), ...Object.keys(NOT_HIGH_RISK)])
    const unregistered = [...writeCalls()].filter(([call]) => RISKY.test(call) && !known.has(call)).map(([call, at]) => `${call}（${[...at].join('、')}）`)
    expect(unregistered, '新的危险写接口：按 design-spec 第 7 节判定，登记进 HIGH_RISK（并接长按）或进 NOT_HIGH_RISK 写理由').toEqual([])
  })

  it('登记的写接口都还在源码里（改了路径要同步清单）', () => {
    const calls = writeCalls()
    const gone = [...HIGH_RISK.map((r) => r.call), ...Object.keys(NOT_HIGH_RISK)].filter((c) => !calls.has(c))
    expect(gone).toEqual([])
  })

  it('长按键写「按住<动作>」', () => {
    expect(HIGH_RISK.filter((r) => !r.label.startsWith('按住')).map((r) => r.op)).toEqual([])
  })

  it('每个高风险操作的确认键都是长按，文字与登记一致', () => {
    const missing = HIGH_RISK.filter((r) => !holdsIn(r.confirmIn).some((h) => h.labels.includes(r.label))).map((r) => `${r.op}：${r.confirmIn}「${r.label}」`)
    expect(missing, '在确认里用 ui/HoldButton 或 DangerConfirm，确认键文字写登记的 label').toEqual([])
  })

  it('长按只给高风险用', () => {
    const extra = [...files.keys()].flatMap((f) =>
      holdsIn(f)
        .filter((h) => !HIGH_RISK.some((r) => r.confirmIn === f && h.labels.includes(r.label)))
        .map((h) => `${f}：${h.kind}「${h.labels.find((l) => l.startsWith('按住')) ?? h.labels[0] ?? ''}」`),
    )
    expect(extra, '不是高风险的操作不用长按：改成普通按钮；是高风险就按第 9 节补进 HIGH_RISK').toEqual([])
  })
})
