import { describe, expect, it } from 'vitest'
import { parseEffective, serverSync, kernelFWView, STALE_MS, desiredFor } from './sync'
import { NOW, ago, desired, server } from './testing'

describe('parseEffective', () => {
  it('reads the node report and ignores junk', () => {
    expect(parseEffective('L2=enforce,L3=monitor,L4=off,L5=monitor')).toEqual({ L2: 'enforce', L3: 'monitor', L4: 'off', L5: 'monitor' })
    expect(parseEffective('')).toEqual({})
    expect(parseEffective('L2=bogus,L9=enforce,nonsense')).toEqual({})
  })
})

describe('serverSync', () => {
  it('is synced when the node applied the current revision and nothing is capped', () => {
    expect(serverSync(server(), desired, NOW)).toMatchObject({ kind: 'synced', tone: 'neutral' })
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

  it('every code has its own label, and only failures are coloured', () => {
    expect(new Set(CODES.map((c) => view(c).label)).size).toBe(CODES.length)
    for (const c of CODES) expect(view(c).detail.length).toBeGreaterThan(10)
    expect(view('ok').tone).toBe('neutral')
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
