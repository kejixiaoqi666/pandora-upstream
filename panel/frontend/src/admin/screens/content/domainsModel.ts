import { z } from 'zod'

// 域名分工：官网域名（站点设置里的主域名）、订阅域名（订阅下发里的分组）、通信域名（安装下载）、支付域名（支付回调前缀）。
// 四类都能在这里改：官网、通信、支付各一个输入框；订阅只有一个分组、一个域名时也能直接改，多分组或多域名去订阅下发页管理。

export const domainsSchema = z.object({
  node: z.object({
    /** 当前生效的通信域名（不带末尾 /） */
    url: z.string(),
    /** 后台存的；空 = 在用安装时的地址 */
    stored: z.string(),
    /** 安装时的地址（配置的 public_base_url） */
    fallback: z.string(),
  }),
  /** 节点通道的传输优先序：grpc / websocket / https 的一个排列，第一个是主用通道（节点下次建流时生效） */
  transport_order: z.array(z.enum(['grpc', 'websocket', 'https'])),
})

export type NodeTransport = 'grpc' | 'websocket' | 'https'

/** 三条通道的显示名与一句话说明（与后端 settings 的 node.transport_order 同名） */
export const NODE_TRANSPORTS: readonly { value: NodeTransport; label: string; hint: string }[] = [
  { value: 'grpc', label: 'gRPC（9443，直连）', hint: '缺省主用；开销最小，不能过 CDN' },
  { value: 'websocket', label: 'WebSocket（9444）', hint: '可经 Cloudflare 等 CDN 代理，证书与鉴权在内层' },
  { value: 'https', label: 'HTTPS 长轮询（9444，直连）', hint: '最保守，只在前两条都不通时兜底' },
]

/** 把主用通道换成 primary，其余两条按缺省顺序跟在后面 */
export function transportOrderWithPrimary(primary: NodeTransport): NodeTransport[] {
  return [primary, ...NODE_TRANSPORTS.map((t) => t.value).filter((t) => t !== primary)]
}

/** 订阅域名接口里这里用到的部分：各组与各组的域名基址（整份 PUT 时要原样带回其余字段） */
export const subscriptionHostsSchema = z.object({
  groups: z.array(
    z.object({
      id: z.string(),
      name: z.string(),
      is_default: z.boolean(),
      is_reseller: z.boolean(),
      domains: z.array(z.object({ base_url: z.string(), weight: z.number().int() })),
      user_group_ids: z.array(z.string()),
    }),
  ),
})
export type SubscriptionGroups = z.output<typeof subscriptionHostsSchema>['groups']

/** 支付回调地址前缀（GET/PUT v1/payment-settings）：空 = 用官网域名 */
export const paymentBaseSchema = z.object({
  notify_base_url: z.string(),
  effective_base: z.string(),
  public_base_url: z.string(),
})

/** 订阅域名能不能在这里直接改：没有分组，或只有一个分组且至多一个域名（分销专用组不在这里改）；返回当前基址（没有为空串） */
export function simpleSubscription(groups: SubscriptionGroups): { editable: boolean; baseUrl: string } {
  if (groups.length === 0) return { editable: true, baseUrl: '' }
  if (groups.some((g) => g.is_reseller)) return { editable: false, baseUrl: '' }
  const only = groups.length === 1 ? groups[0] : undefined
  if (only && only.domains.length <= 1) return { editable: true, baseUrl: only.domains[0]?.base_url ?? '' }
  return { editable: false, baseUrl: '' }
}

/** 把唯一的一个域名改成 baseUrl（空串 = 清掉，订阅回到沿用官网域名）后的整份 PUT 内容；没有分组时建一个默认组 */
export function subscriptionSaveBody(groups: SubscriptionGroups, baseUrl: string) {
  const domains = baseUrl ? [{ base_url: baseUrl, weight: groups[0]?.domains[0]?.weight ?? 100 }] : []
  if (groups.length === 0) return { groups: domains.length ? [{ name: '默认', is_default: true, is_reseller: false, domains, user_group_ids: [] as string[] }] : [] }
  const g = groups[0]
  if (!g) return { groups: [] }
  return { groups: [{ name: g.name, is_default: g.is_default, is_reseller: g.is_reseller, domains, user_group_ids: g.user_group_ids }] }
}

/** 取地址里的主机名（小写、去协议与端口）；取不出来为空 */
export function hostOf(url: string): string {
  const v = url.trim().replace(/^[a-z]+:\/\//i, '')
  const end = v.search(/[/?#]/)
  const hostPort = end < 0 ? v : v.slice(0, end)
  return hostPort.replace(/:\d+$/, '').replace(/\.$/, '').toLowerCase()
}

/** 订阅域名：各组域名去重后的主机名，按出现顺序；没有登记返回空数组（订阅链接用官网域名） */
export function subscriptionHosts(groups: { domains: { base_url: string }[] }[]): string[] {
  const out: string[] = []
  for (const g of groups) {
    for (const d of g.domains) {
      const h = hostOf(d.base_url)
      if (h && !out.includes(h)) out.push(h)
    }
  }
  return out
}

export interface DomainRoles {
  site: string
  subscription: string[]
  node: string
  payment: string
  /** 四类是不是同一个域名：是的话分工没有区别 */
  same: boolean
}

/** 四类域名的汇总；subscription 为空时订阅沿用官网域名；payUrl 为空时支付回调沿用官网域名 */
export function domainRoles(siteUrl: string, subHosts: readonly string[], nodeUrl: string, payUrl = ''): DomainRoles {
  const site = hostOf(siteUrl)
  const node = hostOf(nodeUrl)
  const payment = hostOf(payUrl) || site
  const subscription = subHosts.length > 0 ? [...subHosts] : site ? [site] : []
  const same = subscription.every((h) => h === site) && node === site && payment === site
  return { site, subscription, node, payment, same }
}

/** 域名输入的本地校验（通信、官网、支付三个输入框共用），口径同后端（只收 https 的 scheme://host[:port]，开发环境后端也收 http）；空串合法（恢复安装时的地址） */
export function nodeUrlProblem(raw: string): string | undefined {
  const v = raw.trim()
  if (v === '') return undefined
  if (v.length > 200 || /[\s?#]/.test(v)) return '请填写完整的地址，如 https://node.example.com，不带路径和查询串'
  let u: URL
  try {
    u = new URL(v)
  } catch {
    return '请填写完整的地址，如 https://node.example.com，不带路径和查询串'
  }
  if (u.protocol !== 'https:' && u.protocol !== 'http:') return '请填写完整的地址，如 https://node.example.com，不带路径和查询串'
  if (u.username || u.password || (u.pathname !== '/' && u.pathname !== '')) return '请填写完整的地址，如 https://node.example.com，不带路径和查询串'
  return undefined
}
