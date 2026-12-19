import type { MockModule } from '../types.ts'

// 客户端识别规则（GET/POST v1/settings/order-source），校验与文案同 settings/service/order_source.go
interface Rule {
  name: string
  keyword: string
}

let rules: Rule[] = [
  { name: 'Clash Verge', keyword: 'clash-verge' },
  { name: 'Shadowrocket', keyword: 'shadowrocket' },
]

// eslint-disable-next-line no-control-regex -- 就是要找控制字符
const CONTROL = /[\u0000-\u001f\u007f]/

function validate(list: Rule[]): Record<string, string> {
  const fields: Record<string, string> = {}
  if (list.length > 50) fields.client_ua_rules = '客户端识别规则最多 50 条'
  const seen = new Set<string>()
  list.forEach((r, i) => {
    const p = `client_ua_rules.${i}`
    const n = [...r.name].length
    if (n === 0) fields[`${p}.name`] = '名称必填'
    else if (n > 32) fields[`${p}.name`] = '名称最多 32 个字'
    else if (CONTROL.test(r.name)) fields[`${p}.name`] = '名称里不能有控制字符'
    const k = r.keyword.toLowerCase()
    const m = [...r.keyword].length
    if (m < 2) fields[`${p}.keyword`] = 'UA 关键字至少 2 个字'
    else if (m > 64) fields[`${p}.keyword`] = 'UA 关键字最多 64 个字'
    else if (CONTROL.test(r.keyword)) fields[`${p}.keyword`] = 'UA 关键字里不能有控制字符'
    else if (seen.has(k)) fields[`${p}.keyword`] = 'UA 关键字重复了'
    seen.add(k)
  })
  return fields
}

export const orderSourceSettings: MockModule = {
  routes: {
    'GET /v1/settings/order-source': (ctx) => {
      ctx.send(200, { client_ua_rules: rules })
    },
    'POST /v1/settings/order-source': async (ctx) => {
      const body = await ctx.body()
      if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      const extra = Object.keys(body).find((k) => k !== 'client_ua_rules')
      if (extra) return ctx.fail(400, 'bad_request', `请求体包含未知字段 "${extra}"`)
      const raw = body.client_ua_rules
      if (!Array.isArray(raw)) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { client_ua_rules: '必填' })
      const nested = raw.flatMap((r) => Object.keys((r ?? {}) as object)).find((k) => k !== 'name' && k !== 'keyword')
      if (nested) return ctx.fail(400, 'bad_request', `请求体包含未知字段 "${nested}"`)
      const next = raw.map((r) => {
        const o = (r ?? {}) as Record<string, unknown>
        return { name: String(o.name ?? '').trim(), keyword: String(o.keyword ?? '').trim() }
      })
      const fields = validate(next)
      if (Object.keys(fields).length) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', fields)
      rules = next
      ctx.send(200, { client_ua_rules: rules })
    },
  },
}
