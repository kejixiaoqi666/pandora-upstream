import { describe, expect, it } from 'vitest'
import { ACTION_NAMES } from '../security/audit-actions'
import {
  CANARY_STATUS_LABEL,
  canaryAccountId,
  canaryStatusTone,
  evidenceBriefText,
  formatGb,
  isArchiveOnlyVerdict,
  rollbackReasonProblem,
  TRACK_LABEL,
  v2DispositionLabel,
  v2DispositionTone,
} from './behavior-logic'
import {
  canariesResponse,
  coUseDisconnectsResponse,
  reviewQueueResponse,
  v2EvidenceSchema,
  verdictSchema,
} from './behavior-schemas'
import { settingsSchema } from './schemas'

describe('Guard v2 Zod schemas & backward compatibility', () => {
  it('parses settingsSchema with couse_disconnect and couse_disconnect_minutes', () => {
    const parsed = settingsSchema.parse({
      mode: 'monitor',
      sub_ip_per_minute: 0,
      block_datacenter: true,
      block_scanner: false,
      score_observe: 30,
      score_honeypot: 60,
      score_block: 90,
      site_ip_per_minute: 0,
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
      block_report: false,
      auto_ban_hits: 30,
      auto_ban_minutes: 60,
      couse_disconnect: false,
      couse_disconnect_minutes: 5,
      updated_at: '2026-12-09T00:00:00Z',
    })
    expect(parsed.couse_disconnect).toBe(false)
    expect(parsed.couse_disconnect_minutes).toBe(5)
  })

  it('defaults v2 fields cleanly on legacy verdict payloads and normalizes null slices in v2_evidence', () => {
    const legacy = verdictSchema.parse({
      user_id: '00000000-0000-4000-8000-000000000001',
      email: 'legacy@example.test',
      verdict: 'watch',
      score: 35,
      rules: 1,
      strong: false,
      updated_at: '2026-12-09T00:00:00Z',
      review: '',
      reviewed_at: null,
      reviewed_until: null,
      open_case: null,
      hits: null,
      v2_evidence: null,
    })
    expect(legacy.disposition).toBe('')
    expect(legacy.primary_track).toBe('')
    expect(legacy.leak_score).toBe(0)
    expect(legacy.abuse_score).toBe(0)
    expect(legacy.resell_score).toBe(0)
    expect(legacy.manual_review_required).toBe(false)
    expect(legacy.archive_only_note).toBe('')
    expect(legacy.v2_evidence).toBeUndefined()
    expect(legacy.hits).toEqual([])

    const ev = v2EvidenceSchema.parse({
      total_fetches: 42,
      ok_fetches: 40,
      excluded_own_fetches: 3,
      excluded_shared_fetches: 7,
      clean_direct_fetches: 30,
      clean_client_families: null,
      domestic_provinces: ['广东', '浙江'],
      cloud_cluster_peers: null,
      usage_30d_gb: 128.4,
      usage_7d_gb: 24.2,
      active_usage_days: 22,
      real_usage_damped: true,
      scanner_suppressed_shared: true,
    })
    expect(ev.clean_client_families).toEqual([])
    expect(ev.cloud_cluster_peers).toEqual([])
    expect(ev.domestic_provinces).toEqual(['广东', '浙江'])
    expect(ev.real_usage_damped).toBe(true)
    expect(ev.scanner_suppressed_shared).toBe(true)
  })

  it('parses review-queue, canaries, and co-use disconnects responses', () => {
    const rq = reviewQueueResponse.parse({
      items: [
        {
          user_id: 'u-1',
          email: 'gray@example.test',
          disposition: 'watch_group',
          primary_track: 'leak',
          leak_score: 64,
          abuse_score: 5,
          resell_score: 12,
          manual_review_required: true,
          updated_at: '2026-12-09T00:00:00Z',
        },
      ],
      total: 1,
    })
    expect(rq.items).toHaveLength(1)
    expect(rq.items[0]?.primary_track).toBe('leak')

    const cn = canariesResponse.parse({
      bindings: [
        {
          binding_id: 'b-1',
          account_id: 'u-1',
          email: 'gray@example.test',
          bait_ip: '198.51.100.210',
          bait_port: 34821,
          bait_host: 'b-123.edge.example.net',
          bait_sni: 's-456.sni.example.net',
          status: 'observing',
          assigned_at: '2026-12-09T00:00:00Z',
          delivered_pulls: 2,
          self_check_hits: 1,
          hostile_hits: 0,
        },
      ],
    })
    expect(cn.total).toBe(1)
    expect(canaryAccountId(cn.canaries[0]!)).toBe('u-1')

    const dc = coUseDisconnectsResponse.parse({
      disconnects: [
        {
          id: 'd-1',
          subscription_id: 's-1',
          user_id: 'u-2',
          email: 'family@example.test',
          peak_devices: 5,
          device_limit: 3,
          disconnected_at: '2026-12-09T00:00:00Z',
          blocked_until: '2026-12-09T00:05:00Z',
        },
      ],
      total: 1,
    })
    expect(dc.disconnects[0]?.peak_devices).toBe(5)
  })
})

describe('Guard v2 display mapping, archive-only filter, and audit/copy rules', () => {
  it('maps three tracks, dispositions, archive-only badges, and canary tones without forbidden ok/info tones', () => {
    expect(TRACK_LABEL).toEqual({ leak: '外泄', abuse: '探测', resell: '合用倒卖' })

    const archiveRow = {
      disposition: 'none',
      verdict: 'none',
      archive_only_note: '重度流量用户偶发 1 次黑名单拉取，仅留档不涨分',
      manual_review_required: false,
    }
    expect(isArchiveOnlyVerdict(archiveRow)).toBe(true)
    expect(v2DispositionLabel(archiveRow)).toBe('仅留档')
    expect(v2DispositionTone(archiveRow)).toBe('neutral')
    expect(evidenceBriefText(undefined, archiveRow.archive_only_note)).toContain('仅留档')

    expect(v2DispositionLabel({ disposition: 'watch_group', manual_review_required: true })).toBe('待审入观察组')
    expect(v2DispositionTone({ disposition: 'watch_group', manual_review_required: true })).toBe('warn')
    expect(v2DispositionTone({ disposition: 'insider_candidate' })).toBe('danger')
    expect(v2DispositionTone({ disposition: 'co_use_watch' })).toBe('neutral')

    for (const s of Object.keys(CANARY_STATUS_LABEL)) {
      expect(['warn', 'danger', 'neutral']).toContain(canaryStatusTone(s))
    }
    expect(formatGb(0.14)).toBe('0.14 GB')
    expect(formatGb(132.84)).toBe('132.8 GB')
  })

  it('requires non-empty rollback reason within 200 characters', () => {
    expect(rollbackReasonProblem('   ')).toBe('请填写回滚原因')
    expect(rollbackReasonProblem('误判回滚')).toBeUndefined()
    expect(rollbackReasonProblem('原'.repeat(201))).toBe('回滚原因最多 200 个字')
  })

  it('keeps audit-actions sorted alphabetically and settings copy within admin-copy limits', () => {
    const codes = ACTION_NAMES.map(([code]) => code)
    expect(codes).toContain('guard.canary.approve')
    expect(codes).toContain('guard.canary.rollback')
    expect(codes).toEqual([...codes].sort((a, b) => (a < b ? -1 : a > b ? 1 : 0)))

    const stripLen = (s: string) => [...s.replace(/\s/g, '')].length
    expect(stripLen('并发出口 IP 超设备上限即暂断，到期恢复')).toBeLessThanOrEqual(30)
    expect(stripLen('填 1 到 60 分钟')).toBeLessThanOrEqual(20)
    expect(stripLen('必填，最多 200 个字')).toBeLessThanOrEqual(20)
    expect(stripLen('最多 200 个字')).toBeLessThanOrEqual(20)
  })
})
