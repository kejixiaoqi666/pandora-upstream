// SEO 首页例外的守卫（design-spec-home.md「SEO 首页例外」）：Tailwind 只在首页里。
// 1. 首页以外（用户端其他页面、后台、共用组件、别的服务端模板）不许出现 Tailwind 的类名、样式指令与相关依赖；
// 2. 首页的样式（home.css 编译后的产物）不改用户端的令牌和全局样式：普通规则都限在 #ph-home 里，
//    全局只允许 Tailwind 工具类本身、--tw-* 内部变量与 ph- 前缀的动画名。
// 判断「是不是 Tailwind 类」用 Tailwind 自己的编译器（与首页同一份 home.css 配置），不手写类名清单。
import { readdirSync, readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import path from 'node:path'
import { compile } from 'tailwindcss'
import { describe, expect, it } from 'vitest'

const frontend = path.resolve(import.meta.dirname, '..')
const panel = path.resolve(frontend, '..')
const homeCssPath = path.join(frontend, 'src/customer/home.css')
const homeTemplate = path.join(panel, 'internal/pkg/webapp/home_render.go')
const rel = (f: string) => path.relative(panel, f)
const read = (f: string) => readFileSync(f, 'utf8')
const stripComments = (s: string) => s.replace(/\/\*[\s\S]*?\*\//g, '')

function walk(dir: string, keep: (f: string) => boolean): string[] {
  return readdirSync(dir, { withFileTypes: true }).flatMap((e) => {
    const f = path.join(dir, e.name)
    if (e.isDirectory()) return e.name === 'node_modules' || e.name === 'dist' ? [] : walk(f, keep)
    return keep(f) ? [f] : []
  })
}

const isTest = (f: string) => /\.test\.tsx?$|_test\.go$|\.stories\.tsx$/.test(f)
const codeFiles = ['src', 'dev', '.storybook'].flatMap((d) => walk(path.join(frontend, d), (f) => /\.(tsx?|jsx?|mjs)$/.test(f) && !isTest(f)))
const cssFiles = ['src', 'dev'].flatMap((d) => walk(path.join(frontend, d), (f) => f.endsWith('.css') && f !== homeCssPath))
const htmlFiles = walk(path.join(frontend, 'src'), (f) => f.endsWith('.html'))
const goFiles = walk(path.join(panel, 'internal'), (f) => f.endsWith('.go') && !isTest(f) && f !== homeTemplate)

const require = createRequire(path.join(frontend, 'package.json'))
// 与 vite 插件同一套解析：相对路径按所在文件，包名按 node_modules
const homeCompiler = () =>
  compile(read(homeCssPath), {
    base: path.dirname(homeCssPath),
    async loadStylesheet(id, base) {
      const p = id.startsWith('.') ? path.resolve(base, id) : require.resolve(id)
      return { path: p, base: path.dirname(p), content: read(p) }
    },
  })

/** 用首页那套配置逐个试：能生成样式的就是 Tailwind 类 */
async function tailwindClasses(candidates: Iterable<string>): Promise<Set<string>> {
  const c = await homeCompiler()
  let prev = c.build([])
  const hits = new Set<string>()
  for (const cand of new Set(candidates)) {
    const out = c.build([cand])
    if (out !== prev) hits.add(cand)
    prev = out
  }
  return hits
}

/** className 表达式里的字符串字面量（含模板字符串的静态部分），拆成一个个类名 */
function classNamesInCode(src: string): string[] {
  const out: string[] = []
  for (const m of src.matchAll(/\bclass(?:Name)?=/g)) {
    let i = m.index + m[0].length
    let expr: string
    if (src[i] === '"' || src[i] === "'") {
      const end = src.indexOf(src[i]!, i + 1)
      expr = src.slice(i, end + 1)
    } else if (src[i] === '{') {
      let depth = 0
      const start = i
      for (; i < src.length; i++) {
        if (src[i] === '{') depth++
        else if (src[i] === '}' && --depth === 0) break
      }
      expr = src.slice(start, i + 1)
    } else continue
    for (const lit of expr.matchAll(/'([^'\n]*)'|"([^"\n]*)"|`((?:[^`\\]|\\.)*)`/g)) {
      const text = (lit[1] ?? lit[2] ?? lit[3] ?? '').replace(/\$\{[^}]*\}/g, ' ')
      out.push(...text.split(/\s+/).filter(Boolean))
    }
  }
  for (const m of src.matchAll(/classList\.(?:add|toggle|remove|replace)\(([^)]*)\)/g)) {
    for (const lit of m[1]!.matchAll(/'([^']*)'|"([^"]*)"/g)) out.push(lit[1] ?? lit[2]!)
  }
  return out
}

/** 全局样式（非 CSS Modules）里选择器用到的类名：与首页的全局工具类同名就会被它改样式 */
function globalClassSelectors(css: string): string[] {
  const preludes = [...stripComments(css).matchAll(/([^{};]+)\{/g)].map((m) => m[1]!)
  return preludes.filter((p) => !p.trim().startsWith('@')).flatMap((p) => [...p.matchAll(/\.(-?[_a-zA-Z][\w-]*)/g)].map((m) => m[1]!))
}

const TAILWIND_CSS = /@import\s+(?:url\()?['"]?(?:tailwindcss|@tailwindcss)|@(?:tailwind|apply|theme|utility|source|custom-variant|variant|reference|config|plugin)\b|--tw-/
const TAILWIND_IMPORT = /\bfrom\s+['"](?:tailwindcss|@tailwindcss\/[^'"]+|tailwind-merge|tailwind-variants|class-variance-authority|@radix-ui\/[^'"]+|shadcn[^'"]*|@\/components\/ui[^'"]*)['"]/

describe('SEO 首页例外：Tailwind 只在首页里', () => {
  it('首页以外的 CSS 不含 Tailwind 指令或 --tw- 变量', () => {
    const bad = cssFiles.filter((f) => TAILWIND_CSS.test(stripComments(read(f)))).map(rel)
    expect(bad, 'Tailwind 只准写在 src/customer/home.css').toEqual([])
  })

  it('只有 vite.config.ts 引 Tailwind 插件，home.css 只由用户端入口加载', () => {
    const bad = codeFiles.filter((f) => TAILWIND_IMPORT.test(read(f))).map(rel)
    expect(bad, '不许在页面代码里引 Tailwind、shadcn 及其配套库').toEqual([])
    const importers = codeFiles.filter((f) => /['"][./]*(?:customer\/)?home\.css['"]/.test(read(f))).map(rel)
    expect(importers).toEqual(['frontend/src/customer/main.tsx'])
  })

  it('首页以外的类名、全局样式类不是 Tailwind 工具类', async () => {
    const where = new Map<string, Set<string>>()
    const note = (names: string[], f: string) => {
      for (const n of names) where.set(n, (where.get(n) ?? new Set()).add(rel(f)))
    }
    for (const f of [...codeFiles, ...htmlFiles, ...goFiles]) note(classNamesInCode(read(f)), f)
    for (const f of cssFiles.filter((f) => !f.endsWith('.module.css'))) note(globalClassSelectors(read(f)), f)
    expect(where.size, '提取到的类名太少，提取逻辑可能失效').toBeGreaterThan(20)
    const hits = await tailwindClasses(where.keys())
    for (const n of where.keys()) if (n.startsWith('ph-')) hits.add(n)
    const bad = [...hits].map((c) => `${c}（${[...where.get(c)!].join('、')}）`)
    expect(bad, 'Tailwind 类名与 ph- 首页专用类只准用在首页模板 home_render.go').toEqual([])
  })
})

type Rule = { selector: string; at: string[]; decls: [string, string][] }

/** 按顶层逗号切选择器列表（:where(a, b) 里的逗号不算） */
function splitSelectors(sel: string): string[] {
  const parts: string[] = []
  let depth = 0
  let cur = ''
  for (const ch of sel) {
    if (ch === '(' || ch === '[') depth++
    else if (ch === ')' || ch === ']') depth--
    if (ch === ',' && depth === 0) {
      parts.push(cur.trim())
      cur = ''
    } else cur += ch
  }
  return [...parts, cur.trim()].filter(Boolean)
}

/** 把编译产物拆成平铺的样式规则：记下所在 @层/@media 链，CSS 嵌套的 & 按父选择器展开 */
function flatten(css: string, at: string[] = [], parent = ''): { rules: Rule[]; atRules: string[] } {
  const rules: Rule[] = []
  const atRules: string[] = []
  const decls: [string, string][] = []
  let i = 0
  let buf = ''
  while (i < css.length) {
    const ch = css[i]!
    if (ch === ';') {
      const d = buf.trim()
      if (d.startsWith('@')) atRules.push(d)
      else if (d) {
        const k = d.indexOf(':')
        decls.push([d.slice(0, k).trim(), d.slice(k + 1).trim()])
      }
      buf = ''
      i++
    } else if (ch === '{') {
      let depth = 1
      let j = i + 1
      for (; depth > 0; j++) depth += css[j] === '{' ? 1 : css[j] === '}' ? -1 : 0
      const prelude = buf.trim()
      const body = css.slice(i + 1, j - 1)
      if (prelude.startsWith('@')) {
        atRules.push(prelude)
        if (!/^@(?:keyframes|property|font-face)\b/.test(prelude)) {
          const inner = flatten(body, [...at, prelude], parent)
          rules.push(...inner.rules)
          atRules.push(...inner.atRules)
        }
      } else {
        const sel = parent ? splitSelectors(prelude).flatMap((s) => splitSelectors(parent).map((p) => (s.includes('&') ? s.replaceAll('&', p) : `${p} ${s}`))).join(', ') : prelude
        const inner = flatten(body, at, sel)
        rules.push(...inner.rules)
        atRules.push(...inner.atRules)
      }
      buf = ''
      i = j
    } else {
      buf += ch
      i++
    }
  }
  const last = buf.trim()
  if (last && !last.startsWith('@')) {
    const k = last.indexOf(':')
    decls.push([last.slice(0, k).trim(), last.slice(k + 1).trim()])
  }
  if (parent && decls.length) rules.push({ selector: parent, at, decls })
  return { rules, atRules }
}

describe('SEO 首页例外：首页样式不改用户端的令牌和全局样式', async () => {
  const compiler = await homeCompiler()
  const candidates = read(homeTemplate).split(/[\s"'`<>{}]+/).filter(Boolean)
  const { rules, atRules } = flatten(stripComments(compiler.build(candidates)))
  const inUtilities = (r: Rule) => r.at.some((a) => a.startsWith('@layer utilities'))
  // 限在首页：选择器里有 #ph-home，或只选 ph- 前缀的首页专用类（这类名首页以外不许用，见上面的类名检查）
  const scoped = (sel: string) => splitSelectors(sel).every((s) => s.includes('#ph-home') || /^[^\s]*\.ph-/.test(s))
  // Tailwind 在不支持 @property 的浏览器上给 --tw-* 兜底：只许这一条全局规则，且只写 --tw-*
  const twFallback = (r: Rule) => r.at.some((a) => a.startsWith('@layer properties')) && r.decls.every(([k]) => k.startsWith('--tw-'))

  it('编译产物能解析出首页规则', () => {
    expect(rules.filter((r) => scoped(r.selector)).length).toBeGreaterThan(10)
    expect(rules.filter(inUtilities).length).toBeGreaterThan(50)
  })

  it('除工具类外每条规则都限在 #ph-home 里', () => {
    const bad = rules.filter((r) => !scoped(r.selector) && !inUtilities(r) && !twFallback(r)).map((r) => r.selector)
    expect(bad, '首页不许写 :root、html、body、* 等全局规则（用 theme(inline)、不引 preflight）').toEqual([])
  })

  it('工具类只是单个类选择器，#ph-home 以外只声明 --tw-* 变量', () => {
    const badSel = rules.filter((r) => inUtilities(r) && !scoped(r.selector) && !splitSelectors(r.selector).every((s) => /^(?::where\(|:is\()*\.[\w\\-]/.test(s))).map((r) => r.selector)
    expect(badSel).toEqual([])
    const badVar = rules.filter((r) => !scoped(r.selector)).flatMap((r) => r.decls.filter(([k]) => k.startsWith('--') && !k.startsWith('--tw-')).map(([k]) => `${r.selector} { ${k} }`))
    expect(badVar, '用户端令牌（--brand、--radius-md 等）只能读，不能在首页以外重设').toEqual([])
  })

  it('品牌色取后台主题、品牌名取站点设置，都不写死', () => {
    // 首页的主色、焦点环与品牌点缀只引用用户端的品牌令牌（后台主题色经 appearance.ts 写进这些令牌）
    const brandVars = rules.filter((r) => scoped(r.selector)).flatMap((r) => r.decls).filter(([k]) => ['--primary', '--primary-foreground', '--ring'].includes(k))
    expect(brandVars.length).toBeGreaterThanOrEqual(6)
    expect(brandVars.filter(([, v]) => !/^var\(--(?:brand|on-brand|brand-mark)\)$/.test(v))).toEqual([])
    const brandUtility = rules.find((r) => r.selector === '.bg-brand')
    expect(brandUtility?.decls).toEqual([['background-color', 'var(--brand-mark) !important']])
    // 品牌名只经模板的 {{.SiteName}}，不写产品缺省名
    const template = read(homeTemplate)
    expect(template).toContain('{{.SiteName}}')
    expect(`${template}\n${read(homeCssPath)}`).not.toMatch(/pandora|潘多拉/i)
  })

  it('@property 只注册 --tw-*，@keyframes 只用 ph- 前缀', () => {
    const props = atRules.filter((a) => a.startsWith('@property')).filter((a) => !/^@property\s+--tw-/.test(a))
    expect(props).toEqual([])
    const frames = atRules.filter((a) => a.startsWith('@keyframes')).filter((a) => !/^@keyframes\s+ph-/.test(a))
    expect(frames).toEqual([])
  })
})
