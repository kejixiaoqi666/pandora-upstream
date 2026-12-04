import react from '@vitejs/plugin-react'
import { createHash } from 'node:crypto'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import type { Plugin } from 'vite'
import { minifySync } from 'vite'
import { defineConfig } from 'vitest/config'
import { browserLog } from './dev/browser-log.ts'
import { mockApi } from './dev/mock-api.ts'

// ---------------------------------------------------------------------------
// 一个工程两个入口，但必须分两次构建：一次多入口构建会把两个 index.html 放进
// 同一个 outDir、共用一个 assets/，而网关各自只下发自己目录下的 / 与 /assets/*。
// 所以 mode 即入口：root 指向 src/<app>，产物写到 dist/<app>。
// showcase 是组件与令牌的演示页，只在 dev 下存在，构建时直接拒绝，保证进不了产物。
// ---------------------------------------------------------------------------
const APPS = ['admin', 'customer'] as const
const DEV_ONLY = ['showcase'] as const
type Entry = (typeof APPS)[number] | (typeof DEV_ONLY)[number]

const isApp = (mode: string): mode is (typeof APPS)[number] => (APPS as readonly string[]).includes(mode)
const isDevOnly = (mode: string): mode is (typeof DEV_ONLY)[number] => (DEV_ONLY as readonly string[]).includes(mode)
const here = (path: string) => fileURLToPath(new URL(path, import.meta.url))

// ---------------------------------------------------------------------------
// 主题引导脚本：首帧前写好 <html data-theme>，否则深色用户每次打开都闪白。
// CSP 禁止内联脚本，Vite 又只打包 module 脚本，所以由这个插件把它压缩后作为
// 经典脚本输出到 assets/，文件名带源码的内容哈希（webapp 对 assets/ 下发 immutable 缓存），
// 并紧跟 <meta charset> 之后注入 <script src>。
// ---------------------------------------------------------------------------
const themeBootSource = readFileSync(here('./src/core/theme-boot.js'), 'utf8')
export const themeBootFileName = `assets/theme-boot-${createHash('sha256')
  .update(themeBootSource)
  .digest('hex')
  .slice(0, 8)}.js`

function themeBoot(): Plugin {
  return {
    name: 'pandora-theme-boot',
    configureServer(server) {
      server.middlewares.use(`/${themeBootFileName}`, (_req, res) => {
        res.setHeader('Content-Type', 'text/javascript; charset=utf-8')
        res.end(themeBootSource)
      })
    },
    generateBundle() {
      // 产物里压缩（源码注释占了大半，首屏关键路径上每个字节都算）；开发期照原样下发
      const { code, errors } = minifySync('theme-boot.js', themeBootSource, {})
      if (errors.length > 0) throw new Error(`theme-boot.js failed to minify: ${errors.map((e) => e.message).join('; ')}`)
      this.emitFile({ type: 'asset', fileName: themeBootFileName, source: code })
    },
    transformIndexHtml: {
      order: 'post',
      // 紧跟 <meta charset> 之后：字符集声明留在最前，引导脚本先于样式表与入口模块执行
      handler: (html) => {
        const charset = /<meta charset="[^"]*"\s*\/?>/i
        if (!charset.test(html)) throw new Error('index.html must declare <meta charset> for the theme boot script')
        return html.replace(charset, (tag) => `${tag}\n    <script src="./${themeBootFileName}"></script>`)
      },
    },
  }
}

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
      test: {
        root: here('.'),
        include: ['src/**/*.test.{ts,tsx}', 'tests/**/*.test.ts'],
      },
    }
  }
  if (isDevOnly(mode) && command === 'build') {
    throw new Error(`mode "${mode}" is dev-only and must never be built into the embedded bundle`)
  }
  if (!isApp(mode) && !isDevOnly(mode)) {
    throw new Error(`unknown mode "${mode}": use --mode admin, --mode customer or (dev only) --mode showcase`)
  }
  const entry: Entry = mode
  const apiTarget = process.env.PANDORA_API
  return {
    root: here(`./src/${entry}`),
    // 后台挂在 nginx 高熵前缀后面，入口与资源一律相对引用
    base: './',
    publicDir: false,
    plugins: [
      react(),
      themeBoot(),
      ...(command === 'serve' ? [browserLog(entry)] : []),
      ...(command === 'serve' && isApp(entry) && !apiTarget ? [mockApi(entry)] : []),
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
