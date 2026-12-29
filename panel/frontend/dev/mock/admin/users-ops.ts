import { randomInt, randomUUID } from 'node:crypto'
import type { Json, MockContext, MockResult, MockRoute } from '../types.ts'
import { parseUsersFilter, type MockUserFilter } from './users-filter.ts'
import type { Group, Sub, User } from './users.ts'
import { mockNow, mockDate } from '../clock.ts'
import { passwordProblem } from '../../../src/core/password.ts'

export interface UsersStore {
  users: User[]
  groups: Group[]
  /** 当前订阅：与后端 currentSubscriptionSQL 同一挑法 */
  current(u: User): Sub | undefined
  /** 用户筛选条件是否都满足：与用户列表是同一份（users.ts 的 matchesUserFilter） */
  matches(u: User, f: MockUserFilter): boolean
  effectiveLimit(s: Sub): number
  /** 把这个组列入「仅限用户组」名单的权限组（R104，来自节点假后端） */
  exclusivePools(groupId: string): Array<{ id: string; name: string }>
}

// ---------------------------------------------------------------------------
// 工具
// ---------------------------------------------------------------------------
const DAY = 86_400_000
const GiB = 1024 ** 3
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i
const runes = (v: string) => [...v].length

function envelope(code: string, message: string, fields?: Record<string, string>) {
  return { error: { code, message, ...(fields ? { fields } : {}) } }
}
const err = (status: number, code: string, message: string, fields?: Record<string, string>): MockResult => ({ status, body: envelope(code, message, fields) })

/** 与后端 DisallowUnknownFields 一致：多一个字段就 400 */
function unknownField(body: Json, allowed: readonly string[]): string | null {
  return Object.keys(body).find((k) => !allowed.includes(k)) ?? null
}

// ---------------------------------------------------------------------------
// 批量筛选：预览、导出、群发、封禁共用，条件就是用户列表的 filter（identity 的 ParseUserFilter + bulkQuery）
// ---------------------------------------------------------------------------
const BULK_STATUSES = ['active', 'suspended', 'banned']

type BulkParsed = { ok: true; filter: MockUserFilter; match: (u: User) => boolean } | { ok: false; res: MockResult }

/** raw 是 filter 的 JSON 串（空串是不筛）。批量运营多两条规矩：状态只收 active / suspended / banned，不给状态也只圈这三种（即不圈已注销）。
 *  与 Go 的小差别：Go 先报批量状态再报其它取值错，这里解析器一次报全，两者同时有错时只看到其它取值错 */
function bulkFilterOf(store: UsersStore, raw: string): BulkParsed {
  const parsed = parseUsersFilter(raw)
  if (!parsed.ok) return { ok: false, res: err(422, 'validation_failed', '请求参数校验未通过', parsed.fields) }
  const f = parsed.filter
  if (f.status.some((st) => !BULK_STATUSES.includes(st))) {
    return { ok: false, res: err(422, 'validation_failed', '请求参数校验未通过', { status: '批量运营的状态只能是 active、suspended 或 banned' }) }
  }
  return { ok: true, filter: f, match: (u) => BULK_STATUSES.includes(u.status) && store.matches(u, f) }
}

/** 请求体里的 filter 对象 → JSON 串；没给或 null 是不筛 */
function filterText(v: unknown): string {
  return v === undefined || v === null ? '' : JSON.stringify(v)
}

/** 有没有任何筛选条件（空白文字、零邀请人数不算），对应 Go 的 userFilterDigest 非空 */
function hasCondition(f: MockUserFilter): boolean {
  return Boolean(
    f.q.trim() || f.status.length || f.group_id || f.sub_state || f.email_domain.trim() || f.referrer.trim() || f.note.trim() || f.plan_id ||
      f.invitees_min > 0 ||
      [f.email_verified, f.never_logged_in, f.has_referrer, f.has_note, f.trial, f.created_from, f.created_to, f.last_login_from, f.last_login_to, f.expire_from, f.expire_to, f.balance_min, f.balance_max].some((v) => v !== undefined),
  )
}

const byNewest = (a: User, b: User) => b.created_at.localeCompare(a.created_at)

/** Go 的 csv.Writer：含逗号、引号、换行的格加引号 */
function csvLine(cells: readonly string[]): string {
  return cells.map((c) => (/[",\r\n]/.test(c) ? `"${c.replace(/"/g, '""')}"` : c)).join(',')
}
const goTime = (iso: string) => iso.slice(0, 16).replace('T', ' ')

// ---------------------------------------------------------------------------
// 路由
// ---------------------------------------------------------------------------
// 批量生成任务（identity/model UserGenerationJob）：进度按时间往前走，结果 24 小时后清除
interface GenerationJob {
  id: string
  actor_id: string
  total: number
  email_prefix: string
  email_domain: string
  group_id: string | null
  reason: string
  created: number
  users: Array<{ email: string; password: string }>
}
const JOB_STEP_MS = 60
const RESULT_TTL_MS = DAY

function jobView(j: GenerationJob) {
  const elapsed = mockNow() - j.created
  const completed = Math.min(j.total, Math.floor(elapsed / JOB_STEP_MS))
  const done = completed === j.total
  const finishedAt = done ? j.created + j.total * JOB_STEP_MS : null
  const expires = finishedAt === null ? null : finishedAt + RESULT_TTL_MS
  return {
    id: j.id,
    actor_id: j.actor_id,
    status: done ? 'succeeded' : completed > 0 ? 'running' : 'queued',
    total: j.total,
    completed,
    failed: 0,
    email_prefix: j.email_prefix,
    email_domain: j.email_domain,
    group_id: j.group_id,
    reason: j.reason,
    error: null,
    result_available: completed > 0 && (expires === null || mockNow() < expires),
    result_expires_at: expires === null ? null : new Date(expires).toISOString(),
    created_at: new Date(j.created).toISOString(),
    started_at: completed > 0 ? new Date(j.created).toISOString() : null,
    finished_at: finishedAt === null ? null : new Date(finishedAt).toISOString(),
  }
}

export function opsRoutes(store: UsersStore): Record<string, MockRoute> {
  const { users, groups } = store
  const generationJobs: GenerationJob[] = []
  // window_minutes：R103 设备识别窗口（5 / 10 / 30 / 60，缺省 5）
  const device = { mode: 'loose' as 'loose' | 'strict', grace: 1, window_minutes: 5 }

  const slug = (name: string) => {
    const s = name
      .toLowerCase()
      .replace(/[ _-]/g, '-')
      .replace(/[^a-z0-9-]/g, '')
      .replace(/^-+|-+$/g, '')
    return s || `group-${randomUUID().slice(0, 8)}`
  }

  return {
    // ---- 用户组：无幂等 -----------------------------
    'POST /v1/user-groups': async (ctx) => {
      const body = await ctx.body()
      if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      const extra = unknownField(body, ['name', 'code', 'description'])
      if (extra) return ctx.fail(400, 'bad_request', `请求体包含未知字段 "${extra}"`)
      const name = typeof body.name === 'string' ? body.name.trim() : ''
      if (!name) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { name: '分组名必填' })
      const code = (typeof body.code === 'string' ? body.code.trim() : '') || slug(name)
      if (groups.some((g) => g.code === code)) return ctx.fail(409, 'conflict', '这个分组标识已存在')
      const id = randomUUID()
      groups.push({ id, code, name, description: typeof body.description === 'string' ? body.description : '', status: 'active', plans: 0, coupons: 0 })
      ctx.send(200, { id })
    },

    // 编辑：code 被忽略，不允许改
    'POST /v1/user-groups/:id': async (ctx) => {
      const body = await ctx.body()
      if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      const extra = unknownField(body, ['name', 'code', 'description'])
      if (extra) return ctx.fail(400, 'bad_request', `请求体包含未知字段 "${extra}"`)
      const name = typeof body.name === 'string' ? body.name.trim() : ''
      if (!name) return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { name: '分组名必填' })
      const g = groups.find((x) => x.id === ctx.params.id)
      if (!g) return ctx.fail(404, 'not_found', '资源不存在或无权访问')
      g.name = name
      g.description = typeof body.description === 'string' ? body.description : ''
      ctx.send(200, { id: g.id })
    },

    // 启停：无幂等；停用只挡新成员
    'POST /v1/user-groups/:id/status': async (ctx) => {
      const body = await ctx.body()
      if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      const extra = unknownField(body, ['disabled'])
      if (extra) return ctx.fail(400, 'bad_request', `请求体包含未知字段 "${extra}"`)
      if (typeof body.disabled !== 'boolean') return ctx.fail(422, 'validation_failed', '请求参数校验未通过', { disabled: '必填' })
      const g = groups.find((x) => x.id === ctx.params.id)
      if (!g) return ctx.fail(404, 'not_found', '资源不存在或无权访问')
      g.status = body.disabled ? 'disabled' : 'active'
      ctx.send(200, { ok: true })
    },

    // 删除：权限组名单、成员、套餐可见性、优惠券限定任一不为 0 回 409；专属价没卖过的随组删除，卖过的回 409（提示改用停用）
    'DELETE /v1/user-groups/:id': (ctx) => {
      const k = groups.findIndex((x) => x.id === ctx.params.id)
      if (k < 0) return ctx.fail(404, 'not_found', '资源不存在或无权访问')
      const g = groups[k]!
      // R104：先看权限组的限定名单（否则名单变空会让池悄悄对所有人开放），再看成员与各类引用
      const pool = store.exclusivePools(g.id)[0]
      if (pool) return ctx.fail(409, 'conflict', `权限组「${pool.name}」限定了这个分组，先在权限组里把它移出名单再删`)
      if (users.some((u) => u.group_id === g.id)) return ctx.fail(409, 'conflict', '这个分组下还有用户，先把他们移出去')
      if (g.plans > 0) return ctx.fail(409, 'conflict', '还有在售或草稿套餐按这个分组控制可见性，先解除')
      if (g.coupons > 0) return ctx.fail(409, 'conflict', '还有优惠券限定了这个分组，先解除')
      groups.splice(k, 1)
      ctx.send(200, { ok: true })
    },

    // ---- 批量运营 -----------------------------------------------------------
    // 预览：只要读权限，鼓励多用
    'POST /v1/users/bulk/preview': async (ctx) => {
      const body = await ctx.body()
      if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      const extra = unknownField(body, ['filter'])
      if (extra) return ctx.fail(400, 'bad_request', `请求体包含未知字段 "${extra}"`)
      const f = bulkFilterOf(store, filterText(body.filter))
      if (!f.ok) return ctx.send(f.res.status, f.res.body)
      const hits = users.filter(f.match).sort(byNewest)
      const sample = hits.slice(0, 10)
      ctx.send(200, {
        total: hits.length,
        samples: sample.map((u) => u.email),
        sample_rows: sample.map((u) => {
          const cs = store.current(u)
          return { email: u.email, plan_name: cs?.plan_name ?? null, current_period_end: cs?.current_period_end ?? null, permanent: cs?.permanent ?? false }
        }),
      })
    },

    // 导出：无幂等；limit 默认 10000、最大 50000，超出静默截断
    'GET /v1/users/bulk/export': (ctx) => {
      const f = bulkFilterOf(store, ctx.query.get('filter') ?? '')
      if (!f.ok) return ctx.send(f.res.status, f.res.body)
      let limit = Number.parseInt(ctx.query.get('limit') ?? '', 10)
      if (!(limit > 0 && limit <= 50000)) limit = 10000
      const groupName = (id: string | null) => groups.find((g) => g.id === id)?.name ?? ''
      const lines = users
        .filter(f.match)
        .sort(byNewest)
        .slice(0, limit)
        .map((u) =>
          csvLine([
            u.email,
            u.status,
            groupName(u.group_id),
            String(u.subs.filter((s) => s.status === 'active').length),
            String(u.subs.length),
            (u.subs.reduce((sum, s) => sum + s.amount, 0) / 100).toFixed(2),
            goTime(u.created_at),
            u.last_login_at ? goTime(u.last_login_at) : '',
          ]),
        )
      const text = '\uFEFF' + [csvLine(['邮箱', '状态', '分组', '生效订阅', '订单数', '累计实付', '注册时间', '最近登录']), ...lines].join('\n') + '\n'
      ctx.sendRaw(200, { contentType: 'text/csv; charset=utf-8', text, headers: { 'Content-Disposition': 'attachment; filename="users.csv"' } })
    },

    // 批量生成：幂等 user_bulk_generate。是后台任务（identity/service
    // SubmitGeneration）：回 202 与任务；账号在这里一次建好，进度按时间往前走（每 60ms 一个）
    'POST /v1/users/bulk/generate': async (ctx) => {
      const body = await ctx.body()
      await ctx.idempotent('user_bulk_generate', () => {
        if (!body) return err(400, 'bad_request', '请求体不是合法的 JSON')
        const extra = unknownField(body, ['count', 'email_prefix', 'email_domain', 'group_id', 'reason'])
        if (extra) return err(400, 'bad_request', `请求体包含未知字段 "${extra}"`)
        const count = typeof body.count === 'number' ? body.count : 0
        const prefix = typeof body.email_prefix === 'string' ? body.email_prefix.trim().toLowerCase() : ''
        const domain = typeof body.email_domain === 'string' ? body.email_domain.trim().toLowerCase() : ''
        const reason = typeof body.reason === 'string' ? body.reason.trim() : ''
        const groupId = typeof body.group_id === 'string' ? body.group_id.trim() : ''
        const invalid = (fields: Record<string, string>) => err(422, 'validation_failed', '请求参数校验未通过', fields)
        if (!Number.isInteger(count) || count < 1 || count > 500) return invalid({ count: '一次生成 1 到 500 个。更多请分批提交' })
        if (!/^[a-z0-9-]{1,20}$/.test(prefix)) return invalid({ email_prefix: '前缀只能用小写字母、数字和短横线，1 到 20 位' })
        if (domain.length < 4 || domain.length > 63 || !domain.includes('.') || !/^[a-z0-9.-]+$/.test(domain)) return invalid({ email_domain: '域名格式不正确' })
        // 生成原因 11-10 起选填，只限上限
        if (runes(reason) > 500) return invalid({ reason: '原因最多 500 个字' })
        if (groupId && !UUID.test(groupId)) return invalid({ group_id: '分组标识格式不正确' })
        if (groupId && !groups.some((g) => g.id === groupId)) return invalid({ group_id: '分组不存在' })
        if (groupId && groups.find((g) => g.id === groupId)!.status === 'disabled') return invalid({ group_id: '分组已停用' })
        const alphabet = 'abcdefghijkmnpqrstuvwxyz23456789'
        const pick = (n: number, from: string) => Array.from({ length: n }, () => from[randomInt(from.length)]).join('')
        const made: Array<{ email: string; password: string }> = []
        while (made.length < count) {
          const email = `${prefix}-${pick(8, alphabet)}@${domain}`
          if (users.some((u) => u.email === email)) continue
          const password = pick(16, 'ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnpqrstuvwxyz23456789@#%+=')
          users.push({
            id: randomUUID(),
            email,
            display_name: null,
            status: 'active',
            group_id: groupId || null,
            created_at: mockDate().toISOString(),
            last_login_at: null,
            email_verified: true,
            balance: 0,
            currency: 'CNY',
            subs: [],
            referrer: null,
            telegram: null,
            is_admin: false,
          })
          made.push({ email, password })
        }
        const job: GenerationJob = {
          id: randomUUID(),
          actor_id: ctx.user.userId,
          total: count,
          email_prefix: prefix,
          email_domain: domain,
          group_id: groupId || null,
          reason,
          created: mockNow(),
          users: made,
        }
        generationJobs.unshift(job)
        return { status: 202, body: jobView(job) }
      })
    },
    // 新建单个用户（identity AdminCreateUser）：普通用户口令规则，邮箱已存在 409，停用组 422，回 201 {id, email}
    'POST /v1/users': async (ctx) => {
      const body = await ctx.body()
      await ctx.idempotent('user_admin_create', () => {
        if (!body) return err(400, 'bad_request', '请求体不是合法的 JSON')
        const extra = unknownField(body, ['email', 'password', 'group_id'])
        if (extra) return err(400, 'bad_request', `请求体包含未知字段 "${extra}"`)
        const email = typeof body.email === 'string' ? body.email.trim().toLowerCase() : ''
        const password = typeof body.password === 'string' ? body.password : ''
        const groupId = typeof body.group_id === 'string' ? body.group_id.trim() : ''
        const invalid = (fields: Record<string, string>) => err(422, 'validation_failed', '请求参数校验未通过', fields)
        if (!/^[^@\s]+@[^@\s]+\.[^@\s]+$/.test(email) || email.endsWith('@deleted.invalid')) return invalid({ email: '邮箱格式不正确' })
        const problem = passwordProblem(password)
        if (problem) return invalid({ password: problem })
        if (groupId && !UUID.test(groupId)) return invalid({ group_id: '分组标识格式不正确' })
        if (groupId && !groups.some((g) => g.id === groupId)) return invalid({ group_id: '分组不存在' })
        if (groupId && groups.find((g) => g.id === groupId)!.status === 'disabled') return invalid({ group_id: '分组已停用' })
        if (users.some((u) => u.email === email)) return err(409, 'conflict', '该邮箱已注册')
        const id = randomUUID()
        users.unshift({
          id,
          email,
          display_name: null,
          status: 'active',
          group_id: groupId || null,
          created_at: mockDate().toISOString(),
          last_login_at: null,
          email_verified: true,
          balance: 0,
          currency: 'CNY',
          subs: [],
          referrer: null,
          telegram: null,
          is_admin: false,
        })
        return { status: 201, body: { id, email } }
      })
    },
    'GET /v1/users/bulk/generate/jobs': (ctx) => {
      ctx.send(200, { jobs: generationJobs.slice(0, 20).map(jobView) })
    },
    'GET /v1/users/bulk/generate/jobs/:id/result': (ctx) => {
      const job = generationJobs.find((j) => j.id === ctx.params.id)
      // 别人的任务与不存在的任务同一个 404（只有提交人能下载）
      if (!job || job.actor_id !== ctx.user.userId) return ctx.fail(404, 'not_found', '资源不存在或无权访问')
      const view = jobView(job)
      if (!view.result_available) return ctx.fail(409, 'conflict', '结果不可下载：任务还没生成出账号，或结果已超过 24 小时被清除')
      const lines = job.users.slice(0, view.completed).map((u) => csvLine([u.email, u.password]))
      const text = '\uFEFF' + [csvLine(['邮箱', '初始密码']), ...lines].join('\n') + '\n'
      ctx.sendRaw(200, { contentType: 'text/csv; charset=utf-8', text, headers: { 'Content-Disposition': 'attachment; filename="generated-users.csv"' } })
    },
    'GET /v1/users/bulk/generate/jobs/:id': (ctx) => {
      const job = generationJobs.find((j) => j.id === ctx.params.id)
      if (!job) return ctx.fail(404, 'not_found', '资源不存在或无权访问')
      ctx.send(200, jobView(job))
    },
    'POST /v1/users/bulk/mail': async (ctx) => {
      const body = await ctx.body()
      await ctx.idempotent('user_bulk_mail', () => {
        if (!body) return err(400, 'bad_request', '请求体不是合法的 JSON')
        const extra = unknownField(body, ['filter', 'subject', 'body'])
        if (extra) return err(400, 'bad_request', `请求体包含未知字段 "${extra}"`)
        const f = bulkFilterOf(store, filterText(body.filter))
        if (!f.ok) return f.res
        const subject = typeof body.subject === 'string' ? body.subject.trim() : ''
        const text = typeof body.body === 'string' ? body.body.trim() : ''
        if (runes(subject) < 1 || runes(subject) > 200) return err(422, 'validation_failed', '请求参数校验未通过', { subject: '主题必填，不超过 200 字' })
        if (runes(text) < 1 || runes(text) > 20000) return err(422, 'validation_failed', '请求参数校验未通过', { body: '正文必填，不超过 20000 字' })
        const hits = users.filter(f.match)
        if (hits.length === 0) return err(422, 'validation_failed', '这个筛选条件下没有用户，先用预览确认一下')
        if (hits.length > 20000) return err(422, 'validation_failed', '一次最多群发 20000 人，请缩小范围分批发送')
        // 关掉营销邮件偏好的人被跳过：种子里每 9 个有一个
        const skipped = hits.filter((u) => users.indexOf(u) % 9 === 4).length
        return { status: 200, body: { queued: hits.length - skipped, skipped } }
      })
    },
    // 单独给一个用户发邮件：幂等 user_mail；先校验再动状态，不看营销偏好
    'POST /v1/users/:id/mail': async (ctx) => {
      const body = await ctx.body()
      await ctx.idempotent('user_mail', () => {
        const target = users.find((u) => u.id === ctx.params.id)
        if (!target) return err(404, 'not_found', '资源不存在或无权访问')
        if (!body) return err(400, 'bad_request', '请求体不是合法的 JSON')
        const extra = unknownField(body, ['subject', 'body'])
        if (extra) return err(400, 'bad_request', `请求体包含未知字段 "${extra}"`)
        const subject = typeof body.subject === 'string' ? body.subject.trim() : ''
        const text = typeof body.body === 'string' ? body.body.trim() : ''
        if (runes(subject) < 1 || runes(subject) > 200 || /[\r\n\0]/.test(subject)) {
          return err(422, 'validation_failed', '请求参数校验未通过', { subject: '主题必填，不超过 200 字，不能换行' })
        }
        if (runes(text) < 1 || runes(text) > 20000) return err(422, 'validation_failed', '请求参数校验未通过', { body: '正文必填，不超过 20000 字' })
        return { status: 200, body: { queued: true } }
      })
    },

    // 批量封禁：幂等 user_bulk_ban
    'POST /v1/users/bulk/ban': async (ctx) => {
      const body = await ctx.body()
      await ctx.idempotent('user_bulk_ban', () => {
        if (!body) return err(400, 'bad_request', '请求体不是合法的 JSON')
        const extra = unknownField(body, ['filter', 'expected_total', 'reason'])
        if (extra) return err(400, 'bad_request', `请求体包含未知字段 "${extra}"`)
        const f = bulkFilterOf(store, filterText(body.filter))
        if (!f.ok) return f.res

        // 没有任何筛选条件 422 fields.filter
        if (!hasCondition(f.filter)) {
          return err(422, 'validation_failed', '请求参数校验未通过', { filter: '批量封禁至少要选一个筛选条件' })
        }

        // 封禁原因 11-10 起选填，只限上限
        const reason = typeof body.reason === 'string' ? body.reason.trim() : ''
        if (runes(reason) > 500) {
          return err(422, 'validation_failed', '请求参数校验未通过', { reason: '原因最多 500 个字' })
        }

        const expectedTotal = typeof body.expected_total === 'number' ? body.expected_total : null
        const hits = users.filter(f.match)

        if (expectedTotal === null || hits.length !== expectedTotal) {
          return err(409, 'conflict', `命中人数变了（预览时 ${expectedTotal ?? 0} 人，现在 ${hits.length} 人），请重新预览`)
        }
        if (expectedTotal > 500) {
          return err(422, 'validation_failed', '请求参数校验未通过', { expected_total: '一次最多封禁 500 人，请收窄条件' })
        }

        let banned = 0
        const skipped: Record<string, number> = {}
        const inc = (key: string) => {
          skipped[key] = (skipped[key] ?? 0) + 1
        }

        for (const u of hits) {
          if (u.id === ctx.user.userId) {
            inc('self')
          } else if (u.is_admin) {
            inc('admin')
          } else if (u.status === 'banned') {
            inc('already_banned')
          } else if (u.status === 'deleted') {
            inc('deleted')
          } else {
            u.status = 'banned'
            banned++
          }
        }

        return { status: 200, body: { banned, skipped } }
      })
    },

    // ---- 设备策略 -----------------------------------------------------------
    'GET /v1/devices': (ctx) => {
      const rows = users
        .flatMap((u) => u.subs.filter((s) => s.status === 'active').map((s) => ({ u, s })))
        .sort((a, b) => b.s.online_devices - a.s.online_devices || b.s.created_at.localeCompare(a.s.created_at))
        .slice(0, 200)
        .map(({ u, s }, k) => {
          const limit = store.effectiveLimit(s)
          return {
            subscription_id: s.id,
            user_id: u.id,
            email: u.email,
            plan: s.plan_name,
            limit,
            online: s.online_devices,
            nodes: s.online_devices ? 1 + (k % Math.min(3, s.online_devices)) : 0,
            overridden: s.device_limit_override !== null,
            exceeded: limit > 0 && s.online_devices > limit + device.grace,
            last_seen_at: s.online_devices ? new Date(mockNow() - ((k * 37) % 290) * 1000).toISOString() : null,
          }
        })
      ctx.send(200, { devices: rows, mode: device.mode, grace: device.grace, window_minutes: device.window_minutes })
    },

    // 全局模式：无幂等；grace 只在传了时写
    'POST /v1/settings/device-limit': async (ctx) => {
      const body = await ctx.body()
      if (!body) return ctx.fail(400, 'bad_request', '请求体不是合法的 JSON')
      const extra = unknownField(body, ['mode', 'grace', 'window_minutes'])
      if (extra) return ctx.fail(400, 'bad_request', `请求体包含未知字段 "${extra}"`)
      if (body.mode !== 'loose' && body.mode !== 'strict') return ctx.fail(422, 'validation_failed', '模式只能是 loose 或 strict')
      const grace = body.grace
      if (grace !== undefined && grace !== null && !(typeof grace === 'number' && Number.isInteger(grace) && grace >= 0 && grace <= 5)) return ctx.fail(422, 'validation_failed', '宽容值需在 0 到 5 之间')
      // R103：省略 = 不改，其它值 422
      const win = body.window_minutes
      if (win !== undefined && win !== null && ![5, 10, 30, 60].includes(win as number)) return ctx.fail(422, 'validation_failed', '设备识别窗口只能是 5、10、30 或 60 分钟')
      device.mode = body.mode
      if (typeof grace === 'number') device.grace = grace
      if (typeof win === 'number') device.window_minutes = win
      ctx.send(200, { ok: true })
    },

    // 手动重置（按份）：幂等 traffic_manual_reset；
    // path 是订阅 id，只清这一份的本期已用，且这一份必须 status=active（试用不行）
    'POST /v1/subscriptions/:id/traffic-reset': async (ctx) => {
      const body = await ctx.body()
      await ctx.idempotent('traffic_manual_reset', () => {
        if (!body) return err(400, 'bad_request', '请求体不是合法的 JSON')
        const extra = unknownField(body, ['note'])
        if (extra) return err(400, 'bad_request', `请求体包含未知字段 "${extra}"`)
        if (!UUID.test(ctx.params.id!)) return err(404, 'not_found', '资源不存在或无权访问')
        // 重置原因 11-10 起选填，只限上限
        const note = typeof body.note === 'string' ? body.note.trim() : ''
        if (runes(note) > 500) return err(422, 'validation_failed', '请求参数校验未通过', { note: '原因最多 500 个字' })
        const u = users.find((x) => x.subs.some((s) => s.id === ctx.params.id))
        const sub = u?.subs.find((s) => s.id === ctx.params.id)
        if (!u || !sub) return err(404, 'not_found', '资源不存在或无权访问')
        if (sub.status !== 'active') return err(422, 'validation_failed', '这份订阅没有在生效中，不能重置流量')
        const freed = sub.traffic_used
        sub.traffic_used = 0
        return { status: 200, body: { reset: true, freed_bytes: freed } }
      })
    },

    // 加时长：幂等 subscription_admin_extend（billing.ExtendSubscriptionAsAdmin）。
    // 先解码（多余字段 400），再校验天数与原因（422 带 fields），再找订阅（404）、判状态（409）与到期时间（422 无 fields）
    'POST /v1/subscriptions/:id/extend': async (ctx) => {
      const body = await ctx.body()
      await ctx.idempotent('subscription_admin_extend', () => {
        if (!body) return err(400, 'bad_request', '请求体不是合法的 JSON')
        const extra = unknownField(body, ['days', 'reason'])
        if (extra) return err(400, 'bad_request', '请求体不是合法的 JSON')
        const days = typeof body.days === 'number' && Number.isInteger(body.days) ? body.days : 0
        const reason = typeof body.reason === 'string' ? body.reason.trim() : ''
        const fields: Record<string, string> = {}
        if (days < 1 || days > 3650) fields.days = '天数是 1 到 3650 之间的整数'
        if (runes(reason) > 500) fields.reason = '原因最多 500 个字'
        if (Object.keys(fields).length) return err(422, 'validation_failed', '请求参数校验未通过', fields)
        const owner = UUID.test(ctx.params.id!) ? users.find((u) => u.subs.some((s) => s.id === ctx.params.id)) : undefined
        const sub = owner?.subs.find((s) => s.id === ctx.params.id)
        if (!owner || !sub) return err(404, 'not_found', '资源不存在或无权访问')
        if (sub.status !== 'active') return err(409, 'conflict', '只有生效中的订阅可以延长时长')
        if (!sub.current_period_end) return err(422, 'validation_failed', '这条订阅没有到期时间，不需要延长')
        const previous = sub.current_period_end
        const end = new Date(Math.max(Date.parse(previous), mockNow()) + days * DAY).toISOString()
        sub.current_period_end = end
        return { status: 200, body: { subscription_id: sub.id, user_email: owner.email, days, previous_end: previous, period_end: end } }
      })
    },
    // 加流量：幂等 subscription_admin_traffic_grant；
    // 送的量单独记、不动上限（剩余 = 上限 + 送的 − 已用）；回执里的 bonus_bytes 是加完后这一份本期送的量合计
    'POST /v1/subscriptions/:id/traffic-pack': async (ctx) => {
      const body = await ctx.body()
      await ctx.idempotent('subscription_admin_traffic_grant', () => {
        if (!body) return err(400, 'bad_request', '请求体不是合法的 JSON')
        const extra = unknownField(body, ['bytes', 'reason'])
        if (extra) return err(400, 'bad_request', `请求体包含未知字段 "${extra}"`)
        const bytes = typeof body.bytes === 'number' && Number.isInteger(body.bytes) ? body.bytes : 0
        const reason = typeof body.reason === 'string' ? body.reason.trim() : ''
        const fields: Record<string, string> = {}
        if (bytes < 1 || bytes > 10 * 1024 * GiB) fields.bytes = '流量要大于 0，一次最多 10240 GB'
        if (runes(reason) > 500) fields.reason = '原因最多 500 个字'
        if (Object.keys(fields).length) return err(422, 'validation_failed', '请求参数校验未通过', fields)
        const owner = UUID.test(ctx.params.id!) ? users.find((u) => u.subs.some((s) => s.id === ctx.params.id)) : undefined
        const sub = owner?.subs.find((s) => s.id === ctx.params.id)
        if (!owner || !sub) return err(404, 'not_found', '资源不存在或无权访问')
        if (sub.status !== 'active') return err(422, 'validation_failed', '这一份订阅不在生效中')
        sub.bonus_bytes = (sub.bonus_bytes ?? 0) + bytes
        return {
          status: 200,
          body: {
            subscription_id: sub.id,
            user_id: owner.id,
            user_email: owner.email,
            granted_bytes: bytes,
            bonus_bytes: sub.bonus_bytes,
          },
        }
      })
    },
  } satisfies Record<string, (ctx: MockContext) => void | Promise<void>>
}
