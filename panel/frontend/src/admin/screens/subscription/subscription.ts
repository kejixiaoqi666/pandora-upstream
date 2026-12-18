import { z } from 'zod'

export const hostRewriteSchema = z.object({
  find: z.string(),
  replace: z.string(),
  formats: z.array(z.string()),
  enabled: z.boolean(),
  note: z.string(),
})
export type HostRewrite = z.output<typeof hostRewriteSchema>

export const subscriptionExtrasSchema = z.object({
  info_nodes: z.boolean(),
  protocol_prefix: z.boolean(),
  clash_fake_ip: z.boolean(),
  // Clash Meta 自定义 dns 段，空 = 用内置模板；老版本后端没有这一项，缺省当空
  clash_meta_dns: z.string().default(''),
  fetch_limit_per_hour: z.number().int(),
  host_rewrites: z.array(hostRewriteSchema),
  import_shortlink_url: z.string(),
  // 老版本后端没有这一项，缺省当没填
  import_telegram_url: z.string().default(''),
  // 订阅导入限时（防泄露）：老版本后端没有，缺省当关
  import_guard: z.enum(['off', 'first', 'window']).default('off'),
  import_guard_minutes: z.number().int().default(5),
})
export type SubscriptionExtras = z.output<typeof subscriptionExtrasSchema>

export interface ExtrasForm {
  infoNodes: boolean
  protocolPrefix: boolean
  clashFakeIP: boolean
  /** 输入框原文，编辑中途可以为空 */
  fetchLimit: string
  /** 导入页「一键导入失败」提示里的短链转换网站，空为不显示 */
  shortlink: string
  /** 导入页「一键加入 TG 群」的群链接，空为不显示 */
  telegram: string
  /** 订阅导入限时：off 不限 / first 导入一次后失效 / window 限时导入 */
  importGuard: string
  /** 导入窗口分钟数（输入框原文） */
  importMinutes: string
}

/** 订阅导入限时的三种模式（与后端 settings 的 ImportGuard* 同值） */
export const IMPORT_GUARD_OPTIONS = [
  { value: 'off', label: '不限（链接长期可导入）' },
  { value: 'first', label: '导入一次后失效' },
  { value: 'window', label: '限时导入，时间到失效' },
] as const

/** 导入窗口分钟数：1–60 的正整数，合法回 null */
export function importMinutesError(text: string): string | null {
  const trimmed = text.trim()
  if (!/^\d+$/.test(trimmed)) return '导入时限要在 1 到 60 分钟之间'
  const n = Number(trimmed)
  if (n < 1 || n > 60) return '导入时限要在 1 到 60 分钟之间'
  return null
}

export function extrasFormFrom(s: SubscriptionExtras): ExtrasForm {
  return {
    infoNodes: s.info_nodes,
    protocolPrefix: s.protocol_prefix,
    clashFakeIP: s.clash_fake_ip,
    fetchLimit: String(s.fetch_limit_per_hour),
    shortlink: s.import_shortlink_url,
    telegram: s.import_telegram_url,
    importGuard: s.import_guard,
    importMinutes: String(s.import_guard_minutes),
  }
}

/** 每小时拉取上限：去首尾空白后必须是 1–10000 的正整数，合法回 null */
export function fetchLimitError(text: string): string | null {
  const trimmed = text.trim()
  if (!/^\d+$/.test(trimmed)) return '每小时拉取上限要在 1 到 10000 之间'
  const n = Number(trimmed)
  if (n < 1 || n > 10000) return '每小时拉取上限要在 1 到 10000 之间'
  return null
}

export function extrasBody(form: ExtrasForm, saved: SubscriptionExtras): { body: Partial<SubscriptionExtras> } {
  const body: Partial<SubscriptionExtras> = {}
  if (form.infoNodes !== saved.info_nodes) body.info_nodes = form.infoNodes
  if (form.protocolPrefix !== saved.protocol_prefix) body.protocol_prefix = form.protocolPrefix
  if (form.clashFakeIP !== saved.clash_fake_ip) body.clash_fake_ip = form.clashFakeIP
  // 网址格式由后端校验（只收 https、不带 ? #），错误显示在输入框下
  if (form.shortlink.trim() !== saved.import_shortlink_url) body.import_shortlink_url = form.shortlink.trim()
  // 群链接同样由后端校验（只收 https://t.me/…）
  if (form.telegram.trim() !== saved.import_telegram_url) body.import_telegram_url = form.telegram.trim()
  // 不合法的不放进 body：调用方提交前先用 fetchLimitError 校验
  const limit = Number(form.fetchLimit.trim())
  if (fetchLimitError(form.fetchLimit) === null && limit !== saved.fetch_limit_per_hour) {
    body.fetch_limit_per_hour = limit
  }
  if (form.importGuard !== saved.import_guard && IMPORT_GUARD_OPTIONS.some((o) => o.value === form.importGuard)) {
    body.import_guard = form.importGuard as SubscriptionExtras['import_guard']
  }
  const minutes = Number(form.importMinutes.trim())
  if (importMinutesError(form.importMinutes) === null && minutes !== saved.import_guard_minutes) {
    body.import_guard_minutes = minutes
  }
  return { body }
}

/** Clash Meta 自定义 dns 段的长度上限，与后端 settings.ClashMetaDNSMaxBytes 同值 */
export const CLASH_META_DNS_MAX_BYTES = 16 * 1024

/** 自定义 dns 段的本地检查（完整的 YAML 与键校验在后端）：空表示恢复内置模板，合法回 null */
export function clashMetaDNSError(text: string): string | null {
  const t = text.replace(/\r\n/g, '\n').replace(/^\n+|\n+$/g, '')
  if (t.trim() === '') return null
  if (new TextEncoder().encode(t).length > CLASH_META_DNS_MAX_BYTES) return '自定义 DNS 段不能超过 16 KB'
  if (t.includes('\t')) return 'YAML 不能用 Tab 缩进，请改成空格'
  if (/^dns:\s*$/m.test(t)) return '不要写 dns: 这一行，直接写它下面的键'
  const first = t.split('\n').find((l) => l.trim() !== '' && !l.trim().startsWith('#'))
  if (first !== undefined && first.startsWith(' ')) return '键要顶格写（不带 dns: 那一行，也不要整体缩进）'
  return null
}

/** 与后端 render.DetectFormat 同口径，后端改了这里跟着改 */
export interface ClientFormat {
  /** 客户端，界面主列 */
  clients: string
  /** UA 里认的关键词，界面等宽灰字 */
  ua: string
  /** 给的格式 */
  format: string
  /** 认不出的客户端都给它 */
  fallback?: boolean
}

export const CLIENT_FORMATS: readonly ClientFormat[] = [
  {
    clients: 'sing-box 官方客户端、Hiddify、Karing',
    ua: 'sing-box|sfi|sfa|sfm|sft|hiddify|karing',
    format: 'sing-box',
  },
  {
    clients: 'Shadowrocket',
    ua: 'shadowrocket',
    format: 'URI 列表 + 流量信息行',
  },
  {
    clients: 'Loon',
    ua: 'loon',
    format: 'Loon',
  },
  {
    clients: 'Surfboard',
    ua: 'surfboard',
    format: 'Surfboard',
  },
  {
    clients: 'Surge',
    ua: 'surge',
    format: 'Surge',
  },
  {
    clients: 'Quantumult X',
    ua: 'quantumult',
    format: 'Quantumult X',
  },
  {
    clients: 'Stash',
    ua: 'stash',
    format: 'Stash',
  },
  {
    clients: 'Shadowsocks 官方客户端',
    ua: 'shadowsocks（不含 ShadowsocksX / SSR）',
    format: 'SIP008',
  },
  {
    clients: 'Clash Verge、Mihomo、FlClash、Clash Nyanpasu、OpenClash',
    ua: 'meta|mihomo|verge|flclash|nyanpasu|openclash|koala|clashmi',
    format: 'Clash Meta（mihomo）',
  },
  {
    clients: 'ClashX、Clash for Windows 等旧版 Clash',
    ua: 'clash',
    format: 'Clash Premium',
  },
  {
    clients: '其他客户端（v2rayN、v2rayNG、NekoBox 等）',
    ua: '其余',
    format: '通用 URI（base64）',
    fallback: true,
  },
]

/** 改完即存用：校验失败给错误，没有真正的改动给 null；校验口径同 `fetchLimitError` */
export function extrasAutoBuild(form: ExtrasForm, saved: SubscriptionExtras): { body: Partial<SubscriptionExtras> } | { errors: Record<string, string> } | null {
  const msg = form.fetchLimit.trim() !== String(saved.fetch_limit_per_hour) ? fetchLimitError(form.fetchLimit) : null
  if (msg) return { errors: { fetch_limit_per_hour: msg } }
  const minMsg = form.importMinutes.trim() !== String(saved.import_guard_minutes) ? importMinutesError(form.importMinutes) : null
  if (minMsg) return { errors: { import_guard_minutes: minMsg } }
  const { body } = extrasBody(form, saved)
  return Object.keys(body).length > 0 ? { body } : null
}

// ---------------------------------------------------------------------------
// 节点地址替换映射（settings 键 subscription.host_rewrites）：像查找替换，
// 在选中的客户端格式的订阅里，把节点地址（域名或 IP）换成另一个地址。格式取值与后端 render.Format 一致。
// ---------------------------------------------------------------------------

export interface RewriteClient {
  value: string
  label: string
}

export const REWRITE_CLIENTS: readonly RewriteClient[] = [
  { value: 'clash', label: 'Clash Meta / Verge / Mihomo' },
  { value: 'clash-premium', label: 'Clash Premium / ClashX' },
  { value: 'stash', label: 'Stash' },
  { value: 'singbox', label: 'sing-box / Hiddify / Karing' },
  { value: 'loon', label: 'Loon' },
  { value: 'shadowrocket', label: 'Shadowrocket' },
  { value: 'surge', label: 'Surge' },
  { value: 'surfboard', label: 'Surfboard' },
  { value: 'quantumultx', label: 'Quantumult X' },
  { value: 'sip008', label: 'Shadowsocks 官方' },
  { value: 'uri', label: 'v2rayN / v2rayNG 等通用' },
]

/** 不使用伪装域名与私有 DoH 的格式（Clash Meta、Stash、Loon、sing-box 之外）；sing-box 里低版本与 Hiddify 也拿真实地址，但同一格式分不开，需要时自己勾选 */
export const NO_DOH_FORMATS: readonly string[] = ['clash-premium', 'shadowrocket', 'surge', 'surfboard', 'quantumultx', 'sip008', 'uri']

export function rewriteClientLabel(value: string): string {
  return REWRITE_CLIENTS.find((c) => c.value === value)?.label ?? value
}

export type RewriteCheck = { ok: true; rule: HostRewrite } | { ok: false; error: string }

/** 提交前的本地检查；地址写法的完整校验在后端（IP 或 a.example.com 这样的域名） */
export function checkRewriteForm(find: string, replace: string, formats: readonly string[]): RewriteCheck {
  const f = find.trim().toLowerCase()
  const r = replace.trim().toLowerCase()
  if (f === '' || r === '') return { ok: false, error: '查找和替换成的地址都要填' }
  if (f === r) return { ok: false, error: '查找和替换成的地址不能相同' }
  if (formats.length === 0) return { ok: false, error: '至少选一种客户端' }
  return { ok: true, rule: { find: f, replace: r, formats: [...formats], enabled: true, note: '' } }
}
