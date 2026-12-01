// 分流规则审计：GET v1/guard/audit-rules。只有审计名、命中次数与命中最多的订阅（带主人账号），没有访问目标。
import { useQuery } from '@tanstack/react-query'
import { z } from 'zod'
import { useApi } from '../../../shell/runtime'
import { SK } from './queries'

export const auditRulesResponse = z.object({
  days: z.number(),
  rules: z.array(
    z.object({
      name: z.string(),
      hits: z.number(),
      subs: z.number(),
      top: z.array(z.object({ subscription_id: z.string(), label: z.string(), user_id: z.string(), email: z.string(), hits: z.number() })),
    }),
  ),
})

/** 时间范围（UTC 日，含今天）；后端收 1–90（日汇总保留 90 天） */
export const AUDIT_RULE_RANGES = [
  { value: '1', label: '今天' },
  { value: '7', label: '近 7 天' },
  { value: '30', label: '近 30 天' },
  { value: '90', label: '近 90 天' },
] as const
export type AuditRuleRange = (typeof AUDIT_RULE_RANGES)[number]['value']

export function useAuditRules(days: AuditRuleRange) {
  const api = useApi()
  return useQuery({
    queryKey: [...SK, 'audit-rules', days],
    queryFn: ({ signal }) => api.get('v1/guard/audit-rules', auditRulesResponse, { query: { days }, signal }),
    placeholderData: (prev) => prev,
  })
}
