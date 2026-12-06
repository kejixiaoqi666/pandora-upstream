import { useQuery } from '@tanstack/react-query'
import { z } from 'zod'
import { formatBytes, formatMoney } from '../../../core/format'
import { useApi } from '../../../shell/runtime'
import { parseAmount, TIERS, yuanText, type TierKey } from '../plans/model'

// ---------------------------------------------------------------------------
// 独立节点商品（后台）：一个商品 = 一个节点，用户在用户端买了加进自己的订阅线路。
// 价格只有月 / 季 / 半年 / 年四档（和订阅套餐一样），改价由后端归档旧档、新建一档。
// ---------------------------------------------------------------------------
export const productPriceSchema = z.object({
  id: z.string(),
  interval: z.string(),
  interval_count: z.number(),
  amount: z.number(),
  status: z.enum(['active', 'archived']),
})

export const productSchema = z.object({
  id: z.string(),
  plan_id: z.string().nullable(),
  node_id: z.string(),
  node_name: z.string(),
  node_live: z.boolean(),
  name: z.string(),
  description: z.string(),
  status: z.enum(['active', 'archived']),
  allow_new_purchase: z.boolean(),
  allow_renewal: z.boolean(),
  sort_order: z.number(),
  row_version: z.number(),
  created_at: z.string(),
  /** 每月流量（字节），这个节点单独计、按购买日每月清零；null = 不限（00183） */
  traffic_bytes: z.number().nullable(),
  prices: z.array(productPriceSchema),
})
export type Product = z.output<typeof productSchema>
export const productListSchema = z.object({ products: z.array(productSchema) })

export const PRODUCT_NAME_MAX = 120
export const PRODUCT_DESC_MAX = 1000

const GIB = 1024 ** 3
/** 新建商品缺省每月 100 GB（用户 2026-12-02 定「100G的」），与后端 DefaultNodeTraffic 同口径 */
export const DEFAULT_TRAFFIC_GB = 100
/** 每月流量上限 100 TB，与后端 nodeTrafficMax 同口径 */
export const TRAFFIC_GB_MAX = 102400

/** 列表与详情里的每月流量：「每月 100 GB」；不限写「流量不限」 */
export function trafficText(bytes: number | null): string {
  return bytes === null ? '流量不限' : `每月 ${formatBytes(bytes)}`
}

const PK = ['admin', 'node-products'] as const

export function useProducts(planId?: string) {
  const api = useApi()
  return useQuery({
    queryKey: [...PK, 'list', planId ?? null],
    queryFn: ({ signal }) => api.get('v1/node-products', productListSchema, { signal }).then((d) => ({ products: planId ? d.products.filter((p) => p.plan_id === planId) : d.products })),
  })
}

export { PK as PRODUCT_KEY }

export interface ProductForm {
  nodeId: string
  name: string
  description: string
  allowNew: boolean
  allowRenewal: boolean
  sortOrder: string
  /** 每月流量（GB 的整数文本），0 = 不限 */
  trafficGb: string
  /** 每档价格（元的文本），空串表示不开这一档 */
  tiers: Record<TierKey, string>
}

export function emptyProductForm(): ProductForm {
  return { nodeId: '', name: '', description: '', allowNew: true, allowRenewal: true, sortOrder: '0', trafficGb: String(DEFAULT_TRAFFIC_GB), tiers: { 'month:1': '', 'month:3': '', 'month:6': '', 'year:1': '', 'year:2': '', 'year:3': '' } }
}

export function productFormFrom(p: Product): ProductForm {
  const f = emptyProductForm()
  f.nodeId = p.node_id
  f.name = p.name
  f.description = p.description
  f.allowNew = p.allow_new_purchase
  f.allowRenewal = p.allow_renewal
  f.sortOrder = String(p.sort_order)
  f.trafficGb = p.traffic_bytes === null ? '0' : String(Math.round(p.traffic_bytes / GIB))
  for (const pr of p.prices) {
    if (pr.status !== 'active') continue
    const t = TIERS.find((x) => x.interval === pr.interval && x.count === pr.interval_count)
    if (t) f.tiers[t.key] = yuanText(pr.amount)
  }
  return f
}

/** 表单校验：返回字段错误；没有错误为空对象。创建时要选节点，编辑时节点不可改 */
export function productFormErrors(f: ProductForm, creating: boolean): Record<string, string> {
  const errors: Record<string, string> = {}
  if (creating && !f.nodeId) errors.node_id = '请选一个节点'
  const name = [...f.name.trim()].length
  if (name < 1 || name > PRODUCT_NAME_MAX) errors.name = `名称是 1 到 ${PRODUCT_NAME_MAX} 个字`
  if ([...f.description.trim()].length > PRODUCT_DESC_MAX) errors.description = `说明最多 ${PRODUCT_DESC_MAX} 个字`
  if (!/^-?\d{1,6}$/.test(f.sortOrder.trim())) errors.sort_order = '排序是整数，小的在前'
  const gb = f.trafficGb.trim()
  if (!/^\d{1,6}$/.test(gb) || Number(gb) > TRAFFIC_GB_MAX) errors.traffic_bytes = `每月流量是 1 到 ${TRAFFIC_GB_MAX} GB 的整数，填 0 表示不限`
  let any = false
  for (const t of TIERS) {
    const text = f.tiers[t.key].trim()
    if (text === '') continue
    any = true
    const cents = parseAmount(text)
    if (cents === null || cents <= 0) errors[`price_${t.key}`] = '价格要大于 0，最多两位小数'
  }
  if (!any) errors.prices = '至少开一档价格'
  return errors
}

function priceBody(f: ProductForm) {
  const out: { interval: string; interval_count: number; amount: number }[] = []
  for (const t of TIERS) {
    const text = f.tiers[t.key].trim()
    if (text === '') continue
    out.push({ interval: t.interval, interval_count: t.count, amount: parseAmount(text) ?? 0 })
  }
  return out
}

/** 不给 planId 就是不挂套餐的商品（节点页「独立节点商品」里新建）：不带 plan_id，后端按空处理 */
export function createProductBody(f: ProductForm, planId?: string) {
  return {
    ...(planId ? { plan_id: planId } : {}),
    node_id: f.nodeId,
    name: f.name.trim(),
    description: f.description.trim(),
    allow_new_purchase: f.allowNew,
    allow_renewal: f.allowRenewal,
    sort_order: Number(f.sortOrder.trim()),
    traffic_bytes: Number(f.trafficGb.trim()) * GIB,
    prices: priceBody(f),
  }
}

export function patchProductBody(f: ProductForm, rowVersion: number) {
  return {
    row_version: rowVersion,
    name: f.name.trim(),
    description: f.description.trim(),
    allow_new_purchase: f.allowNew,
    allow_renewal: f.allowRenewal,
    sort_order: Number(f.sortOrder.trim()),
    traffic_bytes: Number(f.trafficGb.trim()) * GIB,
    prices: priceBody(f),
  }
}

/** 列表里价格档的小标签：在售的每档一枚，没有写「未定价」 */
export function productPriceChips(p: Pick<Product, 'prices'>): string[] {
  const chips = TIERS.flatMap((t) => {
    const pr = p.prices.find((x) => x.status === 'active' && x.interval === t.interval && x.interval_count === t.count)
    return pr ? [`${t.short === '半年' ? '半年付' : `${t.short}付`} ${formatMoney(pr.amount)}`] : []
  })
  return chips.length ? chips : ['未定价']
}

export interface ProductState {
  label: string
  tone: 'ok' | 'warn' | 'neutral'
}

/** 商品名旁的状态标签（12-06 减法：正常在售不写，只标例外，与套餐列表同一口径）：已下架 / 节点不可售 / 停售 / 暂停新购 / 暂停续费 */
export function productState(p: Pick<Product, 'status' | 'node_live' | 'allow_new_purchase' | 'allow_renewal'>): ProductState | null {
  if (p.status === 'archived') return { label: '已下架', tone: 'neutral' }
  if (!p.node_live) return { label: '节点不可售', tone: 'warn' }
  if (!p.allow_new_purchase && !p.allow_renewal) return { label: '停售', tone: 'warn' }
  if (!p.allow_new_purchase) return { label: '暂停新购', tone: 'warn' }
  if (!p.allow_renewal) return { label: '暂停续费', tone: 'warn' }
  return null
}

/**
 * 套餐列表「独立节点」页签的搜索与状态筛选（与套餐共用一条筛选条，12-06）：
 * q 搜商品名与节点名（不分大小写）；status 只认 all，其余一律按「在用」只留没下架的。
 */
export function filterProducts<P extends Pick<Product, 'name' | 'node_name' | 'status'>>(list: readonly P[], f: { q: string; status: string }): P[] {
  const q = f.q.trim().toLowerCase()
  return list.filter((p) => (f.status === 'all' || p.status !== 'archived') && (!q || p.name.toLowerCase().includes(q) || p.node_name.toLowerCase().includes(q)))
}

/** 同一范围（同一套餐，或都不挂套餐）里已有在售商品的节点不再给选；下架的不占。与库里两条部分唯一索引同口径（迁移 00114） */
export function sellableNodes<N extends { id: string; serving_status: string; allow_standalone_sale: boolean }>(nodes: readonly N[], products: readonly Product[], planId?: string): N[] {
  const scope = planId ?? null
  const taken = new Set(products.filter((p) => p.status === 'active' && p.plan_id === scope).map((p) => p.node_id))
  return nodes.filter((n) => n.allow_standalone_sale && n.serving_status !== 'retired' && !taken.has(n.id))
}
