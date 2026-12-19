import type { Json, MockContext, MockModule, MockResult } from '../types.ts'

// ---------------------------------------------------------------------------
// 订阅附加设置（settings），形状与 Go 一致。
// 订阅模板页只读列出「客户端 → 格式」（前端写死），后端没有模板接口。
// ---------------------------------------------------------------------------
const err = (status: number, code: string, message: string, fields?: Record<string, string>): MockResult => ({ status, body: { error: { code, message, ...(fields ? { fields } : {}) } } })
const reply = (ctx: MockContext, r: MockResult) => ctx.send(r.status, r.body)

type Decoded = { ok: true; body: Json } | { ok: false; result: MockResult }
async function decode(ctx: MockContext, shape: Record<string, 'boolean' | 'strings' | 'string' | 'int' | 'array'>): Promise<Decoded> {
  const bad = (message = '请求体不是合法的 JSON'): Decoded => ({ ok: false, result: err(400, 'bad_request', message) })
  const body = await ctx.body()
  if (!body) return bad()
  for (const k of Object.keys(body)) {
    if (!(k in shape)) return bad()
    const want = shape[k]!
    const v = body[k]
    if (want === 'boolean' && typeof v !== 'boolean') return bad(`字段 "${k}" 类型不正确`)
    if (want === 'string' && typeof v !== 'string') return bad(`字段 "${k}" 类型不正确`)
    if (want === 'int' && !(typeof v === 'number' && Number.isInteger(v))) return bad(`字段 "${k}" 类型不正确`)
    if (want === 'array' && !Array.isArray(v)) return bad(`字段 "${k}" 类型不正确`)
    if (want === 'strings' && (!Array.isArray(v) || v.some((x) => typeof x !== 'string'))) return bad(`字段 "${k}" 类型不正确`)
  }
  return { ok: true, body }
}

// 订阅导入限时与用户端共用（customer 侧的链接列表、开导入窗口、换链接都看它）
export const extras: { info_nodes: boolean; protocol_prefix: boolean; clash_fake_ip: boolean; clash_meta_dns: string; fetch_limit_per_hour: number; host_rewrites: Json[]; import_shortlink_url: string; import_telegram_url: string; import_guard: 'off' | 'first' | 'window'; import_guard_minutes: number } = {
  info_nodes: false,
  protocol_prefix: false,
  clash_fake_ip: false,
  clash_meta_dns: '',
  fetch_limit_per_hour: 60,
  host_rewrites: [],
  import_shortlink_url: '',
  import_telegram_url: '',
  import_guard: 'off',
  import_guard_minutes: 5,
}

// ---------------------------------------------------------------------------
// 订阅分流组（settings 键 subscription.rule_groups），整份替换；校验与文案照
// panel/internal/module/settings/service/subscription_rule_groups.go。缺省两组预置、都关着（新装）。
// ---------------------------------------------------------------------------
type RuleGroup = { preset: string; name: string; enabled: boolean; rules: string[]; exclude_countries: string[] }

// 与 Go 的缺省同条数同顺序；两条 IP 段换成文档保留地址（tests/reserved-addresses.test.ts 只许假数据用保留地址）
const CLAUDE_RULES = [
  'DOMAIN-SUFFIX,anthropic.com', 'DOMAIN-SUFFIX,claude.ai', 'DOMAIN-SUFFIX,claude.com', 'DOMAIN-SUFFIX,claudeusercontent.com',
  'DOMAIN-SUFFIX,clau.de', 'DOMAIN-SUFFIX,modelcontextprotocol.io', 'DOMAIN-SUFFIX,claudemcpclient.com', 'DOMAIN-SUFFIX,claudemcpcontent.com',
  'DOMAIN,anthropic.auth0.com', 'DOMAIN,anthropic-com.ghost.io', 'DOMAIN,servd-anthropic-website.b-cdn.net', 'DOMAIN,anthropic.com.cdn.cloudflare.net',
  'DOMAIN,cdn.usefathom.com', 'DOMAIN,cdn.growthbook.io', 'DOMAIN-SUFFIX,statsigapi.net', 'DOMAIN,browser-intake-us5-datadoghq.com',
  'DOMAIN,http-intake.logs.us5.datadoghq.com', 'IP-CIDR,192.0.2.0/24', 'IP-CIDR6,2001:db8::/32', 'IP-ASN,399358',
  'DOMAIN-SUFFIX,withpersona.com', 'DOMAIN-SUFFIX,frompersona.com', 'DOMAIN,maps.googleapis.com', 'DOMAIN,claude.googleapis.com',
]
const ANTIGRAVITY_RULES = [
  'DOMAIN-KEYWORD,antigravity', 'DOMAIN,cloudcode-pa.googleapis.com', 'DOMAIN,daily-cloudcode-pa.googleapis.com', 'DOMAIN,aicode.googleapis.com',
  'DOMAIN,cloudaicompanion.googleapis.com', 'DOMAIN,daily-cloudcode-pa.sandbox.googleapis.com', 'DOMAIN,autopush-cloudcode-pa.sandbox.googleapis.com',
]
let ruleGroups: RuleGroup[] = [
  { preset: 'claude', name: 'Claude', enabled: false, rules: [...CLAUDE_RULES], exclude_countries: ['HK'] },
  { preset: 'antigravity', name: 'Antigravity', enabled: false, rules: [...ANTIGRAVITY_RULES], exclude_countries: ['HK'] },
]

const RULE_TYPES = ['DOMAIN', 'DOMAIN-SUFFIX', 'DOMAIN-KEYWORD', 'IP-CIDR', 'IP-CIDR6', 'IP-ASN']
const RESERVED = ['direct', 'block', 'DIRECT', 'REJECT', 'REJECT-DROP', 'PASS', 'COMPATIBLE', 'GLOBAL', '节点选择', '自动选择', '故障转移', '流媒体', '专属协议']
const YAML_WORDS = ['true', 'false', 'yes', 'no', 'on', 'off', 'null', 'y', 'n']
const DOMAIN_RE = /^[a-z0-9_]([a-z0-9_-]{0,61}[a-z0-9_])?(\.[a-z0-9_]([a-z0-9_-]{0,61}[a-z0-9_])?)*$/
// eslint-disable-next-line no-control-regex
const CONTROL_RE = /[\u0000-\u001f\u007f-\u009f]/
const cut = (s: string, n: number) => ([...s].length <= n ? s : [...s].slice(0, n).join('') + '…')

/** 假后端只做 IPv4 网段的规范写法检查；IPv6 只看形状（真后端用 netip 规整） */
function ruleValue(kind: string, value: string): string | null {
  const v = value.toLowerCase()
  if (kind === 'DOMAIN' || kind === 'DOMAIN-SUFFIX') return v.length <= 253 && DOMAIN_RE.test(v) ? v : null
  if (kind === 'DOMAIN-KEYWORD') return /^[a-z0-9_.-]{1,64}$/.test(v) ? v : null
  if (kind === 'IP-ASN') return /^[1-9]\d{0,9}$/.test(value) && Number(value) <= 4294967295 ? value : null
  if (kind === 'IP-CIDR') {
    const m = /^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})\/(\d{1,2})$/.exec(value)
    if (!m) return null
    const parts = m.slice(1, 5).map(Number)
    const bits = Number(m[5])
    if (parts.some((p) => p > 255) || bits > 32) return null
    const n = ((parts[0]! << 24) | (parts[1]! << 16) | (parts[2]! << 8) | parts[3]!) >>> 0
    const mask = bits === 0 ? 0 : (~0 << (32 - bits)) >>> 0
    return (n & mask) >>> 0 === n ? value : null
  }
  if (kind === 'IP-CIDR6') return /^[0-9a-f:]+\/\d{1,3}$/.test(v) && v.includes(':') ? v : null
  return null
}

function normalizeRuleGroups(input: unknown): { ok: true; groups: RuleGroup[] } | { ok: false; fields: Record<string, string> } {
  const list = input as RuleGroup[]
  const bad = (k: string, m: string) => ({ ok: false as const, fields: { [k]: m } })
  if (list.length > 20) return bad('rule_groups', '分流组最多 20 组')
  const out: RuleGroup[] = []
  const presets = new Set<string>()
  const names = new Set<string>()
  for (const [i, g] of list.entries()) {
    const f = (n: string) => `rule_groups.${i}.${n}`
    if (g.preset !== '') {
      if (g.preset !== 'claude' && g.preset !== 'antigravity') return bad(f('preset'), '不认识的预置组')
      if (presets.has(g.preset)) return bad(f('preset'), '同一个预置组只能有一组')
      presets.add(g.preset)
    }
    const name = (g.name ?? '').trim()
    if (name === '') return bad(f('name'), '组名必填')
    if ([...name].length > 32) return bad(f('name'), '组名最多 32 个字')
    if (CONTROL_RE.test(name)) return bad(f('name'), '组名不能包含换行或控制字符')
    if (!/^\p{L}[\p{L}\p{N} _.-]*$/u.test(name) || YAML_WORDS.includes(name.toLowerCase())) {
      return bad(f('name'), '组名要以文字开头，只用文字、数字、空格和 - _ .，不能是 true、no、null 这类词')
    }
    if (RESERVED.some((r) => r.toLowerCase() === name.toLowerCase())) return bad(f('name'), `「${name}」是订阅里已有的组名或客户端内置策略，换一个`)
    if (names.has(name.toLowerCase())) return bad(f('name'), `组名重复：${name}`)
    names.add(name.toLowerCase())
    const rules: string[] = []
    for (const raw of g.rules ?? []) {
      const line = raw.trim()
      if (line === '') continue
      if ([...line].length > 300 || CONTROL_RE.test(line)) return bad(f('rules'), `规则太长或含控制字符：${cut(line, 40)}`)
      const at = line.indexOf(',')
      const kind = (at < 0 ? line : line.slice(0, at)).trim().toUpperCase()
      if (at < 0 || !RULE_TYPES.includes(kind)) return bad(f('rules'), `规则要写成「类型,值」，类型只能是 ${RULE_TYPES.join('、')}：${cut(line, 40)}`)
      const value = ruleValue(kind, line.slice(at + 1).trim())
      if (value === null) return bad(f('rules'), `${kind} 的值不对：${cut(line, 40)}`)
      const rule = `${kind},${value}`
      if (!rules.includes(rule)) rules.push(rule)
    }
    if (rules.length > 500) return bad(f('rules'), '每组最多 500 条规则')
    const countries: string[] = []
    for (const raw of g.exclude_countries ?? []) {
      const cc = raw.trim().toUpperCase()
      if (!/^[A-Z]{2}$/.test(cc)) return bad(f('exclude_countries'), `国家代码是两位字母，如 HK：${cut(raw, 10)}`)
      if (!countries.includes(cc)) countries.push(cc)
    }
    if (countries.length > 50) return bad(f('exclude_countries'), '排除的国家最多 50 个')
    out.push({ preset: g.preset, name, enabled: g.enabled === true, rules, exclude_countries: countries })
  }
  return { ok: true, groups: out }
}

// 不活跃暂停策略（12-08，subscription handler/inactivity.go 同形）；would_pause 是假数
const inactivity = { enabled: false, days: 15, threshold_mb: 100 }
function inactivityBody(ctx: MockContext, p: typeof inactivity): boolean {
  const days = Number(p.days)
  const mb = Number(p.threshold_mb)
  const fields: Record<string, string> = {}
  if (!Number.isInteger(days) || days < 7 || days > 90) fields.days = '天数需在 7 到 90 之间'
  if (!Number.isInteger(mb) || mb < 1 || mb > 102400) fields.threshold_mb = '流量门槛需在 1 到 102400 MB 之间'
  if (typeof p.enabled !== 'boolean') fields.enabled = '须为 true 或 false'
  if (Object.keys(fields).length > 0) {
    reply(ctx, err(422, 'validation_failed', '请求参数校验未通过', fields))
    return false
  }
  return true
}
const wouldPause = (p: typeof inactivity) => Math.max(0, Math.round(40 - p.days + p.threshold_mb / 50))

export const subscriptionModule: MockModule = {
  routes: {
    'GET /v1/subscription-inactivity': (ctx) => {
      ctx.send(200, { ...inactivity, would_pause: wouldPause(inactivity) })
    },
    'PUT /v1/subscription-inactivity': async (ctx) => {
      const b = (await ctx.body()) as typeof inactivity | null
      if (!b) return reply(ctx, err(400, 'bad_request', '请求体不是合法的 JSON'))
      if (!inactivityBody(ctx, b)) return
      Object.assign(inactivity, { enabled: b.enabled, days: Number(b.days), threshold_mb: Number(b.threshold_mb) })
      ctx.send(200, { ...inactivity, would_pause: wouldPause(inactivity) })
    },
    'POST /v1/subscription-inactivity/preview': async (ctx) => {
      const b = (await ctx.body()) as typeof inactivity | null
      if (!b) return reply(ctx, err(400, 'bad_request', '请求体不是合法的 JSON'))
      if (!inactivityBody(ctx, b)) return
      ctx.send(200, { enabled: b.enabled, days: Number(b.days), threshold_mb: Number(b.threshold_mb), would_pause: wouldPause(b) })
    },
    'GET /v1/settings/subscription/rule-groups': (ctx) => {
      ctx.send(200, { rule_groups: ruleGroups })
    },
    'POST /v1/settings/subscription/rule-groups': async (ctx) => {
      const d = await decode(ctx, { rule_groups: 'array' })
      if (!d.ok) return reply(ctx, d.result)
      if (d.body.rule_groups === undefined) {
        return reply(ctx, err(422, 'validation_failed', '请求参数校验未通过', { rule_groups: '缺少分流组列表' }))
      }
      const n = normalizeRuleGroups(d.body.rule_groups)
      if (!n.ok) return reply(ctx, err(422, 'validation_failed', '请求参数校验未通过', n.fields))
      ruleGroups = n.groups
      ctx.send(200, { rule_groups: ruleGroups })
    },
    'GET /v1/settings/subscription': (ctx) => {
      ctx.send(200, { ...extras })
    },
    'POST /v1/settings/subscription': async (ctx) => {
      const d = await decode(ctx, { info_nodes: 'boolean', protocol_prefix: 'boolean', clash_fake_ip: 'boolean', clash_meta_dns: 'string', fetch_limit_per_hour: 'int', host_rewrites: 'array', import_shortlink_url: 'string', import_telegram_url: 'string', import_guard: 'string', import_guard_minutes: 'int' })
      if (!d.ok) return reply(ctx, d.result)
      const b = d.body
      // 先校验完再改状态，4xx 时内存里的设置保持原样
      if (b.fetch_limit_per_hour !== undefined) {
        const n = b.fetch_limit_per_hour as number
        if (n < 1 || n > 10000) {
          return reply(ctx, err(422, 'validation_failed', '请求参数校验未通过', { fetch_limit_per_hour: '每小时拉取上限要在 1 到 10000 之间' }))
        }
      }
      // 同 Go settings 的 SetSubscriptionExtras：模式三选一，分钟 1–60
      if (b.import_guard !== undefined && !['off', 'first', 'window'].includes(b.import_guard as string)) {
        return reply(ctx, err(422, 'validation_failed', '请求参数校验未通过', { import_guard: '导入限时只能选不限、导入一次后失效或限时导入' }))
      }
      if (b.import_guard_minutes !== undefined) {
        const n = b.import_guard_minutes as number
        if (n < 1 || n > 60) {
          return reply(ctx, err(422, 'validation_failed', '请求参数校验未通过', { import_guard_minutes: '导入时限要在 1 到 60 分钟之间' }))
        }
      }
      // 同 Go settings 的 normalizeClashMetaDNS 的几条常见错误（文案同字）；YAML 解析与重新整理格式只在真后端做
      let metaDNS: string | undefined
      if (b.clash_meta_dns !== undefined) {
        metaDNS = (b.clash_meta_dns as string).replace(/\r\n/g, '\n').replace(/^\n+|\n+$/g, '')
        if (metaDNS.trim() === '') metaDNS = ''
        const bad = (msg: string) => reply(ctx, err(422, 'validation_failed', '请求参数校验未通过', { clash_meta_dns: msg }))
        if (metaDNS.includes('\t')) return bad('YAML 不能用 Tab 缩进，请改成空格')
        if (/^dns:\s*$/m.test(metaDNS)) return bad('不要写 dns: 这一行，直接写它下面的键')
        if (metaDNS !== '' && !/(^|[{,\s])nameserver\s*:/.test(metaDNS)) return bad('必须写 nameserver（不写时部分客户端会改用明文的境外 DNS）')
        if (metaDNS !== '' && !/(^|[{,\s])proxy-server-nameserver\s*:/.test(metaDNS)) return bad('必须写 proxy-server-nameserver（节点域名用它解析）')
      }
      let shortlink: string | undefined
      if (b.import_shortlink_url !== undefined) {
        shortlink = (b.import_shortlink_url as string).trim()
        if (shortlink !== '' && !/^https:\/\/[^\s?#"'<>\\@]+$/.test(shortlink)) {
          return reply(ctx, err(422, 'validation_failed', '请求参数校验未通过', { import_shortlink_url: '要填 https:// 开头的网址，不带 ? 和 #' }))
        }
      }
      const telegram = b.import_telegram_url === undefined ? undefined : normalizeTelegram(b.import_telegram_url as string)
      if (telegram === null) {
        return reply(ctx, err(422, 'validation_failed', '请求参数校验未通过', { import_telegram_url: '要填 https://t.me/ 开头的群链接，最多 200 个字符' }))
      }
      // 同 Go settings 的 validateHostRewrites：同一个地址在同一种客户端上只能有一条启用的替换
      if (b.host_rewrites !== undefined) {
        const used = new Set<string>()
        for (const r of b.host_rewrites as { find?: unknown; formats?: unknown; enabled?: unknown }[]) {
          if (r.enabled !== true || !Array.isArray(r.formats)) continue
          for (const f of new Set(r.formats)) {
            const key = `${String(r.find)}|${String(f)}`
            if (used.has(key)) return reply(ctx, err(422, 'validation_failed', '请求参数校验未通过', { host_rewrites: `同一个地址在同一种客户端上只能有一条启用的替换：${String(r.find)}` }))
            used.add(key)
          }
        }
      }
      if (shortlink !== undefined) extras.import_shortlink_url = shortlink
      if (telegram !== undefined) extras.import_telegram_url = telegram
      if (b.host_rewrites !== undefined) extras.host_rewrites = b.host_rewrites as Json[]
      if (b.info_nodes !== undefined) extras.info_nodes = b.info_nodes as boolean
      if (b.protocol_prefix !== undefined) extras.protocol_prefix = b.protocol_prefix as boolean
      if (b.clash_fake_ip !== undefined) extras.clash_fake_ip = b.clash_fake_ip as boolean
      if (metaDNS !== undefined) extras.clash_meta_dns = metaDNS
      if (b.fetch_limit_per_hour !== undefined) extras.fetch_limit_per_hour =b.fetch_limit_per_hour as number
      if (b.import_guard !== undefined) extras.import_guard = b.import_guard as 'off' | 'first' | 'window'
      if (b.import_guard_minutes !== undefined) extras.import_guard_minutes = b.import_guard_minutes as number
      ctx.send(200, { ...extras })
    },
  },
}

// normalizeTelegram 同 Go 的 tglink.Normalize：空串 = 不显示；只收 https://t.me/… 或 https://telegram.me/…，不合法回 null
function normalizeTelegram(raw: string): string | null {
  const v = raw.trim()
  if (v === '') return ''
  if (v.length > 200) return null
  const [, rawHost, path] = /^https:\/\/([^/?#@:]+)\/([A-Za-z0-9_+/-]+)$/.exec(v) ?? []
  if (rawHost === undefined || path === undefined) return null
  const host = rawHost.toLowerCase()
  if (host !== 't.me' && host !== 'telegram.me') return null
  return `https://${host}/${path}`
}
