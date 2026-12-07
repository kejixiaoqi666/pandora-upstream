import { existsSync, readdirSync, readFileSync, writeFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'
import {
  BODY_LEADING,
  CHART_TOKENS,
  COLOR_TOKENS,
  DENSITIES,
  DENSITY_ROLE_TOKENS,
  DISPLAY_NUMBER_PX,
  FONT_WEIGHTS,
  FORBIDDEN_COLORS,
  APP_FONT_SIZES,
  SPACE_LADDER,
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
import { colorDistance, contrastRatio, type Vision } from './color-vision'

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
  it.each([...COLOR_TOKENS, ...CHART_TOKENS].map((t) => [t.name, t] as const))('%s', (name, token) => {
    expect(normalizeCssValue(light.get(name) ?? 'missing')).toBe(normalizeCssValue(token.light))
    expect(normalizeCssValue(dark.get(name) ?? 'missing')).toBe(normalizeCssValue(token.dark))
  })

  it('declares exactly the same colour keys in light and dark', () => {
    const all = [...COLOR_TOKENS, ...CHART_TOKENS]
    const themed = (d: Declarations) => [...d.keys()].filter((k) => all.some((t) => t.name === k)).sort()
    const darkKeys = [...dark.keys()].sort()
    expect(darkKeys).toEqual(themed(light))
    expect(darkKeys).toEqual(all.map((t) => t.name).sort())
  })
})

// 图表分类色（设计规范第 10 节「图表」）：正常色觉与红绿色弱下彼此、与 --danger / --warn（IP 情报里的扫描、探测）都分得开，
// 对 --surface 有图形要求的 3:1。色差是 CIEDE2000，色弱是 Machado 2009 严重度 1.0（tests/color-vision.ts）
describe('chart colours stay apart for every reader', () => {
  const VISIONS: Vision[] = ['normal', 'protan', 'deutan']
  const MIN_DISTANCE = 10
  const token = (name: string) => COLOR_TOKENS.find((t) => t.name === name)!
  it.each(['light', 'dark'] as const)('%s', (mode) => {
    const surface = token('--surface')[mode].replace(/^#fff$/, '#ffffff')
    const others = ['--danger', '--warn'].map((n) => ({ name: n, value: token(n)[mode] }))
    const chart = CHART_TOKENS.map((t) => ({ name: t.name, value: t[mode] }))
    const close: string[] = []
    for (const c of chart) {
      const ratio = contrastRatio(c.value, surface)
      if (ratio < 3) close.push(`${c.name} 对 --surface 只有 ${ratio.toFixed(2)}:1`)
    }
    for (const [i, a] of chart.entries())
      for (const b of [...chart.slice(i + 1), ...others])
        for (const v of VISIONS) {
          const d = colorDistance(a.value, b.value, v)
          if (d < MIN_DISTANCE) close.push(`${a.name} / ${b.name} 在 ${v} 下色差 ${d.toFixed(1)}`)
        }
    expect(close).toEqual([])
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

  // 设计规范（.agents/rules/design-spec.md，两端一份）在 CSS 上的守卫：用户端、后台、两端共用的 ui / shell 三块，
  // 清单都从 design-tokens.ts 取（APP_FONT_SIZES、FONT_WEIGHTS、SPACE_LADDER、FORBIDDEN_COLORS），不在这里另写数值。
  // 还没改好的地方按「文件 → 规则 → 处数」登记在 tests/style-pending.json：处数只许变少（多了是新违例，少了要把登记改小），
  // STYLE_UPDATE_PENDING=1 按当前代码重写这份登记（只在改好了一批、要把数字改小时用，提交时看 diff 确认只减不增）。
  const srcDir = new URL('../src/', import.meta.url)
  const cssUnder = (dir: string): string[] =>
    readdirSync(new URL(dir, srcDir), { withFileTypes: true }).flatMap((e) =>
      e.isDirectory() ? cssUnder(`${dir}${e.name}/`) : e.name.endsWith('.css') ? [`${dir}${e.name}`] : [],
    )
  const fsVar = (names: readonly string[]) => names.map((n) => `var(--fs-${n})`)
  // 角色令牌里的字号、字重（按钮、分段、菜单、标签等），两种密度各自取值，组件只经它们改字号字重
  const roleVars = (re: RegExp) => [...ROLE_TOKENS, ...DENSITY_ROLE_TOKENS].filter((t) => re.test(t.name)).map((t) => `var(${t.name})`)
  const ROLE_SIZES = roleVars(/-size(-sm)?$/)
  const ROLE_WEIGHTS = roleVars(/-weight$/)
  const WEIGHTS = ['var(--fw-regular)', 'var(--fw-semibold)', 'inherit']
  expect(FONT_WEIGHTS).toEqual([400, 600])
  const SPACES = new Set(['0', 'auto', 'inherit', ...SPACE_LADDER.filter((n) => n > 0).map((n) => `var(--space-${n})`)])
  const LINE_HEIGHTS = new Set(['1', 'normal', 'inherit', 'var(--lh-body)', 'var(--lh-heading)'])
  const SPACING_PROP = /(?<![-\w])(padding(?:-[a-z-]+)?|margin(?:-[a-z-]+)?|gap|row-gap|column-gap|line-height)\s*:\s*([^;]+);/g
  const ROLE_SPACE = /var\(--(pad-[\w-]+|row-h[\w-]*|row-pad-[\w-]+|card-[\w-]+|table-[\w-]+|tab-[\w-]+|gutter|segment-[\w-]+|tag-[\w-]+|page-[\w-]+|panel-[\w-]+)\)/g
  const offScale = (prop: string, value: string): boolean => {
    const v = value.replace(/\s*!important$/, '').trim()
    if (prop === 'line-height') return !LINE_HEIGHTS.has(v)
    const parts = v
      .replace(ROLE_SPACE, '0')
      .replace(/calc\(var\(--space-\d+\) \* -1\)/g, (c) => c.slice(5, c.indexOf(')') + 1))
      .split(/\s+/)
    return parts.some((x) => !SPACES.has(x) && !x.endsWith('%'))
  }
  // 悬停只变色、不加下划线：不写实线下划线；虚线下划线只给「悬停有说明」的提示
  const SOLID_UNDERLINE = /text-decoration:\s*underline(?!\s+dotted)/
  // 颜色：两端都不用的令牌与渐变（mask-image 的渐变是遮罩，不是颜色，放行）；字号、字重由允许清单管
  const FORBIDDEN = new RegExp(`var\\((${FORBIDDEN_COLORS.join('|')})\\)|(?<!mask-image:.*)gradient`)

  // 图表分类色（--chart-*）只在这几份图表样式里用（设计规范第 10 节「图表」）；加图表时登记在这里
  const CHART_FILES = new Set(['admin/screens/dash/Charts.module.css', 'admin/screens/dash/Sales.module.css', 'admin/screens/ipintel/ipintel.module.css'])

  interface Area {
    sizes: Set<string>
    weights: Set<string>
  }
  const AREAS: Record<'customer' | 'admin' | 'shared', Area> = {
    // 用户端：三档字号 + 展示数字（行尾注「展示尺寸」）
    customer: { sizes: new Set([...fsVar(APP_FONT_SIZES.customer), ...ROLE_SIZES, 'inherit']), weights: new Set([...WEIGHTS, ...ROLE_WEIGHTS]) },
    admin: { sizes: new Set([...fsVar(APP_FONT_SIZES.admin), ...ROLE_SIZES, 'inherit']), weights: new Set([...WEIGHTS, ...ROLE_WEIGHTS]) },
    // 两端共用的组件：只用两端都有的字号档（交集），两端不同的经密度角色令牌
    shared: {
      sizes: new Set([...fsVar(APP_FONT_SIZES.customer.filter((n) => APP_FONT_SIZES.admin.includes(n))), ...ROLE_SIZES, 'inherit']),
      weights: new Set([...WEIGHTS, ...ROLE_WEIGHTS]),
    },
  }
  /** 一份 CSS 按规则分类的违例（行号 + 原因） */
  const violations = (file: string, area: Area): Record<string, string[]> => {
    const source = readFileSync(new URL(file, srcDir), 'utf8')
    const lines = source.split('\n')
    // 去掉注释、保留换行，行号对得上；放行标记写在注释里，所以对原行查
    const code = source.replace(/\/\*[\s\S]*?\*\//g, (c) => c.replace(/[^\n]/g, '')).split('\n')
    const out: Record<string, string[]> = {}
    const add = (rule: string, msg: string) => (out[rule] ??= []).push(msg)
    code.forEach((line, i) => {
      const at = `${file}:${i + 1}`
      const raw = lines[i]!
      const size = /font-size:\s*([^;]+);/.exec(line)?.[1]?.trim()
      if (size !== undefined && !area.sizes.has(size) && !(size === `${DISPLAY_NUMBER_PX}px` && raw.includes('展示尺寸')) && !raw.includes('SVG 坐标')) add('font-size', `${at} ${size}`)
      const short = /\bfont:\s*([^;]+);/.exec(line)?.[1]?.trim()
      if (short !== undefined && /\d(px|rem|em)\b/.test(short)) add('font-size', `${at} font: ${short}`)
      const weight = /font-weight:\s*([^;]+);/.exec(line)?.[1]?.trim()
      if (weight !== undefined && !area.weights.has(weight)) add('font-weight', `${at} ${weight}`)
      const bad = FORBIDDEN.exec(line)?.[0]
      if (bad) add('color', `${at} ${bad}`)
      if (/#[0-9a-f]{3,8}\b|rgba?\(/i.test(line) && !/mask-image/.test(line) && !raw.includes('固定色')) add('color', `${at} 色值`)
      if (line.includes('--brand-mark') && !file.endsWith('SiteBrand.module.css') && !file.startsWith('shell/')) add('color', `${at} --brand-mark 只给 Logo`)
      if (line.includes('--chart-') && !CHART_FILES.has(file)) add('color', `${at} 分类色只给图表（CHART_FILES）`)
      if (SOLID_UNDERLINE.test(line)) add('underline', at)
      // 断点：两端都是 960 / 640；后台页面另有 1279（侧栏加右侧属性栏放不下时收栏）；宽表的列隐藏档（1699 / 1339）要在同一行注明「列隐藏档」
      for (const m of line.matchAll(/@media[^{]*?\((?:max|min)-width:\s*(\d+)px\)/g)) {
        const px = Number(m[1])
        const ok = [959, 639, 960, 640].includes(px) || (px === 1279 && area === AREAS.admin) || ([1699, 1339].includes(px) && raw.includes('列隐藏档'))
        if (!ok) add('breakpoint', `${at} ${px}px`)
      }
      if (!raw.includes('几何')) for (const m of line.matchAll(SPACING_PROP)) if (offScale(m[1]!, m[2]!)) add('spacing', `${at} ${m[1]}: ${m[2]!.trim()}`)
    })
    return out
  }
  // 用户端首页片段（home.css）是服务端输出的营销页，不在用户端页面的规则里
  const specFiles: [string, Area][] = [
    ...cssUnder('customer/').filter((f) => !f.endsWith('/home.css')).map((f): [string, Area] => [f, AREAS.customer]),
    ...cssUnder('admin/').map((f): [string, Area] => [f, AREAS.admin]),
    ...[...cssUnder('ui/'), ...cssUnder('shell/')].map((f): [string, Area] => [f, AREAS.shared]),
  ]
  const pendingUrl = new URL('style-pending.json', import.meta.url)
  const pending: Record<string, Record<string, number>> = JSON.parse(readFileSync(pendingUrl, 'utf8'))
  if (process.env.STYLE_UPDATE_PENDING === '1') {
    const now: Record<string, Record<string, number>> = {}
    for (const [f, area] of specFiles) {
      const v = violations(f, area)
      if (Object.keys(v).length) now[f] = Object.fromEntries(Object.entries(v).sort().map(([k, list]) => [k, list.length]))
    }
    writeFileSync(pendingUrl, `${JSON.stringify(now, null, 2)}\n`)
  }
  it.each(specFiles.map(([f]) => f))('%s follows the design spec', (file) => {
    const v = violations(file, specFiles.find(([f]) => f === file)![1])
    const known = pending[file] ?? {}
    for (const rule of new Set([...Object.keys(v), ...Object.keys(known)])) {
      const n = v[rule]?.length ?? 0
      const k = known[rule] ?? 0
      // 多了：新违例，按 design-spec.md 改掉；少了：改好了，把 tests/style-pending.json 里这一项改小或删掉
      expect(n, `${file} ${rule}（style-pending.json 登记 ${k} 处）\n${(v[rule] ?? []).join('\n')}`).toBe(k)
    }
  })
  it('style-pending.json only names specFiles that exist', () => {
    const names = new Set(specFiles.map(([f]) => f))
    expect(Object.keys(pending).filter((f) => !names.has(f))).toEqual([])
  })

  it('links do not underline on hover', () => {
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
