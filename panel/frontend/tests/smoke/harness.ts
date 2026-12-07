import { appendFileSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { ZodError, type ZodType } from 'zod'
import { beforeAll, describe, it } from 'vitest'
import { createApiClient, type ApiClient, type QueryParams } from '../../src/core/api'
import { isApiError } from '../../src/core/api-error'
import type { TokenStore } from '../../src/core/token'

// ============================================================================
//  状态目录
// ============================================================================

const dir = process.env.SMOKE_STATE
if (!dir) throw new Error('SMOKE_STATE 未设置：先 run-smoke-stack.sh up 与 seed.ts')

function readEnvFile(path: string): Record<string, string> {
  const out: Record<string, string> = {}
  for (const line of readFileSync(path, 'utf8').split('\n')) {
    const m = /^([A-Z0-9_]+)=(.*)$/.exec(line)
    if (m) out[m[1]!] = m[2]!
  }
  return out
}

const env = readEnvFile(join(dir, 'smoke.env'))

export interface SeedState {
  customer: { email: string; password: string; user_id: string }
  invitee_id: string
  pool_id: string
  server_id: string
  node_id: string
  plan_id: string
  price_id: string
  order_id: string
  pending_order_id: string
  subscription_id: string
  ticket_id: string
  announcement_id: string
  page_slug: string
  gift_card_id: string
  coupon_id: string
  coupon_order_id: string
  one_time_plan_id: string
  one_time_price_id: string
  one_time_subscription_id: string
  hook_code: string
  provider_code: string
}

export const state = {
  /** 状态目录：插件接收端的落盘文件也在这里 */
  dir,
  admin: env.SMOKE_ADMIN_BASE!,
  customer: env.SMOKE_PUBLIC_BASE!,
  adminEmail: env.SMOKE_ADMIN_EMAIL!,
  adminPassword: env.SMOKE_ADMIN_PASSWORD!,
  redis: { container: env.SMOKE_REDIS_CONTAINER!, password: env.SMOKE_REDIS_PASSWORD! },
  nodesimStatus: join(dir, 'nodesim', 'status.json'),
  seed: JSON.parse(readFileSync(join(dir, 'seed.json'), 'utf8')) as SeedState,
}

// ============================================================================
//  客户端：页面的 createApiClient，令牌放内存，响应原文按 URL 留一份供报错引用
// ============================================================================

const lastBody = new Map<string, string>()

function memoryTokens(): TokenStore {
  let token: string | null = null
  return {
    get: () => token,
    set: (t) => (token = t),
    clear: () => (token = null),
    hasSessionHint: () => token !== null,
    subscribe: () => () => {},
    onPeerSignIn: () => () => {},
  }
}

// 后台请求之间留 300ms，与 seed.ts 同一节奏，免得一口气打满按路由的限流
let lastAdminCall = 0
async function paced(base: string): Promise<void> {
  if (base !== state.admin) return
  const wait = lastAdminCall + 300 - Date.now()
  if (wait > 0) await new Promise((r) => setTimeout(r, wait))
  lastAdminCall = Date.now()
}

async function login(base: string, email: string, password: string): Promise<string> {
  await paced(base)
  const res = await fetch(`${base}/v1/auth/login`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ email, password }),
  })
  if (res.status !== 200) throw new Error(`${base} 登录返回 ${res.status}：${(await res.text()).slice(0, 200)}`)
  return ((await res.json()) as { access_token: string }).access_token
}

// 每个身份登录一次
const tokens: Record<App, string> = {
  admin: await login(state.admin, state.adminEmail, state.adminPassword),
  customer: await login(state.customer, state.seed.customer.email, state.seed.customer.password),
}
export type App = 'admin' | 'customer'
const baseOf = (app: App): string => (app === 'admin' ? state.admin : state.customer)

/** 最近一次响应的头，按 URL 记（写路径冒烟要看 Idempotency-Replayed） */
export const lastHeaders = new Map<string, Headers>()

/**
 * 页面的客户端，令牌预先放进内存存储；fetch 包一层记下 JSON 响应原文与响应头（流式响应不读正文）。
 * token 缺省用该身份登录拿到的那枚
 */
export function pageClient(app: App, opts: { token?: string } = {}): ApiClient {
  const base = baseOf(app)
  const store = memoryTokens()
  store.set(opts.token ?? tokens[app])
  return createApiClient({
    tokens: store,
    baseUrl: () => `${base}/`,
    retryDelays: [],
    fetch: async (input, init) => {
      await paced(base)
      const res = await fetch(input, init)
      lastHeaders.set(String(input), res.headers)
      if (res.headers.get('content-type')?.includes('json')) lastBody.set(String(input), await res.clone().text())
      return res
    },
  })
}

/** 不经 schema 取一个列表，只用来拿种子里没有的 id */
export async function rawGet(base: string, path: string): Promise<unknown> {
  await paced(base)
  const res = await fetch(`${base}/${path}`, { headers: { Authorization: `Bearer ${tokens[base === state.admin ? 'admin' : 'customer']}` } })
  return res.ok ? res.json() : {}
}

// ============================================================================
//  接口表的一行
// ============================================================================

export interface Row {
  /** 调用处所在的 src 下文件；只用于用例标题与结果表，不参与断言 */
  at: string
  path: string
  query?: QueryParams
  /** 页面以 auth: false 调用（不带 Bearer） */
  auth?: false
  /** 页面在这个调用处用的 schema；raw / sse 行没有 */
  schema?: ZodType
  kind?: 'json' | 'raw' | 'sse'
  /** 给了就跳过，写原因 */
  skip?: string
  /** 列表字段不是响应里第一个数组时写明（「条数 · 覆盖」按它数） */
  list?: string
  /** 这行的数据是怎么造出来的（进逐行表的「造数」列）：接口名、节点上报或「SQL 夹具」 */
  seed?: string
  /** 数据由后台作业异步产生：轮询到它为真，超时就标跳过 */
  waitFor?: { ok: (data: unknown) => boolean; timeoutMs: number; why: string }
}

/** 按 zod 问题路径从原始响应里取片段，报告里「真实响应片段」一栏就用它 */
function excerpt(raw: string, error: ZodError): string {
  let body: unknown
  try {
    body = JSON.parse(raw)
  } catch {
    return `  (响应不是 JSON) ${raw.slice(0, 300)}`
  }
  return error.issues
    .slice(0, 8)
    .map((issue) => {
      const v = at(body, issue.path)
      const shown = v === undefined && issue.path.length > 0 ? `缺失（同级键：${Object.keys((at(body, issue.path.slice(0, -1)) as object | null) ?? {}).join(', ')}）` : JSON.stringify(v)?.slice(0, 200)
      return `  ${issue.path.join('.') || '(根)'}: ${issue.message} ← 实际 ${shown}`
    })
    .join('\n')
}

function at(body: unknown, path: readonly PropertyKey[]): unknown {
  let v: unknown = body
  for (const k of path) {
    if (v === null || typeof v !== 'object') return undefined
    v = (v as Record<PropertyKey, unknown>)[k]
  }
  return v
}

async function checkJson(api: ApiClient, app: App, row: Row): Promise<unknown> {
  try {
    return await api.get(row.path, row.schema!, { query: row.query, auth: row.auth })
  } catch (error) {
    if (isApiError(error) && error.cause instanceof ZodError) {
      const prefix = `${baseOf(app)}/${row.path}`
      const url = [...lastBody.keys()].reverse().find((u) => u.startsWith(prefix))
      throw new Error(`页面 schema 解析失败 GET ${row.path}（${row.at}）\n${excerpt(url ? lastBody.get(url)! : '', error.cause)}`, { cause: error })
    }
    if (isApiError(error)) throw new Error(`GET ${row.path}（${row.at}）返回 ${error.status} ${error.code}：${error.message}`, { cause: error })
    throw error
  }
}

async function checkRaw(api: ApiClient, row: Row): Promise<void> {
  const res = await api.requestRaw(row.path, { query: row.query })
  const type = res.headers.get('content-type') ?? ''
  await res.body?.cancel()
  if (!type.includes('text/csv')) throw new Error(`GET ${row.path}（${row.at}）内容类型是 ${type}，页面按 text/csv 下载`)
}

async function checkStream(api: ApiClient, row: Row): Promise<void> {
  const abort = new AbortController()
  const res = await api.openStream(row.path, abort.signal)
  const type = res.headers.get('content-type') ?? ''
  abort.abort()
  if (!type.includes('text/event-stream')) throw new Error(`GET ${row.path}（${row.at}）内容类型是 ${type}，页面按 text/event-stream 读`)
}

// ============================================================================
//  结果表：每行一条写进状态目录的 smoke-results.md，CI 贴进 job summary
// ============================================================================

const resultsFile = join(dir, 'smoke-results.md')

/** 逐行表追加一行；写路径冒烟以入口 write 单列 */
export function record(app: App | 'write', row: Pick<Row, 'path' | 'query' | 'at' | 'seed'>, result: string, note = '', coverage = ''): void {
  const q = row.query ? `?${new URLSearchParams(Object.entries(row.query).map(([k, v]) => [k, String(v)])).toString()}` : ''
  const path = row.path.replace(/[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}/g, '{id}')
  const cell = (text: string) => text.replace(/\n/g, '<br>').replace(/\|/g, '\\|')
  appendFileSync(resultsFile, `| ${app} | \`${path}${q}\` | ${row.at} | ${result} | ${coverage} | ${cell(row.seed ?? '')} | ${cell(note)} |\n`)
}

/**
 * 覆盖：列表接口看 schema 解析后的数组有几条——0 条只验到了外层，行 schema 没碰到真数据。
 * 取法：响应本身是数组，或顶层第一个数组字段；再往下一层找一次（{ plan: { prices: [] } } 这种详情不算列表）
 */
function coverage(data: unknown, key?: string): string {
  const arrayIn = (o: unknown): unknown[] | undefined => {
    if (Array.isArray(o)) return o
    if (o === null || typeof o !== 'object') return undefined
    return Object.values(o).find(Array.isArray) as unknown[] | undefined
  }
  const list = key ? arrayIn((data as Record<string, unknown> | null)?.[key]) : arrayIn(data)
  if (!list) return '对象'
  return list.length > 0 ? `${list.length} 条 · 验到行` : '0 条 · 只验到外层'
}

/** 一个身份的整张表：每行一个用例，失败带 zod 问题与响应片段，跳过带原因 */
export function runTable(app: App, rows: Row[]): void {
  describe(`${app} GET 接口 × 页面 schema`, () => {
    let api: ApiClient
    beforeAll(() => {
      api = pageClient(app)
    })
    for (const row of rows) {
      const title = `${row.path.replace(/[0-9a-f-]{36}/g, '{id}')} ← ${row.at}`
      if (row.skip) {
        it.skip(`${title}（跳过：${row.skip}）`, () => {})
        record(app, row, '跳过', row.skip)
        continue
      }
      it(title, async (ctx) => {
        let timedOut = false
        let data: unknown
        try {
          if (row.kind === 'raw') await checkRaw(api, row)
          else if (row.kind === 'sse') await checkStream(api, row)
          else if (row.waitFor) {
            const deadline = Date.now() + row.waitFor.timeoutMs
            while (!row.waitFor.ok((data = await checkJson(api, app, row)))) {
              if (Date.now() > deadline) {
                timedOut = true
                break
              }
              await new Promise((r) => setTimeout(r, 5000))
            }
          } else data = await checkJson(api, app, row)
        } catch (error) {
          record(app, row, '不一致', error instanceof Error ? error.message : String(error))
          throw error
        }
        // ctx.skip() 靠抛异常中止用例，放在 try 之外，免得被当成不一致记下
        if (timedOut) {
          record(app, row, '跳过', row.waitFor!.why)
          ctx.skip()
        }
        if (row.kind === 'raw') record(app, row, '已验（CSV）')
        else if (row.kind === 'sse') record(app, row, '已验（事件流）')
        else record(app, row, '已验', '', coverage(data, row.list))
        // 要等异步数据的行，单条超时放到等待上限之外
      }, row.waitFor ? row.waitFor.timeoutMs + 30_000 : undefined)
    }
  })
}
