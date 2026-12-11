import { readFileSync } from 'node:fs'
import { runInNewContext } from 'node:vm'
import { parse } from 'acorn'
import { describe, expect, it } from 'vitest'
import { BOOTED_FLAG } from '../src/shell/crash-report'
import { bootGuardFileName, es5Script, themeBootFileName } from '../vite.config'

const source = readFileSync(new URL('../src/core/boot-guard.js', import.meta.url), 'utf8')

interface Sent {
  method: string
  url: string
  body: { source: string; name: string; message: string; stack: string; page: string; probe: string }
}

/** 在假的 window 里跑哨兵；返回触发事件、推进计时器的把手与发出的请求 */
function boot(opts: { noModule?: boolean; hash?: string } = {}) {
  const listeners: Record<string, ((e: unknown) => void)[]> = {}
  const timers: (() => void)[] = []
  const sent: Sent[] = []
  const window: Record<string, unknown> = {
    addEventListener: (type: string, fn: (e: unknown) => void) => (listeners[type] ??= []).push(fn),
    setTimeout: (fn: () => void, ms: number) => {
      expect(ms).toBe(5000)
      timers.push(fn)
    },
    location: { hash: opts.hash ?? '' },
    XMLHttpRequest: class {
      private m = ''
      private u = ''
      open(m: string, u: string) {
        this.m = m
        this.u = u
      }
      setRequestHeader() {}
      send(body: string) {
        sent.push({ method: this.m, url: this.u, body: JSON.parse(body) })
      }
    },
  }
  const document = {
    createElement: () => (opts.noModule === false ? {} : { noModule: false }),
  }
  // 浏览器里全局对象就是 window：脚本直接用的 XMLHttpRequest、document 都从这里取
  window.window = window
  window.document = document
  runInNewContext(source, window)
  return {
    window,
    sent,
    fire: (type: string, e: unknown) => listeners[type]?.forEach((fn) => fn(e)),
    loadAndWait: () => {
      listeners.load?.forEach((fn) => fn({}))
      timers.splice(0).forEach((fn) => fn())
    },
  }
}

describe('boot-guard.js（启动哨兵）', () => {
  it('入口起来了（installCrashReporter 设了标志）就不发任何请求，之前的报错也不报', () => {
    const g = boot()
    g.fire('error', { target: g.window, message: 'early', error: new Error('early') })
    g.window[BOOTED_FLAG] = true
    g.loadAndWait()
    expect(g.sent).toEqual([])
  })

  it('入口解析失败：load 后 5 秒还没起来，把语法错误连同文件名与行列号报成 source=boot', () => {
    const g = boot({ hash: '#/orders/123/token-abc?x=1' })
    const err = new SyntaxError("Unexpected token '#'")
    g.fire('error', { target: g.window, error: err, message: err.message, filename: 'https://x/a/assets/index-AB.js?v=1', lineno: 1, colno: 99 })
    expect(g.sent).toEqual([])
    g.loadAndWait()
    expect(g.sent).toHaveLength(1)
    expect(g.sent[0]).toMatchObject({ method: 'POST', url: 'v1/client-errors' })
    expect(g.sent[0]?.body).toEqual({
      source: 'boot',
      name: 'SyntaxError',
      message: "Unexpected token '#'",
      stack: "SyntaxError: Unexpected token '#' at index-AB.js:1:99",
      page: '/orders',
      probe: '1111111',
    })
  })

  it('能力探测按引擎实际有的内置 API 记位：少了后几项的老引擎是 1110000', () => {
    const g = boot()
    // 模拟 Chromium 76–84：有 flat、globalThis、allSettled，没有 replaceAll 及以后的
    runInNewContext('delete String.prototype.replaceAll; delete Array.prototype.at; delete Array.prototype.findLast; delete Array.prototype.toSorted', g.window)
    g.loadAndWait()
    expect(g.sent[0]?.body.probe).toBe('1110000')
    // 不成梯子的也照实记（第 2、3 位缺）
    const odd = boot()
    runInNewContext('delete globalThis.globalThis; Promise = undefined', odd.window)
    odd.loadAndWait()
    expect(odd.sent[0]?.body.probe).toBe('1001111')
  })

  it('入口脚本没拿到（捕获阶段的加载失败）也报，只留文件名', () => {
    const g = boot()
    g.fire('error', { target: { tagName: 'SCRIPT', src: 'https://x/p/assets/index-AB.js' } })
    g.fire('error', { target: { tagName: 'IMG', src: 'https://x/a.png' } })
    g.loadAndWait()
    expect(g.sent[0]?.body).toMatchObject({ name: 'LoadError', message: 'script failed to load', stack: 'LoadError: script failed to load at index-AB.js:0:0' })
  })

  it('没有报错：不支持 module 报 NoModule，支持就报超时；只报一次', () => {
    const old = boot({ noModule: false })
    old.loadAndWait()
    old.loadAndWait()
    expect(old.sent.map((s) => s.body.name)).toEqual(['NoModule'])
    const slow = boot()
    slow.loadAndWait()
    expect(slow.sent.map((s) => s.body.name)).toEqual(['BootTimeout'])
  })

  it('最多收 3 条报错', () => {
    const g = boot()
    for (let i = 0; i < 5; i++) g.fire('error', { target: g.window, message: `e${i}` })
    g.loadAndWait()
    expect(g.sent[0]?.body.stack.split('\n')).toHaveLength(3)
  })
})

describe('构建：哨兵只许 ES5', () => {
  it('产物去掉注释后仍是 ES5，且没有注释', () => {
    const out = es5Script('boot-guard.js', source)
    expect(() => parse(out, { ecmaVersion: 5, sourceType: 'script' })).not.toThrow()
    expect(out).not.toMatch(/\/\/|\/\*/)
    expect(out.length).toBeLessThan(source.length)
  })

  it.each([
    ['箭头函数', 'var f = () => 1'],
    ['let', 'let a = 1'],
    ['模板字符串', 'var a = `x`'],
    ['省略 catch 参数', 'try { a() } catch { }'],
    ['参数尾逗号', 'f(1,\n2,\n)'],
  ])('拒绝 %s', (_name, code) => {
    expect(() => es5Script('x.js', code)).toThrow(/ES5/)
  })

  it('哨兵与主题脚本都在 assets/ 下、文件名带内容哈希', () => {
    expect(bootGuardFileName).toMatch(/^assets\/boot-guard-[0-9a-f]{8}\.js$/)
    expect(themeBootFileName).toMatch(/^assets\/theme-boot-[0-9a-f]{8}\.js$/)
  })
})
