import { z } from 'zod'

// 流量统计三个接口的形状：仪表盘「流量」卡与节点详情「流量统计」共用。

// 合计可能超过 2^53，字节一律是十进制字符串，不收 JSON number
const decimalBytes = z.string().regex(/^\d+$/)
const bytes = { upload_bytes: decimalBytes, download_bytes: decimalBytes, total_bytes: decimalBytes }
// from、to 是站点时区的日期，首尾都含；since 是还留着数据的最早一天
const range = {
  period: z.enum(['today', '7d', 'month', 'last_month', 'all', 'custom']),
  from: z.string(),
  to: z.string(),
  since: z.string().nullable(),
}

/** GET v1/dashboard/traffic/nodes */
export const nodeTrafficSchema = z.object({
  ...range,
  ...bytes,
  unit: z.enum(['hour', 'day', 'month']),
  points: z.array(z.object({ at: z.string(), ...bytes })),
  items: z.array(z.object({ node_id: z.string(), name: z.string(), display_name: z.string().nullable(), country_code: z.string().nullable(), deleted: z.boolean(), ...bytes })),
})
/** GET v1/dashboard/traffic/users：只有脱敏邮箱，也不得用别处已加载的对象补回完整邮箱 */
export const userTrafficSchema = z.object({
  ...range,
  ...bytes,
  items: z.array(z.object({ user_id: z.string(), email_masked: z.string(), subscription_count: z.number().int().nonnegative(), ...bytes })),
})
/** GET v1/dashboard/traffic/sites：来自访问留证，只有人次没有字节。每份订阅每天算一次；外层 users 是每天有访问记录的订阅数之和 */
export const siteTrafficSchema = z.object({
  ...range,
  enabled: z.boolean(),
  users: z.number().int().nonnegative(),
  items: z.array(z.object({ site: z.string(), users: z.number().int().positive() })),
})
export type NodeTraffic = z.output<typeof nodeTrafficSchema>
