import { describe, expect, it } from 'vitest'
import {
  evidenceLine,
  riskText,
  riskTone,
  sortedEvidence,
  asnLine,
  classTitle,
  evidenceText,
  intelNote,
  kindText,
  kindTone,
  listsNote,
} from './sources'
import type { DefenseIntel, DefenseList, SourceClass, SourceRisk } from './schemas'
import { NOW, ago } from './testing'

const cls = (over: Partial<SourceClass> = {}): SourceClass => ({ kind: 'datacenter', confidence: 'high', domestic: true, asn: 45102, as_name: 'ALIBABA-CN-NET Alibaba US Technology Co., Ltd.', country: 'CN', evidence: ['asn_vendor:ALIBABA', 'geo:datacenter'], ...over })

describe('source class text', () => {
  it('only datacenter and scanner stand out', () => {
    expect(kindTone('scanner')).toBe('danger')
    expect(kindTone('datacenter')).toBe('warn')
    for (const k of ['tor', 'education', 'mobile', 'isp', 'private', 'unknown'] as const) expect(kindTone(k)).toBe('neutral')
  })
  it('writes the kind with 国内 only for classified networks', () => {
    expect(kindText(cls())).toBe('机房 · 国内')
    expect(kindText(cls({ domestic: false }))).toBe('机房')
    expect(kindText(cls({ kind: 'unknown', domestic: true, confidence: '', evidence: [] }))).toBe('未识别')
    expect(kindText(cls({ kind: 'private', domestic: false }))).toBe('内网')
    expect(kindText(cls({ kind: 'tor', domestic: false, evidence: ['list:tor_exit'] }))).toBe('Tor 出口')
  })
  it('shortens the AS name to its handle and says so when there is no record', () => {
    expect(asnLine(cls())).toBe('AS45102 · ALIBABA-CN-NET · CN')
    expect(asnLine(cls({ asn: 0, as_name: '', country: '' }))).toBe('无 ASN 记录')
    expect(asnLine(cls({ country: '' }))).toBe('AS45102 · ALIBABA-CN-NET')
  })
  it('turns evidence codes into words and keeps unknown codes verbatim', () => {
    expect(evidenceText('asn_vendor:ALIBABA')).toBe('云厂商 AS 名：ALIBABA')
    expect(evidenceText('asn_name:CENSYS')).toBe('AS 名含：CENSYS')
    expect(evidenceText('asn_word:DATA_CENTER')).toBe('AS 名含通用词：DATA CENTER')
    expect(evidenceText('geo:datacenter')).toBe('ip2region 判为机房')
    expect(evidenceText('list:tor_exit')).toBe('名单命中：Tor 出口名单')
    expect(evidenceText('list:aws')).toBe('名单命中：AWS 公布的地址段')
    expect(evidenceText('list:gcp')).toBe('名单命中：Google Cloud 公布的地址段')
    expect(evidenceText('list:future')).toBe('名单命中：future')
    expect(evidenceText('future:thing')).toBe('future:thing')
    expect(classTitle(cls())).toBe('AS45102 · ALIBABA-CN-NET · CN ｜ 把握高 ｜ 云厂商 AS 名：ALIBABA；ip2region 判为机房')
    expect(classTitle(cls({ kind: 'unknown', confidence: '', evidence: [], asn: 0, as_name: '', country: '' }))).toBe('无 ASN 记录')
  })
})

describe('intelNote', () => {
  const intel = (over: Partial<DefenseIntel> = {}): DefenseIntel => ({
    loaded: true, fetched_at: ago(5 * 3600_000), rows4: 459684, rows6: 123381, asns: 87466,
    last_success_at: ago(40 * 60_000), last_error: '', last_error_at: null, failures: 0, fell_back: false, stale: false, ...over,
  })
  it('says nothing when the panel could not read the status', () => {
    expect(intelNote(null, NOW)).toBeNull()
  })
  it('warns when nothing has been loaded, with the last failure if there is one', () => {
    expect(intelNote(intel({ loaded: false, last_success_at: null, fetched_at: null }), NOW)).toMatchObject({ tone: 'warn' })
    expect(intelNote(intel({ loaded: false, last_error: '数据源返回 HTTP 500' }), NOW)?.text).toContain('HTTP 500')
  })
  it('is quiet and shows the size when healthy', () => {
    const n = intelNote(intel(), NOW)!
    expect(n.tone).toBe('neutral')
    expect(n.text).toContain('IPv4 459,684 段')
    expect(n.text).toContain('87,466 个 AS')
    expect(n.text.endsWith('上次更新 40 分钟前')).toBe(true)
  })
  it('warns on fallback, repeated failure and staleness, in that order of importance', () => {
    expect(intelNote(intel({ fell_back: true, failures: 3 }), NOW)?.text).toContain('退回上一版')
    expect(intelNote(intel({ failures: 3, last_error: '缩水超过 30%' }), NOW)).toMatchObject({ tone: 'warn', text: expect.stringContaining('缩水超过 30%') })
    expect(intelNote(intel({ stale: true }), NOW)).toMatchObject({ tone: 'warn', text: expect.stringContaining('48 小时没有成功更新（上次成功 40 分钟前）') })
  })
  it('says paused instead of stale or failing when the download switch is off, but still reports a fallback', () => {
    const paused = intelNote(intel({ stale: true, failures: 2, last_error: 'HTTP 500' }), NOW, true)!
    expect(paused.tone).toBe('neutral')
    expect(paused.text).toContain('已暂停更新，沿用旧数据（上次更新 40 分钟前）。')
    expect(paused.text).not.toContain('48 小时')
    expect(paused.text).not.toContain('HTTP 500')
    expect(intelNote(intel({ loaded: false, fetched_at: null, last_success_at: null }), NOW, true)).toMatchObject({ tone: 'neutral', text: expect.stringContaining('下载已暂停') })
    expect(intelNote(intel({ fell_back: true }), NOW, true)).toMatchObject({ tone: 'warn', text: expect.stringContaining('退回上一版') })
  })
})

describe('listsNote', () => {
  const list = (name: string, over: Partial<DefenseList> = {}): DefenseList => ({
    name, loaded: true, fetched_at: ago(5 * 3600_000), rows4: 580, rows6: 378,
    last_success_at: ago(90 * 60_000), last_error: '', last_error_at: null, failures: 0, fell_back: false, stale: false, ...over,
  })
  it('says nothing when there are no lists', () => {
    expect(listsNote([], NOW)).toBeNull()
  })
  it('is quiet and sums v4 and v6 per list when healthy', () => {
    const n = listsNote([list('list_tor_exit'), list('list_aws', { rows4: 938, rows6: 2161, last_success_at: ago(30 * 3600_000) })], NOW)!
    expect(n.tone).toBe('neutral')
    expect(n.text).toContain('Tor 出口 958 段')
    expect(n.text).toContain('AWS 地址段 3,099 段')
    expect(n.text).toMatch(/最旧一份更新于 昨天 \d\d:\d\d$/)
  })
  it('names the lists that have a problem and only those', () => {
    const n = listsNote([list('list_tor_exit'), list('list_aws', { failures: 3, last_error: '缩水超过 30%' }), list('list_gcp', { loaded: false, last_error: 'HTTP 502' })], NOW)!
    expect(n.tone).toBe('warn')
    expect(n.text).toContain('AWS 地址段：最近 3 次更新失败，仍在使用旧数据：缩水超过 30%')
    expect(n.text).toContain('Google Cloud 地址段：还没有数据，最近拉取失败：HTTP 502')
    expect(n.text).not.toContain('Tor 出口')
  })
  it('covers never-loaded, fallback and staleness, and falls back to the raw name', () => {
    expect(listsNote([list('list_tor_exit', { loaded: false })], NOW)?.text).toContain('Tor 出口：还没有数据')
    expect(listsNote([list('list_tor_exit', { fell_back: true })], NOW)?.text).toContain('已退回上一版')
    expect(listsNote([list('list_tor_exit', { stale: true })], NOW)).toMatchObject({ tone: 'warn', text: expect.stringContaining('72 小时') })
    expect(listsNote([list('list_new', { stale: true })], NOW)?.text).toContain('list_new：')
  })
  it('treats the default lists as paused, not stale or missing, when the download switch is off; grey lists are still judged', () => {
    const n = listsNote([list('list_tor_exit', { stale: true }), list('list_aws', { loaded: false, failures: 1, last_error: 'HTTP 502' })], NOW, true)!
    expect(n.tone).toBe('neutral')
    expect(n.text).toContain('Tor 出口 958 段')
    expect(n.text).not.toContain('AWS')
    expect(n.text).toContain('已暂停更新')
    expect(listsNote([list('list_tor_exit', { loaded: false })], NOW, true)).toMatchObject({ tone: 'neutral', text: expect.stringMatching(/^名单还没有数据：.*已暂停更新/) })
    expect(listsNote([list('list_tor_exit'), list('grey_scanners', { stale: true })], NOW, true)).toMatchObject({ tone: 'warn', text: expect.stringContaining('grey_scanners：已超过 72 小时') })
    expect(listsNote([list('list_tor_exit', { fell_back: true })], NOW, true)).toMatchObject({ tone: 'warn', text: expect.stringContaining('已退回上一版') })
  })
})

describe('source risk wording', () => {
  const risk = (over: Partial<SourceRisk> = {}): SourceRisk => ({ score: 72, band: 'high', evidence: [], ...over })
  it('maps bands to tone and label, and prints score with the band', () => {
    expect(riskTone('severe')).toBe('danger')
    expect(riskTone('high')).toBe('danger')
    expect(riskTone('elevated')).toBe('warn')
    expect(riskTone('watch')).toBe('neutral')
    expect(riskTone('low')).toBe('neutral')
    expect(riskText(risk())).toBe('72 · 高')
    expect(riskText(risk({ score: 0, band: 'low' }))).toBe('0 · 低')
  })
  it('prints signed evidence lines with a real minus sign and no sign for zero', () => {
    expect(evidenceLine({ code: 'a', points: 35, detail: '同一来源碰了本机多个端口' })).toBe('+35 同一来源碰了本机多个端口')
    expect(evidenceLine({ code: 'b', points: -60, detail: '认证成功过' })).toBe('−60 认证成功过')
    expect(evidenceLine({ code: 'c', points: 0, detail: '共享出口' })).toBe('0 共享出口')
  })
  it('puts additions first (biggest first), then reductions, then explanations', () => {
    const r = risk({
      evidence: [
        { code: 'z', points: 0, detail: 'z' },
        { code: 'down', points: -30, detail: 'd' },
        { code: 'small', points: 5, detail: 's' },
        { code: 'big', points: 35, detail: 'b' },
        { code: 'down2', points: -60, detail: 'd2' },
      ],
    })
    expect(sortedEvidence(r).map((e) => e.code)).toEqual(['big', 'small', 'down2', 'down', 'z'])
    expect(r.evidence.map((e) => e.code)[0]).toBe('z') // 不改原数组
  })
})
