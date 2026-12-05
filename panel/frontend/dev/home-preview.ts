// ---------------------------------------------------------------------------
// 用户端首页片段的本地预览：设了 PANDORA_DEV_HOME=1 时，vite serve 的用户端入口页在 <div id="root"> 之前
// 插入 Go 真模板渲染的首页片段（panel/internal/pkg/webapp 的 renderHome），和面板入口页的输出同一份代码。
// 不复刻模板：经 `go test -run ^TestHomePreview$`（home_preview_test.go）读 dev/home-preview.json 渲染。
// 片段按 Go 源码与夹具的修改时间缓存；改了其中任何一个，浏览器整页刷新，下一次入口页请求重新渲染
// （热编译约 1 秒，冷编译十几秒）。没装 Go 或渲染失败时照旧出不带片段的入口页，错误打到 vite 的输出里。
// 只在 serve 时挂，构建产物里没有它（守卫 tests/theme-boot.test.ts）。
// ---------------------------------------------------------------------------
import { execFile } from 'node:child_process'
import { mkdirSync, readdirSync, readFileSync, statSync } from 'node:fs'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { promisify } from 'node:util'
import type { Plugin } from 'vite'

const here = (path: string) => fileURLToPath(new URL(path, import.meta.url))
const PANEL_DIR = here('../../')
const GO_DIR = join(PANEL_DIR, 'internal/pkg/webapp')
const FIXTURE = here('./home-preview.json')
const ROOT_MARKER = '<div id="root">'

/** 把片段插在 <div id="root"> 之前，与 Go 的 insertBeforeRoot 一致；没有标记时原样返回 */
export function insertHome(html: string, frag: string): string {
  const i = html.indexOf(ROOT_MARKER)
  return i < 0 ? html : `${html.slice(0, i)}${frag}\n    ${html.slice(i)}`
}

function sourceKey(): string {
  const goFiles = readdirSync(GO_DIR).filter((n) => n.endsWith('.go'))
  return [FIXTURE, ...goFiles.map((n) => join(GO_DIR, n))].map((p) => `${p}@${statSync(p).mtimeMs}`).join('|')
}

export function homePreview(): Plugin {
  const outDir = here('../node_modules/.cache/pandora-dev-home')
  const out = join(outDir, 'home.html')
  let cache: { key: string; frag: Promise<string> } | null = null

  const render = async (): Promise<string> => {
    mkdirSync(outDir, { recursive: true })
    await promisify(execFile)('go', ['test', '-run', '^TestHomePreview$', '-count=1', './internal/pkg/webapp/'], {
      cwd: PANEL_DIR,
      env: { ...process.env, PANDORA_HOME_PREVIEW_IN: FIXTURE, PANDORA_HOME_PREVIEW_OUT: out },
      timeout: 180_000,
    })
    return readFileSync(out, 'utf8')
  }

  return {
    name: 'pandora-dev-home',
    apply: 'serve',
    configureServer(server) {
      server.watcher.add([GO_DIR, FIXTURE])
      server.watcher.on('change', (file) => {
        if (file === FIXTURE || (file.startsWith(GO_DIR) && file.endsWith('.go') && !file.endsWith('_test.go'))) {
          server.ws.send({ type: 'full-reload' })
        }
      })
    },
    transformIndexHtml: {
      order: 'pre',
      async handler(html, ctx) {
        let key: string
        try {
          key = sourceKey()
        } catch (err) {
          ctx.server?.config.logger.error(`[pandora-dev-home] 读不到 ${GO_DIR} 或 ${FIXTURE}: ${String(err)}`)
          return html
        }
        if (cache?.key !== key) cache = { key, frag: render() }
        try {
          return insertHome(html, await cache.frag)
        } catch (err) {
          cache = null
          const e = err as { stderr?: string; stdout?: string; message?: string }
          ctx.server?.config.logger.error(`[pandora-dev-home] 首页片段渲染失败，照旧出不带片段的入口页:\n${e.stdout ?? ''}${e.stderr ?? e.message ?? ''}`)
          return html
        }
      },
    },
  }
}
