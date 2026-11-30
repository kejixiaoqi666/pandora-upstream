import { describe, expect, it } from 'vitest'
import { isChunkLoadError } from './chunk-error'
import { entryScripts, isStale, mayAutoReload, RELOAD_GAP_MS } from './stale'

describe('自动换新版本', () => {
  it('30 秒内刷过就不再自动刷，防止刷出死循环', () => {
    const now = 1_000_000
    expect(mayAutoReload(now, null)).toBe(true)
    expect(mayAutoReload(now, String(now - RELOAD_GAP_MS + 1))).toBe(false)
    expect(mayAutoReload(now, String(now - RELOAD_GAP_MS))).toBe(true)
    expect(mayAutoReload(now, 'garbage')).toBe(true)
    // 时钟被调回去：记录在将来，也放行一次
    expect(mayAutoReload(now, String(now + 5000))).toBe(true)
  })

  it('只取入口页里的模块脚本，按出现顺序', () => {
    const html = `<html><head><script src="./theme-boot.js"></script><script type="module" crossorigin src="./assets/index-ab12.js"></script>
      <link rel="modulepreload" href="./assets/x.js"><script type='module' src='./assets/two.js'></script><script type="module">inline()</script></head></html>`
    expect(entryScripts(html)).toEqual(['./assets/index-ab12.js', './assets/two.js'])
    expect(entryScripts('<html></html>')).toEqual([])
  })

  it('入口脚本变了才算发了新版本；拿到的不是入口页不算', () => {
    expect(isStale(['./assets/index-a.js'], ['./assets/index-a.js'])).toBe(false)
    expect(isStale(['./assets/index-a.js'], ['./assets/index-b.js'])).toBe(true)
    expect(isStale(['./assets/index-a.js'], [])).toBe(false)
  })
})

describe('isChunkLoadError', () => {
  it('recognizes failed dynamic imports in Chromium, Firefox and Safari', () => {
    expect(isChunkLoadError(new TypeError('Failed to fetch dynamically imported module: https://x/assets/a-1.js'))).toBe(true)
    expect(isChunkLoadError(new TypeError('error loading dynamically imported module: https://x/assets/a-1.js'))).toBe(true)
    expect(isChunkLoadError(new TypeError('Importing a module script failed.'))).toBe(true)
  })

  it('leaves ordinary render errors alone', () => {
    expect(isChunkLoadError(new Error('Cannot read properties of undefined'))).toBe(false)
    expect(isChunkLoadError('Failed to fetch dynamically imported module')).toBe(false)
    expect(isChunkLoadError(null)).toBe(false)
  })
})
