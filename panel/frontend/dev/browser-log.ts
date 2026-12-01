import { appendFileSync, mkdirSync } from 'node:fs'
import { dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import type { Plugin } from 'vite'

// ---------------------------------------------------------------------------
// 浏览器控制台转发（只在 vite serve 时挂，构建产物里没有）：页面里注入一段小脚本，把 console.* 、未捕获的错误与
// 未处理的 Promise 拒绝批量 POST 到本插件的端点，追加写进统一日志文件，每行带 [browser] 标记与入口名，
// 与真面板 serve / worker 的日志在同一个文件里，agent 一个 grep 就能看全（.agents/skills/dev-server）。
// 文件由 PANDORA_DEV_LOG 指定，缺省是仓库根的 .amp/in/dev.log（.amp/in/ 被 git 忽略）。
// 守卫：tests/theme-boot.test.ts 断言构建时不挂；panel/web/app_test.go 断言嵌入的真产物里没有 BROWSER_LOG_MARKER。
// ---------------------------------------------------------------------------

/** 注入脚本与上报端点的路径前缀；也是「产物里不许出现」的标记串 */
export const BROWSER_LOG_MARKER = '/@pandora-dev/'
const SCRIPT_PATH = `${BROWSER_LOG_MARKER}console.js`
const POST_PATH = `${BROWSER_LOG_MARKER}log`
const MAX_BODY = 256 * 1024
const MAX_LINE = 4000

const defaultLogFile = () => resolve(dirname(fileURLToPath(import.meta.url)), '../../../.amp/in/dev.log')

// 页面里的那段：保留原 console 行为，只多一份副本；序列化失败、上报失败都静默（不能因为日志把页面弄坏）
const clientScript = `(() => {
  const queue = []
  let timer = null
  const fmt = (v) => {
    if (v instanceof Error) return v.stack || String(v)
    if (typeof v === 'string') return v
    try { return JSON.stringify(v) } catch { return String(v) }
  }
  const flush = () => {
    timer = null
    if (queue.length === 0) return
    const body = JSON.stringify(queue.splice(0))
    try { fetch(${JSON.stringify(POST_PATH)}, { method: 'POST', body, keepalive: true, headers: { 'Content-Type': 'application/json' } }).catch(() => {}) } catch {}
  }
  const push = (level, args) => {
    queue.push({ level, msg: args.map(fmt).join(' '), path: location.pathname + location.hash })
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

/** 一条浏览器日志的落盘格式：时间 [browser] 入口 级别 页面 内容（单行，超长截断） */
export function formatBrowserLine(app: string, e: Entry, now = new Date()): string {
  const level = typeof e.level === 'string' ? e.level : 'log'
  const path = typeof e.path === 'string' ? e.path : ''
  let msg = typeof e.msg === 'string' ? e.msg : String(e.msg)
  msg = msg.replace(/\r?\n/g, ' ⏎ ')
  if (msg.length > MAX_LINE) msg = `${msg.slice(0, MAX_LINE)}…`
  return `${now.toISOString()} [browser] ${app} ${level} ${path} ${msg}\n`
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
        if (req.method !== 'POST') {
          res.statusCode = 405
          res.end()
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
