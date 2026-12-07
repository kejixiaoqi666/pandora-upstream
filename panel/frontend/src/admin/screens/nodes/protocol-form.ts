// 协议表单：字段来自 GET v1/node-protocol-schemas，表单值与协议配置互转、Reality 与默认值联动、详情的只读摘要（12-07 从 logic.ts 拆出，只搬不改）

import type { NodeDetail, ProtocolSchema } from './schemas'
import { protocolLabel } from './logic'

// ---------------------------------------------------------------------------
// 协议表单：字段来自 GET v1/node-protocol-schemas
// ---------------------------------------------------------------------------
type FieldKind = 'enum' | 'number' | 'boolean' | 'json' | 'list' | 'text'

export interface ProtocolField {
  /** 点号路径，如 reality_settings.private_key */
  path: string
  kind: FieldKind
  options: string[]
  required: boolean
  sensitive: boolean
  /** 后端 schema 给的字段说明（hints），没有则 undefined */
  hint?: string
  /** 显示名：来自后端表单元数据 fields[].label，没有 fields 时退回路径 */
  label: string
  /** 高级参数：默认折叠在「显示高级参数」后面 */
  advanced: boolean
  /** 条件显示：键是另一字段的路径，值是让本字段显示的表单取值；null 为无条件显示 */
  showIf: Record<string, string[]> | null
  /** 新建时预填（default 元数据转成表单字符串），没有默认为 '' */
  defaultValue: string
  /** 输入框占位文字 */
  placeholder?: string
  /** 枚举值 → 显示文字；键 '' 是选填枚举「不选」那一项 */
  optionLabels: Record<string, string>
}

/** 能选来新建的协议：只有 stable。实验协议（hy3 / fless / fraw）缺省不列 */
export const isSelectable = (s: ProtocolSchema) => s.status === 'stable'

/**
 * 编辑一个节点时协议下拉里能选的：stable 的，加上这个节点现在用的那个实验协议。
 * 已有的实验协议节点照常能改能存（后端照常校验、下发），只是不能从别的协议换过去。
 */
export const editableProtocols = (schemas: readonly ProtocolSchema[], currentType: string): ProtocolSchema[] =>
  schemas.filter((s) => isSelectable(s) || (s.status === 'experimental' && s.node_type === currentType))

/** 读接口按名字在任意深度抹掉的键（node/protocol 的 sensitiveProtocolKey，R107 补了 mask_password，DNS-01 补了 dns_env）：这些字段永远读不回来，只能写 */
const REDACTED_KEYS = new Set(['password', 'passwd', 'secret', 'token', 'private_key', 'private-key', 'psk', 'obfs_password', 'obfs-password', 'mask_password', 'dns_env'])

/** 敏感判断按整条路径或叶子名：schema 给的是 private_key，字段路径是 reality_settings.private_key */
function sensitiveOf(s: ProtocolSchema, path: string): boolean {
  const leaf = path.split('.').pop()!
  return REDACTED_KEYS.has(leaf.toLowerCase()) || (s.sensitive_properties ?? []).some((p) => p === path || p === leaf)
}

/** default 元数据（JSON 值）→ 表单字符串（String(v)）；缺席为 '' */
const defaultToString = (v: unknown): string => (v === undefined || v === null ? '' : String(v))

export function protocolFields(s: ProtocolSchema): ProtocolField[] {
  // kind / options / required / sensitive / hint 的算法对两条路一致，都按 path 取
  const fieldOf = (path: string): Omit<ProtocolField, 'label' | 'advanced' | 'showIf' | 'defaultValue' | 'optionLabels'> => {
    const type = s.property_types?.[path]
    // methods 是 Shadowsocks 加密方式（字段名 cipher）的可选值
    // 枚举按整条路径找，找不到再按叶子名：后端把 network_settings.mode 的可选值登记在 enums.mode 下
    const leaf = path.split('.').pop()!
    const options = s.enums?.[path] ?? (path.includes('.') ? s.enums?.[leaf] : undefined) ?? (s.methods && (path === 'cipher' || path === 'method') ? s.methods : [])
    const kind: FieldKind = options.length ? 'enum' : type === 'number' ? 'number' : type === 'boolean' ? 'boolean' : type === 'json' ? 'json' : type === 'list' ? 'list' : 'text'
    const hint = s.hints?.[path]
    return { path, kind, options, required: s.required.includes(path), sensitive: sensitiveOf(s, path), ...(hint ? { hint } : {}) }
  }
  // 后端给了 fields（10-16 表单元数据）：按它的顺序，label、条件显示、默认值、高级、占位与枚举文案都取自元数据
  if (s.fields?.length) {
    return s.fields.map((m) => ({
      ...fieldOf(m.path),
      label: m.label,
      advanced: m.advanced === true,
      showIf: m.show_if ?? null,
      defaultValue: defaultToString(m.default),
      ...(m.placeholder ? { placeholder: m.placeholder } : {}),
      optionLabels: m.option_labels ?? {},
    }))
  }
  // 没有 fields：退回旧行为——label 就是路径，其余元数据为空，必填在前，其余保持后端顺序
  const fields = s.allowed_properties.map((path) => ({ ...fieldOf(path), label: path, advanced: false, showIf: null, defaultValue: '', optionLabels: {} }))
  return [...fields.filter((f) => f.required), ...fields.filter((f) => !f.required)]
}

export type FormValues = Record<string, string>

/** 条件显示：showIf 的每个键都满足（表单字符串比较，没填是 ''）才显示 */
export function fieldVisible(f: ProtocolField, values: FormValues): boolean {
  if (!f.showIf) return true
  return Object.entries(f.showIf).every(([k, allowed]) => allowed.includes(values[k] ?? ''))
}

export const visibleFields = (fields: readonly ProtocolField[], values: FormValues): ProtocolField[] => fields.filter((f) => fieldVisible(f, values))

/** 新建时的预填值：后端 default 元数据转成表单字符串 */
export function protocolDefaults(fields: readonly ProtocolField[]): FormValues {
  const out: FormValues = {}
  for (const f of fields) if (f.defaultValue !== '') out[f.path] = f.defaultValue
  return out
}

/** 枚举下拉的选项：非必填开头加「不选」项（option_labels['']，缺省「默认」）；其余按 option_labels 配文字 */
export function enumOptions(f: ProtocolField): Array<{ value: string; label: string }> {
  const opts = f.options.map((o) => ({ value: o, label: f.optionLabels[o] ?? o }))
  return f.required ? opts : [{ value: '', label: f.optionLabels[''] ?? '默认' }, ...opts]
}

function pick(obj: unknown, path: string): unknown {
  return path.split('.').reduce<unknown>((cur, key) => (cur && typeof cur === 'object' ? (cur as Record<string, unknown>)[key] : undefined), obj)
}

/** 已存配置 → 表单字符串；敏感字段读接口已抹掉，一律空 */
export function toFormValues(fields: readonly ProtocolField[], config: unknown): FormValues {
  const out: FormValues = {}
  for (const f of fields) {
    const v = pick(config, f.path)
    if (v === undefined || v === null || f.sensitive) out[f.path] = ''
    else if (f.kind === 'list' && Array.isArray(v)) out[f.path] = v.map(String).join(', ')
    else if (f.kind === 'boolean') out[f.path] = v === true || v === 'true' ? 'true' : v === false || v === 'false' ? 'false' : ''
    else if (f.kind === 'json' || (typeof v === 'object' && v !== null)) out[f.path] = JSON.stringify(v, null, 2)
    else out[f.path] = String(v)
    // 旧节点没有 cert_mode，后端按 file 处理；留空会让手填路径被 show_if 藏起来且必填拦保存
    if (f.path === 'cert_mode' && (v === undefined || v === null)) out[f.path] = 'file'
  }
  return out
}

/**
 * 编辑时敏感字段的口径（R106 / R107）：PATCH 的 protocol_config 里**缺席**的敏感键后端按原路径补回，
 * 所以留空 = 不改（不带这个键，必填的也不算缺）；要清空选填的敏感键，显式传 null（cleared 里的路径）。
 * keepSecrets 只在编辑同一种协议时为真——换协议后端不补旧密钥，必填照常要填。
 * mask_password 跟着开关 mask 走，关掉掩码时它本来就留空不带，无需特别处理
 */
interface SecretOptions {
  keepSecrets?: boolean
  cleared?: ReadonlySet<string>
}

/** 编辑时可以「清空」的敏感字段：选填的才行（必填的清空会被后端 422） */
export const clearableSecret = (f: ProtocolField) => f.sensitive && !f.required

/** 表单 → protocol_config（点号路径展开为嵌套对象）；空串不写入；cleared 的敏感字段写 null；错误键为字段路径 */
export function toProtocolConfig(
  fields: readonly ProtocolField[],
  values: FormValues,
  types?: ProtocolSchema['property_types'],
  secrets: SecretOptions = {},
): { config: Record<string, unknown>; errors: Record<string, string> } {
  const config: Record<string, unknown> = {}
  const errors: Record<string, string> = {}
  for (const f of visibleFields(fields, values)) {
    const raw = (values[f.path] ?? '').trim()
    const cleared = f.sensitive && raw === '' && secrets.cleared?.has(f.path) === true
    if (raw === '' && !cleared) {
      if (f.required && !(f.sensitive && secrets.keepSecrets)) errors[f.path] = '必填'
      continue
    }
    let value: unknown = cleared ? null : raw
    const numeric = f.kind === 'number' || types?.[f.path] === 'number'
    if (cleared) {
      // 显式 null：后端以请求为准清空（R106）
    } else if (f.kind === 'boolean') {
      if (raw === '') continue
      value = raw === 'true'
    } else if (f.kind === 'list') {
      // 逗号或空白分隔；一个值存字符串（与 xboard 同形），多个存数组
      const items = splitList(raw)
      value = items.length === 1 ? items[0] : items
    } else if (numeric) {
      value = Number(raw)
      if (!Number.isFinite(value)) errors[f.path] = '填数字'
    } else if (f.kind === 'json') {
      try {
        value = JSON.parse(raw)
      } catch {
        errors[f.path] = '不是合法的 JSON'
      }
    }
    const keys = f.path.split('.')
    let cur = config
    keys.slice(0, -1).forEach((k) => {
      cur = (cur[k] ??= {}) as Record<string, unknown>
    })
    cur[keys[keys.length - 1]!] = value
  }
  return { config, errors }
}

/** list 字段的录入：逗号、中文逗号或空白分隔，去掉空项 */
export const splitList = (raw: string): string[] => raw.split(/[\s,，]+/).filter(Boolean)

/** 后端 422 的 fields 键形如 protocol_config.<字段>（内核名可能与表单路径不同），按路径再按叶子名落到表单项 */
export function mapProtocolErrors(fields: readonly ProtocolField[], errors: Readonly<Record<string, string>>): { byField: Record<string, string>; rest: Record<string, string> } {
  const byField: Record<string, string> = {}
  const rest: Record<string, string> = {}
  for (const [key, msg] of Object.entries(errors)) {
    const bare = key.replace(/^protocol_config\./, '')
    const hit = fields.find((f) => f.path === bare) ?? fields.find((f) => f.path.split('.').pop() === bare.split('.').pop())
    if (hit && key.startsWith('protocol_config')) byField[hit.path] = msg
    else rest[key] = msg
  }
  return { byField, rest }
}

/** REALITY：vless 或 trojan 且 tls=2，或 anytls 且 security=reality 时可用（契约 reality-keypair 条目） */
export const realityEnabled = (nodeType: string, values: FormValues) =>
  ((nodeType === 'vless' || nodeType === 'trojan') && values.tls === '2') || (nodeType === 'anytls' && values.security === 'reality')

/** 已保存的协议参数开了 REALITY：同 realityEnabled，另认旧写法（扁平的 security=reality） */
export const configUsesReality = (nodeType: string, config: Record<string, unknown>) =>
  realityEnabled(nodeType, { tls: String(config.tls ?? ''), security: String(config.security ?? '') }) || config.security === 'reality'

export const REALITY_KEYS = { private_key: 'reality_settings.private_key', public_key: 'reality_settings.public_key', short_id: 'reality_settings.short_id' } as const

/**
 * 「生成密钥对」的结果写回表单：私钥、公钥总是换新；short_id 已填（去掉首尾空白非空）就保留管理员填的，空着才用生成的。
 * keptShortId 为 true 表示保留了原值（提示里要说）。
 */
export function withRealityKeypair(values: FormValues, k: { private_key: string; public_key: string; short_id: string }): { values: FormValues; keptShortId: boolean } {
  const keptShortId = Boolean(values[REALITY_KEYS.short_id]?.trim())
  return {
    values: {
      ...values,
      [REALITY_KEYS.private_key]: k.private_key,
      [REALITY_KEYS.public_key]: k.public_key,
      [REALITY_KEYS.short_id]: keptShortId ? (values[REALITY_KEYS.short_id] ?? '') : k.short_id,
    },
    keptShortId,
  }
}

/** 生成密钥对后的提示：保留了 short_id 时写明 */
export const realityKeypairToast = (keptShortId: boolean) =>
  keptShortId ? '已生成 REALITY 密钥对，short_id 保留你填的值；私钥保存后不再回显' : '已生成 REALITY 密钥对，私钥保存后不再回显'

/** VLESS 的 Vision 流控：只有 tcp 上的 REALITY 或普通 TLS 能用（后端 validateVLESSFlow） */
export const VISION_FLOW = 'xtls-rprx-vision'

const visionAllowed = (nodeType: string, v: FormValues) => nodeType === 'vless' && (v.tls === '1' || v.tls === '2') && (v.network || 'tcp') === 'tcp'

/**
 * 改了一个协议字段之后的联动默认值。只在 tls / network 变化时动 flow，管理员手动清空的 flow 不会被填回去：
 * - 进入 VLESS + REALITY + tcp 且 flow 为空：默认 xtls-rprx-vision（TLS-in-TLS 特征的缓解，主流客户端都支持）；
 *   普通 TLS + tcp 也允许 Vision，但不替管理员选；
 * - 离开允许 Vision 的组合且 flow 是 Vision 系：清空，否则后端 422（Vision 挂在 grpc / ws 上客户端直接报错）
 */
export function withProtocolDefaults(nodeType: string, changedPath: string, next: FormValues): FormValues {
  if (nodeType !== 'vless' || (changedPath !== 'tls' && changedPath !== 'network')) return next
  const flow = next.flow ?? ''
  if (visionAllowed(nodeType, next)) return flow || next.tls !== '2' ? next : { ...next, flow: VISION_FLOW }
  return flow.startsWith(VISION_FLOW) ? { ...next, flow: '' } : next
}

/** 不加密的 HTTP 类传输：可以挂 CDN（套 CDN 或 TLS 反代后再给用户用） */
const CDN_NETWORKS = new Set(['ws', 'httpupgrade', 'grpc', 'xhttp'])

/** VLESS 不加密的裸 tcp：放行，但要让管理员知道是明文（后端 protocol.vlessPlaintextTCPWarning 同文） */
export const VLESS_PLAINTEXT_TCP_NOTICE =
  'VLESS 裸 tcp 不加密：UUID 和目标地址都是明文，线路上看得见、也容易被识别封锁。只适合 IEPL 专线、国内段这类可信线路；走公网请改用 REALITY，或换 ws / grpc 等传输套 CDN'

/** 协议表单顶部的提示（不是错误，错误以后端 422 为准） */
export function protocolNotices(nodeType: string, v: FormValues): string[] {
  if (nodeType !== 'vless' && nodeType !== 'vmess') return []
  const network = v.network || 'tcp'
  if (nodeType === 'vless' && v.tls === '1' && (network === 'xhttp' || network === 'xhttp-h3')) {
    return ['VLESS 的普通 TLS 不支持 xhttp 传输，保存会被拒绝：请换 tcp / ws / httpupgrade / grpc / h2，或改用 2 · REALITY']
  }
  const plain = (v.tls ?? '') === '' || v.tls === '0'
  if (plain && network === 'h2') return ['h2 传输必须启用 TLS（VLESS 也可用 REALITY），保存会被拒绝：主流客户端的 h2 出站都要求加密']
  if (!plain) return []
  if (network === 'tcp' && nodeType === 'vmess') return ['VMess 裸 tcp 特征明显、容易被识别封锁：建议改用 VLESS REALITY，或换 ws / grpc 等传输套 CDN']
  // VLESS 明文 tcp 能保存（用户 2026-11-30 定），与后端 vlessPlaintextTCPWarning 同文，保存后后端还会再提示一次
  if (network === 'tcp') return [VLESS_PLAINTEXT_TCP_NOTICE]
  if (CDN_NETWORKS.has(network)) return ['不加密：需要套 CDN 或 TLS 反代后再给用户用，否则 UUID 和流量在线路上明文可见']
  return []
}

/** 详情「协议参数」只读摘要的一行 */
export interface SummaryRow {
  label: string
  value: string
  muted?: boolean
  /** 后端给的这一项的大白话说明（schema hints），没有就不显示 */
  hint?: string
}

/**
 * 协议参数只读摘要：按后端协议 schema（中文名、条件显示、选项文案）生成。
 * 前两行固定：协议、监听端口；schema 缺席或与节点协议不同时只给这两行。
 * 其余按 protocolFields 顺序、只取当前可见（visibleFields）的字段：
 * 敏感字段一律「不回显」（muted）；空值的必填 / 非高级字段写「未设置」（muted），空值的高级字段跳过；
 * 枚举取 optionLabels[值] ?? 值；布尔 'true' → 开启、'false' → 关闭；json 压成一行、超过 60 字截断加「…」；其余原样（list 已是逗号分隔）
 */
export function protocolSummary(schema: ProtocolSchema | undefined, node: Pick<NodeDetail, 'node_type' | 'server_port' | 'protocol_config'>): SummaryRow[] {
  const head: SummaryRow[] = [
    { label: '协议', value: protocolLabel(node.node_type) },
    node.server_port ? { label: '监听端口', value: String(node.server_port) } : { label: '监听端口', value: '未设置', muted: true },
  ]
  if (!schema || schema.node_type !== node.node_type) return head
  const fields = protocolFields(schema)
  const values = toFormValues(fields, node.protocol_config)
  const visible = visibleFields(fields, values)
  const rows: SummaryRow[] = [...head]
  for (const f of visible) {
    if (f.sensitive) {
      rows.push({ label: f.label, value: '不回显', muted: true, ...(f.hint ? { hint: f.hint } : {}) })
      continue
    }
    const raw = (values[f.path] ?? '').trim()
    if (!raw) {
      if (f.advanced) continue
      rows.push({ label: f.label, value: '未设置', muted: true, ...(f.hint ? { hint: f.hint } : {}) })
      continue
    }
    let value = raw
    if (f.kind === 'enum') value = f.optionLabels[raw] ?? raw
    else if (f.kind === 'boolean') value = raw === 'true' ? '开启' : raw === 'false' ? '关闭' : raw
    else if (f.kind === 'json') {
      try {
        value = JSON.stringify(JSON.parse(raw))
      } catch {
        value = raw.replace(/\s+/g, ' ')
      }
      if (value.length > 60) value = `${value.slice(0, 60)}…`
    }
    rows.push({ label: f.label, value, ...(f.hint ? { hint: f.hint } : {}) })
  }
  return rows
}
