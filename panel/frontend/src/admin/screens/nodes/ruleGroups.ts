import { z } from 'zod'

// 订阅分流组（GET/POST v1/settings/subscription/rule-groups，settings 键 subscription.rule_groups）：
// 每组是订阅里的一个手选策略组加一串规则。整份替换；关着的组在任何订阅里都不出现。
// 形状与校验照 panel/internal/module/settings/service/subscription_rule_groups.go。

export const ruleGroupSchema = z.object({
  /** 预置组的标识（claude、antigravity），自建的组为空串 */
  preset: z.string(),
  name: z.string(),
  enabled: z.boolean(),
  rules: z.array(z.string()),
  exclude_countries: z.array(z.string()),
})
export type RuleGroup = z.output<typeof ruleGroupSchema>

export const ruleGroupsResponseSchema = z.object({ rule_groups: z.array(ruleGroupSchema) })

/** 上限，与后端 subscription_rule_groups.go 一致 */
export const MAX_RULE_GROUPS = 20
export const MAX_RULE_GROUP_NAME = 32

/** 规则可用的类型，与后端 SubscriptionRuleTypes 一致 */
export const RULE_TYPES = ['DOMAIN', 'DOMAIN-SUFFIX', 'DOMAIN-KEYWORD', 'IP-CIDR', 'IP-CIDR6', 'IP-ASN'] as const

/** 一组的编辑稿：规则是一行一条的原文，排除的国家是逗号或空格分隔的原文 */
export interface RuleGroupDraft {
  /** 列表里的稳定键（新加的组还没有名字） */
  key: string
  preset: string
  name: string
  enabled: boolean
  rules: string
  countries: string
}

let seq = 0
const nextKey = () => `g${++seq}`

export function draftFrom(g: RuleGroup): RuleGroupDraft {
  return { key: nextKey(), preset: g.preset, name: g.name, enabled: g.enabled, rules: g.rules.join('\n'), countries: g.exclude_countries.join(', ') }
}

/** 新加一组：关着，缺省排除香港出口（与预置组同口径） */
export function newDraft(): RuleGroupDraft {
  return { key: nextKey(), preset: '', name: '', enabled: false, rules: '', countries: 'HK' }
}

export function splitRules(text: string): string[] {
  return text
    .split(/\r?\n/)
    .map((l) => l.trim())
    .filter((l) => l !== '')
}

export function splitCountries(text: string): string[] {
  return text
    .split(/[\s,，、]+/)
    .map((c) => c.trim().toUpperCase())
    .filter((c) => c !== '')
}

export function groupFrom(d: RuleGroupDraft): RuleGroup {
  return { preset: d.preset, name: d.name.trim(), enabled: d.enabled, rules: splitRules(d.rules), exclude_countries: splitCountries(d.countries) }
}

/**
 * 提交前的本地检查，键与后端 fields 一致（rule_groups.<序号>.<字段>）、文案同字；规则写法、保留组名等完整校验在后端。
 * 返回空对象表示可以提交。
 */
export function checkDrafts(drafts: readonly RuleGroupDraft[]): Record<string, string> {
  const errors: Record<string, string> = {}
  if (drafts.length > MAX_RULE_GROUPS) errors.rule_groups = `分流组最多 ${MAX_RULE_GROUPS} 组`
  const seen = new Set<string>()
  drafts.forEach((d, i) => {
    const name = d.name.trim()
    const key = `rule_groups.${i}.name`
    if (name === '') errors[key] = '组名必填'
    else if ([...name].length > MAX_RULE_GROUP_NAME) errors[key] = `组名最多 ${MAX_RULE_GROUP_NAME} 个字`
    else if (seen.has(name.toLowerCase())) errors[key] = `组名重复：${name}`
    seen.add(name.toLowerCase())
    const bad = splitCountries(d.countries).find((c) => !/^[A-Z]{2}$/.test(c))
    if (bad !== undefined) errors[`rule_groups.${i}.exclude_countries`] = `国家代码是两位字母，如 HK：${bad}`
  })
  return errors
}

/** 编辑稿按要提交的样子（拆行、去空行、国家大写）与已保存的值比，有没有改动 */
export function draftsChanged(drafts: readonly RuleGroupDraft[], saved: readonly RuleGroup[]): boolean {
  return JSON.stringify(drafts.map(groupFrom)) !== JSON.stringify(saved)
}

/** 预置组的说明：它们另带改不了的特殊规则 */
export function presetNote(preset: string): string | null {
  if (preset === 'claude') return '预置组：另带改不了的浏览器例外（Chrome、Safari 打开 claude.com 走节点选择）。'
  if (preset === 'antigravity') return '预置组：另带改不了的兜底规则 *cloudcode*.googleapis.com（Clash Meta 里按关键字 cloudcode 匹配）。'
  return null
}
