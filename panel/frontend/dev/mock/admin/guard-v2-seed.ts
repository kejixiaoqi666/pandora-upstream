import { createHash } from 'node:crypto'
import { mockDate, mockNow } from '../clock.ts'
import { seedId } from '../ids.ts'
import { setCouseDisableHook } from './guard.ts'

const DAY = 86_400_000
const iso = (ms: number) => new Date(mockNow() - ms).toISOString()
const sha = (s: string) => createHash('sha256').update(s).digest('hex')

export const behaviorUsers = [
  'sharer@example.test',
  'reseller@example.test',
  'normal@example.test',
  'heavy@example.test',
  'suspect.leak@example.test',
  'canary.watch@example.test',
  'canary.hit@example.test',
].map((email) => ({ id: seedId(`guard-behavior:user:${email}`), email }))

export interface Hit {
  code: string
  name: string
  family: string
  score: number
  evidence: unknown
  since: string
}

export interface V2EvidenceMock {
  total_fetches: number
  ok_fetches: number
  revoked_fetches: number
  excluded_own_fetches: number
  excluded_shared_fetches: number
  clean_direct_fetches: number
  clean_nets_24h: number
  clean_asns_24h: number
  clean_nets_7d: number
  clean_cross_country_10m: number
  clean_client_families: string[]
  clean_res_mob_nets: number
  domestic_provinces: string[]
  usage_30d_gb: number
  usage_7d_gb: number
  active_usage_days: number
  dst_check_ratio: number
  insider_exact_hits: number
  insider_net_hits: number
  blacklist_hits: number
  script_ua_hits: number
  cloud_cluster_peers: string[]
  scanner_suppressed_shared: boolean
  real_usage_damped: boolean
  summary: string
}

export interface Verdict {
  user_id: string
  email: string
  verdict: 'watch' | 'would_ban' | 'none'
  score: number
  rules: number
  strong: boolean
  disposition: string
  primary_track: string
  leak_score: number
  abuse_score: number
  resell_score: number
  manual_review_required: boolean
  archive_only_note: string
  v2_evidence?: V2EvidenceMock
  updated_at: string
  review: string
  reviewed_at: string | null
  reviewed_until: string | null
  open_case: string | null
  hits: Hit[]
}

export const verdicts: Verdict[] = [
  // 样本 ① & ④：流量极低（30d 0.14 GB）高频跨网拉取 + 自有/共用出口清洗剔除对比 → 进人工审核清单
  {
    user_id: behaviorUsers[0]!.id,
    email: behaviorUsers[0]!.email,
    verdict: 'would_ban',
    score: 64,
    rules: 2,
    strong: true,
    disposition: 'watch_group',
    primary_track: 'leak',
    leak_score: 64,
    abuse_score: 10,
    resell_score: 18,
    manual_review_required: true,
    archive_only_note: '',
    v2_evidence: {
      total_fetches: 96,
      ok_fetches: 91,
      revoked_fetches: 0,
      excluded_own_fetches: 4,
      excluded_shared_fetches: 9,
      clean_direct_fetches: 78,
      clean_nets_24h: 11,
      clean_asns_24h: 6,
      clean_nets_7d: 19,
      clean_cross_country_10m: 3,
      clean_client_families: ['clash', 'sing-box'],
      clean_res_mob_nets: 1,
      domestic_provinces: ['广东'],
      usage_30d_gb: 0.14,
      usage_7d_gb: 0.03,
      active_usage_days: 1,
      dst_check_ratio: 0.92,
      insider_exact_hits: 0,
      insider_net_hits: 1,
      blacklist_hits: 2,
      script_ua_hits: 4,
      cloud_cluster_peers: [],
      scanner_suppressed_shared: true,
      real_usage_damped: false,
      summary: '近 30 天仅消费 0.14 GB 却跨 11 个清洁子网高频拉取 78 次（已剔除自有出口 4 条、共用出口 9 条），待人工确认后入观察组签发唯一诱饵',
    },
    updated_at: iso(3_600_000),
    review: '',
    reviewed_at: null,
    reviewed_until: null,
    open_case: null,
    hits: [
      { code: 'shared_token', name: '疑似共享订阅', family: '共享', score: 35, evidence: { ips: 11, asns: 6 }, since: iso(2 * DAY) },
      { code: 'cross_country', name: '跨国十分钟并发', family: '共享', score: 40, evidence: { countries: ['CN', 'US'] }, since: iso(DAY) },
    ],
  },
  // 样本 ①b：高疑外泄候选（极低流量 + 高测活比 + 内鬼网段命中） → 进人工审核清单
  {
    user_id: behaviorUsers[4]!.id,
    email: behaviorUsers[4]!.email,
    verdict: 'would_ban',
    score: 78,
    rules: 2,
    strong: true,
    disposition: 'insider_candidate',
    primary_track: 'leak',
    leak_score: 78,
    abuse_score: 15,
    resell_score: 20,
    manual_review_required: true,
    archive_only_note: '',
    v2_evidence: {
      total_fetches: 112,
      ok_fetches: 104,
      revoked_fetches: 2,
      excluded_own_fetches: 5,
      excluded_shared_fetches: 11,
      clean_direct_fetches: 88,
      clean_nets_24h: 14,
      clean_asns_24h: 8,
      clean_nets_7d: 25,
      clean_cross_country_10m: 4,
      clean_client_families: ['clash', 'curl'],
      clean_res_mob_nets: 0,
      domestic_provinces: [],
      usage_30d_gb: 0.06,
      usage_7d_gb: 0.01,
      active_usage_days: 1,
      dst_check_ratio: 0.97,
      insider_exact_hits: 1,
      insider_net_hits: 2,
      blacklist_hits: 3,
      script_ua_hits: 6,
      cloud_cluster_peers: ['peer-a', 'peer-b'],
      scanner_suppressed_shared: true,
      real_usage_damped: false,
      summary: '近 30 天仅 0.06 GB 且 97% 为连通测活，命中内鬼网段（剔除自有出口 5 条、共用出口 11 条），待人工审核签发唯一诱饵',
    },
    updated_at: iso(2 * 3_600_000),
    review: '',
    reviewed_at: null,
    reviewed_until: null,
    open_case: null,
    hits: [
      { code: 'insider_net', name: '命中内鬼关联网段', family: '外泄', score: 45, evidence: { nets: 2 }, since: iso(DAY) },
      { code: 'script_pull', name: '脚本高频拉取', family: '外泄', score: 33, evidence: { hits: 6 }, since: iso(DAY) },
    ],
  },
  // 样本 ③ & ④：家庭多设备合用但重度真实使用（30d 132.8 GB），触发真实用量阻尼 + 抑制共用出口扫描关联
  {
    user_id: behaviorUsers[1]!.id,
    email: behaviorUsers[1]!.email,
    verdict: 'watch',
    score: 48,
    rules: 1,
    strong: false,
    disposition: 'co_use_watch',
    primary_track: 'resell',
    leak_score: 14,
    abuse_score: 0,
    resell_score: 48,
    manual_review_required: false,
    archive_only_note: '',
    v2_evidence: {
      total_fetches: 58,
      ok_fetches: 58,
      revoked_fetches: 0,
      excluded_own_fetches: 3,
      excluded_shared_fetches: 14,
      clean_direct_fetches: 41,
      clean_nets_24h: 4,
      clean_asns_24h: 3,
      clean_nets_7d: 6,
      clean_cross_country_10m: 0,
      clean_client_families: ['clash-verge', 'shadowrocket', 'stash'],
      clean_res_mob_nets: 4,
      domestic_provinces: ['上海', '江苏'],
      usage_30d_gb: 132.8,
      usage_7d_gb: 31.5,
      active_usage_days: 24,
      dst_check_ratio: 0.11,
      insider_exact_hits: 0,
      insider_net_hits: 0,
      blacklist_hits: 0,
      script_ua_hits: 0,
      cloud_cluster_peers: [],
      scanner_suppressed_shared: true,
      real_usage_damped: true,
      summary: '30 天真实消费 132.8 GB（活跃 24 天）触发真实用量阻尼，剔除自有出口 3 条与共用中转 14 条并抑制共用扫描关联，归为家庭合用观察',
    },
    updated_at: iso(5 * 3_600_000),
    review: '',
    reviewed_at: null,
    reviewed_until: null,
    open_case: null,
    hits: [{ code: 'shared_ip', name: '多个账号共用 IP', family: '共享', score: 10, evidence: { others: 4 }, since: iso(3 * DAY) }],
  },
  // 样本 ②：大流量用户偶发黑名单拉取「仅留档」样本（低分、不进审核清单、不进顶部告警计数）
  {
    user_id: behaviorUsers[3]!.id,
    email: behaviorUsers[3]!.email,
    verdict: 'none',
    score: 12,
    rules: 0,
    strong: false,
    disposition: 'none',
    primary_track: '',
    leak_score: 12,
    abuse_score: 0,
    resell_score: 6,
    manual_review_required: false,
    archive_only_note: '近 30 天真实消费 214.6 GB（活跃 27 天），偶发 1 次黑名单网段拉取仅留档备查，不涨分不告警',
    v2_evidence: {
      total_fetches: 34,
      ok_fetches: 34,
      revoked_fetches: 0,
      excluded_own_fetches: 2,
      excluded_shared_fetches: 6,
      clean_direct_fetches: 26,
      clean_nets_24h: 2,
      clean_asns_24h: 2,
      clean_nets_7d: 3,
      clean_cross_country_10m: 0,
      clean_client_families: ['clash-verge', 'shadowrocket'],
      clean_res_mob_nets: 2,
      domestic_provinces: ['浙江'],
      usage_30d_gb: 214.6,
      usage_7d_gb: 48.2,
      active_usage_days: 27,
      dst_check_ratio: 0.08,
      insider_exact_hits: 0,
      insider_net_hits: 0,
      blacklist_hits: 1,
      script_ua_hits: 0,
      cloud_cluster_peers: [],
      scanner_suppressed_shared: true,
      real_usage_damped: true,
      summary: '重度活跃账号（30d 214.6 GB），剔除自有出口 2 条与共用出口 6 条后偶发 1 次黑名单拉取，仅留档不进审核',
    },
    updated_at: iso(6 * 3_600_000),
    review: '',
    reviewed_at: null,
    reviewed_until: null,
    open_case: null,
    hits: [],
  },
]

export interface CanaryBindingMock {
  binding_id: string
  watch_group_id: number | null
  subscription_id: string
  user_id: string
  account_id: string
  email: string
  approved_by: string
  approved_at: string
  epoch: number
  bait_ip: string
  bait_port: number
  bait_host: string
  bait_sni: string
  status: 'observing' | 'confirmed_insider' | 'cleared' | 'rolled_back'
  assigned_at: string
  first_delivered_at: string | null
  last_delivered_at: string | null
  delivered_pulls: number
  self_check_hits: number
  hostile_hits: number
  last_hostile_at: string | null
  decided_at: string | null
  decision_reason: string
  retired: boolean
  rollback_by: string
  rollback_reason: string
  rolled_back_at: string | null
}

export const canaries: CanaryBindingMock[] = [
  {
    binding_id: sha('canary-seed-observing').slice(0, 16),
    watch_group_id: 1,
    subscription_id: seedId('guard-behavior:sub:canary-watch'),
    user_id: behaviorUsers[5]!.id,
    account_id: behaviorUsers[5]!.id,
    email: behaviorUsers[5]!.email,
    approved_by: 'admin@example.test',
    approved_at: iso(3 * DAY),
    epoch: 1,
    bait_ip: '198.51.100.210',
    bait_port: 34821,
    bait_host: 'b-7a91c04ef210.edge.example.net',
    bait_sni: 's-4d28b910aa3c.sni.example.net',
    status: 'observing',
    assigned_at: iso(3 * DAY),
    first_delivered_at: iso(2 * DAY + 4 * 3_600_000),
    last_delivered_at: iso(4 * 3_600_000),
    delivered_pulls: 5,
    self_check_hits: 3,
    hostile_hits: 0,
    last_hostile_at: null,
    decided_at: null,
    decision_reason: '',
    retired: false,
    rollback_by: '',
    rollback_reason: '',
    rolled_back_at: null,
  },
  {
    binding_id: sha('canary-seed-confirmed').slice(0, 16),
    watch_group_id: 1,
    subscription_id: seedId('guard-behavior:sub:canary-hit'),
    user_id: behaviorUsers[6]!.id,
    account_id: behaviorUsers[6]!.id,
    email: behaviorUsers[6]!.email,
    approved_by: 'admin@example.test',
    approved_at: iso(5 * DAY),
    epoch: 1,
    bait_ip: '198.51.100.211',
    bait_port: 41905,
    bait_host: 'b-e31f82c409ab.edge.example.net',
    bait_sni: 's-91c04ef2107b.sni.example.net',
    status: 'confirmed_insider',
    assigned_at: iso(5 * DAY),
    first_delivered_at: iso(4 * DAY),
    last_delivered_at: iso(2 * DAY),
    delivered_pulls: 3,
    self_check_hits: 1,
    hostile_hits: 2,
    last_hostile_at: iso(12 * 3_600_000),
    decided_at: iso(12 * 3_600_000),
    decision_reason: '外部未知来源对唯一诱饵发起非认证扫描/协议探测',
    retired: false,
    rollback_by: '',
    rollback_reason: '',
    rolled_back_at: null,
  },
]

export interface CoUseDisconnectMock {
  id: string
  subscription_id: string
  user_id: string
  email: string
  peak_devices: number
  device_limit: number
  disconnected_at: string
  blocked_until: string
  restored_at: string | null
  restore_reason: string
  throttle_applied: boolean
  prev_throttle_kbps: number | null
}

export const coUseDisconnects: CoUseDisconnectMock[] = [
  {
    id: seedId('guard-behavior:couse:1'),
    subscription_id: seedId('guard-behavior:sub:family-couse'),
    user_id: behaviorUsers[1]!.id,
    email: behaviorUsers[1]!.email,
    peak_devices: 5,
    device_limit: 3,
    disconnected_at: iso(2 * 60_000),
    blocked_until: new Date(mockNow() + 3 * 60_000).toISOString(),
    restored_at: null,
    restore_reason: '',
    throttle_applied: true,
    prev_throttle_kbps: null,
  },
]

setCouseDisableHook(() => {
  const now = mockDate().toISOString()
  for (const d of coUseDisconnects) {
    if (!d.restored_at) {
      d.restored_at = now
      d.restore_reason = '开关关闭'
    }
  }
})

export const mockWatchGroups = [
  {
    id: 1,
    name: '灰区唯一诱饵观察组 #1',
    note: '人工审核确认后签发专属诱饵',
    closed: false,
    created_at: iso(7 * DAY),
    members: 2,
    baits: [{ real_host: 'edge.example.net', bait_host: '198.51.100.210', bait_port: 34821 }],
  },
]
