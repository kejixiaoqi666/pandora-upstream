import { existsSync, readdirSync, readFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'
import {
  ADMIN_OVERRIDES,
  ADMIN_RADIUS,
  COLOR_TOKENS,
  RADIUS_SCALE,
  ROLE_TOKENS,
  SPACE_SCALE,
  TYPE_SCALE,
  normalizeCssValue,
} from '../src/styles/design-tokens'

const stylesDir = new URL('../src/styles/', import.meta.url)
const read = (name: string) => readFileSync(new URL(name, stylesDir), 'utf8')

type Declarations = Map<string, string>

// 只认本工程的写法：顶层规则 + 一层 @media，不需要通用 CSS 解析器。
// @media 里的覆盖（窄屏边距）单独收集，不混进顶层 :root。
function parseBlocks(css: string): Map<string, Declarations[]> {
  const stripped = css.replace(/\/\*[\s\S]*?\*\//g, '').replace(/@media[^{]*\{(?:[^{}]*\{[^{}]*\})*\s*\}/g, '')
  const blocks = new Map<string, Declarations[]>()
  for (const [, selector, body] of stripped.matchAll(/([^{}]+)\{([^{}]*)\}/g)) {
    const decls: Declarations = new Map()
    for (const [, name, value] of body!.matchAll(/(--[\w-]+)\s*:\s*([^;]+);/g)) decls.set(name!, value!.trim())
    const key = selector!.trim().replace(/\s+/g, ' ')
    blocks.set(key, [...(blocks.get(key) ?? []), decls])
  }
  return blocks
}

const merged = (list: Declarations[] | undefined): Declarations => new Map(list?.flatMap((d) => [...d]) ?? [])

const tokens = parseBlocks(read('tokens.css'))
const light = merged(tokens.get(':root'))
const dark = merged(tokens.get(":root[data-theme='dark']"))
const roles = parseBlocks(read('roles.css'))
const portal = merged(roles.get(":root[data-app='portal']"))
const admin = merged(roles.get(":root[data-app='admin']"))

describe('portal button states', () => {
  it('keeps the hot gradient on the readable brand stops', () => {
    const css = readFileSync(new URL('../src/portal/kit/Btn.module.css', import.meta.url), 'utf8')
    const background = /\.hot\s*\{\s*background:\s*([^;]+);/.exec(css)?.[1]
    expect(background).toBe('linear-gradient(90deg, var(--brand-deep), var(--brand))')
  })

  it('keeps mobile checkout in document flow after desktop declarations', () => {
    const css = readFileSync(new URL('../src/portal/screens/checkout/Checkout.module.css', import.meta.url), 'utf8')
    const sticky = css.indexOf('position: sticky')
    const mobile = css.lastIndexOf('@media (max-width: 959px)')
    expect(mobile).toBeGreaterThan(sticky)
    expect(css.slice(mobile)).toMatch(/\.bill\s*\{\s*position: static/)
  })

  it('keeps skin decoration below disabled state specificity', () => {
    const css = readFileSync(new URL('../src/portal/kit/Btn.module.css', import.meta.url), 'utf8')
    const overrides = [...css.matchAll(/([^{}]+)\{[^{}]*\}/g)].map((m) => m[1]!.trim()).filter((s) => s.includes('data-skin'))
    expect(overrides).toHaveLength(4)
    // 皮肤选择器全部包在 :where 里，优先级不超过一个类，盖不过 disabled / busy 状态
    for (const selector of overrides) expect(selector).toMatch(/:global\(:where\((:root\[data-skin='(capsule|vitayr|aurora)'\](, )?)+\)\) \.\w+\s*$/)
    expect(css).toContain('.btn:disabled:not(.busy)')
    expect(css).toContain(".btn[aria-disabled='true']")
  })
})

describe('colour tokens match the design spec', () => {
  it.each(COLOR_TOKENS.map((t) => [t.name, t] as const))('%s', (name, token) => {
    expect(normalizeCssValue(light.get(name) ?? 'missing')).toBe(normalizeCssValue(token.light))
    expect(normalizeCssValue(dark.get(name) ?? 'missing')).toBe(normalizeCssValue(token.dark))
  })

  it('declares exactly the same colour keys in light and dark', () => {
    const themed = (d: Declarations) => [...d.keys()].filter((k) => COLOR_TOKENS.some((t) => t.name === k)).sort()
    const darkKeys = [...dark.keys()].sort()
    expect(darkKeys).toEqual(themed(light))
    expect(darkKeys).toEqual(COLOR_TOKENS.map((t) => t.name).sort())
  })
})

describe('scale tokens match the design spec', () => {
  it('spacing and radii', () => {
    for (const t of [...SPACE_SCALE, ...RADIUS_SCALE]) expect(light.get(t.name), t.name).toBe(t.value)
  })

  it('type scale sizes and tracking', () => {
    for (const t of TYPE_SCALE) {
      expect(light.get(`--fs-${t.name}`), t.name).toBe(t.size)
      if (t.tracking !== '0') expect(light.get(`--ls-${t.name}`), t.name).toBe(t.tracking)
    }
  })
})

describe('role tokens', () => {
  it('enlarges portal touch controls without changing desktop or admin roles', () => {
    const mobile = /@media \(max-width: 959px\)\s*\{\s*:root\[data-app='portal'\]\s*\{([^}]+)\}/.exec(read('roles.css'))?.[1]
    expect(mobile).toBeDefined()
    for (const name of ['--h-control-sm', '--h-control-xs', '--segment-h', '--segment-h-sm']) {
      expect(mobile).toContain(`${name}: 44px`)
    }
  })

  it('pads admin button hit areas to 44px on touch devices without changing how buttons look', () => {
    const coarse = /@media \(pointer: coarse\)\s*\{\s*:root\[data-app='admin'\]\s*\{([^}]+)\}/.exec(read('roles.css'))?.[1]
    expect(coarse).toContain('--hit-min: 44px')
    const button = readFileSync(new URL('../src/ui/Button.module.css', import.meta.url), 'utf8')
    expect(button).toMatch(/\.button::before\s*\{[^}]*height: max\(100%, var\(--hit-min\)\)/)
  })

  it.each(ROLE_TOKENS.map((t) => [t.name, t] as const))('%s', (name, token) => {
    expect(portal.get(name)).toBe(token.portal)
    expect(admin.get(name)).toBe(token.admin)
  })

  it('portal and admin declare the same role keys', () => {
    expect([...admin.keys()].sort()).toEqual([...portal.keys()].sort())
    expect([...portal.keys()].sort()).toEqual(ROLE_TOKENS.map((t) => t.name).sort())
  })
})

describe('admin overrides', () => {
  const lightBlock = merged(roles.get("html[data-app='admin']"))
  const darkBlock = merged(roles.get("html[data-app='admin'][data-theme='dark']"))

  it.each(ADMIN_OVERRIDES.map((t) => [t.name, t] as const))('%s', (name, token) => {
    expect(normalizeCssValue(lightBlock.get(name) ?? 'missing')).toBe(normalizeCssValue(token.light))
    expect(normalizeCssValue(darkBlock.get(name) ?? 'missing')).toBe(normalizeCssValue(token.dark))
  })

  it('uses the admin radius scale', () => {
    for (const t of ADMIN_RADIUS) expect(lightBlock.get(t.name), t.name).toBe(t.value)
  })

  it('declares nothing beyond ADMIN_OVERRIDES and ADMIN_RADIUS', () => {
    const lightNames = [...ADMIN_OVERRIDES.map((t) => t.name), ...ADMIN_RADIUS.map((t) => t.name)].sort()
    expect([...lightBlock.keys()].sort()).toEqual(lightNames)
    expect([...darkBlock.keys()].sort()).toEqual(ADMIN_OVERRIDES.map((t) => t.name).sort())
  })
})

describe('stylesheets stay self-contained', () => {
  const files = readdirSync(stylesDir).filter((f) => f.endsWith('.css'))
  const declared = new Set(
    files.flatMap((f) => [...read(f).matchAll(/(--[\w-]+)\s*:/g)].map((m) => m[1]!)),
  )

  it.each(files)('%s only references declared custom properties', (file) => {
    for (const [, name] of read(file).matchAll(/var\((--[\w-]+)/g)) expect(declared, `${file}: ${name}`).toContain(name)
  })

  it.each(files)('%s loads nothing from other origins', (file) => {
    // CSP 是 font-src / style-src 'self'：外链字体或 @import 远程样式上线后会被浏览器拒绝
    expect(read(file)).not.toMatch(/url\(\s*['"]?(https?:)?\/\//)
    expect(read(file)).not.toMatch(/@import\s+['"]?(https?:)?\/\//)
  })

  // 组件样式可以声明自己的局部变量（如 Button 的 --h / --pad），其余必须是全局令牌
  const uiDir = new URL('../src/ui/', import.meta.url)
  const uiFiles = readdirSync(uiDir).filter((f) => f.endsWith('.css'))
  it.each(uiFiles)('ui/%s only references declared custom properties', (file) => {
    const source = readFileSync(new URL(file, uiDir), 'utf8')
    const local = new Set([...source.matchAll(/(--[\w-]+)\s*:/g)].map((m) => m[1]!))
    for (const [, name] of source.matchAll(/var\((--[\w-]+)/g)) {
      expect(declared.has(name!) || local.has(name!), `ui/${file}: ${name}`).toBe(true)
    }
  })

  it('every @font-face source is a bundled file', () => {
    const urls = [...read('fonts.css').matchAll(/url\('([^']+)'\)/g)].map((m) => m[1]!)
    expect(urls.length).toBe(5)
    for (const url of urls) expect(existsSync(new URL(url, stylesDir)), url).toBe(true)
    expect(existsSync(new URL('fonts/OFL.txt', stylesDir))).toBe(true)
    // 国旗字体（Twemoji，图案 CC-BY 4.0）的出处与许可随包放
    expect(existsSync(new URL('fonts/TWEMOJI-FLAGS-LICENSE.md', stylesDir))).toBe(true)
  })
})
