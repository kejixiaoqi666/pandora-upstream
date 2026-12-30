import react from '@vitejs/plugin-react'
import { createHash } from 'node:crypto'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import type { Plugin } from 'vite'
import { parse } from 'acorn'
import { minifySync } from 'vite'
import { defineConfig } from 'vitest/config'
import { browserLog } from './dev/browser-log.ts'
import { homePreview } from './dev/home-preview.ts'
import tailwindcss from '@tailwindcss/vite'
import { mockApi } from './dev/mock-api.ts'
import { FROZEN_NOW, mockClock } from './dev/mock/clock.ts'

// ---------------------------------------------------------------------------
// 一个工程两个入口，但必须分两次构建：一次多入口构建会把两个 index.html 放进
// 同一个 outDir、共用一个 assets/，而网关各自只下发自己目录下的 / 与 /assets/*。
// 所以 mode 即入口：root 指向 src/<app>，产物写到 dist/<app>。
// ---------------------------------------------------------------------------
const APPS = ['admin', 'customer'] as const

// 订阅导入页（src/customer/import/）：只构建、不单独起开发服务（开发期由用户端的 vite serve 在 /import/import.html 下发）
const IMPORT_PAGE = 'import'
// 分销礼品卡的公共兑换页（src/customer/redeem/）：同导入页，只构建成自带脚本与样式的单页（开发期在 /redeem/redeem.html）
const REDEEM_PAGE = 'redeem'
// 分销分站（src/customer/shop/）：同兑换页，只构建成自带脚本与样式的单页（开发期在 /shop/shop.html?s=<分站编号>）
const SHOP_PAGE = 'shop'

const isApp = (mode: string): mode is (typeof APPS)[number] => (APPS as readonly string[]).includes(mode)
const here = (path: string) => fileURLToPath(new URL(path, import.meta.url))
// shadcn 组件与区块用 @/ 引 src 下的文件（components.json 的 aliases；tsconfig 的 paths、Storybook 的 vite 配置同一个指向）
const srcAlias = { find: /^@\//, replacement: here('./src/') }

// ---------------------------------------------------------------------------
// 首帧前的两个经典脚本，按这个顺序紧跟 <meta charset> 之后注入 <script src>：
// - 启动哨兵 boot-guard.js：最先装上报错监听，整页起不来时上报（说明见文件头）。老浏览器也要能解析它，
//   所以只许 ES5：oxc 压缩会产出模板字符串、catch {} 这类新语法，它不压缩，只去掉注释和缩进，再用 acorn 按 ES5 解析，不过就构建失败；
// - 主题引导 theme-boot.js：首帧前写好 <html data-theme>，否则深色用户每次打开都闪白。产物里压缩（源码注释占了大半）。
// CSP 禁止内联脚本，Vite 又只打包 module 脚本，所以由这个插件输出到 assets/，文件名带源码的内容哈希
// （webapp 对 assets/ 下发 immutable 缓存）；开发期照原样下发。
// ---------------------------------------------------------------------------
const bootGuardSource = readFileSync(here('./src/core/boot-guard.js'), 'utf8')
const themeBootSource = readFileSync(here('./src/core/theme-boot.js'), 'utf8')
const hashedName = (name: string, source: string) =>
  `assets/${name}-${createHash('sha256').update(source).digest('hex').slice(0, 8)}.js`
export const bootGuardFileName = hashedName('boot-guard', bootGuardSource)
export const themeBootFileName = hashedName('theme-boot', themeBootSource)

/** 去掉注释与行首尾空白、删空行（行仍各自成行，不改分号自动插入的结果），再按 ES5 解析；不是 ES5 就抛错 */
export function es5Script(name: string, source: string): string {
  const comments: [number, number][] = []
  try {
    parse(source, { ecmaVersion: 5, sourceType: 'script', onComment: (_block, _text, start, end) => comments.push([start, end]) })
  } catch (e) {
    throw new Error(`${name} must be plain ES5 so old browsers can parse it: ${(e as Error).message}`, { cause: e })
  }
  let out = ''
  let at = 0
  for (const [start, end] of comments) {
    out += source.slice(at, start)
    at = end
  }
  out += source.slice(at)
  const code = out
    .split('\n')
    .map((l) => l.trim())
    .filter(Boolean)
    .join('\n')
  parse(code, { ecmaVersion: 5, sourceType: 'script' })
  return code + '\n'
}

function bootScripts(): Plugin {
  const scripts = [
    { fileName: bootGuardFileName, source: bootGuardSource, build: () => es5Script('boot-guard.js', bootGuardSource) },
    {
      fileName: themeBootFileName,
      source: themeBootSource,
      build: () => {
        const { code, errors } = minifySync('theme-boot.js', themeBootSource, {})
        if (errors.length > 0) throw new Error(`theme-boot.js failed to minify: ${errors.map((e) => e.message).join('; ')}`)
        return code
      },
    },
  ]
  return {
    name: 'pandora-boot-scripts',
    configureServer(server) {
      for (const s of scripts) {
        server.middlewares.use(`/${s.fileName}`, (_req, res) => {
          res.setHeader('Content-Type', 'text/javascript; charset=utf-8')
          res.end(s.source)
        })
      }
    },
    generateBundle() {
      for (const s of scripts) this.emitFile({ type: 'asset', fileName: s.fileName, source: s.build() })
    },
    transformIndexHtml: {
      order: 'post',
      // 紧跟 <meta charset> 之后：字符集声明留在最前，引导脚本先于样式表与入口模块执行
      handler: (html) => {
        const charset = /<meta charset="[^"]*"\s*\/?>/i
        if (!charset.test(html)) throw new Error('index.html must declare <meta charset> for the boot scripts')
        const tags = scripts.map((s) => `\n    <script src="./${s.fileName}"></script>`).join('')
        return html.replace(charset, (tag) => tag + tags)
      },
    },
  }
}

// ---------------------------------------------------------------------------
// 单测分两段（vitest projects，npm test 一次跑完两段）：
// - unit：src/ 下的纯函数与组件用例，互不共享状态，关掉隔离（--no-isolate 同义），同一 worker 里模块只求值一次；
// - mock：tests/ 下多数是假后端用例，模块级的内存状态（用户、订单、会话）在文件之间会串，保持隔离。
// 测试里把 Hugeicons Pro 的桶入口（一次 import 约 6000 个 ESM 文件）换成同包自带的单文件 dist/esm/index.min.js，
// 导出完全相同；只影响测试，构建与 serve 照旧走桶入口（tree-shaking）。2 核 orb 上全量约 110 秒降到约 45 秒。
// ---------------------------------------------------------------------------
const testIconAlias = [
  {
    find: /^@hugeicons-pro\/core-stroke-rounded$/,
    replacement: here('./node_modules/@hugeicons-pro/core-stroke-rounded/dist/esm/index.min.js'),
  },
]
// 构建与 serve 的桶入口：4.5 起包的缺省 ESM 入口 index.js 把全部图标内联成一个模块，打包器只能把它整个放进一个 chunk，
// 各页懒加载分包用到的图标全被拉进首屏主包（后台首屏 JS 多 37KB，超 panel/web 的 firstScreenBudget）。
// 逐文件转出的桶入口改名 index.barrel.js（只挂在 exports 的 webpack 条件下），这里直接指过去，每个图标仍是单独模块、随用到它的分包走。
const buildIconAlias = [
  {
    find: /^@hugeicons-pro\/core-stroke-rounded$/,
    replacement: here('./node_modules/@hugeicons-pro/core-stroke-rounded/dist/esm/index.barrel.js'),
  },
]

// ---------------------------------------------------------------------------
// 版本号：后台登录页与侧栏的「r55」由构建时注入，发布链设 PANDORA_RELEASE，本地为 dev。
// 开发期后端：设了 PANDORA_API（如 http://127.0.0.1:9000）就把 /v1 与开发接口 /__dev 代理过去，
// 否则挂 dev/mock-api.ts 的假后端（只在 serve 时加入插件列表，构建产物里没有它）。
// 浏览器控制台转发（dev/browser-log.ts）同样只在 serve 时挂，日志写进 PANDORA_DEV_LOG（缺省 .amp/in/dev.log）。
// ---------------------------------------------------------------------------
export default defineConfig(({ mode, command }) => {
  if (mode === 'test') {
    return {
      plugins: [react()],
      resolve: { alias: [...testIconAlias, srcAlias] },
      test: {
        root: here('.'),
        projects: [
          { extends: true, test: { name: 'unit', include: ['src/**/*.test.{ts,tsx}'], isolate: false } },
          { extends: true, test: { name: 'mock', include: ['tests/**/*.test.ts'] } },
        ],
      },
    }
  }
  if (mode === IMPORT_PAGE || mode === REDEEM_PAGE || mode === SHOP_PAGE) {
    if (command !== 'build') throw new Error(`mode "${mode}" only builds; open /${mode}/${mode}.html on the customer dev server instead`)
    return singlePageConfig(mode)
  }
  if (!isApp(mode)) throw new Error(`unknown mode "${mode}": use --mode admin or --mode customer`)
  const entry = mode
  const apiTarget = process.env.PANDORA_API
  return {
    root: here(`./src/${entry}`),
    // 后台挂在 nginx 高熵前缀后面，入口与资源一律相对引用
    base: './',
    publicDir: false,
    // 预打包依赖的缓存每个入口一份：两端用到的依赖不一样（用户端多 motion/react-m 等），共用一个目录时后启动的那端
    // 会按自己的依赖表重建缓存，先启动的那端再取它独有的依赖就是 504 Outdated Optimize Dep，用到它的页面整页进错误边界
    //（12-24：两端假后端一起启动、界面守卫同时起两份 vite 时必现）
    cacheDir: here(`./node_modules/.vite-${entry}`),
    resolve: { alias: [...buildIconAlias, srcAlias] },
    plugins: [
      react(),
      // Tailwind v4 全站启用（src/styles/tailwind.css）：只编译含 Tailwind 指令的入口样式，CSS Modules 原样通过
      tailwindcss(),
      bootScripts(),
      ...(command === 'serve' ? [browserLog(entry)] : []),
      ...(command === 'serve' && !apiTarget ? [mockApi(entry)] : []),
      // PANDORA_MOCK_NOW：假后端与页面的时钟停在同一刻（dev/mock/clock.ts），截图对比不被墙钟误报
      ...(command === 'serve' && !apiTarget && FROZEN_NOW !== null ? [mockClock(FROZEN_NOW)] : []),
      // PANDORA_DEV_HOME=1：用户端入口页带上 Go 真模板渲染的首页片段（dev/home-preview.ts），不起真面板也能调首页
      ...(command === 'serve' && entry === 'customer' && process.env.PANDORA_DEV_HOME === '1' ? [homePreview()] : []),
    ],
    server: {
      // vite 8 在环境里有 AI_AGENT 时会把浏览器 console.error / warn 原样打进它自己的输出（不经打码）；
      // 浏览器日志一律走 dev/browser-log.ts（打码后进 .amp/in/dev.log），这一路关掉
      forwardConsole: false,
      ...(apiTarget
        ? {
            proxy: {
              '/v1': { target: apiTarget, changeOrigin: true },
              '/__dev': { target: apiTarget, changeOrigin: true },
            },
          }
        : {}),
    },
    // 工单图片压缩 worker 按需动态加载 Squoosh 编码器（SIMD / 非 SIMD 两份 wasm），iife 格式不支持拆块，用 ES module worker
    worker: { format: 'es' },
    build: {
      outDir: here(`./dist/${entry}`),
      emptyOutDir: true,
      assetsDir: 'assets',
      // .vite/manifest.json 不进产物，也就不会被嵌入
      manifest: false,
      // 字体等小文件也走独立文件：CSP 的 font-src 只放行 'self'，不放行 data:
      assetsInlineLimit: 0,
    },
  }
})

// ---------------------------------------------------------------------------
// 订阅导入页：浏览器打开订阅链接时下发的单页（Go subscription/handler/import_page.go）。它也在订阅域名上下发，
// 那里 nginx 只放行拉取路径，页面引不到 /assets/，所以构建成一个自带脚本、样式与图标的 HTML：
// 不拆块、图标内联成 data:（页面 CSP 的 img-src 只放行 data:），脚本与样式内联并带 nonce 占位 __NONCE__，
// Go 每次请求换成随机 nonce，再把 __IMPORT_DATA__ 换成本页数据。产物 dist/customer/import.html 随用户端一起嵌入，
// webapp 只下发入口与 /assets/*，这个文件不会被直接访问到。要在用户端构建之后跑（用户端构建会清空 dist/customer）。
// ---------------------------------------------------------------------------
function singlePageConfig(page: typeof IMPORT_PAGE | typeof REDEEM_PAGE | typeof SHOP_PAGE) {
  return {
    root: here(`./src/customer/${page}`),
    base: './',
    publicDir: false as const,
    resolve: { alias: [...buildIconAlias, srcAlias] },
    plugins: [react(), inlineSinglePage(`${page}.html`)],
    build: {
      outDir: here('./dist/customer'),
      emptyOutDir: false,
      manifest: false,
      assetsInlineLimit: () => true,
      cssCodeSplit: false,
      modulePreload: false,
      rolldownOptions: { input: here(`./src/customer/${page}/${page}.html`), output: { codeSplitting: false } },
    },
  }
}

function inlineSinglePage(file: string): Plugin {
  return {
    name: 'pandora-inline-single-page',
    apply: 'build',
    enforce: 'post',
    generateBundle(_, bundle) {
      const page = bundle[file]
      if (page?.type !== 'asset') throw new Error(`single page: ${file} missing from the bundle`)
      let html = String(page.source)
      for (const [name, item] of Object.entries(bundle)) {
        if (name === file) continue
        if (item.type === 'chunk') {
          const tag = new RegExp(`<script type="module"[^>]*src="\\./${name.replace(/[.]/g, '\\.')}"[^>]*></script>`)
          if (!tag.test(html)) throw new Error(`import page: no script tag for ${name}`)
          const code = item.code.replace(/<\/script/gi, '<\\/script')
          html = html.replace(tag, () => `<script type="module" nonce="__NONCE__">${code}</script>`)
        } else if (name.endsWith('.css')) {
          const tag = new RegExp(`<link rel="stylesheet"[^>]*href="\\./${name.replace(/[.]/g, '\\.')}"[^>]*>`)
          if (!tag.test(html)) throw new Error(`import page: no stylesheet link for ${name}`)
          const style = String(item.source).replace(/<\/style/gi, '<\\/style')
          html = html.replace(tag, () => `<style nonce="__NONCE__">${style}</style>`)
        } else {
          throw new Error(`import page: unexpected file ${name}; everything must be inlined`)
        }
        delete bundle[name]
      }
      if (/\b(?:src|href)="\.\//.test(html)) throw new Error('import page: still references a file')
      page.source = html
    },
  }
}
