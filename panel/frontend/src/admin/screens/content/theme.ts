import { brandDerived, darkBrandTokens } from '../../../styles/brand-palette'
import { COLOR_TOKENS } from '../../../styles/design-tokens'
import type { Theme } from './schemas'

// ---------------------------------------------------------------------------
// 编辑器里能改的 5 个浅色颜色：键是表单字段名，令牌名与后端 422 的 fields 键对应
// ---------------------------------------------------------------------------
export const THEME_COLORS = [
  ['bg', '--bg', '背景'],
  ['line', '--border', '分隔线'],
  ['muted', '--text-2', '次要文字'],
  ['ink', '--text', '主文字'],
  ['accent', '--brand', '品牌色'],
] as const
export type ColorKey = (typeof THEME_COLORS)[number][0]

/** 令牌名 → 设计规范默认浅色（缺键回退用） */
const LIGHT_DEFAULT: Readonly<Record<string, string>> = Object.fromEntries(COLOR_TOKENS.map((t) => [t.name, t.light]))

/** 新建（from = 复制来源，null 是空白新建）或编辑一个自定义主题 */
export type ThemeTarget = { kind: 'create'; from: Theme | null } | { kind: 'edit'; theme: Theme }

export interface ThemeForm {
  code: string
  name: string
  tagline: string
  colors: Record<ColorKey, string>
}

/** 键与后端 422 的 fields 一致 */
export type ThemeErrors = Record<string, string>

const str = (v: unknown) => (typeof v === 'string' ? v : '')

/** 生效主题的标语：去空白后为空就是没设 */
export function themeTagline(t: Pick<Theme, 'branding'>): string | null {
  const v = str(t.branding.tagline).trim()
  return v || null
}

/** 3 位十六进制展开成 6 位并转小写：#abc → #aabbcc；其它原样返回 */
function expandHex(value: string): string {
  const v = value.trim()
  if (/^#[0-9a-fA-F]{3}$/.test(v)) return `#${[...v.slice(1)].map((c) => c + c).join('')}`.toLowerCase()
  return v
}

/** 来源主题（编辑 = theme，复制 = from，空白新建 = null） */
const sourceOf = (target: ThemeTarget): Theme | null => (target.kind === 'edit' ? target.theme : target.from)

export function themeToForm(target: ThemeTarget): ThemeForm {
  const source = sourceOf(target)
  const branding = source?.branding ?? {}
  let code = ''
  let name = ''
  if (target.kind === 'edit') {
    code = target.theme.code
    name = target.theme.name
  } else if (source) {
    code = `${source.code}-copy`.slice(0, 39)
    name = `${[...source.name].slice(0, 57).join('')} 副本`
  }
  const colors = {} as Record<ColorKey, string>
  for (const [key, token] of THEME_COLORS) {
    colors[key] = expandHex(source?.tokens.light[token] ?? LIGHT_DEFAULT[token] ?? '')
  }
  return { code, name, tagline: str(branding.tagline).trim(), colors }
}

// ---------------------------------------------------------------------------
// 校验：与 Go 同一套规则（前端先拦一遍，后端照样会再校验）
// ---------------------------------------------------------------------------
const CODE_PATTERN = /^[a-z][a-z0-9_-]{1,38}$/
const COLOR_PATTERN = /^#[0-9a-fA-F]{6}$/
const runes = (v: string) => [...v].length

export function validateThemeForm(form: ThemeForm, creating: boolean): ThemeErrors {
  const errors: ThemeErrors = {}
  const code = form.code.trim().toLowerCase()
  if (creating) {
    if (!code) errors.code = '主题标识必填'
    else if (!CODE_PATTERN.test(code)) errors.code = '以小写字母开头，只含小写字母、数字、- 与 _，共 2–39 个字符'
  }
  const name = form.name.trim()
  if (!name || runes(name) > 60) errors.name = '主题名称必填，最多 60 个字'
  if (runes(form.tagline.trim()) > 80) errors['branding.tagline'] = '标语最多 80 个字'
  for (const [key, token] of THEME_COLORS) {
    if (!COLOR_PATTERN.test(form.colors[key].trim())) errors[`tokens.light.${token}`] = '写成 #RRGGBB'
  }
  return errors
}

interface ThemeRequest {
  code: string
  name: string
  create: boolean
  skin: Theme['skin']
  tokens: Record<'light' | 'dark', Record<string, string>>
  branding: { tagline?: string }
}

/**
 * 两组令牌一律补满 48 个：来源主题缺的键（旧主题、只存了几个键的自定义主题）用设计稿默认值，
 * 白名单外的键丢掉——保存时整组提交，后端不会再收到不认识的键
 */
function fullTokens(source: Theme | null): ThemeRequest['tokens'] {
  const out = { light: {}, dark: {} } as ThemeRequest['tokens']
  for (const mode of ['light', 'dark'] as const) {
    for (const t of COLOR_TOKENS) out[mode][t.name] = source?.tokens[mode][t.name]?.trim() || t[mode]
  }
  return out
}

// ---------------------------------------------------------------------------
// 品牌色的派生色：用户端主按钮是 --brand → --brand-deep 渐变、hot 按钮再加 --brand-mark，
// 主卡描边用 --brand-line。改了品牌色就按它推出浅色组这三个，没改时保留来源主题手调的值；
// 深色组跟品牌色走的 9 个令牌每次保存都按浅色品牌色重推（用户端读取时也按同一函数再算一次，两边一致）。
// ---------------------------------------------------------------------------

export function buildThemeRequest(form: ThemeForm, target: ThemeTarget): { ok: true; body: ThemeRequest } | { ok: false; errors: ThemeErrors } {
  const creating = target.kind === 'create'
  const errors = validateThemeForm(form, creating)
  if (Object.keys(errors).length > 0) return { ok: false, errors }
  const source = sourceOf(target)
  const tokens = fullTokens(source)
  const brandBefore = expandHex(tokens.light['--brand'] ?? '')
  for (const [key, token] of THEME_COLORS) tokens.light[token] = form.colors[key].trim()
  const brand = expandHex(form.colors.accent.trim())
  if (brand !== brandBefore) Object.assign(tokens.light, brandDerived(brand, expandHex(form.colors.bg.trim())))
  const dark = darkBrandTokens(tokens.light['--brand'] ?? '')
  if (dark) Object.assign(tokens.dark, dark)
  const branding: ThemeRequest['branding'] = {}
  if (form.tagline.trim()) branding.tagline = form.tagline.trim()
  return { ok: true, body: { code: creating ? form.code.trim().toLowerCase() : target.theme.code, name: form.name.trim(), create: creating, skin: source?.skin ?? 'classic', tokens, branding } }
}

/** 主题列表行上的 5 个色块：浅色组取值，缺键回退当前界面令牌 */
export function themeSwatches(t: Pick<Theme, 'tokens'>): string[] {
  return THEME_COLORS.map(([, token]) => t.tokens.light[token] ?? LIGHT_DEFAULT[token] ?? `var(${token})`)
}

const SKIN_LABELS: Readonly<Record<Theme['skin'], string>> = { classic: '经典界面', topnav: '顶栏界面', vitayr: 'Vitayr 界面', aurora: '极光界面' }

export function themeSkinLabel(t: Pick<Theme, 'skin'>): string {
  return SKIN_LABELS[t.skin]
}

/** 激活不再确认（第 3 批轻量化）：直接生效，toast 说清换成了哪套、能撤回到哪套。站点名只认系统设置，不随主题变 */
export function activatedToast(target: Pick<Theme, 'name'>, previous: Pick<Theme, 'name'> | null): string {
  const back = previous ? `；点「撤销」换回「${previous.name}」` : ''
  return `已激活「${target.name}」，用户端刷新后生效${back}`
}

/** 撤销激活要换回的主题：激活前正在用的那一套（不是自己） */
export function previousActive<T extends Pick<Theme, 'code' | 'is_active'>>(list: readonly T[], target: Pick<Theme, 'code'>): T | null {
  return list.find((t) => t.is_active && t.code !== target.code) ?? null
}
