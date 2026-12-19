import { describe, expect, it } from 'vitest'
import {
  CROWDSEC_STALE_MS,
  buildPolicyBody,
  buildRuleBody,
  buildWriteReason,
  crowdsecHealth,
  defaultTTL,
  emptyRuleForm,
  evidenceBrief,
  greyCountText,
  greyListHealth,
  greyListLabel,
  greylistSummary,
  nodeRulesSync,
  originText,
  policySummary,
  reasonText,
  rejectedNote,
  ruleExpiryText,
  TTL_PERMANENT,
  statusTone,
  ttlOptions,
  ttlText,
} from './rules'
import type { DefensePolicy, DefenseRule, GreyList, Greylist, RulesBundle, RulesNode } from './schemas'

const rule = (over: Partial<DefenseRule> = {}): DefenseRule => ({
  id: 1,
  prefix: '203.0.113.9/32',
  level: 4,
  reason: 2,
  origin: 'auto',
  status: 'active',
  note: '',
  evidence: [
    { code: 'score', points: 90, detail: 'severe' },
    { code: 'multi_port', points: 35, detail: '同一来源碰了本机多个端口' },
    { code: 'auth_attack', points: 15, detail: '认证失败或重放' },
    { code: 'probe_traffic', points: 10, detail: '握手异常' },
    { code: 'sustained', points: 10, detail: '连续 6 小时都有活动' },
  ],
  strikes: 1,
  ttl_seconds: 600,
  permanent: false,
  created_at: '2026-10-30T08:00:00Z',
  expires_at: '2026-10-30T08:10:00Z',
  activated_at: '2026-10-30T08:00:00Z',
  confirmed_at: null,
  revoked_at: null,
  ...over,
})

const policy = (over: Partial<DefensePolicy> = {}): DefensePolicy => ({
  key: 'cn_datacenter',
  mode: 'monitor',
  revision: 1,
  note: '',
  updated_at: '2026-10-30T08:00:00Z',
  intel_loaded: true,
  gate_ok: false,
  gate_reasons: [],
  risk_level: 3,
  ...over,
})

const bundle = (over: Partial<RulesBundle> = {}): RulesBundle => ({
  seq: 5, key_id: '0123456789abcdef', issued_at: '2026-10-30T08:00:00Z', rules: 3412, manual: 1, auto: 2, policy: 3409, skipped: 0, policy_mode: 'monitor', notes: [], ...over,
})

const node = (over: Partial<RulesNode> = {}): RulesNode => ({
  server_id: 's1', name: 'hk', reported_at: '2026-10-30T08:00:00Z', rules_seq: 5, rules_active: 3412, rules_rejected: 0, breaker_trips: 0, rule_drops: 0, would_rule_drop: 0, grey_applied: 0, would_grey: 0, ...over,
})

const fmt = (iso: string) => `<${iso.slice(11, 16)}>`

describe('labels', () => {
  it('reason codes map to Chinese and unknown ones stay visible', () => {
    expect([1, 2, 3, 4, 5, 6].map(reasonText)).toEqual(['手工', '画像评分', '国内机房策略', '重犯升级', '公开扫描器名单', 'CrowdSec 决定'])
    expect(reasonText(99)).toBe('原因 99')
  })
  it('status tones: only pending draws attention', () => {
    expect(statusTone('pending')).toBe('warn')
    expect(statusTone('active')).toBe('neutral')
    expect(statusTone('revoked')).toBe('neutral')
    expect(statusTone('expired')).toBe('neutral')
  })
  it('origin text', () => {
    expect(originText(rule({ origin: 'auto' }))).toBe('自动')
    expect(originText(rule({ origin: 'manual' }))).toBe('手工')
  })
  it('ttlText picks the largest whole unit', () => {
    expect([600, 3600, 6 * 3600, 86400, 7 * 86400, 90].map(ttlText)).toEqual(['10 分钟', '1 小时', '6 小时', '1 天', '7 天', '90 秒'])
  })
})

describe('ttl options mirror the server bounds', () => {
  it('L4 stays within 1 minute..24 hours, L5 within 1 hour..30 days', () => {
    const l4 = ttlOptions(4).map((o) => Number(o.value))
    const l5 = ttlOptions(5).map((o) => Number(o.value))
    expect(Math.min(...l4)).toBeGreaterThanOrEqual(60)
    expect(Math.max(...l4)).toBeLessThanOrEqual(24 * 3600)
    expect(Math.min(...l5)).toBeGreaterThanOrEqual(3600)
    expect(Math.max(...l5)).toBeLessThanOrEqual(30 * 86400)
  })
  it('offers 永久 only for a new L5 rule, and builds its body with permanent and no ttl', () => {
    expect(ttlOptions(4, true).map((o) => o.value)).not.toContain(TTL_PERMANENT)
    expect(ttlOptions(5).map((o) => o.value)).not.toContain(TTL_PERMANENT)
    expect(ttlOptions(5, true).at(-1)).toEqual({ value: TTL_PERMANENT, label: '永久' })
    expect(buildRuleBody({ ...emptyRuleForm, prefix: '203.0.113.0/24', level: 5, ttl: TTL_PERMANENT })).toEqual({
      ok: true,
      body: { prefix: '203.0.113.0/24', level: 5, ttl_seconds: 0, permanent: true, note: '' },
    })
  })
  it('the default is always one of the options', () => {
    for (const level of [4, 5] as const) expect(ttlOptions(level).map((o) => o.value)).toContain(defaultTTL(level))
  })
})

describe('ruleExpiryText', () => {
  it('describes each status', () => {
    expect(ruleExpiryText(rule({ status: 'pending' }), fmt)).toBe('提议有效至 <08:10>')
    expect(ruleExpiryText(rule({ status: 'active' }), fmt)).toBe('<08:10> 到期')
    expect(ruleExpiryText(rule({ status: 'active', level: 5, permanent: true, expires_at: '9999-12-31T00:00:00Z' }), fmt)).toBe('永久')
    expect(ruleExpiryText(rule({ status: 'expired' }), fmt)).toBe('<08:10> 已到期')
    expect(ruleExpiryText(rule({ status: 'revoked', revoked_at: '2026-10-30T08:05:00Z' }), fmt)).toBe('<08:05> 撤销')
    expect(ruleExpiryText(rule({ status: 'revoked', revoked_at: null }), fmt)).toBe('已撤销')
  })
})

describe('evidenceBrief', () => {
  it('leads with the score and keeps at most three reasons', () => {
    expect(evidenceBrief(rule())).toBe('评分 90；同一来源碰了本机多个端口；认证失败或重放；握手异常')
    expect(evidenceBrief(rule(), 1)).toBe('评分 90；同一来源碰了本机多个端口')
  })
  it('manual rules have nothing to show', () => {
    expect(evidenceBrief(rule({ evidence: [] }))).toBe('')
  })
})

describe('buildRuleBody', () => {
  it('requires a prefix, keeps the reason optional, and trims input', () => {
    const bad = buildRuleBody(emptyRuleForm)
    expect(bad.ok).toBe(false)
    if (!bad.ok) expect(Object.keys(bad.errors)).toEqual(['prefix'])
    // 原因留空也能提交（11-10 起选填），存成空串
    expect(buildRuleBody({ ...emptyRuleForm, prefix: '203.0.113.9', note: '   ' })).toMatchObject({ ok: true, body: { note: '' } })
    const ok = buildRuleBody({ ...emptyRuleForm, prefix: ' 203.0.113.9 ', note: ' 手工 ', level: 5, ttl: String(7 * 86400) })
    expect(ok).toEqual({ ok: true, body: { prefix: '203.0.113.9', level: 5, ttl_seconds: 604800, note: '手工' } })
  })
  it('rejects overlong notes by characters, not bytes', () => {
    expect(buildRuleBody({ ...emptyRuleForm, prefix: '1.2.3.4', note: '字'.repeat(200) }).ok).toBe(true)
    const bad = buildRuleBody({ ...emptyRuleForm, prefix: '1.2.3.4', note: '字'.repeat(201) })
    expect(bad.ok).toBe(false)
  })
})

describe('buildWriteReason', () => {
  it('accepts an empty reason for one-off writes (confirm, revoke, delete) and trims it', () => {
    for (const blank of ['', '   ', '\n']) expect(buildWriteReason(blank)).toEqual({ ok: true, note: '' })
    expect(buildWriteReason(' 因误判先放行 ')).toEqual({ ok: true, note: '因误判先放行' })
  })
  it('caps at 200 characters by code points', () => {
    expect(buildWriteReason('字'.repeat(200)).ok).toBe(true)
    expect(buildWriteReason('字'.repeat(201))).toEqual({ ok: false, error: '原因最多 200 字' })
  })
})

describe('buildPolicyBody', () => {
  it('needs an actual change; the reason is optional but capped', () => {
    const cur = policy()
    expect(buildPolicyBody({ mode: 'off', note: '  ' }, cur)).toEqual({ ok: true, body: { mode: 'off', note: '' } })
    const long = buildPolicyBody({ mode: 'off', note: '字'.repeat(201) }, cur)
    expect(long.ok).toBe(false)
    if (!long.ok) expect(long.errors.note).toBeTruthy()
    const same = buildPolicyBody({ mode: 'monitor', note: '理由' }, cur)
    expect(same.ok).toBe(false)
    if (!same.ok) expect(same.errors.mode).toBeTruthy()
    expect(buildPolicyBody({ mode: 'off', note: ' 先关掉 ' }, cur)).toEqual({ ok: true, body: { mode: 'off', note: '先关掉' } })
  })
  it('level 1 switches to enforce without any acknowledgement', () => {
    expect(buildPolicyBody({ mode: 'enforce', note: '' }, policy(), undefined, 1)).toEqual({ ok: true, body: { mode: 'enforce', note: '' } })
  })
  it('level 2 needs the checkbox; the reason stays optional', () => {
    const missing = buildPolicyBody({ mode: 'enforce', note: '' }, policy(), undefined, 2)
    expect(missing).toMatchObject({ ok: false, errors: { ack: expect.any(String) } })
    if (!missing.ok) expect(missing.errors.note).toBeUndefined()
    expect(buildPolicyBody({ mode: 'enforce', note: '', ack: true }, policy(), undefined, 2)).toEqual({
      ok: true,
      body: { mode: 'enforce', note: '', ack_level: 2, confirm_text: '' },
    })
  })
  it('level 3 also needs a reason', () => {
    expect(buildPolicyBody({ mode: 'enforce', note: '  ', ack: true }, policy(), undefined, 3)).toMatchObject({ ok: false, errors: { note: expect.any(String) } })
    expect(buildPolicyBody({ mode: 'enforce', note: ' 等不及了 ', ack: true }, policy(), undefined, 3)).toEqual({
      ok: true,
      body: { mode: 'enforce', note: '等不及了', ack_level: 3, confirm_text: '' },
    })
  })
  it('level 4 also needs the exact confirm text, and reports every missing piece at once', () => {
    const all = buildPolicyBody({ mode: 'enforce', note: '' }, policy(), undefined, 4)
    expect(all).toMatchObject({ ok: false, errors: { ack: expect.any(String), note: expect.any(String), confirm_text: expect.any(String) } })
    expect(buildPolicyBody({ mode: 'enforce', note: '原因', ack: true, confirm: '确认' }, policy(), undefined, 4).ok).toBe(false)
    expect(buildPolicyBody({ mode: 'enforce', note: '原因', ack: true, confirm: ' 确认开启 ' }, policy(), undefined, 4)).toEqual({
      ok: true,
      body: { mode: 'enforce', note: '原因', ack_level: 4, confirm_text: '确认开启' },
    })
  })
  it('only switching to enforce is gated; turning it down never asks', () => {
    expect(buildPolicyBody({ mode: 'off', note: '' }, policy({ mode: 'enforce' }), undefined, 4)).toEqual({ ok: true, body: { mode: 'off', note: '' } })
    expect(buildPolicyBody({ mode: 'enforce', note: '' }, policy(), 'greylist', 4)).toEqual({ ok: true, body: { key: 'greylist', mode: 'enforce', note: '' } })
  })
})

describe('policySummary', () => {
  it('explains each mode in terms of what nodes do', () => {
    expect(policySummary(policy({ mode: 'off' }), null)).toContain('关闭')
    expect(policySummary(policy({ intel_loaded: false }), null)).toContain('ASN 数据还没加载')
    expect(policySummary(policy({ mode: 'monitor' }), bundle())).toContain('3409 条')
    expect(policySummary(policy({ mode: 'monitor' }), bundle())).toContain('只记账')
    expect(policySummary(policy({ mode: 'enforce' }), bundle())).toContain('强制执行')
    expect(policySummary(policy({ mode: 'monitor' }), null)).toContain('0 条')
  })
})

describe('nodeRulesSync', () => {
  const now = new Date('2026-10-30T08:02:00Z')
  it('stale beats everything else', () => {
    expect(nodeRulesSync(node({ reported_at: '2026-10-30T07:00:00Z' }), bundle(), now).kind).toBe('stale')
  })
  it('no bundle yet', () => {
    expect(nodeRulesSync(node({ rules_seq: 0 }), null, now).kind).toBe('idle')
  })
  it('never received a bundle', () => {
    expect(nodeRulesSync(node({ rules_seq: 0 }), bundle(), now).kind).toBe('none')
  })
  it('behind and synced', () => {
    const behind = nodeRulesSync(node({ rules_seq: 3 }), bundle({ seq: 5 }), now)
    expect(behind.kind).toBe('behind')
    expect(behind.detail).toContain('第 5 版')
    expect(behind.detail).toContain('第 3 版')
    expect(nodeRulesSync(node({ rules_seq: 5 }), bundle({ seq: 5 }), now).kind).toBe('synced')
  })
  it('15 minutes is the stale boundary', () => {
    expect(nodeRulesSync(node({ reported_at: '2026-10-30T07:47:00Z' }), bundle(), now).kind).toBe('synced') // 15 分钟整
    expect(nodeRulesSync(node({ reported_at: '2026-10-30T07:46:59Z' }), bundle(), now).kind).toBe('stale')
  })
})

describe('rejectedNote', () => {
  it('stays empty until something was rejected', () => {
    expect(rejectedNote(node())).toBe('')
    expect(rejectedNote(node({ rules_rejected: 2 }))).toBe('拒收 2 次')
    expect(rejectedNote(node({ rules_rejected: 2, breaker_trips: 1 }))).toContain('断路器触发 1 次')
  })
})

describe('buildPolicyBody key', () => {
  it('the greylist key is only sent for the greylist policy', () => {
    expect(buildPolicyBody({ mode: 'enforce', note: '升级完了' }, { mode: 'monitor' }, 'greylist')).toEqual({ ok: true, body: { key: 'greylist', mode: 'enforce', note: '升级完了' } })
    const cn = buildPolicyBody({ mode: 'enforce', note: '升级完了' }, { mode: 'monitor' })
    expect(cn.ok && 'key' in cn.body).toBe(false)
  })
  it('the same validation applies to the greylist policy', () => {
    expect(buildPolicyBody({ mode: 'monitor', note: 'x' }, { mode: 'monitor' }, 'greylist').ok).toBe(false)
    expect(buildPolicyBody({ mode: 'off', note: '字'.repeat(201) }, { mode: 'monitor' }, 'greylist').ok).toBe(false)
  })
})

const grey = (over: Partial<Greylist> = {}): Greylist => ({
  mode: 'monitor',
  revision: 2,
  note: '',
  updated_at: '2026-10-30T08:00:00Z',
  rules: 412,
  lists: [{ name: 'grey_scanners', loaded: true, rows4: 318, rows6: 12, fetched_at: null, last_success_at: null, last_error: '', last_error_at: null, failures: 0, fell_back: false, stale: false }],
  crowdsec: { configured: true, entries: 12, dropped: 0, synced_at: '2026-10-30T08:00:00Z', last_error: '' },
  ...over,
})

const greyList = (over: Partial<GreyList> = {}): GreyList => ({ ...grey().lists[0]!, ...over })

describe('greylistSummary', () => {
  it('off explains the old-node safety, monitor and enforce state the effect', () => {
    expect(greylistSummary(grey({ mode: 'off' }))).toContain('已关闭')
    expect(greylistSummary(grey({ mode: 'monitor' }))).toContain('412 条')
    expect(greylistSummary(grey({ mode: 'monitor' }))).toContain('不改变任何连接')
    const enforce = greylistSummary(grey({ mode: 'enforce' }))
    expect(enforce).toContain('不会被丢弃')
    expect(enforce).toContain('L2 / L3')
  })
  it('with no source configured it says so instead of promising rules', () => {
    const none = grey({ lists: [], crowdsec: { configured: false, entries: 0, dropped: 0, synced_at: null, last_error: '' } })
    expect(greylistSummary(none)).toContain('没有配置任何来源')
    expect(greylistSummary({ ...none, mode: 'off' })).toContain('已关闭')
    expect(greylistSummary({ ...none, crowdsec: { ...none.crowdsec, configured: true } })).toContain('412 条')
  })
})

describe('greyListHealth', () => {
  it('walks from the worst to the healthy state', () => {
    expect(greyListHealth(greyList({ loaded: false, last_error: '下载超时' }))).toMatchObject({ label: '无数据', tone: 'warn', detail: '下载超时' })
    expect(greyListHealth(greyList({ loaded: false })).detail).toContain('还没有成功拉取')
    expect(greyListHealth(greyList({ fell_back: true })).label).toBe('已回滚')
    expect(greyListHealth(greyList({ failures: 3, last_error: '规模过小' }))).toMatchObject({ label: '拉取失败 3 次', detail: '规模过小' })
    expect(greyListHealth(greyList({ failures: 1 })).detail).toContain('沿用上一版')
    expect(greyListHealth(greyList({ stale: true })).label).toBe('数据过期')
    expect(greyListHealth(greyList())).toMatchObject({ label: '正常', tone: 'neutral' })
  })
  it('labels drop the grey_ prefix only at the start', () => {
    expect(greyListLabel('grey_scanners')).toBe('scanners')
    expect(greyListLabel('scanners_grey_x')).toBe('scanners_grey_x')
  })
})

describe('crowdsecHealth', () => {
  const now = new Date('2026-10-30T08:05:00Z')
  const cs = (over: Partial<Greylist['crowdsec']> = {}): Greylist['crowdsec'] => ({ ...grey().crowdsec, ...over })
  it('covers every state', () => {
    expect(crowdsecHealth(cs({ configured: false }), now)).toMatchObject({ label: '未配置', tone: 'neutral' })
    expect(crowdsecHealth(cs({ last_error: 'LAPI 返回 500' }), now)).toMatchObject({ label: '同步失败', tone: 'warn' })
    expect(crowdsecHealth(cs({ last_error: 'LAPI 返回 500' }), now).detail).toContain('LAPI 返回 500')
    expect(crowdsecHealth(cs({ synced_at: null }), now)).toMatchObject({ label: '等待同步', tone: 'neutral' })
    expect(crowdsecHealth(cs(), now)).toMatchObject({ label: '正常', tone: 'neutral' })
  })
  it('10 minutes without a successful sync is the stale boundary', () => {
    expect(CROWDSEC_STALE_MS).toBe(600_000)
    expect(crowdsecHealth(cs({ synced_at: '2026-10-30T07:55:00Z' }), now).label).toBe('正常') // 10 分钟整
    expect(crowdsecHealth(cs({ synced_at: '2026-10-30T07:54:59Z' }), now).label).toBe('同步过期')
  })
})

describe('greyCountText', () => {
  it('shows applied / would-have-applied with thousands separators', () => {
    expect(greyCountText({ grey_applied: 0, would_grey: 0 })).toBe('0 / 0')
    expect(greyCountText({ grey_applied: 1234, would_grey: 56789 })).toBe('1,234 / 56,789')
  })
})
