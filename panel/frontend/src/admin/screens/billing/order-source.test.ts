import { describe, expect, it } from 'vitest'
import {
  CLIENT_UA_RULE_MAX,
  clientUARuleServerError,
  formatClientUARules,
  isOrderSourceFilter,
  orderSourceName,
  orderSourceText,
  parseClientUARules,
} from './logic'

describe('下单来源', () => {
  it('短名与全称：明细只跟在有来源的单后面，旧单写「—」', () => {
    expect(orderSourceName({ source: 'client' })).toBe('客户端')
    expect(orderSourceText({ source: 'client', source_detail: 'Clash Verge' })).toBe('客户端 · Clash Verge')
    expect(orderSourceText({ source: 'web', source_detail: 'panel.example.com' })).toBe('网页 · panel.example.com')
    expect(orderSourceText({ source: 'api', source_detail: '' })).toBe('接口')
    expect(orderSourceText({ source: '', source_detail: '' })).toBe('—')
  })

  it('筛选值与后端 FilterSources 一致，空来源不单列', () => {
    for (const v of ['all', 'web', 'client', 'api', 'admin', 'reseller']) expect(isOrderSourceFilter(v)).toBe(true)
    expect(isOrderSourceFilter('')).toBe(false)
    expect(isOrderSourceFilter(null)).toBe(false)
  })
})

describe('客户端 UA 规则文本', () => {
  it('一行一条，第一个「=」分开，空行跳过，两边去空白；来回转换不丢内容', () => {
    const { rules, error } = parseClientUARules(' Clash Verge = clash-verge \n\nX=a=b\r\n')
    expect(error).toBe('')
    expect(rules).toEqual([
      { name: 'Clash Verge', keyword: 'clash-verge' },
      { name: 'X', keyword: 'a=b' },
    ])
    expect(parseClientUARules(formatClientUARules(rules)).rules).toEqual(rules)
    expect(parseClientUARules('').rules).toEqual([])
  })

  it('逐行报错，文案与后端一致，最多报三行', () => {
    expect(parseClientUARules('clash').error).toBe('第 1 行：要写成「名称=关键字」')
    expect(parseClientUARules('=clash').error).toBe('第 1 行：名称必填')
    expect(parseClientUARules('A=x').error).toBe('第 1 行：UA 关键字至少 2 个字')
    expect(parseClientUARules(`${'名'.repeat(33)}=clash`).error).toBe('第 1 行：名称最多 32 个字')
    expect(parseClientUARules(`A=${'k'.repeat(65)}`).error).toBe('第 1 行：UA 关键字最多 64 个字')
    expect(parseClientUARules('A=Clash\n\nB=clash').error).toBe('第 3 行：UA 关键字重复了')
    expect(parseClientUARules('a\nb\nc\nd').error.split('；')).toHaveLength(3)
  })

  it('超过条数上限', () => {
    const text = Array.from({ length: CLIENT_UA_RULE_MAX + 1 }, (_, i) => `n${i}=kw${i}`).join('\n')
    expect(parseClientUARules(text).error).toBe(`客户端 UA 规则最多 ${CLIENT_UA_RULE_MAX} 条`)
  })

  it('后端 fields 换成「第 N 条」', () => {
    expect(clientUARuleServerError({ 'client_ua_rules.2.keyword': 'UA 关键字重复了' })).toBe('第 3 条：UA 关键字重复了')
    expect(clientUARuleServerError({ client_ua_rules: '客户端 UA 规则最多 50 条' })).toBe('客户端 UA 规则最多 50 条')
  })
})
