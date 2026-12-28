import { describe, expect, it } from 'vitest'
import {
  advancedConfigured,
  advancedHasError,
  addBody,
  addProblems,
  addResultText,
  emptyAddForm,
  hitCount,
  modeBanner,
  rateText,
  rates,
  reasonLabel,
  reasonRows,
  ruleExpiryText,
  ruleValueText,
  settingsBody,
  settingsChanges,
  settingsProblems,
  settingsToForm,
  shareRows,
  splitValues,
  trendBars,
} from './logic'
import type { GuardSettings, ScopeStats } from './schemas'

const zero = { pass: 0, would_block: 0, blocked: 0, observe: 0, would_honeypot: 0, honeypot: 0, challenged: 0 }

const stats = (over: Partial<ScopeStats> = {}): ScopeStats => ({
  totals: { ...zero, pass: 90, would_block: 8, blocked: 2 },
  trend: [
    { hour: '2026-11-03T08:00:00Z', ...zero, pass: 10 },
    { hour: '2026-11-03T09:00:00Z', ...zero, pass: 30, would_block: 5, blocked: 5 },
    { hour: '2026-11-03T10:00:00Z', ...zero },
  ],
  reasons: { ua_deny: 3, ip_deny: 7 },
  ...over,
})

const saved: GuardSettings = {
  mode: 'monitor',
  sub_ip_per_minute: 0,
  block_datacenter: false,
  block_scanner: false,
  score_observe: 30,
  score_honeypot: 60,
  score_block: 90,
  site_ip_per_minute: 20,
  site_block_datacenter: false,
  site_block_scanner: false,
  site_challenge: false,
  site_require_ipv4: false,
  sub_enum_limit: 0,
  sub_watermark: false,
  insider_group_sni: false,
  alert_hits_per_hour: 0,
  alert_leak_ips: 8,
  sub_daily_pull_limit: 0,
  auto_ban: false,
  auto_ban_hits: 30,
  auto_ban_minutes: 60,
  block_report: false,
  couse_disconnect: false,
  couse_disconnect_minutes: 5,
  updated_at: '2026-11-03T10:00:00Z',
}

describe('统计', () => {
  it('命中包含本应拦、已拦、本应给假订阅、给了假订阅；观察不算命中', () => {
    expect(hitCount({ ...zero, would_block: 1, blocked: 2, would_honeypot: 3, honeypot: 4, observe: 9, pass: 9 })).toBe(10)
  })

  it('命中占比，没有请求写「—」', () => {
    expect(rates(stats())).toEqual({ total: 100, hitRatio: 0.1 })
    expect(rateText(rates(stats()))).toBe('10%')
    expect(rateText(rates(stats({ totals: zero })))).toBe('—')
  })

  it('趋势柱以最高的一根为 100%，有数据至少 4%，命中占柱的比例', () => {
    const bars = trendBars(stats())
    expect(bars.map((b) => b.pct)).toEqual([25, 100, 0])
    expect(bars[1]).toMatchObject({ total: 40, hit: 10, hitPct: 25 })
  })

  it('原因按次数从多到少，认不出的代号原样显示', () => {
    expect(reasonRows(stats({ reasons: { ua_deny: 3, ip_deny: 7, new_code: 1 } })).map((r) => [r.reason, r.n])).toEqual([['ip_deny', 7], ['ua_deny', 3], ['new_code', 1]])
    expect(reasonRows(stats({ reasons: { new_code: 1 } }))[0]?.label).toBe('new_code')
    expect(reasonLabel('datacenter_ip')).toBe('来源是机房或云厂商')
    expect(reasonLabel('score_honeypot')).toBe('风险分到了蜜罐线')
  })

  it('监控模式的横幅讲清「现在不拦」，订阅与网站说法不同', () => {
    expect(modeBanner('monitor', 0, 'subscription').tone).toBe('warn')
    expect(modeBanner('monitor', 1234, 'subscription').body).toContain('1,234')
    expect(modeBanner('monitor', 5, 'site').body).toContain('网站入口')
    expect(modeBanner('enforce', 0, 'site').body).toContain('操作太频繁')
  })
})

describe('名单表单', () => {
  it('多行输入按换行、逗号拆开，去空行', () => {
    expect(splitValues('1.1.1.1\n\n 2.2.2.2 ,3.3.3.3；4.4.4.4')).toEqual(['1.1.1.1', '2.2.2.2', '3.3.3.3', '4.4.4.4'])
  })

  it('校验：至少一条、最多 1000 条、备注最多 200 字；原因选填', () => {
    const f = emptyAddForm()
    expect(addProblems(f)).toEqual({ values: '至少填一条' })
    expect(addProblems({ ...f, values: Array.from({ length: 1001 }, (_, i) => `10.0.${Math.floor(i / 250)}.${i % 250}`).join('\n'), reason: '批量' })).toEqual({ values: '一次最多 1000 条' })
    expect(addProblems({ ...f, values: '1.1.1.1', note: 'x'.repeat(201), reason: '扫描器' })).toEqual({ note: '备注最多 200 个字' })
    expect(addProblems({ ...f, values: '1.1.1.1', reason: 'x'.repeat(201) })).toEqual({ reason: '原因最多 200 个字' })
  })

  it('请求体带拆好的值、去空白的备注与有效期分钟数', () => {
    expect(addBody({ kind: 'ua', action: 'deny', scope: 'subscription', values: 'curl\npython', note: ' 脚本 ', reason: ' 抓取 ', expires: '1440' })).toEqual({ kind: 'ua', action: 'deny', scope: 'subscription', values: ['curl', 'python'], note: '脚本', reason: '抓取', expires_minutes: 1440 })
    expect(addBody(emptyAddForm()).expires_minutes).toBe(0)
  })

  it('有效期：永久、已过期、到期时刻', () => {
    const now = new Date('2026-11-10T08:00:00Z')
    expect(ruleExpiryText({ expires_at: null }, now)).toBe('永久')
    expect(ruleExpiryText({ expires_at: '2026-11-10T07:59:00Z' }, now)).toBe('已过期')
    expect(ruleExpiryText({ expires_at: '2026-11-10T09:00:00Z' }, now)).toMatch(/到期$/)
  })

  it('结果一句话：新增、已存在、看不懂的（写出前两条）', () => {
    expect(addResultText({ added: 3, existing: 0, invalid: [] })).toEqual({ text: '新增 3 条', tone: 'ok' })
    expect(addResultText({ added: 1, existing: 2, invalid: ['a', 'b', 'c'] })).toEqual({ text: '新增 1 条，已存在 2 条，3 条看不懂（a、b…）', tone: 'danger' })
  })

  it('令牌只显示哈希前 12 位', () => {
    expect(ruleValueText({ kind: 'token', value: 'a'.repeat(64) })).toBe(`${'a'.repeat(12)}…`)
    expect(ruleValueText({ kind: 'ip', value: '1.2.3.4' })).toBe('1.2.3.4')
  })
})

describe('设置表单', () => {
  it('已保存的设置转成表单再转回请求体，字段一个不丢', () => {
    const body = settingsBody(settingsToForm(saved), ' 调整 ')
    expect(body).toEqual({
      mode: 'monitor',
      sub_ip_per_minute: 0,
      block_datacenter: false,
      block_scanner: false,
      score_observe: 30,
      score_honeypot: 60,
      score_block: 90,
      site_ip_per_minute: 20,
      site_block_datacenter: false,
      site_block_scanner: false,
      site_challenge: false,
      site_require_ipv4: false,
      alert_hits_per_hour: 0,
      sub_enum_limit: 0,
      sub_watermark: false,
      insider_group_sni: false,
      alert_leak_ips: 8,
      sub_daily_pull_limit: 0,
      auto_ban: false,
      auto_ban_hits: 30,
      auto_ban_minutes: 60,
      block_report: false,
      couse_disconnect: false,
      couse_disconnect_minutes: 5,
      reason: '调整',
    })
    // 请求体的键与已保存设置的键一一对应（除 updated_at）
    expect(Object.keys(body).sort()).toEqual([...Object.keys(saved).filter((k) => k !== 'updated_at'), 'reason'].sort())
  })

  it('没改不算有改动，改了任一项才可保存', () => {
    const f = settingsToForm(saved)
    expect(settingsChanges(f, saved)).toBe(0)
    expect(settingsChanges({ ...f, alertLeakIPs: '9' }, saved)).toBe(1)
    expect(settingsChanges({ ...f, siteBlockScanner: true }, saved)).toBe(1)
    expect(settingsChanges({ ...f, couseDisconnect: true }, saved)).toBe(1)
  })

  it('数字填 0 到上限的整数', () => {
    const f = settingsToForm(saved)
    expect(settingsProblems(f)).toEqual({})
    expect(Object.keys(settingsProblems({ ...f, subPerMinute: '-1' }))).toEqual(['sub_ip_per_minute'])
    expect(Object.keys(settingsProblems({ ...f, sitePerMinute: '1.5' }))).toEqual(['site_ip_per_minute'])
    expect(Object.keys(settingsProblems({ ...f, scoreBlock: '1001' }))).toEqual(['score_block'])
    expect(Object.keys(settingsProblems({ ...f, alertHits: '' }))).toEqual(['alert_hits_per_hour'])
    expect(settingsProblems({ ...f, couseDisconnectMinutes: '0' })).toEqual({ couse_disconnect_minutes: '填 1 到 60 分钟' })
    expect(settingsProblems({ ...f, couseDisconnectMinutes: '61' })).toEqual({ couse_disconnect_minutes: '填 1 到 60 分钟' })
  })

  it('每日额度 0 到 100000；自动封禁的次数与时长下限都是 5', () => {
    const f = settingsToForm(saved)
    expect(settingsProblems({ ...f, dailyPullLimit: '50', autoBan: true })).toEqual({})
    expect(settingsProblems({ ...f, dailyPullLimit: '100001' })).toEqual({ sub_daily_pull_limit: '填 0 到 100000，0 表示不限' })
    expect(settingsProblems({ ...f, autoBanHits: '4' })).toEqual({ auto_ban_hits: '填 5 到 10000' })
    expect(settingsProblems({ ...f, autoBanMinutes: '43201' })).toEqual({ auto_ban_minutes: '填 5 到 43200 分钟（30 天）' })
    expect(settingsProblems({ ...f, autoBanMinutes: '0' })).toEqual({ auto_ban_minutes: '填 5 到 43200 分钟（30 天）' })
  })

  it('评分线启用的几档必须从低到高，0 的不参与', () => {
    const f = settingsToForm(saved)
    expect(settingsProblems({ ...f, scoreObserve: '70', scoreHoneypot: '60' })).toEqual({ score_honeypot: '观察线不能高于蜜罐线' })
    expect(settingsProblems({ ...f, scoreHoneypot: '95' })).toEqual({ score_block: '蜜罐线不能高于拦截线' })
    expect(settingsProblems({ ...f, scoreObserve: '0', scoreHoneypot: '60', scoreBlock: '0' })).toEqual({})
  })
})

describe('防御设置的高级折叠', () => {
  const base = settingsToForm(saved)
  const off = { ...base, scoreObserve: '0', scoreHoneypot: '0', scoreBlock: '0', alertHits: '0', alertLeakIPs: '0', siteRequireIpv4: false }

  it('里面全是 0 / 关着时默认折叠，配了任何一项就默认展开', () => {
    expect(advancedConfigured(off)).toBe(false)
    expect(advancedConfigured({ ...off, scoreBlock: '90' })).toBe(true)
    expect(advancedConfigured({ ...off, alertLeakIPs: '8' })).toBe(true)
    expect(advancedConfigured({ ...off, siteRequireIpv4: true })).toBe(true)
  })

  it('高级里的字段校验没过要强制展开，别处的错误不算', () => {
    expect(advancedHasError({ score_block: '要是整数' })).toBe(true)
    expect(advancedHasError({ alert_hits_per_hour: 'x' })).toBe(true)
    expect(advancedHasError({ sub_ip_per_minute: 'x' })).toBe(false)
    expect(advancedHasError({})).toBe(false)
  })
})

describe('IP 归属', () => {
  it('按拉取次数算占比，标签优先用映射，AS 带编号', () => {
    const rows = shareRows(
      [
        { key: '4134', name: 'CHINANET', ips: 2, fetches: 15 },
        { key: 'isp', name: '', ips: 1, fetches: 5 },
      ],
      20,
      { isp: '住宅与固网宽带' },
    )
    expect(rows[0]).toMatchObject({ label: 'CHINANET（AS4134）', ratio: 0.75 })
    expect(rows[1]).toMatchObject({ label: '住宅与固网宽带', ratio: 0.25 })
    expect(shareRows([{ key: 'x', name: '', ips: 1, fetches: 1 }], 0)[0]?.ratio).toBe(0)
  })
})
