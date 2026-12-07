// 防御页单测共用的夹具：固定的现在、期望设置与 Go 形状的节点（12-07 从 defense.test.ts 拆出）

import type { DefenseServer, DefenseSettings } from './schemas'

export const NOW = new Date('2026-10-30T12:00:00Z')

export const ago = (ms: number) => new Date(NOW.getTime() - ms).toISOString()

export const desired: DefenseSettings = { mode: 'enforce', level2: 'enforce', level3: 'monitor', level4: 'monitor', level5: 'monitor', revision: 5, note: '', updated_at: ago(60_000) }

export const server = (over: Partial<DefenseServer> = {}): DefenseServer => ({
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
