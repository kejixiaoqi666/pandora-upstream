// 套餐代码预览：与 Go catalog/service/code.go 逐条相同，改一边要改另一边（12-07 从 logic.ts 拆出，只搬不改）

// ===========================================================================
// 套餐代码预览：与 Go catalog/service/code.go 逐条相同，改一边要改另一边
// ===========================================================================
const CODE_WORDS: Record<string, string> = {
  标准: 'standard', 专业: 'pro', 高级: 'premium', 家庭: 'family', 体验: 'trial', 试用: 'trial',
  企业: 'enterprise', 定制: 'custom', 基础: 'basic', 旗舰: 'ultimate', 年: 'yearly', 季: 'quarterly',
  月: 'monthly', 旧: 'legacy', 新: 'new', 学生: 'student', 团队: 'team', 个人: 'personal',
}

/** 词表替换顺序：长词优先，同长按字典序 */
const CODE_WORD_ORDER = Object.keys(CODE_WORDS).sort((a, b) => {
  const la = [...a].length
  const lb = [...b].length
  if (la !== lb) return lb - la
  return a < b ? -1 : a > b ? 1 : 0
})

const MAX_CODE_BASE = 32

/** 按名称算出代码主体（未查重） */
function autoCodeBase(name: string): string {
  let s = name.trim()
  for (const k of CODE_WORD_ORDER) {
    s = s.split(k).join(` ${CODE_WORDS[k]} `)
  }
  let out = ''
  let dash = false
  for (const ch of s.toLowerCase()) {
    if ((ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9')) {
      if (dash && out.length > 0) out += '-'
      dash = false
      out += ch
      continue
    }
    dash = true
  }
  if (out.length > MAX_CODE_BASE) out = out.slice(0, MAX_CODE_BASE).replace(/-+$/, '')
  if (out.length === 0) return 'plan'
  if (out.length === 1) return `plan-${out}`
  return out
}

/** base 被占用时依次试 -2、-3…… */
export function autoCode(name: string, taken: readonly string[]): string {
  const used = new Set(taken)
  const base = autoCodeBase(name)
  if (!used.has(base)) return base
  for (let i = 2; ; i++) {
    const c = `${base}-${i}`
    if (!used.has(c)) return c
  }
}

/** 新建弹窗里代码字段的预览提示 */
export function codeHint(name: string, taken: readonly string[]): string {
  if (name.trim() === '') return ''
  return `套餐代码将自动生成为 ${autoCode(name, taken)}`
}
