import { describe, expect, it } from 'vitest'
import { evidenceLine, riskText, riskTone, sortedEvidence, asnLine, barSpanHours, buildGroupBody, buildGroupDelete, buildSettingsBody, changeLines, classTitle, effectiveLine, presetOf, PRESETS, evidenceText, intelNote, kindText, kindTone, listsNote, effectiveMode, formOf, hourBars, levelLabel, NOTE_MAX, parseEffective, scenarioLabel, serverSync, kernelFWView, STALE_MS, weakens, desiredFor, groupSummary, type SettingsForm } from './logic'
import type { DefenseIntel, DefenseList, DefenseServer, DefenseSettings, SourceClass, SourceRisk } from './schemas'

const NOW = new Date('2026-10-30T12:00:00Z')
const ago = (ms: number) => new Date(NOW.getTime() - ms).toISOString()

const desired: DefenseSettings = { mode: 'enforce', level2: 'enforce', level3: 'monitor', level4: 'monitor', level5: 'monitor', revision: 5, note: '', updated_at: ago(60_000) }

const server = (over: Partial<DefenseServer> = {}): DefenseServer => ({
  server_id: 's1',
  name: 'hk-1',
  reported_at: ago(60_000),
  mode: 'enforce',
  tripped: false,
  tracked_sources: 0,
  throttled_handshakes: 0,
  refused_fallbacks: 0,
  tarpitted: 0,
  udp_observed: 0,
  would_degrade: 0,
  would_tarpit: 0,
  degraded_events: 0,
  panics: 0,
  dropped_buckets: 0,
  effective_levels: 'L2=enforce,L3=monitor,L4=monitor,L5=monitor',
  applied_revision: 5,
  rules_seq: 0,
  rules_active: 0,
  rules_rejected: 0,
  kernel_fw: '',
  kernel_fw_scan_flags: 0,
  breaker_trips: 0,
  rule_drops: 0,
  would_rule_drop: 0,
  pools: 0,
  desired_mode: 'enforce',
  desired_levels: 'L2=enforce,L3=monitor,L4=monitor,L5=monitor',
  ...over,
})

describe('effectiveMode', () => {
  const f = formOf(desired)
  it('is the lower of the master switch and the level', () => {
    expect(effectiveMode(f, 'level2')).toBe('enforce')
    expect(effectiveMode({ ...f, mode: 'monitor' }, 'level2')).toBe('monitor')
    expect(effectiveMode({ ...f, mode: 'off' }, 'level2')).toBe('off')
    expect(effectiveMode({ ...f, level2: 'off' }, 'level2')).toBe('off')
    expect(effectiveMode(f, 'level3')).toBe('monitor')
  })
})

describe('预设档位', () => {
  const byKey = (k: string) => PRESETS.find((p) => p.key === k)!.form
  it('四个预设两两不同，并能从表单认回来', () => {
    expect(new Set(PRESETS.map((p) => JSON.stringify(p.form))).size).toBe(PRESETS.length)
    for (const p of PRESETS) expect(presetOf(p.form)?.key).toBe(p.key)
  })
  it('标准是香港现状：L2、L3 强制，L4、L5 只观察', () => {
    expect(byKey('standard')).toEqual({ mode: 'enforce', level2: 'enforce', level3: 'enforce', level4: 'monitor', level5: 'monitor' })
  })
  it('严格全部强制，关闭全部关，观察全部仅观察', () => {
    expect(Object.values(byKey('strict')).every((m) => m === 'enforce')).toBe(true)
    expect(Object.values(byKey('off')).every((m) => m === 'off')).toBe(true)
    expect(Object.values(byKey('monitor')).every((m) => m === 'monitor')).toBe(true)
  })
  it('改过任何一项就是自定义，说明按总开关取较低的一档', () => {
    const custom = { ...byKey('standard'), level4: 'enforce' as const }
    expect(presetOf(custom)).toBeNull()
    expect(effectiveLine({ ...custom, mode: 'monitor' })).toBe('L2 仅观察，L3 仅观察，L4 仅观察，L5 仅观察')
    expect(effectiveLine(custom)).toBe('L2 强制执行，L3 强制执行，L4 强制执行，L5 仅观察')
  })
})

describe('weakens and changeLines', () => {
  const base: SettingsForm = formOf(desired)
  it('flags only downgrades', () => {
    expect(weakens(base, { ...base, level3: 'enforce' })).toBe(false)
    expect(weakens(base, { ...base, level2: 'monitor' })).toBe(true)
    expect(weakens(base, { ...base, mode: 'off' })).toBe(true)
    expect(weakens(base, { ...base, level3: 'off' })).toBe(true)
    expect(weakens(base, base)).toBe(false)
  })
  it('lists each change once, master first', () => {
    expect(changeLines(base, { ...base, mode: 'monitor', level3: 'enforce' })).toEqual(['总开关：强制执行 → 仅观察', 'L3 拖延：仅观察 → 强制执行'])
    expect(changeLines(base, base)).toEqual([])
  })
})

describe('buildSettingsBody', () => {
  const base: SettingsForm = formOf(desired)
  it('keeps the reason optional and carries it trimmed', () => {
    expect(buildSettingsBody(base, '  ')).toEqual({ ok: true, body: { ...base, note: '' } })
    expect(buildSettingsBody(base, '  压测前临时降档  ')).toEqual({ ok: true, body: { ...base, note: '压测前临时降档' } })
  })
  it('caps the reason at NOTE_MAX characters, not bytes', () => {
    // 200 个汉字 = 600 字节，按字符计仍然合法
    expect(buildSettingsBody(base, '改'.repeat(NOTE_MAX)).ok).toBe(true)
    expect(buildSettingsBody(base, '改'.repeat(NOTE_MAX + 1))).toEqual({ ok: false, errors: { note: `原因最多 ${NOTE_MAX} 字` } })
  })
})

describe('parseEffective', () => {
  it('reads the node report and ignores junk', () => {
    expect(parseEffective('L2=enforce,L3=monitor,L4=off,L5=monitor')).toEqual({ L2: 'enforce', L3: 'monitor', L4: 'off', L5: 'monitor' })
    expect(parseEffective('')).toEqual({})
    expect(parseEffective('L2=bogus,L9=enforce,nonsense')).toEqual({})
  })
})

describe('serverSync', () => {
  it('is synced when the node applied the current revision and nothing is capped', () => {
    expect(serverSync(server(), desired, NOW)).toMatchObject({ kind: 'synced', tone: 'ok' })
  })
  it('is pending when the node is on an older revision', () => {
    expect(serverSync(server({ applied_revision: 4 }), desired, NOW)).toMatchObject({ kind: 'pending' })
  })
  it('is unknown when the node never applied a panel revision', () => {
    expect(serverSync(server({ applied_revision: 0, effective_levels: '' }), desired, NOW)).toMatchObject({ kind: 'unknown' })
  })
  it('is capped when the local config holds a level below what the panel asks', () => {
    const v = serverSync(server({ effective_levels: 'L2=monitor,L3=monitor,L4=monitor,L5=monitor' }), desired, NOW)
    expect(v.kind).toBe('capped')
    expect(v.detail).toContain('L2 降级')
  })
  it('does not call a level capped just because the master switch already lowers it', () => {
    const off = { ...desired, mode: 'off' as const }
    // desired_* 也要跟着改：面板要求是按服务器算的（带权限组覆盖时与全局不同）
    const srv = server({ effective_levels: 'L2=off,L3=off,L4=off,L5=off', desired_mode: 'off', desired_levels: 'L2=enforce,L3=monitor,L4=monitor,L5=monitor' })
    expect(serverSync(srv, off, NOW).kind).toBe('synced')
  })
  it('is stale after 15 minutes without a report, whatever else is true', () => {
    expect(serverSync(server({ reported_at: ago(STALE_MS + 1000) }), desired, NOW).kind).toBe('stale')
    expect(serverSync(server({ reported_at: ago(STALE_MS - 1000) }), desired, NOW).kind).toBe('synced')
  })
  it('uses the per-server desired levels when a node pool overrides them', () => {
    // 池把 L3 关掉：节点实际 L3=off 就是正确结果，不算「本地压低」
    const srv = server({ effective_levels: 'L2=enforce,L3=off,L4=monitor,L5=monitor', desired_mode: 'enforce', desired_levels: 'L2=enforce,L3=off,L4=monitor,L5=monitor', pools: 1 })
    const v = serverSync(srv, desired, NOW)
    expect(v.kind).toBe('synced')
    expect(v.detail).toContain('权限组覆盖')
  })
  it('reads the desired mode from the server report, not the global switch', () => {
    const d = desiredFor(server({ desired_mode: 'monitor', desired_levels: 'L2=monitor,L3=off,L4=monitor,L5=monitor', pools: 2 }), desired)
    expect(d.mode).toBe('monitor')
    expect(d.levels).toMatchObject({ mode: 'monitor', level2: 'monitor', level3: 'off', level4: 'monitor', level5: 'monitor' })
  })
})

// 状态码是节点与面板之间的契约（pdnd/kernel 的 FWState*）：每个码都要有文案、能互相区分，坏的一律不能显示成绿色
describe('kernelFWView', () => {
  const view = (kernel_fw: string, kernel_fw_scan_flags = 0) => kernelFWView({ kernel_fw, kernel_fw_scan_flags })
  const CODES = ['ok', 'idle', 'off', 'truncated', 'helper_error', 'no_helper', 'no_snapshot', '', 'unknown'] as const

  it('every code has its own label, and only ok is green', () => {
    expect(new Set(CODES.map((c) => view(c).label)).size).toBe(CODES.length)
    for (const c of CODES) expect(view(c).detail.length).toBeGreaterThan(10)
    expect(CODES.filter((c) => view(c).tone === 'ok')).toEqual(['ok'])
    expect(view('helper_error').tone).toBe('danger')
    expect(view('no_helper').tone).toBe('danger')
  })

  it('an old node (empty code) is not shown as broken, a made-up code is shown as unknown', () => {
    expect(view('').label).toBe('—')
    expect(view('').tone).toBe('neutral')
    expect(view('whatever').label).toBe('未知')
  })

  it('mentions how many scan sources were flagged only when running', () => {
    expect(view('ok', 27).detail).toContain('27')
    expect(view('ok', 0).detail).toContain('还没有标记过')
  })
})

describe('group overrides', () => {
  const base = { pool_id: 'p1', form: formOf(desired), note: ' 先观察 ' }
  it('needs a pool; the reason is optional but capped', () => {
    expect(buildGroupBody({ ...base, pool_id: '' })).toMatchObject({ ok: false, errors: { pool_id: expect.any(String) } })
    expect(buildGroupBody({ ...base, note: '  ' })).toMatchObject({ ok: true, body: { note: '' } })
    expect(buildGroupBody({ ...base, note: '改'.repeat(NOTE_MAX + 1) })).toMatchObject({ ok: false, errors: { note: `原因最多 ${NOTE_MAX} 字` } })
  })
  it('carries all five levels and the trimmed reason', () => {
    expect(buildGroupBody(base)).toEqual({
      ok: true,
      body: { pool_id: 'p1', mode: 'enforce', level2: 'enforce', level3: 'monitor', level4: 'monitor', level5: 'monitor', note: '先观察' },
    })
  })
  it('removing an override takes an optional reason', () => {
    expect(buildGroupDelete('')).toEqual({ ok: true, body: { note: '' } })
    expect(buildGroupDelete('改'.repeat(NOTE_MAX + 1))).toMatchObject({ ok: false })
    expect(buildGroupDelete(' 撤掉 ')).toEqual({ ok: true, body: { note: '撤掉' } })
  })
  it('summarises how a pool differs from the global switch', () => {
    const g = { pool_id: 'p1', pool_name: '灰度池', mode: 'monitor' as const, level2: 'monitor' as const, level3: 'off' as const, level4: 'monitor' as const, level5: 'monitor' as const, revision: 1, note: '', updated_at: ago(0), disabled: false }
    expect(groupSummary(g, desired)).toBe('总开关 强制执行 → 仅观察；L2 降级 强制执行 → 仅观察；L3 拖延 仅观察 → 关闭')
    expect(groupSummary({ ...g, ...formOf(desired) }, desired)).toBe('与全局开关相同')
  })
})

describe('hourBars', () => {
  const END = '2026-10-30T12:20:00Z' // 当前整点 12:00，最后一根含它
  const h = (iso: string, events: number) => ({ hour: iso, events, sources: 1 })

  it('fills quiet hours with zero so the axis is even, ending at the current hour', () => {
    const bars = hourBars([h('2026-10-30T12:00:00Z', 200), h('2026-10-30T10:00:00Z', 100), h('2026-10-30T09:00:00Z', 1)], 24, END)
    expect(bars).toHaveLength(24)
    expect(bars[23]).toMatchObject({ start: '2026-10-30T12:00:00.000Z', span: 1, events: 200, pct: 100 })
    expect(bars[22]!.events).toBe(0)
    expect(bars[21]).toMatchObject({ events: 100, pct: 50 })
    expect(bars[20]).toMatchObject({ events: 1, pct: 4 })
    expect(bars[0]!.start).toBe('2026-10-29T13:00:00.000Z')
  })
  it('ignores rows outside the window and handles an empty window', () => {
    const bars = hourBars([h('2026-10-28T00:00:00Z', 999), h('2026-10-30T13:00:00Z', 999)], 24, END)
    expect(bars.every((b) => b.events === 0 && b.pct === 0)).toBe(true)
    expect(hourBars([], 24, END)).toHaveLength(24)
  })
  it('groups hours into wider bars for long windows', () => {
    expect(barSpanHours(24)).toBe(1)
    expect(barSpanHours(72)).toBe(1)
    expect(barSpanHours(168)).toBe(6)
    expect(barSpanHours(720)).toBe(24)
    const week = hourBars([h('2026-10-30T12:00:00Z', 5), h('2026-10-30T07:00:00Z', 7)], 168, END)
    expect(week).toHaveLength(28)
    // 最后一根是 07:00–12:00（含 12:00 这个小时），两行都落在里面
    expect(week[27]).toMatchObject({ span: 6, events: 12 })
    const month = hourBars([h('2026-10-30T12:00:00Z', 5), h('2026-10-29T13:00:00Z', 7)], 720, END)
    expect(month).toHaveLength(30)
    expect(month[29]!.events).toBe(12)
  })
})

describe('labels', () => {
  it('falls back to the raw name for scenarios the panel does not know yet', () => {
    expect(scenarioLabel('reality_reject')).toBe('Reality 校验失败')
    expect(scenarioLabel('syn_scan')).toBe('端口扫描（内核）')
    expect(scenarioLabel('scanner_fp')).toBe('扫描工具指纹')
    expect(scenarioLabel('scenario_42')).toBe('scenario_42')
    expect(levelLabel(2)).toBe('L2 降级')
    expect(levelLabel(7)).toBe('L7')
  })
})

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
  })
  it('warns on fallback, repeated failure and staleness, in that order of importance', () => {
    expect(intelNote(intel({ fell_back: true, failures: 3 }), NOW)?.text).toContain('退回上一版')
    expect(intelNote(intel({ failures: 3, last_error: '缩水超过 30%' }), NOW)).toMatchObject({ tone: 'warn', text: expect.stringContaining('缩水超过 30%') })
    expect(intelNote(intel({ stale: true }), NOW)).toMatchObject({ tone: 'warn', text: expect.stringContaining('48 小时') })
  })
  it('says paused instead of stale or failing when the download switch is off, but still reports a fallback', () => {
    const paused = intelNote(intel({ stale: true, failures: 2, last_error: 'HTTP 500' }), NOW, true)!
    expect(paused.tone).toBe('neutral')
    expect(paused.text).toContain('已暂停更新')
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
    expect(n.text.endsWith('最旧一份更新于 10-29')).toBe(true)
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
