// ---------------------------------------------------------------------------
// 假后端的时钟：缺省就是真实时间；设了 PANDORA_MOCK_NOW（ISO 时间，如 2026-12-04T06:00:00Z）就停在那一刻，
// 种子里的「3 天前」、待支付的过期时间、心跳「几秒前」每次都一样，截图逐像素对比不再被墙钟误报。
// 页面那一侧由 vite.config.ts 的 mockClock 插件在首帧前把浏览器的 Date 停在同一刻（倒计时是前端按 expires_at 算的）。
// 不替换 Node 进程的全局 Date：vite 的热更新用 Date.now() 做模块的 ?t= 时间戳，停住它热更新就不刷新了。
// 时间停住以后，靠时间流逝才会变的东西（冷却、会话过期、限频窗口）也不会变；要测这些就别设这个变量。
// ---------------------------------------------------------------------------
import type { Plugin } from 'vite'

/** 解析 PANDORA_MOCK_NOW；空为 null（用真实时间），写错直接抛，免得悄悄回落到真实时间 */
export function parseMockNow(raw: string | undefined): number | null {
  if (!raw) return null
  const ms = Date.parse(raw)
  if (Number.isNaN(ms)) throw new Error(`PANDORA_MOCK_NOW="${raw}" is not a valid ISO time, e.g. 2026-12-04T06:00:00Z`)
  return ms
}

export const FROZEN_NOW = parseMockNow(process.env.PANDORA_MOCK_NOW)

/** 假后端里的「现在」（毫秒），代替 Date.now() */
export const mockNow = (): number => FROZEN_NOW ?? Date.now()

/** 假后端里的「现在」，代替 new Date() */
export const mockDate = (): Date => new Date(mockNow())

const CLOCK_SCRIPT_PATH = '/@pandora-dev/clock.js'

/** 页面里把 Date 停在 at：无参的 new Date() 与 Date.now() 都回这一刻，带参的照旧；计时器（setTimeout、performance.now）不受影响 */
export function frozenClockScript(at: number): string {
  return `(function () {
  var T = ${at}
  var Real = Date
  function Frozen() {
    if (!(this instanceof Frozen)) return new Real(T).toString()
    var args = Array.prototype.slice.call(arguments)
    return args.length === 0 ? new Real(T) : new (Function.prototype.bind.apply(Real, [null].concat(args)))()
  }
  Frozen.prototype = Real.prototype
  Frozen.now = function () { return T }
  Frozen.parse = Real.parse
  Frozen.UTC = Real.UTC
  window.Date = Frozen
})()
`
}

/** vite 插件：设了 PANDORA_MOCK_NOW 时，在入口页最前面挂上停住 Date 的经典脚本（只在 serve，只配假后端） */
export function mockClock(at: number): Plugin {
  const script = frozenClockScript(at)
  return {
    name: 'pandora-mock-clock',
    apply: 'serve',
    configureServer(server) {
      server.middlewares.use(CLOCK_SCRIPT_PATH, (_req, res) => {
        res.setHeader('Content-Type', 'text/javascript; charset=utf-8')
        res.end(script)
      })
    },
    transformIndexHtml: {
      order: 'pre',
      handler: () => [{ tag: 'script', attrs: { src: CLOCK_SCRIPT_PATH }, injectTo: 'head-prepend' }],
    },
  }
}
