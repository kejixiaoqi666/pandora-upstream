import { existsSync, readdirSync, readFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'
import {
  BODY_LEADING,
  COLOR_TOKENS,
  DENSITIES,
  DENSITY_ROLE_TOKENS,
  HOLD_CONFIRM_MS,
  MOTION_EASE,
  MOTION_TOKENS,
  RADIUS_SCALE,
  REDUCED_MOTION,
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
const density = (css: ReturnType<typeof parseBlocks>) =>
  Object.fromEntries(DENSITIES.map((d) => [d, merged(css.get(`[data-density='${d}']`))])) as Record<(typeof DENSITIES)[number], Declarations>
const tokenDensity = density(tokens)
const roles = parseBlocks(read('roles.css'))
const shared = merged(roles.get(':root'))
const roleDensity = density(roles)

/** 取某条 @media 里第一条规则的声明（parseBlocks 把 @media 剥掉了） */
function mediaBlock(css: string, query: string, selector: string): Declarations {
  const stripped = css.replace(/\/\*[\s\S]*?\*\//g, '')
  const at = stripped.indexOf(`@media ${query}`)
  const body = at < 0 ? '' : (new RegExp(`${selector.replace(/[[\]()']/g, '\\$&')}\\s*\\{([^}]*)\\}`).exec(stripped.slice(at))?.[1] ?? '')
  return new Map([...body.matchAll(/(--[\w-]+)\s*:\s*([^;]+);/g)].map((m) => [m[1]!, m[2]!.trim()]))
}

// 一条字号刻度（规划第 9 节，D1 定稿）：两种密度都从这里取，不出现 13.5、12.5 这类刻度外的值
const TYPE_LADDER = ['11px', '12px', '13px', '14px', '15px', '16px', '18px', '20px', '24px', '36px']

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

  it('easing curves and the hold-to-confirm duration', () => {
    for (const t of MOTION_EASE) expect(light.get(t.name), t.name).toBe(t.value)
    expect(light.get('--motion-dur-hold')).toBe(`${HOLD_CONFIRM_MS}ms`)
  })

  it('type scale sizes and tracking, per density', () => {
    for (const t of TYPE_SCALE) {
      if (t.comfortable === t.compact) {
        // 两种密度相同的只写在 :root，密度块里不重复
        expect(light.get(`--fs-${t.name}`), t.name).toBe(t.compact)
        for (const d of DENSITIES) expect(tokenDensity[d].has(`--fs-${t.name}`), `${d} ${t.name}`).toBe(false)
      } else {
        expect(light.has(`--fs-${t.name}`), t.name).toBe(false)
        for (const d of DENSITIES) expect(tokenDensity[d].get(`--fs-${t.name}`), `${d} ${t.name}`).toBe(t[d])
      }
      if (t.tracking !== '0') expect(light.get(`--ls-${t.name}`), t.name).toBe(t.tracking)
    }
    for (const d of DENSITIES) expect(tokenDensity[d].get('--lh-body'), d).toBe(BODY_LEADING[d])
  })

  it('keeps every font size on the one ladder and the floors from the plan', () => {
    for (const t of TYPE_SCALE) for (const d of DENSITIES) expect(TYPE_LADDER, `${d} ${t.name}`).toContain(t[d])
    for (const r of DENSITY_ROLE_TOKENS.filter((x) => /size/.test(x.name))) {
      for (const d of DENSITIES) if (/^\d/.test(r[d])) expect(TYPE_LADDER, `${d} ${r.name}`).toContain(r[d])
    }
    const size = (name: string, d: (typeof DENSITIES)[number]) => TYPE_SCALE.find((t) => t.name === name)![d]
    // 正文：后台 14、用户端 16；后台最小 13（管理端规范 12-06，xiaobai「字号太小」），用户端中文最小 13、纯数字英文最小 12
    expect([size('body', 'compact'), size('caption', 'compact'), size('micro', 'compact')]).toEqual(['14px', '13px', '13px'])
    expect([size('h2', 'compact'), size('h3', 'compact'), size('body-sm', 'compact')]).toEqual(['20px', '16px', '13px'])
    expect([size('body', 'comfortable'), size('caption', 'comfortable'), size('micro', 'comfortable')]).toEqual(['16px', '13px', '12px'])
  })

  it('motion durations and amounts, per density', () => {
    for (const t of MOTION_TOKENS) for (const d of DENSITIES) expect(tokenDensity[d].get(t.name), `${d} ${t.name}`).toBe(t[d])
    // 后台克制：所有时长不超过 150ms（规划：弹窗、抽屉、下拉只用 fast 一档）
    for (const t of MOTION_TOKENS.filter((x) => x.name.startsWith('--motion-dur-'))) expect(Number.parseInt(t.compact), t.name).toBeLessThanOrEqual(150)
  })

  it('both densities declare the same keys', () => {
    expect([...tokenDensity.compact.keys()].sort()).toEqual([...tokenDensity.comfortable.keys()].sort())
  })

  it('reduced motion degrades every motion token at the token layer', () => {
    const reduced = mediaBlock(read('tokens.css'), '(prefers-reduced-motion: reduce)', '[data-density]')
    expect(Object.fromEntries(reduced)).toEqual(REDUCED_MOTION)
    expect([...reduced.keys()].sort()).toEqual(MOTION_TOKENS.map((t) => t.name).sort())
  })
})

describe('role tokens', () => {
  it('pads compact button hit areas to 44px on touch devices without changing how buttons look', () => {
    expect(mediaBlock(read('roles.css'), '(pointer: coarse)', "[data-density='compact']").get('--hit-min')).toBe('44px')
    const button = readFileSync(new URL('../src/ui/Button.module.css', import.meta.url), 'utf8')
    expect(button).toMatch(/\.button::before\s*\{[^}]*height: max\(100%, var\(--hit-min\)\)/)
  })

  it.each(ROLE_TOKENS.map((t) => [t.name, t] as const))('shared %s', (name, token) => {
    expect(shared.get(name)).toBe(token.value)
  })

  it.each(DENSITY_ROLE_TOKENS.map((t) => [t.name, t] as const))('density %s', (name, token) => {
    for (const d of DENSITIES) expect(roleDensity[d].get(name), d).toBe(token[d])
  })

  it('declares each role once: shared or per density, and both densities have the same keys', () => {
    expect([...shared.keys()].sort()).toEqual(ROLE_TOKENS.map((t) => t.name).sort())
    for (const d of DENSITIES) expect([...roleDensity[d].keys()].sort(), d).toEqual(DENSITY_ROLE_TOKENS.map((t) => t.name).sort())
  })

  it('colours, fonts and radii do not change with density or entry', () => {
    // 两端同一套颜色：角色与密度块里不覆盖颜色令牌、不出现入口分支；圆角与字体只在共用块里
    const css = read('roles.css').replace(/\/\*[\s\S]*?\*\//g, '')
    expect(css).not.toMatch(/data-app/)
    for (const d of DENSITIES) {
      for (const name of roleDensity[d].keys()) {
        expect(COLOR_TOKENS.some((t) => t.name === name), `${d} ${name}`).toBe(false)
        expect(name, d).not.toMatch(/radius|font-ui/)
      }
    }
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

  // 用户端规范 · 最少样式版（12-05，xiaobai 确认）。允许清单与 .agents/rules/customer-kit.md「用户端规范」
  // 及规范文档的令牌表一一对应：改样式先改文档，再改这里和令牌，最后改页面。
  // 已收拢的样式登记在 customerStyled，各页面收拢完再加进来；第三方品牌色在行尾注「固定色」才放行
  const customerDir = new URL('../src/customer/', import.meta.url)
  const customerStyled = [
    'Shell.module.css',
    'AuthPage.module.css',
    'SiteBrand.module.css',
    'Notices.module.css',
    ...[
      'kit',
      'screens/common',
      'screens/subs',
      'screens/plans',
      'screens/checkout',
      'screens/orders',
      'screens/wallet',
      'screens/referral',
      'screens/me',
      'screens/messages',
      'screens/account',
      'screens/reseller',
      'screens/tickets',
      'screens/help',
    ].flatMap((dir) =>
      readdirSync(new URL(`${dir}/`, customerDir))
        .filter((f) => f.endsWith('.css'))
        .map((f) => `${dir}/${f}`),
    ),
  ]
  const CUSTOMER_FONT_SIZES = new Set(['var(--fs-h1)', 'var(--fs-body)', 'var(--fs-body-sm)', 'var(--button-font-size)', 'var(--button-font-size-sm)', 'inherit'])
  const CUSTOMER_FONT_WEIGHTS = new Set(['var(--fw-regular)', 'var(--fw-semibold)', 'var(--button-strong-weight)', 'inherit'])
  const CUSTOMER_FORBIDDEN = /var\(--(text-3|brand-ink|brand-deep|brand-soft|brand-tint|brand-line|ok|ok-soft|ok-line|info|info-soft|info-line|fs-display|fs-h2|fs-h3|fs-caption|fs-micro|fw-medium)\)|gradient/
  it.each(customerStyled)('customer/%s follows the minimal style spec', (file) => {
    const source = readFileSync(new URL(file, customerDir), 'utf8')
    const lines = source.split('\n')
    // 去掉注释、保留换行，行号对得上；放行标记写在注释里，所以对原行查
    const code = source.replace(/\/\*[\s\S]*?\*\//g, (c) => c.replace(/[^\n]/g, '')).split('\n')
    code.forEach((line, i) => {
      const at = `customer/${file}:${i + 1}`
      const size = /font-size:\s*([^;]+);/.exec(line)?.[1]?.trim()
      // 大数字只有一档 56，行尾注「展示尺寸」
      if (size !== undefined && !CUSTOMER_FONT_SIZES.has(size)) {
        expect(size, at).toBe('56px')
        expect(lines[i], at).toContain('展示尺寸')
      }
      const weight = /font-weight:\s*([^;]+);/.exec(line)?.[1]?.trim()
      if (weight !== undefined) expect(CUSTOMER_FONT_WEIGHTS.has(weight), `${at} font-weight: ${weight}`).toBe(true)
      expect(CUSTOMER_FORBIDDEN.exec(line)?.[0], at).toBeUndefined()
      if (/#[0-9a-f]{3,8}\b|rgba?\(/i.test(line)) expect(lines[i], at).toContain('固定色')
      // --brand-mark 只给 Logo 圆点
      if (line.includes('--brand-mark')) expect(file, at).toBe('SiteBrand.module.css')
    })
  })

  // 管理端规范（12-06 定稿，.agents/rules/screens-admin.md「管理端规范」）：外框、kit、页面的 CSS
  // 字号只用四档令牌、字重只用 400 / 600、灰只用两级、不画实线下划线，一处都不许违反。
  // SVG 里 viewBox 坐标系的字号不是屏幕像素，行尾注「SVG 坐标」才放行。
  const adminDir = new URL('../src/admin/', import.meta.url)
  const adminCss = (dir: string): string[] =>
    readdirSync(new URL(dir, adminDir), { withFileTypes: true }).flatMap((e) =>
      e.isDirectory() ? adminCss(`${dir}${e.name}/`) : e.name.endsWith('.css') ? [`${dir}${e.name}`] : [],
    )
  const ADMIN_FONT_SIZES = new Set(['var(--fs-h1)', 'var(--fs-h2)', 'var(--fs-h3)', 'var(--fs-body)', 'var(--fs-body-sm)', 'inherit'])
  const ADMIN_FONT_WEIGHTS = new Set(['var(--fw-regular)', 'var(--fw-semibold)', 'inherit'])
  const ADMIN_FORBIDDEN = /var\(--(text-3|fw-medium|fs-caption|fs-micro)\)/
  // 悬停只变色、不加下划线（12-06）：不写实线下划线；虚线下划线只给「悬停有说明」的提示
  const SOLID_UNDERLINE = /text-decoration:\s*underline(?!\s+dotted)/
  // 间距与行高（12-06）：padding / margin / gap 只用 --space-{2,4,8,12,16,24,32} 与角色令牌（--pad-*、--row-h* 等），
  // 行高只用 1、--lh-body、--lh-heading；不是间距的几何值（图标让位、发丝线、视觉隐藏）行尾注「几何」才放行。
  const ADMIN_SPACES = new Set(['0', 'auto', 'inherit', ...[2, 4, 8, 12, 16, 24, 32].map((n) => `var(--space-${n})`)])
  const ADMIN_LINE_HEIGHTS = new Set(['1', 'normal', 'inherit', 'var(--lh-body)', 'var(--lh-heading)'])
  const SPACING_PROP = /(?<![-\w])(padding(?:-[a-z-]+)?|margin(?:-[a-z-]+)?|gap|row-gap|column-gap|line-height)\s*:\s*([^;]+);/g
  const ROLE_SPACE = /var\(--(pad-[\w-]+|row-h[\w-]*|row-pad-[\w-]+|card-[\w-]+|table-[\w-]+|tab-[\w-]+|gutter|segment-[\w-]+|tag-[\w-]+|page-[\w-]+|panel-[\w-]+)\)/g
  const offScale = (prop: string, value: string): boolean => {
    const v = value.replace(/\s*!important$/, '').trim()
    if (prop === 'line-height') return !ADMIN_LINE_HEIGHTS.has(v)
    const parts = v
      .replace(ROLE_SPACE, '0')
      .replace(/calc\(var\(--space-\d+\) \* -1\)/g, (c) => c.slice(5, c.indexOf(')') + 1))
      .split(/\s+/)
    return parts.some((p) => !ADMIN_SPACES.has(p) && !p.endsWith('%'))
  }
  /** 一份 CSS 里违反管理端规范的地方（行号 + 原因） */
  const adminViolations = (file: string): string[] => {
    const source = readFileSync(new URL(file, adminDir), 'utf8')
    const lines = source.split('\n')
    const code = source.replace(/\/\*[\s\S]*?\*\//g, (c) => c.replace(/[^\n]/g, '')).split('\n')
    const out: string[] = []
    code.forEach((line, i) => {
      const at = `admin/${file}:${i + 1}`
      const size = /font-size:\s*([^;]+);/.exec(line)?.[1]?.trim()
      if (size !== undefined && !ADMIN_FONT_SIZES.has(size) && !lines[i]!.includes('SVG 坐标')) out.push(`${at} font-size: ${size}`)
      const weight = /font-weight:\s*([^;]+);/.exec(line)?.[1]?.trim()
      if (weight !== undefined && !ADMIN_FONT_WEIGHTS.has(weight)) out.push(`${at} font-weight: ${weight}`)
      const bad = ADMIN_FORBIDDEN.exec(line)?.[0]
      if (bad) out.push(`${at} ${bad}`)
      if (SOLID_UNDERLINE.test(line)) out.push(`${at} underline`)
      // font 简写里的字号同样算（如 font: 11px var(--font-mono)），只许 inherit 这类不带长度的写法
      const short = /\bfont:\s*([^;]+);/.exec(line)?.[1]?.trim()
      if (short !== undefined && /\d(px|rem|em)\b/.test(short)) out.push(`${at} font: ${short}`)
      if (!lines[i]!.includes('几何')) {
        for (const m of line.matchAll(SPACING_PROP)) if (offScale(m[1]!, m[2]!)) out.push(`${at} ${m[1]}: ${m[2]!.trim()}`)
      }
    })
    return out
  }
  const adminFiles = adminCss('')
  it.each(adminFiles)('admin/%s follows the admin style spec', (file) => {
    expect(adminViolations(file)).toEqual([])
  })

  // 两端共用的组件与样式（ui、shell、styles）同样不画实线下划线；用户端页面按 customer-kit.md 另管
  const commonCss = ['ui/', 'shell/', 'styles/'].flatMap((dir) =>
    readdirSync(new URL(`../src/${dir}`, import.meta.url))
      .filter((f) => f.endsWith('.css'))
      .map((f) => `../src/${dir}${f}`),
  )
  it('shared stylesheets draw no solid underline and links do not underline on hover', () => {
    const hits = commonCss.filter((f) =>
      readFileSync(new URL(f, import.meta.url), 'utf8')
        .replace(/\/\*[\s\S]*?\*\//g, '')
        .match(SOLID_UNDERLINE),
    )
    expect(hits).toEqual([])
    expect(read('roles.css')).toMatch(/--link-hover-decoration: none;/)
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
