import { describe, expect, it } from 'vitest'
import { checkDrafts, draftFrom, draftsChanged, groupFrom, newDraft, type RuleGroup } from './rule-groups'

const claude: RuleGroup = { preset: 'claude', name: 'Claude', enabled: false, rules: ['DOMAIN-SUFFIX,claude.ai', 'IP-ASN,399358'], exclude_countries: ['HK'] }

describe('分流组编辑稿', () => {
  it('来回转换不变，没改不算改动', () => {
    const d = draftFrom(claude)
    expect(d.rules).toBe('DOMAIN-SUFFIX,claude.ai\nIP-ASN,399358')
    expect(d.countries).toBe('HK')
    expect(groupFrom(d)).toEqual(claude)
    expect(draftsChanged([d], [claude])).toBe(false)
    expect(draftsChanged([{ ...d, enabled: true }], [claude])).toBe(true)
  })

  it('规则按行拆、去空行，国家按逗号空格拆并大写', () => {
    const g = groupFrom({ ...newDraft(), name: ' 视频 ', rules: 'DOMAIN,a.example\r\n\n  DOMAIN,b.example  \n', countries: 'jp， hk us' })
    expect(g).toEqual({ preset: '', name: '视频', enabled: false, rules: ['DOMAIN,a.example', 'DOMAIN,b.example'], exclude_countries: ['JP', 'HK', 'US'] })
  })

  it('新加的组缺省关着、排除香港', () => {
    expect(groupFrom({ ...newDraft(), name: 'x' })).toMatchObject({ enabled: false, exclude_countries: ['HK'], preset: '' })
  })

  it('本地检查与后端同键同字', () => {
    const a = { ...newDraft(), name: '' }
    const b = { ...newDraft(), name: 'Video' }
    const c = { ...newDraft(), name: 'video', countries: 'HKG' }
    const d = { ...newDraft(), name: '长'.repeat(33) }
    expect(checkDrafts([a, b, c, d])).toEqual({
      'rule_groups.0.name': '组名必填',
      'rule_groups.2.name': '组名重复：video',
      'rule_groups.2.exclude_countries': '国家代码是两位字母，如 HK：HKG',
      'rule_groups.3.name': '组名最多 32 个字',
    })
    expect(checkDrafts(Array.from({ length: 21 }, (_, i) => ({ ...newDraft(), name: `g${i}` })))).toEqual({ rule_groups: '分流组最多 20 组' })
    expect(checkDrafts([draftFrom(claude)])).toEqual({})
  })
})
