import { appendFileSync, mkdirSync } from 'node:fs'
import type { IncomingHttpHeaders } from 'node:http'
import { dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import type { Plugin } from 'vite'

// ---------------------------------------------------------------------------
// 浏览器控制台转发（只在 vite serve 时挂，构建产物里没有）：页面里注入一段小脚本，把 console.* 、未捕获的错误与
// 未处理的 Promise 拒绝批量 POST 到本插件的端点，追加写进统一日志文件，每行带 [browser] 标记与入口名，
// 与真面板 serve / worker 的日志在同一个文件里，agent 一个 grep 就能看全（.agents/skills/dev-server）。
// 文件由 PANDORA_DEV_LOG 指定，缺省是仓库根的 .amp/in/dev.log（.amp/in/ 被 git 忽略）。
// 凭据不落盘：页面脚本序列化时按键名打码、整条再按文本打码一次，落盘前服务端再打码一次（登录链接令牌、令牌 / 口令 / cookie
// 一类的键值、Bearer、JWT）。端点只收同源的 application/json；每个字段去掉换行与控制字符、level 只收固定几种，
// 一条上报只能写成一行 [browser]，冒充不了别的来源。
// 守卫：tests/browser-log.test.ts（打码、伪造、同源）、tests/theme-boot.test.ts（build 时不挂）、
// panel/web/app_test.go（嵌入的真产物里没有 BROWSER_LOG_MARKER）。
// ---------------------------------------------------------------------------

/** 注入脚本与上报端点的路径前缀；也是「产物里不许出现」的标记串 */
export const BROWSER_LOG_MARKER = '/@pandora-dev/'
const SCRIPT_PATH = `${BROWSER_LOG_MARKER}console.js`
const POST_PATH = `${BROWSER_LOG_MARKER}log`
const MAX_BODY = 256 * 1024
const MAX_LINE = 4000
const MAX_PATH = 300
const LEVELS = new Set(['log', 'info', 'warn', 'error', 'debug'])

const defaultLogFile = () => resolve(dirname(fileURLToPath(import.meta.url)), '../../../.amp/in/dev.log')

// 下面两个函数原样（toString）嵌进页面脚本、服务端落盘前也用：只用参数与函数体内的字面量，不引用模块里别的名字。
// 两处的键名清单要一致（tests/browser-log.test.ts 两条路都测）。

/** 键名像凭据：令牌、口令、密钥、cookie、认证头、refresh、两步验证码、面板的 refresh cookie 名 */
export function sensitiveKey(key: string): boolean {
  return /token|passw|secret|cookie|authoriz|api[-_]?key|credential|refresh|private[-_]?key|pandora_(?:admin_)?rt|(?:^|[-_])t?otp(?:$|[-_])/i.test(
    key,
  )
}

/** 文本里的凭据打码（幂等：页面打过一次、服务端再打一次结果不变）：登录链接的令牌段、Bearer / Basic（先于键值，免得 Authorization: 只吃掉 Bearer 一词）、「凭据键 = / : 值」、JWT */
export function redactText(text: string): string {
  return text
    .replace(/(\/(?:mail-login|quick-login)\/)[^/?#&\s"'<>]+/g, '$1[redacted]')
    .replace(/\b(Bearer|Basic)\s+[\w.~+/=-]+/gi, '$1 [redacted]')
    .replace(
      /(["']?[\w.-]*(?:token|passw|secret|cookie|authoriz|api[-_]?key|credential|refresh|private[-_]?key|pandora_(?:admin_)?rt)[\w.-]*["']?\s*[:=]\s*)(?!\[redacted)("(?:[^"\\]|\\.)*"|'[^']*'|[^\s,;&}\]]+)/gi,
      '$1[redacted]',
    )
    .replace(/\beyJ[\w-]{8,}\.[\w-]{8,}\.[\w-]+/g, '[redacted-jwt]')
}

// 页面里的那段：保留原 console 行为，只多一份副本；序列化失败、上报失败都静默（不能因为日志把页面弄坏）
export const clientScript = `(() => {
  const sensitiveKey = (${sensitiveKey.toString()})
  const redactText = (${redactText.toString()})
  const queue = []
  let timer = null
  const fmt = (v) => {
    if (v instanceof Error) return v.stack || String(v)
    if (typeof v === 'string') return v
    try { return JSON.stringify(v, (k, x) => (k && sensitiveKey(k) ? '[redacted]' : x)) } catch { return String(v) }
  }
  const flush = () => {
    timer = null
    if (queue.length === 0) return
    const body = JSON.stringify(queue.splice(0))
    try { fetch(${JSON.stringify(POST_PATH)}, { method: 'POST', body, keepalive: true, headers: { 'Content-Type': 'application/json' } }).catch(() => {}) } catch {}
  }
  const push = (level, args) => {
    queue.push({ level, msg: redactText(args.map(fmt).join(' ')), path: redactText(location.pathname + location.hash) })
    if (timer === null) timer = setTimeout(flush, 200)
  }
  for (const level of ['log', 'info', 'warn', 'error', 'debug']) {
    const orig = console[level].bind(console)
    console[level] = (...args) => { push(level, args); orig(...args) }
  }
  addEventListener('error', (e) => push('error', ['uncaught', e.error || e.message]))
  addEventListener('unhandledrejection', (e) => push('error', ['unhandledrejection', e.reason]))
  addEventListener('pagehide', flush)
})()
`

type Entry = { level?: unknown; msg?: unknown; path?: unknown }

/** 一个字段落成单行：换行写成 ⏎，其余控制字符（含 Unicode 行分隔符）换成空格，超长截断 */
function oneLine(s: string, max: number): string {
  // eslint-disable-next-line no-control-regex -- 要的就是把控制字符挑出来换掉
  let out = s.replace(/\r\n|\r|\n/g, ' ⏎ ').replace(/[\u0000-\u001f\u007f\u0085\u2028\u2029]/g, ' ')
  if (out.length > max) out = `${out.slice(0, max)}…`
  return out
}

/** 一条浏览器日志的落盘格式：时间 [browser] 入口 级别 页面 内容（单行，打码、超长截断） */
export function formatBrowserLine(app: string, e: Entry, now = new Date()): string {
  const level = typeof e.level === 'string' && LEVELS.has(e.level) ? e.level : 'log'
  const path = oneLine(redactText(typeof e.path === 'string' ? e.path : ''), MAX_PATH)
  const msg = oneLine(redactText(typeof e.msg === 'string' ? e.msg : String(e.msg)), MAX_LINE)
  return `${now.toISOString()} [browser] ${oneLine(app, 40)} ${level} ${path} ${msg}\n`
}

/**
 * 上报请求能不能收：0 是收，否则是要回的状态码。只收同源页面发来的 application/json POST：
 * 浏览器带 Sec-Fetch-Site 时只认 same-origin；不带时要有 Origin 且主机与 Host 相同；两样都没有（不是浏览器）不收。
 */
export function checkLogRequest(method: string | undefined, headers: IncomingHttpHeaders): number {
  if (method !== 'POST') return 405
  if (!String(headers['content-type'] ?? '').toLowerCase().startsWith('application/json')) return 415
  const site = headers['sec-fetch-site']
  if (site !== undefined) return site === 'same-origin' ? 0 : 403
  const origin = headers.origin
  if (!origin) return 403
  try {
    return new URL(origin).host === headers.host ? 0 : 403
  } catch {
    return 403
  }
}

export function browserLog(app: string, file = process.env.PANDORA_DEV_LOG || defaultLogFile()): Plugin {
  return {
    name: 'pandora-browser-log',
    apply: 'serve',
    configureServer(server) {
      mkdirSync(dirname(file), { recursive: true })
      server.middlewares.use(SCRIPT_PATH, (_req, res) => {
        res.setHeader('Content-Type', 'text/javascript; charset=utf-8')
        res.end(clientScript)
      })
      server.middlewares.use(POST_PATH, (req, res) => {
        const status = checkLogRequest(req.method, req.headers)
        if (status !== 0) {
          res.statusCode = status
          res.end()
          req.resume()
          return
        }
        let size = 0
        const chunks: Buffer[] = []
        req.on('data', (c: Buffer) => {
          size += c.length
          if (size <= MAX_BODY) chunks.push(c)
        })
        req.on('end', () => {
          res.statusCode = 204
          res.end()
          if (size > MAX_BODY) return
          try {
            const entries = JSON.parse(Buffer.concat(chunks).toString('utf8')) as unknown
            if (!Array.isArray(entries)) return
            appendFileSync(file, entries.map((e: Entry) => formatBrowserLine(app, e)).join(''))
          } catch {
            // 坏请求体：丢掉
          }
        })
      })
    },
    transformIndexHtml: {
      order: 'pre',
      handler: () => [{ tag: 'script', attrs: { src: SCRIPT_PATH }, injectTo: 'head-prepend' }],
    },
  }
}
