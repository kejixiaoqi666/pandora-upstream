// 后台假后端：溯源里的账号与订阅者排行（从 security-trace.ts 拆出）

import { RANK_LIMIT, USER_IPS, inWindow, normIP, regionOf } from './security-trace-shared.ts'
import type { TraceDeps } from './security-trace.ts'

interface AuditUserAgg {
  logins: number
  loginIPs: number
  ips: number
  sharedIPs: number
  uaKinds: number
  last: string
  ipList: Array<{ ip: string; count: number; shared: boolean }>
}

/** 审计一路按用户（照 TraceUsers） */
function buildAuditUsers(deps: TraceDeps, sinceMs: number): Map<string, AuditUserAgg> {
  const rows = deps.audit.filter(
    (r) => r.actor_kind === 'user' && r.actor_id !== null && r.ip_hash !== null && inWindow(r.occurred_at, sinceMs),
  )
  const usersOnHash = new Map<string, Set<string>>()
  for (const r of rows) {
    const h = r.ip_hash!
    let s = usersOnHash.get(h)
    if (!s) {
      s = new Set()
      usersOnHash.set(h, s)
    }
    s.add(r.actor_id!)
  }
  const sharedHash = new Set<string>()
  for (const [h, s] of usersOnHash) if (s.size > 1) sharedHash.add(h)

  type PairKey = string
  const pairKey = (uid: string, hash: string) => `${uid}\0${hash}`
  const pairs = new Map<PairKey, { n: number; logins: number; last: string; ip: string }>()
  for (const r of rows) {
    const uid = r.actor_id!
    const hash = r.ip_hash!
    const k = pairKey(uid, hash)
    let p = pairs.get(k)
    if (!p) {
      p = { n: 0, logins: 0, last: r.occurred_at, ip: '' }
      pairs.set(k, p)
    }
    p.n++
    if (r.action === 'user.login' && r.outcome === 'success') p.logins++
    if (r.occurred_at > p.last) p.last = r.occurred_at
    if (r.source_ip?.trim()) p.ip = r.source_ip.trim()
  }

  const byUser = new Map<string, AuditUserAgg>()
  const uaByUser = new Map<string, Set<string>>()
  for (const r of rows) {
    const uid = r.actor_id!
    if (r.user_agent?.trim()) {
      let s = uaByUser.get(uid)
      if (!s) {
        s = new Set()
        uaByUser.set(uid, s)
      }
      s.add(r.user_agent)
    }
  }

  for (const [k, p] of pairs) {
    const uid = k.split('\0')[0]!
    let u = byUser.get(uid)
    if (!u) {
      u = { logins: 0, loginIPs: 0, ips: 0, sharedIPs: 0, uaKinds: 0, last: p.last, ipList: [] }
      byUser.set(uid, u)
    }
    u.logins += p.logins
    if (p.last > u.last) u.last = p.last
  }

  for (const [uid, u] of byUser) {
    const hashes = new Set<string>()
    let loginIpCount = 0
    for (const [k, p] of pairs) {
      const [id, hash] = k.split('\0')
      if (id !== uid) continue
      hashes.add(hash!)
      if (p.logins > 0) loginIpCount++
    }
    u.ips = hashes.size
    u.loginIPs = loginIpCount
    u.sharedIPs = [...hashes].filter((h) => sharedHash.has(h)).length
    u.uaKinds = uaByUser.get(uid)?.size ?? 0
    const listWithLast: Array<{ ip: string; count: number; shared: boolean; last: string }> = []
    for (const [k, p] of pairs) {
      const [id, hash] = k.split('\0')
      if (id !== uid) continue
      listWithLast.push({ ip: p.ip, count: p.n, shared: sharedHash.has(hash!), last: p.last })
    }
    u.ipList = listWithLast
      .sort((a, b) => b.count - a.count || b.last.localeCompare(a.last))
      .slice(0, USER_IPS)
      .map(({ ip, count, shared }) => ({ ip, count, shared }))
  }
  return byUser
}

interface FetchUserAgg {
  fetches: number
  failures: number
  ips: number
  uaKinds: number
  families: string[]
  sharedIPs: number
  last: string
  ipList: Array<{ ip: string; count: number; shared: boolean }>
}

/** 拉取一路按用户（照 TraceFetchUsers） */
function buildFetchUsers(deps: TraceDeps, sinceMs: number): Map<string, FetchUserAgg> {
  const rows = deps.fetches.filter((f) => !f.ops && f.user?.id && inWindow(f.at, sinceMs))
  const usersOnIP = new Map<string, Set<string>>()
  for (const f of rows) {
    const ip = normIP(f.ip)
    if (!ip) continue
    let s = usersOnIP.get(ip)
    if (!s) {
      s = new Set()
      usersOnIP.set(ip, s)
    }
    s.add(f.user!.id)
  }
  const sharedIP = new Set<string>()
  for (const [ip, s] of usersOnIP) if (s.size > 1) sharedIP.add(ip)

  const byUser = new Map<string, FetchUserAgg>()
  const uaSet = new Map<string, Set<string>>()
  const famSet = new Map<string, Set<string>>()
  const ipAgg = new Map<string, Map<string, { count: number; last: string }>>()

  for (const f of rows) {
    const uid = f.user!.id
    let u = byUser.get(uid)
    if (!u) {
      u = { fetches: 0, failures: 0, ips: 0, uaKinds: 0, families: [], sharedIPs: 0, last: f.at, ipList: [] }
      byUser.set(uid, u)
    }
    u.fetches++
    if (f.result !== 'ok') u.failures++
    if (f.at > u.last) u.last = f.at
    if (f.ua.trim()) {
      let s = uaSet.get(uid)
      if (!s) {
        s = new Set()
        uaSet.set(uid, s)
      }
      s.add(f.ua)
      let fs = famSet.get(uid)
      if (!fs) {
        fs = new Set()
        famSet.set(uid, fs)
      }
      fs.add(deps.uaFamily(f.ua))
    }
    const ip = normIP(f.ip)
    if (!ip) continue
    let per = ipAgg.get(uid)
    if (!per) {
      per = new Map()
      ipAgg.set(uid, per)
    }
    let g = per.get(ip)
    if (!g) {
      g = { count: 0, last: f.at }
      per.set(ip, g)
    }
    g.count++
    if (f.at > g.last) g.last = f.at
  }

  for (const [uid, u] of byUser) {
    const per = ipAgg.get(uid) ?? new Map()
    u.ips = per.size
    u.uaKinds = uaSet.get(uid)?.size ?? 0
    u.families = [...(famSet.get(uid) ?? new Set())].sort()
    u.sharedIPs = [...per.keys()].filter((ip) => sharedIP.has(ip)).length
    u.ipList = [...per.entries()]
      .map(([ip, g]) => ({ ip, count: g.count, shared: sharedIP.has(ip), last: g.last }))
      .sort((a, b) => b.count - a.count || b.last.localeCompare(a.last) || a.ip.localeCompare(b.ip))
      .slice(0, USER_IPS)
      .map(({ ip, count, shared }) => ({ ip, count, shared }))
  }
  return byUser
}

function userRef(deps: TraceDeps, id: string) {
  const u = deps.users().find((x) => x.id === id)
  return { email: u?.email ?? '', status: u?.status ?? '' }
}

function regionCountForFetchUser(deps: TraceDeps, ipList: Array<{ ip: string }>) {
  const s = new Set<string>()
  for (const row of ipList) s.add(regionOf(deps.geoOf(row.ip).geo))
  return s.size
}

export function buildSubscribers(deps: TraceDeps, w: { window: string; since: string; sinceMs: number }, sort: string) {
  const users = buildFetchUsers(deps, w.sinceMs)
  const rows = [...users.entries()].map(([user_id, u]) => {
    const ref = userRef(deps, user_id)
    return {
      user_id,
      email: ref.email,
      status: ref.status,
      fetches: u.fetches,
      failures: u.failures,
      ips: u.ips,
      ua_kinds: u.uaKinds,
      regions: regionCountForFetchUser(deps, u.ipList),
      families: u.families,
      last_fetch: u.last,
    }
  })
  const metric = (r: (typeof rows)[number]) =>
    sort === 'ips' ? r.ips : sort === 'ua_kinds' ? r.ua_kinds : sort === 'failures' ? r.failures : r.fetches
  rows.sort((a, b) => {
    const primary = sort === 'last' ? b.last_fetch.localeCompare(a.last_fetch) : metric(b) - metric(a)
    if (primary !== 0) return primary
    const tie = b.last_fetch.localeCompare(a.last_fetch)
    if (tie !== 0) return tie
    return a.user_id.localeCompare(b.user_id)
  })
  return {
    window: w.window,
    since: w.since,
    sort,
    subscribers: rows.slice(0, RANK_LIMIT),
  }
}

function plainIPSet(list: Array<{ ip: string; shared?: boolean }>, onlyShared: boolean) {
  const out = new Set<string>()
  for (const row of list) {
    if (onlyShared && !row.shared) continue
    const ip = normIP(row.ip)
    if (ip) out.add(ip)
  }
  return out
}

function overlapCount(a: Set<string>, b: Set<string>) {
  let n = 0
  for (const k of a) if (b.has(k)) n++
  return n
}

function datacenterHits(deps: TraceDeps, list: Array<{ ip: string; count: number }>) {
  let n = 0
  for (const row of list) {
    const ip = normIP(row.ip)
    if (!ip) continue
    if (deps.geoOf(ip).kind === 'datacenter') n += row.count
  }
  return n
}

function combineOneAccount(
  userId: string,
  a: AuditUserAgg | undefined,
  f: FetchUserAgg | undefined,
  deps: TraceDeps,
) {
  const aList = a?.ipList ?? []
  const fList = f?.ipList ?? []
  const linked = (a?.ips ?? 0) + (f?.ips ?? 0) - overlapCount(plainIPSet(aList, false), plainIPSet(fList, false))
  const shared = (a?.sharedIPs ?? 0) + (f?.sharedIPs ?? 0) - overlapCount(plainIPSet(aList, true), plainIPSet(fList, true))
  let last = a?.last ?? ''
  if (f?.last && f.last > last) last = f.last
  return {
    user_id: userId,
    email: '',
    status: '',
    linked_ips: Math.max(linked, 0),
    logins: a?.logins ?? 0,
    login_ips: a?.loginIPs ?? 0,
    fetch_ips: f?.ips ?? 0,
    shared_ips: Math.max(shared, 0),
    ua_kinds: (a?.uaKinds ?? 0) + (f?.uaKinds ?? 0),
    datacenter_hits: datacenterHits(deps, aList) + datacenterHits(deps, fList),
    last_seen: last,
  }
}

function accountSortPair(sort: string): { auditOnly: boolean; fetchOnly: boolean } {
  switch (sort) {
    case 'logins':
    case 'login_ips':
      return { auditOnly: true, fetchOnly: false }
    case 'fetch_ips':
      return { auditOnly: false, fetchOnly: true }
    default:
      return { auditOnly: false, fetchOnly: false }
  }
}

function accountMetric(row: ReturnType<typeof combineOneAccount>, sort: string): number {
  switch (sort) {
    case 'linked_ips':
      return row.linked_ips
    case 'logins':
      return row.logins
    case 'login_ips':
      return row.login_ips
    case 'fetch_ips':
      return row.fetch_ips
    case 'shared_ips':
      return row.shared_ips
    case 'ua_kinds':
      return row.ua_kinds
    case 'datacenter_hits':
      return row.datacenter_hits
    default:
      return 0
  }
}

export function buildAccounts(deps: TraceDeps, w: { window: string; since: string; sinceMs: number }, sort: string) {
  const auditUsers = buildAuditUsers(deps, w.sinceMs)
  const fetchUsers = buildFetchUsers(deps, w.sinceMs)
  const { auditOnly, fetchOnly } = accountSortPair(sort)
  const ids = new Set<string>()
  if (auditOnly) for (const id of auditUsers.keys()) ids.add(id)
  else if (fetchOnly) for (const id of fetchUsers.keys()) ids.add(id)
  else {
    for (const id of auditUsers.keys()) ids.add(id)
    for (const id of fetchUsers.keys()) ids.add(id)
  }
  const rows = [...ids].map((id) => {
    const row = combineOneAccount(id, auditUsers.get(id), fetchUsers.get(id), deps)
    const ref = userRef(deps, id)
    row.email = ref.email
    row.status = ref.status
    return row
  })
  rows.sort((a, b) => {
    const cmp = accountMetric(b, sort) - accountMetric(a, sort)
    if (cmp !== 0) return cmp
    const t = b.last_seen.localeCompare(a.last_seen)
    if (t !== 0) return t
    return a.user_id.localeCompare(b.user_id)
  })
  return { window: w.window, since: w.since, sort, accounts: rows.slice(0, RANK_LIMIT) }
}
